package docs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// operation is one friendly batch_update_doc operation (the shapes of the
// Python server's operation_schemas.py). Fields are shared between types.
type operation struct {
	Type      string `json:"type"`
	TabID     string `json:"tab_id"`
	SegmentID string `json:"segment_id"`

	// insertion point: exactly one of these
	Index          *int    `json:"index"`
	EndOfSegment   bool    `json:"end_of_segment"`
	AfterHeading   *string `json:"after_heading"`
	BeforeHeading  *string `json:"before_heading"`
	AnchorText     *string `json:"anchor_text"`
	AnchorPosition string  `json:"anchor_position"`

	StartIndex *int    `json:"start_index"`
	EndIndex   *int    `json:"end_index"`
	Text       *string `json:"text"`

	TextStyleArgs
	ParagraphStyleArgs

	Rows    int `json:"rows"`
	Columns int `json:"columns"`

	FindText    *string `json:"find_text"`
	ReplaceText *string `json:"replace_text"`
	MatchCase   bool    `json:"match_case"`

	ListType              string `json:"list_type"`
	NestingLevel          int    `json:"nesting_level"`
	ParagraphStartIndices []int  `json:"paragraph_start_indices"`
	BulletPreset          string `json:"bullet_preset"`

	SectionType string   `json:"section_type"`
	ImageURI    string   `json:"image_uri"`
	Width       *float64 `json:"width"`
	Height      *float64 `json:"height"`
	Email       string   `json:"email"`

	TableStartIndex       *int     `json:"table_start_index"`
	RowIndex              *int     `json:"row_index"`
	ColumnIndex           *int     `json:"column_index"`
	RowSpan               *int     `json:"row_span"`
	ColumnSpan            *int     `json:"column_span"`
	InsertBelow           *bool    `json:"insert_below"`
	InsertRight           *bool    `json:"insert_right"`
	ColumnIndices         []int    `json:"column_indices"`
	WidthType             string   `json:"width_type"`
	RowIndices            []int    `json:"row_indices"`
	MinRowHeight          *float64 `json:"min_row_height"`
	PinnedHeaderRowsCount *int     `json:"pinned_header_rows_count"`
	PaddingTop            *float64 `json:"padding_top"`
	PaddingBottom         *float64 `json:"padding_bottom"`
	PaddingLeft           *float64 `json:"padding_left"`
	PaddingRight          *float64 `json:"padding_right"`
	ContentAlignment      string   `json:"content_alignment"`

	Name           string `json:"name"`
	NamedRangeID   string `json:"named_range_id"`
	NamedRangeName string `json:"named_range_name"`

	Title       string `json:"title"`
	ParentTabID string `json:"parent_tab_id"`

	HeaderFooterType  string `json:"header_footer_type"`
	SectionBreakIndex *int   `json:"section_break_index"`

	MarginTop                *float64 `json:"margin_top"`
	MarginBottom             *float64 `json:"margin_bottom"`
	MarginLeft               *float64 `json:"margin_left"`
	MarginRight              *float64 `json:"margin_right"`
	MarginHeader             *float64 `json:"margin_header"`
	MarginFooter             *float64 `json:"margin_footer"`
	PageWidth                *float64 `json:"page_width"`
	PageHeight               *float64 `json:"page_height"`
	PageNumberStart          *int     `json:"page_number_start"`
	UseEvenPageHeaderFooter  *bool    `json:"use_even_page_header_footer"`
	UseFirstPageHeaderFooter *bool    `json:"use_first_page_header_footer"`
	FlipPageOrientation      *bool    `json:"flip_page_orientation"`
	DocumentMode             string   `json:"document_mode"`

	// Set when an anchored insertion resolved to the end of a paragraph not
	// followed by another paragraph (see needsParagraph).
	openParagraph, dropBullet bool
}

var opTypes = []string{
	"insert_text", "delete_text", "replace_text", "format_text", "update_paragraph_style", "create_bullet_list",
	"insert_table", "insert_page_break", "insert_section_break", "insert_image", "insert_person", "find_replace",
	"insert_table_row", "delete_table_row", "insert_table_column", "delete_table_column", "merge_table_cells",
	"unmerge_table_cells", "pin_table_header_rows", "update_table_cell_style", "update_table_column_properties",
	"update_table_row_style", "update_document_style", "create_named_range", "delete_named_range",
	"replace_named_range_content", "create_header_footer", "insert_doc_tab", "delete_doc_tab", "update_doc_tab",
}

