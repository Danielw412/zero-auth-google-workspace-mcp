package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// ---------------------------------------------------------------------------
// format_sheet_range

type formatArgs struct {
	SpreadsheetID       string        `json:"spreadsheet_id"`
	RangeName           string        `json:"range_name"`
	BackgroundColor     string        `json:"background_color"`
	TextColor           string        `json:"text_color"`
	NumberFormatType    string        `json:"number_format_type"`
	NumberFormatPattern string        `json:"number_format_pattern"`
	WrapStrategy        string        `json:"wrap_strategy"`
	HorizontalAlignment string        `json:"horizontal_alignment"`
	VerticalAlignment   string        `json:"vertical_alignment"`
	Bold                *bool         `json:"bold"`
	Italic              *bool         `json:"italic"`
	FontSize            *int          `json:"font_size"`
	MergeCells          *bool         `json:"merge_cells"`
	MergeType           string        `json:"merge_type"`
	Borders             string        `json:"borders"`
	BorderStyle         string        `json:"border_style"`
	BorderColor         string        `json:"border_color"`
	DropdownValues      ws.StringList `json:"dropdown_values"`
	DropdownStrict      *bool         `json:"dropdown_strict"`
	ClearDropdown       bool          `json:"clear_dropdown"`
}

// enumArg upper-cases v and checks it against allowed ("" stays "").
func enumArg(name, v string, allowed ...string) (string, error) {
	v = strings.ToUpper(strings.TrimSpace(v))
	if v == "" {
		return "", nil
	}
	return v, ws.OneOf(name, v, allowed...)
}

var borderSides = map[string][]string{
	"all":             {"top", "bottom", "left", "right", "innerHorizontal", "innerVertical"},
	"outer":           {"top", "bottom", "left", "right"},
	"inner":           {"innerHorizontal", "innerVertical"},
	"top":             {"top"},
	"bottom":          {"bottom"},
	"left":            {"left"},
	"right":           {"right"},
	"innerhorizontal": {"innerHorizontal"},
	"innervertical":   {"innerVertical"},
}

// bordersRequest builds an updateBorders request (range added later).
func bordersRequest(borders, style, color string) (map[string]any, string, error) {
	var tokens []string
	for _, t := range strings.Split(borders, ",") {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			tokens = append(tokens, t)
		}
	}
	if len(tokens) == 0 {
		return nil, "", mcp.UserErr("borders must name at least one side")
	}
	req := map[string]any{}
	if len(tokens) == 1 && tokens[0] == "none" {
		if style != "" || color != "" {
			return nil, "", mcp.UserErr("borders=none removes borders; leave out border_style and border_color")
		}
		for _, side := range borderSides["all"] {
			req[side] = map[string]any{"style": "NONE"}
		}
		return req, "borders removed", nil
	}
	st, err := enumArg("border_style", style, "SOLID", "SOLID_MEDIUM", "SOLID_THICK", "DASHED", "DOTTED", "DOUBLE")
	if err != nil {
		return nil, "", err
	}
	if st == "" {
		st = "SOLID"
	}
	col := map[string]any{"red": 0.0, "green": 0.0, "blue": 0.0}
	if color != "" {
		if col, err = parseHexColor("border_color", color); err != nil {
			return nil, "", err
		}
	}
	for _, t := range tokens {
		sides, ok := borderSides[strings.NewReplacer("_", "", "-", "").Replace(t)]
		if !ok {
			return nil, "", mcp.UserErr("unknown border side %q: use none alone, or any of all, outer, inner, top, bottom, left, right, inner_horizontal, inner_vertical", t)
		}
		for _, side := range sides {
			// colorStyle, not the deprecated color it overrides.
			req[side] = map[string]any{"style": st, "colorStyle": map[string]any{"rgbColor": col}}
		}
	}
	summary := st + " borders (" + strings.Join(tokens, ", ") + ")"
	if color != "" {
		summary += " in " + color
	}
	return req, summary, nil
}

