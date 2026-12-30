package io.github.scubadam.humantracks

import androidx.test.core.app.ApplicationProvider
import io.github.scubadam.humantracks.engine.FeedEntry
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.ThemeMode
import kotlinx.serialization.json.Json
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner

@RunWith(RobolectricTestRunner::class)
class ThemeAndFeedChooserTest {
    @Test
    fun resolvesThemeModeCorrectly() {
        assertTrue(resolveUseDarkTheme(ThemeMode.SYSTEM, systemInDarkTheme = true))
        assertFalse(resolveUseDarkTheme(ThemeMode.SYSTEM, systemInDarkTheme = false))
        assertTrue(resolveUseDarkTheme(ThemeMode.DARK, systemInDarkTheme = false))
        assertFalse(resolveUseDarkTheme(ThemeMode.LIGHT, systemInDarkTheme = true))
    }

    @Test
    fun deserializesLegacyPolicyJsonWithSafeDefaults() {
        val json = Json { ignoreUnknownKeys = true }
        val decoded = json.decodeFromString<PolicyConfig>("""{"mode":"CONSERVATIVE","minFeedScore":7}""")
        assertEquals(ThemeMode.SYSTEM, decoded.themeMode)
        assertTrue(decoded.disabledFeeds.isEmpty())
        assertTrue(decoded.musicBrainzEnabled)
        assertTrue(decoded.customAllowFeedUrls.isEmpty())
        assertTrue(decoded.autoSyncEnabled)
        assertTrue(decoded.autoSyncWifiOnly)
        assertEquals(7, decoded.minFeedScore)
    }

    @Test
    fun togglesIndividualFeedsAndTracksPerSourceStats() {
        val container = AppContainer.get(ApplicationProvider.getApplicationContext())
        val prevPolicy = container.policy.value
        try {
            container.updatePolicy(PolicyConfig())
            container.setFeedCacheEntriesForTest(
                mapOf(
                    "mankidev-aimusic" to listOf(
                        FeedEntry("mankidev-aimusic", name = "Bot Alpha", channelId = "UC0000000000000000000011", score = 9)
                    ),
                    "soul-over-ai" to listOf(
                        FeedEntry("soul-over-ai", name = "Bot Beta", channelId = "UC0000000000000000000022", score = 10)
                    )
                )
            )

            val initial = container.feedStats.value
            assertEquals(2, initial.artists)
            assertEquals(2, initial.channels)
            val mankiStat = initial.sources.first { it.id == "mankidev-aimusic" }
            assertEquals(1, mankiStat.artistCount)
            assertTrue(mankiStat.enabled)
            assertTrue(mankiStat.synced)
            val aisStat = initial.sources.first { it.id == "aislist" }
            assertFalse(aisStat.synced)
            assertEquals(0, aisStat.artistCount)

            // Disable mankidev-aimusic: drops its entries from active index without wiping cache.
            container.setFeedEnabled("mankidev-aimusic", false)
            assertEquals(1, container.feedStats.value.artists)
            assertNull(container.activeBlockFeedIndex().lookupArtist("Bot Alpha", 1))
            assertNotNull(container.activeBlockFeedIndex().lookupArtist("Bot Beta", 1))

            // Re-enable mankidev-aimusic: entries immediately return from local cache.
            container.setFeedEnabled("mankidev-aimusic", true)
            assertEquals(2, container.feedStats.value.artists)
            assertNotNull(container.activeBlockFeedIndex().lookupArtist("Bot Alpha", 1))

            // Custom verified-human allowlist validation and removal.
            assertNotNull(container.addCustomFeedUrl("ftp://invalid.example/list.txt", FeedKind.HUMAN_ALLOWLIST))
            assertNull(container.addCustomFeedUrl("https://example.org/verified-humans.txt", FeedKind.HUMAN_ALLOWLIST))
            assertEquals(1, container.feedStats.value.sources.count { it.kind == FeedKind.HUMAN_ALLOWLIST })
            container.removeCustomFeedUrl("https://example.org/verified-humans.txt", FeedKind.HUMAN_ALLOWLIST)
            assertEquals(0, container.feedStats.value.sources.count { it.kind == FeedKind.HUMAN_ALLOWLIST })
        } finally {
            container.setFeedCacheEntriesForTest(emptyMap())
            container.updatePolicy(prevPolicy)
            AppContainer.resetForTest()
        }
    }
}
