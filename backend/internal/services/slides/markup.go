package slides

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

const emuPerPt = 12700.0

func toPt(d dim) float64 {
	if d.Unit == "PT" {
		return round2(d.Magnitude)
	}
	return round2(d.Magnitude / emuPerPt)
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// affine is a 2D transform [a c e; b d f] (Slides: scaleX, shearX, translateX;
// shearY, scaleY, translateY) in EMU.
type affine struct{ a, b, c, d, e, f float64 }

var identity = affine{a: 1, d: 1}

func (m affine) then(child affine) affine {
	// m ∘ child: apply child first, then m.
	return affine{
		a: m.a*child.a + m.c*child.b,
		b: m.b*child.a + m.d*child.b,
		c: m.a*child.c + m.c*child.d,
		d: m.b*child.c + m.d*child.d,
		e: m.a*child.e + m.c*child.f + m.e,
		f: m.b*child.e + m.d*child.f + m.f,
	}
}

type rawTransform struct {
	ScaleX     float64 `json:"scaleX"`
	ScaleY     float64 `json:"scaleY"`
	ShearX     float64 `json:"shearX"`
	ShearY     float64 `json:"shearY"`
	TranslateX float64 `json:"translateX"`
	TranslateY float64 `json:"translateY"`
	Unit       string  `json:"unit"`
}

func transformOf(raw json.RawMessage) affine {
	var w struct {
		Transform *rawTransform `json:"transform"`
	}
	if json.Unmarshal(raw, &w) != nil || w.Transform == nil {
		return identity
	}
	t := w.Transform
	k := 1.0
	if t.Unit == "PT" {
		k = emuPerPt
	}
	return affine{a: t.ScaleX, b: t.ShearY, c: t.ShearX, d: t.ScaleY, e: t.TranslateX * k, f: t.TranslateY * k}
}

func sizeEMU(s *size) (w, h float64) {
	if s == nil {
		return 0, 0
	}
	w, h = s.Width.Magnitude, s.Height.Magnitude
	if s.Width.Unit == "PT" {
		w *= emuPerPt
	}
	if s.Height.Unit == "PT" {
		h *= emuPerPt
	}
	return w, h
}

// box is the page-aligned bounding box (in points) of the element's
// rectangle after its transform, so rotated and flipped elements are right.
func box(m affine, s *size) map[string]float64 {
	w, h := sizeEMU(s)
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, p := range [4][2]float64{{0, 0}, {w, 0}, {0, h}, {w, h}} {
		x := m.a*p[0] + m.c*p[1] + m.e
		y := m.b*p[0] + m.d*p[1] + m.f
		minX, maxX = math.Min(minX, x), math.Max(maxX, x)
		minY, maxY = math.Min(minY, y), math.Max(maxY, y)
	}
	out := map[string]float64{
		"x": round2(minX / emuPerPt), "y": round2(minY / emuPerPt),
		"w": round2((maxX - minX) / emuPerPt), "h": round2((maxY - minY) / emuPerPt),
	}
	if m.b != 0 || m.c != 0 || m.a < 0 || m.d < 0 {
		// Rotation in degrees (clockwise, as in the Slides editor) and flips.
		if deg := math.Round(math.Atan2(m.b, m.a)*180/math.Pi*10) / 10; deg != 0 {
			out["rotation"] = deg
		}
		if m.a*m.d-m.b*m.c < 0 {
			out["flipped"] = 1
		}
	}
	return out
}

// styles collects distinct text styles; runs refer to them by index.
type styles struct {
	list []map[string]any
	idx  map[string]int
}

func (st *styles) add(raw map[string]any) (int, bool) {
	s := compactStyle(raw)
	if len(s) == 0 {
		return 0, false
	}
	key, _ := json.Marshal(s)
	if i, ok := st.idx[string(key)]; ok {
		return i, true
	}
	st.idx[string(key)] = len(st.list)
	st.list = append(st.list, s)
	return len(st.list) - 1, true
}

func compactStyle(raw map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"bold", "italic", "underline", "strikethrough", "smallCaps"} {
		if v, ok := raw[k].(bool); ok && v {
			out[k] = true
		}
	}
	if v, ok := raw["baselineOffset"].(string); ok && v != "" && v != "NONE" && v != "BASELINE_OFFSET_UNSPECIFIED" {
		out["baselineOffset"] = v
	}
	if f, ok := raw["fontFamily"].(string); ok && f != "" {
		out["font"] = f
	}
	if fs, ok := raw["fontSize"].(map[string]any); ok {
		if m, ok := fs["magnitude"].(float64); ok {
			out["size"] = m
		}
	}
	if c := colorHex(raw["foregroundColor"]); c != "" {
		out["color"] = c
	}
	if c := colorHex(raw["backgroundColor"]); c != "" {
		out["highlight"] = c
	}
	if l, ok := raw["link"].(map[string]any); ok {
		for _, k := range []string{"url", "slideIndex", "pageObjectId", "relativeLink"} {
			if v, ok := l[k]; ok {
				out["link"] = v
				break
			}
		}
	}
	return out
}

