package io.github.scubadam.humantracks.service

import io.github.scubadam.humantracks.engine.DetectionMode
import io.github.scubadam.humantracks.engine.FeedIndex
import io.github.scubadam.humantracks.engine.HumanEvidence
import io.github.scubadam.humantracks.engine.MusicBrainzLookup
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.TrackInput
import io.github.scubadam.humantracks.engine.VerdictEngine
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner

@RunWith(RobolectricTestRunner::class)
class TrackGuardNotificationServiceTest {
    @Test
    fun onNotificationPostedIsStrictNoOp() {
        val service = TrackGuardNotificationService()
        // Passing null must not throw or access any notification extras.
        service.onNotificationPosted(null)
    }

    @Test
    fun transientMusicBrainzErrorIsNotCachedAndRe2PreventsReDoS() = runTest {
        var calls = 0
        val flakyMb = object : MusicBrainzLookup {
            override suspend fun lookupArtist(artist: String): HumanEvidence? {
                calls++
                return if (calls == 1) null else HumanEvidence(found = true, mbid = "mb-1", earliestYear = 2015)
            }
        }
        val engine = VerdictEngine(feedProvider = { FeedIndex() }, musicBrainz = flakyMb)
        val policy = PolicyConfig(
            mode = DetectionMode.STRICT,
            disclosurePatterns = listOf("(a+)+$") // Classic ReDoS trigger in backtracking java.util.regex
        )

        val first = engine.evaluate(TrackInput(artist = "Indie Band", title = "a".repeat(32) + "!"), policy)
        assertEquals("SKIP", first.verdict)
        assertFalse(first.cached)

        // Second call must retry MB (first null error was NOT cached) and verify human artist.
        val second = engine.evaluate(TrackInput(artist = "Indie Band", title = "Song"), policy)
        assertEquals("ALLOW", second.verdict)
        assertEquals("verified_human_footprint", second.matchedRule)
    }
}
