package io.github.scubadam.humantracks.data

import android.content.Context
import android.util.Log
import androidx.core.util.AtomicFile
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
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

    fun saveLastFeedsSyncMs(syncedAtMs: Long) {
        prefs.edit().putLong(KEY_FEEDS_SYNCED_AT, syncedAtMs).apply()
    }

    fun lastFeedsSyncMs(): Long = prefs.getLong(KEY_FEEDS_SYNCED_AT, 0L)

    fun isMigratedToSqlite(): Boolean = prefs.getBoolean(KEY_MIGRATED_SQLITE_V1, false)

    fun hasLegacyFiles(): Boolean =
        feedsFile.baseFile.exists() || legacyFeedsFile.exists() || historyFile.baseFile.exists()

    fun markMigratedToSqlite() {
        prefs.edit().putBoolean(KEY_MIGRATED_SQLITE_V1, true).apply()
    }

    /**
     * One-time migration from legacy JSON files (`feeds_by_source.json`, `feeds_cache.json`,
     * and `history.json`) into the indexed SQLite database, deleting migrated files to reclaim space.
     */
    fun migrateLegacyFilesIfPresent(db: HumanTracksDatabase, policy: PolicyConfig) {
        if (isMigratedToSqlite()) return

        val lastSync = lastFeedsSyncMs()
        if (feedsFile.baseFile.exists()) {
            val loaded = runCatching {
                json.decodeFromString<Map<String, List<FeedEntry>>>(feedsFile.readFully().decodeToString())
            }.onFailure {
                Log.w(TAG, "Failed to migrate feeds_by_source.json to SQLite", it)
            }.getOrNull()
            if (loaded != null) {
                for ((feedId, entries) in loaded) {
                    val kind = resolveFeedKind(feedId, policy)
                    db.replaceFeed(feedId, kind, entries, lastSync)
                }
                feedsFile.delete()
            }
        }
        if (legacyFeedsFile.exists()) {
            val loaded = runCatching {
                val list = json.decodeFromString<List<FeedEntry>>(legacyFeedsFile.readText())
                list.groupBy { it.feed }
            }.onFailure {
                Log.w(TAG, "Failed to migrate legacy feeds_cache.json to SQLite", it)
            }.getOrNull()
            if (loaded != null) {
                for ((feedId, entries) in loaded) {
                    val kind = resolveFeedKind(feedId, policy)
                    db.replaceFeed(feedId, kind, entries, lastSync)
                }
                legacyFeedsFile.delete()
            }
        }
        if (historyFile.baseFile.exists()) {
            val loaded = runCatching {
                json.decodeFromString<List<HistoryEntry>>(historyFile.readFully().decodeToString())
            }.onFailure {
                Log.w(TAG, "Failed to migrate history.json to SQLite", it)
            }.getOrNull()
            if (loaded != null) {
                // Legacy history stores newest-first; insert oldest-first so ORDER BY id DESC matches.
                for (entry in loaded.asReversed()) {
                    db.appendHistory(entry, policy.maxHistoryEntries.coerceAtLeast(1))
                }
                historyFile.delete()
            }
        }

        markMigratedToSqlite()
    }

    private fun resolveFeedKind(feedId: String, policy: PolicyConfig): FeedKind {
        if (feedId.startsWith("custom-allow-")) return FeedKind.HUMAN_ALLOWLIST
        val rawUrl = feedId.removePrefix("custom-block-")
        if (policy.customAllowFeedUrls.any { it.trim() == rawUrl }) return FeedKind.HUMAN_ALLOWLIST
        return FeedKind.AI_BLOCKLIST
    }

    companion object {
        private const val TAG = "PreferencesStore"
        private const val KEY_POLICY = "policy_json"
        private const val KEY_FEEDS_SYNCED_AT = "feeds_synced_at_ms"
        private const val KEY_MIGRATED_SQLITE_V1 = "migrated_json_to_sqlite_v1"
    }
}
