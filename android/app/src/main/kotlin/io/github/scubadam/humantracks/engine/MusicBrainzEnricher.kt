package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import java.util.concurrent.ConcurrentHashMap

class MusicBrainzEnricher(
    private val musicBrainz: MusicBrainzLookup,
    private val verifiedHumanStore: VerifiedHumanStore,
    private val verdictCacheStore: VerdictCacheStore,
    private val scope: CoroutineScope,
    private val onVerifiedSaved: () -> Unit = {},
    private val retryDelaysMs: List<Long> = listOf(2_000L, 6_000L),
    private val nowMs: () -> Long = { System.currentTimeMillis() },
    private val negativeCacheTtlMs: Long = 24L * 60L * 60L * 1000L,
    private val maxConcurrentQueue: Int = 32
) {
    private val inFlight = ConcurrentHashMap.newKeySet<String>()

    fun enqueue(artist: String, policy: PolicyConfig) {
        val cleaned = artist.trim()
        val key = ArtistNormalizer.artistKey(cleaned)
        if (key.isEmpty() || !policy.musicBrainzEnabled || policy.mode == DetectionMode.BLOCKLIST_ONLY) {
            return
        }
        val existing = verifiedHumanStore.get(key)
        if (existing != null && VerdictEngine.isVerifiedHumanRecord(existing, policy.humanCutoffYear)) {
            return
        }
        if (verdictCacheStore.get(VerdictEngine.CACHE_NS_VERDICT, key, nowMs(), negativeCacheTtlMs) != null) {
            return
        }
        if (inFlight.size >= maxConcurrentQueue || !inFlight.add(key)) {
            return
        }

        scope.launch {
            try {
                val maxAttempts = 1 + retryDelaysMs.size
                for (attempt in 0 until maxAttempts) {
                    val ev = musicBrainz.lookupArtist(cleaned)
                    if (ev != null) {
                        if (VerdictEngine.isVerifiedHumanEvidence(ev, policy.humanCutoffYear)) {
                            verifiedHumanStore.put(
                                VerifiedHumanRecord(
                                    artistKey = key,
                                    artistName = cleaned,
                                    mbid = ev.mbid,
                                    earliestYear = ev.earliestYear,
                                    hasHumanLinks = ev.hasHumanLinks,
                                    source = "musicbrainz",
                                    reason = VerdictEngine.verifiedHumanReason(ev, policy.humanCutoffYear),
                                    verifiedAtMs = nowMs()
                                )
                            )
                            onVerifiedSaved()
                        } else {
                            verdictCacheStore.put(
                                VerdictEngine.CACHE_NS_VERDICT,
                                key,
                                VerdictResult(
                                    artist = cleaned,
                                    title = "",
                                    verdict = "ALLOW",
                                    action = "none",
                                    matchedRule = "conservative_allow_unlisted",
                                    reasons = listOf("not verified on MusicBrainz")
                                ),
                                nowMs(),
                                negativeCacheTtlMs
                            )
                        }
                        break
                    }
                    if (attempt < retryDelaysMs.size) {
                        val waitMs = retryDelaysMs[attempt]
                        if (waitMs > 0L) delay(waitMs)
                    }
                }
            } finally {
                inFlight.remove(key)
            }
        }
    }
}