var insertionTypes = map[string]bool{
	"insert_text": true, "insert_table": true, "insert_page_break": true, "insert_section_break": true,
	"insert_image": true, "insert_person": true,
}

// tabOps manage tabs: their tab_id names the tab to rename or delete, so a
// document URL's ?tab= is not their default.
var tabOps = map[string]bool{"insert_doc_tab": true, "delete_doc_tab": true, "update_doc_tab": true}

// segmentOps are the operations that can work in a header, footer or
// footnote (segment_id). The others only work in the body or on whole tabs,
// so a segment_id there is refused instead of silently ignored.
var segmentOps = map[string]bool{
	"insert_text": true, "delete_text": true, "replace_text": true, "format_text": true, "update_paragraph_style": true,
	"create_bullet_list": true, "insert_table": true, "insert_image": true, "insert_person": true, "create_named_range": true,
	"insert_table_row": true, "delete_table_row": true, "insert_table_column": true, "delete_table_column": true,
	"merge_table_cells": true, "unmerge_table_cells": true, "pin_table_header_rows": true, "update_table_cell_style": true,
	"update_table_column_properties": true, "update_table_row_style": true,
}

// opAliases maps alternative spellings to the canonical operation types.
var opAliases = map[string]string{"create_bullets": "create_bullet_list", "find_and_replace": "find_replace", "insert_list": "create_bullet_list"}

