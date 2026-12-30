package io.github.scubadam.humantracks

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import io.github.scubadam.humantracks.data.HumanTracksDatabase
import io.github.scubadam.humantracks.engine.DetectionMode
import io.github.scubadam.humantracks.engine.FeedKind
import io.github.scubadam.humantracks.engine.FeedParser
import io.github.scubadam.humantracks.engine.MusicBrainzClient
import io.github.scubadam.humantracks.engine.PolicyConfig
import io.github.scubadam.humantracks.engine.TrackInput
import io.github.scubadam.humantracks.engine.VerdictEngine
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Assume.assumeTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import java.util.concurrent.TimeUnit

@RunWith(RobolectricTestRunner::class)
class LiveUpstreamCanaryTest {

    @Test
    fun liveCommunityFeedsAndMusicBrainzCanaryContractsHold() = runBlocking {
        assumeTrue(
            "Set HUMAN_TRACKS_LIVE_TESTS=1 to run live upstream canary tests",
            System.getenv("HUMAN_TRACKS_LIVE_TESTS") == "1"
        )

        val ctx = ApplicationProvider.getApplicationContext<Context>()
        val dbName = "test_live_canary.db"
        ctx.deleteDatabase(dbName)
        val db = HumanTracksDatabase(ctx, dbName)
        val http = OkHttpClient.Builder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(15, TimeUnit.SECONDS)
            .build()
        val mbHttp = http.newBuilder()
            .connectTimeout(8, TimeUnit.SECONDS)
            .readTimeout(12, TimeUnit.SECONDS)
            .build()

        try {
            // 1. Fetch & parse all live community blocklists into SQLite.
            val minCounts = mapOf(
                "mankidev-aimusic" to 100,
                "soul-over-ai" to 100,
                "aislist" to 1000
            )
            val now = System.currentTimeMillis()
            for (desc in FeedParser.defaultFeedCatalog) {
                val req = Request.Builder()
                    .url(desc.url)
                    .header("User-Agent", "HumanTracks-Android-Canary/0.4.2 (+https://github.com/scubadam/human-tracks)")
                    .build()
                val body = http.newCall(req).execute().use { resp ->
                    assertTrue("Feed ${desc.id} HTTP ${resp.code}", resp.isSuccessful)
                    resp.body.string()
                }
                val parsed = FeedParser.parse(desc.id, desc.format, body)
                val wantMin = minCounts[desc.id] ?: 1
                assertTrue("Feed ${desc.id} parsed ${parsed.size} entries (expected >= $wantMin)", parsed.size >= wantMin)
                db.replaceFeed(desc.id, desc.kind, parsed, now)
                println("live feed ${desc.id} OK: ${parsed.size} entries")
            }
            assertNotNull(
                "Expected 'The Velvet Sundown' in live AI_BLOCKLIST feeds",
                db.lookupArtist(FeedKind.AI_BLOCKLIST, "The Velvet Sundown", 6, emptySet())
            )

            // 2. Verify live MusicBrainz client & VerdictEngine contracts (1 live lookup per artist to avoid 503 search-shed bursts).
            val mbClient = MusicBrainzClient(
                baseUrl = "https://musicbrainz.org",
                minGapMs = 1500L,
                client = mbHttp,
                maxRetryAttempts = 8,
                retryBaseDelayMs = 2000L
            )
            val verifiedStore = db.asVerifiedHumanStore()
            val memoMap = HashMap<String, io.github.scubadam.humantracks.engine.HumanEvidence>()
            val memoMb = object : io.github.scubadam.humantracks.engine.MusicBrainzLookup {
                override suspend fun lookupArtist(artist: String): io.github.scubadam.humantracks.engine.HumanEvidence? {
                    return memoMap[artist.lowercase()] ?: mbClient.lookupArtist(artist)?.also { memoMap[artist.lowercase()] = it }
                }
            }
            val engine = VerdictEngine(
                feedProvider = { db.asFeedLookup(FeedKind.AI_BLOCKLIST) { emptySet() } },
                musicBrainz = memoMb,
                cacheStore = db.asVerdictCacheStore(),
                verifiedHumanStore = verifiedStore
            )

            // Viral AI acts: never verified, never protected homonym, always SKIP on blocklist & STRICT, never cached.
            for (aiArtist in listOf("The Velvet Sundown", "Breaking Rust", "Xania Monet")) {
                val ev = memoMb.lookupArtist(aiArtist)
                assertNotNull("MusicBrainz returned null for AI canary $aiArtist", ev)
                println("AI canary '$aiArtist' OK: $ev")
                assertFalse("AI canary $aiArtist falsely verified as human: $ev", VerdictEngine.isVerifiedHumanEvidence(ev!!, 2023))
                assertFalse("AI canary $aiArtist falsely protected as homonym: $ev", VerdictEngine.isProtectedHomonymEvidence(ev, 2023))

                val consRes = engine.evaluate(TrackInput(artist = aiArtist, title = "Canary Track"), PolicyConfig(mode = DetectionMode.CONSERVATIVE))
                assertEquals("SKIP", consRes.verdict)
                assertTrue("Unexpected rule for $aiArtist: ${consRes.matchedRule}", consRes.matchedRule != "protected_human_homonym")

                engine.invalidateCache()
                val strictRes = engine.evaluate(TrackInput(artist = aiArtist, title = "Canary Strict"), PolicyConfig(mode = DetectionMode.STRICT))
                assertEquals("SKIP", strictRes.verdict)
                assertEquals(0, verifiedStore.count())
            }

            // Pre-2023 humans: verify via pre-2023 debut, persist in verified_humans, short-circuit Play 2.
            for (humanArtist in listOf("Portishead", "Morcheeba")) {
                val ev = memoMb.lookupArtist(humanArtist)
                assertNotNull("MusicBrainz returned null for human canary $humanArtist", ev)
                println("pre-2023 human canary '$humanArtist' OK: $ev")
                assertFalse(ev!!.aiTagged)
                assertTrue("Expected pre-2023 year for $humanArtist, got $ev", ev.earliestYear in 1 until 2023)

                val preview = engine.evaluate(TrackInput(artist = humanArtist, source = VerdictEngine.SOURCE_PREVIEW), PolicyConfig())
                assertEquals("ALLOW", preview.verdict)
                assertEquals("verified_human_footprint", preview.matchedRule)

                val play2 = engine.evaluate(TrackInput(artist = humanArtist, title = "Play 2"), PolicyConfig())
                assertEquals("ALLOW", play2.verdict)
                assertEquals("verified_human_cached", play2.matchedRule)
                assertTrue(play2.cached)
            }

            // Modern >=2023 human: verify via trusted music platform links, persist, and short-circuit Play 2.
            val katseyeEv = memoMb.lookupArtist("KATSEYE")
            assertNotNull("MusicBrainz returned null for KATSEYE", katseyeEv)
            println("modern human canary 'KATSEYE' OK: $katseyeEv")
            assertFalse(katseyeEv!!.aiTagged)
            assertTrue("Expected trusted human links for KATSEYE, got $katseyeEv", katseyeEv.hasHumanLinks)

            val katseyePreview = engine.evaluate(TrackInput(artist = "KATSEYE", source = VerdictEngine.SOURCE_PREVIEW), PolicyConfig())
            assertEquals("ALLOW", katseyePreview.verdict)
            assertEquals("verified_human_footprint", katseyePreview.matchedRule)

            val katseyePlay2 = engine.evaluate(TrackInput(artist = "KATSEYE", title = "Touch"), PolicyConfig())
            assertEquals("ALLOW", katseyePlay2.verdict)
            assertEquals("verified_human_cached", katseyePlay2.matchedRule)
            assertTrue(katseyePlay2.cached)
            assertEquals(3, verifiedStore.count())
        } finally {
            db.close()
            ctx.deleteDatabase(dbName)
        }
    }
}
