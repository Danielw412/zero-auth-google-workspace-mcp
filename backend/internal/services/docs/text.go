package docs

import (
	"strings"
	"unicode"
	"unicode/utf16"
)

// ---------------------------------------------------------------------------
// Inserted text
//
// Requests that style inserted text compute their ranges from the text this
// server sends, so that text must be exactly what Google inserts. The Docs
// API strips some characters from inserted text (InsertTextRequest: "Some
// control characters (U+0000-U+0008, U+000C-U+001F) and characters from the
// Unicode Basic Multilingual Plane Private Use Area (U+E000-U+F8FF) will be
// stripped out"), so cleanText removes them before any length is computed.

// cleanText normalizes line breaks (CRLF and a lone CR become a newline) and
// removes the characters the Docs API strips from inserted text: U+0000-U+0008,
// U+000C-U+001F and U+E000-U+F8FF (this includes U+E907, the stand-in Docs
// uses for smart chips in text runs). Tab, newline and U+000B (a line break
// inside a paragraph) are kept.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.Map(func(r rune) rune {
		if r <= 0x08 || (r >= 0x0C && r <= 0x1F) || (r >= 0xE000 && r <= 0xF8FF) {
			return -1
		}
		return r
	}, s)
}

// ---------------------------------------------------------------------------
// Grapheme clusters
//
// "The API may implicitly adjust the location to prevent insertions within
// Unicode grapheme clusters. When this happens, the text is inserted
// immediately after the grapheme cluster." (Docs API rules and behavior.)
// A follow-up request computed from the requested index (styling the inserted
// text, filling a new table) would then hit the wrong range, so explicit
// indices those requests depend on are checked against the document first.
//
// The check approximates the extended grapheme cluster rules of UAX #29
// without the Unicode property tables: it treats as inside a cluster a
// position that splits a surrogate pair, precedes a combining mark (category
// M), ZWJ/ZWNJ, a variation selector, an emoji skin-tone modifier or a tag
// character, follows a ZWJ, splits a regional-indicator (flag) pair, or splits
// a Hangul jamo syllable. Rarer rules (prepended concatenation marks, Indic
// conjunct linking) are not checked.

// findParagraph returns the paragraph element containing index (start <=
// index < end) anywhere in content, tables and tables of contents included.
func findParagraph(content []Element, index int) *Element {
	for i := range content {
		e := &content[i]
		if index < e.StartIndex || index >= e.EndIndex {
			continue
		}
		switch {
		case e.Paragraph != nil:
			return e
		case e.Table != nil:
			for _, row := range e.Table.TableRows {
				for _, cell := range row.TableCells {
					if p := findParagraph(cell.Content, index); p != nil {
						return p
					}
				}
			}
		case e.TableOfContents != nil:
			return findParagraph(e.TableOfContents.Content, index)
		}
	}
	return nil
}

// paragraphUnits returns the UTF-16 code units of the paragraph containing
// index and the paragraph's start index (ok=false outside any paragraph).
func paragraphUnits(content []Element, index int) ([]uint16, int, bool) {
	e := findParagraph(content, index)
	if e == nil {
		return nil, 0, false
	}
	return utf16.Encode([]rune(paragraphAligned(e.Paragraph))), e.StartIndex, true
}

func isHighSurrogate(u uint16) bool { return u >= 0xD800 && u < 0xDC00 }
func isLowSurrogate(u uint16) bool  { return u >= 0xDC00 && u < 0xE000 }

// splitsSurrogate reports whether index falls between the two code units of
// one character outside the Basic Multilingual Plane.
func splitsSurrogate(content []Element, index int) bool {
	u, start, ok := paragraphUnits(content, index)
	off := index - start
	return ok && off > 0 && off < len(u) && isHighSurrogate(u[off-1]) && isLowSurrogate(u[off])
}

// runesBefore decodes the paragraph text before index (up to the paragraph
// start); nil at a paragraph start or outside any paragraph.
func runesBefore(content []Element, index int) []rune {
	u, start, ok := paragraphUnits(content, index)
	if !ok {
		// index may be a paragraph's end (e.g. the end of the segment): use
		// the paragraph that ends there.
		if u, start, ok = paragraphUnits(content, index-1); !ok || index-start != len(u) {
			return nil
		}
	}
	off := index - start
	if off <= 0 || off > len(u) {
		return nil
	}
	return utf16.Decode(u[:off])
}

