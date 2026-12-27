package normalize

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	whitespaceRe  = regexp.MustCompile(`\s+`)
	topicSuffixRe = regexp.MustCompile(`(?i)\s*-\s*topic\s*$`)
	featSplitRe   = regexp.MustCompile(`(?i)\s+(?:feat\.?|ft\.?|featuring)\s+`)
	delimSplitRe  = regexp.MustCompile(`\s*(?:,|;|/|&|\bx\b)\s*`)
	bulletSplitRe = regexp.MustCompile(`\s+[•·]\s+`)
	dashSplitRe   = regexp.MustCompile(`\s+-\s+`)
)

// ArtistKey canonicalizes an artist name, handle, or YouTube Topic string
// for consistent deduplication and blocklist matching.
func ArtistKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Trim control characters and normalize Unicode spaces.
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	s = topicSuffixRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "@")
	s = strings.ToLower(s)
	s = whitespaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// ChannelKey canonicalizes a YouTube channel ID (case-sensitive prefix "UC")
// or @handle (case-insensitive).
func ChannelKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "UC") && len(s) >= 16 && !strings.ContainsAny(s, " /") {
		return s
	}
	if strings.HasPrefix(s, "@") {
		return "@" + strings.ToLower(strings.TrimPrefix(s, "@"))
	}
	return strings.ToLower(s)
}

// SplitArtists extracts the primary artist, all credited artists, and an inferred
// track title (when Cast/voice sessions pack "Artist - Title" into rawTitle or
// "Artist • Album" into rawSubtitle).
func SplitArtists(rawArtist, rawTitle, rawSubtitle string) (primary string, all []string, inferredTitle string) {
	inferredTitle = strings.TrimSpace(rawTitle)
	artistSource := strings.TrimSpace(rawArtist)

	if artistSource == "" {
		sub := strings.TrimSpace(rawSubtitle)
		if sub != "" {
			if parts := bulletSplitRe.Split(sub, 2); len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
				artistSource = strings.TrimSpace(parts[0])
			} else if parts := dashSplitRe.Split(sub, 2); len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
				artistSource = strings.TrimSpace(parts[0])
			} else {
				artistSource = sub
			}
		}
	}

	if artistSource == "" && inferredTitle != "" {
		if parts := dashSplitRe.Split(inferredTitle, 2); len(parts) == 2 {
			left := strings.TrimSpace(parts[0])
			right := strings.TrimSpace(parts[1])
			if left != "" && right != "" {
				artistSource = left
				inferredTitle = right
			}
		}
	}

	if artistSource == "" {
		return "", nil, inferredTitle
	}

	// Clean trailing " - Topic" before splitting on dashes or delimiters.
	artistSource = strings.TrimSpace(topicSuffixRe.ReplaceAllString(artistSource, ""))

	seen := make(map[string]struct{})
	add := func(candidate string) {
		c := strings.TrimSpace(topicSuffixRe.ReplaceAllString(strings.TrimSpace(candidate), ""))
		c = strings.Trim(c, "()[]{}")
		c = strings.TrimSpace(c)
		k := ArtistKey(c)
		if k == "" {
			return
		}
		if _, exists := seen[k]; exists {
			return
		}
		seen[k] = struct{}{}
		if primary == "" {
			primary = c
		}
		all = append(all, c)
	}

	for _, chunk := range featSplitRe.Split(artistSource, -1) {
		for _, part := range delimSplitRe.Split(chunk, -1) {
			add(part)
		}
	}

	return primary, all, inferredTitle
}
