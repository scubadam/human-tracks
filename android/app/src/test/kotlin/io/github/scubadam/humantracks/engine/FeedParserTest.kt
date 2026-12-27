package io.github.scubadam.humantracks.engine

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test

class FeedParserTest {
    @Test
    fun parsesMankidevJsonAndRespectsMinScore() {
        val sample = """
            {
              "version": 1,
              "artists": [
                {"name": "Prompt Farm", "channelId": "UC0000000000000000000001", "score": 9},
                {"name": "Borderline Artist", "channelId": "UC0000000000000000000002", "score": 3}
              ]
            }
        """.trimIndent()
        val idx = FeedIndex.fromEntries(FeedParser.parse("mankidev", "mankidev_json", sample))
        assertNotNull(idx.lookupArtist("Prompt Farm - Topic", 6))
        assertNotNull(idx.lookupChannel("UC0000000000000000000001", 6))
        assertNull(idx.lookupArtist("Borderline Artist", 6))
    }

    @Test
    fun parsesSoulOverAiJsonAndSkipsRemovedEntries() {
        val sample = """
            [
              {"id":"a1","name":"Active AI","removed":false,"youtube":"https://www.youtube.com/channel/UC1111111111111111111111"},
              {"id":"a2","name":"Handle AI","removed":false,"youtube":"@HandleAI"},
              {"id":"r1","name":"Cleared Human Band","removed":true,"youtube":"UC2222222222222222222222"}
            ]
        """.trimIndent()
        val entries = FeedParser.parse("soul-over-ai", "soul_over_ai_json", sample)
        assertEquals(2, entries.size)
        val idx = FeedIndex.fromEntries(entries)
        assertNotNull(idx.lookupChannel("UC1111111111111111111111", 1))
        assertNotNull(idx.lookupChannel("@handleai", 1))
        assertNull(idx.lookupArtist("Cleared Human Band", 1))
    }

    @Test
    fun parsesAiSListTxtAndAutoLineLists() {
        val aislist = """
            ! Comment header
            # Another comment
            @ExampleAi
            UC3333333333333333333333 # note
            Ignored Plain Name
        """.trimIndent()
        val aisIdx = FeedIndex.fromEntries(FeedParser.parse("aislist", "aislist_txt", aislist))
        assertNotNull(aisIdx.lookupChannel("@exampleai", 1))
        assertNotNull(aisIdx.lookupChannel("UC3333333333333333333333", 1))
        assertNull(aisIdx.lookupArtist("Ignored Plain Name", 1))

        val autoIdx = FeedIndex.fromEntries(FeedParser.parse("custom", "auto", "Custom Blocked Artist\n"))
        assertNotNull(autoIdx.lookupArtist("Custom Blocked Artist", 1))
    }
}