// runeAt decodes the character starting at index (ok=false outside a paragraph).
func runeAt(content []Element, index int) (rune, bool) {
	u, start, ok := paragraphUnits(content, index)
	off := index - start
	if !ok || off < 0 || off >= len(u) {
		return 0, false
	}
	rs := utf16.Decode(u[off:min(off+2, len(u))])
	return rs[0], true
}

// insideCluster reports whether inserting text between the characters before
// index and the character at next falls inside a grapheme cluster. next is
// index for a plain insertion, or the end of a range deleted just before.
func insideCluster(content []Element, index, next int) bool {
	if splitsSurrogate(content, index) || splitsSurrogate(content, next) {
		return true
	}
	before := runesBefore(content, index)
	after, ok := runeAt(content, next)
	if len(before) == 0 || !ok {
		return false
	}
	return !graphemeBreak(before, after)
}

// graphemeBreak reports whether there is a grapheme cluster boundary between
// the text before (ending with the previous character) and the character after.
func graphemeBreak(before []rune, after rune) bool {
	prev := before[len(before)-1]
	switch {
	case prev == '\n' || prev == '\v' || prev == '\t' || unicode.IsControl(prev) ||
		after == '\n' || after == '\v' || after == '\t' || unicode.IsControl(after):
		return true // GB4, GB5: always break around controls
	case isExtend(after):
		return false // GB9: no break before extending characters and ZWJ
	case prev == 0x200D:
		return false // GB11 (approximated): no break after a ZWJ
	case isRegionalIndicator(prev) && isRegionalIndicator(after):
		n := 0 // GB12/13: flags pair up regional indicators
		for i := len(before) - 1; i >= 0 && isRegionalIndicator(before[i]); i-- {
			n++
		}
		return n%2 == 0
	}
	return !hangulJoins(prev, after)
}

// isExtend approximates Grapheme_Cluster_Break=Extend|ZWJ|SpacingMark.
func isExtend(r rune) bool {
	return unicode.Is(unicode.M, r) || r == 0x200C || r == 0x200D ||
		(r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF) || // variation selectors
		(r >= 0x1F3FB && r <= 0x1F3FF) || // emoji skin-tone modifiers
		(r >= 0xE0020 && r <= 0xE007F) // tag characters (subdivision flags)
}

func isRegionalIndicator(r rune) bool { return r >= 0x1F1E6 && r <= 0x1F1FF }

// hangulJoins implements GB6-GB8 for conjoining jamo and precomposed syllables.
func hangulJoins(prev, next rune) bool {
	isL := func(r rune) bool { return (r >= 0x1100 && r <= 0x115F) || (r >= 0xA960 && r <= 0xA97C) }
	isV := func(r rune) bool { return (r >= 0x1160 && r <= 0x11A7) || (r >= 0xD7B0 && r <= 0xD7C6) }
	isT := func(r rune) bool { return (r >= 0x11A8 && r <= 0x11FF) || (r >= 0xD7CB && r <= 0xD7FB) }
	syllable := hangulSyllable(prev)
	switch {
	case isL(prev):
		return isL(next) || isV(next) || hangulSyllable(next) != 0
	case isV(prev) || syllable == 'V':
		return isV(next) || isT(next)
	case isT(prev) || syllable == 'T':
		return isT(next)
	}
	return false
}

// hangulSyllable classifies a precomposed Hangul syllable: 'V' for LV (it can take a
// vowel or final), 'T' for LVT (only a final), 0 otherwise.
func hangulSyllable(r rune) byte {
	if r < 0xAC00 || r > 0xD7A3 {
		return 0
	}
	if (r-0xAC00)%28 == 0 {
		return 'V'
	}
	return 'T'
}

// clusterError explains an explicit index that falls inside a grapheme
// cluster, naming the nearest indices outside it.
func clusterError(content []Element, param string, index int) error {
	lo, hi := index, index
	for lo > 0 && insideCluster(content, lo, lo) {
		lo--
	}
	for i := 0; i < 32 && insideCluster(content, hi, hi); i++ {
		hi++
	}
	return userErr("%s %d falls inside a grapheme cluster (characters shown as one, such as an emoji with a skin tone or joiner, a flag, "+
		"or a letter with combining accents). Google would move the insertion to after the cluster, so the follow-up formatting would hit the "+
		"wrong text: use index %d (before the cluster) or %d (after it).", param, index, lo, hi)
}
