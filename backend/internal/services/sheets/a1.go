package sheets

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

// A1 notation: "Sheet1!A1:C10", "'My Sheet'!B:D", "'It''s'!2:5", "A1",
// "A5:C" (open-ended rows), "$A$1:$B$2" (anchors are ignored).
//
// Indexes below are zero-based; End* bounds are inclusive and -1 means the
// bound was not given (open).

// maxColumnLetters limits column references to Sheets' largest column (ZZZ),
// so a sheet called "Sheet1" or "Data2024" is never read as a cell.
const maxColumnLetters = 3

// colIndex converts column letters (A, z, AA) to a zero-based index.
func colIndex(letters string) (int, bool) {
	if letters == "" || len(letters) > maxColumnLetters {
		return 0, false
	}
	n := 0
	for _, c := range letters {
		switch {
		case c >= 'A' && c <= 'Z':
			n = n*26 + int(c-'A') + 1
		case c >= 'a' && c <= 'z':
			n = n*26 + int(c-'a') + 1
		default:
			return 0, false
		}
	}
	return n - 1, true
}

// colName converts a zero-based column index to letters (0 -> A, 26 -> AA).
func colName(i int) string {
	if i < 0 {
		return ""
	}
	var b []byte
	for i++; i > 0; i = (i - 1) / 26 {
		b = append([]byte{byte('A' + (i-1)%26)}, b...)
	}
	return string(b)
}

// a1Range is a parsed A1 reference.
type a1Range struct {
	Sheet    string // unquoted sheet title ("" when none was given)
	HasSheet bool
	Ref      string // the part after "!" ("" for a whole sheet)

	StartCol, StartRow, EndCol, EndRow int
}

// wholeSheet reports a reference to a whole sheet ('My Sheet').
func (r a1Range) wholeSheet() bool {
	return r.StartCol < 0 && r.StartRow < 0 && r.EndCol < 0 && r.EndRow < 0
}

// singleCell reports a one-cell reference.
func (r a1Range) singleCell() bool {
	return r.StartCol >= 0 && r.StartRow >= 0 && r.StartCol == r.EndCol && r.StartRow == r.EndRow
}

// splitSheet separates the sheet name from the cell reference. A quoted
// name may contain anything (a doubled quote stands for a quote); an unquoted
// one ends at the first "!".
func splitSheet(s string) (sheet string, hasSheet bool, ref string, err error) {
	if strings.HasPrefix(s, "'") {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] != '\'' {
				b.WriteByte(s[i])
				continue
			}
			if i+1 < len(s) && s[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			rest := s[i+1:]
			switch {
			case rest == "":
				return b.String(), true, "", nil
			case strings.HasPrefix(rest, "!"):
				return b.String(), true, strings.TrimSpace(rest[1:]), nil
			}
			return "", false, "", mcp.UserErr("invalid range %q: text after the quoted sheet name must start with \"!\"", s)
		}
		return "", false, "", mcp.UserErr("invalid range %q: the sheet name's opening quote is never closed", s)
	}
	if i := strings.Index(s, "!"); i >= 0 {
		return strings.TrimSpace(s[:i]), true, strings.TrimSpace(s[i+1:]), nil
	}
	return "", false, s, nil
}

// parsePart parses "B2", "$B$2", "B" or "2" into a column and row (-1 when absent).
func parsePart(p string) (col, row int, ok bool) {
	p = strings.ReplaceAll(strings.TrimSpace(p), "$", "")
	i := 0
	for i < len(p) && ((p[i] >= 'A' && p[i] <= 'Z') || (p[i] >= 'a' && p[i] <= 'z')) {
		i++
	}
	letters, digits := p[:i], p[i:]
	col, row = -1, -1
	if letters != "" {
		c, ok := colIndex(letters)
		if !ok {
			return 0, 0, false
		}
		col = c
	}
	if digits != "" {
		n, err := strconv.Atoi(digits)
		if err != nil || n < 1 || n > 10_000_000 {
			return 0, 0, false
		}
		row = n - 1
	}
	return col, row, col >= 0 || row >= 0
}

// parseCells parses the part after "!": "A1", "A1:B2", "A:C", "2:5", "A2:C",
// "A2:5". ok is false when ref is not A1 notation (it may be a named range or
// a sheet name).
func parseCells(ref string) (sc, sr, ec, er int, ok bool) {
	parts := strings.Split(ref, ":")
	switch len(parts) {
	case 1:
		c, r, ok := parsePart(parts[0])
		if !ok || c < 0 || r < 0 { // a lone "A" or "5" is not a range
			return 0, 0, 0, 0, false
		}
		return c, r, c, r, true
	case 2:
		sc, sr, ok1 := parsePart(parts[0])
		ec, er, ok2 := parsePart(parts[1])
		if !ok1 || !ok2 {
			return 0, 0, 0, 0, false
		}
		switch {
		case sc >= 0 && sr >= 0: // A1:B2, A1:B (rows open), A1:5 (columns open)
		case sc >= 0 && sr < 0: // A:C
			if er >= 0 {
				return 0, 0, 0, 0, false
			}
		case sc < 0 && sr >= 0: // 2:5
			if ec >= 0 {
				return 0, 0, 0, 0, false
			}
		}
		if sc >= 0 && ec >= 0 && ec < sc {
			sc, ec = ec, sc
		}
		if sr >= 0 && er >= 0 && er < sr {
			sr, er = er, sr
		}
		return sc, sr, ec, er, true
	}
	return 0, 0, 0, 0, false
}

