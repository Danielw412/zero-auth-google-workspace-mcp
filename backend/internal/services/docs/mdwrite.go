package docs

import (
	"regexp"
	"strings"
	"unicode"
)

// Markdown to Docs batchUpdate requests. Supports ATX headings, paragraphs,
// bullet/numbered/task lists with nesting, fenced code, block quotes,
// horizontal rules, GFM pipe tables, and inline bold, italic,
// strikethrough, code, links, images (alt text linked to the image) and
// autolinks. Requests are emitted in document order with a running cursor
// (UTF-16 units), so they must be applied in one batchUpdate, in order.

const (
	maxTableRows = 1000
	maxTableCols = 20
)

// resetFields resets character formatting to the paragraph's named style,
// so inserted text does not inherit the style of neighbouring text.
var resetFields = []string{"bold", "italic", "underline", "strikethrough", "smallCaps", "baselineOffset", "link",
	"weightedFontFamily", "fontSize", "foregroundColor", "backgroundColor"}

type mdBlock struct {
	kind    string // heading, para, list, code, quote, hr, table
	level   int    // heading level
	text    string // heading/paragraph inline source; code content
	paras   []string
	items   []mdItem
	ordered bool
	rows    [][]string
}

type mdItem struct {
	level   int
	text    string
	task    bool
	checked bool // a "- [x]" task
}

var (
	headingRe   = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+(.*?))?[ \t]*$`)
	listItemRe  = regexp.MustCompile(`^([ \t]*)([-*+]|\d{1,9}[.)])[ \t]+(.*)$`)
	tableSepRe  = regexp.MustCompile(`^[ \t]*\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*$`)
	taskRe      = regexp.MustCompile(`^\[([ xX])\][ \t]+`)
	closingHash = regexp.MustCompile(`[ \t]+#+$`)
)

func indentWidth(s string) int {
	w := 0
	for _, c := range s {
		if c == '\t' {
			w += 4
		} else {
			w++
		}
	}
	return w
}

func isHR(line string) bool {
	s := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, line)
	if len(s) < 3 || indentWidth(line[:len(line)-len(strings.TrimLeft(line, " \t"))]) > 3 {
		return false
	}
	c := s[0]
	return (c == '-' || c == '*' || c == '_') && strings.Count(s, string(c)) == len(s)
}

func isFence(line string) (string, bool) {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 {
		return "", false
	}
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, f) {
			return f, true
		}
	}
	return "", false
}

func isQuote(line string) bool { return strings.HasPrefix(strings.TrimLeft(line, " "), ">") }

func startsBlock(lines []string, i int) bool {
	l := lines[i]
	if _, ok := isFence(l); ok {
		return true
	}
	return headingRe.MatchString(l) || isHR(l) || isQuote(l) || listItemRe.MatchString(l) || isTableStart(lines, i)
}

