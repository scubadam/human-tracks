package io.github.scubadam.humantracks

import android.app.job.JobScheduler
import android.content.Context
import android.graphics.Bitmap
import android.os.ParcelFileDescriptor
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.test.core.app.ActivityScenario
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import io.github.scubadam.humantracks.data.HumanTracksDatabase
import io.github.scubadam.humantracks.data.PreferencesStore
import io.github.scubadam.humantracks.engine.DetectionMode
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.SkipAction
import io.github.scubadam.humantracks.engine.ThemeMode
import io.github.scubadam.humantracks.engine.VerifiedHumanRecord
import io.github.scubadam.humantracks.service.FeedSyncScheduler
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import java.io.File
import java.io.FileOutputStream

@RunWith(AndroidJUnit4::class)
class DocScreenshotInstrumentedTest {

    @get:Rule
    val composeRule = createEmptyComposeRule()

    private var scenario: ActivityScenario<MainActivity>? = null
    private lateinit var outDir: File

    @Before
    fun setUp() {
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        val ctx = instrumentation.targetContext

        FeedSyncScheduler.suppressScheduleForTest = true
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)

        runShellCommand(
            "cmd notification allow_listener $LISTENER_COMPONENT"
        )

        outDir = File(ctx.getExternalFilesDir(null), "doc-screenshots")
        if (outDir.exists()) {
            outDir.listFiles()?.filter { it.extension == "png" }?.forEach { it.delete() }
        } else {
            outDir.mkdirs()
        }
    }

    @After
    fun tearDown() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        try {
            scenario?.close()
        } catch (_: Throwable) {
        }
        AppContainer.resetForTest()
        ctx.deleteDatabase(HumanTracksDatabase.DEFAULT_DB_NAME)
        ctx.getSharedPreferences("human_tracks_prefs", Context.MODE_PRIVATE).edit().clear().commit()
        ctx.getSystemService(JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)
        FeedSyncScheduler.suppressScheduleForTest = false
        runCatching {
            runShellCommand("cmd notification disallow_listener $LISTENER_COMPONENT")
        }
    }

    @Test
    fun captureDocumentationScreenshots() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val prefs = PreferencesStore(ctx)
        prefs.savePolicy(
            PolicyConfig(
                mode = DetectionMode.CONSERVATIVE,
                skipAction = SkipAction.SKIP_ONLY,
                musicBrainzEnabled = true,
                protectKnownHumanHomonyms = true,
                skipOnAiDisclosure = true,
                autoSyncEnabled = true,
                autoSyncWifiOnly = true,
                themeMode = ThemeMode.DARK,
                serverUrl = ""
            )
        )
        val now = System.currentTimeMillis()
        prefs.saveLastFeedsSyncMs(now - 5L * 60_000L)

        val container = AppContainer.initForTest(
            context = ctx,
            mbBaseUrl = "http://127.0.0.1:1/",
            mbMinGapMs = 0L,
            mbRetryBaseDelayMs = 0L,
            mbMaxRetryAttempts = 0
        )

        container.setFeedCacheEntriesForTest(
            mapOf(
                "mankidev-aimusic" to listOf(
                    FeedEntry("mankidev-aimusic", name = "Glass Harbor", channelId = "UCAI000000000000000001", score = 9),
                    FeedEntry("mankidev-aimusic", name = "Slop Machine", channelId = "UCAI000000000000000002", score = 10),
                    FeedEntry("mankidev-aimusic", name = "Prompted Pulse", channelId = "UCAI000000000000000003", score = 8),
                    FeedEntry("mankidev-aimusic", name = "Echo Farm", channelId = "UCAI000000000000000004", score = 9)
                ),
                "soul-over-ai" to listOf(
                    FeedEntry("soul-over-ai", name = "The Velvet Sundown", channelId = "UCAI000000000000000010", score = 10),
                    FeedEntry("soul-over-ai", name = "Breaking Rust", channelId = "UCAI000000000000000011", score = 10),
                    FeedEntry("soul-over-ai", name = "Xania Monet", channelId = "UCAI000000000000000012", score = 10)
                ),
                "aislist" to listOf(
                    FeedEntry("aislist", channelId = "UCAI000000000000000021", score = 10),
                    FeedEntry("aislist", channelId = "UCAI000000000000000022", score = 10),
                    FeedEntry("aislist", channelId = "UCAI000000000000000023", score = 10),
                    FeedEntry("aislist", channelId = "UCAI000000000000000024", score = 10)
                )
            )
        )

        container.verifiedHumanStore.put(
            VerifiedHumanRecord(
                artistKey = "portishead",
                artistName = "Portishead",
                mbid = "mbid-portishead",
                earliestYear = 1991,
                hasHumanLinks = true,
                source = "musicbrainz",
                reason = "MusicBrainz lists artist since 1991",
                verifiedAtMs = now
            )
        )
        container.verifiedHumanStore.put(
            VerifiedHumanRecord(
                artistKey = "morcheeba",
                artistName = "Morcheeba",
                mbid = "mbid-morcheeba",
                earliestYear = 1995,
                hasHumanLinks = true,
                source = "musicbrainz",
                reason = "MusicBrainz lists artist since 1995",
                verifiedAtMs = now
            )
        )
        container.verifiedHumanStore.put(
            VerifiedHumanRecord(
                artistKey = "katseye",
                artistName = "KATSEYE",
                mbid = "mbid-katseye",
                earliestYear = 2023,
                hasHumanLinks = true,
                source = "musicbrainz",
                reason = "Verified music/touring links on MusicBrainz",
                verifiedAtMs = now
            )
        )
        container.refreshVerifiedHumansCount()
        assertEquals(3, container.verifiedHumansCount.value)

        val pkg = "com.google.android.apps.youtube.music"
        container.recordHistory(
            HistoryEntry(
                timestampMs = now - 180_000L,
                packageName = pkg,
                artist = "Portishead",
                title = "Roads",
                verdict = "ALLOW",
                matchedRule = "verified_human_cached",
                skipped = false
            )
        )
        container.recordHistory(
            HistoryEntry(
                timestampMs = now - 90_000L,
                packageName = pkg,
                artist = "The Velvet Sundown",
                title = "Let it Burn",
                verdict = "SKIP",
                matchedRule = "community_blocklist_artist",
                skipped = true
            )
        )
        container.recordHistory(
            HistoryEntry(
                timestampMs = now - 15_000L,
                packageName = pkg,
                artist = "KATSEYE",
                title = "Gabriela",
                verdict = "ALLOW",
                matchedRule = "verified_human_cached",
                skipped = false
            )
        )
        container.updateNowPlaying("KATSEYE — Gabriela")

        scenario = ActivityScenario.launch(MainActivity::class.java)
        composeRule.waitForIdle()
        composeRule.onNodeWithText("human-tracks").assertIsDisplayed()
        composeRule.onNodeWithText("Media Session Access: Active").assertIsDisplayed()

        val expectedFiles = mutableListOf<String>()
        for ((themeMode, suffix) in listOf(ThemeMode.DARK to "dark", ThemeMode.LIGHT to "light")) {
            container.updatePolicy(container.policy.value.copy(themeMode = themeMode))
            composeRule.waitForIdle()
            Thread.sleep(250)

            composeRule.onNodeWithText("Dashboard").performClick()
            composeRule.waitForIdle()
            composeRule.onAllNodesWithText("KATSEYE — Gabriela").fetchSemanticsNodes().let {
                assertTrue("Expected KATSEYE — Gabriela on Dashboard", it.isNotEmpty())
            }
            val dashFile = "android-dashboard-$suffix.png"
            capturePng(outDir, dashFile)
            expectedFiles.add(dashFile)

            composeRule.onNodeWithText("Lists & Feeds").performClick()
            composeRule.waitForIdle()
            composeRule.onNodeWithText("Cached: 3 verified human artists", substring = true).assertIsDisplayed()
            val listsFile = "android-lists-$suffix.png"
            capturePng(outDir, listsFile)
            expectedFiles.add(listsFile)

            composeRule.onNodeWithText("Policy & Server").performClick()
            composeRule.waitForIdle()
            composeRule.onNodeWithText("Detection Mode").assertIsDisplayed()
            val policyFile = "android-policy-$suffix.png"
            capturePng(outDir, policyFile)
            expectedFiles.add(policyFile)
        }

        for (name in expectedFiles) {
            val file = File(outDir, name)
            assertTrue("Missing screenshot file: ${file.absolutePath}", file.exists() && file.length() > 10_000L)
        }
    }

    private fun capturePng(dir: File, filename: String) {
        composeRule.waitForIdle()
        Thread.sleep(200)

        val rawBitmap = runCatching {
            composeRule.onRoot().captureToImage().asAndroidBitmap()
        }.getOrElse {
            InstrumentationRegistry.getInstrumentation().uiAutomation.takeScreenshot()
                ?: error("Both captureToImage and uiAutomation.takeScreenshot returned null for $filename")
        }

        val bitmap = if (rawBitmap.config == Bitmap.Config.HARDWARE) {
            rawBitmap.copy(Bitmap.Config.ARGB_8888, false)
        } else {
            rawBitmap
        }
        try {
            assertTrue("Unexpected bitmap dimensions for $filename: ${bitmap.width}x${bitmap.height}", bitmap.width >= 300 && bitmap.height >= 500)

            val colors = mutableSetOf<Int>()
            for (gx in 1..4) {
                for (gy in 1..5) {
                    val x = (bitmap.width * gx) / 5
                    val y = (bitmap.height * gy) / 6
                    colors.add(bitmap.getPixel(x, y))
                }
            }
            assertTrue("Screenshot $filename appears uniform/blank (only ${colors.size} color)", colors.size >= 2)

            val target = File(dir, filename)
            FileOutputStream(target).use { out ->
                assertTrue("Failed compressing PNG $filename", bitmap.compress(Bitmap.CompressFormat.PNG, 100, out))
            }
            assertTrue("Screenshot $filename unexpectedly small: ${target.length()} bytes", target.length() > 10_000L)
        } finally {
            if (bitmap !== rawBitmap) {
                bitmap.recycle()
            }
            rawBitmap.recycle()
        }
    }

    private fun runShellCommand(cmd: String): String {
        val pfd = InstrumentationRegistry.getInstrumentation().uiAutomation.executeShellCommand(cmd)
        return ParcelFileDescriptor.AutoCloseInputStream(pfd).use { it.readBytes().toString(Charsets.UTF_8) }
    }

    companion object {
        private const val LISTENER_COMPONENT =
            "io.github.scubadam.humantracks/io.github.scubadam.humantracks.service.TrackGuardNotificationService"
    }
}