func colorHex(v any) string {
	oc, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	inner, ok := oc["opaqueColor"].(map[string]any)
	if !ok {
		return ""
	}
	if th, ok := inner["themeColor"].(string); ok {
		return "theme:" + th
	}
	rgb, ok := inner["rgbColor"].(map[string]any)
	if !ok {
		return ""
	}
	ch := func(k string) int {
		f, _ := rgb[k].(float64)
		return int(math.Round(f * 255))
	}
	return fmt.Sprintf("#%02X%02X%02X", ch("red"), ch("green"), ch("blue"))
}

func paragraphs(t *textContent, st *styles) []map[string]any {
	if t == nil {
		return nil
	}
	var out []map[string]any
	var cur map[string]any
	for _, e := range t.TextElements {
		if e.ParagraphMarker != nil {
			cur = map[string]any{}
			if e.ParagraphMarker.Bullet != nil {
				cur["bullet"] = e.ParagraphMarker.Bullet.NestingLevel
			}
			if a, ok := e.ParagraphMarker.Style["alignment"].(string); ok && a != "" && a != "START" {
				cur["align"] = a
			}
			out = append(out, cur)
			continue
		}
		content, style := "", map[string]any(nil)
		switch {
		case e.TextRun != nil:
			content, style = e.TextRun.Content, e.TextRun.Style
		case e.AutoText != nil:
			content, style = e.AutoText.Content, e.AutoText.Style
		default:
			continue
		}
		if cur == nil {
			cur = map[string]any{}
			out = append(out, cur)
		}
		content = strings.TrimSuffix(content, "\n")
		if content == "" {
			continue
		}
		run := map[string]any{"t": content}
		if i, ok := st.add(style); ok {
			run["s"] = i
		}
		runs, _ := cur["runs"].([]map[string]any)
		cur["runs"] = append(runs, run)
	}
	// Drop trailing empty paragraphs.
	for len(out) > 0 && out[len(out)-1]["runs"] == nil {
		out = out[:len(out)-1]
	}
	return out
}