func (s *Service) formatSheetRange(ctx context.Context, a formatArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if err := ws.Need("range_name", a.RangeName); err != nil {
		return nil, err
	}
	cellFormat := map[string]any{}
	textFormat := map[string]any{}
	var fields, applied []string
	// Colors go in the *ColorStyle fields: they take precedence over the
	// deprecated backgroundColor/foregroundColor, so writing only those would
	// leave a color set in the UI (stored as a style) visible.
	if a.BackgroundColor != "" {
		c, err := parseHexColor("background_color", a.BackgroundColor)
		if err != nil {
			return nil, err
		}
		cellFormat["backgroundColorStyle"] = map[string]any{"rgbColor": c}
		fields = append(fields, "userEnteredFormat.backgroundColorStyle")
		applied = append(applied, "background "+a.BackgroundColor)
	}
	if a.TextColor != "" {
		c, err := parseHexColor("text_color", a.TextColor)
		if err != nil {
			return nil, err
		}
		textFormat["foregroundColorStyle"] = map[string]any{"rgbColor": c}
		fields = append(fields, "userEnteredFormat.textFormat.foregroundColorStyle")
		applied = append(applied, "text color "+a.TextColor)
	}
	if a.Bold != nil {
		textFormat["bold"] = *a.Bold
		fields = append(fields, "userEnteredFormat.textFormat.bold")
		applied = append(applied, map[bool]string{true: "bold", false: "not bold"}[*a.Bold])
	}
	if a.Italic != nil {
		textFormat["italic"] = *a.Italic
		fields = append(fields, "userEnteredFormat.textFormat.italic")
		applied = append(applied, map[bool]string{true: "italic", false: "not italic"}[*a.Italic])
	}
	if a.FontSize != nil {
		if *a.FontSize < 1 || *a.FontSize > 400 {
			return nil, mcp.UserErr("font_size must be between 1 and 400")
		}
		textFormat["fontSize"] = *a.FontSize
		fields = append(fields, "userEnteredFormat.textFormat.fontSize")
		applied = append(applied, fmt.Sprintf("font size %d", *a.FontSize))
	}
	if len(textFormat) > 0 {
		cellFormat["textFormat"] = textFormat
	}
	nf, err := enumArg("number_format_type", a.NumberFormatType, "NUMBER", "CURRENCY", "PERCENT", "SCIENTIFIC", "DATE", "TIME", "DATE_TIME", "TEXT")
	if err != nil {
		return nil, err
	}
	if nf == "" && a.NumberFormatPattern != "" {
		return nil, mcp.UserErr("number_format_pattern needs number_format_type (e.g. NUMBER, DATE, CURRENCY)")
	}
	if nf != "" {
		f := map[string]any{"type": nf}
		desc := "number format " + nf
		if a.NumberFormatPattern != "" {
			f["pattern"] = a.NumberFormatPattern
			desc += " (" + a.NumberFormatPattern + ")"
		}
		cellFormat["numberFormat"] = f
		fields = append(fields, "userEnteredFormat.numberFormat")
		applied = append(applied, desc)
	}
	for _, o := range []struct {
		name, value, key string
		allowed          []string
	}{
		{"wrap_strategy", a.WrapStrategy, "wrapStrategy", []string{"WRAP", "CLIP", "OVERFLOW_CELL"}},
		{"horizontal_alignment", a.HorizontalAlignment, "horizontalAlignment", []string{"LEFT", "CENTER", "RIGHT"}},
		{"vertical_alignment", a.VerticalAlignment, "verticalAlignment", []string{"TOP", "MIDDLE", "BOTTOM"}},
	} {
		v, err := enumArg(o.name, o.value, o.allowed...)
		if err != nil {
			return nil, err
		}
		if v != "" {
			cellFormat[o.key] = v
			fields = append(fields, "userEnteredFormat."+o.key)
			applied = append(applied, strings.ReplaceAll(o.name, "_", " ")+" "+v)
		}
	}

	mergeType, err := enumArg("merge_type", a.MergeType, "MERGE_ALL", "MERGE_COLUMNS", "MERGE_ROWS")
	if err != nil {
		return nil, err
	}
	if mergeType != "" && a.MergeCells != nil && !*a.MergeCells {
		return nil, mcp.UserErr("merge_type cannot be combined with merge_cells=false (unmerge)")
	}
	if mergeType == "" && a.MergeCells != nil && *a.MergeCells {
		mergeType = "MERGE_ALL"
	}
	unmerge := a.MergeCells != nil && !*a.MergeCells

	var borderReq map[string]any
	if a.Borders == "" && (a.BorderStyle != "" || a.BorderColor != "") {
		return nil, mcp.UserErr("border_style and border_color need borders to say which sides to draw")
	}
	if a.Borders != "" {
		var sum string
		if borderReq, sum, err = bordersRequest(a.Borders, a.BorderStyle, a.BorderColor); err != nil {
			return nil, err
		}
		applied = append(applied, sum)
	}

	var validation map[string]any
	if a.DropdownStrict != nil && a.DropdownValues == nil {
		return nil, mcp.UserErr("dropdown_strict needs dropdown_values")
	}
	if a.ClearDropdown {
		if a.DropdownValues != nil {
			return nil, mcp.UserErr("give either dropdown_values or clear_dropdown, not both")
		}
		validation = map[string]any{}
		applied = append(applied, "data validation removed")
	} else if a.DropdownValues != nil {
		var vals []any
		var names []string
		for _, v := range a.DropdownValues {
			if v = strings.TrimSpace(v); v != "" {
				vals = append(vals, map[string]any{"userEnteredValue": v})
				names = append(names, v)
			}
		}
		if len(vals) == 0 {
			return nil, mcp.UserErr("dropdown_values must contain at least one value")
		}
		strict := a.DropdownStrict == nil || *a.DropdownStrict
		validation = map[string]any{"rule": map[string]any{
			"condition": map[string]any{"type": "ONE_OF_LIST", "values": vals}, "strict": strict, "showCustomUi": true,
		}}
		desc := "dropdown [" + strings.Join(names, ", ") + "]"
		if !strict {
			desc += " (warning only)"
		}
		applied = append(applied, desc)
	}
	if len(fields) == 0 && mergeType == "" && !unmerge && borderReq == nil && validation == nil {
		return nil, mcp.UserErr("give at least one formatting option (background_color, text_color, number_format_type, wrap_strategy, " +
			"horizontal_alignment, vertical_alignment, bold, italic, font_size, merge_cells, merge_type, borders, dropdown_values or clear_dropdown)")
	}

	ss, err := s.get(ctx, id, resolveFields)
	if err != nil {
		return nil, err
	}
	g, _, err := ss.resolve("range_name", a.RangeName)
	if err != nil {
		return nil, err
	}
	var requests []any
	if len(fields) > 0 {
		requests = append(requests, map[string]any{"repeatCell": map[string]any{
			"range": g, "cell": map[string]any{"userEnteredFormat": cellFormat}, "fields": strings.Join(fields, ","),
		}})
	}
	switch {
	case mergeType != "":
		rows, rok := g.rows()
		cols, cok := g.cols()
		group := map[string]bool{
			"MERGE_ALL":     (!rok || rows > 1) || (!cok || cols > 1),
			"MERGE_COLUMNS": !rok || rows > 1,
			"MERGE_ROWS":    !cok || cols > 1,
		}[mergeType]
		if !group {
			return nil, mcp.UserErr("cannot apply %s to %s: each merged group must span at least 2 cells", mergeType, a.RangeName)
		}
		requests = append(requests, map[string]any{"mergeCells": map[string]any{"range": g, "mergeType": mergeType}})
		applied = append(applied, "merged cells ("+mergeType+")")
	case unmerge:
		requests = append(requests, map[string]any{"unmergeCells": map[string]any{"range": g}})
		applied = append(applied, "unmerged cells")
	}
	if borderReq != nil {
		borderReq["range"] = g
		requests = append(requests, map[string]any{"updateBorders": borderReq})
	}
	if validation != nil {
		validation["range"] = g
		requests = append(requests, map[string]any{"setDataValidation": validation})
	}
	if _, err := s.batchUpdate(ctx, id, requests); err != nil {
		return nil, err
	}
	return map[string]any{"formatted": true, "spreadsheet_id": id, "range": g.a1(ss.titles()), "applied": applied}, nil
}

