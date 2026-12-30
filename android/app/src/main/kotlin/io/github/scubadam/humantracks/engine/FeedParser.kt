package io.github.scubadam.humantracks.engine

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

enum class FeedKind {
    AI_BLOCKLIST,
    HUMAN_ALLOWLIST
}

data class FeedDescriptor(
    val id: String,
    val title: String,
    val description: String,
    val url: String,
    val homepageUrl: String,
    val format: String,
    val kind: FeedKind = FeedKind.AI_BLOCKLIST
)

@Serializable
data class FeedEntry(
    val feed: String,
    val name: String = "",
    val channelId: String = "",
    val handle: String = "",
    val score: Int = 10
)

interface FeedLookup {
    fun lookupArtist(artist: String, minScore: Int): FeedEntry?
    fun lookupChannel(channelIdOrHandle: String, minScore: Int): FeedEntry?
}

class FeedIndex(
    private val byArtist: Map<String, FeedEntry> = emptyMap(),
    private val byChannel: Map<String, FeedEntry> = emptyMap()
) : FeedLookup {
    override fun lookupArtist(artist: String, minScore: Int): FeedEntry? {
        val key = ArtistNormalizer.artistKey(artist)
        if (key.isEmpty()) return null
        val entry = byArtist[key] ?: return null
        return if (entry.score >= minScore) entry else null
    }

    override fun lookupChannel(channelIdOrHandle: String, minScore: Int): FeedEntry? {
        val key = ArtistNormalizer.channelKey(channelIdOrHandle)
        if (key.isEmpty()) return null
        val entry = byChannel[key] ?: return null
        return if (entry.score >= minScore) entry else null
    }

    val artistCount: Int get() = byArtist.size
    val channelCount: Int get() = byChannel.size

    companion object {
        fun fromEntries(entries: List<FeedEntry>): FeedIndex {
            val artists = HashMap<String, FeedEntry>()
            val channels = HashMap<String, FeedEntry>()
            for (e in entries) {
                val ak = ArtistNormalizer.artistKey(e.name)
                if (ak.isNotEmpty()) {
                    val prev = artists[ak]
                    if (prev == null || e.score >= prev.score) artists[ak] = e
                }
                val ck = ArtistNormalizer.channelKey(e.channelId)
                if (ck.isNotEmpty()) {
                    val prev = channels[ck]
                    if (prev == null || e.score >= prev.score) channels[ck] = e
                }
                val hk = ArtistNormalizer.channelKey(e.handle)
                if (hk.isNotEmpty()) {
                    val prev = channels[hk]
                    if (prev == null || e.score >= prev.score) channels[hk] = e
                }
            }
            return FeedIndex(artists, channels)
        }

        fun countStats(entries: List<FeedEntry>): Pair<Int, Int> {
            val idx = fromEntries(entries)
            return idx.artistCount to idx.channelCount
        }
    }
}

object FeedParser {
    private val json = Json { ignoreUnknownKeys = true }

    val defaultFeedCatalog: List<FeedDescriptor> = listOf(
        FeedDescriptor(
            id = "mankidev-aimusic",
            title = "mankidev/aimusic-blocklist",
            description = "Scored AI artist names & YouTube channel IDs (filtered by min score).",
            url = "https://raw.githubusercontent.com/mankidev/aimusic-blocklist/HEAD/data/blocklist.json",
            homepageUrl = "https://github.com/mankidev/aimusic-blocklist",
            format = "mankidev_json",
            kind = FeedKind.AI_BLOCKLIST
        ),
        FeedDescriptor(
            id = "soul-over-ai",
            title = "xoundbyte/soul-over-ai",
            description = "Community-curated AI artist names, handles & channels (honors appeals).",
            url = "https://raw.githubusercontent.com/xoundbyte/soul-over-ai/HEAD/dist/artists.json",
            homepageUrl = "https://github.com/xoundbyte/soul-over-ai",
            format = "soul_over_ai_json",
            kind = FeedKind.AI_BLOCKLIST
        ),
        FeedDescriptor(
            id = "aislist",
            title = "Override92/AiSList",
            description = "YouTube Music AI UC... channel IDs (best paired with self-hosted server lookup).",
            url = "https://raw.githubusercontent.com/Override92/AiSList/HEAD/AiSList/aislist_blocklist.txt",
            homepageUrl = "https://github.com/Override92/AiSList",
            format = "aislist_txt",
            kind = FeedKind.AI_BLOCKLIST
        )
    )

    val defaultFeeds: List<Triple<String, String, String>> =
        defaultFeedCatalog.map { Triple(it.id, it.url, it.format) }

