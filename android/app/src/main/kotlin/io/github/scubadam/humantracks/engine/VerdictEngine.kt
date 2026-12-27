package io.github.scubadam.humantracks.engine

class VerdictEngine(
    private val feedProvider: () -> FeedIndex,
    private val musicBrainz: MusicBrainzLookup? = null,
    private val remoteServer: RemoteVerdictSource? = null,
    val guard: SkipGuard = SkipGuard()
) {
    private val cache = LinkedHashMap<String, VerdictResult>()

    @Synchronized
    fun invalidateCache() {
        cache.clear()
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

        // 4. Explicit AI disclosure tag check.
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

        // 5. Community blocklist check with pre-cutoff human-homonym protection.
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
            if (policy.protectKnownHumanHomonyms && policy.mode != DetectionMode.BLOCKLIST_ONLY && musicBrainz != null) {
                val ev = musicBrainz.lookupArtist(candidate)
                if (ev.found && ev.earliestYear in 1 until policy.humanCutoffYear) {
                    return VerdictResult(
                        split.primary,
                        split.inferredTitle,
                        "ALLOW",
                        "none",
                        "protected_human_homonym",
                        listOf("name '$candidate' appears in ${hit.feed}, but MusicBrainz lists artist since ${ev.earliestYear}")
                    )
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

        // 6. On-device cache lookup.
        val cacheKey = chanKey.ifEmpty { ArtistNormalizer.artistKey(split.primary) }
        synchronized(cache) {
            cache[cacheKey]?.let { return it.copy(cached = true) }
        }

        // 7. Live MusicBrainz verification for strict mode.
        val result = if (policy.mode != DetectionMode.BLOCKLIST_ONLY && musicBrainz != null && split.primary.isNotEmpty()) {
            val ev = musicBrainz.lookupArtist(split.primary)
            if (ev.found && ev.earliestYear in 1 until policy.humanCutoffYear) {
                VerdictResult(
                    split.primary,
                    split.inferredTitle,
                    "ALLOW",
                    "none",
                    "verified_human_footprint",
                    listOf("verified MusicBrainz artist since ${ev.earliestYear}")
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

        synchronized(cache) {
            if (cacheKey.isNotEmpty()) {
                cache[cacheKey] = result
            }
        }
        return result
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
            val regex = runCatching { Regex(raw) }.getOrNull() ?: continue
            if (regex.containsMatchIn(text)) return raw
        }
        return null
    }
}