// ---------------------------------------------------------------------------
// Conditional formatting

type condValue struct {
	UserEnteredValue string `json:"userEnteredValue,omitempty"`
	RelativeDate     string `json:"relativeDate,omitempty"`
}

type condition struct {
	Type   string      `json:"type"`
	Values []condValue `json:"values,omitempty"`
}

// describeCondition renders a condition as `NUMBER_GREATER "100"`.
func describeCondition(c condition) string {
	t := c.Type
	if t == "" {
		t = "UNKNOWN"
	}
	var vals []string
	for _, v := range c.Values {
		if v.RelativeDate != "" {
			vals = append(vals, v.RelativeDate)
		} else {
			vals = append(vals, strconv.Quote(v.UserEnteredValue))
		}
	}
	if len(vals) > 0 {
		t += " " + strings.Join(vals, ", ")
	}
	return t
}

type booleanRule struct {
	Condition condition      `json:"condition"`
	Format    map[string]any `json:"format,omitempty"`
}

type cfRule struct {
	Ranges       []gridRange    `json:"ranges"`
	BooleanRule  *booleanRule   `json:"booleanRule,omitempty"`
	GradientRule map[string]any `json:"gradientRule,omitempty"`
}

func formatSummary(f map[string]any) string {
	var parts []string
	if c := hexColor(f["backgroundColorStyle"]); c != "" {
		parts = append(parts, "background "+c)
	} else if c := hexColor(f["backgroundColor"]); c != "" {
		parts = append(parts, "background "+c)
	}
	if tf, ok := f["textFormat"].(map[string]any); ok {
		if c := hexColor(tf["foregroundColorStyle"]); c != "" {
			parts = append(parts, "text "+c)
		} else if c := hexColor(tf["foregroundColor"]); c != "" {
			parts = append(parts, "text "+c)
		}
		for _, k := range []string{"bold", "italic", "strikethrough", "underline"} {
			if b, _ := tf[k].(bool); b {
				parts = append(parts, k)
			}
		}
	}
	if len(parts) == 0 {
		return "no format"
	}
	return strings.Join(parts, ", ")
}

