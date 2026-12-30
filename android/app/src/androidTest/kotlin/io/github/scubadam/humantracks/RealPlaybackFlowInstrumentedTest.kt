package io.github.scubadam.humantracks

import android.content.Context
import android.media.MediaMetadata
import android.media.session.MediaController
import android.media.session.MediaSession
import android.media.session.PlaybackState
import android.os.Handler
import android.os.HandlerThread
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsEnabled
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import io.github.scubadam.humantracks.data.HumanTracksDatabase
import io.github.scubadam.humantracks.data.PreferencesStore
import io.github.scubadam.humantracks.engine.DetectionMode
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.SkipAction
import io.github.scubadam.humantracks.service.FeedSyncScheduler
import io.github.scubadam.humantracks.service.TrackGuardNotificationService
import kotlinx.coroutines.runBlocking
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger

@RunWith(AndroidJUnit4::class)
class RealPlaybackFlowInstrumentedTest {

    @get:Rule
    val composeRule = createEmptyComposeRule()

    private lateinit var server: MockWebServer
    private lateinit var sessionThread: HandlerThread
    private lateinit var session: MediaSession
    private lateinit var controller: MediaController
    private var scenario: ActivityScenario<MainActivity>? = null

    private val portisheadReqs = AtomicInteger(0)
    private val katseyeReqs = AtomicInteger(0)
    private val velvetReqs = AtomicInteger(0)
    private val skipCount = AtomicInteger(0)
    @Volatile private var skipLatch = CountDownLatch(1)

    @Before
    fun setUp() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(android.app.job.JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)

        portisheadReqs.set(0)
        katseyeReqs.set(0)
        velvetReqs.set(0)
        skipCount.set(0)