func markupElements(raws []json.RawMessage, parent affine, group string, st *styles, want map[string]bool, all bool) []map[string]any {
	var out []map[string]any
	for _, raw := range raws {
		var e element
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		m := parent.then(transformOf(raw))
		selected := all || want[e.ObjectID]
		if !selected {
			if e.ElementGroup != nil {
				out = append(out, markupElements(e.ElementGroup.Children, m, e.ObjectID, st, want, false)...)
			}
			continue
		}
		el := map[string]any{"id": e.ObjectID, "kind": e.kind(), "box": box(m, e.Size)}
		if group != "" && !all {
			el["group"] = group
		}
		switch {
		case e.Shape != nil:
			if e.Shape.ShapeType != "" && e.Shape.ShapeType != "TEXT_BOX" {
				el["shape"] = e.Shape.ShapeType
			}
			if e.Shape.Placeholder != nil {
				el["placeholder"] = e.Shape.Placeholder.Type
			}
			if p := paragraphs(e.Shape.Text, st); len(p) > 0 {
				el["paragraphs"] = p
			}
		case e.Table != nil:
			var cells [][]any
			for _, r := range e.Table.TableRows {
				var row []any
				for _, c := range r.TableCells {
					row = append(row, paragraphs(c.Text, st))
				}
				cells = append(cells, row)
			}
			el["rows"], el["columns"], el["cells"] = e.Table.Rows, e.Table.Columns, cells
		case e.Image != nil:
			if e.Image.SourceURL != "" {
				el["source_url"] = e.Image.SourceURL
			}
		case e.ElementGroup != nil:
			el["children"] = markupElements(e.ElementGroup.Children, m, e.ObjectID, st, want, true)
		case e.WordArt != nil:
			el["text"] = e.WordArt.RenderedText
		case e.SheetsChart != nil:
			el["spreadsheet_id"], el["chart_id"] = e.SheetsChart.SpreadsheetID, e.SheetsChart.ChartID
		}
		if e.Description != "" {
			el["alt_text"] = e.Description
		}
		delete(el, "kind")
		if k := e.kind(); k != "shape" && k != "text_box" && k != "placeholder" {
			el["kind"] = k
		}
		out = append(out, el)
	}
	return out
}

func findRaw(raws []json.RawMessage, want map[string]bool, found map[string]bool) []json.RawMessage {
	var out []json.RawMessage
	for _, raw := range raws {
		var e element
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if want[e.ObjectID] {
			out = append(out, raw)
			markFound(raw, found) // the group's whole subtree is in the reply
			continue
		}
		if e.ElementGroup != nil {
			out = append(out, findRaw(e.ElementGroup.Children, want, found)...)
		}
	}
	return out
}

func markup(pg *page, targets []string, raw bool) (any, error) {
	want := map[string]bool{}
	notes := false
	for _, t := range targets {
		if t == "notes" {
			notes = true
		} else if t != "" {
			want[t] = true
		}
	}
	all := len(want) == 0 && !notes
	if raw {
		out := map[string]any{"page_id": pg.ObjectID}
		if all {
			out["pageElements"] = pg.PageElements
		} else {
			found := map[string]bool{}
			out["pageElements"] = findRaw(pg.PageElements, want, found)
			if err := missing(want, found); err != nil {
				return nil, err
			}
		}
		if notes && pg.SlideProperties != nil && pg.SlideProperties.NotesPage != nil {
			out["notesPage"] = pg.SlideProperties.NotesPage
		}
		return out, nil
	}
	st := &styles{idx: map[string]int{}}
	out := map[string]any{"page_id": pg.ObjectID}
	if all || len(want) > 0 {
		els := markupElements(pg.PageElements, identity, "", st, want, all)
		if !all {
			found := map[string]bool{}
			var walk func([]map[string]any)
			walk = func(list []map[string]any) {
				for _, e := range list {
					found[e["id"].(string)] = true
					if kids, ok := e["children"].([]map[string]any); ok {
						walk(kids)
					}
				}
			}
			walk(els)
			if err := missing(want, found); err != nil {
				return nil, err
			}
		}
		out["elements"] = els
	}
	if notes || all {
		if id, _ := pg.notes(); id != "" {
			for _, e := range parseElements(pg.SlideProperties.NotesPage.PageElements) {
				if e.ObjectID == id && e.Shape != nil {
					out["notes"] = map[string]any{"id": id, "paragraphs": paragraphs(e.Shape.Text, st)}
				}
			}
		}
	}
	if len(st.list) > 0 {
		out["styles"] = st.list
	}
	return out, nil
}

func missing(want, found map[string]bool) error {
	var miss []string
	for id := range want {
		if !found[id] {
			miss = append(miss, id)
		}
	}
	if len(miss) > 0 {
		return mcp.UserErr("not on this page: %s", strings.Join(miss, ", "))
	}
	return nil
}

// markFound marks an element and all its descendants as returned.
func markFound(raw json.RawMessage, found map[string]bool) {
	var e element
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	found[e.ObjectID] = true
	if e.ElementGroup != nil {
		for _, c := range e.ElementGroup.Children {
			markFound(c, found)
		}
	}
}
