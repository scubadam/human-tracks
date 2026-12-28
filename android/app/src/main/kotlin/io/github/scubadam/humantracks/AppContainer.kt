package io.github.scubadam.humantracks

import android.content.Context
import io.github.scubadam.humantracks.data.PreferencesStore
import io.github.scubadam.humantracks.engine.ArtistNormalizer
import io.github.scubadam.humantracks.engine.FeedDescriptor
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedIndex
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.FeedParser
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.MusicBrainzClient
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.RemoteServerClient
import io.github.scubadam.humantracks.engine.TrackInput
import io.github.scubadam.humantracks.engine.VerdictEngine
import io.github.scubadam.humantracks.engine.VerdictResult
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.Request
import java.net.URI
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

class AppContainer private constructor(context: Context) {
    val store = PreferencesStore(context.applicationContext)
    private val httpClient = OkHttpClient.Builder()
        .connectTimeout(15, TimeUnit.SECONDS)
        .readTimeout(30, TimeUnit.SECONDS)
        .build()

    private val feedBySource = store.loadFeedsBySource().toMutableMap()
    private val feedIndexRef = AtomicReference(FeedIndex())
    private val allowFeedIndexRef = AtomicReference(FeedIndex())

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
        remoteServer = RemoteServerClient(client = remoteHttpClient),
        allowFeedProvider = { allowFeedIndexRef.get() }
    )

    private val _policy = MutableStateFlow(store.loadPolicy())
    val policy: StateFlow<PolicyConfig> = _policy.asStateFlow()

    private val _history = MutableStateFlow(store.loadHistory())
    val history: StateFlow<List<HistoryEntry>> = _history.asStateFlow()

    private val _feedStats = MutableStateFlow(FeedStats())
    val feedStats: StateFlow<FeedStats> = _feedStats.asStateFlow()

    private val _nowPlaying = MutableStateFlow("Waiting for music playback...")
    val nowPlaying: StateFlow<String> = _nowPlaying.asStateFlow()

    init {
        rebuildFeedState(_policy.value, store.lastFeedsSyncMs(), "")
    }

    data class FeedSourceStat(
        val id: String,
        val title: String,
        val description: String,
        val url: String,
        val homepageUrl: String,
        val kind: FeedKind,
        val isCustom: Boolean,
        val enabled: Boolean,
        val artistCount: Int,
        val channelCount: Int,
        val synced: Boolean
    )

    data class FeedStats(
        val artists: Int = 0,
        val channels: Int = 0,
        val allowArtists: Int = 0,
        val lastSyncedMs: Long = 0L,
        val lastStatus: String = "",
        val sources: List<FeedSourceStat> = emptyList()
    )

    fun updateNowPlaying(text: String) {
        _nowPlaying.value = text
    }

    fun updatePolicy(next: PolicyConfig) {
        store.savePolicy(next)
        _policy.value = next
        rebuildFeedState(next, _feedStats.value.lastSyncedMs, _feedStats.value.lastStatus)
        engine.invalidateCache()
    }

    fun setFeedEnabled(feedId: String, enabled: Boolean) {
        val cur = _policy.value
        val nextDisabled = cur.disabledFeeds.toMutableSet()
        if (enabled) nextDisabled.remove(feedId) else nextDisabled.add(feedId)
        updatePolicy(cur.copy(disabledFeeds = nextDisabled))
    }

    /** Returns null on success, or a short validation error string. */
    fun addCustomFeedUrl(rawUrl: String, kind: FeedKind): String? {
        val cleaned = rawUrl.trim()
        val uri = runCatching { URI(cleaned) }.getOrNull()
        val scheme = uri?.scheme?.lowercase()
        if (uri == null || (scheme != "https" && scheme != "http") || uri.host.isNullOrBlank()) {
            return "Enter a valid https:// or http:// feed URL"
        }
        val cur = _policy.value
        val id = customFeedId(cleaned, kind)
        val nextDisabled = cur.disabledFeeds - id
        val next = when (kind) {
            FeedKind.AI_BLOCKLIST -> {
                if (cur.customFeedUrls.contains(cleaned)) return "Feed URL is already listed"
                cur.copy(customFeedUrls = cur.customFeedUrls + cleaned, disabledFeeds = nextDisabled)
            }
            FeedKind.HUMAN_ALLOWLIST -> {
                if (cur.customAllowFeedUrls.contains(cleaned)) return "Feed URL is already listed"
                cur.copy(customAllowFeedUrls = cur.customAllowFeedUrls + cleaned, disabledFeeds = nextDisabled)
            }
        }
        updatePolicy(next)
        return null
    }

    fun removeCustomFeedUrl(url: String, kind: FeedKind) {
        val cleaned = url.trim()
        val id = customFeedId(cleaned, kind)
        val cur = _policy.value
        val snapshot = synchronized(feedBySource) {
            feedBySource.remove(id)
            feedBySource.toMap()
        }
        store.saveFeedsBySource(snapshot, _feedStats.value.lastSyncedMs)
        val next = when (kind) {
            FeedKind.AI_BLOCKLIST -> cur.copy(
                customFeedUrls = cur.customFeedUrls.filterNot { it.trim() == cleaned },
                disabledFeeds = cur.disabledFeeds - id
            )
            FeedKind.HUMAN_ALLOWLIST -> cur.copy(
                customAllowFeedUrls = cur.customAllowFeedUrls.filterNot { it.trim() == cleaned },
                disabledFeeds = cur.disabledFeeds - id
            )
        }
        updatePolicy(next)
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

    suspend fun checkArtistPreview(artist: String): VerdictResult {
        val cleaned = artist.trim()
        return engine.evaluate(
            TrackInput(artist = cleaned, title = "Preview Check", source = "android_preview"),
            _policy.value
        )
    }

    suspend fun syncFeeds(): String = withContext(Dispatchers.IO) {
        val curPol = _policy.value
        val enabledDescriptors = allDescriptors(curPol).filter { !curPol.disabledFeeds.contains(it.first.id) }
        if (enabledDescriptors.isEmpty()) {
            val msg = "No feeds enabled. Enable at least one list to sync."
            rebuildFeedState(curPol, _feedStats.value.lastSyncedMs, msg)
            return@withContext msg
        }

        val errors = mutableListOf<String>()
        var updatedAny = false
        for ((desc, _) in enabledDescriptors) {
            runCatching {
                val req = Request.Builder()
                    .url(desc.url)
                    .header("User-Agent", "HumanTracks-Android/0.2.0 (+https://github.com/scubadam/human-tracks)")
                    .build()
                httpClient.newCall(req).execute().use { resp ->
                    if (!resp.isSuccessful) error("HTTP ${resp.code}")
                    val body = readBounded(resp, MAX_FEED_BYTES)
                    FeedParser.parse(desc.id, desc.format, body)
                }
            }.onSuccess { parsed ->
                synchronized(feedBySource) {
                    feedBySource[desc.id] = parsed
                }
                updatedAny = true
            }.onFailure { err ->
                errors.add("${desc.title}: ${err.message}")
            }
        }

        if (updatedAny) {
            val snapshot = synchronized(feedBySource) { feedBySource.toMap() }
            val now = System.currentTimeMillis()
            store.saveFeedsBySource(snapshot, now)
            val stats = rebuildFeedState(curPol, now, "")
            val status = if (errors.isEmpty()) {
                "Synced ${stats.artists} AI artists / ${stats.channels} channels" +
                    if (stats.allowArtists > 0) " · ${stats.allowArtists} verified human" else ""
            } else {
                "Synced with ${errors.size} warning(s) (kept previous cache for failed feeds)"
            }
            _feedStats.value = _feedStats.value.copy(lastStatus = status)
            engine.invalidateCache()
            return@withContext status
        }

        val errMsg = if (errors.isEmpty()) "No feed entries returned" else errors.joinToString("; ")
        val status = "Sync failed: $errMsg"
        _feedStats.value = _feedStats.value.copy(lastStatus = status)
        status
    }

    internal fun activeBlockFeedIndex(): FeedIndex = feedIndexRef.get()
    internal fun activeAllowFeedIndex(): FeedIndex = allowFeedIndexRef.get()

    internal fun setFeedCacheEntriesForTest(entriesBySource: Map<String, List<FeedEntry>>) {
        synchronized(feedBySource) {
            feedBySource.clear()
            feedBySource.putAll(entriesBySource)
        }
        rebuildFeedState(_policy.value, _feedStats.value.lastSyncedMs, _feedStats.value.lastStatus)
        engine.invalidateCache()
    }

    private fun rebuildFeedState(pol: PolicyConfig, lastSyncedMs: Long, lastStatus: String): FeedStats {
        val snapshot = synchronized(feedBySource) { feedBySource.toMap() }
        val blockMerged = mutableListOf<FeedEntry>()
        val allowMerged = mutableListOf<FeedEntry>()
        val sourceStats = mutableListOf<FeedSourceStat>()

        for ((desc, isCustom) in allDescriptors(pol)) {
            val enabled = !pol.disabledFeeds.contains(desc.id)
            val entries = snapshot[desc.id]
            val synced = snapshot.containsKey(desc.id)
            val (ac, cc) = if (entries != null) FeedIndex.countStats(entries) else (0 to 0)
            sourceStats.add(
                FeedSourceStat(
                    id = desc.id,
                    title = desc.title,
                    description = desc.description,
                    url = desc.url,
                    homepageUrl = desc.homepageUrl,
                    kind = desc.kind,
                    isCustom = isCustom,
                    enabled = enabled,
                    artistCount = ac,
                    channelCount = cc,
                    synced = synced
                )
            )
            if (enabled && entries != null) {
                if (desc.kind == FeedKind.HUMAN_ALLOWLIST) {
                    allowMerged.addAll(entries)
                } else {
                    blockMerged.addAll(entries)
                }
            }
        }

        val blockIdx = FeedIndex.fromEntries(blockMerged)
        val allowIdx = FeedIndex.fromEntries(allowMerged)
        feedIndexRef.set(blockIdx)
        allowFeedIndexRef.set(allowIdx)

        val stats = FeedStats(
            artists = blockIdx.artistCount,
            channels = blockIdx.channelCount,
            allowArtists = allowIdx.artistCount,
            lastSyncedMs = lastSyncedMs,
            lastStatus = lastStatus,
            sources = sourceStats
        )
        _feedStats.value = stats
        return stats
    }

    private fun allDescriptors(pol: PolicyConfig): List<Pair<FeedDescriptor, Boolean>> {
        val out = mutableListOf<Pair<FeedDescriptor, Boolean>>()
        for (d in FeedParser.defaultFeedCatalog) {
            out.add(d to false)
        }
        for (raw in pol.customFeedUrls) {
            val url = raw.trim()
            if (url.isEmpty()) continue
            val host = runCatching { URI(url).host }.getOrNull() ?: url
            out.add(
                FeedDescriptor(
                    id = customFeedId(url, FeedKind.AI_BLOCKLIST),
                    title = host,
                    description = url,
                    url = url,
                    homepageUrl = url,
                    format = "auto",
                    kind = FeedKind.AI_BLOCKLIST
                ) to true
            )
        }
        for (raw in pol.customAllowFeedUrls) {
            val url = raw.trim()
            if (url.isEmpty()) continue
            val host = runCatching { URI(url).host }.getOrNull() ?: url
            out.add(
                FeedDescriptor(
                    id = customFeedId(url, FeedKind.HUMAN_ALLOWLIST),
                    title = host,
                    description = url,
                    url = url,
                    homepageUrl = url,
                    format = "auto",
                    kind = FeedKind.HUMAN_ALLOWLIST
                ) to true
            )
        }
        return out
    }

    private fun readBounded(resp: okhttp3.Response, maxBytes: Long): String {
        val source = resp.body.source()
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

        internal fun customFeedId(url: String, kind: FeedKind): String {
            val prefix = if (kind == FeedKind.HUMAN_ALLOWLIST) "custom-allow-" else "custom-block-"
            return prefix + url.trim()
        }

        @Volatile
        private var instance: AppContainer? = null

        fun get(context: Context): AppContainer {
            return instance ?: synchronized(this) {
                instance ?: AppContainer(context).also { instance = it }
            }
        }
    }
}