// summary describes a rule: `[0] NUMBER_GREATER "100" -> background #FF0000 on Sheet1!A2:A50`.
func (r cfRule) summary(i int, titles map[int]string) string {
	var ranges []string
	for _, g := range r.Ranges {
		ranges = append(ranges, g.a1(titles))
	}
	on := strings.Join(ranges, ", ")
	if on == "" {
		on = "(no range)"
	}
	switch {
	case r.BooleanRule != nil:
		return fmt.Sprintf("[%d] %s -> %s on %s", i, describeCondition(r.BooleanRule.Condition), formatSummary(r.BooleanRule.Format), on)
	case r.GradientRule != nil:
		var pts []string
		for _, name := range []string{"minpoint", "midpoint", "maxpoint"} {
			p, ok := r.GradientRule[name].(map[string]any)
			if !ok {
				continue
			}
			d, _ := p["type"].(string)
			if v, _ := p["value"].(string); v != "" {
				d += ":" + v
			}
			c := hexColor(p["colorStyle"])
			if c == "" {
				c = hexColor(p["color"])
			}
			if c != "" {
				d += " " + c
			}
			pts = append(pts, strings.TrimSpace(d))
		}
		return fmt.Sprintf("[%d] color scale %s on %s", i, strings.Join(pts, " | "), on)
	}
	return fmt.Sprintf("[%d] (unknown rule) on %s", i, on)
}

func ruleSummaries(rules []cfRule, titles map[int]string) []string {
	out := make([]string, 0, len(rules))
	for i, r := range rules {
		out = append(out, r.summary(i, titles))
	}
	return out
}

var conditionTypes = []string{"NUMBER_GREATER", "NUMBER_GREATER_THAN_EQ", "NUMBER_LESS", "NUMBER_LESS_THAN_EQ", "NUMBER_EQ",
	"NUMBER_NOT_EQ", "NUMBER_BETWEEN", "NUMBER_NOT_BETWEEN", "TEXT_CONTAINS", "TEXT_NOT_CONTAINS", "TEXT_STARTS_WITH",
	"TEXT_ENDS_WITH", "TEXT_EQ", "DATE_EQ", "DATE_BEFORE", "DATE_AFTER", "DATE_ON_OR_BEFORE", "DATE_ON_OR_AFTER",
	"DATE_BETWEEN", "DATE_NOT_BETWEEN", "BLANK", "NOT_BLANK", "CUSTOM_FORMULA"}

var relativeDates = map[string]bool{"PAST_YEAR": true, "PAST_MONTH": true, "PAST_WEEK": true, "YESTERDAY": true, "TODAY": true, "TOMORROW": true}

// wantValues is how many values a condition type takes.
func wantValues(t string) int {
	switch {
	case t == "BLANK" || t == "NOT_BLANK":
		return 0
	case strings.HasSuffix(t, "_BETWEEN"):
		return 2
	}
	return 1
}

