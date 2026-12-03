package docs

import (
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// objectPlaceholder stands in for a paragraph element that occupies document
// indices but has no text (image, page break, chip ...), so index-aligned text
// keeps the length of the range it came from.
const objectPlaceholder = "\uFFFC"

// alignedText returns the text of body elements with one character per
// document index: paragraph text verbatim (empty paragraphs kept), every
// non-text element as one U+FFFC per index it spans. Table cell text is
// included but tables' own structure indices are not, so alignment holds only
// up to the first table. Offsets are in UTF-16 units when the text has no
// characters outside the Basic Multilingual Plane.
func alignedText(content []Element, depth int) string {
	if depth > 5 {
		return ""
	}
	var b strings.Builder
	for _, e := range content {
		switch {
		case e.Paragraph != nil:
			for _, pe := range e.Paragraph.Elements {
				if pe.TextRun != nil {
					b.WriteString(pe.TextRun.Content)
				} else if n := pe.EndIndex - pe.StartIndex; n > 0 {
					b.WriteString(strings.Repeat(objectPlaceholder, n))
				}
			}
		case e.Table != nil:
			for _, row := range e.Table.TableRows {
				for _, cell := range row.TableCells {
					b.WriteString(alignedText(cell.Content, depth+1))
				}
			}
		}
	}
	return b.String()
}

// paragraphText is the plain text of a paragraph's text runs.
func paragraphText(p *Paragraph) string {
	var b strings.Builder
	for _, pe := range p.Elements {
		if pe.TextRun != nil {
			b.WriteString(pe.TextRun.Content)
		}
	}
	return b.String()
}

// paragraphAligned is a paragraph's text with placeholders, aligned to its indices.
func paragraphAligned(p *Paragraph) string {
	var b strings.Builder
	for _, pe := range p.Elements {
		if pe.TextRun != nil {
			b.WriteString(pe.TextRun.Content)
		} else if n := pe.EndIndex - pe.StartIndex; n > 0 {
			b.WriteString(strings.Repeat(objectPlaceholder, n))
		}
	}
	return b.String()
}

func cellText(c TableCell) string {
	var b strings.Builder
	for _, e := range c.Content {
		if e.Paragraph != nil {
			b.WriteString(paragraphText(e.Paragraph))
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Readable rendering (plain text or Markdown)

var headingPrefix = map[string]string{
	"TITLE": "#", "SUBTITLE": "##", "HEADING_1": "#", "HEADING_2": "##", "HEADING_3": "###",
	"HEADING_4": "####", "HEADING_5": "#####", "HEADING_6": "######",
}

var monoFonts = map[string]bool{"Courier New": true, "Consolas": true, "Roboto Mono": true, "Source Code Pro": true}

// renderer turns document content into readable text. In Markdown mode text
// styles become Markdown; in plain mode only structure (headings, lists,
// tables) and link targets are shown.
type renderer struct {
	markdown bool
	colors   bool
	tab      *DocumentTab
	fnDefs   []fnDef
	fnSeen   map[string]bool
}

type fnDef struct{ id, text string }

func newRenderer(tab *DocumentTab, markdown, colors bool) *renderer {
	if tab == nil {
		tab = &DocumentTab{}
	}
	return &renderer{markdown: markdown, colors: colors, tab: tab, fnSeen: map[string]bool{}}
}

// renderTabs renders several tabs, each under a tab heading when there is
// more than one.
func renderTabs(tabs []tabRef, markdown, colors, withSegments bool) string {
	if len(tabs) == 1 {
		return newRenderer(tabs[0].Doc, markdown, colors).document(tabs[0].Doc.content(), withSegments)
	}
	var parts []string
	for _, t := range tabs {
		body := newRenderer(t.Doc, markdown, colors).document(t.Doc.content(), withSegments)
		title := t.Title
		if title == "" {
			title = "Untitled tab"
		}
		if markdown {
			parts = append(parts, "# "+title+"\n\n"+body)
		} else {
			parts = append(parts, fmt.Sprintf("=== Tab: %s%s (tab_id: %s) ===\n\n%s", strings.Repeat("  ", t.Level), title, t.ID, body))
		}
	}
	return strings.TrimRight(strings.Join(parts, "\n"), "\n") + "\n"
}

// document renders body content, footnotes and (with segments) the
// non-empty headers and footers.
func (r *renderer) document(content []Element, withSegments bool) string {
	out := r.blocks(content)
	if len(r.fnDefs) > 0 {
		var fl []string
		for _, f := range r.fnDefs {
			fl = append(fl, "[^"+f.id+"]: "+f.text)
		}
		out = strings.TrimRight(out, "\n") + "\n\n" + strings.Join(fl, "\n") + "\n"
	}
	if withSegments {
		for _, kind := range []struct {
			name string
			segs map[string]Segment
		}{{"Header", r.tab.Headers}, {"Footer", r.tab.Footers}} {
			for _, id := range sortedKeys(kind.segs) {
				text := strings.TrimSpace(newRenderer(r.tab, r.markdown, r.colors).blocks(kind.segs[id].Content))
				if text != "" {
					out = strings.TrimRight(out, "\n") + fmt.Sprintf("\n\n--- %s (%s) ---\n%s\n", kind.name, id, text)
				}
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// blocks renders structural elements.
func (r *renderer) blocks(content []Element) string {
	var lines []string
	counters := map[string]int{}
	prevList := false
	endList := func() {
		if prevList {
			counters = map[string]int{}
			lines = append(lines, "")
			prevList = false
		}
	}
	for pos, e := range content {
		switch {
		case e.Paragraph != nil:
			p := e.Paragraph
			text := r.inline(p, false)
			if strings.TrimSpace(text) == "" {
				endList()
				continue
			}
			if p.Bullet != nil {
				level := p.Bullet.NestingLevel
				text = r.literalBlocks(text)
				switch {
				case r.isChecklist(p.Bullet.ListID, level):
					box := "[ ]"
					if isChecked(p) {
						box = "[x]"
						text = r.literalBlocks(r.inline(p, true))
					}
					lines = append(lines, strings.Repeat("  ", level)+"- "+box+" "+text)
				case r.isOrdered(p.Bullet.ListID, level):
					key := fmt.Sprintf("%s/%d", p.Bullet.ListID, level)
					counters[key]++
					lines = append(lines, fmt.Sprintf("%s%d. %s", strings.Repeat("   ", level), counters[key], text))
				default:
					lines = append(lines, strings.Repeat("  ", level)+"- "+text)
				}
				prevList = true
				continue
			}
			endList()
			if prefix := headingPrefix[p.ParagraphStyle.NamedStyleType]; prefix != "" {
				text = strings.ReplaceAll(text, "\n", " ")
				if r.markdown {
					text = escapeClosingHashes(text)
				}
				lines = append(lines, prefix+" "+text, "")
			} else {
				lines = append(lines, r.literalBlocks(text), "")
			}
		case e.Table != nil:
			endList()
			lines = append(lines, r.table(e.Table), "")
		case e.SectionBreak != nil && pos > 0:
			endList()
			lines = append(lines, "[Section break]", "")
		case e.TableOfContents != nil:
			endList()
			lines = append(lines, "[Table of contents]", "")
		}
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

func (r *renderer) table(t *Table) string {
	var rows []string
	for i, row := range t.TableRows {
		var cells []string
		for _, c := range row.TableCells {
			var parts []string
			for _, e := range c.Content {
				switch {
				case e.Paragraph != nil:
					if s := strings.TrimSpace(r.inline(e.Paragraph, false)); s != "" {
						parts = append(parts, strings.ReplaceAll(s, "\n", " "))
					}
				case e.Table != nil:
					parts = append(parts, "[nested table]")
				}
			}
			cells = append(cells, strings.ReplaceAll(strings.Join(parts, " "), "|", `\|`))
		}
		rows = append(rows, "| "+strings.Join(cells, " | ")+" |")
		if i == 0 && r.markdown {
			seps := make([]string, len(cells))
			for j := range seps {
				seps[j] = "---"
			}
			rows = append(rows, "| "+strings.Join(seps, " | ")+" |")
		}
	}
	return strings.Join(rows, "\n")
}

func (r *renderer) listLevel(listID string, level int) (glyphType string, hasSymbol, ok bool) {
	l, found := r.tab.Lists[listID]
	if !found || level >= len(l.ListProperties.NestingLevels) {
		return "", false, false
	}
	n := l.ListProperties.NestingLevels[level]
	return n.GlyphType, n.GlyphSymbol != nil, true
}

func (r *renderer) isOrdered(listID string, level int) bool {
	g, _, ok := r.listLevel(listID, level)
	return ok && g != "" && g != "GLYPH_TYPE_UNSPECIFIED" && g != "NONE"
}

// isChecklist: checklists have no glyph type and no glyph symbol (the UI
// draws checkboxes).
func (r *renderer) isChecklist(listID string, level int) bool {
	g, sym, ok := r.listLevel(listID, level)
	return ok && (g == "" || g == "GLYPH_TYPE_UNSPECIFIED") && !sym
}

// isChecked: Docs strikes through checked checklist items.
func isChecked(p *Paragraph) bool {
	for _, pe := range p.Elements {
		if pe.TextRun != nil && strings.TrimSpace(pe.TextRun.Content) != "" {
			return pe.TextRun.TextStyle.Strikethrough
		}
	}
	return false
}

func linkKey(l *Link) string {
	if l == nil {
		return ""
	}
	h, b := "", ""
	if l.Heading != nil {
		h = l.Heading.ID + "@" + l.Heading.TabID
	}
	if l.Bookmark != nil {
		b = l.Bookmark.ID + "@" + l.Bookmark.TabID
	}
	return strings.Join([]string{l.URL, l.HeadingID, l.BookmarkID, l.TabID, h, b}, "|")
}

func runLink(els []ParagraphElement, i int) *Link {
	if i < 0 || i >= len(els) || els[i].TextRun == nil {
		return nil
	}
	return els[i].TextRun.TextStyle.Link
}

func runColor(els []ParagraphElement, i int) string {
	if i < 0 || i >= len(els) || els[i].TextRun == nil {
		return ""
	}
	fc := els[i].TextRun.TextStyle.ForegroundColor
	if fc == nil || fc.Color == nil || fc.Color.RGBColor == nil {
		return ""
	}
	c := fc.Color.RGBColor
	ch := func(v float64) int { return int(math.Max(0, math.Min(255, math.Round(v*255)))) }
	return fmt.Sprintf("#%02x%02x%02x", ch(c.Red), ch(c.Green), ch(c.Blue))
}

// inline renders a paragraph's elements. Runs sharing one link are labelled
// once; with colors, text with an explicit RGB color gets "[color: #rrggbb]".
func (r *renderer) inline(p *Paragraph, skipStrike bool) string {
	els := p.Elements
	var parts []string
	linkStart := 0
	colorVisible := false
	for i, pe := range els {
		switch {
		case pe.TextRun != nil:
			link := runLink(els, i)
			if linkKey(runLink(els, i-1)) != linkKey(link) {
				linkStart = len(parts)
			}
			parts = append(parts, r.textRun(pe.TextRun, skipStrike))
			color := ""
			if r.colors {
				color = runColor(els, i)
			}
			if color != "" {
				if runColor(els, i-1) != color {
					colorVisible = false
				}
				colorVisible = colorVisible || strings.TrimSpace(pe.TextRun.Content) != ""
			}
			colorEnds := color != "" && colorVisible && runColor(els, i+1) != color
			if link != nil && (colorEnds || linkKey(runLink(els, i+1)) != linkKey(link)) {
				label := strings.Join(parts[linkStart:], "")
				parts = append(parts[:linkStart], r.applyLink(label, link))
				linkStart = len(parts)
			}
			if colorEnds {
				last := parts[len(parts)-1]
				trimmed := strings.TrimRight(last, " \t")
				parts[len(parts)-1] = trimmed + " [color: " + color + "]" + last[len(trimmed):]
			}
		case pe.Person != nil:
			pp := pe.Person.PersonProperties
			switch {
			case pp.Email != "" && r.markdown:
				parts = append(parts, mdLink(mdLabel(nonEmpty(pp.Name, pp.Email)), "mailto:"+pp.Email))
			case pp.Email != "" && pp.Name != "":
				parts = append(parts, pp.Name+" <"+pp.Email+">")
			case pp.Email != "":
				parts = append(parts, pp.Email)
			default:
				parts = append(parts, r.literal(pp.Name))
			}
		case pe.RichLink != nil:
			rp := pe.RichLink.RichLinkProperties
			switch {
			case rp.URI != "" && r.markdown:
				parts = append(parts, mdLink(mdLabel(nonEmpty(rp.Title, rp.URI)), rp.URI))
			case rp.Title != "" && rp.URI != "":
				parts = append(parts, rp.Title+" ("+rp.URI+")")
			case rp.URI != "":
				parts = append(parts, rp.URI)
			default:
				parts = append(parts, r.literal(rp.Title))
			}
		case pe.DateElement != nil:
			dp := pe.DateElement.DateElementProperties
			switch {
			case dp.DisplayText != "":
				parts = append(parts, r.literal(dp.DisplayText))
			case dp.Timestamp != "":
				if t, err := time.Parse(time.RFC3339, dp.Timestamp); err == nil {
					parts = append(parts, t.Format("2006-01-02"))
				} else {
					parts = append(parts, dp.Timestamp)
				}
			}
		case pe.InlineObjectElement != nil:
			parts = append(parts, r.inlineObject(pe.InlineObjectElement.InlineObjectID))
		case pe.FootnoteReference != nil:
			parts = append(parts, r.footnote(pe.FootnoteReference))
		case pe.HorizontalRule != nil:
			parts = append(parts, "\n---\n")
		case pe.AutoText != nil:
			switch pe.AutoText.Type {
			case "PAGE_NUMBER":
				parts = append(parts, "[Page #]")
			case "PAGE_COUNT":
				parts = append(parts, "[Page count]")
			}
		case pe.PageBreak != nil:
			parts = append(parts, "[Page break]")
		case pe.ColumnBreak != nil:
			parts = append(parts, "[Column break]")
		case pe.Equation != nil:
			parts = append(parts, "[Equation]")
		}
	}
	return strings.TrimSpace(strings.Join(parts, ""))
}

var backtickRun = regexp.MustCompile("`+")

// blockStartRe matches a line start Markdown reads as block syntax: an ATX
// heading, list item, block quote, code fence, table row, thematic break or
// setext underline.
var blockStartRe = regexp.MustCompile("^[ \t]*(#{1,6}([ \t]|$)|[-+*]([ \t]|$)|\\d{1,9}[.)]([ \t]|$)|>|```|~~~|\\||=+[ \t]*$|(-[ \t]*){3,}$|(_[ \t]*){3,}$|(\\*[ \t]*){3,}$)")

// literalBlocks escapes, in Markdown mode, paragraph text that looks like
// Markdown block syntax ("# x", "- x", "1. x", "> x", a fence, a table row)
// so it stays literal text. Readable (plain) text is left verbatim: it is
// quoted back as find_text and anchors, where escapes would not match.
func (r *renderer) literalBlocks(text string) string {
	if !r.markdown {
		return text
	}
	return escapeBlockStarts(text)
}

// escapeBlockStarts backslash-escapes, on every line of text, a line start
// that Markdown (and the readable format's own heading and list markers)
// would read as structure.
func escapeBlockStarts(text string) string {
	if !strings.ContainsAny(text, "#-+*>`~|=_0123456789") {
		return text
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		loc := blockStartRe.FindStringSubmatchIndex(l)
		if loc == nil {
			continue
		}
		at := loc[2] // the marker, after any indentation
		if l[at] >= '0' && l[at] <= '9' {
			at = strings.IndexAny(l, ".)") // escape the number's dot: "1\. x"
		}
		lines[i] = l[:at] + "\\" + l[at:]
	}
	return strings.Join(lines, "\n")
}

// escapeClosingHashes keeps a heading ending in " #" from losing it as an
// optional closing sequence.
func escapeClosingHashes(text string) string {
	t := strings.TrimRight(text, "#")
	if t == text || (t != "" && !strings.HasSuffix(t, " ") && !strings.HasSuffix(t, "\t")) {
		return text
	}
	return t + "\\" + text[len(t):]
}

// escapeInline backslash-escapes characters Markdown would read as inline
// formatting in literal text: backslashes, emphasis and strikethrough
// markers, code backticks, link brackets and autolink angle brackets.
// Underscores inside a word never start emphasis and are left alone.
func escapeInline(text string) string {
	if !strings.ContainsAny(text, "\\*_`[]~<") {
		return text
	}
	rs := []rune(text)
	var b strings.Builder
	for i, r := range rs {
		switch r {
		case '\\', '*', '`', '[', ']', '~':
			b.WriteByte('\\')
		case '_':
			if i == 0 || i == len(rs)-1 || !isWordRune(rs[i-1]) || !isWordRune(rs[i+1]) {
				b.WriteByte('\\')
			}
		case '<':
			if i+1 < len(rs) && !unicode.IsSpace(rs[i+1]) {
				b.WriteByte('\\')
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

// literal escapes text taken verbatim from the document (a chip's name, a
// date's display text) in Markdown mode, like the text of a run.
func (r *renderer) literal(text string) string {
	if !r.markdown {
		return text
	}
	return escapeInline(text)
}

// mdLabel turns verbatim text (a chip name, a rich link title, image alt
// text) into a Markdown link or image label: line breaks become spaces (a
// blank line would end the link) and inline syntax is escaped, so a "[" or
// "]" in the text cannot end or nest the label.
func mdLabel(text string) string {
	return escapeInline(strings.Join(strings.Fields(text), " "))
}

// mdDest formats a URL as a Markdown link destination: as is when it is
// plain, otherwise in angle brackets with spaces, line breaks and angle
// brackets percent-encoded and backslashes escaped, so a space or an
// unbalanced parenthesis cannot end the destination early.
func mdDest(u string) string {
	if u != "" && !strings.ContainsAny(u, " ()<>\\\t\r\n") {
		return u
	}
	return "<" + destEscaper.Replace(u) + ">"
}

var destEscaper = strings.NewReplacer(`\`, `\\`, " ", "%20", "<", "%3C", ">", "%3E", "\t", "%09", "\r", "%0D", "\n", "%0A")

// mdLink is a Markdown link to dest; label must already be Markdown
// (escaped text, see mdLabel).
func mdLink(label, dest string) string { return "[" + label + "](" + mdDest(dest) + ")" }

func (r *renderer) textRun(tr *TextRun, skipStrike bool) string {
	text := strings.TrimRight(tr.Content, "\n")
	text = strings.ReplaceAll(text, "\u000b", "\n") // soft line break inside a paragraph
	st := tr.TextStyle
	code := st.WeightedFontFamily != nil && monoFonts[st.WeightedFontFamily.FontFamily]
	if r.markdown && !code {
		text = escapeInline(text) // literal text, not formatting (code spans need no escapes)
	}
	text = strings.ReplaceAll(text, "\ue907", "[Smart chip]")
	if text == "" || !r.markdown {
		return text
	}
	// Keep surrounding spaces outside the emphasis markers.
	core := strings.TrimSpace(text)
	if core == "" {
		return text
	}
	lead := text[:strings.Index(text, core)]
	trail := text[len(lead)+len(core):]
	if code {
		longest := 0
		for _, m := range backtickRun.FindAllString(core, -1) {
			longest = max(longest, len(m))
		}
		delim := strings.Repeat("`", longest+1)
		if strings.HasPrefix(core, "`") || strings.HasSuffix(core, "`") {
			core = " " + core + " "
		}
		core = delim + core + delim
	}
	switch {
	case st.Bold && st.Italic:
		core = "***" + core + "***"
	case st.Bold:
		core = "**" + core + "**"
	case st.Italic:
		core = "*" + core + "*"
	}
	if st.Strikethrough && !skipStrike {
		core = "~~" + core + "~~"
	}
	return lead + core + trail
}

func (r *renderer) applyLink(label string, l *Link) string {
	if label == "" {
		return label
	}
	switch {
	case l.URL != "":
		if !r.markdown {
			if strings.TrimSpace(label) == l.URL {
				return label
			}
			return label + " (" + l.URL + ")"
		}
		return mdLink(label, l.URL)
	case l.Heading != nil && l.Heading.ID != "":
		return label + " [heading: " + l.Heading.ID + tabSuffix(l.Heading.TabID) + "]"
	case l.HeadingID != "":
		return label + " [heading: " + l.HeadingID + tabSuffix(l.TabID) + "]"
	case l.Bookmark != nil && l.Bookmark.ID != "":
		return label + " [bookmark: " + l.Bookmark.ID + tabSuffix(l.Bookmark.TabID) + "]"
	case l.BookmarkID != "":
		return label + " [bookmark: " + l.BookmarkID + tabSuffix(l.TabID) + "]"
	case l.TabID != "":
		return label + " [tab: " + l.TabID + "]"
	}
	return label
}

func tabSuffix(tabID string) string {
	if tabID == "" {
		return ""
	}
	return ", tab: " + tabID
}

func (r *renderer) inlineObject(id string) string {
	obj, ok := r.tab.InlineObjects[id]
	if !ok {
		return "[Image]"
	}
	eo := obj.InlineObjectProperties.EmbeddedObject
	title := eo.Title
	if title == "" {
		title = eo.Description
	}
	if eo.ImageProperties != nil && eo.ImageProperties.ContentURI != "" && r.markdown {
		return "!" + mdLink(mdLabel(title), eo.ImageProperties.ContentURI)
	}
	if title != "" && r.markdown {
		return "[Image: " + mdLabel(title) + "]"
	}
	if title != "" {
		return "[Image: " + title + "]"
	}
	return "[Image]"
}

func (r *renderer) footnote(ref *FootnoteRef) string {
	id := ref.FootnoteID
	if id == "" {
		return ""
	}
	label := ref.FootnoteNumber
	if label == "" {
		label = id
	}
	if !r.fnSeen[id] {
		r.fnSeen[id] = true
		if seg, ok := r.tab.Footnotes[id]; ok {
			var parts []string
			for _, e := range seg.Content {
				if e.Paragraph != nil {
					if s := strings.TrimSpace(r.inline(e.Paragraph, false)); s != "" {
						parts = append(parts, s)
					}
				}
			}
			r.fnDefs = append(r.fnDefs, fnDef{id: label, text: strings.Join(parts, " ")})
		}
	}
	return "[^" + label + "]"
}

// ---------------------------------------------------------------------------
// Comments (get_doc_as_markdown)

type mdComment struct {
	Author, Content, Anchor string
	Resolved                bool
	Replies                 [][2]string // author, content
}

// commentsInline puts a [^cN] marker after each comment's first anchor
// match and lists unmatched comments in an appendix.
func commentsInline(md string, comments []mdComment) string {
	var notes []string
	var unmatched []mdComment
	n := 0
	for _, c := range comments {
		anchor := c.Anchor
		if anchor != "" && !strings.Contains(md, anchor) {
			anchor = escapeInline(anchor) // the Markdown escapes literal * _ [ ] ...
		}
		if anchor != "" && strings.Contains(md, anchor) {
			n++
			ref := fmt.Sprintf("[^c%d]", n)
			md = strings.Replace(md, anchor, anchor+ref, 1)
			lines := []string{fmt.Sprintf("[^c%d]: **%s**: %s", n, c.Author, c.Content)}
			for _, rp := range c.Replies {
				lines = append(lines, fmt.Sprintf("    - **%s**: %s", rp[0], rp[1]))
			}
			notes = append(notes, strings.Join(lines, "\n"))
		} else {
			unmatched = append(unmatched, c)
		}
	}
	if len(notes) > 0 {
		md = strings.TrimRight(md, "\n") + "\n\n" + strings.Join(notes, "\n") + "\n"
	}
	if len(unmatched) > 0 {
		md = strings.TrimRight(md, "\n") + "\n\n" + commentsAppendix(unmatched, "Comments")
	}
	return md
}

func commentsAppendix(comments []mdComment, title string) string {
	if len(comments) == 0 {
		return ""
	}
	lines := []string{"## " + title, ""}
	for _, c := range comments {
		if c.Anchor != "" {
			lines = append(lines, "> "+strings.ReplaceAll(c.Anchor, "\n", "\n> "), "")
		}
		resolved := ""
		if c.Resolved {
			resolved = " *(Resolved)*"
		}
		lines = append(lines, fmt.Sprintf("- **%s**: %s%s", c.Author, c.Content, resolved))
		for _, rp := range c.Replies {
			lines = append(lines, fmt.Sprintf("  - **%s**: %s", rp[0], rp[1]))
		}
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// ---------------------------------------------------------------------------
// Heading sections

func headingLevel(p *Paragraph) int {
	ns := p.ParagraphStyle.NamedStyleType
	if strings.HasPrefix(ns, "HEADING_") && len(ns) == 9 {
		return int(ns[8] - '0')
	}
	return 0
}

// section is the part of a body under one heading.
type section struct {
	Match, End  int // positions in content: the heading and the first element after the section
	BodyStart   int // document index right after the heading paragraph
	SectionEnd  int // document index where the section ends (exclusive)
	Last        Element
	FootnoteRef int
}

// findSection locates the one heading (case-insensitive exact text, optional
// level) and its section: up to the next TITLE or equal-or-higher heading, or
// the end of the body (whose final newline cannot be deleted).
func findSection(content []Element, heading string, level int) (*section, error) {
	want := strings.ToLower(strings.TrimSpace(heading))
	if want == "" {
		return nil, userErr("heading must not be empty")
	}
	if level < 0 || level > 6 {
		return nil, userErr("heading_level must be between 1 and 6")
	}
	type hd struct {
		pos, level int
		text       string
	}
	var all, matches []hd
	for i, e := range content {
		if e.Paragraph == nil {
			continue
		}
		if l := headingLevel(e.Paragraph); l > 0 {
			h := hd{i, l, strings.TrimSpace(paragraphText(e.Paragraph))}
			all = append(all, h)
			if strings.ToLower(h.text) == want && (level == 0 || level == l) {
				matches = append(matches, h)
			}
		}
	}
	if len(matches) == 0 {
		var names []string
		for _, h := range all {
			if h.text != "" && len(names) < 50 {
				names = append(names, fmt.Sprintf("%q", h.text))
			}
		}
		avail := "The document body has no headings."
		if len(names) > 0 {
			avail = "Available headings: " + strings.Join(names, ", ") + "."
		}
		return nil, userErr("no heading matching %q found in the document body. %s Headings inside tables, headers, footers and footnotes cannot be addressed by heading; use indices from inspect_doc_structure.", heading, avail)
	}
	if len(matches) > 1 {
		var at []string
		for _, m := range matches {
			at = append(at, fmt.Sprint(content[m.pos].StartIndex))
		}
		return nil, userErr("heading %q matches %d headings (at indices %s); pass heading_level to narrow it or use indices", heading, len(matches), strings.Join(at, ", "))
	}
	m := matches[0]
	end := len(content)
	for i := m.pos + 1; i < len(content); i++ {
		p := content[i].Paragraph
		if p == nil {
			continue
		}
		if l := headingLevel(p); p.ParagraphStyle.NamedStyleType == "TITLE" || (l > 0 && l <= m.level) {
			end = i
			break
		}
	}
	s := &section{Match: m.pos, End: end, BodyStart: content[m.pos].EndIndex}
	for i := end - 1; i >= m.pos; i-- {
		if content[i].Paragraph != nil {
			s.Last = content[i]
			break
		}
	}
	if end < len(content) {
		s.SectionEnd = content[end].StartIndex
	} else {
		s.SectionEnd = s.Last.EndIndex - 1
	}
	for _, e := range content[m.pos+1 : end] {
		if e.Paragraph == nil {
			continue
		}
		for _, pe := range e.Paragraph.Elements {
			if pe.FootnoteReference != nil && pe.StartIndex >= s.BodyStart && pe.StartIndex < s.SectionEnd {
				s.FootnoteRef++
			}
		}
	}
	return s, nil
}

// ---------------------------------------------------------------------------

// docRef splits a document ID or Docs URL into the ID and the URL's ?tab=.
func docRef(raw string) (id, urlTab string) {
	raw = strings.TrimSpace(raw)
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		urlTab = u.Query().Get("tab")
	}
	return idFromURL(raw), urlTab
}
