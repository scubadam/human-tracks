package io.github.scubadam.humantracks.engine

import org.junit.Assert.assertEquals
import org.junit.Test

class ArtistNormalizerTest {
    @Test
    fun canonicalizesTopicSuffixHandlesAndWhitespace() {
        assertEquals("radiohead", ArtistNormalizer.artistKey("  Radiohead  "))
        assertEquals("some band", ArtistNormalizer.artistKey("Some Band - Topic"))
        assertEquals("syntheticbeatfarm", ArtistNormalizer.artistKey("@SyntheticBeatFarm"))
        assertEquals("café del mar", ArtistNormalizer.artistKey("Café\t  del\nMar"))
        assertEquals("", ArtistNormalizer.artistKey("   "))
    }

    @Test
    fun splitsFeaturedAndDelimitedArtists() {
        val res = ArtistNormalizer.splitArtists("Alice, Bob feat. Charlie & Dave - Topic", "Song 1")
        assertEquals("Alice", res.primary)
        assertEquals(listOf("Alice", "Bob", "Charlie", "Dave"), res.all)
        assertEquals("Song 1", res.inferredTitle)
    }

    @Test
    fun fallsBackToTitleDashAndSubtitleBullet() {
        val fromTitle = ArtistNormalizer.splitArtists("", "AI Band - Synthetic Track")
        assertEquals("AI Band", fromTitle.primary)
        assertEquals("Synthetic Track", fromTitle.inferredTitle)

        val fromSub = ArtistNormalizer.splitArtists("", "Night Drive", "Synth Echo • Neon Album")
        assertEquals("Synth Echo", fromSub.primary)
        assertEquals("Night Drive", fromSub.inferredTitle)
    }
}
