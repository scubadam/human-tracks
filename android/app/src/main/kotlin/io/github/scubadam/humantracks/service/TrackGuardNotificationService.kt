package io.github.scubadam.humantracks.service

import android.content.ComponentName
import android.content.Context
import android.media.MediaMetadata
import android.media.session.MediaController
import android.media.session.MediaSession
import android.media.session.MediaSessionManager
import android.media.session.PlaybackState
import android.os.Handler
import android.os.Looper
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import android.util.Log
import io.github.scubadam.humantracks.AppContainer
import io.github.scubadam.humantracks.engine.ArtistNormalizer
import io.github.scubadam.humantracks.engine.HistoryEntry
import io.github.scubadam.humantracks.engine.TrackInput
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.launch
import java.util.concurrent.ConcurrentHashMap

/**
 * Privacy-first sidecar service:
 * NEVER inspects notification text/extras (EXTRA_TEXT, EXTRA_TITLE, EXTRA_BIG_TEXT)
 * of messaging or system notifications. It only attaches MediaController callbacks
 * to user-selected music player packages via MediaSessionManager.
 */
class TrackGuardNotificationService : NotificationListenerService() {
    private val serviceScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private val mainHandler = Handler(Looper.getMainLooper())

    // Keyed by stable MediaSession.Token; mutated strictly on mainHandler.
    private val controllersByToken = HashMap<MediaSession.Token, Pair<MediaController, MediaController.Callback>>()
    private val lastTrackKeys = ConcurrentHashMap<String, String>()
    private var sessionManager: MediaSessionManager? = null
    private var policyObserverJob: Job? = null

    private val sessionsListener = MediaSessionManager.OnActiveSessionsChangedListener { controllers ->
        attachToControllers(controllers.orEmpty())
    }

    override fun onListenerConnected() {
        super.onListenerConnected()
        val mgr = getSystemService(Context.MEDIA_SESSION_SERVICE) as? MediaSessionManager ?: return
        sessionManager = mgr
        val component = ComponentName(this, TrackGuardNotificationService::class.java)
        mainHandler.post {
            runCatching {
                mgr.addOnActiveSessionsChangedListener(sessionsListener, component, mainHandler)
                attachToControllers(mgr.getActiveSessions(component))
            }.onFailure { err ->
                Log.w(TAG, "Failed to register active media session listener", err)
            }
        }
        policyObserverJob?.cancel()
        policyObserverJob = serviceScope.launch {
            AppContainer.get(this@TrackGuardNotificationService).policy
                .map { it.monitoredPackages }
                .distinctUntilChanged()
                .collect {
                    mainHandler.post {
                        runCatching {
                            attachToControllers(sessionManager?.getActiveSessions(component).orEmpty())
                        }.onFailure { err ->
                            Log.w(TAG, "Failed to refresh media sessions after policy change", err)
                        }
                    }
                }
        }
    }

    override fun onListenerDisconnected() {
        super.onListenerDisconnected()
        policyObserverJob?.cancel()
        mainHandler.post {
            runCatching { sessionManager?.removeOnActiveSessionsChangedListener(sessionsListener) }
            detachAll()
        }
    }

    override fun onDestroy() {
        policyObserverJob?.cancel()
        mainHandler.post {
            runCatching { sessionManager?.removeOnActiveSessionsChangedListener(sessionsListener) }
            detachAll()
        }
        serviceScope.cancel()
        super.onDestroy()
    }

    // Intentionally a no-op: human-tracks never reads notification content/text.
    override fun onNotificationPosted(sbn: StatusBarNotification?) = Unit

    private fun attachToControllers(controllers: List<MediaController>) {
        val allowed = AppContainer.get(this).policy.value.monitoredPackages
        val activeSet = controllers.filter { ctrl ->
            allowed.contains("*") || allowed.contains(ctrl.packageName)
        }
        val activeTokens = activeSet.map { it.sessionToken }.toSet()

        val iter = controllersByToken.entries.iterator()
        while (iter.hasNext()) {
            val (token, pair) = iter.next()
            if (token !in activeTokens) {
                runCatching { pair.first.unregisterCallback(pair.second) }
                iter.remove()
            }
        }

        for (controller in activeSet) {
            if (controllersByToken.containsKey(controller.sessionToken)) continue
            val cb = object : MediaController.Callback() {
                override fun onMetadataChanged(metadata: MediaMetadata?) {
                    handleTrack(controller, metadata)
                }

                override fun onPlaybackStateChanged(state: PlaybackState?) {
                    val s = state?.state ?: return
                    if (s == PlaybackState.STATE_PLAYING) {
                        handleTrack(controller, controller.metadata)
                    } else {
                        onPlaybackStateChangeForTest(controller.packageName, s)
                    }
                }
            }
            controller.registerCallback(cb, mainHandler)
            controllersByToken[controller.sessionToken] = controller to cb
            handleTrack(controller, controller.metadata)
        }
    }

