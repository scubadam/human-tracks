package io.github.scubadam.humantracks.service

import android.media.session.MediaController
import android.media.session.PlaybackState
import android.os.Bundle
import io.github.scubadam.humantracks.engine.SkipAction
import kotlinx.coroutines.delay

data class CustomMediaAction(
    val action: String,
    val name: String
)

interface PlaybackTransport {
    fun customActions(): List<CustomMediaAction>
    fun sendCustomAction(action: String, extras: Bundle?)
    fun skipToNext()
    fun currentTrackFingerprint(): String
}

class AndroidPlaybackTransport(private val controller: MediaController) : PlaybackTransport {
    override fun customActions(): List<CustomMediaAction> {
        val actions = controller.playbackState?.customActions ?: return emptyList()
        return actions.map { CustomMediaAction(it.action.orEmpty(), it.name?.toString().orEmpty()) }
    }

    override fun sendCustomAction(action: String, extras: Bundle?) {
        controller.transportControls.sendCustomAction(action, extras)
    }

    override fun skipToNext() {
        controller.transportControls.skipToNext()
    }

    override fun currentTrackFingerprint(): String {
        val md = controller.metadata ?: return ""
        val artist = md.getString(android.media.MediaMetadata.METADATA_KEY_ARTIST).orEmpty().trim()
        val title = md.getString(android.media.MediaMetadata.METADATA_KEY_TITLE).orEmpty().trim()
        if (artist.isEmpty() && title.isEmpty()) return ""
        return "$artist|$title"
    }
}

object MediaControllerDispatcher {
    private val dislikeKeywords = listOf("dislike", "thumbs_down", "thumbs down", "thumb_down", "not_interested")
    private val negateKeywords = listOf("undislike", "remove_dislike", "remove dislike", "un_dislike", "clear_dislike")

    fun findDislikeAction(actions: List<CustomMediaAction>): CustomMediaAction? {
        return actions.firstOrNull { ca ->
            val combined = "${ca.action} ${ca.name}".lowercase()
            negateKeywords.none { combined.contains(it) } &&
                dislikeKeywords.any { combined.contains(it) }
        }
    }

    /**
     * Executes skip_only or thumbs_down_and_skip.
     * Returns true if a thumbs-down custom action was invoked, false if skipToNext was used directly.
     */
    suspend fun dispatch(
        transport: PlaybackTransport,
        action: SkipAction,
        verifyAdvanceDelayMs: Long = 750L
    ): Boolean {
        if (action == SkipAction.SKIP_ONLY) {
            transport.skipToNext()
            return false
        }

        val before = transport.currentTrackFingerprint()
        val dislike = findDislikeAction(transport.customActions())
        if (dislike == null) {
            transport.skipToNext()
            return false
        }

        transport.sendCustomAction(dislike.action, null)
        if (verifyAdvanceDelayMs > 0L) {
            delay(verifyAdvanceDelayMs)
        }
        val after = transport.currentTrackFingerprint()
        if (before.isNotEmpty() && before == after) {
            // Ensure track still skips if the player only recorded dislike without advancing.
            transport.skipToNext()
        }
        return true
    }
}