// parseConditionValues accepts a list, a single value, or a JSON-encoded list.
func parseConditionValues(raw json.RawMessage) ([]string, bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, mcp.UserErr("invalid condition_values: %v", err)
	}
	if s, ok := v.(string); ok && strings.HasPrefix(strings.TrimSpace(s), "[") {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		var inner []any
		if d.Decode(&inner) == nil {
			v = inner
		}
	}
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	out := make([]string, 0, len(list))
	for i, x := range list {
		switch t := x.(type) {
		case string:
			out = append(out, t)
		case json.Number:
			out = append(out, t.String())
		case bool:
			out = append(out, strconv.FormatBool(t))
		default:
			return nil, false, mcp.UserErr("condition_values[%d] must be a string or number", i)
		}
	}
	return out, true, nil
}

func isRelativeDate(v string) bool { return relativeDates[strings.ToUpper(strings.TrimSpace(v))] }

// conditionValues maps condition_values to ConditionValues; relative dates
// become relativeDate only where conditional formatting accepts them.
func conditionValues(condType string, vals []string) []condValue {
	out := make([]condValue, 0, len(vals))
	for _, v := range vals {
		if relativeDateTypes[condType] && isRelativeDate(v) {
			out = append(out, condValue{RelativeDate: strings.ToUpper(strings.TrimSpace(v))})
		} else {
			out = append(out, condValue{UserEnteredValue: v})
		}
	}
	return out
}

// valueTexts turns ConditionValues back into condition_values text.
func valueTexts(vals []condValue) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if v.RelativeDate != "" {
			out = append(out, v.RelativeDate)
		} else {
			out = append(out, v.UserEnteredValue)
		}
	}
	return out
}

// In conditional formatting the Sheets API takes relative dates (TODAY, ...)
// only for DATE_BEFORE and DATE_AFTER, and supports DATE_ON_OR_BEFORE,
// DATE_ON_OR_AFTER, DATE_BETWEEN and DATE_NOT_BETWEEN only in data
// validation. Those conditions (and DATE_EQ with a relative date) are written
// as an equivalent CUSTOM_FORMULA.
var relativeDateTypes = map[string]bool{"DATE_BEFORE": true, "DATE_AFTER": true}

// dateExpr is a condition value as a formula giving a date (day number).
func dateExpr(v string) (string, error) {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "TODAY":
		return "TODAY()", nil
	case "YESTERDAY":
		return "TODAY()-1", nil
	case "TOMORROW":
		return "TODAY()+1", nil
	case "PAST_WEEK": // RelativeDate: "one week before today"
		return "TODAY()-7", nil
	case "PAST_MONTH":
		return "EDATE(TODAY(),-1)", nil
	case "PAST_YEAR":
		return "EDATE(TODAY(),-12)", nil
	}
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return "", mcp.UserErr("condition_values: a date condition needs a date, not empty text")
	case strings.HasPrefix(v, "="):
		return "INT(" + v[1:] + ")", nil
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil { // a date serial number
		return v, nil
	}
	return `DATEVALUE("` + strings.ReplaceAll(v, `"`, `""`) + `")`, nil
}

