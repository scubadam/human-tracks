package io.github.scubadam.humantracks

import android.app.job.JobInfo
import android.app.job.JobScheduler
import android.content.ComponentName
import android.content.Context
import android.database.sqlite.SQLiteDatabase
import android.net.NetworkCapabilities
import android.os.Build
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import io.github.scubadam.humantracks.data.HumanTracksDatabase
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.VerdictResult
import io.github.scubadam.humantracks.engine.VerifiedHumanRecord
import io.github.scubadam.humantracks.service.FeedSyncJobService
import io.github.scubadam.humantracks.service.FeedSyncScheduler
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File

@RunWith(AndroidJUnit4::class)
class RealAndroidSystemAndDbInstrumentedTest {

    @Before
    fun setUp() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.apply {
            cancel(FeedSyncScheduler.SYNC_JOB_ID)
            cancel(TEST_JOB_ID)
        }
    }

    @After
    fun tearDown() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.apply {
            cancel(FeedSyncScheduler.SYNC_JOB_ID)
            cancel(TEST_JOB_ID)
        }
    }

    @Test
    fun realJobSchedulerAcceptsPersistedNetworkJobDirectly() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val scheduler = ctx.getSystemService(JobScheduler::class.java)
        assertNotNull("JobScheduler service unavailable", scheduler)
        try {
            val jobInfo = JobInfo.Builder(
                TEST_JOB_ID,
                ComponentName(ctx, FeedSyncJobService::class.java)
            )
                .setPeriodic(FeedSyncScheduler.SYNC_INTERVAL_MS)
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_UNMETERED)
                .setPersisted(true)
                .build()

            // Intentionally unguarded: missing ACCESS_NETWORK_STATE, RECEIVE_BOOT_COMPLETED, or BIND_JOB_SERVICE
            // throws SecurityException/IllegalArgumentException directly on Android 14+ (API 34+).
            val result = scheduler!!.schedule(jobInfo)
            assertEquals(JobScheduler.RESULT_SUCCESS, result)

            val pending = scheduler.getPendingJob(TEST_JOB_ID)
            assertNotNull("Expected scheduled test job", pending)
            assertTrue("Expected persisted test job", pending!!.isPersisted)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                assertTrue(
                    "Expected unmetered network constraint",
                    pending.requiredNetwork?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED) == true
                )
            }
        } finally {
            scheduler?.cancel(TEST_JOB_ID)
        }
    }

    @Test
    fun realAndroidSqliteWalIndexesAndPersistence() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val dbName = "inst_test_db.db"
        ctx.deleteDatabase(dbName)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            val mode = db.readableDatabase.rawQuery("PRAGMA journal_mode", null).use { cur ->
                if (cur.moveToFirst()) cur.getString(0) else ""
            }
            assertEquals("wal", mode.lowercase())

            val artistPlan = explainQueryPlan(
                db,
                HumanTracksDatabase.LOOKUP_ARTIST_SQL,
                arrayOf("AI_BLOCKLIST", "emulator synth", "6")
            )
            assertFalse("LookupArtist scanned feed_entries: $artistPlan", artistPlan.contains("SCAN feed_entries"))
            assertTrue("LookupArtist missed idx_feed_entries_artist: $artistPlan", artistPlan.contains("USING INDEX idx_feed_entries_artist"))

            val channelPlan = explainQueryPlan(
                db,
                HumanTracksDatabase.LOOKUP_CHANNEL_SQL,
                arrayOf(
                    "AI_BLOCKLIST", "UC0000000000000000000011", "6",
                    "AI_BLOCKLIST", "UC0000000000000000000011", "6"
                )
            )
            assertFalse("LookupChannel scanned feed_entries: $channelPlan", channelPlan.contains("SCAN feed_entries"))
            assertTrue("LookupChannel missed idx_feed_entries_channel: $channelPlan", channelPlan.contains("USING INDEX idx_feed_entries_channel"))
            assertTrue("LookupChannel missed idx_feed_entries_handle: $channelPlan", channelPlan.contains("USING INDEX idx_feed_entries_handle"))

            // Insert and overwrite via INSERT OR REPLACE on real device SQLite.
            db.replaceFeed(
                "feed-a",
                FeedKind.AI_BLOCKLIST,
                listOf(FeedEntry("feed-a", name = "Emulator Synth", channelId = "UC0000000000000000000011", score = 5)),
                1000L
            )
            db.replaceFeed(
                "feed-a",
                FeedKind.AI_BLOCKLIST,
                listOf(FeedEntry("feed-a", name = "Emulator Synth", channelId = "UC0000000000000000000011", score = 8)),
                2000L
            )
            db.replaceFeed(
                "feed-b",
                FeedKind.AI_BLOCKLIST,
                listOf(FeedEntry("feed-b", name = "Emulator Synth", score = 10)),
                2500L
            )

            val cache = db.asVerdictCacheStore()
            cache.put(
                "verdict",
                "emulator synth",
                VerdictResult("Emulator Synth", "T1", "ALLOW", "none", "verified_human_footprint", listOf("mb")),
                nowMs = 1_000L,
                ttlMs = 10_000L
            )
            cache.put(
                "verdict",
                "emulator synth",
                VerdictResult("Emulator Synth", "T2", "SKIP", "skip_only", "community_blocklist_artist", listOf("bl")),
                nowMs = 2_000L,
                ttlMs = 10_000L
            )

            db.appendHistory(HistoryEntry(100L, "pkg", "Old", "T0", "ALLOW", "r", false), maxEntries = 2)
            db.appendHistory(HistoryEntry(200L, "pkg", "Mid", "T1", "SKIP", "r", true), maxEntries = 2)
            db.appendHistory(HistoryEntry(300L, "pkg", "New", "T2", "ALLOW", "r", false), maxEntries = 2)

            val verifiedStore = db.asVerifiedHumanStore()
            verifiedStore.put(
                VerifiedHumanRecord(
                    artistKey = "verified duo",
                    artistName = "Verified Duo",
                    mbid = "mb-emu",
                    earliestYear = 2025,
                    hasHumanLinks = true,
                    source = "musicbrainz",
                    reason = "verified MusicBrainz artist with trusted human music profile",
                    verifiedAtMs = 4_000L
                )
            )

            db.close()
            db = HumanTracksDatabase(ctx, dbName)

            val top = db.lookupArtist(FeedKind.AI_BLOCKLIST, "Emulator Synth", 1, emptySet())
            assertEquals("feed-b", top?.feed)
            val fallback = db.lookupArtist(FeedKind.AI_BLOCKLIST, "Emulator Synth", 1, setOf("feed-b"))
            assertEquals("feed-a", fallback?.feed)
            assertEquals(8, fallback?.score)
            assertEquals(
                "community_blocklist_artist",
                db.asVerdictCacheStore().get("verdict", "emulator synth", nowMs = 3_000L, ttlMs = 10_000L)?.matchedRule
            )
            assertEquals(listOf("New", "Mid"), db.loadHistory(10).map { it.artist })

            val reopenedVerified = db.asVerifiedHumanStore()
            assertEquals(1, reopenedVerified.count())
            assertTrue(reopenedVerified.get("verified duo")?.hasHumanLinks == true)
            reopenedVerified.clear()
            assertEquals(0, reopenedVerified.count())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun realAndroidAsyncLegacyJsonMigrationDoesNotBlockMainThread() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val json = Json { encodeDefaults = true }
        val feedsFile = File(ctx.filesDir, "feeds_by_source.json")
        val historyFile = File(ctx.filesDir, "history.json")
        try {
            feedsFile.writeText(
                json.encodeToString(
                    mapOf(
                        "mankidev-aimusic" to listOf(
                            FeedEntry("mankidev-aimusic", name = "Emulator Legacy Bot", channelId = "UC0000000000000000000088", score = 9)
                        )
                    )
                )
            )
            historyFile.writeText(
                json.encodeToString(
                    listOf(HistoryEntry(1500L, "pkg", "Legacy Device Act", "Track 1", "ALLOW", "r", false))
                )
            )

            lateinit var container: AppContainer
            InstrumentationRegistry.getInstrumentation().runOnMainSync {
                container = AppContainer.get(ctx)
            }

            val deadline = System.currentTimeMillis() + 10_000L
            while (System.currentTimeMillis() < deadline &&
                (!container.store.isMigratedToSqlite() || container.feedStats.value.artists != 1)
            ) {
                Thread.sleep(50)
            }

            assertTrue("Legacy migration flag was not set", container.store.isMigratedToSqlite())
            assertFalse("feeds_by_source.json should be deleted", feedsFile.exists())
            assertFalse("history.json should be deleted", historyFile.exists())
            assertEquals(1, container.feedStats.value.artists)
            assertEquals(1, container.history.value.size)
            assertNotNull(container.db.lookupArtist(FeedKind.AI_BLOCKLIST, "Emulator Legacy Bot", 6, emptySet()))
            assertNull(container.db.lookupArtist(FeedKind.HUMAN_ALLOWLIST, "Emulator Legacy Bot", 1, emptySet()))
        } finally {
            feedsFile.delete()
            historyFile.delete()
        }
    }

    @Test
    fun realAndroidSqliteV2ToV3PurgesStalePostCutoffVerifiedHumans() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val upgradeDbName = "inst_test_upgrade_v2_to_v3.db"
        ctx.deleteDatabase(upgradeDbName)
        val dbFile = ctx.getDatabasePath(upgradeDbName)
        dbFile.parentFile?.mkdirs()
        val rawV2 = SQLiteDatabase.openOrCreateDatabase(dbFile, null)
        try {
            rawV2.execSQL(
                "CREATE TABLE feed_sources (feed_id TEXT PRIMARY KEY, kind TEXT NOT NULL, artist_count INTEGER NOT NULL, channel_count INTEGER NOT NULL, last_sync_ms INTEGER NOT NULL)"
            )
            rawV2.execSQL(
                "CREATE TABLE feed_entries (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id TEXT NOT NULL, kind TEXT NOT NULL, artist_key TEXT NOT NULL, channel_key TEXT NOT NULL, handle_key TEXT NOT NULL, name TEXT NOT NULL, channel_id TEXT NOT NULL, handle TEXT NOT NULL, score INTEGER NOT NULL)"
            )
            rawV2.execSQL(
                "CREATE TABLE verdict_cache (namespace TEXT NOT NULL, cache_key TEXT NOT NULL, verdict_json TEXT NOT NULL, cached_at_ms INTEGER NOT NULL, PRIMARY KEY (namespace, cache_key))"
            )
            rawV2.execSQL(
                "CREATE TABLE history (id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL, package_name TEXT NOT NULL, artist TEXT NOT NULL, title TEXT NOT NULL, verdict TEXT NOT NULL, matched_rule TEXT NOT NULL, skipped INTEGER NOT NULL)"
            )
            rawV2.execSQL(
                "CREATE TABLE verified_humans (artist_key TEXT PRIMARY KEY, artist_name TEXT NOT NULL, mbid TEXT NOT NULL, earliest_year INTEGER NOT NULL, has_human_links INTEGER NOT NULL, source TEXT NOT NULL, reason TEXT NOT NULL, verified_at_ms INTEGER NOT NULL)"
            )
            rawV2.execSQL("INSERT INTO verified_humans VALUES ('portishead', 'Portishead', 'mb-p', 1991, 0, 'musicbrainz', 'since 1991', 1000)")
            rawV2.execSQL("INSERT INTO verified_humans VALUES ('undated wiki', 'Undated Wiki', 'mb-u', 0, 1, 'musicbrainz', 'wiki', 2000)")
            rawV2.execSQL("INSERT INTO verified_humans VALUES ('post cutoff', 'Post Cutoff', 'mb-x', 2025, 1, 'musicbrainz', 'wiki', 3000)")
            rawV2.execSQL("INSERT INTO verified_humans VALUES ('remote human', 'Remote Human', '', 0, 0, 'remote_server', 'remote', 4000)")
            rawV2.execSQL("INSERT INTO verdict_cache VALUES ('homonym', '2023|stale', '{}', 5000)")
            rawV2.version = 2
        } finally {
            rawV2.close()
        }

        val upgraded = HumanTracksDatabase(ctx, upgradeDbName)
        try {
            assertEquals(3, upgraded.readableDatabase.version)
            val verified = upgraded.asVerifiedHumanStore()
            assertEquals(2, verified.count())
            assertNotNull(verified.get("portishead"))
            assertNotNull(verified.get("remote human"))
            assertNull(verified.get("undated wiki"))
            assertNull(verified.get("post cutoff"))
            val cacheCount = upgraded.readableDatabase.rawQuery("SELECT COUNT(*) FROM verdict_cache", null).use { cur ->
                if (cur.moveToFirst()) cur.getInt(0) else -1
            }
            assertEquals(0, cacheCount)
        } finally {
            upgraded.close()
            ctx.deleteDatabase(upgradeDbName)
        }
    }

    private fun explainQueryPlan(db: HumanTracksDatabase, query: String, args: Array<String>): String {
        val lines = mutableListOf<String>()
        db.readableDatabase.rawQuery("EXPLAIN QUERY PLAN $query", args).use { cur ->
            while (cur.moveToNext()) {
                lines.add(cur.getString(3))
            }
        }
        return lines.joinToString(" | ")
    }

    companion object {
        private const val TEST_JOB_ID = 2499
    }
}
