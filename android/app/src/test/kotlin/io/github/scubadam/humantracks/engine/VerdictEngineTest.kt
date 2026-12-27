package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class VerdictEngineTest {
    @Test
    fun evaluatesAllowOverrideBlockDisclosureModesAndHomonymProtection() = runTest {
        val server = MockWebServer()
        server.enqueue(
            MockResponse().setBody(
                """{"artists":[{"id":"mbid-1","name":"Glass Harbor","score":100,"life-span":{"begin":"2012-01-01"}}]}"""
            )
        )
        server.enqueue(MockResponse().setBody("""{"artists":[]}"""))
        server.start()
        try {
            val mb = MusicBrainzClient(baseUrl = server.url("/").toString(), minGapMs = 0L)
            val feed = FeedIndex.fromEntries(
                listOf(
                    FeedEntry("test-feed", name = "Glass Harbor", channelId = "UCAIFARM00000000000001", score = 10),
                    FeedEntry("test-feed", name = "Pure Bot", channelId = "UCAIFARM00000000000002", score = 10)
                )
            )
            val engine = VerdictEngine(feedProvider = { feed }, musicBrainz = mb)

            // 1. Pre-2023 human homonym protected on name-only collision.
            val homonym = engine.evaluate(
                TrackInput(artist = "Glass Harbor", title = "Real Song"),
                PolicyConfig()
            )
            assertEquals("ALLOW", homonym.verdict)
            assertEquals("protected_human_homonym", homonym.matchedRule)

            // 2. Exact channel ID skips even with homonym name.
            val exactChan = engine.evaluate(
                TrackInput(artist = "Glass Harbor", channelId = "UCAIFARM00000000000001"),
                PolicyConfig()
            )
            assertEquals("SKIP", exactChan.verdict)
            assertEquals("community_blocklist_channel", exactChan.matchedRule)

            // 3. User allowlist overrides community blocklist.
            val allowed = engine.evaluate(
                TrackInput(artist = "Pure Bot", channelId = "UCAIFARM00000000000002"),
                PolicyConfig(allowArtists = listOf("Pure Bot"))
            )
            assertEquals("ALLOW", allowed.verdict)
            assertEquals("user_allowlist", allowed.matchedRule)

            // 4. Explicit AI disclosure tag skips immediately.
            val disclosed = engine.evaluate(
                TrackInput(artist = "Anyone", title = "Dream (Made with Suno)"),
                PolicyConfig()
            )
            assertEquals("SKIP", disclosed.verdict)
            assertEquals("ai_disclosure_tag", disclosed.matchedRule)

            // 5. Strict mode skips unverified unknown artist; conservative allows it.
            val strict = engine.evaluate(
                TrackInput(artist = "Brand New Unknown"),
                PolicyConfig(mode = DetectionMode.STRICT)
            )
            assertEquals("SKIP", strict.verdict)
            assertEquals("strict_unverified_artist", strict.matchedRule)

            engine.invalidateCache()
            val conservative = engine.evaluate(
                TrackInput(artist = "Brand New Unknown"),
                PolicyConfig(mode = DetectionMode.CONSERVATIVE)
            )
            assertEquals("ALLOW", conservative.verdict)
            assertEquals("conservative_allow_unlisted", conservative.matchedRule)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun skipGuardPreventsDuplicatesAndTripsCircuitBreaker() {
        var clock = 1_000_000L
        val guard = SkipGuard(nowMs = { clock })

        assertTrue(guard.allowSkip("ytm", "a1:t1", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)
        val dup = guard.allowSkip("ytm", "a1:t1", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60)
        assertFalse(dup.first)
        assertEquals("duplicate_track_dedup", dup.second)

        clock += 5_000L
        assertTrue(guard.allowSkip("ytm", "a2:t2", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)

        clock += 5_000L
        val tripped = guard.allowSkip("ytm", "a3:t3", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60)
        assertFalse(tripped.first)
        assertEquals("circuit_breaker_triggered", tripped.second)

        clock += 61_000L
        assertTrue(guard.allowSkip("ytm", "a3:t3", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)
    }
}
