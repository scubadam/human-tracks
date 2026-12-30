package io.github.scubadam.humantracks.engine

import com.google.re2j.Pattern

interface VerdictCacheStore {
    fun get(namespace: String, key: String, nowMs: Long, ttlMs: Long): VerdictResult?
    fun put(namespace: String, key: String, result: VerdictResult, nowMs: Long, ttlMs: Long)
    fun clear()
}

data class VerifiedHumanRecord(
    val artistKey: String,
    val artistName: String,
    val mbid: String = "",
    val earliestYear: Int = 0,
    val hasHumanLinks: Boolean = false,
    val source: String = "musicbrainz",
    val reason: String = "",
    val verifiedAtMs: Long = 0L
)

interface VerifiedHumanStore {
    fun get(artistKey: String): VerifiedHumanRecord?
    fun put(record: VerifiedHumanRecord)
    fun count(): Int
    fun clear()
}

class InMemoryVerifiedHumanStore : VerifiedHumanStore {
    private val entries = LinkedHashMap<String, VerifiedHumanRecord>()

    @Synchronized
    override fun get(artistKey: String): VerifiedHumanRecord? {
        if (artistKey.isEmpty()) return null
        return entries[artistKey]
    }

    @Synchronized
    override fun put(record: VerifiedHumanRecord) {
        if (record.artistKey.isEmpty()) return
        entries[record.artistKey] = record
    }

    @Synchronized
    override fun count(): Int = entries.size

    @Synchronized
    override fun clear() {
        entries.clear()
    }
}

class InMemoryVerdictCacheStore(
    private val maxEntries: Int = 512
) : VerdictCacheStore {
    private data class CacheEntry(val result: VerdictResult, val cachedAtMs: Long)

    private val entries = object : LinkedHashMap<String, CacheEntry>(64, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, CacheEntry>?): Boolean {
            return size > maxEntries
        }
    }

    private fun compoundKey(namespace: String, key: String): String = "$namespace|$key"

    @Synchronized
    override fun get(namespace: String, key: String, nowMs: Long, ttlMs: Long): VerdictResult? {
        if (key.isEmpty()) return null
        val ck = compoundKey(namespace, key)
        val entry = entries[ck] ?: return null
        if (nowMs - entry.cachedAtMs > ttlMs) {
            entries.remove(ck)
            return null
        }
        return entry.result
    }

    @Synchronized
    override fun put(namespace: String, key: String, result: VerdictResult, nowMs: Long, ttlMs: Long) {
        if (key.isEmpty()) return
        entries[compoundKey(namespace, key)] = CacheEntry(result, nowMs)
    }

    @Synchronized
    override fun clear() {
        entries.clear()
    }
}

