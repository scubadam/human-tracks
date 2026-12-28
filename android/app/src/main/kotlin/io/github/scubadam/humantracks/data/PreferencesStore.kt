package io.github.scubadam.humantracks.data

import android.content.Context
import android.util.Log
import androidx.core.util.AtomicFile
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.PolicyConfig
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.File

class PreferencesStore(context: Context) {
    private val prefs = context.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE)
    private val json = Json { ignoreUnknownKeys = true; prettyPrint = false }
    private val feedsFile = AtomicFile(File(context.filesDir, "feeds_by_source.json"))
    private val legacyFeedsFile = File(context.filesDir, "feeds_cache.json")
    private val historyFile = AtomicFile(File(context.filesDir, "history.json"))

    fun loadPolicy(): PolicyConfig {
        val raw = prefs.getString(KEY_POLICY, null) ?: return PolicyConfig()
        return runCatching { json.decodeFromString<PolicyConfig>(raw) }
            .onFailure { Log.w(TAG, "Failed to decode saved policy; using defaults", it) }
            .getOrDefault(PolicyConfig())
    }

    fun savePolicy(policy: PolicyConfig) {
        prefs.edit().putString(KEY_POLICY, json.encodeToString(policy)).apply()
    }

    fun loadFeedsBySource(): Map<String, List<FeedEntry>> {
        if (feedsFile.baseFile.exists()) {
            return runCatching {
                json.decodeFromString<Map<String, List<FeedEntry>>>(feedsFile.readFully().decodeToString())
            }.onFailure {
                Log.w(TAG, "Failed to read per-source feeds cache", it)
            }.getOrDefault(emptyMap())
        }
        if (legacyFeedsFile.exists()) {
            return runCatching {
                val list = json.decodeFromString<List<FeedEntry>>(legacyFeedsFile.readText())
                list.groupBy { it.feed }
            }.onFailure {
                Log.w(TAG, "Failed to migrate legacy feeds cache", it)
            }.getOrDefault(emptyMap())
        }
        return emptyMap()
    }

    fun saveFeedsBySource(bySource: Map<String, List<FeedEntry>>, syncedAtMs: Long) {
        writeAtomic(feedsFile, json.encodeToString(bySource))
        prefs.edit().putLong(KEY_FEEDS_SYNCED_AT, syncedAtMs).apply()
    }

    fun lastFeedsSyncMs(): Long = prefs.getLong(KEY_FEEDS_SYNCED_AT, 0L)

    fun loadHistory(): List<HistoryEntry> {
        if (!historyFile.baseFile.exists()) return emptyList()
        return runCatching {
            json.decodeFromString<List<HistoryEntry>>(historyFile.readFully().decodeToString())
        }.onFailure {
            Log.w(TAG, "Failed to read history cache", it)
        }.getOrDefault(emptyList())
    }

    fun saveHistory(entries: List<HistoryEntry>) {
        writeAtomic(historyFile, json.encodeToString(entries))
    }

    fun clearHistory() {
        runCatching {
            historyFile.delete()
        }.onFailure {
            Log.w(TAG, "Failed to delete history cache", it)
        }
    }

    private fun writeAtomic(target: AtomicFile, content: String) {
        var stream = runCatching { target.startWrite() }
            .onFailure { Log.w(TAG, "Failed to start atomic write for ${target.baseFile.name}", it) }
            .getOrNull() ?: return
        try {
            stream.write(content.encodeToByteArray())
            target.finishWrite(stream)
        } catch (err: Exception) {
            Log.w(TAG, "Atomic write failed for ${target.baseFile.name}", err)
            target.failWrite(stream)
        }
    }

    companion object {
        private const val TAG = "PreferencesStore"
        private const val KEY_POLICY = "policy_json"
        private const val KEY_FEEDS_SYNCED_AT = "feeds_synced_at_ms"
    }
}
