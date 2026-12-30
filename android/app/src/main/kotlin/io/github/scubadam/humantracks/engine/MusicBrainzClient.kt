package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Request
import java.io.IOException
import java.net.URI
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.util.concurrent.TimeUnit

data class HumanEvidence(
    val found: Boolean = false,
    val mbid: String = "",
    val earliestYear: Int = 0,
    val hasHumanLinks: Boolean = false,
    val aiTagged: Boolean = false
)

interface MusicBrainzLookup {
    /** Returns null on transient network/HTTP error so callers avoid caching failures. */
    suspend fun lookupArtist(artist: String): HumanEvidence?
}

class MusicBrainzClient(
    private val baseUrl: String = "https://musicbrainz.org",
    private val minGapMs: Long = 1050L,
    private val client: OkHttpClient = OkHttpClient.Builder()
        .connectTimeout(2500, TimeUnit.MILLISECONDS)
        .readTimeout(2500, TimeUnit.MILLISECONDS)
        .build(),
    private val maxRetryAttempts: Int = 2,
    private val retryBaseDelayMs: Long = 1500L
) : MusicBrainzLookup {
    private val json = Json { ignoreUnknownKeys = true }
    private val rateMutex = Mutex()
    private var lastRequestAtMs = 0L

    override suspend fun lookupArtist(artist: String): HumanEvidence? = withContext(Dispatchers.IO) {
        val trimmed = artist.trim()
        if (trimmed.isEmpty()) return@withContext HumanEvidence()

        val escaped = trimmed.replace("\\", "\\\\").replace("\"", "\\\"")
        val encoded = URLEncoder.encode("artist:\"$escaped\"", StandardCharsets.UTF_8.name())
        val root = fetchJsonObject("/ws/2/artist/?query=$encoded&fmt=json&limit=5")
            ?: return@withContext null
        val artists = root["artists"] as? JsonArray ?: return@withContext HumanEvidence()
        val target = trimmed.lowercase()
        var bestMbid = ""
        var earliest = 0
        var aiMbid = ""
        for (item in artists) {
            val obj = item as? JsonObject ?: continue
            val score = obj["score"]?.jsonPrimitive?.intOrNull ?: 0
            val name = obj["name"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
            if (score < 95 || name.lowercase() != target) continue
            val mbid = obj["id"]?.jsonPrimitive?.contentOrNull.orEmpty()
            if (isAiTaggedArtist(obj)) {
                if (aiMbid.isEmpty()) aiMbid = mbid
                continue
            }
            val begin = obj["life-span"]?.jsonObject?.get("begin")?.jsonPrimitive?.contentOrNull.orEmpty()
            val year = begin.take(4).toIntOrNull()?.takeIf { it in 1900..2100 } ?: 0
            if (bestMbid.isEmpty() || (year > 0 && (earliest == 0 || year < earliest))) {
                bestMbid = mbid
                earliest = year
            }
        }
        if (bestMbid.isEmpty()) {
            return@withContext if (aiMbid.isNotEmpty()) {
                HumanEvidence(found = true, mbid = aiMbid, earliestYear = 0, hasHumanLinks = false, aiTagged = true)
            } else {
                HumanEvidence()
            }
        }

        var hasHumanLinks = false
        // Best-effort secondary checks only when life-span.begin doesn't already prove pre-2023 history.
        if (earliest == 0 || earliest >= 2023) {
            val encodedMbid = URLEncoder.encode(bestMbid, StandardCharsets.UTF_8.name())
            val rgRoot = fetchJsonObject("/ws/2/release-group?artist=$encodedMbid&fmt=json&limit=25")
            val groups = rgRoot?.get("release-groups") as? JsonArray
            if (groups != null) {
                for (g in groups) {
                    val date = (g as? JsonObject)?.get("first-release-date")?.jsonPrimitive?.contentOrNull.orEmpty()
                    val y = date.take(4).toIntOrNull()?.takeIf { it in 1900..2100 } ?: 0
                    if (y > 0 && (earliest == 0 || y < earliest)) {
                        earliest = y
                    }
                }
            }

            val detail = fetchJsonObject("/ws/2/artist/$encodedMbid?inc=url-rels+tags&fmt=json")
            if (detail != null && isAiTaggedArtist(detail)) {
                return@withContext HumanEvidence(
                    found = true,
                    mbid = bestMbid,
                    earliestYear = 0,
                    hasHumanLinks = false,
                    aiTagged = true
                )
            }
            val relations = detail?.get("relations") as? JsonArray
            if (relations != null) {
                for (rel in relations) {
                    val resource = (rel as? JsonObject)?.get("url")?.jsonObject?.get("resource")?.jsonPrimitive?.contentOrNull.orEmpty()
                    if (isTrustedHumanHost(resource)) {
                        hasHumanLinks = true
                        break
                    }
                }
            }
        }

        HumanEvidence(found = true, mbid = bestMbid, earliestYear = earliest, hasHumanLinks = hasHumanLinks)
    }

    private suspend fun fetchJsonObject(path: String): JsonObject? {
        val attempts = maxRetryAttempts.coerceAtLeast(1)
        for (attempt in 1..attempts) {
            rateMutex.withLock {
                if (minGapMs > 0L) {
                    val wait = (lastRequestAtMs + minGapMs) - System.currentTimeMillis()
                    if (wait > 0L) delay(wait)
                }
                lastRequestAtMs = System.currentTimeMillis()
            }

            val req = Request.Builder()
                .url("${baseUrl.trimEnd('/')}$path")
                .header("User-Agent", "HumanTracks-Android/0.4.2-rc.1 (+https://github.com/scubadam/human-tracks)")
                .header("Accept", "application/json")
                .build()

            var retryWaitMs: Long? = null
            val parsed = try {
                client.newCall(req).execute().use { resp ->
                    if (resp.isSuccessful) {
                        val source = resp.body.source()
                        source.request(MAX_BODY_BYTES + 1)
                        if (source.buffer.size > MAX_BODY_BYTES) return@use null
                        return@use json.parseToJsonElement(source.buffer.readUtf8()).jsonObject
                    }
                    if ((resp.code == 503 || resp.code == 429) && attempt < attempts) {
                        retryWaitMs = if (retryBaseDelayMs <= 0L) {
                            0L
                        } else {
                            val headerSec = resp.header("Retry-After")?.trim()?.toLongOrNull()
                            if (headerSec != null) {
                                headerSec.coerceIn(1L, 5L) * 1000L
                            } else {
                                retryBaseDelayMs * attempt
                            }
                        }
                    }
                    null
                }
            } catch (_: IOException) {
                if (attempt < attempts) {
                    retryWaitMs = if (retryBaseDelayMs <= 0L) 0L else retryBaseDelayMs * attempt
                }
                null
            } catch (_: Exception) {
                null
            }

            if (parsed != null) return parsed
            val waitMs = retryWaitMs
            if (waitMs != null) {
                if (waitMs > 0L) delay(waitMs)
                continue
            }
            return null
        }
        return null
    }

    companion object {
        private const val MAX_BODY_BYTES = 2L * 1024L * 1024L
        private val TRUSTED_HUMAN_DOMAINS = listOf(
            "bandcamp.com",
            "discogs.com",
            "setlist.fm",
            "songkick.com",
            "bandsintown.com"
        )
        private val AI_TAGS = setOf(
            "ai", "ai generated", "ai-generated", "ai music", "ai-music",
            "ai slop", "ai-slop", "ai artist", "ai-artist", "ai band", "ai-band",
            "ai vocals", "ai-vocals", "artificial intelligence",
            "generative ai", "generative-ai", "suno", "suno ai", "udio", "udio ai"
        )
        private val AI_DISAMBIGUATION_REGEX = Regex(
            "\\b(ai[- ]?(generated|artist|band|music|slop|character|project|singer|vocals|virtual)|artificial intelligence|generative ai|suno|udio)\\b",
            RegexOption.IGNORE_CASE
        )

        internal fun isAiTaggedArtist(obj: JsonObject): Boolean {
            val disambiguation = obj["disambiguation"]?.jsonPrimitive?.contentOrNull.orEmpty()
            if (disambiguation.isNotBlank() && AI_DISAMBIGUATION_REGEX.containsMatchIn(disambiguation)) {
                return true
            }
            val tags = obj["tags"] as? JsonArray ?: return false
            for (item in tags) {
                val tagObj = item as? JsonObject ?: continue
                val count = tagObj["count"]?.jsonPrimitive?.intOrNull ?: 0
                if (count <= 0) continue
                val tagName = tagObj["name"]?.jsonPrimitive?.contentOrNull?.trim()?.lowercase().orEmpty()
                if (tagName in AI_TAGS) return true
            }
            return false
        }

        internal fun isTrustedHumanHost(rawURL: String): Boolean {
            val trimmed = rawURL.trim()
            if (trimmed.isEmpty()) return false
            val uri = runCatching { URI(trimmed) }.getOrNull() ?: return false
            val scheme = uri.scheme?.lowercase() ?: return false
            if (scheme != "http" && scheme != "https") return false
            val host = uri.host?.lowercase()?.trimEnd('.') ?: return false
            return TRUSTED_HUMAN_DOMAINS.any { domain ->
                host == domain || host.endsWith(".$domain")
            }
        }
    }
}