        server = MockWebServer()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                val path = request.path.orEmpty().lowercase()
                return when {
                    path.contains("portishead") -> {
                        portisheadReqs.incrementAndGet()
                        MockResponse().setResponseCode(200).setBody(
                            """{"artists":[{"id":"mb-portishead","type":"Group","score":100,"name":"Portishead","life-span":{"begin":"1991"},"tags":[{"count":17,"name":"trip hop"}]}]}"""
                        )
                    }
                    path.startsWith("/ws/2/release-group?artist=mb-katseye") -> {
                        katseyeReqs.incrementAndGet()
                        MockResponse().setResponseCode(200).setBody(
                            """{"release-groups":[{"first-release-date":"2024-06-28"}]}"""
                        )
                    }
                    path.startsWith("/ws/2/artist/mb-katseye") -> {
                        katseyeReqs.incrementAndGet()
                        MockResponse().setResponseCode(200).setBody(
                            """{"tags":[{"count":5,"name":"pop"}],"relations":[
                                {"url":{"resource":"https://www.setlist.fm/setlists/katseye-2be62482.html"}},
                                {"url":{"resource":"https://www.discogs.com/artist/14911211"}},
                                {"url":{"resource":"https://www.songkick.com/artists/10350173"}},
                                {"url":{"resource":"https://www.bandsintown.com/a/15561070"}}
                            ]}"""
                        )
                    }
                    path.contains("katseye") -> {
                        katseyeReqs.incrementAndGet()
                        MockResponse().setResponseCode(200).setBody(
                            """{"artists":[{"id":"mb-katseye","type":"Group","score":100,"name":"KATSEYE","life-span":{"begin":"2023-11-18"},"tags":[{"count":5,"name":"pop"}]}]}"""
                        )
                    }
                    path.contains("the+velvet+sundown") || path.contains("the%20velvet%20sundown") -> {
                        if (velvetReqs.incrementAndGet() == 1) {
                            MockResponse()
                                .setResponseCode(503)
                                .setHeader("Retry-After", "1")
                                .setBody("""{"error":"The MusicBrainz web server is currently busy."}""")
                        } else {
                            MockResponse().setResponseCode(200).setBody(
                                """{"artists":[{"id":"mb-velvet","type":"Other","score":100,"name":"The Velvet Sundown","life-span":{"ended":null},"tags":[{"count":7,"name":"ai"},{"count":5,"name":"ai generated"},{"count":2,"name":"ai slop"},{"count":1,"name":"ai-generated"}]}]}"""
                            )
                        }
                    }
                    path.contains("breaking+rust") || path.contains("breaking%20rust") -> {
                        MockResponse().setResponseCode(200).setBody(
                            """{"artists":[{"id":"mb-rust","score":100,"name":"Breaking Rust","disambiguation":"AI artist","life-span":{"ended":null},"tags":[{"count":4,"name":"ai"},{"count":1,"name":"ai-generated"}]}]}"""
                        )
                    }
                    else -> MockResponse().setResponseCode(200).setBody("""{"artists":[]}""")
                }
            }
        }
        server.start()

        sessionThread = HandlerThread("HumanTracksE2EMediaSession").apply { start() }
        val handler = Handler(sessionThread.looper)
        InstrumentationRegistry.getInstrumentation().runOnMainSync {
            session = MediaSession(ctx, "HumanTracksE2ESession").apply {
                @Suppress("DEPRECATION")
                setFlags(MediaSession.FLAG_HANDLES_TRANSPORT_CONTROLS)
                setCallback(
                    object : MediaSession.Callback() {
                        override fun onSkipToNext() {
                            skipCount.incrementAndGet()
                            skipLatch.countDown()
                        }
                    },
                    handler
                )
                setPlaybackState(
                    PlaybackState.Builder()
                        .setActions(
                            PlaybackState.ACTION_PLAY or
                                PlaybackState.ACTION_PAUSE or
                                PlaybackState.ACTION_SKIP_TO_NEXT or
                                PlaybackState.ACTION_SKIP_TO_PREVIOUS
                        )
                        .setState(PlaybackState.STATE_PLAYING, 0L, 1.0f)
                        .build()
                )
                isActive = true
            }
            controller = MediaController(ctx, session.sessionToken)
        }
        val stateDeadline = System.currentTimeMillis() + 2_000L
        while (System.currentTimeMillis() < stateDeadline &&
            controller.playbackState?.state != PlaybackState.STATE_PLAYING
        ) {
            Thread.sleep(15)
        }
    }

    @After
    fun tearDown() {
        try { scenario?.close() } catch (_: Throwable) {}
        try { session.release() } catch (_: Throwable) {}
        try { sessionThread.quitSafely() } catch (_: Throwable) {}
        try { server.shutdown() } catch (_: Throwable) {}
        AppContainer.resetForTest()
    }

    @Test
    fun fullEndToEndPlaybackSkipCircuitBreakerCacheAndUiFlow() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        // Persist autoSyncEnabled=false before AppContainer init so JobScheduler never runs a live GitHub feed sync over the seeded test DB.
        PreferencesStore(ctx).savePolicy(
            PolicyConfig(
                mode = DetectionMode.CONSERVATIVE,
                skipAction = SkipAction.SKIP_ONLY,
                musicBrainzEnabled = true,
                protectKnownHumanHomonyms = true,
                minFeedScore = 6,
                skipDedupSeconds = 15,
                maxConsecutiveSkips = 3,
                cooldownSeconds = 60,
                autoSyncEnabled = false
            )
        )
        val container = AppContainer.initForTest(
            context = ctx,
            mbBaseUrl = server.url("/").toString(),
            mbMinGapMs = 0L,
            mbRetryBaseDelayMs = 0L,
            mbMaxRetryAttempts = 1,
            enricherRetryDelaysMs = listOf(10L, 10L)
        )
        container.setFeedCacheEntriesForTest(
            mapOf(
                "soul-over-ai" to listOf(
                    FeedEntry("soul-over-ai", name = "The Velvet Sundown", score = 10),
                    FeedEntry("soul-over-ai", name = "Breaking Rust", score = 10)
                )
            )
        )
        assertNotNull(container.db.lookupArtist(FeedKind.AI_BLOCKLIST, "The Velvet Sundown", 6, emptySet()))

        scenario = ActivityScenario.launch(MainActivity::class.java)
        composeRule.onNodeWithText("human-tracks").assertIsDisplayed()

        val service = TrackGuardNotificationService()
        val pkg = controller.packageName

        // 1. Play Portishead — Sour Times: immediate conservative ALLOW + background enrich -> cached.
        playAndWait(service, container, "Portishead", "Sour Times")
        assertEquals(0, skipCount.get())
        assertEquals("conservative_allow_unlisted", container.history.value.first().matchedRule)
        composeRule.waitUntil(5_000L) { container.verifiedHumansCount.value == 1 }
        assertTrue(portisheadReqs.get() >= 1)
        val portisheadReqsAfterEnrich = portisheadReqs.get()

        composeRule.onNodeWithText("Lists & Feeds").performClick()
        composeRule.waitForIdle()
        composeRule.onNodeWithText("Cached: 1 verified human artists", substring = true).assertIsDisplayed()

        composeRule.onNodeWithText("Dashboard").performClick()
        composeRule.waitForIdle()
        // Appears in both Now Playing and Recent Activity cards.
        composeRule.onAllNodesWithText("Portishead — Sour Times").assertCountEquals(2)
        composeRule.onNodeWithText("ALLOW (conservative_allow_unlisted)").assertExists()

        playAndWait(service, container, "Portishead", "Roads")
        assertEquals("verified_human_cached", container.history.value.first().matchedRule)
        assertEquals(portisheadReqsAfterEnrich, portisheadReqs.get())

        // 2. Preview modern 2023+ human KATSEYE -> verified_human_footprint -> subsequent play is cached.
        val katseyePreview = runBlocking { container.checkArtistPreview("KATSEYE") }
        assertEquals("ALLOW", katseyePreview.verdict)
        assertEquals("verified_human_footprint", katseyePreview.matchedRule)
        assertEquals(2, container.verifiedHumansCount.value)
        val katseyeReqsAfterPreview = katseyeReqs.get()

        playAndWait(service, container, "KATSEYE", "Touch")
        assertEquals("verified_human_cached", container.history.value.first().matchedRule)
        assertEquals(katseyeReqsAfterPreview, katseyeReqs.get())

        // 3. Pause/stop/blank-artist glitch/repeat must NOT add duplicate or empty_artist history entries.
        val historyCountBeforeGlitch = container.history.value.size
        service.onPlaybackStateChangeForTest(pkg, PlaybackState.STATE_PAUSED)
        service.onPlaybackStateChangeForTest(pkg, PlaybackState.STATE_STOPPED)
        val blankJob = service.handleMediaTrack(
            container,
            controller,
            MediaMetadata.Builder()
                .putString(MediaMetadata.METADATA_KEY_ARTIST, "")
                .putString(MediaMetadata.METADATA_KEY_TITLE, "Touch")
                .build()
        )
        assertEquals(null, blankJob)
        val dupJob = service.handleMediaTrack(
            container,
            controller,
            MediaMetadata.Builder()
                .putString(MediaMetadata.METADATA_KEY_ARTIST, "KATSEYE")
                .putString(MediaMetadata.METADATA_KEY_TITLE, "Touch")
                .build()
        )
        assertEquals(null, dupJob)
        assertEquals(historyCountBeforeGlitch, container.history.value.size)
        assertFalse(container.history.value.any { it.matchedRule == "empty_artist" })

        // 4. AI track 1 (503 fallback on MusicBrainz) skips over real Binder IPC.
        skipLatch = CountDownLatch(1)
        playAndWait(service, container, "The Velvet Sundown", "Let it Burn")
        val track1 = container.history.value.firstOrNull()
        assertTrue("Expected SKIP verdict & skipped=true for Track 1, got $track1", track1?.verdict == "SKIP" && track1.skipped)
        assertTrue("Expected real onSkipToNext() for Track 1 (history=$track1)", skipLatch.await(5, TimeUnit.SECONDS))
        assertEquals(1, skipCount.get())

        // 5. AI track 2 (200 with Wikidata + AI tags) STILL skips and never poisons verified_humans.
        skipLatch = CountDownLatch(1)
        playAndWait(service, container, "The Velvet Sundown", "Rivers Run Free")
        val track2 = container.history.value.firstOrNull()
        assertTrue("Expected SKIP community_blocklist_artist & skipped=true for Track 2, got $track2", track2?.verdict == "SKIP" && track2.matchedRule == "community_blocklist_artist" && track2.skipped)
        assertTrue("Expected real onSkipToNext() for Track 2 (history=$track2)", skipLatch.await(5, TimeUnit.SECONDS))
        assertEquals(2, skipCount.get())
        assertEquals(2, container.verifiedHumansCount.value)

        // 6. AI track 3 (Breaking Rust — disambiguation: "AI artist") skips (3rd consecutive skip).
        skipLatch = CountDownLatch(1)
        playAndWait(service, container, "Breaking Rust", "Walk My Walk")
        val track3 = container.history.value.firstOrNull()
        assertTrue("Expected SKIP community_blocklist_artist & skipped=true for Track 3, got $track3", track3?.verdict == "SKIP" && track3.matchedRule == "community_blocklist_artist" && track3.skipped)
        assertTrue("Expected real onSkipToNext() for Track 3 (history=$track3)", skipLatch.await(5, TimeUnit.SECONDS))
        assertEquals(3, skipCount.get())

        // 7. AI track 4 triggers 3-skip circuit breaker (SKIP recorded, skipped == false, IPC count stays 3).
        playAndWait(service, container, "The Velvet Sundown", "Dust on the Wind")
        assertEquals(3, skipCount.get())
        assertEquals("SKIP", container.history.value.first().verdict)
        assertFalse(container.history.value.first().skipped)

        composeRule.waitForIdle()
        // Newest AI track appears in both Now Playing and top Recent Activity card without "· skipped".
        composeRule.onAllNodesWithText("The Velvet Sundown — Dust on the Wind").assertCountEquals(2)
        composeRule.onNodeWithText("SKIP (community_blocklist_artist)").assertExists()

        // 8. User blocklist override beats permanent verified_humans cache.
        container.addBlockArtist("Portishead")
        val blockedOverride = runBlocking { container.checkArtistPreview("Portishead") }
        assertEquals("SKIP", blockedOverride.verdict)
        assertEquals("user_blocklist", blockedOverride.matchedRule)

        // 9. Clear Verified Cache button resets count to 0 and disables itself.
        composeRule.onNodeWithText("Lists & Feeds").performClick()
        composeRule.waitForIdle()
        composeRule.onNodeWithText("Clear Verified Cache").assertIsEnabled().performClick()
        composeRule.waitUntil(5_000L) { container.verifiedHumansCount.value == 0 }
        composeRule.onNodeWithText("Cached: 0 verified human artists", substring = true).assertIsDisplayed()
        composeRule.onNodeWithText("Clear Verified Cache").assertIsNotEnabled()
        assertEquals(0, container.verifiedHumanStore.count())
    }

    private fun playAndWait(
        service: TrackGuardNotificationService,
        container: AppContainer,
        artist: String,
        title: String
    ) {
        val md = MediaMetadata.Builder()
            .putString(MediaMetadata.METADATA_KEY_ARTIST, artist)
            .putString(MediaMetadata.METADATA_KEY_TITLE, title)
            .build()
        session.setMetadata(md)
        val deadline = System.currentTimeMillis() + 3_000L
        while (System.currentTimeMillis() < deadline) {
            val curArtist = controller.metadata?.getString(MediaMetadata.METADATA_KEY_ARTIST)
            val curTitle = controller.metadata?.getString(MediaMetadata.METADATA_KEY_TITLE)
            if (curArtist == artist && curTitle == title) break
            Thread.sleep(15)
        }
        val job = service.handleMediaTrack(container, controller, controller.metadata)
        checkNotNull(job) { "Expected handleMediaTrack to schedule job for $artist — $title" }
        runBlocking { job.join() }
        composeRule.waitForIdle()
    }
}
