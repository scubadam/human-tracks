package io.github.scubadam.humantracks.service

import android.media.session.PlaybackState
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
import org.junit.Assert.assertTrue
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

    @Test
    fun ignoresEmptyArtistAndDedupesAcrossPauseAndStop() {
        val service = TrackGuardNotificationService()
        val pkg = "com.google.android.apps.youtube.music"

        // Transient empty-artist metadata event is ignored.
        assertFalse(service.shouldProcessTrack(pkg, "", "Trigger Hippie", ""))

        // Initial track processes once; empty-artist transition does not reset dedup.
        assertTrue(service.shouldProcessTrack(pkg, "Morcheeba", "Trigger Hippie", ""))
        assertFalse(service.shouldProcessTrack(pkg, "", "Trigger Hippie", ""))
        assertFalse(service.shouldProcessTrack(pkg, "Morcheeba", "Trigger Hippie", ""))

        // PAUSED and STOPPED keep dedup key so resuming does not duplicate history/checks.
        service.onPlaybackStateChangeForTest(pkg, PlaybackState.STATE_PAUSED)
        assertFalse(service.shouldProcessTrack(pkg, "Morcheeba", "Trigger Hippie", ""))
        service.onPlaybackStateChangeForTest(pkg, PlaybackState.STATE_STOPPED)
        assertFalse(service.shouldProcessTrack(pkg, "Morcheeba", "Trigger Hippie", ""))

        // Moving to a different song processes immediately.
        assertTrue(service.shouldProcessTrack(pkg, "Morcheeba", "The Sea", ""))

        // STATE_NONE clears the dedup key.
        service.onPlaybackStateChangeForTest(pkg, PlaybackState.STATE_NONE)
        assertTrue(service.shouldProcessTrack(pkg, "Morcheeba", "The Sea", ""))
    }

    @Test
    fun dedupNormalizesArtistIsolatesPackagesAndParsesFallbackMetadata() {
        val service = TrackGuardNotificationService()
        val pkgA = "com.google.android.apps.youtube.music"
        val pkgB = "com.example.other.music"

        // Artist normalization dedups "- Topic" and case differences for same track title.
        assertTrue(service.shouldProcessTrack(pkgA, "Morcheeba - Topic", "The Sea", ""))
        assertFalse(service.shouldProcessTrack(pkgA, "morcheeba", "The Sea", ""))

        // Fallback artist extraction when rawArtist is empty.
        assertTrue(service.shouldProcessTrack(pkgA, "", "Morcheeba - Blindfold", ""))
        assertTrue(service.shouldProcessTrack(pkgA, "", "Trigger Hippie", "Morcheeba • Fragments of Freedom"))

        // Multi-package isolation: STATE_NONE on pkgA must not clear pkgB's dedup state.
        assertTrue(service.shouldProcessTrack(pkgB, "Morcheeba", "The Sea", ""))
        assertFalse(service.shouldProcessTrack(pkgB, "Morcheeba", "The Sea", ""))
        service.onPlaybackStateChangeForTest(pkgA, PlaybackState.STATE_NONE)
        assertFalse(service.shouldProcessTrack(pkgB, "Morcheeba", "The Sea", ""))
        assertTrue(service.shouldProcessTrack(pkgA, "Morcheeba", "Trigger Hippie", ""))
    }
}
