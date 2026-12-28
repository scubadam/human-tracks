package io.github.scubadam.humantracks.service

import android.os.Bundle
import io.github.scubadam.humantracks.engine.SkipAction
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner

@RunWith(RobolectricTestRunner::class)
class MediaControllerDispatcherTest {
    private class FakeTransport(
        private val actions: List<CustomMediaAction>,
        private var track: String,
        private val advanceOnCustomAction: Boolean
    ) : PlaybackTransport {
        val invokedCustomActions = mutableListOf<String>()
        var skipCalls = 0

        override fun customActions(): List<CustomMediaAction> = actions
        override fun sendCustomAction(action: String, extras: Bundle?) {
            invokedCustomActions.add(action)
            if (advanceOnCustomAction) track = "Next Artist|Next Song"
        }

        override fun skipToNext() {
            skipCalls++
            track = "Next Artist|Next Song"
        }

        override fun currentTrackFingerprint(): String = track
    }

    @Test
    fun skipOnlyInvokesSkipToNextDirectly() = runTest {
        val transport = FakeTransport(
            actions = listOf(CustomMediaAction("CUSTOM_DISLIKE", "Thumbs down")),
            track = "AI|Song 1",
            advanceOnCustomAction = true
        )
        val usedDislike = MediaControllerDispatcher.dispatch(transport, SkipAction.SKIP_ONLY, 0L)
        assertFalse(usedDislike)
        assertEquals(1, transport.skipCalls)
        assertTrue(transport.invokedCustomActions.isEmpty())
    }

    @Test
    fun thumbsDownAndSkipInvokesCustomActionAndSkipsIfTrackDoesNotAdvance() = runTest {
        val autoAdvance = FakeTransport(
            actions = listOf(CustomMediaAction("YTM_THUMBS_DOWN", "Dislike")),
            track = "AI|Song 1",
            advanceOnCustomAction = true
        )
        val usedDislike1 = MediaControllerDispatcher.dispatch(autoAdvance, SkipAction.THUMBS_DOWN_AND_SKIP, 0L)
        assertTrue(usedDislike1)
        assertEquals(listOf("YTM_THUMBS_DOWN"), autoAdvance.invokedCustomActions)
        assertEquals(0, autoAdvance.skipCalls)

        val noAdvance = FakeTransport(
            actions = listOf(CustomMediaAction("ACTION_DISLIKE", "Not interested")),
            track = "AI|Song 2",
            advanceOnCustomAction = false
        )
        val usedDislike2 = MediaControllerDispatcher.dispatch(noAdvance, SkipAction.THUMBS_DOWN_AND_SKIP, 0L)
        assertTrue(usedDislike2)
        assertEquals(listOf("ACTION_DISLIKE"), noAdvance.invokedCustomActions)
        assertEquals(1, noAdvance.skipCalls)
    }

    @Test
    fun findDislikeActionIgnoresUndislikeAndRemoveDislike() {
        val actions = listOf(
            CustomMediaAction("ACTION_UNDISLIKE", "Remove dislike"),
            CustomMediaAction("CUSTOM_DISLIKE", "Thumbs down")
        )
        val picked = MediaControllerDispatcher.findDislikeAction(actions)
        assertEquals("CUSTOM_DISLIKE", picked?.action)
    }
}
