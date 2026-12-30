package io.github.scubadam.humantracks

import android.app.job.JobScheduler
import android.net.NetworkCapabilities
import android.os.Build
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import io.github.scubadam.humantracks.service.FeedSyncScheduler
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class MainActivitySmokeInstrumentedTest {

    @get:Rule
    val composeRule = createAndroidComposeRule<MainActivity>()

    @After
    fun tearDown() {
        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        ctx.getSystemService(JobScheduler::class.java)?.cancel(FeedSyncScheduler.SYNC_JOB_ID)
    }

    @Test
    fun launchesMainActivityNavigatesAllTabsAndSchedulesAutoSyncOnRealAndroid() {
        composeRule.onNodeWithText("human-tracks").assertIsDisplayed()
        composeRule.onNodeWithText("Now Playing").assertIsDisplayed()
        composeRule.onNodeWithText("Dashboard").assertIsDisplayed()
        composeRule.onNodeWithText("Lists & Feeds").assertIsDisplayed()
        composeRule.onNodeWithText("Policy & Server").assertIsDisplayed()

        val ctx = InstrumentationRegistry.getInstrumentation().targetContext
        val scheduler = ctx.getSystemService(JobScheduler::class.java)
        assertNotNull("JobScheduler service unavailable", scheduler)
        val pending = scheduler!!.getPendingJob(FeedSyncScheduler.SYNC_JOB_ID)
        assertNotNull("Expected 24h auto-sync job to be scheduled on startup", pending)
        assertEquals(FeedSyncScheduler.SYNC_INTERVAL_MS, pending!!.intervalMillis)
        assertTrue("Expected persisted auto-sync job", pending.isPersisted)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
            assertTrue(
                "Expected unmetered network constraint on auto-sync job",
                pending.requiredNetwork?.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED) == true
            )
        }

        composeRule.onNodeWithText("Lists & Feeds").performClick()
        composeRule.waitForIdle()
        composeRule.onNodeWithText("Human Artist Verification & Verified Lists").assertExists()
        composeRule.onNodeWithText("Clear Verified Cache").assertExists()

        composeRule.onNodeWithText("Policy & Server").performClick()
        composeRule.waitForIdle()
        composeRule.onNodeWithText("App Theme").assertExists()
        composeRule.onNodeWithText("Detection Mode").assertExists()
    }
}
