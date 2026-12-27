package io.github.scubadam.humantracks.service

import android.content.ComponentName
import android.content.Context
import android.media.MediaMetadata
import android.media.session.MediaController
import android.media.session.MediaSessionManager
import android.media.session.PlaybackState
import android.os.Handler
import android.os.Looper
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import io.github.scubadam.humantracks.AppContainer
import io.github.scubadam.humantracks.engine.ArtistNormalizer
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.TrackInput
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

/**
 * Privacy-first sidecar service:
 * NEVER inspects notification text/extras (EXTRA_TEXT, EXTRA_TITLE, EXTRA_BIG_TEXT)
 * of messaging or system notifications. It only attaches MediaController callbacks
 * to user-selected music player packages via MediaSessionManager.
 */
class TrackGuardNotificationService : NotificationListenerService() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val mainHandler = Handler(Looper.getMainLooper())
    private val callbacks = HashMap<MediaController, MediaController.Callback>()
    private var sessionManager: MediaSessionManager? = null
    private var lastTrackKeys = HashMap<String, String>()

    private val sessionsListener = MediaSessionManager.OnActiveSessionsChangedListener { controllers ->
        attachToControllers(controllers.orEmpty())
    }

    override fun onListenerConnected() {
        super.onListenerConnected()
        val mgr = getSystemService(Context.MEDIA_SESSION_SERVICE) as? MediaSessionManager ?: return
        sessionManager = mgr
        val component = ComponentName(this, TrackGuardNotificationService::class.java)
        runCatching {
            mgr.addOnActiveSessionsChangedListener(sessionsListener, component, mainHandler)
            attachToControllers(mgr.getActiveSessions(component))
        }
    }

    override fun onListenerDisconnected() {
        super.onListenerDisconnected()
        sessionManager?.removeOnActiveSessionsChangedListener(sessionsListener)
        detachAll()
    }

    override fun onDestroy() {
        detachAll()
        sessionManager?.removeOnActiveSessionsChangedListener(sessionsListener)
        serviceScope.cancel()
        super.onDestroy()
    }

    // Intentionally a no-op: human-tracks never reads notification content/text.
    override fun onNotificationPosted(sbn: StatusBarNotification?) = Unit

    private fun attachToControllers(controllers: List<MediaController>) {
        val allowed = AppContainer.get(this).policy.value.monitoredPackages
        val activeSet = controllers.filter { pkg ->
            allowed.contains("*") || allowed.contains(pkg.packageName)
        }

        // Remove stale callbacks.
        val iter = callbacks.entries.iterator()
        while (iter.hasNext()) {
            val (controller, cb) = iter.next()
            if (activeSet.none { it.sessionToken == controller.sessionToken }) {
                runCatching { controller.unregisterCallback(cb) }
                iter.remove()
            }
        }

        for (controller in activeSet) {
            if (callbacks.keys.any { it.sessionToken == controller.sessionToken }) continue
            val cb = object : MediaController.Callback() {
                override fun onMetadataChanged(metadata: MediaMetadata?) {
                    handleTrack(controller, metadata)
                }

                override fun onPlaybackStateChanged(state: PlaybackState?) {
                    if (state?.state == PlaybackState.STATE_PLAYING) {
                        handleTrack(controller, controller.metadata)
                    }
                }
            }
            controller.registerCallback(cb, mainHandler)
            callbacks[controller] = cb
            handleTrack(controller, controller.metadata)
        }
    }

    private fun handleTrack(controller: MediaController, metadata: MediaMetadata?) {
        val md = metadata ?: return
        val rawArtist = md.getString(MediaMetadata.METADATA_KEY_ARTIST)
            ?: md.getString(MediaMetadata.METADATA_KEY_ALBUM_ARTIST)
            ?: ""
        val rawTitle = md.getString(MediaMetadata.METADATA_KEY_TITLE) ?: ""
        val rawAlbum = md.getString(MediaMetadata.METADATA_KEY_ALBUM) ?: ""
        val rawSub = md.getString(MediaMetadata.METADATA_KEY_DISPLAY_SUBTITLE) ?: ""

        val split = ArtistNormalizer.splitArtists(rawArtist, rawTitle, rawSub)
        if (split.primary.isEmpty() && split.inferredTitle.isEmpty()) return

        val trackKey = "${ArtistNormalizer.artistKey(split.primary)}::${split.inferredTitle.lowercase()}"
        val pkg = controller.packageName
        if (lastTrackKeys[pkg] == trackKey) return
        lastTrackKeys[pkg] = trackKey

        val container = AppContainer.get(this)
        container.updateNowPlaying("${split.primary} — ${split.inferredTitle}")

        serviceScope.launch {
            val policy = container.policy.value
            val verdict = container.engine.evaluate(
                TrackInput(
                    artist = rawArtist,
                    title = rawTitle,
                    album = rawAlbum,
                    subtitle = rawSub,
                    source = "android_auto",
                    deviceName = pkg
                ),
                policy
            )

            var didSkip = false
            if (verdict.verdict == "SKIP") {
                val (allowed, _) = container.engine.guard.allowSkip(
                    deviceId = pkg,
                    trackKey = trackKey,
                    dedupSeconds = policy.skipDedupSeconds,
                    maxConsecutive = policy.maxConsecutiveSkips,
                    cooldownSeconds = policy.cooldownSeconds
                )
                if (allowed) {
                    didSkip = true
                    MediaControllerDispatcher.dispatch(
                        transport = AndroidPlaybackTransport(controller),
                        action = policy.skipAction
                    )
                }
            }

            container.recordHistory(
                HistoryEntry(
                    timestampMs = System.currentTimeMillis(),
                    packageName = pkg,
                    artist = verdict.artist.ifBlank { split.primary },
                    title = verdict.title.ifBlank { split.inferredTitle },
                    verdict = verdict.verdict,
                    matchedRule = verdict.matchedRule,
                    skipped = didSkip
                )
            )
        }
    }

    private fun detachAll() {
        for ((controller, cb) in callbacks) {
            runCatching { controller.unregisterCallback(cb) }
        }
        callbacks.clear()
    }
}
