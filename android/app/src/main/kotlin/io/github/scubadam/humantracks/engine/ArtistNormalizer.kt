package io.github.scubadam.humantracks.engine

object ArtistNormalizer {
    private val whitespaceRegex = Regex("\\s+")
    private val topicSuffixRegex = Regex("\\s*-\\s*topic\\s*$", RegexOption.IGNORE_CASE)
    private val featSplitRegex = Regex("\\s+(?:feat\\.?|ft\\.?|featuring)\\s+", RegexOption.IGNORE_CASE)
    private val delimSplitRegex = Regex("\\s*(?:,|;|/|&|\\bx\\b)\\s*", RegexOption.IGNORE_CASE)
    private val bulletSplitRegex = Regex("\\s+[•·]\\s+")
    private val dashSplitRegex = Regex("\\s+-\\s+")

    data class SplitResult(
        val primary: String,
        val all: List<String>,
        val inferredTitle: String
    )

    fun artistKey(raw: String?): String {
        if (raw.isNullOrBlank()) return ""
        val cleaned = raw
            .map { ch ->
                when {
                    ch.isISOControl() -> ' '
                    ch.isWhitespace() -> ' '
                    else -> ch
                }
            }
            .joinToString("")
            .trim()
            .replace(topicSuffixRegex, "")
            .trim()
            .removePrefix("@")
            .lowercase()
            .replace(whitespaceRegex, " ")
            .trim()
        return cleaned
    }

    fun channelKey(raw: String?): String {
        if (raw.isNullOrBlank()) return ""
        val s = raw.trim()
        if (s.startsWith("UC") && s.length >= 16 && !s.contains(' ') && !s.contains('/')) {
            return s
        }
        if (s.startsWith("@")) {
            return "@" + s.removePrefix("@").lowercase()
        }
        return s.lowercase()
    }

    fun splitArtists(rawArtist: String?, rawTitle: String?, rawSubtitle: String? = null): SplitResult {
        var inferredTitle = rawTitle?.trim().orEmpty()
        var artistSource = rawArtist?.trim().orEmpty()

        if (artistSource.isEmpty() && !rawSubtitle.isNullOrBlank()) {
            val sub = rawSubtitle.trim()
            artistSource = when {
                bulletSplitRegex.containsMatchIn(sub) -> bulletSplitRegex.split(sub, limit = 2).first().trim()
                dashSplitRegex.containsMatchIn(sub) -> dashSplitRegex.split(sub, limit = 2).first().trim()
                else -> sub
            }
        }

        if (artistSource.isEmpty() && inferredTitle.isNotEmpty() && dashSplitRegex.containsMatchIn(inferredTitle)) {
            val parts = dashSplitRegex.split(inferredTitle, limit = 2)
            val left = parts.getOrNull(0)?.trim().orEmpty()
            val right = parts.getOrNull(1)?.trim().orEmpty()
            if (left.isNotEmpty() && right.isNotEmpty()) {
                artistSource = left
                inferredTitle = right
            }
        }

        if (artistSource.isEmpty()) {
            return SplitResult("", emptyList(), inferredTitle)
        }

        artistSource = artistSource.replace(topicSuffixRegex, "").trim()

        val seen = LinkedHashSet<String>()
        val artists = mutableListOf<String>()

        for (chunk in featSplitRegex.split(artistSource)) {
            for (part in delimSplitRegex.split(chunk)) {
                val cleaned = part
                    .trim()
                    .replace(topicSuffixRegex, "")
                    .trim()
                    .trim('(', ')', '[', ']', '{', '}')
                    .trim()
                val key = artistKey(cleaned)
                if (key.isNotEmpty() && seen.add(key)) {
                    artists.add(cleaned)
                }
            }
        }

        return SplitResult(
            primary = artists.firstOrNull().orEmpty(),
            all = artists,
            inferredTitle = inferredTitle
        )
    }
}
