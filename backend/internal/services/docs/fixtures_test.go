package docs

import "encoding/json"

// body builds Docs body content with correct UTF-16 indices.
type body struct {
	pos     int
	content []Element
}

func newBody() *body {
	return &body{pos: 1, content: []Element{{EndIndex: 1, SectionBreak: &SectionBreak{SectionStyle: map[string]any{"sectionType": "CONTINUOUS"}}}}}
}

// run is a styled text run.
type run struct {
	text  string
	style TextStyle
}

func (b *body) paragraph(named string, bullet *Bullet, parts ...any) *body {
	start := b.pos
	p := &Paragraph{ParagraphStyle: ParagraphStyle{NamedStyleType: named}, Bullet: bullet}
	add := func(pe ParagraphElement, n int) {
		pe.StartIndex, pe.EndIndex = b.pos, b.pos+n
		p.Elements = append(p.Elements, pe)
		b.pos += n
	}
	for _, x := range parts {
		switch v := x.(type) {
		case string:
			add(ParagraphElement{TextRun: &TextRun{Content: v}}, u16(v))
		case run:
			add(ParagraphElement{TextRun: &TextRun{Content: v.text, TextStyle: v.style}}, u16(v.text))
		case ParagraphElement:
			add(v, 1)
		}
	}
	add(ParagraphElement{TextRun: &TextRun{Content: "\n"}}, 1)
	b.content = append(b.content, Element{StartIndex: start, EndIndex: b.pos, Paragraph: p})
	return b
}

func (b *body) para(text string) *body { return b.paragraph("NORMAL_TEXT", nil, text) }
func (b *body) heading(level int, text string) *body {
	return b.paragraph("HEADING_"+string(rune('0'+level)), nil, text)
}
func (b *body) item(list string, level int, text string) *body {
	return b.paragraph("NORMAL_TEXT", &Bullet{ListID: list, NestingLevel: level}, text)
}

// table adds a table: a start marker, per row a row marker and per cell a
// cell marker plus its paragraph, and an end marker.
func (b *body) table(rows [][]string) *body {
	start := b.pos
	t := &Table{Rows: len(rows), Columns: len(rows[0])}
	b.pos++
	for _, row := range rows {
		tr := TableRow{StartIndex: b.pos}
		b.pos++
		for _, cell := range row {
			c := TableCell{StartIndex: b.pos}
			b.pos++
			ps := b.pos
			text := cell + "\n"
			c.Content = []Element{{StartIndex: ps, EndIndex: ps + u16(text), Paragraph: &Paragraph{
				Elements: []ParagraphElement{{StartIndex: ps, EndIndex: ps + u16(text), TextRun: &TextRun{Content: text}}}}}}
			b.pos += u16(text)
			c.EndIndex = b.pos
			tr.TableCells = append(tr.TableCells, c)
		}
		tr.EndIndex = b.pos
		t.TableRows = append(t.TableRows, tr)
	}
	b.pos++
	b.content = append(b.content, Element{StartIndex: start, EndIndex: b.pos, Table: t})
	return b
}

func (b *body) tab() *DocumentTab { return &DocumentTab{Body: &Body{Content: b.content}} }

func oneTabDoc(id, title string, t *DocumentTab) *Document {
	return &Document{DocumentID: id, Title: title, RevisionID: "rev-1", Tabs: []Tab{{TabProperties: TabProperties{TabID: "t.0", Title: "Tab 1"}, DocumentTab: t}}}
}

// asJSON round-trips v through JSON so handlers answer like the real API.
func asJSON(v any) map[string]any {
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func ptr[T any](v T) *T { return &v }

// sampleTab is a small document: a heading with a section, a bullet list,
// a checklist, a numbered list, a table and a final paragraph.
func sampleTab() *DocumentTab {
	b := newBody().
		heading(1, "Plan").
		paragraph("NORMAL_TEXT", nil, "Read ", run{"chapter 3", TextStyle{Bold: true}}, " and ",
			run{"notes", TextStyle{Link: &Link{URL: "https://example.com/n"}}}, ".").
		item("ul", 0, "Apples").
		item("ul", 1, "Green").
		item("ol", 0, "First").
		item("ol", 0, "Second").
		heading(2, "Details").
		para("Body text").
		table([][]string{{"Name", "Grade"}, {"Ana", "A"}}).
		heading(1, "Other").
		para("End")
	t := b.tab()
	t.Lists = map[string]List{}
	var ul, ol List
	sym := "●"
	ul.ListProperties.NestingLevels = []struct {
		GlyphType   string  `json:"glyphType,omitempty"`
		GlyphSymbol *string `json:"glyphSymbol,omitempty"`
	}{{GlyphSymbol: &sym}, {GlyphSymbol: &sym}}
	ol.ListProperties.NestingLevels = []struct {
		GlyphType   string  `json:"glyphType,omitempty"`
		GlyphSymbol *string `json:"glyphSymbol,omitempty"`
	}{{GlyphType: "DECIMAL"}}
	t.Lists["ul"], t.Lists["ol"] = ul, ol
	t.Headers = map[string]Segment{"kix.h1": {HeaderID: "kix.h1", Content: []Element{{StartIndex: 0, EndIndex: 8, Paragraph: &Paragraph{
		Elements: []ParagraphElement{{StartIndex: 0, EndIndex: 8, TextRun: &TextRun{Content: "Header!\n"}}}}}}}}
	t.DocumentStyle = &DocumentStyle{DefaultHeaderID: "kix.h1"}
	return t
}
