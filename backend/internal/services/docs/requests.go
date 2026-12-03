package docs

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// Builders for Docs API batchUpdate requests. Every location and range takes
// an optional tab ID and segment ID (header, footer or footnote).

type request = map[string]any

const pt = "PT"

func dim(v float64) map[string]any { return map[string]any{"magnitude": v, "unit": pt} }

// u16 is the length of s in UTF-16 code units, the unit of Docs indices.
func u16(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func location(index int, tabID, segmentID string) map[string]any {
	loc := map[string]any{"index": index}
	if segmentID != "" {
		loc["segmentId"] = segmentID
	}
	if tabID != "" {
		loc["tabId"] = tabID
	}
	return loc
}

func endLocation(tabID, segmentID string) map[string]any {
	loc := map[string]any{}
	if segmentID != "" {
		loc["segmentId"] = segmentID
	}
	if tabID != "" {
		loc["tabId"] = tabID
	}
	return loc
}

// at fills an insert request body with location or endOfSegmentLocation.
func at(body map[string]any, index int, end bool, tabID, segmentID string) map[string]any {
	if end {
		body["endOfSegmentLocation"] = endLocation(tabID, segmentID)
	} else {
		body["location"] = location(index, tabID, segmentID)
	}
	return body
}

func rangeOf(start, end int, tabID, segmentID string) map[string]any {
	r := map[string]any{"startIndex": start, "endIndex": end}
	if segmentID != "" {
		r["segmentId"] = segmentID
	}
	if tabID != "" {
		r["tabId"] = tabID
	}
	return r
}

func insertText(index int, text, tabID, segmentID string) request {
	return request{"insertText": at(map[string]any{"text": text}, index, false, tabID, segmentID)}
}

func insertTextAtEnd(text, tabID, segmentID string) request {
	return request{"insertText": at(map[string]any{"text": text}, 0, true, tabID, segmentID)}
}

func deleteRange(start, end int, tabID, segmentID string) request {
	return request{"deleteContentRange": map[string]any{"range": rangeOf(start, end, tabID, segmentID)}}
}

func updateTextStyle(start, end int, style map[string]any, fields []string, tabID, segmentID string) request {
	return request{"updateTextStyle": map[string]any{
		"range": rangeOf(start, end, tabID, segmentID), "textStyle": style, "fields": strings.Join(fields, ","),
	}}
}

func updateParagraphStyle(start, end int, style map[string]any, fields []string, tabID, segmentID string) request {
	return request{"updateParagraphStyle": map[string]any{
		"range": rangeOf(start, end, tabID, segmentID), "paragraphStyle": style, "fields": strings.Join(fields, ","),
	}}
}

func replaceAll(find, replace string, matchCase bool, tabID string) request {
	body := map[string]any{"containsText": map[string]any{"text": find, "matchCase": matchCase}, "replaceText": replace}
	if tabID != "" {
		body["tabsCriteria"] = map[string]any{"tabIds": []string{tabID}}
	}
	return request{"replaceAllText": body}
}

func insertTable(index int, end bool, rows, cols int, tabID, segmentID string) request {
	return request{"insertTable": at(map[string]any{"rows": rows, "columns": cols}, index, end, tabID, segmentID)}
}

func insertPageBreak(index int, end bool, tabID string) request {
	return request{"insertPageBreak": at(map[string]any{}, index, end, tabID, "")}
}

func insertSectionBreak(index int, end bool, sectionType, tabID string) request {
	return request{"insertSectionBreak": at(map[string]any{"sectionType": sectionType}, index, end, tabID, "")}
}

func insertImage(index int, end bool, uri string, width, height float64, tabID, segmentID string) request {
	body := at(map[string]any{"uri": uri}, index, end, tabID, segmentID)
	size := map[string]any{}
	if width > 0 {
		size["width"] = dim(width)
	}
	if height > 0 {
		size["height"] = dim(height)
	}
	if len(size) > 0 {
		body["objectSize"] = size
	}
	return request{"insertInlineImage": body}
}

func tableStart(index int, tabID, segmentID string) map[string]any {
	return location(index, tabID, segmentID)
}

func pinHeaderRows(tableStartIndex, count int, tabID, segmentID string) request {
	return request{"pinTableHeaderRows": map[string]any{
		"tableStartLocation": tableStart(tableStartIndex, tabID, segmentID), "pinnedHeaderRowsCount": count,
	}}
}

// Bullet presets (BulletGlyphPreset) the API accepts.
var bulletPresets = []string{
	"BULLET_DISC_CIRCLE_SQUARE", "BULLET_DIAMONDX_ARROW3D_SQUARE", "BULLET_CHECKBOX", "BULLET_ARROW_DIAMOND_DISC",
	"BULLET_STAR_CIRCLE_SQUARE", "BULLET_ARROW3D_CIRCLE_SQUARE", "BULLET_LEFTTRIANGLE_DIAMOND_DISC",
	"BULLET_DIAMONDX_HOLLOWDIAMOND_SQUARE", "BULLET_DIAMOND_CIRCLE_SQUARE", "NUMBERED_DECIMAL_ALPHA_ROMAN",
	"NUMBERED_DECIMAL_ALPHA_ROMAN_PARENS", "NUMBERED_DECIMAL_NESTED", "NUMBERED_UPPERALPHA_ALPHA_ROMAN",
	"NUMBERED_UPPERROMAN_UPPERALPHA_DECIMAL", "NUMBERED_ZERODECIMAL_ALPHA_ROMAN",
}

func presetFor(listType, preset string) (string, error) {
	if preset != "" {
		if !contains(bulletPresets, preset) {
			return "", mcp.UserErr("bullet_preset must be one of %s", strings.Join(bulletPresets, ", "))
		}
		return preset, nil
	}
	switch listType {
	case "", "UNORDERED":
		return "BULLET_DISC_CIRCLE_SQUARE", nil
	case "CHECKBOX":
		return "BULLET_CHECKBOX", nil
	case "ORDERED":
		return "NUMBERED_DECIMAL_ALPHA_ROMAN", nil
	}
	return "", mcp.UserErr("list_type must be UNORDERED, ORDERED, CHECKBOX or NONE (got %q)", listType)
}

// bulletRequests turns the paragraphs in start..end into a list. Docs takes
// the nesting level from leading tab characters, which createParagraphBullets
// removes again, so nested levels insert nesting tabs at each paragraph start
// (paragraphStarts; start alone when empty) before creating the bullets.
func bulletRequests(start, end int, listType string, nesting int, paragraphStarts []int, preset, tabID, segmentID string) ([]request, error) {
	p, err := presetFor(listType, preset)
	if err != nil {
		return nil, err
	}
	if nesting < 0 || nesting > 8 {
		return nil, mcp.UserErr("nesting level must be between 0 and 8")
	}
	var reqs []request
	if nesting > 0 {
		tabs := strings.Repeat("\t", nesting)
		starts := uniqueSorted(paragraphStarts)
		if len(starts) == 0 {
			starts = []int{start}
		}
		shiftStart, shiftEnd := 0, 0
		for i, ps := range starts {
			reqs = append(reqs, insertText(ps+i*nesting, tabs, tabID, segmentID))
			if ps < start {
				shiftStart += nesting
			}
			if ps < end {
				shiftEnd += nesting
			}
		}
		start, end = start+shiftStart, end+shiftEnd
	}
	reqs = append(reqs, request{"createParagraphBullets": map[string]any{"range": rangeOf(start, end, tabID, segmentID), "bulletPreset": p}})
	return reqs, nil
}

func deleteBullets(start, end int, tabID, segmentID string) request {
	return request{"deleteParagraphBullets": map[string]any{"range": rangeOf(start, end, tabID, segmentID)}}
}

func uniqueSorted(v []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, x := range v {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Colors

// rgbColor parses #RRGGBB (or #RGB) into a Docs RgbColor.
func rgbColor(name, v string) (map[string]any, error) {
	s := strings.TrimPrefix(strings.TrimSpace(v), "#")
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 {
		return nil, mcp.UserErr("%s must be a hex color like #1A73E8 (got %q)", name, v)
	}
	var c [3]float64
	for i := 0; i < 3; i++ {
		n, err := strconv.ParseUint(s[2*i:2*i+2], 16, 8)
		if err != nil {
			return nil, mcp.UserErr("%s must be a hex color like #1A73E8 (got %q)", name, v)
		}
		c[i] = float64(n) / 255
	}
	return map[string]any{"red": c[0], "green": c[1], "blue": c[2]}, nil
}

func optionalColor(name, v string) (map[string]any, error) {
	rgb, err := rgbColor(name, v)
	if err != nil {
		return nil, err
	}
	return map[string]any{"color": map[string]any{"rgbColor": rgb}}, nil
}

// ---------------------------------------------------------------------------
// Text style

// TextStyleArgs are the character formatting arguments shared by
// modify_doc_text and batch_update_doc's format_text.
type TextStyleArgs struct {
	Bold            *bool    `json:"bold"`
	Italic          *bool    `json:"italic"`
	Underline       *bool    `json:"underline"`
	Strikethrough   *bool    `json:"strikethrough"`
	FontSize        *float64 `json:"font_size"`
	FontFamily      *string  `json:"font_family"`
	FontWeight      *int     `json:"font_weight"`
	TextColor       *string  `json:"text_color"`
	BackgroundColor *string  `json:"background_color"`
	LinkURL         *string  `json:"link_url"`
	ClearLink       *bool    `json:"clear_link"`
	BaselineOffset  *string  `json:"baseline_offset"`
	SmallCaps       *bool    `json:"small_caps"`
}

func (a TextStyleArgs) set() bool {
	return a.Bold != nil || a.Italic != nil || a.Underline != nil || a.Strikethrough != nil || a.FontSize != nil ||
		a.FontFamily != nil || a.FontWeight != nil || a.TextColor != nil || a.BackgroundColor != nil ||
		a.LinkURL != nil || (a.ClearLink != nil && *a.ClearLink) || a.BaselineOffset != nil || a.SmallCaps != nil
}

// build returns the TextStyle and its field mask.
func (a TextStyleArgs) build() (map[string]any, []string, error) {
	st, fields := map[string]any{}, []string{}
	boolField := func(p *bool, name string) {
		if p != nil {
			st[name] = *p
			fields = append(fields, name)
		}
	}
	boolField(a.Bold, "bold")
	boolField(a.Italic, "italic")
	boolField(a.Underline, "underline")
	boolField(a.Strikethrough, "strikethrough")
	if a.FontSize != nil {
		if *a.FontSize < 1 || *a.FontSize > 400 {
			return nil, nil, mcp.UserErr("font_size must be between 1 and 400 points")
		}
		st["fontSize"] = dim(*a.FontSize)
		fields = append(fields, "fontSize")
	}
	if a.FontWeight != nil && a.FontFamily == nil {
		return nil, nil, mcp.UserErr("font_weight requires font_family")
	}
	if a.FontFamily != nil {
		if strings.TrimSpace(*a.FontFamily) == "" {
			return nil, nil, mcp.UserErr("font_family must not be empty")
		}
		ff := map[string]any{"fontFamily": *a.FontFamily}
		if a.FontWeight != nil {
			if *a.FontWeight < 100 || *a.FontWeight > 900 || *a.FontWeight%100 != 0 {
				return nil, nil, mcp.UserErr("font_weight must be a multiple of 100 between 100 and 900")
			}
			ff["weight"] = *a.FontWeight
		}
		st["weightedFontFamily"] = ff
		fields = append(fields, "weightedFontFamily")
	}
	for _, c := range []struct {
		v           *string
		name, field string
	}{{a.TextColor, "text_color", "foregroundColor"}, {a.BackgroundColor, "background_color", "backgroundColor"}} {
		if c.v == nil {
			continue
		}
		oc, err := optionalColor(c.name, *c.v)
		if err != nil {
			return nil, nil, err
		}
		st[c.field] = oc
		fields = append(fields, c.field)
	}
	clear := a.ClearLink != nil && *a.ClearLink
	if a.LinkURL != nil && clear {
		return nil, nil, mcp.UserErr("link_url and clear_link cannot be combined")
	}
	if a.LinkURL != nil {
		u := strings.TrimSpace(*a.LinkURL)
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "mailto:") && !strings.HasPrefix(u, "#") {
			return nil, nil, mcp.UserErr("link_url must start with https://, http://, mailto: or # (got %q)", u)
		}
		st["link"] = map[string]any{"url": u}
		fields = append(fields, "link")
	} else if clear {
		fields = append(fields, "link")
	}
	if a.BaselineOffset != nil {
		b := strings.ToUpper(strings.TrimSpace(*a.BaselineOffset))
		if !contains([]string{"NONE", "SUPERSCRIPT", "SUBSCRIPT"}, b) {
			return nil, nil, mcp.UserErr("baseline_offset must be NONE, SUPERSCRIPT or SUBSCRIPT")
		}
		st["baselineOffset"] = b
		fields = append(fields, "baselineOffset")
	}
	boolField(a.SmallCaps, "smallCaps")
	return st, fields, nil
}

// describe lists the formatting given, for tool output.
func (a TextStyleArgs) describe() []string {
	var out []string
	add := func(name string, v any) { out = append(out, fmt.Sprintf("%s=%v", name, v)) }
	if a.Bold != nil {
		add("bold", *a.Bold)
	}
	if a.Italic != nil {
		add("italic", *a.Italic)
	}
	if a.Underline != nil {
		add("underline", *a.Underline)
	}
	if a.Strikethrough != nil {
		add("strikethrough", *a.Strikethrough)
	}
	if a.FontSize != nil {
		add("font_size", *a.FontSize)
	}
	if a.FontFamily != nil {
		add("font_family", *a.FontFamily)
	}
	if a.FontWeight != nil {
		add("font_weight", *a.FontWeight)
	}
	if a.TextColor != nil {
		add("text_color", *a.TextColor)
	}
	if a.BackgroundColor != nil {
		add("background_color", *a.BackgroundColor)
	}
	if a.LinkURL != nil {
		add("link_url", *a.LinkURL)
	}
	if a.ClearLink != nil && *a.ClearLink {
		add("clear_link", true)
	}
	if a.BaselineOffset != nil {
		add("baseline_offset", *a.BaselineOffset)
	}
	if a.SmallCaps != nil {
		add("small_caps", *a.SmallCaps)
	}
	return out
}

// ---------------------------------------------------------------------------
// Paragraph style

var namedStyles = []string{"NORMAL_TEXT", "TITLE", "SUBTITLE", "HEADING_1", "HEADING_2", "HEADING_3", "HEADING_4", "HEADING_5", "HEADING_6"}

// ParagraphStyleArgs are the paragraph formatting arguments shared by
// update_paragraph_style and batch_update_doc.
type ParagraphStyleArgs struct {
	HeadingLevel        *int     `json:"heading_level"`
	NamedStyleType      string   `json:"named_style_type"`
	Alignment           string   `json:"alignment"`
	LineSpacing         *float64 `json:"line_spacing"`
	IndentFirstLine     *float64 `json:"indent_first_line"`
	IndentStart         *float64 `json:"indent_start"`
	IndentEnd           *float64 `json:"indent_end"`
	SpaceAbove          *float64 `json:"space_above"`
	SpaceBelow          *float64 `json:"space_below"`
	Direction           string   `json:"direction"`
	KeepLinesTogether   *bool    `json:"keep_lines_together"`
	KeepWithNext        *bool    `json:"keep_with_next"`
	AvoidWidowAndOrphan *bool    `json:"avoid_widow_and_orphan"`
	PageBreakBefore     *bool    `json:"page_break_before"`
	SpacingMode         string   `json:"spacing_mode"`
	ShadingColor        *string  `json:"shading_color"`
	BorderEdges         []string `json:"border_edges"`
	BorderColor         *string  `json:"border_color"`
	BorderWidth         *float64 `json:"border_width"`
	BorderPadding       *float64 `json:"border_padding"`
	BorderDash          string   `json:"border_dash"`
}

var borderFields = map[string]string{"top": "borderTop", "bottom": "borderBottom", "left": "borderLeft", "right": "borderRight", "between": "borderBetween"}

// build returns the ParagraphStyle and its field mask (empty when nothing is set).
func (a ParagraphStyleArgs) build() (map[string]any, []string, error) {
	st, fields := map[string]any{}, []string{}
	set := func(field string, v any) {
		st[field] = v
		fields = append(fields, field)
	}
	switch {
	case a.NamedStyleType != "":
		ns := strings.ToUpper(a.NamedStyleType)
		if !contains(namedStyles, ns) {
			return nil, nil, mcp.UserErr("named_style_type must be one of %s", strings.Join(namedStyles, ", "))
		}
		set("namedStyleType", ns)
	case a.HeadingLevel != nil:
		if *a.HeadingLevel < 0 || *a.HeadingLevel > 6 {
			return nil, nil, mcp.UserErr("heading_level must be between 0 (normal text) and 6")
		}
		if *a.HeadingLevel == 0 {
			set("namedStyleType", "NORMAL_TEXT")
		} else {
			set("namedStyleType", "HEADING_"+strconv.Itoa(*a.HeadingLevel))
		}
	}
	if a.Alignment != "" {
		al := strings.ToUpper(a.Alignment)
		switch al {
		case "LEFT":
			al = "START"
		case "RIGHT":
			al = "END"
		case "JUSTIFY":
			al = "JUSTIFIED"
		}
		if !contains([]string{"START", "CENTER", "END", "JUSTIFIED"}, al) {
			return nil, nil, mcp.UserErr("alignment must be START, CENTER, END or JUSTIFIED")
		}
		set("alignment", al)
	}
	if a.LineSpacing != nil {
		if *a.LineSpacing <= 0 || *a.LineSpacing > 10 {
			return nil, nil, mcp.UserErr("line_spacing is a multiplier (1 = single, 2 = double) greater than 0")
		}
		set("lineSpacing", *a.LineSpacing*100)
	}
	for _, d := range []struct {
		v     *float64
		field string
	}{{a.IndentFirstLine, "indentFirstLine"}, {a.IndentStart, "indentStart"}, {a.IndentEnd, "indentEnd"}, {a.SpaceAbove, "spaceAbove"}, {a.SpaceBelow, "spaceBelow"}} {
		if d.v != nil {
			set(d.field, dim(*d.v))
		}
	}
	if a.Direction != "" {
		d := strings.ToUpper(a.Direction)
		if !contains([]string{"LEFT_TO_RIGHT", "RIGHT_TO_LEFT"}, d) {
			return nil, nil, mcp.UserErr("direction must be LEFT_TO_RIGHT or RIGHT_TO_LEFT")
		}
		set("direction", d)
	}
	for _, b := range []struct {
		v     *bool
		field string
	}{{a.KeepLinesTogether, "keepLinesTogether"}, {a.KeepWithNext, "keepWithNext"}, {a.AvoidWidowAndOrphan, "avoidWidowAndOrphan"}, {a.PageBreakBefore, "pageBreakBefore"}} {
		if b.v != nil {
			set(b.field, *b.v)
		}
	}
	if a.SpacingMode != "" {
		m := strings.ToUpper(a.SpacingMode)
		if !contains([]string{"NEVER_COLLAPSE", "COLLAPSE_LISTS"}, m) {
			return nil, nil, mcp.UserErr("spacing_mode must be NEVER_COLLAPSE or COLLAPSE_LISTS")
		}
		set("spacingMode", m)
	}
	if a.ShadingColor != nil {
		c, err := optionalColor("shading_color", *a.ShadingColor)
		if err != nil {
			return nil, nil, err
		}
		set("shading", map[string]any{"backgroundColor": c})
	}
	if a.BorderColor != nil || a.BorderWidth != nil || a.BorderPadding != nil || a.BorderDash != "" || a.BorderEdges != nil {
		if a.BorderEdges != nil && len(a.BorderEdges) == 0 {
			return nil, nil, mcp.UserErr("border_edges must name at least one edge")
		}
		dash := strings.ToUpper(a.BorderDash)
		if dash == "" {
			dash = "SOLID"
		}
		if !contains([]string{"SOLID", "DOT", "DASH"}, dash) {
			return nil, nil, mcp.UserErr("border_dash must be SOLID, DOT or DASH")
		}
		color := "#000000"
		if a.BorderColor != nil {
			color = *a.BorderColor
		}
		oc, err := optionalColor("border_color", color)
		if err != nil {
			return nil, nil, err
		}
		width, padding := 1.0, 4.0
		if a.BorderWidth != nil {
			width = *a.BorderWidth
		}
		if a.BorderPadding != nil {
			padding = *a.BorderPadding
		}
		edges := a.BorderEdges
		if edges == nil {
			edges = []string{"top", "bottom", "left", "right"}
		}
		for _, e := range edges {
			f, ok := borderFields[strings.ToLower(strings.TrimSpace(e))]
			if !ok {
				return nil, nil, mcp.UserErr("border_edges entries must be top, bottom, left, right or between (got %q)", e)
			}
			set(f, map[string]any{"color": oc, "width": dim(width), "padding": dim(padding), "dashStyle": dash})
		}
	}
	return st, fields, nil
}

// bottomRule is the paragraph style of the horizontal-rule stand-in: an
// empty paragraph with a bottom border.
func bottomRule(start, end int, tabID, segmentID string) request {
	color, _ := optionalColor("border_color", "#9AA0A6")
	return updateParagraphStyle(start, end, map[string]any{
		"namedStyleType": "NORMAL_TEXT",
		"borderBottom":   map[string]any{"color": color, "width": dim(1), "padding": dim(1), "dashStyle": "SOLID"},
	}, []string{"namedStyleType", "borderBottom"}, tabID, segmentID)
}