    private fun handleTrack(controller: MediaController, metadata: MediaMetadata?) {
        handleMediaTrack(AppContainer.get(this), controller, metadata)
    }

    internal fun handleMediaTrack(
        container: AppContainer,
        controller: MediaController,
        metadata: MediaMetadata?
    ): Job? {
        val md = metadata ?: return null
        val rawArtist = md.getString(MediaMetadata.METADATA_KEY_ARTIST)
            ?: md.getString(MediaMetadata.METADATA_KEY_ALBUM_ARTIST)
            ?: ""
        val rawTitle = md.getString(MediaMetadata.METADATA_KEY_TITLE) ?: ""
        val rawAlbum = md.getString(MediaMetadata.METADATA_KEY_ALBUM) ?: ""
        val rawSub = md.getString(MediaMetadata.METADATA_KEY_DISPLAY_SUBTITLE) ?: ""

        val pkg = controller.packageName
        if (!shouldProcessTrack(pkg, rawArtist, rawTitle, rawSub)) return null
        val split = ArtistNormalizer.splitArtists(rawArtist, rawTitle, rawSub)
        val trackKey = computeTrackKey(rawArtist, rawTitle, rawSub)

        container.updateNowPlaying("${split.primary} — ${split.inferredTitle}")

        return serviceScope.launch {
            runCatching {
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
                    // Abort if playback moved on while evaluating asynchronously so we never skip the wrong song.
                    if (!isSameCurrentTrack(controller, trackKey)) {
                        Log.d(TAG, "Skipping stale verdict for $trackKey; track already changed")
                        return@runCatching
                    }
                    val (allowed, _) = container.engine.guard.allowSkip(
                        deviceId = pkg,
                        trackKey = trackKey,
                        dedupSeconds = policy.skipDedupSeconds,
                        maxConsecutive = policy.maxConsecutiveSkips,
                        cooldownSeconds = policy.cooldownSeconds
                    )
                    if (allowed) {
                        MediaControllerDispatcher.dispatch(
                            transport = AndroidPlaybackTransport(controller),
                            action = policy.skipAction
                        )
                        didSkip = true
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
            }.onFailure { err ->
                Log.w(TAG, "Error handling media track event for $pkg", err)
            }
        }
    }

    private fun isSameCurrentTrack(controller: MediaController, expectedTrackKey: String): Boolean {
        val md = runCatching { controller.metadata }.getOrNull() ?: return false
        val artist = md.getString(MediaMetadata.METADATA_KEY_ARTIST)
            ?: md.getString(MediaMetadata.METADATA_KEY_ALBUM_ARTIST)
            ?: ""
        val title = md.getString(MediaMetadata.METADATA_KEY_TITLE) ?: ""
        val sub = md.getString(MediaMetadata.METADATA_KEY_DISPLAY_SUBTITLE) ?: ""
        return computeTrackKey(artist, title, sub) == expectedTrackKey
    }

    private fun detachAll() {
        for ((_, pair) in controllersByToken) {
            runCatching { pair.first.unregisterCallback(pair.second) }
        }
        controllersByToken.clear()
        lastTrackKeys.clear()
    }

    internal fun shouldProcessTrack(
        pkg: String,
        rawArtist: String?,
        rawTitle: String?,
        rawSub: String?
    ): Boolean {
        val split = ArtistNormalizer.splitArtists(rawArtist, rawTitle, rawSub)
        if (split.primary.isEmpty()) return false
        val trackKey = computeTrackKey(rawArtist.orEmpty(), rawTitle.orEmpty(), rawSub.orEmpty())
        if (lastTrackKeys[pkg] == trackKey) return false
        lastTrackKeys[pkg] = trackKey
        return true
    }

    internal fun onPlaybackStateChangeForTest(pkg: String, state: Int) {
        if (state == PlaybackState.STATE_NONE) {
            lastTrackKeys.remove(pkg)
        }
    }

    companion object {
        private const val TAG = "TrackGuardService"

        internal fun computeTrackKey(rawArtist: String, rawTitle: String, rawSub: String): String {
            val split = ArtistNormalizer.splitArtists(rawArtist, rawTitle, rawSub)
            return "${ArtistNormalizer.artistKey(split.primary)}::${split.inferredTitle.lowercase()}"
        }
    }
}