func isTableStart(lines []string, i int) bool {
	return strings.Contains(lines[i], "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "-") && tableSepRe.MatchString(lines[i+1])
}

func splitRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == '|' {
			cur.WriteByte('|')
			i++
			continue
		}
		if s[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(s[i])
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

// parseMarkdown splits Markdown into blocks.
func parseMarkdown(src string) []mdBlock {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var blocks []mdBlock
	for i := 0; i < len(lines); {
		line := lines[i]
		if strings.TrimSpace(line) == "" {
			i++
			continue
		}
		if fence, ok := isFence(line); ok {
			var code []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimLeft(lines[i], " "), fence) {
				code = append(code, lines[i])
				i++
			}
			i++ // closing fence
			blocks = append(blocks, mdBlock{kind: "code", text: strings.Join(code, "\n")})
			continue
		}
		if m := headingRe.FindStringSubmatch(line); m != nil {
			blocks = append(blocks, mdBlock{kind: "heading", level: len(m[1]), text: closingHash.ReplaceAllString(m[2], "")})
			i++
			continue
		}
		if isHR(line) {
			blocks = append(blocks, mdBlock{kind: "hr"})
			i++
			continue
		}
		if isTableStart(lines, i) {
			b := mdBlock{kind: "table", rows: [][]string{splitRow(line)}}
			cols := len(b.rows[0])
			i += 2
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" && strings.Contains(lines[i], "|") {
				row := splitRow(lines[i])
				for len(row) < cols {
					row = append(row, "")
				}
				b.rows = append(b.rows, row[:cols])
				i++
			}
			blocks = append(blocks, b)
			continue
		}
		if isQuote(line) {
			var buf []string
			b := mdBlock{kind: "quote"}
			flush := func() {
				if len(buf) > 0 {
					b.paras = append(b.paras, strings.Join(buf, "\n"))
					buf = nil
				}
			}
			for i < len(lines) && isQuote(lines[i]) {
				t := strings.TrimLeft(lines[i], " ")[1:]
				t = strings.TrimPrefix(t, " ")
				if strings.TrimSpace(t) == "" {
					flush()
				} else {
					buf = append(buf, strings.TrimLeft(t, ">"))
				}
				i++
			}
			flush()
			blocks = append(blocks, b)
			continue
		}
		if m := listItemRe.FindStringSubmatch(line); m != nil {
			b := mdBlock{kind: "list", ordered: !strings.ContainsAny(m[2], "-*+")}
			var indents []int
			for i < len(lines) {
				l := lines[i]
				if strings.TrimSpace(l) == "" {
					// a blank line continues the list only if another item follows
					j := i + 1
					for j < len(lines) && strings.TrimSpace(lines[j]) == "" {
						j++
					}
					if j < len(lines) && listItemRe.MatchString(lines[j]) {
						i = j
						continue
					}
					break
				}
				if isHR(l) {
					break
				}
				im := listItemRe.FindStringSubmatch(l)
				if im == nil {
					if len(b.items) > 0 && (strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") || !startsBlock(lines, i)) {
						b.items[len(b.items)-1].text += "\n" + strings.TrimSpace(l)
						i++
						continue
					}
					break
				}
				w := indentWidth(im[1])
				for len(indents) > 0 && indents[len(indents)-1] > w {
					indents = indents[:len(indents)-1]
				}
				if len(indents) == 0 || indents[len(indents)-1] < w {
					indents = append(indents, w)
				}
				item := mdItem{level: min(len(indents)-1, 8), text: im[3]}
				if tm := taskRe.FindStringSubmatch(item.text); tm != nil {
					item.task, item.checked = true, tm[1] != " "
					item.text = item.text[len(tm[0]):]
				}
				b.items = append(b.items, item)
				i++
			}
			blocks = append(blocks, b)
			continue
		}
		var para []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" && (len(para) == 0 || !startsBlock(lines, i)) {
			para = append(para, lines[i])
			i++
		}
		blocks = append(blocks, mdBlock{kind: "para", text: strings.Join(para, "\n")})
	}
	return blocks
}

// ---------------------------------------------------------------------------
// Inline

type mdStyle struct {
	bold, italic, strike, code bool
	link                       string
}

type mdSpan struct {
	text string
	mdStyle
}

func isPunct(r rune) bool { return r < 128 && unicode.IsPunct(r) || r < 128 && unicode.IsSymbol(r) }

// parseInline turns inline Markdown into styled spans. Soft line breaks
// become spaces; hard breaks (two trailing spaces or a backslash) newlines.
func parseInline(src string) []mdSpan {
	return inlineSpans([]rune(src), mdStyle{})
}