// buildCondition makes the BooleanCondition for condition_type t with values
// vals, checking the number of values. anchor is the first cell of the rule's
// first range, which a CUSTOM_FORMULA is relative to; note explains a
// translation to CUSTOM_FORMULA ("" when none was needed).
func buildCondition(t string, vals []string, anchor string) (cond condition, note string, err error) {
	if want := wantValues(t); len(vals) != want {
		return condition{}, "", mcp.UserErr("condition_type %s takes %d value(s) in condition_values, got %d", t, want, len(vals))
	}
	relative := false
	for _, v := range vals {
		relative = relative || isRelativeDate(v)
	}
	switch {
	case !strings.HasPrefix(t, "DATE_"), relativeDateTypes[t], t == "DATE_EQ" && !relative:
		return condition{Type: t, Values: conditionValues(t, vals)}, "", nil
	}
	exprs := make([]string, len(vals))
	for i, v := range vals {
		if exprs[i], err = dateExpr(v); err != nil {
			return condition{}, "", err
		}
	}
	c := "INT(" + anchor + ")"
	var test string
	switch t {
	case "DATE_EQ":
		test = c + "=" + exprs[0]
	case "DATE_ON_OR_BEFORE":
		test = c + "<=" + exprs[0]
	case "DATE_ON_OR_AFTER":
		test = c + ">=" + exprs[0]
	case "DATE_BETWEEN":
		lo, hi := "MIN("+exprs[0]+","+exprs[1]+")", "MAX("+exprs[0]+","+exprs[1]+")"
		test = c + ">=" + lo + "," + c + "<=" + hi
	case "DATE_NOT_BETWEEN":
		lo, hi := "MIN("+exprs[0]+","+exprs[1]+")", "MAX("+exprs[0]+","+exprs[1]+")"
		test = "OR(" + c + "<" + lo + "," + c + ">" + hi + ")"
	default:
		return condition{}, "", mcp.UserErr("condition_type %s is not supported in conditional formatting", t)
	}
	formula := "=AND(ISNUMBER(" + anchor + ")," + test + ")"
	why := t + " is supported only in data validation"
	if t == "DATE_EQ" {
		why = "DATE_EQ does not take relative dates like " + strings.ToUpper(strings.TrimSpace(vals[0]))
	}
	note = fmt.Sprintf("In conditional formatting %s, so the rule was written as the equivalent CUSTOM_FORMULA %s (%s is the first cell of the range).", why, formula, anchor)
	return condition{Type: "CUSTOM_FORMULA", Values: []condValue{{UserEnteredValue: formula}}}, note, nil
}

// anchorCell is the first cell of a rule's first range ("B2").
func anchorCell(ranges []gridRange) string {
	if len(ranges) == 0 {
		return "A1"
	}
	sc, sr, _, _ := ranges[0].bounds()
	return cellA1("", max(sr, 0), max(sc, 0))
}

// parseGradient turns 2 or 3 points into a gradientRule.
func parseGradient(arg ws.JSONArg) (map[string]any, int, error) {
	var pts []map[string]any
	if err := arg.Decode(&pts); err != nil {
		return nil, 0, mcp.UserErr(`gradient_points must be a list of points like [{"type":"MIN","color":"#FFFFFF"},{"type":"MAX","color":"#FF0000"}]`)
	}
	if len(pts) < 2 || len(pts) > 3 {
		return nil, 0, mcp.UserErr("give 2 or 3 gradient_points (min and max, or min, mid and max)")
	}
	names := []string{"minpoint", "maxpoint"}
	if len(pts) == 3 {
		names = []string{"minpoint", "midpoint", "maxpoint"}
	}
	rule := map[string]any{}
	for i, p := range pts {
		t, _ := p["type"].(string)
		t = strings.ToUpper(strings.TrimSpace(t))
		if err := ws.OneOf(fmt.Sprintf("gradient_points[%d].type", i), t, "MIN", "MAX", "NUMBER", "PERCENT", "PERCENTILE"); err != nil {
			return nil, 0, err
		}
		point := map[string]any{"type": t}
		var c map[string]any
		switch cv := p["color"].(type) {
		case string:
			var err error
			if c, err = parseHexColor(fmt.Sprintf("gradient_points[%d].color", i), cv); err != nil {
				return nil, 0, err
			}
		case map[string]any:
			c = cv
		default:
			return nil, 0, mcp.UserErr("gradient_points[%d].color is required (#RRGGBB)", i)
		}
		point["color"] = c
		switch v := p["value"].(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				point["value"] = v
			}
		case float64:
			point["value"] = strconv.FormatFloat(v, 'f', -1, 64)
		case nil:
		default:
			return nil, 0, mcp.UserErr("gradient_points[%d].value must be a number or text", i)
		}
		if t != "MIN" && t != "MAX" && point["value"] == nil {
			return nil, 0, mcp.UserErr("gradient_points[%d] of type %s needs a value", i, t)
		}
		rule[names[i]] = point
	}
	return rule, len(pts), nil
}

type cfArgs struct {
	SpreadsheetID   string          `json:"spreadsheet_id"`
	Action          string          `json:"action"`
	RangeName       string          `json:"range_name"`
	ConditionType   string          `json:"condition_type"`
	ConditionValues json.RawMessage `json:"condition_values"`
	BackgroundColor *string         `json:"background_color"`
	TextColor       *string         `json:"text_color"`
	GradientPoints  ws.JSONArg      `json:"gradient_points"`
	RuleIndex       *int            `json:"rule_index"`
	SheetName       string          `json:"sheet_name"`
}

