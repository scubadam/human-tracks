package io.github.scubadam.humantracks

import android.Manifest
import android.app.job.JobInfo
import android.app.job.JobScheduler
import android.content.Context
import android.content.pm.PackageManager
import androidx.test.core.app.ApplicationProvider
import io.github.scubadam.humantracks.data.HumanTracksDatabase
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.MusicBrainzClient
import io.github.scubadam.humantracks.engine.MusicBrainzEnricher
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.TrackInput
import io.github.scubadam.humantracks.engine.VerdictEngine
import io.github.scubadam.humantracks.engine.VerdictResult
import io.github.scubadam.humantracks.engine.VerifiedHumanRecord
import io.github.scubadam.humantracks.service.FeedSyncJobService
import io.github.scubadam.humantracks.service.FeedSyncScheduler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
class AndroidDatabaseAndAutoSyncTest {

    @Before
    fun setUp() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)
    }

    @After
    fun tearDown() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)
    }

    @Test
    fun verdictEnginePersistsCacheAndHonorsLiveSqliteTogglesAcrossReopen() = runBlocking {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_engine_sqlite.db"
        ctx.deleteDatabase(dbName)
        val server = MockWebServer()
        server.start()
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            var fakeNow = 10_000L
            var disabledFeeds = emptySet<String>()
            val mbClient = MusicBrainzClient(baseUrl = server.url("/").toString(), minGapMs = 0L)

            fun buildEngine(database: HumanTracksDatabase): VerdictEngine = VerdictEngine(
                feedProvider = { database.asFeedLookup(FeedKind.AI_BLOCKLIST) { disabledFeeds } },
                allowFeedProvider = { database.asFeedLookup(FeedKind.HUMAN_ALLOWLIST) { disabledFeeds } },
                musicBrainz = mbClient,
                cacheStore = database.asVerdictCacheStore(),
                verifiedHumanStore = database.asVerifiedHumanStore(),
                nowMs = { fakeNow }
            )

            // 1a. Pre-2023 verified human persists permanently in SQLite verified_humans across reopen,
            // past 24h TTL, and across invalidateCache() without a second HTTP call.
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"artists":[{"id":"mbid-1","name":"Pre-AI Quartet","score":100,"life-span":{"begin":"2014"}}]}""")
            )
            var engine = buildEngine(db)
            val policy = PolicyConfig(musicBrainzEnabled = true, protectKnownHumanHomonyms = true)
            val first = engine.evaluate(
                TrackInput(artist = "Pre-AI Quartet", title = "Track 1", source = VerdictEngine.SOURCE_PREVIEW),
                policy
            )
            assertEquals("ALLOW", first.verdict)
            assertEquals("verified_human_footprint", first.matchedRule)
            assertFalse(first.cached)
            assertEquals(1, server.requestCount)

            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            engine = buildEngine(db)
            // Advance well past 24h TTL and clear transient cache — permanent verified human still short-circuits!
            fakeNow += (90L * 24L * 60L * 60L * 1000L)
            engine.invalidateCache()
            val cached = engine.evaluate(TrackInput(artist = "Pre-AI Quartet", title = "Track 1"), policy)
            assertEquals("ALLOW", cached.verdict)
            assertEquals("verified_human_cached", cached.matchedRule)
            assertTrue(cached.cached)
            assertEquals(1, server.requestCount)

            // 1b. Post-2023 artist with trusted Bandcamp profile also persists permanently in verified_humans.
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"artists":[{"id":"mbid-new","name":"New Indie Duo","score":100,"life-span":{"begin":"2025"}}]}""")
            )
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"release-groups":[{"first-release-date":"2025-02-01"}]}""")
            )
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"relations":[{"url":{"resource":"https://newindieduo.bandcamp.com"}}]}""")
            )
            val modernFirst = engine.evaluate(
                TrackInput(artist = "New Indie Duo", title = "Single", source = VerdictEngine.SOURCE_PREVIEW),
                policy
            )
            assertEquals("verified_human_footprint", modernFirst.matchedRule)
            val modernCached = engine.evaluate(TrackInput(artist = "New Indie Duo", title = "Single 2"), policy)
            assertEquals("verified_human_cached", modernCached.matchedRule)
            assertTrue(modernCached.cached)
            assertEquals(4, server.requestCount)

            // 1c. Definitive negative "not found" result stays in 24h verdict_cache and expires after 24h.
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"artists":[]}"""))
            val missFirst = engine.evaluate(
                TrackInput(artist = "Unknown Miss", title = "T1", source = VerdictEngine.SOURCE_PREVIEW),
                policy
            )
            assertEquals("conservative_allow_unlisted", missFirst.matchedRule)
            assertEquals(5, server.requestCount)
            val missCached = engine.evaluate(
                TrackInput(artist = "Unknown Miss", title = "T1", source = VerdictEngine.SOURCE_PREVIEW),
                policy
            )
            assertTrue(missCached.cached)
            assertEquals(5, server.requestCount)

            fakeNow += (24L * 60L * 60L * 1000L) + 1_000L
            server.enqueue(MockResponse().setResponseCode(200).setBody("""{"artists":[]}"""))
            val missRefreshed = engine.evaluate(
                TrackInput(artist = "Unknown Miss", title = "T1", source = VerdictEngine.SOURCE_PREVIEW),
                policy
            )
            assertFalse(missRefreshed.cached)
            assertEquals(6, server.requestCount)

            // 1d. Homonym protection saves permanently into verified_humans across DB reopen.
            db.replaceFeed(
                "feed-block",
                FeedKind.AI_BLOCKLIST,
                listOf(
                    FeedEntry("feed-block", name = "Classic Homonym", score = 9),
                    FeedEntry("feed-block", name = "Dual Listed", score = 9)
                ),
                fakeNow
            )
            server.enqueue(
                MockResponse()
                    .setResponseCode(200)
                    .setBody("""{"artists":[{"id":"mbid-2","name":"Classic Homonym","score":100,"life-span":{"begin":"1999"}}]}""")
            )
            val homonymFirst = engine.evaluate(TrackInput(artist = "Classic Homonym", title = "Song A"), policy)
            assertEquals("ALLOW", homonymFirst.verdict)
            assertEquals("protected_human_homonym", homonymFirst.matchedRule)
            assertFalse(homonymFirst.cached)
            assertEquals(7, server.requestCount)

            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            engine = buildEngine(db)
            val homonymCached = engine.evaluate(TrackInput(artist = "Classic Homonym", title = "Song B"), policy)
            assertEquals("ALLOW", homonymCached.verdict)
            assertEquals("verified_human_cached", homonymCached.matchedRule)
            assertTrue(homonymCached.cached)
            assertEquals(7, server.requestCount)

            // 1e. Live disabled-feed toggles and allowlist precedence take effect immediately.
            db.replaceFeed(
                "feed-allow",
                FeedKind.HUMAN_ALLOWLIST,
                listOf(FeedEntry("feed-allow", name = "Dual Listed", score = 10)),
                fakeNow
            )
            val offlinePolicy = policy.copy(musicBrainzEnabled = false)
            assertEquals(
                "community_allowlist_feed",
                engine.evaluate(TrackInput(artist = "Dual Listed", title = "T"), offlinePolicy).matchedRule
            )

            disabledFeeds = setOf("feed-allow")
            val blocked = engine.evaluate(TrackInput(artist = "Dual Listed", title = "T"), offlinePolicy)
            assertEquals("SKIP", blocked.verdict)
            assertEquals("community_blocklist_artist", blocked.matchedRule)

            disabledFeeds = setOf("feed-allow", "feed-block")
            val allowedAgain = engine.evaluate(TrackInput(artist = "Dual Listed", title = "T"), offlinePolicy)
            assertEquals("ALLOW", allowedAgain.verdict)
            assertEquals("conservative_allow_unlisted", allowedAgain.matchedRule)

            // invalidateCache() clears transient verdict_cache while keeping permanent verified_humans;
            // clearVerifiedHumans() clears permanent verified_humans.
            assertNotNull(
                db.asVerdictCacheStore().get(
                    VerdictEngine.CACHE_NS_VERDICT,
                    "unknown miss",
                    fakeNow,
                    24L * 60L * 60L * 1000L
                )
            )
            engine.invalidateCache()
            assertNull(
                db.asVerdictCacheStore().get(
                    VerdictEngine.CACHE_NS_VERDICT,
                    "unknown miss",
                    fakeNow,
                    24L * 60L * 60L * 1000L
                )
            )
            assertEquals(3, db.asVerifiedHumanStore().count())
            engine.clearVerifiedHumans()
            assertEquals(0, db.asVerifiedHumanStore().count())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
            server.shutdown()
        }
    }

    @Test
    fun appContainerSyncFeedsPersistsToSqliteAndRetainsPriorRowsOnFailure() = runBlocking {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val blockStatus = AtomicInteger(200)
        val allowStatus = AtomicInteger(200)
        val server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return when (request.path) {
                    "/block.json" -> {
                        val code = blockStatus.get()
                        if (code != 200) {
                            MockResponse().setResponseCode(code).setBody("upstream error")
                        } else {
                            MockResponse().setResponseCode(200).setBody(
                                """{"artists":[{"name":"Synthetic One","channelId":"UC0000000000000000000001","score":9},{"name":"Verified Human","score":8}]}"""
                            )
                        }
                    }
                    "/humans.txt" -> {
                        val code = allowStatus.get()
                        if (code != 200) {
                            MockResponse().setResponseCode(code).setBody("upstream error")
                        } else {
                            MockResponse().setResponseCode(200).setBody("# Verified humans\nVerified Human\n")
                        }
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }
        server.start()
        try {
            val container = AppContainer.get(ctx)
            val blockUrl = server.url("/block.json").toString()
            val allowUrl = server.url("/humans.txt").toString()
            container.updatePolicy(
                PolicyConfig(
                    musicBrainzEnabled = false,
                    disabledFeeds = setOf("mankidev-aimusic", "soul-over-ai", "aislist")
                )
            )
            assertNull(container.addCustomFeedUrl(blockUrl, FeedKind.AI_BLOCKLIST))
            assertNull(container.addCustomFeedUrl(allowUrl, FeedKind.HUMAN_ALLOWLIST))

            // Initial sync writes both lists directly to SQLite.
            val firstStatus = container.syncFeeds()
            assertTrue("Unexpected status: $firstStatus", firstStatus.startsWith("Synced "))
            assertEquals(2, container.feedStats.value.artists)
            assertEquals(1, container.feedStats.value.allowArtists)
            assertTrue(container.feedStats.value.lastSyncedMs > 0L)
            assertEquals(container.feedStats.value.lastSyncedMs, container.store.lastFeedsSyncMs())

            val blockPreview = container.checkArtistPreview("Synthetic One")
            assertEquals("SKIP", blockPreview.verdict)
            assertEquals("community_blocklist_artist", blockPreview.matchedRule)

            val allowPreview = container.checkArtistPreview("Verified Human")
            assertEquals("ALLOW", allowPreview.verdict)
            assertEquals("community_allowlist_feed", allowPreview.matchedRule)

            // Partial failure keeps prior DB rows for failed feed.
            blockStatus.set(502)
            allowStatus.set(200)
            val partialStatus = container.syncFeeds()
            assertTrue("Unexpected partial status: $partialStatus", partialStatus.contains("warning(s)"))
            assertEquals("SKIP", container.checkArtistPreview("Synthetic One").verdict)

            // Full failure returns Sync failed and retains prior SQLite rows.
            blockStatus.set(503)
            allowStatus.set(503)
            val failStatus = container.syncFeeds()
            assertTrue("Unexpected failure status: $failStatus", failStatus.startsWith("Sync failed:"))
            assertEquals("SKIP", container.checkArtistPreview("Synthetic One").verdict)
            assertEquals("ALLOW", container.checkArtistPreview("Verified Human").verdict)

            // Removing custom blocklist deletes its rows from SQLite.
            container.removeCustomFeedUrl(blockUrl, FeedKind.AI_BLOCKLIST)
            assertEquals("ALLOW", container.checkArtistPreview("Synthetic One").verdict)

            // Disabling/removing remaining feeds short-circuits without HTTP requests.
            val requestsBeforeEmpty = server.requestCount
            container.removeCustomFeedUrl(allowUrl, FeedKind.HUMAN_ALLOWLIST)
            assertEquals(
                "No feeds enabled. Enable at least one list to sync.",
                container.syncFeeds()
            )
            assertEquals(requestsBeforeEmpty, server.requestCount)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun jobSchedulerConfigures24hAutoSyncConstraintsAndCancels() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val scheduler = ctx.getSystemService(JobScheduler::class.java)
        scheduler.cancel(FeedSyncScheduler.SYNC_JOB_ID)

        // Default: enabled + unmetered (Wi-Fi only) + persisted + 24h periodic.
        FeedSyncScheduler.syncSchedule(ctx, PolicyConfig(autoSyncEnabled = true, autoSyncWifiOnly = true))
        val jobWifi = scheduler.getPendingJob(FeedSyncScheduler.SYNC_JOB_ID)
        assertNotNull(jobWifi)
        assertEquals(FeedSyncScheduler.SYNC_INTERVAL_MS, jobWifi!!.intervalMillis)
        assertEquals(JobInfo.NETWORK_TYPE_UNMETERED, jobWifi.networkTypeCompat())
        assertTrue(jobWifi.isPersisted)

        // Unchanged call is a no-op (keeps pending job intact).
        FeedSyncScheduler.syncSchedule(ctx, PolicyConfig(autoSyncEnabled = true, autoSyncWifiOnly = true))
        assertEquals(
            JobInfo.NETWORK_TYPE_UNMETERED,
            scheduler.getPendingJob(FeedSyncScheduler.SYNC_JOB_ID)?.networkTypeCompat()
        )

        // Switching Wi-Fi-only off updates network constraint to ANY.
        FeedSyncScheduler.syncSchedule(ctx, PolicyConfig(autoSyncEnabled = true, autoSyncWifiOnly = false))
        assertEquals(
            JobInfo.NETWORK_TYPE_ANY,
            scheduler.getPendingJob(FeedSyncScheduler.SYNC_JOB_ID)?.networkTypeCompat()
        )

        // Disabling auto-sync cancels the job.
        FeedSyncScheduler.syncSchedule(ctx, PolicyConfig(autoSyncEnabled = false, autoSyncWifiOnly = false))
        assertNull(scheduler.getPendingJob(FeedSyncScheduler.SYNC_JOB_ID))
    }

    @Test
    fun feedSyncJobServiceRespectsAutoSyncToggleRescheduleAndStop() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val statusCode = AtomicInteger(200)
        val server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                return if (statusCode.get() == 200) {
                    MockResponse().setResponseCode(200).setBody(
                        """{"artists":[{"name":"Background Sync Bot","channelId":"UC0000000000000000000077","score":9}]}"""
                    )
                } else {
                    MockResponse().setResponseCode(statusCode.get()).setBody("server error")
                }
            }
        }
        server.start()
        val controller = Robolectric.buildService(FeedSyncJobService::class.java).create()
        try {
            val service = controller.get()
            val container = AppContainer.get(ctx)
            val feedUrl = server.url("/bg-block.json").toString()

            // Case 1: autoSyncEnabled = false short-circuits synchronously without reschedule.
            container.updatePolicy(PolicyConfig(autoSyncEnabled = false))
            val disabledCalled = AtomicBoolean(false)
            val disabledReschedule = AtomicBoolean(true)
            val startedWhenDisabled = service.startBackgroundSync { needsReschedule ->
                disabledCalled.set(true)
                disabledReschedule.set(needsReschedule)
            }
            assertFalse(startedWhenDisabled)
            assertTrue(disabledCalled.get())
            assertFalse(disabledReschedule.get())

            // Case 2: successful sync persists to SQLite and finishes without reschedule.
            container.updatePolicy(
                PolicyConfig(
                    autoSyncEnabled = true,
                    musicBrainzEnabled = false,
                    disabledFeeds = setOf("mankidev-aimusic", "soul-over-ai", "aislist")
                )
            )
            assertNull(container.addCustomFeedUrl(feedUrl, FeedKind.AI_BLOCKLIST))
            val successLatch = CountDownLatch(1)
            val successReschedule = AtomicBoolean(true)
            val startedSuccess = service.startBackgroundSync { needsReschedule ->
                successReschedule.set(needsReschedule)
                successLatch.countDown()
            }
            assertTrue(startedSuccess)
            assertTrue("Background sync timed out", successLatch.await(5, TimeUnit.SECONDS))
            assertFalse(successReschedule.get())
            assertNotNull(container.db.lookupArtist(FeedKind.AI_BLOCKLIST, "Background Sync Bot", 6, emptySet()))

            // Case 3: failed sync finishes with needsReschedule = true.
            statusCode.set(500)
            val failLatch = CountDownLatch(1)
            val failReschedule = AtomicBoolean(false)
            val startedFail = service.startBackgroundSync { needsReschedule ->
                failReschedule.set(needsReschedule)
                failLatch.countDown()
            }
            assertTrue(startedFail)
            assertTrue("Failed background sync timed out", failLatch.await(5, TimeUnit.SECONDS))
            assertTrue(failReschedule.get())

            // Case 4: stopBackgroundSync cancels active work and asks OS to reschedule.
            assertTrue(service.stopBackgroundSync())
        } finally {
            controller.destroy()
            server.shutdown()
        }
    }

    @Test
    @Suppress("DEPRECATION")
    fun manifestDeclaresRequiredPermissionsAndJobServiceForAndroid14Plus() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val pkgInfo = ctx.packageManager.getPackageInfo(
            ctx.packageName,
            PackageManager.GET_PERMISSIONS or PackageManager.GET_SERVICES
        )
        val perms = pkgInfo.requestedPermissions?.toSet().orEmpty()
        assertTrue("Missing INTERNET permission", perms.contains(Manifest.permission.INTERNET))
        assertTrue("Missing ACCESS_NETWORK_STATE permission", perms.contains(Manifest.permission.ACCESS_NETWORK_STATE))
        assertTrue("Missing RECEIVE_BOOT_COMPLETED permission", perms.contains(Manifest.permission.RECEIVE_BOOT_COMPLETED))

        val syncService = pkgInfo.services?.firstOrNull { it.name == FeedSyncJobService::class.java.name }
        assertNotNull("FeedSyncJobService missing from manifest", syncService)
        assertEquals("android.permission.BIND_JOB_SERVICE", syncService!!.permission)
    }

    @Test
    fun appContainerMigratesLegacyJsonAsynchronouslyOffMainThread() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val json = Json { encodeDefaults = true }
        val feedsFile = File(ctx.filesDir, "feeds_by_source.json")
        val historyFile = File(ctx.filesDir, "history.json")
        try {
            feedsFile.writeText(
                json.encodeToString(
                    mapOf(
                        "mankidev-aimusic" to listOf(
                            FeedEntry("mankidev-aimusic", name = "Async Legacy Bot", channelId = "UC0000000000000000000055", score = 9)
                        )
                    )
                )
            )
            historyFile.writeText(
                json.encodeToString(
                    listOf(HistoryEntry(1500L, "pkg", "Legacy History Act", "Track 1", "ALLOW", "r", false))
                )
            )

            val container = AppContainer.get(ctx)
            val deadline = System.currentTimeMillis() + 5_000L
            while (System.currentTimeMillis() < deadline &&
                (!container.store.isMigratedToSqlite() || container.feedStats.value.artists != 1)
            ) {
                Thread.sleep(25)
            }

            assertTrue("Expected legacy migration flag to be set", container.store.isMigratedToSqlite())
            assertFalse("feeds_by_source.json should be deleted after async migration", feedsFile.exists())
            assertFalse("history.json should be deleted after async migration", historyFile.exists())
            assertEquals(1, container.feedStats.value.artists)
            assertEquals(1, container.history.value.size)
            assertNotNull(container.db.lookupArtist(FeedKind.AI_BLOCKLIST, "Async Legacy Bot", 6, emptySet()))
        } finally {
            feedsFile.delete()
            historyFile.delete()
        }
    }

    @Test
    fun appContainerClearVerifiedHumanCacheResetsStoreAndCount() {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val container = AppContainer.get(ctx)
        container.verifiedHumanStore.put(
            VerifiedHumanRecord(
                artistKey = "cached legend",
                artistName = "Cached Legend",
                mbid = "mb-legend",
                earliestYear = 1995,
                source = "musicbrainz",
                reason = "verified MusicBrainz artist since 1995",
                verifiedAtMs = 1000L
            )
        )
        val now = System.currentTimeMillis()
        container.db.asVerdictCacheStore().put(
            VerdictEngine.CACHE_NS_VERDICT,
            "unknown cached",
            VerdictResult("Unknown Cached", "T1", "ALLOW", "none", "conservative_allow_unlisted", listOf("miss")),
            now,
            86_400_000L
        )
        container.refreshVerifiedHumansCount()
        assertEquals(1, container.verifiedHumansCount.value)
        assertNotNull(container.db.asVerdictCacheStore().get(VerdictEngine.CACHE_NS_VERDICT, "unknown cached", now, 86_400_000L))

        container.clearVerifiedHumanCache()
        assertEquals(0, container.verifiedHumansCount.value)
        assertEquals(0, container.verifiedHumanStore.count())
        assertNull(container.db.asVerdictCacheStore().get(VerdictEngine.CACHE_NS_VERDICT, "unknown cached", now, 86_400_000L))
    }

    @Test
    fun endToEndConservativePlaybackAsyncEnrichmentThenCachedShortCircuit() = runBlocking {
        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_e2e_async_enrich.db"
        ctx.deleteDatabase(dbName)
        val preAiAttempts = AtomicInteger(0)
        val server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty().lowercase()
                return when {
                    path.contains("pre-ai") -> {
                        if (preAiAttempts.incrementAndGet() == 1) {
                            MockResponse().setResponseCode(503).setHeader("Retry-After", "1").setBody("busy")
                        } else {
                            MockResponse().setResponseCode(200).setBody(
                                """{"artists":[{"id":"mb-pre","name":"Pre-AI Quartet","score":100,"life-span":{"begin":"2008"}}]}"""
                            )
                        }
                    }
                    path.startsWith("/ws/2/release-group?artist=mb-mod") -> {
                        MockResponse().setResponseCode(200).setBody(
                            """{"release-groups":[{"first-release-date":"2024-06-01"}]}"""
                        )
                    }
                    path.startsWith("/ws/2/artist/mb-mod") -> {
                        MockResponse().setResponseCode(200).setBody(
                            """{"relations":[{"url":{"resource":"https://modernband.bandcamp.com"}}]}"""
                        )
                    }
                    path.contains("modern") -> {
                        MockResponse().setResponseCode(200).setBody(
                            """{"artists":[{"id":"mb-mod","name":"Modern Duo","score":100,"life-span":{"begin":"2024"}}]}"""
                        )
                    }
                    else -> MockResponse().setResponseCode(404)
                }
            }
        }
        server.start()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        var db = HumanTracksDatabase(ctx, dbName)
        try {
            val savedLatch = CountDownLatch(2)
            val mbClient = MusicBrainzClient(
                baseUrl = server.url("/").toString(),
                minGapMs = 0L,
                maxRetryAttempts = 2,
                retryBaseDelayMs = 0L
            )
            val enricher = MusicBrainzEnricher(
                musicBrainz = mbClient,
                verifiedHumanStore = db.asVerifiedHumanStore(),
                verdictCacheStore = db.asVerdictCacheStore(),
                scope = scope,
                onVerifiedSaved = { savedLatch.countDown() },
                retryDelaysMs = listOf(10L, 10L)
            )
            val engine = VerdictEngine(
                feedProvider = { db.asFeedLookup(FeedKind.AI_BLOCKLIST) { emptySet() } },
                musicBrainz = mbClient,
                cacheStore = db.asVerdictCacheStore(),
                verifiedHumanStore = db.asVerifiedHumanStore(),
                onUnverifiedArtistForBackgroundEnrich = { artist, pol -> enricher.enqueue(artist, pol) }
            )
            val policy = PolicyConfig(mode = io.github.scubadam.humantracks.engine.DetectionMode.CONSERVATIVE)

            // Play 1 returns immediately without blocking playback and enqueues async enrichment.
            val playPre1 = engine.evaluate(TrackInput(artist = "Pre-AI Quartet", title = "T1", source = "android_auto"), policy)
            val playMod1 = engine.evaluate(TrackInput(artist = "Modern Duo", title = "T1", source = "android_auto"), policy)
            assertEquals("conservative_allow_unlisted", playPre1.matchedRule)
            assertEquals("conservative_allow_unlisted", playMod1.matchedRule)

            assertTrue("Timed out waiting for SQLite async enrichment", savedLatch.await(5, TimeUnit.SECONDS))
            assertEquals(2, db.asVerifiedHumanStore().count())
            val reqCountAfterEnrich = server.requestCount

            // Reopen SQLite and clear transient verdict_cache; Play 2 short-circuits permanently with 0 extra HTTP requests.
            db.close()
            db = HumanTracksDatabase(ctx, dbName)
            val reopenedEngine = VerdictEngine(
                feedProvider = { db.asFeedLookup(FeedKind.AI_BLOCKLIST) { emptySet() } },
                musicBrainz = mbClient,
                cacheStore = db.asVerdictCacheStore(),
                verifiedHumanStore = db.asVerifiedHumanStore()
            )
            reopenedEngine.invalidateCache()

            val playPre2 = reopenedEngine.evaluate(TrackInput(artist = "Pre-AI Quartet", title = "T2", source = "android_auto"), policy)
            val playMod2 = reopenedEngine.evaluate(TrackInput(artist = "Modern Duo", title = "T2", source = "android_auto"), policy)
            assertEquals("ALLOW", playPre2.verdict)
            assertEquals("verified_human_cached", playPre2.matchedRule)
            assertTrue(playPre2.cached)
            assertEquals("ALLOW", playMod2.verdict)
            assertEquals("verified_human_cached", playMod2.matchedRule)
            assertTrue(playMod2.cached)
            assertEquals(reqCountAfterEnrich, server.requestCount)
        } finally {
            scope.cancel()
            db.close()
            ctx.deleteDatabase(dbName)
            server.shutdown()
        }
    }

    @Suppress("DEPRECATION")
    private fun JobInfo.networkTypeCompat(): Int = networkType
}