    fun parse(feedName: String, format: String, raw: String): List<FeedEntry> {
        return when (format.lowercase().trim()) {
            "mankidev_json" -> parseMankidev(feedName, raw)
            "soul_over_ai_json" -> parseSoulOverAi(feedName, raw)
            "aislist_txt" -> parseLineList(feedName, raw, allowNames = false)
            else -> parseAuto(feedName, raw)
        }
    }

    private fun parseMankidev(feedName: String, raw: String): List<FeedEntry> {
        val root = json.parseToJsonElement(raw).jsonObject
        val arr = root["artists"] as? JsonArray ?: return emptyList()
        return arr.mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            val name = obj["name"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
            val channelId = obj["channelId"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
            val score = obj["score"]?.jsonPrimitive?.intOrNull ?: 10
            if (name.isEmpty() && channelId.isEmpty()) return@mapNotNull null
            FeedEntry(feed = feedName, name = name, channelId = channelId, score = score)
        }
    }

    private fun parseSoulOverAi(feedName: String, raw: String): List<FeedEntry> {
        val arr = json.parseToJsonElement(raw) as? JsonArray ?: return emptyList()
        return arr.mapNotNull { elem ->
            val obj = elem as? JsonObject ?: return@mapNotNull null
            val removed = obj["removed"]?.jsonPrimitive?.booleanOrNull ?: false
            if (removed) return@mapNotNull null
            val name = obj["name"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
            val yt = obj["youtube"]?.jsonPrimitive?.contentOrNull?.trim().orEmpty()
            var channelId = ""
            var handle = ""
            when {
                yt.startsWith("UC") && yt.length >= 16 && !yt.contains('/') && !yt.contains(' ') -> channelId = yt
                yt.startsWith("@") -> handle = yt.substringBefore('?').substringBefore('#').substringBefore('/')
                yt.contains("/channel/") -> {
                    val candidate = yt.substringAfter("/channel/").substringBefore("/").substringBefore("?").substringBefore("#")
                    if (candidate.startsWith("UC") && candidate.length >= 16) channelId = candidate
                }
                yt.contains("/@") -> handle = "@" + yt.substringAfter("/@").substringBefore("/").substringBefore("?").substringBefore("#")
                yt.isNotEmpty() && !yt.contains("://") && !yt.contains('/') && !yt.contains(' ') -> handle = "@$yt"
            }
            if (name.isEmpty() && channelId.isEmpty() && handle.isEmpty()) return@mapNotNull null
            FeedEntry(feed = feedName, name = name, channelId = channelId, handle = handle, score = 10)
        }
    }

    private fun parseLineList(feedName: String, raw: String, allowNames: Boolean): List<FeedEntry> {
        return raw.lineSequence().mapNotNull { line ->
            var s = line.trim()
            if (s.isEmpty() || s.startsWith("!") || s.startsWith("#")) return@mapNotNull null
            val commentIdx = s.indexOf(" #")
            if (commentIdx >= 0) s = s.substring(0, commentIdx).trim()
            when {
                s.startsWith("UC") && s.length >= 16 && !s.contains(' ') && !s.contains('/') && !s.contains('\t') ->
                    FeedEntry(feed = feedName, channelId = s, score = 10)
                s.startsWith("@") -> FeedEntry(feed = feedName, handle = s, score = 10)
                allowNames -> FeedEntry(feed = feedName, name = s, score = 10)
                else -> null
            }
        }.toList()
    }

    private fun parseAuto(feedName: String, raw: String): List<FeedEntry> {
        val trimmed = raw.trim()
        if (trimmed.isEmpty()) return emptyList()
        return when (trimmed.first()) {
            '{' -> parseMankidev(feedName, trimmed)
            '[' -> {
                val arr = json.parseToJsonElement(trimmed) as? JsonArray ?: return emptyList()
                val first = arr.firstOrNull()
                if (first is JsonPrimitive) {
                    arr.mapNotNull { el ->
                        val v = (el as? JsonPrimitive)?.contentOrNull?.trim().orEmpty()
                        when {
                            v.isEmpty() -> null
                            v.startsWith("UC") && v.length >= 16 -> FeedEntry(feed = feedName, channelId = v, score = 10)
                            v.startsWith("@") -> FeedEntry(feed = feedName, handle = v, score = 10)
                            else -> FeedEntry(feed = feedName, name = v, score = 10)
                        }
                    }
                } else {
                    parseSoulOverAi(feedName, trimmed)
                }
            }
            else -> parseLineList(feedName, trimmed, allowNames = true)
        }
    }
}