func inlineSpans(rs []rune, st mdStyle) []mdSpan {
	var out []mdSpan
	var buf []rune
	flush := func() {
		if len(buf) > 0 {
			out = append(out, mdSpan{string(buf), st})
			buf = nil
		}
	}
	runLen := func(i int) int {
		n := 0
		for i+n < len(rs) && rs[i+n] == rs[i] {
			n++
		}
		return n
	}
	for i := 0; i < len(rs); {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs) && rs[i+1] == '\n':
			buf = append(buf, '\n')
			i += 2
		case c == '\\' && i+1 < len(rs) && isPunct(rs[i+1]):
			buf = append(buf, rs[i+1])
			i += 2
		case c == '\n':
			n := len(buf)
			for n > 0 && buf[n-1] == ' ' {
				n--
			}
			hard := len(buf)-n >= 2
			buf = buf[:n]
			if hard {
				buf = append(buf, '\n')
			} else {
				buf = append(buf, ' ')
			}
			i++
			for i < len(rs) && (rs[i] == ' ' || rs[i] == '\t') {
				i++
			}
		case c == '`':
			n := runLen(i)
			j := i + n
			end := -1
			for j < len(rs) {
				if rs[j] == '`' {
					m := runLen(j)
					if m == n {
						end = j
						break
					}
					j += m
					continue
				}
				j++
			}
			if end < 0 {
				buf = append(buf, rs[i:i+n]...)
				i += n
				continue
			}
			code := strings.ReplaceAll(string(rs[i+n:end]), "\n", " ")
			if len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.TrimSpace(code) != "" {
				code = code[1 : len(code)-1]
			}
			flush()
			cs := st
			cs.code = true
			out = append(out, mdSpan{code, cs})
			i = end + n
		case c == '!' && i+1 < len(rs) && rs[i+1] == '[':
			if label, dest, next, ok := linkAt(rs, i+1); ok {
				flush()
				text := string(label)
				if text == "" {
					text = dest
				}
				ls := st
				ls.link = dest
				out = append(out, mdSpan{text, ls})
				i = next
				continue
			}
			buf = append(buf, c)
			i++
		case c == '[':
			if label, dest, next, ok := linkAt(rs, i); ok {
				flush()
				ls := st
				ls.link = dest
				out = append(out, inlineSpans(label, ls)...)
				i = next
				continue
			}
			buf = append(buf, c)
			i++
		case c == '<':
			j := i + 1
			for j < len(rs) && rs[j] != '>' && rs[j] != ' ' && rs[j] != '\n' {
				j++
			}
			dest := string(rs[i+1 : min(j, len(rs))])
			if j < len(rs) && rs[j] == '>' && (strings.HasPrefix(dest, "http://") || strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "mailto:")) {
				flush()
				ls := st
				ls.link = dest
				out = append(out, mdSpan{strings.TrimPrefix(dest, "mailto:"), ls})
				i = j + 1
				continue
			}
			buf = append(buf, c)
			i++
		case c == '*' || c == '_' || c == '~':
			n := runLen(i)
			if (c == '~' && n != 2) || n > 3 || i+n >= len(rs) || unicode.IsSpace(rs[i+n]) ||
				(c == '_' && i > 0 && isWordRune(rs[i-1])) {
				buf = append(buf, rs[i:i+n]...)
				i += n
				continue
			}
			end := closingRun(rs, i+n, c, n)
			if end < 0 {
				buf = append(buf, rs[i:i+n]...)
				i += n
				continue
			}
			flush()
			is := st
			switch {
			case c == '~':
				is.strike = true
			case n == 1:
				is.italic = true
			case n == 2:
				is.bold = true
			default:
				is.bold, is.italic = true, true
			}
			out = append(out, inlineSpans(rs[i+n:end], is)...)
			i = end + n
		default:
			buf = append(buf, c)
			i++
		}
	}
	flush()
	return out
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// closingRun finds a run of exactly n delimiter characters c that can close
// emphasis (not preceded by whitespace; for _ not followed by a word character).
func closingRun(rs []rune, from int, c rune, n int) int {
	for j := from; j < len(rs); {
		if rs[j] == '\\' {
			j += 2
			continue
		}
		if rs[j] == '`' {
			// skip code spans
			k := j + 1
			for k < len(rs) && rs[k] != '`' {
				k++
			}
			j = k + 1
			continue
		}
		if rs[j] != c {
			j++
			continue
		}
		m := 0
		for j+m < len(rs) && rs[j+m] == c {
			m++
		}
		if m == n && j > from && !unicode.IsSpace(rs[j-1]) && !(c == '_' && j+m < len(rs) && isWordRune(rs[j+m])) {
			return j
		}
		j += m
	}
	return -1
}