// parseA1 parses an A1 range. Without a sheet name the range refers to the
// first visible sheet. An error means the text is not A1 notation (callers
// may still try it as a sheet or named range name).
func parseA1(s string) (a1Range, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return a1Range{}, mcp.UserErr("range is empty (use A1 notation like Sheet1!A1:C10)")
	}
	sheet, hasSheet, ref, err := splitSheet(s)
	if err != nil {
		return a1Range{}, err
	}
	r := a1Range{Sheet: sheet, HasSheet: hasSheet, Ref: ref, StartCol: -1, StartRow: -1, EndCol: -1, EndRow: -1}
	if hasSheet && sheet == "" {
		return a1Range{}, mcp.UserErr("invalid range %q: empty sheet name", s)
	}
	if ref == "" {
		if !hasSheet {
			return a1Range{}, mcp.UserErr("range is empty")
		}
		return r, nil
	}
	sc, sr, ec, er, ok := parseCells(ref)
	if !ok {
		return a1Range{}, mcp.UserErr("%q is not A1 notation (examples: A1, A1:C10, A:C, 2:5, 'My Sheet'!B2:D)", s)
	}
	r.StartCol, r.StartRow, r.EndCol, r.EndRow = sc, sr, ec, er
	return r, nil
}

var (
	plainSheetRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	r1c1Re       = regexp.MustCompile(`^[Rr][0-9]*[Cc][0-9]*$`)
)

// quoteSheet quotes a sheet title for A1 notation when needed (spaces, quotes,
// names that look like cells such as Q1); simple names like Sheet1 stay bare.
// Quotes inside the title are doubled.
func quoteSheet(title string) string {
	if plainSheetRe.MatchString(title) && !r1c1Re.MatchString(title) {
		if _, _, _, _, isCell := parseCells(title); !isCell {
			return title
		}
	}
	return "'" + strings.ReplaceAll(title, "'", "''") + "'"
}

// sheetOnly is the A1 reference to a whole tab. It is always quoted: Google
// reads a bare name as a named range when one has that name, and only
// 'Archive' (quoted) always means the tab. With a cell part ("Archive!A1") a
// name is unambiguous, so quoteSheet is enough there.
func sheetOnly(title string) string {
	return "'" + strings.ReplaceAll(title, "'", "''") + "'"
}

// cellA1 formats one cell ("B2"), with the sheet when title is not empty.
func cellA1(title string, row, col int) string {
	ref := colName(col) + strconv.Itoa(row+1)
	if title != "" {
		return quoteSheet(title) + "!" + ref
	}
	return ref
}

// boundsA1 formats zero-based inclusive bounds (-1 = open) as an A1 reference
// without the sheet ("B2:D9", "A:C", "3:7", "B2:D").
func boundsA1(sc, sr, ec, er int) string {
	if sc < 0 && sr < 0 && ec < 0 && er < 0 {
		return ""
	}
	hasCols, hasRows := sc >= 0 || ec >= 0, sr >= 0 || er >= 0
	if hasCols && sc < 0 {
		sc = 0
	}
	if hasRows && sr < 0 {
		sr = 0
	}
	switch {
	case !hasCols: // whole rows
		if er < 0 { // rows open at the end: from that row to the last column
			return "A" + strconv.Itoa(sr+1) + ":" + colName(18277)
		}
		return strconv.Itoa(sr+1) + ":" + strconv.Itoa(er+1)
	case !hasRows: // whole columns
		if ec < 0 {
			return colName(sc) + "1:" + colName(18277)
		}
		return colName(sc) + ":" + colName(ec)
	}
	start := colName(sc) + strconv.Itoa(sr+1)
	end := ""
	if ec >= 0 {
		end += colName(ec)
	}
	if er >= 0 {
		end += strconv.Itoa(er + 1)
	}
	switch {
	case end == "":
		return start + ":" + colName(18277)
	case end == start:
		return start
	}
	return start + ":" + end
}

// gridRange is a Sheets API GridRange (end indexes exclusive, nil = open).
type gridRange struct {
	SheetID          int  `json:"sheetId"`
	StartRowIndex    *int `json:"startRowIndex,omitempty"`
	EndRowIndex      *int `json:"endRowIndex,omitempty"`
	StartColumnIndex *int `json:"startColumnIndex,omitempty"`
	EndColumnIndex   *int `json:"endColumnIndex,omitempty"`
}

func intp(v int) *int { return &v }

