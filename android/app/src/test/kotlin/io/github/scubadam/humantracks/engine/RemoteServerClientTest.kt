package io.github.scubadam.humantracks.engine

import kotlinx.coroutines.test.runTest
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RemoteServerClientTest {
    @Test
    fun usesRemoteVerdictWhenServerResponds() = runTest {
        val server = MockWebServer()
        server.enqueue(
            MockResponse()
                .setResponseCode(200)
                .setBody("""{"artist":"Bot X","title":"Track","verdict":"SKIP","action":"skip_only","matched_rule":"heuristic_release_farm","reasons":["fast uploads"]}""")
        )
        server.start()
        try {
            val remote = RemoteServerClient()
            val engine = VerdictEngine(feedProvider = { FeedIndex() }, remoteServer = remote)
            val res = engine.evaluate(
                TrackInput(artist = "Bot X", title = "Track"),
                PolicyConfig(serverUrl = server.url("/").toString(), serverApiToken = "tok-test")
            )
            val req = server.takeRequest()
            assertEquals("Bearer tok-test", req.getHeader("Authorization"))
            assertEquals("/api/v1/check", req.path)
            assertEquals("SKIP", res.verdict)
            assertTrue(res.fromRemoteServer)
        } finally {
            server.shutdown()
        }
    }

    @Test
    fun fallsBackOnDeviceWhenServerFails() = runTest {
        val server = MockWebServer()
        server.enqueue(MockResponse().setResponseCode(500))
        server.start()
        try {
            val remote = RemoteServerClient()
            val localFeed = FeedIndex.fromEntries(listOf(FeedEntry("local", name = "Offline AI", score = 10)))
            val engine = VerdictEngine(feedProvider = { localFeed }, remoteServer = remote)
            val res = engine.evaluate(
                TrackInput(artist = "Offline AI", title = "Loop"),
                PolicyConfig(
                    mode = DetectionMode.BLOCKLIST_ONLY,
                    serverUrl = server.url("/").toString()
                )
            )
            assertEquals("SKIP", res.verdict)
            assertEquals("community_blocklist_artist", res.matchedRule)
            assertFalse(res.fromRemoteServer)
        } finally {
            server.shutdown()
        }
    }
}
