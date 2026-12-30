package io.github.scubadam.humantracks.data

import android.content.Context
import android.database.sqlite.SQLiteDatabase
import androidx.test.core.app.ApplicationProvider
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.VerdictResult
import io.github.scubadam.humantracks.engine.VerifiedHumanRecord
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import java.io.File

@RunWith(RobolectricTestRunner::class)
class HumanTracksDatabaseTest {

    @Test
    fun walModeAndExplainQueryPlanUsePartialCompositeIndexes() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_plan.db"
        ctx.deleteDatabase(dbName)
        val db = HumanTracksDatabase(ctx, dbName)
        try {
            val sqlDb = db.readableDatabase
            val journalMode = sqlDb.rawQuery("PRAGMA journal_mode", null).use { cur ->
                if (cur.moveToFirst()) cur.getString(0) else ""
            }
            assertEquals("wal", journalMode.lowercase())
            val busyTimeout = sqlDb.rawQuery("PRAGMA busy_timeout", null).use { cur ->
                if (cur.moveToFirst()) cur.getInt(0) else -1
            }
            assertTrue("Expected busy_timeout >= 2500, got $busyTimeout", busyTimeout >= 2500)

            val artistPlan = explainQueryPlan(
                db,
                HumanTracksDatabase.LOOKUP_ARTIST_SQL,
                arrayOf("AI_BLOCKLIST", "synth act", "6")
            )
            assertFalse("LookupArtist unexpectedly scanned feed_entries: $artistPlan", artistPlan.contains("SCAN feed_entries"))
            assertTrue("LookupArtist did not use idx_feed_entries_artist: $artistPlan", artistPlan.contains("USING INDEX idx_feed_entries_artist"))

            val channelPlan = explainQueryPlan(
                db,
                HumanTracksDatabase.LOOKUP_CHANNEL_SQL,
                arrayOf(
                    "AI_BLOCKLIST", "UC0000000000000000000011", "6",
                    "AI_BLOCKLIST", "UC0000000000000000000011", "6"
                )
            )
            assertFalse("LookupChannel unexpectedly scanned feed_entries: $channelPlan", channelPlan.contains("SCAN feed_entries"))
            assertTrue("LookupChannel did not use idx_feed_entries_channel: $channelPlan", channelPlan.contains("USING INDEX idx_feed_entries_channel"))
            assertTrue("LookupChannel did not use idx_feed_entries_handle: $channelPlan", channelPlan.contains("USING INDEX idx_feed_entries_handle"))
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun lookupPrecedenceNormalizationCrossColumnUnionAndPersistence() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_lookup.db"
        ctx.deleteDatabase(dbName)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            db.replaceFeed(
                "feed-a",
                FeedKind.AI_BLOCKLIST,
                listOf(
                    FeedEntry("feed-a", name = "Overlap   Act - Topic", channelId = "UCAAAAAAAAAAAAAAAAAAAAAA", score = 4),
                    FeedEntry("feed-a", name = "Handle Act", handle = "@MixedCaseHandle", score = 8),
                    FeedEntry("feed-a", name = "Shared Handle Low", channelId = "@SharedHandle", score = 5)
                ),
                1000L
            )
            db.replaceFeed(
                "feed-b",
                FeedKind.AI_BLOCKLIST,
                listOf(
                    FeedEntry("feed-b", name = "overlap act", channelId = "UCAAAAAAAAAAAAAAAAAAAAAA", score = 9)
                ),
                2000L
            )
            db.replaceFeed(
                "feed-c",
                FeedKind.AI_BLOCKLIST,
                listOf(
                    FeedEntry("feed-c", name = "Shared Handle High", handle = "@SharedHandle", score = 9)
                ),
                3000L
            )
            db.replaceFeed(
                "custom-allow-verified",
                FeedKind.HUMAN_ALLOWLIST,
                listOf(
                    FeedEntry("custom-allow-verified", name = "Real Human Band", score = 10)
                ),
                4000L
            )

            // Highest score wins across overlapping feeds; normalization & case rules hold.
            val top = db.lookupArtist(FeedKind.AI_BLOCKLIST, "Overlap Act - Topic", 6, emptySet())
            assertNotNull(top)
            assertEquals("feed-b", top!!.feed)
            assertEquals(9, top.score)
            assertNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "UCaaaaaaaaaaaaaaaaaaaaaa", 1, emptySet()))
            assertNotNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "UCAAAAAAAAAAAAAAAAAAAAAA", 6, emptySet()))
            assertNotNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "@mixedcasehandle", 1, emptySet()))

            // Cross-column UNION ALL sorts by score DESC, id DESC and honors disabledFeeds fallback.
            val sharedTop = db.lookupChannel(FeedKind.AI_BLOCKLIST, "@sharedhandle", 1, emptySet())
            assertNotNull(sharedTop)
            assertEquals("feed-c", sharedTop!!.feed)
            assertEquals(9, sharedTop.score)

            val sharedFallback = db.lookupChannel(FeedKind.AI_BLOCKLIST, "@sharedhandle", 1, setOf("feed-c"))
            assertNotNull(sharedFallback)
            assertEquals("feed-a", sharedFallback!!.feed)
            assertEquals(5, sharedFallback.score)

            // Disabling feed-b falls back cleanly to feed-a and respects minScore.
            val fallback = db.lookupArtist(FeedKind.AI_BLOCKLIST, "Overlap Act", 1, setOf("feed-b"))
            assertNotNull(fallback)
            assertEquals("feed-a", fallback!!.feed)
            assertEquals(4, fallback.score)
            assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Overlap Act", 5, setOf("feed-b")))

            // AI_BLOCKLIST and HUMAN_ALLOWLIST stay strictly separated.
            assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Real Human Band", 1, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.HUMAN_ALLOWLIST, "Real Human Band", 1, emptySet()))

            assertEquals(4 to 3, db.activeTotals(FeedKind.AI_BLOCKLIST, emptySet()))
            assertEquals(4 to 3, db.activeTotals(FeedKind.AI_BLOCKLIST, setOf("feed-b")))
            assertEquals(3 to 3, db.activeTotals(FeedKind.AI_BLOCKLIST, setOf("feed-c")))
            assertEquals(0 to 0, db.activeTotals(FeedKind.AI_BLOCKLIST, setOf("feed-a", "feed-b", "feed-c")))

            // Reopen DB to confirm persistence.
            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            assertNotNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "UCAAAAAAAAAAAAAAAAAAAAAA", 6, emptySet()))
            assertNotNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "@sharedhandle", 9, emptySet()))
            assertEquals(4, db.loadFeedSourceMeta().size)
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun replaceFeedOverwriteDeleteFeedAndClearAllFeeds() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_replace_delete.db"
        ctx.deleteDatabase(dbName)
        val db = HumanTracksDatabase(ctx, dbName)
        try {
            db.replaceFeed(
                "feed-a",
                FeedKind.AI_BLOCKLIST,
                listOf(FeedEntry("feed-a", name = "Old Alpha", channelId = "UC0000000000000000000001", score = 8)),
                1000L
            )
            db.replaceFeed(
                "feed-b",
                FeedKind.AI_BLOCKLIST,
                listOf(FeedEntry("feed-b", name = "Keep Beta", channelId = "UC0000000000000000000002", score = 9)),
                1500L
            )

            // Replace feed-a including a blank entry (must be skipped in counts and table).
            db.replaceFeed(
                "feed-a",
                FeedKind.AI_BLOCKLIST,
                listOf(
                    FeedEntry("feed-a", name = "New Alpha One", channelId = "UC0000000000000000000003", score = 7),
                    FeedEntry("feed-a", name = "New Alpha Two", score = 6),
                    FeedEntry("feed-a", name = "", channelId = "", handle = "", score = 10)
                ),
                2000L
            )
            assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Old Alpha", 1, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "New Alpha One", 1, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "New Alpha Two", 1, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Keep Beta", 1, emptySet()))
            val metaA = db.loadFeedSourceMeta()["feed-a"]
            assertNotNull(metaA)
            assertEquals(2, metaA!!.artistCount)
            assertEquals(1, metaA.channelCount)
            assertEquals(2000L, metaA.lastSyncMs)

            // Delete feed-a; feed-b remains intact.
            db.deleteFeed("feed-a")
            assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "New Alpha One", 1, emptySet()))
            assertNull(db.loadFeedSourceMeta()["feed-a"])
            assertNotNull(db.loadFeedSourceMeta()["feed-b"])
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Keep Beta", 1, emptySet()))

            // Clear all feeds empties both entries and source metadata.
            db.clearAllFeeds()
            assertTrue(db.loadFeedSourceMeta().isEmpty())
            assertEquals(0 to 0, db.activeTotals(FeedKind.AI_BLOCKLIST, emptySet()))
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun largeBatchInsertAndIndexedLookupPerformance() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_bulk.db"
        ctx.deleteDatabase(dbName)
        val db = HumanTracksDatabase(ctx, dbName)
        try {
            val total = 10_000
            val entries = List(total) { i ->
                FeedEntry(
                    feed = "bulk-feed",
                    name = "Synthetic Artist $i",
                    channelId = "UC" + "%022d".format(i),
                    score = (i % 10) + 1
                )
            }
            db.replaceFeed("bulk-feed", FeedKind.AI_BLOCKLIST, entries, 5000L)

            val meta = db.loadFeedSourceMeta()["bulk-feed"]
            assertNotNull(meta)
            assertEquals(total, meta!!.artistCount)
            assertEquals(total, meta.channelCount)
            assertEquals(total to total, db.activeTotals(FeedKind.AI_BLOCKLIST, emptySet()))

            // Warm up SQLite page cache.
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Synthetic Artist 0", 1, emptySet()))
            assertNotNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "UC" + "%022d".format(0), 1, emptySet()))

            val startNs = System.nanoTime()
            for (step in 0 until 100) {
                val idx = (step * 99) % total
                if (step % 5 == 0) {
                    assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Missing Artist $step", 1, emptySet()))
                    assertNull(db.lookupChannel(FeedKind.AI_BLOCKLIST, "UC" + "%022d".format(total + step), 1, emptySet()))
                } else {
                    val artistHit = db.lookupArtist(FeedKind.AI_BLOCKLIST, "Synthetic Artist $idx", 1, emptySet())
                    assertNotNull(artistHit)
                    assertEquals("Synthetic Artist $idx", artistHit!!.name)
                    val channelHit = db.lookupChannel(FeedKind.AI_BLOCKLIST, "UC" + "%022d".format(idx), 1, emptySet())
                    assertNotNull(channelHit)
                    assertEquals("UC" + "%022d".format(idx), channelHit!!.channelId)
                }
            }
            val elapsedMs = (System.nanoTime() - startNs) / 1_000_000L
            assertTrue("200 indexed lookups took ${elapsedMs}ms (expected < 2000ms)", elapsedMs < 2_000L)
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun verdictCacheNamespaceIsolationOverwriteStaleSweepAndCorruptJsonResilience() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_cache.db"
        ctx.deleteDatabase(dbName)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            val cache = db.asVerdictCacheStore()
            val verdictA = VerdictResult("Shared Act", "T1", "ALLOW", "none", "verified_human_footprint", listOf("mb"))
            val verdictB = VerdictResult("Shared Act", "T1", "SKIP", "skip_next", "community_blocklist_artist", listOf("bl"))
            val verdictUpdated = VerdictResult("Shared Act", "T2", "ALLOW", "none", "protected_human_homonym", listOf("mb2"))

            cache.put("verdict", "shared key", verdictA, nowMs = 1_000L, ttlMs = 5_000L)
            cache.put("homonym", "shared key", verdictB, nowMs = 1_000L, ttlMs = 5_000L)

            assertEquals("verified_human_footprint", cache.get("verdict", "shared key", nowMs = 2_000L, ttlMs = 5_000L)?.matchedRule)
            assertEquals("community_blocklist_artist", cache.get("homonym", "shared key", nowMs = 2_000L, ttlMs = 5_000L)?.matchedRule)
            assertNull(cache.get("verdict", "shared key", nowMs = 7_000L, ttlMs = 5_000L))

            // Overwrite existing key and persist across reopen.
            cache.put("verdict", "shared key", verdictUpdated, nowMs = 2_500L, ttlMs = 5_000L)
            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            val reopenedCache = db.asVerdictCacheStore()
            assertEquals(
                "protected_human_homonym",
                reopenedCache.get("verdict", "shared key", nowMs = 3_000L, ttlMs = 5_000L)?.matchedRule
            )

            // Putting a fresh entry sweeps expired rows (cached_at_ms < nowMs - ttlMs).
            reopenedCache.put("verdict", "fresh key", verdictA, nowMs = 10_000L, ttlMs = 5_000L)
            val countAfterSweep = db.readableDatabase.rawQuery("SELECT COUNT(*) FROM verdict_cache", null).use { cur ->
                if (cur.moveToFirst()) cur.getInt(0) else -1
            }
            assertEquals(1, countAfterSweep)

            // Corrupt JSON payload safely returns null instead of throwing.
            db.writableDatabase.execSQL(
                "INSERT INTO verdict_cache (namespace, cache_key, verdict_json, cached_at_ms) VALUES (?, ?, ?, ?)",
                arrayOf<Any>("verdict", "corrupt key", "{not-json", 10_000L)
            )
            assertNull(reopenedCache.get("verdict", "corrupt key", nowMs = 10_500L, ttlMs = 5_000L))

            reopenedCache.clear()
            val countAfterClear = db.readableDatabase.rawQuery("SELECT COUNT(*) FROM verdict_cache", null).use { cur ->
                if (cur.moveToFirst()) cur.getInt(0) else -1
            }
            assertEquals(0, countAfterClear)
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun historyRingBufferLimitsAndClearPersist() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_history.db"
        ctx.deleteDatabase(dbName)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            db.appendHistory(HistoryEntry(50L, "pkg", "Ignored", "T0", "ALLOW", "r0", false), maxEntries = 0)
            assertTrue(db.loadHistory(10).isEmpty())

            db.appendHistory(HistoryEntry(100L, "pkg", "First", "T1", "ALLOW", "r1", false), maxEntries = 3)
            db.appendHistory(HistoryEntry(200L, "pkg", "Second", "T2", "SKIP", "r2", true), maxEntries = 3)
            db.appendHistory(HistoryEntry(300L, "pkg", "Third", "T3", "ALLOW", "r3", false), maxEntries = 3)
            db.appendHistory(HistoryEntry(400L, "pkg", "Fourth", "T4", "SKIP", "r4", true), maxEntries = 3)

            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            assertEquals(listOf("Fourth", "Third", "Second"), db.loadHistory(10).map { it.artist })
            assertEquals(listOf("Fourth", "Third"), db.loadHistory(2).map { it.artist })
            assertEquals(listOf("Fourth", "Third", "Second"), db.loadHistory(0).map { it.artist })

            db.clearHistory()
            assertTrue(db.loadHistory(10).isEmpty())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }

    @Test
    fun migratesLegacyFeedsBySourceAndHistoryJsonAndIsIdempotent() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_migrate_v2.db"
        ctx.deleteDatabase(dbName)
        val json = Json { encodeDefaults = true }
        val feedsFile = File(ctx.filesDir, "feeds_by_source.json")
        val historyFile = File(ctx.filesDir, "history.json")
        val prefs = ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE)
        prefs.edit().remove("migrated_json_to_sqlite_v1").commit()

        val db = HumanTracksDatabase(ctx, dbName)
        try {
            val legacyFeeds = mapOf(
                "mankidev-aimusic" to listOf(
                    FeedEntry("mankidev-aimusic", name = "Legacy Bot", channelId = "UC0000000000000000000099", score = 9)
                ),
                "custom-allow-https://example.org/humans.txt" to listOf(
                    FeedEntry("custom-allow-https://example.org/humans.txt", name = "Legacy Human", score = 10)
                )
            )
            feedsFile.writeText(json.encodeToString(legacyFeeds))
            val legacyHistory = listOf(
                HistoryEntry(2000L, "pkg", "Newest Legacy", "T2", "ALLOW", "r", false),
                HistoryEntry(1000L, "pkg", "Older Legacy", "T1", "SKIP", "r", true)
            )
            historyFile.writeText(json.encodeToString(legacyHistory))

            val store = PreferencesStore(ctx)
            store.migrateLegacyFilesIfPresent(db, PolicyConfig())

            assertFalse("feeds_by_source.json should be deleted after migration", feedsFile.exists())
            assertFalse("history.json should be deleted after migration", historyFile.exists())
            assertTrue(store.isMigratedToSqlite())
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Legacy Bot - Topic", 6, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.HUMAN_ALLOWLIST, "Legacy Human", 1, emptySet()))
            assertEquals(listOf("Newest Legacy", "Older Legacy"), db.loadHistory(10).map { it.artist })

            // Re-creating legacy file after migration flag is set must be a no-op.
            feedsFile.writeText(
                json.encodeToString(
                    mapOf("mankidev-aimusic" to listOf(FeedEntry("mankidev-aimusic", name = "Sentinel Bot", score = 10)))
                )
            )
            store.migrateLegacyFilesIfPresent(db, PolicyConfig())
            assertNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Sentinel Bot", 1, emptySet()))
            assertTrue(feedsFile.exists())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
            feedsFile.delete()
            historyFile.delete()
        }
    }

    @Test
    fun migratesLegacyFlatFeedsCacheJsonAndSurvivesCorruptJson() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_migrate_v1.db"
        ctx.deleteDatabase(dbName)
        val json = Json { encodeDefaults = true }
        val legacyFlatFile = File(ctx.filesDir, "feeds_cache.json")
        val feedsFile = File(ctx.filesDir, "feeds_by_source.json")
        val historyFile = File(ctx.filesDir, "history.json")
        val prefs = ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE)
        prefs.edit().remove("migrated_json_to_sqlite_v1").commit()

        val db = HumanTracksDatabase(ctx, dbName)
        try {
            val allowUrl = "https://example.org/verified.txt"
            val flatEntries = listOf(
                FeedEntry("mankidev-aimusic", name = "Flat AI Act", channelId = "UC0000000000000000000044", score = 9),
                FeedEntry(allowUrl, name = "Flat Human Act", score = 10)
            )
            legacyFlatFile.writeText(json.encodeToString(flatEntries))

            val store = PreferencesStore(ctx)
            store.migrateLegacyFilesIfPresent(db, PolicyConfig(customAllowFeedUrls = listOf(allowUrl)))

            assertFalse("feeds_cache.json should be deleted after migration", legacyFlatFile.exists())
            assertTrue(store.isMigratedToSqlite())
            assertNotNull(db.lookupArtist(FeedKind.AI_BLOCKLIST, "Flat AI Act", 6, emptySet()))
            assertNotNull(db.lookupArtist(FeedKind.HUMAN_ALLOWLIST, "Flat Human Act", 1, emptySet()))

            // Subcase B: corrupt legacy JSON must not throw and must leave unreadable files intact.
            prefs.edit().remove("migrated_json_to_sqlite_v1").commit()
            feedsFile.writeText("{broken")
            historyFile.writeText("{broken")
            store.migrateLegacyFilesIfPresent(db, PolicyConfig())

            assertTrue(feedsFile.exists())
            assertTrue(historyFile.exists())
            assertTrue(store.isMigratedToSqlite())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
            legacyFlatFile.delete()
            feedsFile.delete()
            historyFile.delete()
        }
    }

    @Test
    fun verifiedHumansTablePersistsAcrossReopenAndUpgradesFromV1() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_verified_humans.db"
        val upgradeDbName = "test_db_upgrade_v1.db"
        ctx.deleteDatabase(dbName)
        ctx.deleteDatabase(upgradeDbName)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            val store = db.asVerifiedHumanStore()
            assertEquals(0, store.count())

            // Pre-2023 verified human
            store.put(
                VerifiedHumanRecord(
                    artistKey = "pre ai band",
                    artistName = "Pre AI Band",
                    mbid = "mb-pre",
                    earliestYear = 2005,
                    hasHumanLinks = false,
                    source = "musicbrainz",
                    reason = "verified MusicBrainz artist since 2005",
                    verifiedAtMs = 1000L
                )
            )
            // Post-2023 trusted-profile verified human
            store.put(
                VerifiedHumanRecord(
                    artistKey = "new indie duo",
                    artistName = "New Indie Duo",
                    mbid = "mb-new",
                    earliestYear = 2025,
                    hasHumanLinks = true,
                    source = "musicbrainz",
                    reason = "verified MusicBrainz artist with trusted human music profile",
                    verifiedAtMs = 2000L
                )
            )
            assertEquals(2, store.count())

            // Overwrite via INSERT OR REPLACE
            store.put(
                VerifiedHumanRecord(
                    artistKey = "new indie duo",
                    artistName = "New Indie Duo",
                    mbid = "mb-new-2",
                    earliestYear = 2024,
                    hasHumanLinks = true,
                    source = "musicbrainz",
                    reason = "updated trusted human profile",
                    verifiedAtMs = 3000L
                )
            )
            assertEquals(2, store.count())

            // Blank artistKey safety: put is ignored and get returns null.
            store.put(VerifiedHumanRecord("", "Blank"))
            assertEquals(2, store.count())
            assertNull(store.get(""))

            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            val reopened = db.asVerifiedHumanStore()
            assertEquals(2, reopened.count())
            assertEquals(2005, reopened.get("pre ai band")?.earliestYear)
            assertEquals("mb-new-2", reopened.get("new indie duo")?.mbid)
            assertEquals(true, reopened.get("new indie duo")?.hasHumanLinks)
            assertEquals("updated trusted human profile", reopened.get("new indie duo")?.reason)

            reopened.clear()
            assertEquals(0, reopened.count())
            assertNull(reopened.get("pre ai band"))

            // Simulate an existing v1 database without verified_humans table and upgrade to v2.
            val v1File = ctx.getDatabasePath(upgradeDbName)
            v1File.parentFile?.mkdirs()
            val rawV1 = SQLiteDatabase.openOrCreateDatabase(v1File, null)
            try {
                rawV1.execSQL(
                    "CREATE TABLE feed_sources (feed_id TEXT PRIMARY KEY, kind TEXT NOT NULL, artist_count INTEGER NOT NULL, channel_count INTEGER NOT NULL, last_sync_ms INTEGER NOT NULL)"
                )
                rawV1.execSQL(
                    "CREATE TABLE feed_entries (id INTEGER PRIMARY KEY AUTOINCREMENT, feed_id TEXT NOT NULL, kind TEXT NOT NULL, artist_key TEXT NOT NULL, channel_key TEXT NOT NULL, handle_key TEXT NOT NULL, name TEXT NOT NULL, channel_id TEXT NOT NULL, handle TEXT NOT NULL, score INTEGER NOT NULL)"
                )
                rawV1.execSQL(
                    "CREATE TABLE verdict_cache (namespace TEXT NOT NULL, cache_key TEXT NOT NULL, verdict_json TEXT NOT NULL, cached_at_ms INTEGER NOT NULL, PRIMARY KEY (namespace, cache_key))"
                )
                rawV1.execSQL(
                    "CREATE TABLE history (id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp_ms INTEGER NOT NULL, package_name TEXT NOT NULL, artist TEXT NOT NULL, title TEXT NOT NULL, verdict TEXT NOT NULL, matched_rule TEXT NOT NULL, skipped INTEGER NOT NULL)"
                )
                rawV1.execSQL(
                    "INSERT INTO history (timestamp_ms, package_name, artist, title, verdict, matched_rule, skipped) VALUES (?, ?, ?, ?, ?, ?, ?)",
                    arrayOf<Any>(1000L, "pkg", "Legacy Band", "Song", "ALLOW", "r", 0)
                )
                rawV1.version = 1
            } finally {
                rawV1.close()
            }

            val upgraded = HumanTracksDatabase(ctx, upgradeDbName)
            try {
                assertEquals(3, upgraded.readableDatabase.version)
                assertEquals(listOf("Legacy Band"), upgraded.loadHistory(10).map { it.artist })
                assertEquals(0, upgraded.asVerifiedHumanStore().count())
                upgraded.asVerifiedHumanStore().put(
                    VerifiedHumanRecord("legacy band", "Legacy Band", earliestYear = 2001, verifiedAtMs = 4000L)
                )
                assertEquals(1, upgraded.asVerifiedHumanStore().count())
            } finally {
                upgraded.close()
            }
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
            ctx.deleteDatabase(upgradeDbName)
        }
    }

    @Test
    fun upgradeFromV2ToV3PurgesPostCutoffMusicBrainzAndVerdictCacheWhileKeepingPre2023AndRemote() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val upgradeDbName = "test_db_upgrade_v2_to_v3.db"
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
            rawV2.execSQL(
                "INSERT INTO verified_humans VALUES ('pre band', 'Pre Band', 'mb-1', 1991, 0, 'musicbrainz', 'since 1991', 1000)"
            )
            rawV2.execSQL(
                "INSERT INTO verified_humans VALUES ('undated wiki', 'Undated Wiki', 'mb-2', 0, 1, 'musicbrainz', 'wiki link', 2000)"
            )
            rawV2.execSQL(
                "INSERT INTO verified_humans VALUES ('post band', 'Post Band', 'mb-3', 2025, 1, 'musicbrainz', 'wiki link', 3000)"
            )
            rawV2.execSQL(
                "INSERT INTO verified_humans VALUES ('remote band', 'Remote Band', '', 0, 0, 'remote_server', 'remote verified', 4000)"
            )
            rawV2.execSQL(
                "INSERT INTO verdict_cache VALUES ('homonym', '2023|stale bot', '{}', 5000)"
            )
            rawV2.version = 2
        } finally {
            rawV2.close()
        }

        val upgraded = HumanTracksDatabase(ctx, upgradeDbName)
        try {
            assertEquals(3, upgraded.readableDatabase.version)
            val verified = upgraded.asVerifiedHumanStore()
            assertEquals(2, verified.count())
            assertNotNull(verified.get("pre band"))
            assertNotNull(verified.get("remote band"))
            assertNull(verified.get("undated wiki"))
            assertNull(verified.get("post band"))

            val verdictCacheCount = upgraded.readableDatabase.rawQuery("SELECT COUNT(*) FROM verdict_cache", null).use { cur ->
                if (cur.moveToFirst()) cur.getInt(0) else -1
            }
            assertEquals(0, verdictCacheCount)
        } finally {
            upgraded.close()
            ctx.deleteDatabase(upgradeDbName)
        }
    }

    @Test
    fun concurrentWritesAndClearsDoNotThrowLockedException() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_db_concurrent.db"
        ctx.deleteDatabase(dbName)
        val db = HumanTracksDatabase(ctx, dbName)
        try {
            val verified = db.asVerifiedHumanStore()
            val cache = db.asVerdictCacheStore()
            val errors = java.util.concurrent.CopyOnWriteArrayList<Throwable>()

            val t1 = Thread {
                try {
                    for (i in 0 until 30) {
                        db.replaceFeed(
                            "feed-conc",
                            FeedKind.AI_BLOCKLIST,
                            listOf(FeedEntry("feed-conc", name = "Bot $i", score = 9)),
                            i.toLong()
                        )
                        db.appendHistory(HistoryEntry(i.toLong(), "pkg", "Bot $i", "T$i", "SKIP", "r", true), maxEntries = 20)
                    }
                } catch (t: Throwable) {
                    errors.add(t)
                }
            }
            val t2 = Thread {
                try {
                    for (i in 0 until 30) {
                        verified.put(VerifiedHumanRecord("human $i", "Human $i", earliestYear = 2005, verifiedAtMs = i.toLong()))
                        cache.put("verdict", "k$i", VerdictResult("Human $i", "T", "ALLOW", "none", "r", emptyList()), 1000L + i, 60_000L)
                        if (i % 5 == 0) {
                            verified.clear()
                            cache.clear()
                        }
                    }
                } catch (t: Throwable) {
                    errors.add(t)
                }
            }
            t1.start()
            t2.start()
            t1.join(15_000L)
            t2.join(15_000L)
            assertTrue("Expected zero concurrency errors, got: $errors", errors.isEmpty())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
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
}
