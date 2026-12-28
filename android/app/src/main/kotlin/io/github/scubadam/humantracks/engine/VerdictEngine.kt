package io.github.scubadam.humantracks.engine

import com.google.re2j.Pattern

class VerdictEngine(
    private val feedProvider: () -> FeedIndex,
    private val musicBrainz: MusicBrainzLookup? = null,
    private val remoteServer: RemoteVerdictSource? = null,
    val guard: SkipGuard = SkipGuard(),
    private val nowMs: () -> Long = { System.currentTimeMillis() },
    private val cacheTtlMs: Long = 24L * 60L * 60L * 1000L,
    private val maxCacheEntries: Int = 512,
    private val allowFeedProvider: () -> FeedIndex = { FeedIndex() }
) {
    private data class CacheEntry(val result: VerdictResult, val cachedAtMs: Long)

    private val cache = object : LinkedHashMap<String, CacheEntry>(64, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, CacheEntry>?): Boolean {
            return size > maxCacheEntries
        }
    }
    private val homonymCache = object : LinkedHashMap<String, CacheEntry>(64, 0.75f, true) {
        override fun removeEldestEntry(eldest: MutableMap.MutableEntry<String, CacheEntry>?): Boolean {
            return size > maxCacheEntries
        }
    }
    private val compiledPatterns = LinkedHashMap<String, Pattern>()

    @Synchronized
    fun invalidateCache() {
        cache.clear()
        homonymCache.clear()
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

        // 5. Community blocklist check with TTL-cached pre-cutoff human-homonym protection.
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
        for (candidate in artistsToCheck) {
            val hit = index.lookupArtist(candidate, policy.minFeedScore) ?: continue
            if (policy.protectKnownHumanHomonyms && policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY && musicBrainz != null) {
                val hKey = "${policy.humanCutoffYear}|${ArtistNormalizer.artistKey(candidate)}"
                getCached(homonymCache, hKey)?.let { cached ->
                    return cached.copy(artist = split.primary, title = split.inferredTitle, cached = true)
                }
                val ev = musicBrainz.lookupArtist(candidate)
                if (ev != null) {
                    val res = if (isVerifiedHuman(ev, policy.humanCutoffYear)) {
                        val reason = if (ev.earliestYear in 1 until policy.humanCutoffYear) {
                            "name '$candidate' appears in ${hit.feed}, but MusicBrainz lists artist since ${ev.earliestYear}"
                        } else {
                            "name '$candidate' appears in ${hit.feed}, but MusicBrainz links a trusted human music profile"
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
                    putCached(homonymCache, hKey, res)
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

        // 6. On-device TTL/LRU cache lookup.
        val cacheKey = chanKey.ifEmpty { ArtistNormalizer.artistKey(split.primary) }
        getCached(cache, cacheKey)?.let { return it.copy(cached = true) }

        // 7. Live MusicBrainz verification (never cache transient errors).
        var providerErrored = false
        val result = if (policy.musicBrainzEnabled && policy.mode != DetectionMode.BLOCKLIST_ONLY && musicBrainz != null && split.primary.isNotEmpty()) {
            val ev = musicBrainz.lookupArtist(split.primary)
            if (ev == null) {
                providerErrored = true
            }
            if (ev != null && isVerifiedHuman(ev, policy.humanCutoffYear)) {
                VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "verified_human_footprint",
                    listOf(verifiedHumanReason(ev, policy.humanCutoffYear))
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
            VerdictResult(
                split.primary,
                split.inferredTitle,
                "ALLOW",
                "none",
                "conservative_allow_unlisted",
                listOf("not listed in community or local blocklists")
            )
        }

        if (!providerErrored && cacheKey.isNotEmpty()) {
            putCached(cache, cacheKey, result)
        }
        return result
    }

    private fun isVerifiedHuman(ev: HumanEvidence, cutoffYear: Int): Boolean {
        return ev.found && ((ev.earliestYear in 1 until cutoffYear) || ev.hasHumanLinks)
    }

    private fun verifiedHumanReason(ev: HumanEvidence, cutoffYear: Int): String {
        return if (ev.earliestYear in 1 until cutoffYear) {
            "verified MusicBrainz artist since ${ev.earliestYear}"
        } else {
            "verified MusicBrainz artist with trusted human music profile"
        }
    }

    @Synchronized
    private fun getCached(map: LinkedHashMap<String, CacheEntry>, key: String): VerdictResult? {
        if (key.isEmpty()) return null
        val entry = map[key] ?: return null
        if (nowMs() - entry.cachedAtMs > cacheTtlMs) {
            map.remove(key)
            return null
        }
        return entry.result
    }

    @Synchronized
    private fun putCached(map: LinkedHashMap<String, CacheEntry>, key: String, result: VerdictResult) {
        if (key.isEmpty()) return
        map[key] = CacheEntry(result, nowMs())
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
