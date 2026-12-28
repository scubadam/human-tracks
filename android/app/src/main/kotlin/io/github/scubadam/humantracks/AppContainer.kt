package io.github.scubadam.humantracks

import android.content.Context
import io.github.scubadam.humantracks.data.PreferencesStore
import io.github.scubadam.humantracks.engine.ArtistNormalizer
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedIndex
import io.github.scubadam.humantracks.engine.FeedParser
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.MusicBrainzClient
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.RemoteServerClient
import io.github.scubadam.humantracks.engine.VerdictEngine
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

class AppContainer private constructor(context: Context) {
    val store = PreferencesStore(context.applicationContext)
    private val httpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .build()

    private val feedBySource = store.loadFeedsBySource().toMutableMap()
    private val feedIndexRef = AtomicReference(FeedIndex.fromEntries(feedBySource.values.flatten()))

    private val mbHttpClient = httpClient.newBuilder()
        .connectTimeout(2500, TimeUnit.MILLISECONDS)
        .readTimeout(2500, TimeUnit.MILLISECONDS)
        .build()
    private val remoteHttpClient = httpClient.newBuilder()
        .connectTimeout(1500, TimeUnit.MILLISECONDS)
        .readTimeout(1500, TimeUnit.MILLISECONDS)
        .build()

    val engine = VerdictEngine(
        feedProvider = { feedIndexRef.get() },
        musicBrainz = MusicBrainzClient(client = mbHttpClient),
        remoteServer = RemoteServerClient(client = remoteHttpClient)
    )

    private val _policy = MutableStateFlow(store.loadPolicy())
    val policy: StateFlow<PolicyConfig> = _policy.asStateFlow()

    private val _history = MutableStateFlow(store.loadHistory())
    val history: StateFlow<List<HistoryEntry>> = _history.asStateFlow()

    private val _feedStats = MutableStateFlow(
        FeedStats(
            artists = feedIndexRef.get().artistCount,
            channels = feedIndexRef.get().channelCount,
            lastSyncedMs = store.lastFeedsSyncMs()
        )
    )
    val feedStats: StateFlow<FeedStats> = _feedStats.asStateFlow()

    private val _nowPlaying = MutableStateFlow("Waiting for music playback...")
    val nowPlaying: StateFlow<String> = _nowPlaying.asStateFlow()

    data class FeedStats(
        val artists: Int,
        val channels: Int,
        val lastSyncedMs: Long,
        val lastStatus: String = ""
    )

    fun updateNowPlaying(text: String) {
        _nowPlaying.value = text
    }

    fun updatePolicy(next: PolicyConfig) {
        store.savePolicy(next)
        _policy.value = next
        engine.invalidateCache()
    }

    fun addAllowArtist(artist: String) {
        val cleaned = artist.trim()
        if (cleaned.isEmpty()) return
        val cur = _policy.value
        val key = ArtistNormalizer.artistKey(cleaned)
        val allow = cur.allowArtists.toMutableList()
        if (allow.none { ArtistNormalizer.artistKey(it) == key }) {
            allow.add(cleaned)
        }
        val block = cur.blockArtists.filterNot { ArtistNormalizer.artistKey(it) == key }
        updatePolicy(cur.copy(allowArtists = allow, blockArtists = block))
    }

    fun addBlockArtist(artist: String) {
        val cleaned = artist.trim()
        if (cleaned.isEmpty()) return
        val cur = _policy.value
        val key = ArtistNormalizer.artistKey(cleaned)
        val block = cur.blockArtists.toMutableList()
        if (block.none { ArtistNormalizer.artistKey(it) == key }) {
            block.add(cleaned)
        }
        val allow = cur.allowArtists.filterNot { ArtistNormalizer.artistKey(it) == key }
        updatePolicy(cur.copy(allowArtists = allow, blockArtists = block))
    }

    fun removeAllowArtist(artist: String) {
        val cur = _policy.value
        updatePolicy(cur.copy(allowArtists = cur.allowArtists.filterNot { it == artist }))
    }