// linkAt parses [label](dest "title") starting at the '[' at i.
func linkAt(rs []rune, i int) (label []rune, dest string, next int, ok bool) {
	depth := 0
	j := i
	for ; j < len(rs); j++ {
		switch rs[j] {
		case '\\':
			j++
		case '[':
			depth++
		case ']':
			depth--
		}
		if depth == 0 {
			break
		}
	}
	if j >= len(rs) || j+1 >= len(rs) || rs[j+1] != '(' {
		return nil, "", 0, false
	}
	k := j + 2
	paren := 1
	start := k
	for ; k < len(rs); k++ {
		if rs[k] == '(' {
			paren++
		} else if rs[k] == ')' {
			paren--
			if paren == 0 {
				break
			}
		}
	}
	if k >= len(rs) {
		return nil, "", 0, false
	}
	d := strings.TrimSpace(string(rs[start:k]))
	if strings.HasPrefix(d, "<") {
		if e := strings.Index(d, ">"); e > 0 {
			d = d[1:e]
		}
	} else if sp := strings.IndexAny(d, " \t"); sp > 0 {
		d = d[:sp] // drop a "title"
	}
	return rs[i+1 : j], d, k + 1, true
}

// inlineRequests returns the plain text of inline Markdown and the style
// requests for it, as if inserted at base.
func inlineRequests(src string, base int, tabID string) (string, []request) {
	spans := parseInline(src)
	var b strings.Builder
	type rng struct {
		start, end int
		key        string
	}
	var ranges []rng
	pos := 0
	for _, s := range spans {
		b.WriteString(s.text)
		n := u16(s.text)
		add := func(key string) {
			if l := len(ranges); l > 0 && ranges[l-1].key == key && ranges[l-1].end == pos {
				ranges[l-1].end = pos + n
				return
			}
			ranges = append(ranges, rng{pos, pos + n, key})
		}
		if n > 0 {
			if s.bold {
				add("bold")
			}
			if s.italic {
				add("italic")
			}
			if s.strike {
				add("strikethrough")
			}
			if s.code {
				add("code")
			}
			if s.link != "" {
				add("link:" + s.link)
			}
		}
		pos += n
	}
	var reqs []request
	for _, r := range ranges {
		if r.end <= r.start {
			continue
		}
		start, end := base+r.start, base+r.end
		switch {
		case r.key == "code":
			reqs = append(reqs, updateTextStyle(start, end, map[string]any{"weightedFontFamily": map[string]any{"fontFamily": "Courier New", "weight": 400}}, []string{"weightedFontFamily"}, tabID, ""))
		case strings.HasPrefix(r.key, "link:"):
			reqs = append(reqs, updateTextStyle(start, end, map[string]any{"link": map[string]any{"url": r.key[5:]}}, []string{"link"}, tabID, ""))
		default:
			reqs = append(reqs, updateTextStyle(start, end, map[string]any{r.key: true}, []string{r.key}, tabID, ""))
		}
	}
	return b.String(), reqs
}

// ---------------------------------------------------------------------------
// Blocks to requests

type mdWriter struct {
	tab    string
	cursor int
	reqs   []request
	gap    int // index of the last block-gap request, -1 if none
}

func normalStyle() map[string]any { return map[string]any{"namedStyleType": "NORMAL_TEXT"} }

func (w *mdWriter) add(r ...request) { w.reqs = append(w.reqs, r...) }

func (w *mdWriter) paraStyle(start, end int, style map[string]any) {
	fields := make([]string, 0, len(style))
	for _, k := range []string{"namedStyleType", "indentStart", "indentFirstLine", "spaceBelow"} {
		if _, ok := style[k]; ok {
			fields = append(fields, k)
		}
	}
	w.add(updateParagraphStyle(start, end, style, fields, w.tab, ""))
}