const cfFields = "sheets(properties(sheetId,title,index,hidden),conditionalFormats),namedRanges(namedRangeId,name,range)"

func (s *Service) manageConditionalFormatting(ctx context.Context, a cfArgs) (any, error) {
	id, err := checkSpreadsheetID("spreadsheet_id", a.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if err := ws.OneOf("action", action, "list", "add", "update", "delete"); err != nil {
		return nil, err
	}
	if a.RuleIndex != nil && *a.RuleIndex < 0 {
		return nil, mcp.UserErr("rule_index must not be negative")
	}
	if (action == "update" || action == "delete") && a.RuleIndex == nil {
		return nil, mcp.UserErr("rule_index is required for %s (see action=list)", action)
	}
	if action == "add" && strings.TrimSpace(a.RangeName) == "" {
		return nil, mcp.UserErr("range_name is required for add")
	}
	condType, err := enumArg("condition_type", a.ConditionType, conditionTypes...)
	if err != nil {
		return nil, err
	}
	vals, hasVals, err := parseConditionValues(a.ConditionValues)
	if err != nil {
		return nil, err
	}
	var gradient map[string]any
	nPoints := 0
	if !a.GradientPoints.Empty() {
		if gradient, nPoints, err = parseGradient(a.GradientPoints); err != nil {
			return nil, err
		}
		if condType != "" || hasVals || a.BackgroundColor != nil || a.TextColor != nil {
			return nil, mcp.UserErr("gradient_points makes a color scale: leave out condition_type, condition_values, background_color and text_color")
		}
	}
	if action == "add" && gradient == nil {
		if condType == "" {
			return nil, mcp.UserErr("add needs condition_type (or gradient_points for a color scale)")
		}
		if (a.BackgroundColor == nil || *a.BackgroundColor == "") && (a.TextColor == nil || *a.TextColor == "") {
			return nil, mcp.UserErr("add needs background_color and/or text_color for the matching cells")
		}
	}
	if hasVals || (action == "add" && condType != "") {
		t := condType
		if want := wantValues(t); t != "" && len(vals) != want {
			return nil, mcp.UserErr("condition_type %s takes %d value(s) in condition_values, got %d", t, want, len(vals))
		}
	}
	format := map[string]any{}
	if err := applyColors(format, a.BackgroundColor, a.TextColor); err != nil {
		return nil, err
	}

	ss, err := s.get(ctx, id, cfFields)
	if err != nil {
		return nil, err
	}
	titles := ss.titles()
	var sh *sheet
	var target gridRange
	hasRange := strings.TrimSpace(a.RangeName) != ""
	if hasRange {
		if target, sh, err = ss.resolve("range_name", a.RangeName); err != nil {
			return nil, err
		}
	} else if action == "list" && strings.TrimSpace(a.SheetName) == "" {
		var tabs []map[string]any
		for _, t := range ss.Sheets {
			tabs = append(tabs, map[string]any{"sheet": t.Properties.Title, "sheet_id": t.Properties.SheetID,
				"rules": ruleSummaries(t.ConditionalFormats, titles)})
		}
		return map[string]any{"spreadsheet_id": id, "sheets": tabs}, nil
	} else if sh, err = ss.findSheet(a.SheetName); err != nil {
		return nil, err
	}
	rules := sh.ConditionalFormats
	sheetID := sh.Properties.SheetID
	out := map[string]any{"spreadsheet_id": id, "sheet": sh.Properties.Title, "sheet_id": sheetID}
	if action == "list" {
		out["rules"] = ruleSummaries(rules, titles)
		return out, nil
	}
	idx := len(rules)
	if a.RuleIndex != nil {
		idx = *a.RuleIndex
	}
	limit := len(rules)
	if action != "add" {
		limit--
	}
	if idx > limit {
		return nil, mcp.UserErr("rule_index %d is out of range: sheet %q has %d rule(s)", idx, sh.Properties.Title, len(rules))
	}

	var req map[string]any
	next := append([]cfRule(nil), rules...)
	switch action {
	case "add":
		rule := cfRule{Ranges: []gridRange{target}}
		if gradient != nil {
			rule.GradientRule = gradient
		} else {
			cond, note, err := buildCondition(condType, vals, anchorCell(rule.Ranges))
			if err != nil {
				return nil, err
			}
			if note != "" {
				out["note"] = note
			}
			rule.BooleanRule = &booleanRule{Condition: cond, Format: format}
		}
		req = map[string]any{"addConditionalFormatRule": map[string]any{"rule": rule, "index": idx}}
		next = append(next[:idx], append([]cfRule{rule}, next[idx:]...)...)
		out["added"] = true
	case "update":
		old := rules[idx]
		rule := cfRule{Ranges: old.Ranges}
		if hasRange {
			rule.Ranges = []gridRange{target}
		}
		if len(rule.Ranges) == 0 {
			rule.Ranges = []gridRange{{SheetID: sheetID}}
		}
		switch {
		case gradient != nil:
			rule.GradientRule = gradient
		case old.GradientRule != nil:
			if condType != "" || hasVals || a.BackgroundColor != nil || a.TextColor != nil {
				return nil, mcp.UserErr("rule %d is a color scale: give gradient_points to change it", idx)
			}
			rule.GradientRule = old.GradientRule
		default:
			br := booleanRule{}
			if old.BooleanRule != nil {
				br = *old.BooleanRule
			}
			f := map[string]any{}
			for k, v := range br.Format {
				f[k] = v
			}
			if err := applyColors(f, a.BackgroundColor, a.TextColor); err != nil {
				return nil, err
			}
			if len(f) == 0 {
				return nil, mcp.UserErr("the rule would have no format left: keep background_color or text_color")
			}
			cond := br.Condition
			newType := cond.Type
			if condType != "" {
				newType = condType
			}
			if newType == "" {
				return nil, mcp.UserErr("condition_type is required")
			}
			if hasVals || condType != "" {
				// Rebuild and check the merged condition: kept values must suit
				// the new type (count, relative dates).
				texts := vals
				if !hasVals {
					texts = nil
					if want := wantValues(newType); want > 0 {
						texts = valueTexts(cond.Values)
						if len(texts) != want {
							return nil, mcp.UserErr("rule %d has %d value(s) but condition_type %s takes %d: give condition_values", idx, len(texts), newType, want)
						}
						for _, v := range cond.Values {
							if v.RelativeDate != "" && !strings.HasPrefix(newType, "DATE_") {
								return nil, mcp.UserErr("rule %d's value %s is a relative date, which %s does not take: give condition_values", idx, v.RelativeDate, newType)
							}
						}
					}
				}
				var note string
				var err error
				if cond, note, err = buildCondition(newType, texts, anchorCell(rule.Ranges)); err != nil {
					return nil, err
				}
				if note != "" {
					out["note"] = note
				}
			}
			rule.BooleanRule = &booleanRule{Condition: cond, Format: f}
		}
		req = map[string]any{"updateConditionalFormatRule": map[string]any{"index": idx, "sheetId": sheetID, "rule": rule}}
		next[idx] = rule
		out["updated"] = true
	case "delete":
		req = map[string]any{"deleteConditionalFormatRule": map[string]any{"index": idx, "sheetId": sheetID}}
		next = append(next[:idx], next[idx+1:]...)
		out["deleted"] = true
	}
	if _, err := s.batchUpdate(ctx, id, []any{req}); err != nil {
		return nil, err
	}
	out["rule_index"] = idx
	if nPoints > 0 {
		out["gradient_points"] = nPoints
	}
	out["rules"] = ruleSummaries(next, titles)
	return out, nil
}

// applyColors sets (or with "" removes) the background and text colors of a
// conditional format.
func applyColors(f map[string]any, bg, text *string) error {
	if bg != nil {
		delete(f, "backgroundColorStyle")
		if *bg == "" {
			delete(f, "backgroundColor")
		} else {
			c, err := parseHexColor("background_color", *bg)
			if err != nil {
				return err
			}
			f["backgroundColor"] = c
		}
	}
	if text != nil {
		tf := map[string]any{}
		if old, ok := f["textFormat"].(map[string]any); ok {
			for k, v := range old {
				tf[k] = v
			}
		}
		delete(tf, "foregroundColorStyle")
		if *text == "" {
			delete(tf, "foregroundColor")
		} else {
			c, err := parseHexColor("text_color", *text)
			if err != nil {
				return err
			}
			tf["foregroundColor"] = c
		}
		if len(tf) > 0 {
			f["textFormat"] = tf
		} else {
			delete(f, "textFormat")
		}
	}
	return nil
}
