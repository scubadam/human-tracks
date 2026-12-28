package io.github.scubadam.humantracks.data

import android.content.Context
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.PolicyConfig
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.io.File

class PreferencesStore(context: Context) {
    private val prefs = context.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE)
    private val json = Json { ignoreUnknownKeys = true; prettyPrint = false }
    private val feedsFile = File(context.filesDir, "feeds_cache.json")
    private val historyFile = File(context.filesDir, "history.json")

    fun loadPolicy(): PolicyConfig {
        val raw = prefs.getString(KEY_POLICY, null) ?: return PolicyConfig()
        return runCatching { json.decodeFromString<PolicyConfig>(raw) }.getOrDefault(PolicyConfig())
    }

    fun savePolicy(policy: PolicyConfig) {
        prefs.edit().putString(KEY_POLICY, json.encodeToString(policy)).apply()
    }

    fun loadFeedEntries(): List<FeedEntry> {
        if (!feedsFile.exists()) return emptyList()
        return runCatching {
            json.decodeFromString<List<FeedEntry>>(feedsFile.readText())
        }.getOrDefault(emptyList())
    }

    fun saveFeedEntries(entries: List<FeedEntry>, syncedAtMs: Long) {
        runCatching {
            feedsFile.writeText(json.encodeToString(entries))
            prefs.edit().putLong(KEY_FEEDS_SYNCED_AT, syncedAtMs).apply()
        }
    }

    fun lastFeedsSyncMs(): Long = prefs.getLong(KEY_FEEDS_SYNCED_AT, 0L)

    fun loadHistory(): List<HistoryEntry> {
        if (!historyFile.exists()) return emptyList()
        return runCatching {
            json.decodeFromString<List<HistoryEntry>>(historyFile.readText())
        }.getOrDefault(emptyList())
    }

    fun saveHistory(entries: List<HistoryEntry>) {
        runCatching {
            historyFile.writeText(json.encodeToString(entries))
        }
    }

    fun clearHistory() {
        runCatching {
            if (historyFile.exists()) historyFile.delete()
        }
    }

    companion object {
        private const val KEY_POLICY = "policy_json"
        private const val KEY_FEEDS_SYNCED_AT = "feeds_synced_at_ms"
    }
}