// insertInline inserts one paragraph of inline Markdown (prefix is literal
// text placed before it) and styles it.
func (w *mdWriter) insertInline(prefix, src string) {
	start := w.cursor
	text, styles := inlineRequests(src, start+u16(prefix), w.tab)
	full := prefix + text + "\n"
	w.add(insertText(start, full, w.tab, ""))
	w.cursor += u16(full)
	w.add(updateTextStyle(start, w.cursor, map[string]any{}, resetFields, w.tab, ""))
	w.add(styles...)
}

func (w *mdWriter) blockGap(start, end int) {
	if end > start {
		w.gap = len(w.reqs)
		w.paraStyle(end-1, end, map[string]any{"spaceBelow": dim(12)})
	}
}

// markdownRequests converts Markdown into requests inserting it at start.
// The source is cleaned first (see cleanText), so every computed range
// matches the text Google inserts.
func markdownRequests(src, tabID string, start int) []request {
	src = cleanText(src)
	if strings.TrimSpace(src) == "" {
		return nil
	}
	w := &mdWriter{tab: tabID, cursor: start, gap: -1}
	for _, b := range parseMarkdown(src) {
		bs := w.cursor
		switch b.kind {
		case "heading":
			w.insertInline("", b.text)
			w.paraStyle(bs, w.cursor, map[string]any{"namedStyleType": "HEADING_" + string(rune('0'+b.level))})
		case "para":
			w.insertInline("", b.text)
			w.paraStyle(bs, w.cursor, normalStyle())
			w.blockGap(bs, w.cursor)
		case "code":
			text := b.text + "\n"
			w.add(insertText(bs, text, w.tab, ""))
			w.cursor += u16(text)
			w.paraStyle(bs, w.cursor, normalStyle())
			w.add(updateTextStyle(bs, w.cursor, map[string]any{}, resetFields, w.tab, ""))
			if w.cursor-1 > bs {
				w.add(updateTextStyle(bs, w.cursor-1, map[string]any{"weightedFontFamily": map[string]any{"fontFamily": "Courier New", "weight": 400}}, []string{"weightedFontFamily"}, w.tab, ""))
			}
			w.blockGap(bs, w.cursor)
		case "quote":
			for _, p := range b.paras {
				w.insertInline("", p)
			}
			w.paraStyle(bs, w.cursor, map[string]any{"namedStyleType": "NORMAL_TEXT", "indentStart": dim(36), "indentFirstLine": dim(36)})
			w.blockGap(bs, w.cursor)
		case "hr":
			w.add(insertText(bs, "\n", w.tab, ""))
			w.cursor++
			w.add(bottomRule(bs, w.cursor, w.tab, ""))
		case "list":
			tabs := 0
			allTasks := true
			for _, it := range b.items {
				allTasks = allTasks && it.task
			}
			for _, it := range b.items {
				prefix := strings.Repeat("\t", it.level)
				tabs += it.level
				if it.task && !allTasks {
					// Not a checklist (some items are not tasks): keep the box as text.
					box := "[ ] "
					if it.checked {
						box = "[x] "
					}
					prefix += box
				}
				itemStart := w.cursor + u16(prefix)
				w.insertInline(prefix, it.text)
				if it.checked && allTasks && w.cursor-1 > itemStart {
					// The Docs API cannot tick a checklist box; Docs shows checked
					// items struck through, and get_doc_as_markdown reads them back as [x].
					w.add(updateTextStyle(itemStart, w.cursor-1, map[string]any{"strikethrough": true}, []string{"strikethrough"}, w.tab, ""))
				}
			}
			w.paraStyle(bs, w.cursor, normalStyle())
			preset := "BULLET_DISC_CIRCLE_SQUARE"
			switch {
			case allTasks:
				preset = "BULLET_CHECKBOX"
			case b.ordered:
				preset = "NUMBERED_DECIMAL_ALPHA_ROMAN"
			}
			// createParagraphBullets turns the leading tabs into nesting levels and removes them.
			w.add(request{"createParagraphBullets": map[string]any{"range": rangeOf(bs, w.cursor, w.tab, ""), "bulletPreset": preset}})
			w.cursor -= tabs
			w.blockGap(bs, w.cursor)
		case "table":
			w.table(b.rows)
		}
	}
	return w.reqs
}

