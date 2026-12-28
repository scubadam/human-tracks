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
import java.net.URLEncoder
import java.nio.charset.StandardCharsets
import java.util.concurrent.TimeUnit

data class HumanEvidence(
    val found: Boolean = false,
    val mbid: String = "",
    val earliestYear: Int = 0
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
        .build()
) : MusicBrainzLookup {
    private val json = Json { ignoreUnknownKeys = true }
    private val rateMutex = Mutex()
    private var lastRequestAtMs = 0L

    override suspend fun lookupArtist(artist: String): HumanEvidence? = withContext(Dispatchers.IO) {
        val trimmed = artist.trim()
        if (trimmed.isEmpty()) return@withContext HumanEvidence()

        rateMutex.withLock {
            if (minGapMs > 0L) {
                val wait = (lastRequestAtMs + minGapMs) - System.currentTimeMillis()
                if (wait > 0L) delay(wait)
            }
            lastRequestAtMs = System.currentTimeMillis()
        }

        val escaped = trimmed.replace("\\", "\\\\").replace("\"", "\\\"")
        val encoded = URLEncoder.encode("artist:\"$escaped\"", StandardCharsets.UTF_8.name())
        val req = Request.Builder()
            .url("${baseUrl.trimEnd('/')}/ws/2/artist/?query=$encoded&fmt=json&limit=5")
            .header("User-Agent", "HumanTracks-Android/0.1.0 (+https://github.com/scubadam/human-tracks)")
            .header("Accept", "application/json")
            .build()

        runCatching {
            client.newCall(req).execute().use { resp ->
                if (!resp.isSuccessful) return@withContext null
                val source = resp.body?.source() ?: return@withContext null
                source.request(MAX_BODY_BYTES + 1)
                if (source.buffer.size > MAX_BODY_BYTES) return@withContext null
                val body = source.buffer.readUtf8()
                val root = json.parseToJsonElement(body).jsonObject
                val artists = root["artists"] as? JsonArray ?: return@withContext HumanEvidence()
                val target = trimmed.lowercase()
                var bestMbid = ""
                var earliest = 0
                for (item in artists) {
                    val obj = item as? JsonObject ?: continue
                    val score = obj["score"]?.jsonPrimitive?.intOrNull ?: 0
                    val name = obj["name"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
                    if (score < 95 || name.lowercase() != target) continue
                    val mbid = obj["id"]?.jsonPrimitive?.contentOrNull.orEmpty()
                    val begin = obj["life-span"]?.jsonObject?.get("begin")?.jsonPrimitive?.contentOrNull.orEmpty()
                    val year = begin.take(4).toIntOrNull()?.takeIf { it in 1900..2100 } ?: 0
                    if (bestMbid.isEmpty() || (year > 0 && (earliest == 0 || year < earliest))) {
                        bestMbid = mbid
                        earliest = year
                    }
                }
                if (bestMbid.isEmpty()) HumanEvidence()
                else HumanEvidence(found = true, mbid = bestMbid, earliestYear = earliest)
            }
        }.getOrNull()
    }

    companion object {
        private const val MAX_BODY_BYTES = 2L * 1024L * 1024L
    }
}