    fun removeBlockArtist(artist: String) {
        val cur = _policy.value
        updatePolicy(cur.copy(blockArtists = cur.blockArtists.filterNot { it == artist }))
    }

    fun recordHistory(entry: HistoryEntry) {
        val curPol = _policy.value
        if (!curPol.keepHistory) return
        val updated = synchronized(this) {
            val next = (listOf(entry) + _history.value).take(curPol.maxHistoryEntries)
            _history.value = next
            next
        }
        store.saveHistory(updated)
    }

    fun clearHistory() {
        synchronized(this) {
            _history.value = emptyList()
        }
        store.clearHistory()
    }

    suspend fun syncFeeds(): String = withContext(Dispatchers.IO) {
        val errors = mutableListOf<String>()
        var updatedAny = false
        val sources = FeedParser.defaultFeeds + _policy.value.customFeedUrls
            .filter { it.isNotBlank() }
            .mapIndexed { i, url -> Triple("custom-$i", url.trim(), "auto") }

        for ((name, url, format) in sources) {
            runCatching {
                val req = Request.Builder()
                    .url(url)
                    .header("User-Agent", "HumanTracks-Android/0.1.0 (+https://github.com/scubadam/human-tracks)")
                    .build()
                httpClient.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) error("HTTP ${resp.code}")
                    val body = readBounded(resp, MAX_FEED_BYTES)
                    FeedParser.parse(name, format, body)
                }
            }.onSuccess { parsed ->
                synchronized(feedBySource) {
                    feedBySource[name] = parsed
                }
                updatedAny = true
            }.onFailure { err ->
                errors.add("$name: ${err.message}")
            }
        }

        if (updatedAny) {
            val snapshot = synchronized(feedBySource) { feedBySource.toMap() }
            val merged = snapshot.values.flatten()
            val idx = FeedIndex.fromEntries(merged)
            feedIndexRef.set(idx)
            val now = System.currentTimeMillis()
            store.saveFeedsBySource(snapshot, now)
            val status = if (errors.isEmpty()) "Synced ${idx.artistCount} artists / ${idx.channelCount} channels"
            else "Synced with ${errors.size} warning(s) (kept previous cache for failed feeds)"
            _feedStats.value = FeedStats(idx.artistCount, idx.channelCount, now, status)
            engine.invalidateCache()
            return@withContext status
        }

        val errMsg = if (errors.isEmpty()) "No feed entries returned" else errors.joinToString("; ")
        val cur = _feedStats.value
        _feedStats.value = cur.copy(lastStatus = "Sync failed: $errMsg")
        "Sync failed: $errMsg"
    }

    private fun readBounded(resp: okhttp3.Response, maxBytes: Long): String {
        val source = resp.body?.source() ?: return ""
        source.request(maxBytes + 1)
        val buffer = source.buffer
        if (buffer.size > maxBytes) {
            error("Response exceeds max size ($maxBytes bytes)")
        }
        return buffer.readUtf8()
    }

    suspend fun testServerConnection(url: String, token: String): String = withContext(Dispatchers.IO) {
        val base = url.trim().trimEnd('/')
        if (base.isEmpty()) return@withContext "Enter a server URL first"
        runCatching {
            val reqBuilder = Request.Builder().url("$base/healthz")
            if (token.isNotBlank()) {
                reqBuilder.header("Authorization", "Bearer ${token.trim()}")
            }
            httpClient.newCall(reqBuilder.build()).execute().use { resp ->
                if (resp.isSuccessful) "Connected OK (HTTP ${resp.code})" else "Server returned HTTP ${resp.code}"
            }
        }.getOrElse { err ->
            "Connection failed: ${err.message}"
        }
    }

    companion object {
        private const val MAX_FEED_BYTES = 25L * 1024L * 1024L

        @Volatile
        private var instance: AppContainer? = null

        fun get(context: Context): AppContainer {
            return instance ?: synchronized(this) {
                instance ?: AppContainer(context).also { instance = it }
            }
        }
    }
}