// decodeOperations parses the operations argument strictly, so a misspelled
// field is reported instead of silently ignored.
func decodeOperations(raw []byte) ([]operation, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, mcp.UserErr("operations must be a list of objects: %v", err)
	}
	ops := make([]operation, 0, len(items))
	for i, it := range items {
		var op operation
		dec := json.NewDecoder(bytes.NewReader(it))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&op); err != nil {
			return nil, mcp.UserErr("operation %d: %v", i+1, err)
		}
		if a, ok := opAliases[op.Type]; ok {
			op.Type = a
		}
		if !contains(opTypes, op.Type) {
			return nil, mcp.UserErr("operation %d: unknown type %q (supported: %s; anything else can be sent as a raw Docs API request in requests)", i+1, op.Type, strings.Join(opTypes, ", "))
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func (op *operation) anchored() bool {
	return op.AfterHeading != nil || op.BeforeHeading != nil || op.AnchorText != nil
}

func (op *operation) checkLocation() error {
	n := 0
	for _, b := range []bool{op.Index != nil, op.EndOfSegment, op.AfterHeading != nil, op.BeforeHeading != nil, op.AnchorText != nil} {
		if b {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("give exactly one of index, end_of_segment=true, after_heading, before_heading or anchor_text")
	}
	if op.Index != nil && *op.Index < 0 {
		return fmt.Errorf("index must not be negative")
	}
	return nil
}

// index returns the insertion index (0 in the body is the section break,
// so it becomes 1).
func (op *operation) index() int {
	if op.Index == nil {
		return 0
	}
	if *op.Index == 0 && op.SegmentID == "" {
		return 1
	}
	return *op.Index
}

func (op *operation) rangeArgs() (int, int, error) {
	if op.StartIndex == nil || op.EndIndex == nil {
		return 0, 0, fmt.Errorf("start_index and end_index are required")
	}
	s, e := *op.StartIndex, *op.EndIndex
	if s == 0 && op.SegmentID == "" {
		s = 1
	}
	if s < 0 || e <= s {
		return 0, 0, fmt.Errorf("end_index (%d) must be greater than start_index (%d)", e, s)
	}
	return s, e, nil
}

func needInt(name string, p *int) (int, error) {
	if p == nil {
		return 0, fmt.Errorf("%s is required", name)
	}
	if *p < 0 {
		return 0, fmt.Errorf("%s must not be negative", name)
	}
	return *p, nil
}

func (op *operation) cellLocation() (map[string]any, error) {
	ts, err := needInt("table_start_index", op.TableStartIndex)
	if err != nil {
		return nil, err
	}
	row, col := 0, 0
	if op.RowIndex != nil {
		row = *op.RowIndex
	}
	if op.ColumnIndex != nil {
		col = *op.ColumnIndex
	}
	return map[string]any{"tableStartLocation": tableStart(ts, op.TabID, op.SegmentID), "rowIndex": row, "columnIndex": col}, nil
}

func (op *operation) tableRange() (map[string]any, error) {
	loc, err := op.cellLocation()
	if err != nil {
		return nil, err
	}
	if op.RowIndex == nil || op.ColumnIndex == nil || op.RowSpan == nil || op.ColumnSpan == nil {
		return nil, fmt.Errorf("row_index, column_index, row_span and column_span are required")
	}
	return map[string]any{"tableCellLocation": loc, "rowSpan": *op.RowSpan, "columnSpan": *op.ColumnSpan}, nil
}

// build turns the operation into Docs API requests and a short description.
func (op *operation) build() ([]request, string, error) {
	reqs, desc, err := op.buildRequests()
	if err != nil || !op.openParagraph || !insertionTypes[op.Type] || op.Type == "insert_text" {
		return reqs, desc, err
	}
	return append(op.openRequests(), reqs...), desc, nil
}

func (op *operation) buildRequests() ([]request, string, error) {
	tab, seg := op.TabID, op.SegmentID
	if seg != "" && !segmentOps[op.Type] {
		switch op.Type {
		case "insert_page_break", "insert_section_break":
			return nil, "", fmt.Errorf("segment_id cannot be used: page and section breaks can only be inserted in the body")
		case "find_replace":
			return nil, "", fmt.Errorf("segment_id cannot be used: find_replace works on whole tabs (headers and footers included)")
		}
		return nil, "", fmt.Errorf("segment_id cannot be used with %s", op.Type)
	}
	if insertionTypes[op.Type] {
		if err := op.checkLocation(); err != nil {
			return nil, "", err
		}
		if op.StartIndex != nil || op.EndIndex != nil {
			return nil, "", fmt.Errorf("%s takes a location (index, end_of_segment, ...), not start_index/end_index; use replace_text to replace a range", op.Type)
		}
	}
	where := func() string {
		switch {
		case op.EndOfSegment:
			return "at end of " + nonEmpty(seg, "body")
		case op.openParagraph:
			return fmt.Sprintf("at %d (in a new paragraph)", op.index())
		}
		return fmt.Sprintf("at %d", op.index())
	}
	switch op.Type {
	case "insert_text":
		if op.Text == nil || cleanText(*op.Text) == "" {
			return nil, "", fmt.Errorf("text is required")
		}
		text := cleanText(*op.Text)
		if op.openParagraph {
			// The opened paragraph supplies the text's final newline.
			reqs := op.openRequests()
			if t := strings.TrimSuffix(text, "\n"); t != "" {
				i := op.index()
				reqs = append(reqs, insertText(i, t, tab, seg), updateTextStyle(i, i+u16(t), map[string]any{}, resetFields, tab, seg))
			}
			return reqs, "insert text " + where(), nil
		}
		r := request{"insertText": at(map[string]any{"text": text}, op.index(), op.EndOfSegment, tab, seg)}
		return []request{r}, "insert text " + where(), nil
	case "delete_text":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		return []request{deleteRange(s, e, tab, seg)}, fmt.Sprintf("delete %d-%d", s, e), nil
	case "replace_text":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		if op.Text == nil {
			return nil, "", fmt.Errorf("text is required")
		}
		reqs := []request{deleteRange(s, e, tab, seg)}
		if t := cleanText(*op.Text); t != "" {
			reqs = append(reqs, insertText(s, t, tab, seg))
		}
		return reqs, fmt.Sprintf("replace %d-%d", s, e), nil
	case "format_text":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		st, fields, err := op.TextStyleArgs.build()
		if err != nil {
			return nil, "", err
		}
		if len(fields) == 0 {
			return nil, "", fmt.Errorf("give at least one formatting field (bold, italic, font_size, text_color, link_url, ...)")
		}
		return []request{updateTextStyle(s, e, st, fields, tab, seg)}, fmt.Sprintf("format %d-%d (%s)", s, e, strings.Join(op.TextStyleArgs.describe(), ", ")), nil
	case "update_paragraph_style":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		st, fields, err := op.ParagraphStyleArgs.build()
		if err != nil {
			return nil, "", err
		}
		if len(fields) == 0 {
			return nil, "", fmt.Errorf("give at least one paragraph style field")
		}
		return []request{updateParagraphStyle(s, e, st, fields, tab, seg)}, fmt.Sprintf("paragraph style %d-%d (%s)", s, e, strings.Join(fields, ", ")), nil
	case "create_bullet_list":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		lt := strings.ToUpper(op.ListType)
		if lt == "NONE" {
			return []request{deleteBullets(s, e, tab, seg)}, fmt.Sprintf("remove bullets %d-%d", s, e), nil
		}
		reqs, err := bulletRequests(s, e, lt, op.NestingLevel, op.ParagraphStartIndices, op.BulletPreset, tab, seg)
		if err != nil {
			return nil, "", err
		}
		return reqs, fmt.Sprintf("%s list %d-%d", strings.ToLower(nonEmpty(lt, "UNORDERED")), s, e), nil
	case "insert_table":
		if op.Rows < 1 || op.Columns < 1 || op.Rows > maxTableRows || op.Columns > maxTableCols {
			return nil, "", fmt.Errorf("rows (1-%d) and columns (1-%d) are required", maxTableRows, maxTableCols)
		}
		return []request{insertTable(op.index(), op.EndOfSegment, op.Rows, op.Columns, tab, seg)}, fmt.Sprintf("insert %dx%d table %s", op.Rows, op.Columns, where()), nil
	case "insert_page_break":
		return []request{insertPageBreak(op.index(), op.EndOfSegment, tab)}, "insert page break " + where(), nil
	case "insert_section_break":
		st := strings.ToUpper(nonEmpty(op.SectionType, "NEXT_PAGE"))
		if st != "NEXT_PAGE" && st != "CONTINUOUS" {
			return nil, "", fmt.Errorf("section_type must be NEXT_PAGE or CONTINUOUS")
		}
		return []request{insertSectionBreak(op.index(), op.EndOfSegment, st, tab)}, "insert section break " + where(), nil
	case "insert_image":
		if !strings.HasPrefix(op.ImageURI, "https://") && !strings.HasPrefix(op.ImageURI, "http://") {
			return nil, "", fmt.Errorf("image_uri must be a public http(s) URL")
		}
		w, h := 0.0, 0.0
		if op.Width != nil {
			w = *op.Width
		}
		if op.Height != nil {
			h = *op.Height
		}
		return []request{insertImage(op.index(), op.EndOfSegment, op.ImageURI, w, h, tab, seg)}, "insert image " + where(), nil
	case "insert_person":
		if !strings.Contains(op.Email, "@") {
			return nil, "", fmt.Errorf("email is required")
		}
		r := request{"insertPerson": at(map[string]any{"personProperties": map[string]any{"email": op.Email}}, op.index(), op.EndOfSegment, tab, seg)}
		return []request{r}, "insert person chip " + where(), nil
	case "find_replace":
		if op.FindText == nil || *op.FindText == "" || op.ReplaceText == nil {
			return nil, "", fmt.Errorf("find_text and replace_text are required")
		}
		return []request{replaceAll(*op.FindText, *op.ReplaceText, op.MatchCase, tab)}, fmt.Sprintf("replace %q", *op.FindText), nil
	case "insert_table_row", "delete_table_row", "insert_table_column", "delete_table_column":
		loc, err := op.cellLocation()
		if err != nil {
			return nil, "", err
		}
		body := map[string]any{"tableCellLocation": loc}
		switch op.Type {
		case "insert_table_row":
			if op.RowIndex == nil {
				return nil, "", fmt.Errorf("row_index is required")
			}
			body["insertBelow"] = op.InsertBelow == nil || *op.InsertBelow
		case "delete_table_row":
			if op.RowIndex == nil {
				return nil, "", fmt.Errorf("row_index is required")
			}
		case "insert_table_column":
			if op.ColumnIndex == nil {
				return nil, "", fmt.Errorf("column_index is required")
			}
			body["insertRight"] = op.InsertRight == nil || *op.InsertRight
		case "delete_table_column":
			if op.ColumnIndex == nil {
				return nil, "", fmt.Errorf("column_index is required")
			}
		}
		return []request{{snakeToCamel(op.Type): body}}, strings.ReplaceAll(op.Type, "_", " "), nil
	case "merge_table_cells", "unmerge_table_cells":
		tr, err := op.tableRange()
		if err != nil {
			return nil, "", err
		}
		return []request{{snakeToCamel(op.Type): map[string]any{"tableRange": tr}}}, strings.ReplaceAll(op.Type, "_", " "), nil
	case "pin_table_header_rows":
		ts, err := needInt("table_start_index", op.TableStartIndex)
		if err != nil {
			return nil, "", err
		}
		n, err := needInt("pinned_header_rows_count", op.PinnedHeaderRowsCount)
		if err != nil {
			return nil, "", err
		}
		return []request{pinHeaderRows(ts, n, tab, seg)}, fmt.Sprintf("pin %d header rows", n), nil
	case "update_table_cell_style":
		return op.tableCellStyle()
	case "update_table_column_properties":
		ts, err := needInt("table_start_index", op.TableStartIndex)
		if err != nil {
			return nil, "", err
		}
		if len(op.ColumnIndices) == 0 {
			return nil, "", fmt.Errorf("column_indices is required")
		}
		props, fields := map[string]any{}, []string{}
		if op.Width != nil {
			props["width"], fields = dim(*op.Width), append(fields, "width")
		}
		if op.WidthType != "" {
			wt := strings.ToUpper(op.WidthType)
			if wt != "FIXED_WIDTH" && wt != "EVENLY_DISTRIBUTED" {
				return nil, "", fmt.Errorf("width_type must be FIXED_WIDTH or EVENLY_DISTRIBUTED")
			}
			props["widthType"], fields = wt, append(fields, "widthType")
		}
		if len(fields) == 0 {
			return nil, "", fmt.Errorf("give width and/or width_type")
		}
		return []request{{"updateTableColumnProperties": map[string]any{"tableStartLocation": tableStart(ts, tab, seg), "columnIndices": op.ColumnIndices,
			"tableColumnProperties": props, "fields": strings.Join(fields, ",")}}}, "update table columns", nil
	case "update_table_row_style":
		ts, err := needInt("table_start_index", op.TableStartIndex)
		if err != nil {
			return nil, "", err
		}
		if len(op.RowIndices) == 0 || op.MinRowHeight == nil {
			return nil, "", fmt.Errorf("row_indices and min_row_height are required")
		}
		return []request{{"updateTableRowStyle": map[string]any{"tableStartLocation": tableStart(ts, tab, seg), "rowIndices": op.RowIndices,
			"tableRowStyle": map[string]any{"minRowHeight": dim(*op.MinRowHeight)}, "fields": "minRowHeight"}}}, "update table rows", nil
	case "update_document_style":
		return op.documentStyle()
	case "create_named_range":
		s, e, err := op.rangeArgs()
		if err != nil {
			return nil, "", err
		}
		if op.Name == "" {
			return nil, "", fmt.Errorf("name is required")
		}
		return []request{{"createNamedRange": map[string]any{"name": op.Name, "range": rangeOf(s, e, tab, seg)}}}, "create named range " + op.Name, nil
	case "delete_named_range", "replace_named_range_content":
		if (op.NamedRangeID == "") == (op.NamedRangeName == "") {
			return nil, "", fmt.Errorf("give exactly one of named_range_id or named_range_name")
		}
		body := map[string]any{}
		if op.TabID != "" {
			body["tabsCriteria"] = map[string]any{"tabIds": []string{op.TabID}}
		}
		if op.Type == "delete_named_range" {
			if op.NamedRangeID != "" {
				body["namedRangeId"] = op.NamedRangeID
			} else {
				body["name"] = op.NamedRangeName
			}
			return []request{{"deleteNamedRange": body}}, "delete named range", nil
		}
		if op.Text == nil {
			return nil, "", fmt.Errorf("text is required")
		}
		body["text"] = cleanText(*op.Text)
		if op.NamedRangeID != "" {
			body["namedRangeId"] = op.NamedRangeID
		} else {
			body["namedRangeName"] = op.NamedRangeName
		}
		return []request{{"replaceNamedRangeContent": body}}, "replace named range content", nil
	case "create_header_footer":
		kind := strings.ToLower(op.SectionType)
		if kind != "header" && kind != "footer" {
			return nil, "", fmt.Errorf("section_type must be header or footer")
		}
		body := map[string]any{"type": "DEFAULT"}
		switch {
		case op.SectionBreakIndex != nil:
			body["sectionBreakLocation"] = location(*op.SectionBreakIndex, tab, "")
		case tab != "":
			// The location carries the tab: index 0 is the tab's first section
			// break, whose header is the tab's default one.
			body["sectionBreakLocation"] = location(0, tab, "")
		}
		return []request{{"create" + strings.ToUpper(kind[:1]) + kind[1:]: body}}, "create " + kind, nil
	case "insert_doc_tab":
		if op.Title == "" {
			return nil, "", fmt.Errorf("title is required")
		}
		props := map[string]any{"title": op.Title}
		if op.Index != nil {
			props["index"] = *op.Index
		}
		if op.ParentTabID != "" {
			props["parentTabId"] = op.ParentTabID
		}
		return []request{{"addDocumentTab": map[string]any{"tabProperties": props}}}, "add tab " + op.Title, nil
	case "delete_doc_tab":
		if op.TabID == "" {
			return nil, "", fmt.Errorf("tab_id is required")
		}
		return []request{{"deleteTab": map[string]any{"tabId": op.TabID}}}, "delete tab " + op.TabID, nil
	case "update_doc_tab":
		if op.TabID == "" || op.Title == "" {
			return nil, "", fmt.Errorf("tab_id and title are required")
		}
		return []request{{"updateDocumentTabProperties": map[string]any{"tabProperties": map[string]any{"tabId": op.TabID, "title": op.Title}, "fields": "title"}}}, "rename tab " + op.TabID, nil
	}
	return nil, "", fmt.Errorf("unsupported type %q", op.Type)
}

func (op *operation) tableCellStyle() ([]request, string, error) {
	ts, err := needInt("table_start_index", op.TableStartIndex)
	if err != nil {
		return nil, "", err
	}
	st, fields := map[string]any{}, []string{}
	if op.BorderColor != nil || op.BorderWidth != nil || op.BorderEdges != nil {
		color := "#000000"
		if op.BorderColor != nil {
			color = *op.BorderColor
		}
		oc, err := optionalColor("border_color", color)
		if err != nil {
			return nil, "", err
		}
		width := 1.0
		if op.BorderWidth != nil {
			width = *op.BorderWidth
		}
		edges := op.BorderEdges
		if edges == nil {
			edges = []string{"top", "bottom", "left", "right"}
		}
		for _, e := range edges {
			f, ok := borderFields[strings.ToLower(e)]
			if !ok || f == "borderBetween" {
				return nil, "", fmt.Errorf("border_edges entries must be top, bottom, left or right")
			}
			st[f], fields = map[string]any{"color": oc, "width": dim(width), "dashStyle": "SOLID"}, append(fields, f)
		}
	}
	if op.BackgroundColor != nil {
		oc, err := optionalColor("background_color", *op.BackgroundColor)
		if err != nil {
			return nil, "", err
		}
		st["backgroundColor"], fields = oc, append(fields, "backgroundColor")
	}
	for _, p := range []struct {
		v     *float64
		field string
	}{{op.PaddingTop, "paddingTop"}, {op.PaddingBottom, "paddingBottom"}, {op.PaddingLeft, "paddingLeft"}, {op.PaddingRight, "paddingRight"}} {
		if p.v != nil {
			st[p.field], fields = dim(*p.v), append(fields, p.field)
		}
	}
	if op.ContentAlignment != "" {
		ca := strings.ToUpper(op.ContentAlignment)
		if ca != "TOP" && ca != "MIDDLE" && ca != "BOTTOM" {
			return nil, "", fmt.Errorf("content_alignment must be TOP, MIDDLE or BOTTOM")
		}
		st["contentAlignment"], fields = ca, append(fields, "contentAlignment")
	}
	if len(fields) == 0 {
		return nil, "", fmt.Errorf("give at least one cell style field (background_color, border_color, padding_*, content_alignment)")
	}
	body := map[string]any{"tableCellStyle": st, "fields": strings.Join(fields, ",")}
	if op.RowIndex != nil || op.ColumnIndex != nil || op.RowSpan != nil || op.ColumnSpan != nil {
		if op.RowIndex == nil || op.ColumnIndex == nil {
			return nil, "", fmt.Errorf("row_index and column_index are required to style part of a table")
		}
		rs, cs := 1, 1
		if op.RowSpan != nil {
			rs = *op.RowSpan
		}
		if op.ColumnSpan != nil {
			cs = *op.ColumnSpan
		}
		body["tableRange"] = map[string]any{"tableCellLocation": map[string]any{"tableStartLocation": tableStart(ts, op.TabID, op.SegmentID),
			"rowIndex": *op.RowIndex, "columnIndex": *op.ColumnIndex}, "rowSpan": rs, "columnSpan": cs}
	} else {
		body["tableStartLocation"] = tableStart(ts, op.TabID, op.SegmentID)
	}
	return []request{{"updateTableCellStyle": body}}, "table cell style", nil
}

func (op *operation) documentStyle() ([]request, string, error) {
	st, fields := map[string]any{}, []string{}
	if op.BackgroundColor != nil {
		oc, err := optionalColor("background_color", *op.BackgroundColor)
		if err != nil {
			return nil, "", err
		}
		st["background"], fields = map[string]any{"color": oc}, append(fields, "background")
	}
	for _, m := range []struct {
		v     *float64
		field string
	}{{op.MarginTop, "marginTop"}, {op.MarginBottom, "marginBottom"}, {op.MarginLeft, "marginLeft"}, {op.MarginRight, "marginRight"}, {op.MarginHeader, "marginHeader"}, {op.MarginFooter, "marginFooter"}} {
		if m.v != nil {
			st[m.field], fields = dim(*m.v), append(fields, m.field)
		}
	}
	if op.PageWidth != nil || op.PageHeight != nil {
		size := map[string]any{}
		if op.PageWidth != nil {
			size["width"] = dim(*op.PageWidth)
		}
		if op.PageHeight != nil {
			size["height"] = dim(*op.PageHeight)
		}
		st["pageSize"], fields = size, append(fields, "pageSize")
	}
	if op.PageNumberStart != nil {
		st["pageNumberStart"], fields = *op.PageNumberStart, append(fields, "pageNumberStart")
	}
	for _, b := range []struct {
		v     *bool
		field string
	}{{op.UseEvenPageHeaderFooter, "useEvenPageHeaderFooter"}, {op.UseFirstPageHeaderFooter, "useFirstPageHeaderFooter"}, {op.FlipPageOrientation, "flipPageOrientation"}} {
		if b.v != nil {
			st[b.field], fields = *b.v, append(fields, b.field)
		}
	}
	if op.DocumentMode != "" {
		m := strings.ToUpper(op.DocumentMode)
		if m != "PAGES" && m != "PAGELESS" {
			return nil, "", fmt.Errorf("document_mode must be PAGES or PAGELESS")
		}
		st["documentFormat"], fields = map[string]any{"documentMode": m}, append(fields, "documentFormat")
	}
	if len(fields) == 0 {
		return nil, "", fmt.Errorf("give at least one document style field (margins, page size, background_color, ...)")
	}
	body := map[string]any{"documentStyle": st, "fields": strings.Join(fields, ",")}
	if op.TabID != "" {
		body["tabId"] = op.TabID
	}
	return []request{{"updateDocumentStyle": body}}, "document style (" + strings.Join(fields, ", ") + ")", nil
}

func snakeToCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

func nonEmpty(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// ---------------------------------------------------------------------------
// Semantic anchors

func isHeadingStyle(ns string) bool {
	return strings.HasPrefix(ns, "HEADING_") || ns == "TITLE" || ns == "SUBTITLE"
}

// resolveAnchor turns after_heading / before_heading / anchor_text into an
// index in content (the text is matched exactly once, per paragraph).
func resolveAnchor(content []Element, op *operation) (int, error) {
	var matches []int
	var kind, needle string
	switch {
	case op.AfterHeading != nil || op.BeforeHeading != nil:
		after := op.AfterHeading != nil
		kind, needle = "before_heading", ""
		if after {
			kind, needle = "after_heading", *op.AfterHeading
		} else {
			needle = *op.BeforeHeading
		}
		want := strings.ToLower(strings.TrimSpace(needle))
		for _, e := range content {
			if e.Paragraph == nil || !isHeadingStyle(e.Paragraph.ParagraphStyle.NamedStyleType) {
				continue
			}
			if strings.ToLower(strings.TrimSpace(paragraphAligned(e.Paragraph))) == want {
				if after {
					matches = append(matches, e.EndIndex)
				} else {
					matches = append(matches, e.StartIndex)
				}
			}
		}
	case op.AnchorText != nil:
		kind, needle = "anchor_text", *op.AnchorText
		if needle == "" {
			return 0, fmt.Errorf("anchor_text must not be empty")
		}
		pos := op.AnchorPosition
		if pos == "" {
			pos = "after"
		}
		if pos != "after" && pos != "before" {
			return 0, fmt.Errorf("anchor_position must be before or after")
		}
		for _, e := range content {
			if e.Paragraph == nil {
				continue
			}
			text := paragraphAligned(e.Paragraph)
			for off := 0; ; {
				k := strings.Index(text[off:], needle)
				if k < 0 {
					break
				}
				idx := e.StartIndex + u16(text[:off+k])
				if pos == "after" {
					idx += u16(needle)
				}
				matches = append(matches, idx)
				off += k + 1
			}
		}
	}
	switch len(matches) {
	case 0:
		return 0, fmt.Errorf("%s %q was not found in the document", kind, needle)
	case 1:
		return matches[0], nil
	}
	s := make([]string, len(matches))
	for i, m := range matches {
		s[i] = fmt.Sprint(m)
	}
	return 0, fmt.Errorf("%s %q matches %d places (indices %s); use a longer anchor or an index", kind, needle, len(matches), strings.Join(s, ", "))
}

// needsParagraph reports whether index is the end of a top-level paragraph
// that is not followed by another paragraph (the end of the segment, or a
// table, section break or table of contents follows). Nothing can be
// inserted there ("Text must be inserted inside the bounds of an existing
// Paragraph"; not at a table's start index), so the insertion opens a new
// paragraph at index-1 first (see openRequests). dropBullet reports whether
// that paragraph is a list item, whose list the new paragraph would join.
func needsParagraph(content []Element, index int) (open, dropBullet bool) {
	for i, e := range content {
		if e.Paragraph == nil || e.EndIndex != index {
			continue
		}
		if i+1 < len(content) && content[i+1].Paragraph != nil {
			return false, false
		}
		return true, e.Paragraph.Bullet != nil
	}
	return false, false
}

// openRequests open an empty normal-text paragraph at op.index() by
// inserting a newline before the newline that ends the previous paragraph.
// The new paragraph copies that paragraph's style (a heading), so its named
// style is reset, and it leaves that paragraph's list.
func (op *operation) openRequests() []request {
	i, tab, seg := op.index(), op.TabID, op.SegmentID
	reqs := []request{insertText(i-1, "\n", tab, seg), updateParagraphStyle(i, i+1, normalStyle(), []string{"namedStyleType"}, tab, seg)}
	if op.dropBullet {
		reqs = append(reqs, deleteBullets(i, i+1, tab, seg))
	}
	return reqs
}

// orderAnchored sorts resolved anchored insertions from the highest index to
// the lowest so earlier inserts do not shift later targets; for equal
// indices the caller's order is kept in the final text.
func orderAnchored(ops []operation) {
	idx := make([]int, len(ops))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		ia, ib := *ops[idx[a]].Index, *ops[idx[b]].Index
		if ia != ib {
			return ia > ib
		}
		return idx[a] > idx[b]
	})
	sorted := make([]operation, len(ops))
	for i, j := range idx {
		sorted[i] = ops[j]
	}
	copy(ops, sorted)
}
