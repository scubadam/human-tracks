package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger

class VerdictEngineTest {
    @Test
    fun evaluatesAllowOverrideBlockDisclosureModesAndHomonymProtection() = runTest {
        val server = MockWebServer()
        server.enqueue(
            MockResponse().setBody(
                """{"artists":[{"id":"mbid-1","name":"Glass Harbor","score":100,"life-span":{"begin":"2012-01-01"}}]}"""
            )
        )
        server.enqueue(MockResponse().setBody("""{"artists":[]}"""))
        server.start()
        try {
            val mb = MusicBrainzClient(baseUrl = server.url("/").toString(), minGapMs = 0L)
            val feed = FeedIndex.fromEntries(
                listOf(
                    FeedEntry("test-feed", name = "Glass Harbor", channelId = "UCAIFARM00000000000001", score = 10),
                    FeedEntry("test-feed", name = "Pure Bot", channelId = "UCAIFARM00000000000002", score = 10)
                )
            )
            val engine = VerdictEngine(feedProvider = { feed }, musicBrainz = mb)

            // 1. Pre-2023 human homonym protected on name-only collision.
            val homonym = engine.evaluate(
                TrackInput(artist = "Glass Harbor", title = "Real Song"),
                PolicyConfig()
            )
            assertEquals("ALLOW", homonym.verdict)
            assertEquals("protected_human_homonym", homonym.matchedRule)

            // 2. Exact channel ID skips even with homonym name.
            val exactChan = engine.evaluate(
                TrackInput(artist = "Glass Harbor", channelId = "UCAIFARM00000000000001"),
                PolicyConfig()
            )
            assertEquals("SKIP", exactChan.verdict)
            assertEquals("community_blocklist_channel", exactChan.matchedRule)

            // 3. User allowlist overrides community blocklist.
            val allowed = engine.evaluate(
                TrackInput(artist = "Pure Bot", channelId = "UCAIFARM00000000000002"),
                PolicyConfig(allowArtists = listOf("Pure Bot"))
            )
            assertEquals("ALLOW", allowed.verdict)
            assertEquals("user_allowlist", allowed.matchedRule)

            // 4. Explicit AI disclosure tag skips immediately.
            val disclosed = engine.evaluate(
                TrackInput(artist = "Anyone", title = "Dream (Made with Suno)"),
                PolicyConfig()
            )
            assertEquals("SKIP", disclosed.verdict)
            assertEquals("ai_disclosure_tag", disclosed.matchedRule)

            // 5. Strict mode skips unverified unknown artist; conservative allows it.
            val strict = engine.evaluate(
                TrackInput(artist = "Brand New Unknown"),
                PolicyConfig(mode = DetectionMode.STRICT)
            )
            assertEquals("SKIP", strict.verdict)
            assertEquals("strict_unverified_artist", strict.matchedRule)

            engine.invalidateCache()
            val conservative = engine.evaluate(
                TrackInput(artist = "Brand New Unknown"),
                PolicyConfig(mode = DetectionMode.CONSERVATIVE)
            )
            assertEquals("ALLOW", conservative.verdict)
            assertEquals("conservative_allow_unlisted", conservative.matchedRule)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun skipGuardPreventsDuplicatesAndTripsCircuitBreaker() {
        var clock = 1_000_000L
        val guard = SkipGuard(nowMs = { clock })

        assertTrue(guard.allowSkip("ytm", "a1:t1", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)
        val dup = guard.allowSkip("ytm", "a1:t1", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60)
        assertFalse(dup.first)
        assertEquals("duplicate_track_dedup", dup.second)

        clock += 5_000L
        assertTrue(guard.allowSkip("ytm", "a2:t2", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)

        clock += 5_000L
        val tripped = guard.allowSkip("ytm", "a3:t3", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60)
        assertFalse(tripped.first)
        assertEquals("circuit_breaker_triggered", tripped.second)

        clock += 61_000L
        assertTrue(guard.allowSkip("ytm", "a3:t3", dedupSeconds = 15, maxConsecutive = 2, cooldownSeconds = 60).first)
    }

    @Test
    fun musicBrainzSecondaryLookupAndAllowFeedAndToggle() = runTest {
        assertTrue(MusicBrainzClient.isTrustedHumanHost("https://artist.bandcamp.com/album/demo"))
        assertTrue(MusicBrainzClient.isTrustedHumanHost("https://www.discogs.com/artist/12345"))
        assertTrue(MusicBrainzClient.isTrustedHumanHost("https://www.setlist.fm/setlists/example-123.html"))
        assertTrue(MusicBrainzClient.isTrustedHumanHost("https://www.songkick.com/artists/12345"))
        assertTrue(MusicBrainzClient.isTrustedHumanHost("https://www.bandsintown.com/a/12345"))
        assertFalse(MusicBrainzClient.isTrustedHumanHost("https://www.wikidata.org/wiki/Q135207113"))
        assertFalse(MusicBrainzClient.isTrustedHumanHost("https://en.wikipedia.org/wiki/Example_Band"))
        assertFalse(MusicBrainzClient.isTrustedHumanHost("https://notbandcamp.com/fake"))
        assertFalse(MusicBrainzClient.isTrustedHumanHost("ftp://bandcamp.com/nope"))

        val server = MockWebServer()
        // 1) Artist search returns match with no life-span begin
        server.enqueue(MockResponse().setBody("""{"artists":[{"id":"mbid-99","name":"Indie Duo","score":100}]}"""))
        // 2) release-group lookup returns 2024 release (still >= 2023)
        server.enqueue(MockResponse().setBody("""{"release-groups":[{"first-release-date":"2024-03-01"}]}"""))
        // 3) url-rels lookup proves human Bandcamp profile
        server.enqueue(
            MockResponse().setBody(
                """{"relations":[{"url":{"resource":"https://indieduo.bandcamp.com"}}]}"""
            )
        )
        server.start()
        try {
            val mb = MusicBrainzClient(baseUrl = server.url("/").toString(), minGapMs = 0L)
            val blockFeed = FeedIndex.fromEntries(listOf(FeedEntry("ai-feed", name = "Verified Human", score = 10)))
            val allowFeed = FeedIndex.fromEntries(listOf(FeedEntry("human-list", name = "Verified Human", score = 10)))
            val engine = VerdictEngine(
                feedProvider = { blockFeed },
                musicBrainz = mb,
                allowFeedProvider = { allowFeed }
            )

            // Community verified-human allowlist feed overrides AI blocklist feed.
            val allowHit = engine.evaluate(TrackInput(artist = "Verified Human"), PolicyConfig())
            assertEquals("ALLOW", allowHit.verdict)
            assertEquals("community_allowlist_feed", allowHit.matchedRule)

            // Strict mode allows artist verified via MusicBrainz trusted Bandcamp link.
            val mbVerified = engine.evaluate(TrackInput(artist = "Indie Duo"), PolicyConfig(mode = DetectionMode.STRICT))
            assertEquals("ALLOW", mbVerified.verdict)
            assertEquals("verified_human_footprint", mbVerified.matchedRule)
            assertTrue(mbVerified.reasons.first().contains("trusted human music profile"))

            // With musicBrainzEnabled=false, strict mode skips without making a MusicBrainz call.
            val reqCountBefore = server.requestCount
            engine.invalidateCache()
            val mbDisabled = engine.evaluate(
                TrackInput(artist = "No Lookup Band"),
                PolicyConfig(mode = DetectionMode.STRICT, musicBrainzEnabled = false)
            )
            assertEquals("SKIP", mbDisabled.verdict)
            assertEquals("strict_unverified_artist", mbDisabled.matchedRule)
            assertEquals(reqCountBefore, server.requestCount)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun verifiedHumanCacheShortCircuitsPreAndPost2023RespectsOverridesAndCollabs() = runTest {
        val verifiedStore = InMemoryVerifiedHumanStore()
        val mbCalls = AtomicInteger(0)
        val mb = object : MusicBrainzLookup {
            override suspend fun lookupArtist(artist: String): HumanEvidence? {
                mbCalls.incrementAndGet()
                return when (artist.lowercase()) {
                    "classic human" -> HumanEvidence(found = true, mbid = "mb-old", earliestYear = 1998, hasHumanLinks = false)
                    "modern band" -> HumanEvidence(found = true, mbid = "mb-new", earliestYear = 2025, hasHumanLinks = true)
                    "blocklisted modern" -> HumanEvidence(found = true, mbid = "mb-bm", earliestYear = 2025, hasHumanLinks = true)
                    else -> HumanEvidence(found = false)
                }
            }
        }
        val blockFeed = FeedIndex.fromEntries(
            listOf(
                FeedEntry("ai-feed", name = "Classic Human", channelId = "UC0000000000000000000011", score = 10),
                FeedEntry("ai-feed", name = "Blocklisted Modern", score = 10),
                FeedEntry("ai-feed", name = "Pure Bot", score = 10)
            )
        )
        val engine = VerdictEngine(
            feedProvider = { blockFeed },
            musicBrainz = mb,
            verifiedHumanStore = verifiedStore
        )

        // First checks verify via MusicBrainz and persist both pre-2023 (homonym) and unlisted >=2023 trusted-profile humans.
        assertEquals("protected_human_homonym", engine.evaluate(TrackInput(artist = "Classic Human"), PolicyConfig()).matchedRule)
        assertEquals("verified_human_footprint", engine.evaluate(TrackInput(artist = "Modern Band", source = VerdictEngine.SOURCE_PREVIEW), PolicyConfig()).matchedRule)
        assertEquals(2, mbCalls.get())
        assertEquals(2, verifiedStore.count())

        // A blocklisted post-2023 artist with hasHumanLinks alone must NOT override an active AI blocklist hit.
        val blocklistedModern = engine.evaluate(TrackInput(artist = "Blocklisted Modern"), PolicyConfig())
        assertEquals("SKIP", blocklistedModern.verdict)
        assertEquals("community_blocklist_artist", blocklistedModern.matchedRule)
        assertEquals(3, mbCalls.get())
        assertEquals(2, verifiedStore.count())
        assertNull(verifiedStore.get("blocklisted modern"))

        // invalidateCache() must NOT clear verified_humans; both now short-circuit AI name checks & MB.
        engine.invalidateCache()
        val cachedOld = engine.evaluate(TrackInput(artist = "Classic Human"), PolicyConfig())
        assertEquals("ALLOW", cachedOld.verdict)
        assertEquals("verified_human_cached", cachedOld.matchedRule)
        assertTrue(cachedOld.cached)

        val cachedModern = engine.evaluate(TrackInput(artist = "Modern Band"), PolicyConfig())
        assertEquals("ALLOW", cachedModern.verdict)
        assertEquals("verified_human_cached", cachedModern.matchedRule)
        assertTrue(cachedModern.cached)
        assertEquals(3, mbCalls.get())

        // Collab safety: verified artist + blocked bot still skips the bot.
        val collab = engine.evaluate(TrackInput(artist = "Classic Human feat. Pure Bot"), PolicyConfig())
        assertEquals("SKIP", collab.verdict)
        assertEquals("community_blocklist_artist", collab.matchedRule)
        assertEquals(4, mbCalls.get())

        // Overrides still win over cached verified humans.
        assertEquals(
            "user_blocklist",
            engine.evaluate(TrackInput(artist = "Classic Human"), PolicyConfig(blockArtists = listOf("Classic Human"))).matchedRule
        )
        assertEquals(
            "ai_disclosure_tag",
            engine.evaluate(TrackInput(artist = "Classic Human", title = "Demo (Made with Suno)"), PolicyConfig()).matchedRule
        )
        assertEquals(
            "community_blocklist_channel",
            engine.evaluate(TrackInput(artist = "Classic Human", channelId = "UC0000000000000000000011"), PolicyConfig()).matchedRule
        )

        // clearVerifiedHumans() wipes permanent cache so next check hits MusicBrainz again.
        engine.clearVerifiedHumans()
        assertEquals(0, verifiedStore.count())
        assertEquals("protected_human_homonym", engine.evaluate(TrackInput(artist = "Classic Human"), PolicyConfig()).matchedRule)
        assertEquals(5, mbCalls.get())
    }

    @Test
    fun remoteServerVerifiedHumanCachesAndConservativePlaybackSkipsSyncLookup() = runTest {
        var remoteOnline = true
        val remote = object : RemoteVerdictSource {
            override suspend fun check(serverUrl: String, apiToken: String, input: TrackInput): VerdictResult? {
                if (!remoteOnline) return null
                return VerdictResult(
                    artist = input.artist,
                    title = input.title,
                    verdict = "ALLOW",
                    action = "none",
                    matchedRule = "verified_human_footprint",
                    reasons = listOf("verified by remote server"),
                    fromRemoteServer = true
                )
            }
        }
        val mbCalls = AtomicInteger(0)
        val enriched = mutableListOf<String>()
        val verifiedStore = InMemoryVerifiedHumanStore()
        val engine = VerdictEngine(
            feedProvider = { FeedIndex() },
            musicBrainz = object : MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): HumanEvidence? {
                    mbCalls.incrementAndGet()
                    return HumanEvidence(found = false)
                }
            },
            remoteServer = remote,
            verifiedHumanStore = verifiedStore,
            onUnverifiedArtistForBackgroundEnrich = { artist, _ -> enriched.add(artist) }
        )

        // Remote verified human gets persisted permanently and short-circuits offline.
        val policyWithServer = PolicyConfig(serverUrl = "http://127.0.0.1:8080")
        assertEquals(
            "verified_human_footprint",
            engine.evaluate(TrackInput(artist = "Server Verified"), policyWithServer).matchedRule
        )
        remoteOnline = false
        val offline = engine.evaluate(TrackInput(artist = "Server Verified"), policyWithServer)
        assertEquals("ALLOW", offline.verdict)
        assertEquals("verified_human_cached", offline.matchedRule)
        assertEquals(0, mbCalls.get())

        // Conservative playback returns immediately without sync MB call and triggers background enricher.
        val unlisted = engine.evaluate(TrackInput(artist = "Unlisted Band"), PolicyConfig(mode = DetectionMode.CONSERVATIVE))
        assertEquals("ALLOW", unlisted.verdict)
        assertEquals("conservative_allow_unlisted", unlisted.matchedRule)
        assertEquals(0, mbCalls.get())
        assertEquals(listOf("Unlisted Band"), enriched)

        // Strict mode and manual preview still query MusicBrainz synchronously.
        engine.evaluate(TrackInput(artist = "Preview Band", source = VerdictEngine.SOURCE_PREVIEW), PolicyConfig(mode = DetectionMode.CONSERVATIVE))
        assertEquals(1, mbCalls.get())
        engine.evaluate(TrackInput(artist = "Strict Band"), PolicyConfig(mode = DetectionMode.STRICT))
        assertEquals(2, mbCalls.get())
    }

    @Test
    fun musicBrainzClientRetries503WithRetryAfterHeader() = runTest {
        val server = MockWebServer()
        server.enqueue(
            MockResponse()
                .setResponseCode(503)
                .setHeader("Retry-After", "1")
                .setBody("""{"error":"busy"}""")
        )
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"artists":[{"id":"mb-retry","name":"Retry Band","score":100,"life-span":{"begin":"2010"}}]}""")
        )
        server.start()
        try {
            val client = MusicBrainzClient(
                baseUrl = server.url("/").toString(),
                minGapMs = 0L,
                maxRetryAttempts = 2,
                retryBaseDelayMs = 0L
            )
            val ev = client.lookupArtist("Retry Band")
            assertNotNull(ev)
            assertTrue(ev!!.found)
            assertEquals(2010, ev.earliestYear)
            assertEquals(2, server.requestCount)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun enricherRetries503PersistsPreAndPost2023DedupsAndCachesNotFound() {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val verifiedStore = InMemoryVerifiedHumanStore()
            val cacheStore = InMemoryVerdictCacheStore()
            val calls = AtomicInteger(0)
            val savedLatch = CountDownLatch(2)
            val mb = object : MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): HumanEvidence? {
                    val n = calls.incrementAndGet()
                    return when (artist) {
                        "Flaky Pre2023" -> if (n == 1) null else HumanEvidence(found = true, mbid = "mb-f1", earliestYear = 2003)
                        "Modern Trusted" -> HumanEvidence(found = true, mbid = "mb-m1", earliestYear = 2025, hasHumanLinks = true)
                        else -> HumanEvidence(found = false)
                    }
                }
            }
            val enricher = MusicBrainzEnricher(
                musicBrainz = mb,
                verifiedHumanStore = verifiedStore,
                verdictCacheStore = cacheStore,
                scope = scope,
                onVerifiedSaved = { savedLatch.countDown() },
                retryDelaysMs = listOf(10L, 10L)
            )
            val policy = PolicyConfig()

            // Duplicate enqueue calls for same artist run only one background fetch sequence.
            enricher.enqueue("Flaky Pre2023", policy)
            enricher.enqueue("flaky pre2023", policy)
            enricher.enqueue("Modern Trusted", policy)
            assertTrue("Timed out waiting for async enrichment", savedLatch.await(5, TimeUnit.SECONDS))
            assertEquals(2, verifiedStore.count())
            assertEquals(2003, verifiedStore.get("flaky pre2023")?.earliestYear)
            assertTrue(verifiedStore.get("modern trusted")?.hasHumanLinks == true)

            // Definitive not-found gets cached in 24h verdict cache so repeat enqueue does nothing.
            enricher.enqueue("Ghost Artist", policy)
            val deadline = System.currentTimeMillis() + 5_000L
            while (System.currentTimeMillis() < deadline &&
                cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "ghost artist", System.currentTimeMillis(), 86_400_000L) == null
            ) {
                Thread.sleep(15)
            }
            assertNotNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "ghost artist", System.currentTimeMillis(), 86_400_000L))
            val callsAfterNotFound = calls.get()
            enricher.enqueue("Ghost Artist", policy)
            Thread.sleep(50)
            assertEquals(callsAfterNotFound, calls.get())
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun post2023ArtistInMusicBrainzWithoutHumanLinksIsNotVerifiedOrCached() = runTest {
        val verifiedStore = InMemoryVerifiedHumanStore()
        val cacheStore = InMemoryVerdictCacheStore()
        val mbCalls = AtomicInteger(0)
        val mb = object : MusicBrainzLookup {
            override suspend fun lookupArtist(artist: String): HumanEvidence? {
                mbCalls.incrementAndGet()
                return HumanEvidence(found = true, mbid = "mb-ai", earliestYear = 2025, hasHumanLinks = false)
            }
        }
        val blockFeed = FeedIndex.fromEntries(listOf(FeedEntry("ai-feed", name = "Cataloged AI Band", score = 10)))
        val engine = VerdictEngine(
            feedProvider = { blockFeed },
            musicBrainz = mb,
            cacheStore = cacheStore,
            verifiedHumanStore = verifiedStore
        )

        // Blocklist collision: skipped, never saved to verified_humans, 2nd call hits CACHE_NS_HOMONYM.
        val blockedFirst = engine.evaluate(TrackInput(artist = "Cataloged AI Band"), PolicyConfig())
        assertEquals("SKIP", blockedFirst.verdict)
        assertEquals("community_blocklist_artist", blockedFirst.matchedRule)
        assertFalse(blockedFirst.cached)
        assertEquals(0, verifiedStore.count())
        assertEquals(1, mbCalls.get())

        val blockedSecond = engine.evaluate(TrackInput(artist = "Cataloged AI Band"), PolicyConfig())
        assertEquals("SKIP", blockedSecond.verdict)
        assertEquals("community_blocklist_artist", blockedSecond.matchedRule)
        assertTrue(blockedSecond.cached)
        assertEquals(1, mbCalls.get())

        // Unlisted in STRICT mode: skipped, never saved to verified_humans, 2nd call hits CACHE_NS_VERDICT.
        val strictFirst = engine.evaluate(TrackInput(artist = "Unlisted AI Band"), PolicyConfig(mode = DetectionMode.STRICT))
        assertEquals("SKIP", strictFirst.verdict)
        assertEquals("strict_unverified_artist", strictFirst.matchedRule)
        assertFalse(strictFirst.cached)
        assertEquals(0, verifiedStore.count())
        assertEquals(2, mbCalls.get())

        val strictSecond = engine.evaluate(TrackInput(artist = "Unlisted AI Band"), PolicyConfig(mode = DetectionMode.STRICT))
        assertEquals("SKIP", strictSecond.verdict)
        assertEquals("strict_unverified_artist", strictSecond.matchedRule)
        assertTrue(strictSecond.cached)
        assertEquals(2, mbCalls.get())

        // Unlisted in SOURCE_PREVIEW (CONSERVATIVE): allowed but still NOT saved to verified_humans.
        val preview = engine.evaluate(
            TrackInput(artist = "Preview AI Band", source = VerdictEngine.SOURCE_PREVIEW),
            PolicyConfig(mode = DetectionMode.CONSERVATIVE)
        )
        assertEquals("ALLOW", preview.verdict)
        assertEquals("conservative_allow_unlisted", preview.matchedRule)
        assertEquals(0, verifiedStore.count())
        assertEquals(3, mbCalls.get())
    }

    @Test
    fun verifiedHumanShortCircuitHonorsPolicyGatesCutoffCollabsAndHomonymEdgeCases() = runTest {
        val verifiedStore = InMemoryVerifiedHumanStore()
        val cacheStore = InMemoryVerdictCacheStore()
        val mbCalls = AtomicInteger(0)
        val enriched = mutableListOf<String>()
        var flakyReturnsNull = true
        val mb = object : MusicBrainzLookup {
            override suspend fun lookupArtist(artist: String): HumanEvidence? {
                mbCalls.incrementAndGet()
                return when (artist.lowercase()) {
                    "classic homonym" -> if (flakyReturnsNull) null else HumanEvidence(found = true, mbid = "mb-ch", earliestYear = 1998)
                    else -> HumanEvidence(found = false)
                }
            }
        }
        val blockFeed = FeedIndex.fromEntries(
            listOf(
                FeedEntry("ai-feed", name = "Artist 2021", score = 10),
                FeedEntry("ai-feed", name = "Modern Band", score = 10),
                FeedEntry("ai-feed", name = "Remote Artist", score = 10),
                FeedEntry("ai-feed", name = "Classic Homonym", score = 10),
                FeedEntry("ai-feed", name = "Pure Bot", score = 10)
            )
        )
        val engine = VerdictEngine(
            feedProvider = { blockFeed },
            musicBrainz = mb,
            cacheStore = cacheStore,
            verifiedHumanStore = verifiedStore,
            onUnverifiedArtistForBackgroundEnrich = { artist, _ -> enriched.add(artist) }
        )

        // Empty artist and blank channel return empty_artist immediately.
        val empty = engine.evaluate(TrackInput(artist = "", title = "Unknown"), PolicyConfig())
        assertEquals("ALLOW", empty.verdict)
        assertEquals("empty_artist", empty.matchedRule)
        assertEquals(0, mbCalls.get())

        // Seed verified_humans with 2021 pre-cutoff, >=2023 trusted profile, and remote_server records.
        verifiedStore.put(VerifiedHumanRecord("artist 2021", "Artist 2021", mbid = "mb-21", earliestYear = 2021, hasHumanLinks = false))
        verifiedStore.put(VerifiedHumanRecord("modern band", "Modern Band", mbid = "mb-mod", earliestYear = 2025, hasHumanLinks = true))
        verifiedStore.put(VerifiedHumanRecord("remote artist", "Remote Artist", source = VerdictEngine.SOURCE_REMOTE_SERVER))

        // Policy gates: musicBrainzEnabled=false and BLOCKLIST_ONLY bypass Step 5b and skip background enrichment.
        assertEquals(
            "community_blocklist_artist",
            engine.evaluate(TrackInput(artist = "Artist 2021"), PolicyConfig(musicBrainzEnabled = false)).matchedRule
        )
        assertEquals(
            "community_blocklist_artist",
            engine.evaluate(TrackInput(artist = "Artist 2021"), PolicyConfig(mode = DetectionMode.BLOCKLIST_ONLY)).matchedRule
        )
        engine.evaluate(TrackInput(artist = "Unlisted Gate"), PolicyConfig(mode = DetectionMode.BLOCKLIST_ONLY))
        assertEquals(0, mbCalls.get())
        assertTrue(enriched.isEmpty())

        // Tightened cutoff year (2020) invalidates year-only 2021 record, while trusted-profile and remote still pass.
        val tightPolicy = PolicyConfig(humanCutoffYear = 2020, protectKnownHumanHomonyms = false)
        assertEquals("community_blocklist_artist", engine.evaluate(TrackInput(artist = "Artist 2021"), tightPolicy).matchedRule)
        assertEquals("verified_human_cached", engine.evaluate(TrackInput(artist = "Modern Band"), tightPolicy).matchedRule)
        assertEquals("verified_human_cached", engine.evaluate(TrackInput(artist = "Remote Artist"), tightPolicy).matchedRule)
        assertEquals(0, mbCalls.get())

        // Collab with both artists verified short-circuits; PRIMARY_ONLY short-circuits via primary artist.
        assertEquals(
            "verified_human_cached",
            engine.evaluate(TrackInput(artist = "Artist 2021 feat. Modern Band"), PolicyConfig()).matchedRule
        )
        assertEquals(
            "verified_human_cached",
            engine.evaluate(
                TrackInput(artist = "Artist 2021 feat. Pure Bot"),
                PolicyConfig(collabPolicy = CollabPolicy.PRIMARY_ONLY)
            ).matchedRule
        )
        assertEquals(0, mbCalls.get())

        // protectKnownHumanHomonyms=false skips without calling MusicBrainz.
        assertEquals(
            "community_blocklist_artist",
            engine.evaluate(TrackInput(artist = "Classic Homonym"), PolicyConfig(protectKnownHumanHomonyms = false)).matchedRule
        )
        assertEquals(0, mbCalls.get())

        // Transient MB null during homonym check skips WITHOUT caching in CACHE_NS_HOMONYM; retry succeeds.
        val homonymFail = engine.evaluate(TrackInput(artist = "Classic Homonym"), PolicyConfig())
        assertEquals("SKIP", homonymFail.verdict)
        assertEquals("community_blocklist_artist", homonymFail.matchedRule)
        assertEquals(1, mbCalls.get())
        assertNull(cacheStore.get(VerdictEngine.CACHE_NS_HOMONYM, "2023|classic homonym", System.currentTimeMillis(), 86_400_000L))

        // First-play collab homonym regression: "Classic Homonym" (verified 1998) + "Pure Bot" (unverified)
        // must SKIP on the very first play while still persisting "Classic Homonym" in verified_humans.
        flakyReturnsNull = false
        val firstPlayCollab = engine.evaluate(TrackInput(artist = "Classic Homonym feat. Pure Bot"), PolicyConfig())
        assertEquals("SKIP", firstPlayCollab.verdict)
        assertEquals("community_blocklist_artist", firstPlayCollab.matchedRule)
        assertNotNull(verifiedStore.get("classic homonym"))
        assertEquals(3, mbCalls.get())
    }

    @Test
    fun remoteNonVerifiedAndPreviewErrorAndConservativeDoNotPolluteCaches() = runTest {
        var nextRemote: VerdictResult? = null
        val remote = object : RemoteVerdictSource {
            override suspend fun check(serverUrl: String, apiToken: String, input: TrackInput): VerdictResult? = nextRemote
        }
        val mbCalls = AtomicInteger(0)
        var returnNullForPreview = true
        val mb = object : MusicBrainzLookup {
            override suspend fun lookupArtist(artist: String): HumanEvidence? {
                mbCalls.incrementAndGet()
                return if (returnNullForPreview) null else HumanEvidence(found = true, mbid = "mb-prev", earliestYear = 2001)
            }
        }
        val cacheStore = InMemoryVerdictCacheStore()
        val verifiedStore = InMemoryVerifiedHumanStore()
        val engine = VerdictEngine(
            feedProvider = { FeedIndex() },
            musicBrainz = mb,
            remoteServer = remote,
            cacheStore = cacheStore,
            verifiedHumanStore = verifiedStore
        )
        val serverPolicy = PolicyConfig(serverUrl = "http://127.0.0.1:8080", skipAction = SkipAction.THUMBS_DOWN_AND_SKIP)

        // Remote conservative ALLOW does NOT save to verified_humans.
        nextRemote = VerdictResult("Maybe Band", "T1", "ALLOW", "none", "conservative_allow_unlisted", listOf("unlisted"), fromRemoteServer = true)
        assertEquals("conservative_allow_unlisted", engine.evaluate(TrackInput(artist = "Maybe Band"), serverPolicy).matchedRule)
        assertEquals(0, verifiedStore.count())

        // Remote SKIP maps action to policy.skipAction.wireName and does NOT save to verified_humans.
        nextRemote = VerdictResult("Bot Band", "T1", "SKIP", "skip_only", "community_blocklist_artist", listOf("blocked"), fromRemoteServer = true)
        val skipRes = engine.evaluate(TrackInput(artist = "Bot Band"), serverPolicy)
        assertEquals("SKIP", skipRes.verdict)
        assertEquals("thumbs_down_and_skip", skipRes.action)
        assertEquals(0, verifiedStore.count())

        // Remote protected_human_homonym DOES save to verified_humans.
        nextRemote = VerdictResult("Homonym Band", "T1", "ALLOW", "none", "protected_human_homonym", listOf("verified"), fromRemoteServer = true)
        assertEquals("protected_human_homonym", engine.evaluate(TrackInput(artist = "Homonym Band"), serverPolicy).matchedRule)
        assertNotNull(verifiedStore.get("homonym band"))

        // CONSERVATIVE playback on unlisted artist does NOT write to CACHE_NS_VERDICT.
        val cons = engine.evaluate(TrackInput(artist = "Play Artist"), PolicyConfig(mode = DetectionMode.CONSERVATIVE))
        assertEquals("conservative_allow_unlisted", cons.matchedRule)
        assertNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "play artist", System.currentTimeMillis(), 86_400_000L))
        assertEquals(0, mbCalls.get())

        // SOURCE_PREVIEW with transient MB null returns conservative_allow_unlisted and does NOT cache the error.
        val previewErr = engine.evaluate(
            TrackInput(artist = "Flaky Preview", source = VerdictEngine.SOURCE_PREVIEW),
            PolicyConfig(mode = DetectionMode.CONSERVATIVE)
        )
        assertEquals("ALLOW", previewErr.verdict)
        assertEquals("conservative_allow_unlisted", previewErr.matchedRule)
        assertEquals(1, mbCalls.get())
        assertNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "flaky preview", System.currentTimeMillis(), 86_400_000L))

        returnNullForPreview = false
        val previewOk = engine.evaluate(
            TrackInput(artist = "Flaky Preview", source = VerdictEngine.SOURCE_PREVIEW),
            PolicyConfig(mode = DetectionMode.CONSERVATIVE)
        )
        assertEquals("ALLOW", previewOk.verdict)
        assertEquals("verified_human_footprint", previewOk.matchedRule)
        assertEquals(2, mbCalls.get())
    }

    @Test
    fun musicBrainzClientEdgePathsAndRetries() = runTest {
        val server = MockWebServer()
        server.start()
        try {
            val client = MusicBrainzClient(
                baseUrl = server.url("/").toString(),
                minGapMs = 0L,
                maxRetryAttempts = 2,
                retryBaseDelayMs = 10L
            )

            // Blank artist returns not found with 0 HTTP requests.
            val blank = client.lookupArtist("   ")
            assertNotNull(blank)
            assertFalse(blank!!.found)
            assertEquals(0, server.requestCount)

            // Low score (< 95) and mismatched name return not found.
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[{"id":"mb-low","name":"Exact Match","score":90,"life-span":{"begin":"2000"}},{"id":"mb-diff","name":"Other Name","score":100,"life-span":{"begin":"2000"}}]}"""
                )
            )
            val mismatch = client.lookupArtist("Exact Match")
            assertNotNull(mismatch)
            assertFalse(mismatch!!.found)
            assertEquals(1, server.requestCount)

            // Missing life-span.begin + release-group 2018-05-01 + untrusted url-rels -> earliestYear=2018, hasHumanLinks=false.
            server.enqueue(MockResponse().setBody("""{"artists":[{"id":"mb-rg","name":"RG Band","score":100}]}"""))
            server.enqueue(MockResponse().setBody("""{"release-groups":[{"first-release-date":"2018-05-01"}]}"""))
            server.enqueue(
                MockResponse().setBody(
                    """{"relations":[{"url":{"resource":"https://open.spotify.com/artist/1"}},{"url":{"resource":"https://notbandcamp.com/x"}}]}"""
                )
            )
            val rgEv = client.lookupArtist("RG Band")
            assertNotNull(rgEv)
            assertTrue(rgEv!!.found)
            assertEquals(2018, rgEv.earliestYear)
            assertFalse(rgEv.hasHumanLinks)
            assertEquals(4, server.requestCount)

            // 429 without Retry-After header retries using retryBaseDelayMs and succeeds.
            server.enqueue(MockResponse().setResponseCode(429).setBody("""{"error":"rate limited"}"""))
            server.enqueue(
                MockResponse().setResponseCode(200).setBody(
                    """{"artists":[{"id":"mb-429","name":"Limit Band","score":100,"life-span":{"begin":"2011"}}]}"""
                )
            )
            val retried429 = client.lookupArtist("Limit Band")
            assertNotNull(retried429)
            assertTrue(retried429!!.found)
            assertEquals(2011, retried429.earliestYear)
            assertEquals(6, server.requestCount)

            // Exhausted 503 retries return null after maxRetryAttempts (2).
            server.enqueue(MockResponse().setResponseCode(503).setBody("busy"))
            server.enqueue(MockResponse().setResponseCode(503).setBody("busy"))
            assertNull(client.lookupArtist("Still Busy"))
            assertEquals(8, server.requestCount)

            // Non-retryable 404 and 500 fail immediately without retrying.
            server.enqueue(MockResponse().setResponseCode(404).setBody("not found"))
            assertNull(client.lookupArtist("Missing Code"))
            assertEquals(9, server.requestCount)

            server.enqueue(MockResponse().setResponseCode(500).setBody("server err"))
            assertNull(client.lookupArtist("Error Code"))
            assertEquals(10, server.requestCount)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun enricherGuardClausesOutageRecoveryQueueCapAndCatalogedAi() {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val verifiedStore = InMemoryVerifiedHumanStore()
            val cacheStore = InMemoryVerdictCacheStore()
            verifiedStore.put(VerifiedHumanRecord("already human", "Already Human", earliestYear = 2000))

            val calls = AtomicInteger(0)
            val outageCalls = AtomicInteger(0)
            val outageLatch = CountDownLatch(3)
            val savedLatch = CountDownLatch(1)
            val outageActive = AtomicBoolean(true)

            val mb = object : MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): HumanEvidence? {
                    calls.incrementAndGet()
                    return when (artist) {
                        "Cataloged AI" -> HumanEvidence(found = true, mbid = "mb-ai", earliestYear = 2025, hasHumanLinks = false)
                        "Outage Band" -> {
                            outageCalls.incrementAndGet()
                            if (outageActive.get()) {
                                outageLatch.countDown()
                                null
                            } else {
                                HumanEvidence(found = true, mbid = "mb-ok", earliestYear = 2012)
                            }
                        }
                        else -> HumanEvidence(found = false)
                    }
                }
            }
            val enricher = MusicBrainzEnricher(
                musicBrainz = mb,
                verifiedHumanStore = verifiedStore,
                verdictCacheStore = cacheStore,
                scope = scope,
                onVerifiedSaved = { savedLatch.countDown() },
                retryDelaysMs = listOf(10L, 10L)
            )

            // Guard clauses: blank, disabled MB, BLOCKLIST_ONLY, and already verified make 0 calls.
            enricher.enqueue("   ", PolicyConfig())
            enricher.enqueue("Disabled Band", PolicyConfig(musicBrainzEnabled = false))
            enricher.enqueue("Blocklist Only Band", PolicyConfig(mode = DetectionMode.BLOCKLIST_ONLY))
            enricher.enqueue("Already Human", PolicyConfig())
            Thread.sleep(50)
            assertEquals(0, calls.get())

            // Cataloged post-2023 AI band (no human links): NOT verified, cached in 24h verdictCacheStore.
            enricher.enqueue("Cataloged AI", PolicyConfig())
            val aiDeadline = System.currentTimeMillis() + 5_000L
            while (System.currentTimeMillis() < aiDeadline &&
                cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "cataloged ai", System.currentTimeMillis(), 86_400_000L) == null
            ) {
                Thread.sleep(15)
            }
            assertNull(verifiedStore.get("cataloged ai"))
            assertNotNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "cataloged ai", System.currentTimeMillis(), 86_400_000L))

            // Prolonged outage: all 3 attempts fail -> NOT stored anywhere, inFlight released, retry recovers.
            enricher.enqueue("Outage Band", PolicyConfig())
            assertTrue("Timed out waiting for outage attempts", outageLatch.await(5, TimeUnit.SECONDS))
            Thread.sleep(50)
            assertEquals(3, outageCalls.get())
            assertNull(verifiedStore.get("outage band"))
            assertNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "outage band", System.currentTimeMillis(), 86_400_000L))

            outageActive.set(false)
            enricher.enqueue("Outage Band", PolicyConfig())
            assertTrue("Timed out waiting for outage recovery", savedLatch.await(5, TimeUnit.SECONDS))
            assertEquals(2012, verifiedStore.get("outage band")?.earliestYear)

            // Queue cap (maxConcurrentQueue = 1): drops 2nd artist while full, succeeds after slot clears.
            val capVerified = InMemoryVerifiedHumanStore()
            val capCache = InMemoryVerdictCacheStore()
            val q1Started = CountDownLatch(1)
            val q1Release = CountDownLatch(1)
            val q1Saved = CountDownLatch(1)
            val q2Saved = CountDownLatch(1)
            val capCalls = AtomicInteger(0)
            val capMb = object : MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): HumanEvidence? {
                    capCalls.incrementAndGet()
                    if (artist == "Queue One") {
                        q1Started.countDown()
                        q1Release.await(5, TimeUnit.SECONDS)
                        return HumanEvidence(found = true, mbid = "mb-q1", earliestYear = 2004)
                    }
                    return HumanEvidence(found = true, mbid = "mb-q2", earliestYear = 2009)
                }
            }
            val capEnricher = MusicBrainzEnricher(
                musicBrainz = capMb,
                verifiedHumanStore = capVerified,
                verdictCacheStore = capCache,
                scope = scope,
                onVerifiedSaved = {
                    if (capVerified.get("queue one") != null) q1Saved.countDown()
                    if (capVerified.get("queue two") != null) q2Saved.countDown()
                },
                retryDelaysMs = listOf(10L),
                maxConcurrentQueue = 1
            )
            capEnricher.enqueue("Queue One", PolicyConfig())
            assertTrue("Timed out waiting for Queue One start", q1Started.await(5, TimeUnit.SECONDS))
            capEnricher.enqueue("Queue Two", PolicyConfig())
            Thread.sleep(40)
            assertEquals(1, capCalls.get())
            assertNull(capVerified.get("queue two"))

            q1Release.countDown()
            assertTrue("Timed out waiting for Queue One save", q1Saved.await(5, TimeUnit.SECONDS))
            Thread.sleep(40)
            capEnricher.enqueue("Queue Two", PolicyConfig())
            assertTrue("Timed out waiting for Queue Two save", q2Saved.await(5, TimeUnit.SECONDS))
            assertEquals(2009, capVerified.get("queue two")?.earliestYear)
        } finally {
            scope.cancel()
        }
    }

    @Test
    fun musicBrainzAiTagsDisambiguationAndWikidataDoNotVerifyAiBands() = runTest {
        val server = MockWebServer()
        server.start()
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val client = MusicBrainzClient(
                baseUrl = server.url("/").toString(),
                minGapMs = 0L,
                maxRetryAttempts = 1,
                retryBaseDelayMs = 0L
            )

            // 1. AI-tagged artist (like The Velvet Sundown) returns aiTagged=true in 1 HTTP call (no secondary lookups).
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[{"id":"mb-ai-1","type":"Other","score":100,"name":"Synthetic Sunset","life-span":{"ended":null},"tags":[{"count":7,"name":"ai"},{"count":5,"name":"ai generated"},{"count":2,"name":"ai slop"}]}]}"""
                )
            )
            val taggedEv = client.lookupArtist("Synthetic Sunset")
            assertNotNull(taggedEv)
            assertTrue(taggedEv!!.found)
            assertTrue(taggedEv.aiTagged)
            assertFalse(taggedEv.hasHumanLinks)
            assertEquals(0, taggedEv.earliestYear)
            assertEquals(1, server.requestCount)

            // 2. AI disambiguation artist (like Breaking Rust / Xania Monet) returns aiTagged=true in 1 HTTP call.
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[{"id":"mb-ai-2","score":100,"name":"Rust Bot","disambiguation":"AI artist","life-span":{"ended":null},"tags":[{"count":4,"name":"ai"}]}]}"""
                )
            )
            val disambigEv = client.lookupArtist("Rust Bot")
            assertNotNull(disambigEv)
            assertTrue(disambigEv!!.aiTagged)
            assertEquals(2, server.requestCount)

            // 3. Detail-only AI tag overrides even a Bandcamp link returned in url-rels.
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[{"id":"mb-ai-3","score":100,"name":"Hidden Bot","life-span":{}}]}"""
                )
            )
            server.enqueue(MockResponse().setBody("""{"release-groups":[]}"""))
            server.enqueue(
                MockResponse().setBody(
                    """{"tags":[{"count":2,"name":"ai-generated"}],"relations":[{"url":{"resource":"https://hiddenbot.bandcamp.com"}}]}"""
                )
            )
            val detailAiEv = client.lookupArtist("Hidden Bot")
            assertNotNull(detailAiEv)
            assertTrue(detailAiEv!!.aiTagged)
            assertFalse(detailAiEv.hasHumanLinks)
            assertEquals(5, server.requestCount)
            assertTrue(server.takeRequest().path!!.startsWith("/ws/2/artist/?query="))
            server.takeRequest()
            server.takeRequest()
            server.takeRequest()
            assertTrue(server.takeRequest().path!!.contains("inc=url-rels+tags"))

            // 4. Undated artist with ONLY wikidata.org / wikipedia.org links is NOT verified as human.
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[{"id":"mb-wiki","score":100,"name":"Wiki Only Act","life-span":{}}]}"""
                )
            )
            server.enqueue(MockResponse().setBody("""{"release-groups":[]}"""))
            server.enqueue(
                MockResponse().setBody(
                    """{"tags":[],"relations":[{"url":{"resource":"https://www.wikidata.org/wiki/Q999999"}},{"url":{"resource":"https://en.wikipedia.org/wiki/Wiki_Only_Act"}}]}"""
                )
            )
            val wikiOnlyEv = client.lookupArtist("Wiki Only Act")
            assertNotNull(wikiOnlyEv)
            assertFalse(wikiOnlyEv!!.aiTagged)
            assertFalse(wikiOnlyEv.hasHumanLinks)
            assertEquals(0, wikiOnlyEv.earliestYear)

            // 5. True homonym: search returns BOTH a 2025 AI-tagged entry and a 1998 human entry -> picks human.
            server.enqueue(
                MockResponse().setBody(
                    """{"artists":[
                        {"id":"mb-sol-ai","score":100,"name":"Solaris","disambiguation":"AI artist","life-span":{"begin":"2025"},"tags":[{"count":3,"name":"ai"}]},
                        {"id":"mb-sol-human","score":100,"name":"Solaris","disambiguation":"rock band","life-span":{"begin":"1998"},"tags":[{"count":2,"name":"rock"}]}
                    ]}"""
                )
            )
            val homonymEv = client.lookupArtist("Solaris")
            assertNotNull(homonymEv)
            assertFalse(homonymEv!!.aiTagged)
            assertEquals("mb-sol-human", homonymEv.mbid)
            assertEquals(1998, homonymEv.earliestYear)

            // Verify VerdictEngine (blocklist, STRICT, SOURCE_PREVIEW) and MusicBrainzEnricher never verify/cache aiTagged or Wiki-only.
            val verifiedStore = InMemoryVerifiedHumanStore()
            val cacheStore = InMemoryVerdictCacheStore()
            val stubMb = object : MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): HumanEvidence? = when (artist) {
                    "Synthetic Sunset" -> HumanEvidence(found = true, mbid = "mb-ai-1", earliestYear = 2015, hasHumanLinks = true, aiTagged = true)
                    "Wiki Only Act" -> HumanEvidence(found = true, mbid = "mb-wiki", earliestYear = 0, hasHumanLinks = false, aiTagged = false)
                    else -> HumanEvidence(found = false)
                }
            }
            val blockFeed = FeedIndex.fromEntries(listOf(FeedEntry("ai-feed", name = "Synthetic Sunset", score = 10)))
            val engine = VerdictEngine(
                feedProvider = { blockFeed },
                musicBrainz = stubMb,
                cacheStore = cacheStore,
                verifiedHumanStore = verifiedStore
            )

            assertEquals("SKIP", engine.evaluate(TrackInput(artist = "Synthetic Sunset"), PolicyConfig()).verdict)
            assertEquals("SKIP", engine.evaluate(TrackInput(artist = "Synthetic Sunset"), PolicyConfig(mode = DetectionMode.STRICT)).verdict)
            assertEquals(
                "conservative_allow_unlisted",
                engine.evaluate(TrackInput(artist = "Wiki Only Act", source = VerdictEngine.SOURCE_PREVIEW), PolicyConfig()).matchedRule
            )
            engine.invalidateCache()
            assertEquals(
                "strict_unverified_artist",
                engine.evaluate(TrackInput(artist = "Wiki Only Act"), PolicyConfig(mode = DetectionMode.STRICT)).matchedRule
            )
            assertEquals(0, verifiedStore.count())

            val enricher = MusicBrainzEnricher(
                musicBrainz = stubMb,
                verifiedHumanStore = verifiedStore,
                verdictCacheStore = cacheStore,
                scope = scope,
                retryDelaysMs = listOf(10L)
            )
            enricher.enqueue("Synthetic Sunset", PolicyConfig())
            val deadline = System.currentTimeMillis() + 5_000L
            while (System.currentTimeMillis() < deadline &&
                cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "synthetic sunset", System.currentTimeMillis(), 86_400_000L) == null
            ) {
                Thread.sleep(15)
            }
            assertEquals(0, verifiedStore.count())
            assertNotNull(cacheStore.get(VerdictEngine.CACHE_NS_VERDICT, "synthetic sunset", System.currentTimeMillis(), 86_400_000L))
        } finally {
            scope.cancel()
            server.shutdown()
        }
    }
}