// grid converts parsed bounds to a GridRange on a sheet.
func (r a1Range) grid(sheetID int) gridRange {
	g := gridRange{SheetID: sheetID}
	hasCols, hasRows := r.StartCol >= 0 || r.EndCol >= 0, r.StartRow >= 0 || r.EndRow >= 0
	if hasCols {
		g.StartColumnIndex = intp(max(r.StartCol, 0))
		if r.EndCol >= 0 {
			g.EndColumnIndex = intp(r.EndCol + 1)
		}
	}
	if hasRows {
		g.StartRowIndex = intp(max(r.StartRow, 0))
		if r.EndRow >= 0 {
			g.EndRowIndex = intp(r.EndRow + 1)
		}
	}
	return g
}

// bounds returns the GridRange as zero-based inclusive bounds (-1 = open).
func (g gridRange) bounds() (sc, sr, ec, er int) {
	sc, sr, ec, er = -1, -1, -1, -1
	if g.StartColumnIndex != nil {
		sc = *g.StartColumnIndex
	}
	if g.StartRowIndex != nil {
		sr = *g.StartRowIndex
	}
	if g.EndColumnIndex != nil {
		ec = *g.EndColumnIndex - 1
	}
	if g.EndRowIndex != nil {
		er = *g.EndRowIndex - 1
	}
	return
}

// a1 formats the GridRange with its sheet title ("'My Sheet'!B2:D9"; just the
// quoted title for a whole sheet, quoted even when simple so it never reads
// as a named range).
func (g gridRange) a1(titles map[int]string) string {
	title, ok := titles[g.SheetID]
	if !ok {
		title = fmt.Sprintf("Sheet ID %d", g.SheetID)
	}
	ref := boundsA1(g.bounds())
	if ref == "" {
		return sheetOnly(title)
	}
	return quoteSheet(title) + "!" + ref
}

// rows and cols return the size of a bounded dimension (ok false when open).
func (g gridRange) rows() (int, bool) {
	if g.EndRowIndex == nil {
		return 0, false
	}
	start := 0
	if g.StartRowIndex != nil {
		start = *g.StartRowIndex
	}
	return *g.EndRowIndex - start, true
}

func (g gridRange) cols() (int, bool) {
	if g.EndColumnIndex == nil {
		return 0, false
	}
	start := 0
	if g.StartColumnIndex != nil {
		start = *g.StartColumnIndex
	}
	return *g.EndColumnIndex - start, true
}

// clampRows rewrites a range so it covers at most maxRows rows, closing
// open-ended ranges (A:C, 'My Sheet', A2:C). Bare names (a sheet or a named
// range) and ranges that already fit are returned unchanged.
func clampRows(rangeName string, maxRows int) (string, bool) {
	r, err := parseA1(rangeName)
	if err != nil {
		return rangeName, false
	}
	prefix := ""
	if r.HasSheet {
		prefix = quoteSheet(r.Sheet) + "!"
	}
	if r.wholeSheet() {
		return prefix + "1:" + strconv.Itoa(maxRows), true
	}
	start := max(r.StartRow, 0)
	last := start + maxRows - 1
	if r.StartRow >= 0 && r.EndRow >= 0 && r.EndRow <= last {
		return rangeName, false
	}
	sc, ec := r.StartCol, r.EndCol
	if sc < 0 && ec < 0 {
		return prefix + strconv.Itoa(start+1) + ":" + strconv.Itoa(last+1), true
	}
	return prefix + boundsA1(max(sc, 0), start, ec, last), true
}

// isBareName reports a range_name that is a plain name (a named range or a
// tab), not A1 notation, a quoted tab or a sheet-qualified range.
func isBareName(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "!") || strings.HasPrefix(s, "'") {
		return false
	}
	_, err := parseA1(s)
	return err != nil
}

// startOf returns the zero-based first cell of an A1 range as the API
// reports it ("Sheet1!B2:D9" -> 1,1; "Sheet1!3:5" -> row 2, column 0) and the
// sheet title, ok false when unknown.
func startOf(rangeName string) (title string, row, col int, ok bool) {
	r, err := parseA1(rangeName)
	if err != nil || r.wholeSheet() {
		if err == nil {
			return r.Sheet, 0, 0, true
		}
		return "", 0, 0, false
	}
	return r.Sheet, max(r.StartRow, 0), max(r.StartCol, 0), true
}

// tightRange is the A1 range exactly covering rows x cols values starting at
// the start of rangeName ("" when unknown).
func tightRange(rangeName string, rows, cols int) string {
	title, row, col, ok := startOf(rangeName)
	if !ok || rows <= 0 || cols <= 0 {
		return ""
	}
	ref := boundsA1(col, row, col+cols-1, row+rows-1)
	if title != "" {
		return quoteSheet(title) + "!" + ref
	}
	return ref
}

// cellCount is the number of cells in a bounded A1 range (ok false when open
// or not A1).
func cellCount(rangeName string) (int, bool) {
	r, err := parseA1(rangeName)
	if err != nil || r.StartCol < 0 || r.StartRow < 0 || r.EndCol < 0 || r.EndRow < 0 {
		return 0, false
	}
	return (r.EndCol - r.StartCol + 1) * (r.EndRow - r.StartRow + 1), true
}