// table inserts a table and fills it. An empty R x C table inserted at L
// keeps a newline paragraph at L, puts cell (r, c)'s paragraph at
// L + 4 + r*(1+2C) + 2c and ends at L + 3 + R*(1+2C); cells are filled last to
// first so those indices stay valid.
func (w *mdWriter) table(rows [][]string) {
	start := w.cursor
	nr, nc := len(rows), len(rows[0])
	if nr > maxTableRows || nc > maxTableCols {
		for _, row := range rows {
			w.insertInline("", strings.Join(row, " | "))
		}
		w.paraStyle(start, w.cursor, normalStyle())
		return
	}
	if w.gap >= 0 && w.gap == len(w.reqs)-1 {
		w.reqs = w.reqs[:w.gap] // the table's own leading newline already separates it
		w.gap = -1
	}
	fills, total := tableFill(rows, start, w.tab, true)
	w.add(insertTable(start, false, nr, nc, w.tab, ""))
	w.paraStyle(start, start+1, normalStyle())
	w.add(fills...)
	w.cursor = start + 3 + nr*(1+2*nc) + total
}

// tableFill returns the requests filling an empty table inserted at index
// (cells from last to first), and the UTF-16 length of the inserted text.
// Cell sources are inline Markdown when markdown is true, else literal text.
func tableFill(rows [][]string, index int, tabID string, markdown bool) ([]request, int) {
	var reqs []request
	total := 0
	stride := 1 + 2*len(rows[0])
	for r := len(rows) - 1; r >= 0; r-- {
		for c := len(rows[r]) - 1; c >= 0; c-- {
			at := index + 4 + r*stride + 2*c
			text, styles := rows[r][c], []request(nil)
			if markdown {
				text, styles = inlineRequests(rows[r][c], at, tabID)
			}
			if text == "" {
				continue
			}
			n := u16(text)
			reqs = append(reqs, insertText(at, text, tabID, ""))
			reqs = append(reqs, styles...)
			if r == 0 && markdown {
				reqs = append(reqs, updateTextStyle(at, at+n, map[string]any{"bold": true}, []string{"bold"}, tabID, ""))
			}
			total += n
		}
	}
	return reqs, total
}

// markdownInsertRequests inserts Markdown at insertAt. splitParagraph opens
// a new paragraph first (insertAt is inside a paragraph); dropBullet keeps the
// first new paragraph from inheriting a list bullet.
func markdownInsertRequests(src string, insertAt int, tabID string, splitParagraph, dropBullet bool) []request {
	contentStart := insertAt
	if splitParagraph {
		contentStart++
	}
	md := markdownRequests(src, tabID, contentStart)
	if len(md) == 0 {
		return nil
	}
	var reqs []request
	if splitParagraph {
		reqs = append(reqs, insertText(insertAt, "\n", tabID, ""))
	}
	if dropBullet {
		reqs = append(reqs, deleteBullets(contentStart, contentStart+1, tabID, ""))
	}
	return append(reqs, md...)
}

// sectionMarkdownRequests replaces (or with appendMode appends to) the body
// of a heading section with Markdown.
func sectionMarkdownRequests(s *section, src string, appendMode bool, tabID string) []request {
	atBodyEnd := s.SectionEnd == s.Last.EndIndex-1
	dropBullet := atBodyEnd && s.Last.Paragraph != nil && s.Last.Paragraph.Bullet != nil
	if appendMode || s.SectionEnd <= s.BodyStart {
		return markdownInsertRequests(src, s.SectionEnd, tabID, atBodyEnd && s.Last.StartIndex < s.SectionEnd, dropBullet)
	}
	ins := markdownInsertRequests(src, s.BodyStart, tabID, false, dropBullet)
	if len(ins) == 0 {
		return nil
	}
	return append([]request{deleteRange(s.BodyStart, s.SectionEnd, tabID, "")}, ins...)
}