class VerdictEngine(
    private val feedProvider: () -> FeedLookup,
    private val musicBrainz: MusicBrainzLookup? = null,
    private val remoteServer: RemoteVerdictSource? = null,
    val guard: SkipGuard = SkipGuard(),
    private val nowMs: () -> Long = { System.currentTimeMillis() },
    private val cacheTtlMs: Long = 24L * 60L * 60L * 1000L,
    private val maxCacheEntries: Int = 512,
    private val allowFeedProvider: () -> FeedLookup = { FeedIndex() },
    private val cacheStore: VerdictCacheStore = InMemoryVerdictCacheStore(maxCacheEntries),
    private val verifiedHumanStore: VerifiedHumanStore = InMemoryVerifiedHumanStore(),
    private val onUnverifiedArtistForBackgroundEnrich: ((artist: String, policy: PolicyConfig) -> Unit)? = null
) {
    private val compiledPatterns = LinkedHashMap<String, Pattern>()

    @Synchronized
    fun invalidateCache() {
        cacheStore.clear()
    }

    @Synchronized
    fun clearVerifiedHumans() {
        verifiedHumanStore.clear()
    }

    suspend fun evaluate(input: TrackInput, policy: PolicyConfig): VerdictResult {
        val split = ArtistNormalizer.splitArtists(input.artist, input.title, input.subtitle)
        if (split.all.isEmpty() && input.channelId.isBlank()) {
            return VerdictResult(
                artist = "",
                title = split.inferredTitle,
                verdict = "ALLOW",
                action = "none",
                matchedRule = "empty_artist",
                reasons = listOf("no artist metadata available")
            )
        }

        val artistsToCheck = if (policy.collabPolicy == CollabPolicy.PRIMARY_ONLY && split.all.size > 1) {
            listOf(split.all.first())
        } else {
            split.all
        }
        val chanKey = ArtistNormalizer.channelKey(input.channelId)
        val actionOnSkip = policy.skipAction.wireName

        // 1. User Allowlist (highest precedence, checked even in connected mode).
        matchUserList(artistsToCheck, chanKey, policy.allowArtists, policy.allowChannelIds, policy.allowPatterns)?.let { reason ->
            return VerdictResult(split.primary, split.inferredTitle, "ALLOW", "none", "user_allowlist", listOf(reason))
        }

        // 1b. Community / custom verified-human allowlist feeds.
        val allowIndex = allowFeedProvider()
        if (chanKey.isNotEmpty()) {
            allowIndex.lookupChannel(chanKey, 1)?.let { hit ->
                return VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "community_allowlist_feed",
                    listOf("channel $chanKey listed in verified-human feed ${hit.feed}")
                )
            }
        }
        for (candidate in artistsToCheck) {
            allowIndex.lookupArtist(candidate, 1)?.let { hit ->
                return VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "community_allowlist_feed",
                    listOf("artist '$candidate' listed in verified-human feed ${hit.feed}")
                )
            }
        }

        // 2. User Blocklist.
        matchUserList(artistsToCheck, chanKey, policy.blockArtists, policy.blockChannelIds, policy.blockPatterns)?.let { reason ->
            return VerdictResult(split.primary, split.inferredTitle, "SKIP", actionOnSkip, "user_blocklist", listOf(reason))
        }

        // 3. Optional self-hosted server check (with seamless fallback if unreachable/offline).
        if (policy.serverUrl.isNotBlank() && remoteServer != null) {
            remoteServer.check(policy.serverUrl, policy.serverApiToken, input)?.let { remote ->
                if (remote.verdict == "ALLOW" &&
                    remote.matchedRule in VERIFIED_HUMAN_RULES &&
                    split.primary.isNotEmpty()
                ) {
                    val pKey = ArtistNormalizer.artistKey(split.primary)
                    if (pKey.isNotEmpty()) {
                        verifiedHumanStore.put(
                            VerifiedHumanRecord(
                                artistKey = pKey,
                                artistName = split.primary,
                                source = SOURCE_REMOTE_SERVER,
                                reason = remote.reasons.firstOrNull().orEmpty(),
                                verifiedAtMs = nowMs()
                            )
                        )
                    }
                }
                return remote.copy(
                    action = if (remote.verdict == "SKIP") actionOnSkip else "none"
                )
            }
        }

        // 4. Explicit AI disclosure tag check (linear-time RE2/J — ReDoS-safe).
        if (policy.skipOnAiDisclosure) {
            val haystack = listOf(input.title, input.album, input.subtitle).joinToString(" ")
            matchRegex(haystack, policy.disclosurePatterns)?.let { pat ->
                return VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "SKIP",
                    actionOnSkip,
                    "ai_disclosure_tag",
                    listOf("matched disclosure pattern $pat")
                )
            }
        }

        // 5a. Exact channel ID community blocklist check (still catches blocked channels masquerading as human bands).
        val index = feedProvider()
        if (chanKey.isNotEmpty()) {
            index.lookupChannel(chanKey, policy.minFeedScore)?.let { hit ->
                return VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "SKIP",
                    actionOnSkip,
                    "community_blocklist_channel",
                    listOf("channel $chanKey listed in ${hit.feed} (score ${hit.score})")
                )
            }
        }

        // 5b. Permanent verified-human cache short-circuit (covers pre-2023, >=2023 trusted profiles, and remote verified).
        val verifiedCandidates = LinkedHashMap<String, VerifiedHumanRecord>()
        if (policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY && artistsToCheck.isNotEmpty()) {
            for (candidate in artistsToCheck) {
                val cKey = ArtistNormalizer.artistKey(candidate)
                val rec = verifiedHumanStore.get(cKey) ?: continue
                if (isVerifiedHumanRecord(rec, policy.humanCutoffYear)) {
                    verifiedCandidates[candidate] = rec
                }
            }
            if (verifiedCandidates.size == artistsToCheck.size) {
                val reasons = verifiedCandidates.values
                    .map { it.reason.ifBlank { "cached verified human artist" } }
                    .distinct()
                return VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "verified_human_cached",
                    reasons,
                    cached = true
                )
            }
        }

        // 5c. Community AI blocklist artist-name check (skipping individually verified collab artists).
        var protectedHomonymResult: VerdictResult? = null
        for (candidate in artistsToCheck) {
            if (candidate in verifiedCandidates) continue
            val hit = index.lookupArtist(candidate, policy.minFeedScore) ?: continue
            if (policy.protectKnownHumanHomonyms && policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY && musicBrainz != null) {
                val hKey = "${policy.humanCutoffYear}|${ArtistNormalizer.artistKey(candidate)}"
                cacheStore.get(CACHE_NS_HOMONYM, hKey, nowMs(), cacheTtlMs)?.let { cached ->
                    val hitResult = cached.copy(artist = split.primary, title = split.inferredTitle, cached = true)
                    if (hitResult.verdict == "ALLOW") {
                        if (protectedHomonymResult == null) protectedHomonymResult = hitResult
                        continue
                    }
                    return hitResult
                }
                val ev = musicBrainz.lookupArtist(candidate)
                if (ev != null) {
                    val res = if (isVerifiedHumanEvidence(ev, policy.humanCutoffYear)) {
                        val reason = if (ev.earliestYear in 1 until policy.humanCutoffYear) {
                            "name '$candidate' appears in ${hit.feed}, but MusicBrainz lists artist since ${ev.earliestYear}"
                        } else {
                            "name '$candidate' appears in ${hit.feed}, but MusicBrainz links a trusted human music profile"
                        }
                        val cKey = ArtistNormalizer.artistKey(candidate)
                        if (cKey.isNotEmpty()) {
                            verifiedHumanStore.put(
                                VerifiedHumanRecord(
                                    artistKey = cKey,
                                    artistName = candidate,
                                    mbid = ev.mbid,
                                    earliestYear = ev.earliestYear,
                                    hasHumanLinks = ev.hasHumanLinks,
                                    source = "musicbrainz",
                                    reason = reason,
                                    verifiedAtMs = nowMs()
                                )
                            )
                        }
                        VerdictResult(
                            split.primary,
                            split.inferredTitle,
                            "ALLOW",
                            "none",
                            "protected_human_homonym",
                            listOf(reason)
                        )
                    } else {
                        VerdictResult(
                            split.primary,
                            split.inferredTitle,
                            "SKIP",
                            actionOnSkip,
                            "community_blocklist_artist",
                            listOf("artist '$candidate' listed in ${hit.feed} (score ${hit.score})")
                        )
                    }
                    cacheStore.put(CACHE_NS_HOMONYM, hKey, res, nowMs(), cacheTtlMs)
                    if (res.verdict == "ALLOW") {
                        if (protectedHomonymResult == null) protectedHomonymResult = res
                        continue
                    }
                    return res
                }
            }
            return VerdictResult(
                split.primary,
                split.inferredTitle,
                "SKIP",
                actionOnSkip,
                "community_blocklist_artist",
                listOf("artist '$candidate' listed in ${hit.feed} (score ${hit.score})")
            )
        }
        if (protectedHomonymResult != null) return protectedHomonymResult

        // 6. Short-term 24h TTL cache lookup (negative/unverified results).
        val cacheKey = chanKey.ifEmpty { ArtistNormalizer.artistKey(split.primary) }
        cacheStore.get(CACHE_NS_VERDICT, cacheKey, nowMs(), cacheTtlMs)?.let { return it.copy(cached = true) }

        // 7. Unlisted artist: query MusicBrainz synchronously only in STRICT mode or manual preview.
        var providerErrored = false
        val needsSyncLookup = policy.musicBrainzEnabled &&
            policy.mode != DetectionMode.BLOCKLIST_ONLY &&
            musicBrainz != null &&
            split.primary.isNotEmpty() &&
            (policy.mode == DetectionMode.STRICT || input.source == SOURCE_PREVIEW)

        val result = if (needsSyncLookup) {
            val ev = musicBrainz.lookupArtist(split.primary)
            if (ev == null) {
                providerErrored = true
            }
            if (ev != null && isVerifiedHumanEvidence(ev, policy.humanCutoffYear)) {
                val reason = verifiedHumanReason(ev, policy.humanCutoffYear)
                val pKey = ArtistNormalizer.artistKey(split.primary)
                if (pKey.isNotEmpty()) {
                    verifiedHumanStore.put(
                        VerifiedHumanRecord(
                            artistKey = pKey,
                            artistName = split.primary,
                            mbid = ev.mbid,
                            earliestYear = ev.earliestYear,
                            hasHumanLinks = ev.hasHumanLinks,
                            source = "musicbrainz",
                            reason = reason,
                            verifiedAtMs = nowMs()
                        )
                    )
                }
                VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "verified_human_footprint",
                    listOf(reason)
                )
            } else if (policy.mode == DetectionMode.STRICT) {
                VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "SKIP",
                    actionOnSkip,
                    "strict_unverified_artist",
                    listOf("strict mode requires verified human footprint or allowlist")
                )
            } else {
                VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "conservative_allow_unlisted",
                    listOf("no positive AI signals detected")
                )
            }
        } else if (policy.mode == DetectionMode.STRICT) {
            VerdictResult(
                split.primary,
                split.inferredTitle,
                "SKIP",
                actionOnSkip,
                "strict_unverified_artist",
                listOf("strict mode requires verified human footprint or allowlist")
            )
        } else {
            if (policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY && split.primary.isNotEmpty()) {
                onUnverifiedArtistForBackgroundEnrich?.invoke(split.primary, policy)
            }
            VerdictResult(
                split.primary,
                split.inferredTitle,
                "ALLOW",
                "none",
                "conservative_allow_unlisted",
                listOf("not listed in community or local blocklists")
            )
        }

        if (!providerErrored && needsSyncLookup && cacheKey.isNotEmpty() && result.matchedRule != "verified_human_footprint") {
            cacheStore.put(CACHE_NS_VERDICT, cacheKey, result, nowMs(), cacheTtlMs)
        }
        return result
    }

    companion object {
        internal const val CACHE_NS_VERDICT = "verdict"
        internal const val CACHE_NS_HOMONYM = "homonym"
        internal const val SOURCE_PREVIEW = "android_preview"
        internal const val SOURCE_REMOTE_SERVER = "remote_server"
        private val VERIFIED_HUMAN_RULES = setOf(
            "verified_human_footprint",
            "protected_human_homonym",
            "verified_human_cached"
        )

        internal fun isVerifiedHumanEvidence(ev: HumanEvidence, cutoffYear: Int): Boolean {
            return ev.found && ((ev.earliestYear in 1 until cutoffYear) || ev.hasHumanLinks)
        }

        internal fun isVerifiedHumanRecord(rec: VerifiedHumanRecord, cutoffYear: Int): Boolean {
            return (rec.earliestYear in 1 until cutoffYear) || rec.hasHumanLinks || rec.source == SOURCE_REMOTE_SERVER
        }

        internal fun verifiedHumanReason(ev: HumanEvidence, cutoffYear: Int): String {
            return if (ev.earliestYear in 1 until cutoffYear) {
                "verified MusicBrainz artist since ${ev.earliestYear}"
            } else {
                "verified MusicBrainz artist with trusted human music profile"
            }
        }
    }

    private fun matchUserList(
        artists: List<String>,
        chanKey: String,
        listArtists: List<String>,
        listChannels: List<String>,
        listPatterns: List<String>
    ): String? {
        if (chanKey.isNotEmpty()) {
            listChannels.firstOrNull { ArtistNormalizer.channelKey(it) == chanKey }?.let {
                return "matched channel ID $it"
            }
        }
        for (artist in artists) {
            val ak = ArtistNormalizer.artistKey(artist)
            listArtists.firstOrNull { ArtistNormalizer.artistKey(it) == ak }?.let {
                return "matched artist $it"
            }
            matchRegex(artist, listPatterns)?.let { pat ->
                return "matched pattern $pat"
            }
        }
        return null
    }

    private fun matchRegex(text: String, patterns: List<String>): String? {
        if (text.isBlank()) return null
        for (raw in patterns) {
            if (raw.isBlank()) continue
            val compiled = compileRe2(raw) ?: continue
            if (compiled.matcher(text).find()) return raw
        }
        return null
    }

    @Synchronized
    private fun compileRe2(raw: String): Pattern? {
        compiledPatterns[raw]?.let { return it }
        val pat = runCatching { Pattern.compile(raw) }.getOrNull() ?: return null
        if (compiledPatterns.size > 256) compiledPatterns.clear()
        compiledPatterns[raw] = pat
        return pat
    }
}
