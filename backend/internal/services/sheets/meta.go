package sheets

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// Spreadsheet resources (only the fields the tools ask for).

type sheetProps struct {
	SheetID        int    `json:"sheetId"`
	Title          string `json:"title"`
	Index          int    `json:"index"`
	SheetType      string `json:"sheetType"`
	Hidden         bool   `json:"hidden"`
	RightToLeft    bool   `json:"rightToLeft"`
	GridProperties struct {
		RowCount          int  `json:"rowCount"`
		ColumnCount       int  `json:"columnCount"`
		FrozenRowCount    int  `json:"frozenRowCount"`
		FrozenColumnCount int  `json:"frozenColumnCount"`
		HideGridlines     bool `json:"hideGridlines"`
	} `json:"gridProperties"`
	TabColorStyle map[string]any `json:"tabColorStyle"`
}

type table struct {
	TableID          string    `json:"tableId"`
	Name             string    `json:"name"`
	Range            gridRange `json:"range"`
	ColumnProperties []struct {
		ColumnIndex int    `json:"columnIndex"`
		ColumnName  string `json:"columnName"`
		ColumnType  string `json:"columnType"`
	} `json:"columnProperties"`
}

type sheet struct {
	Properties         sheetProps `json:"properties"`
	ConditionalFormats []cfRule   `json:"conditionalFormats"`
	Tables             []table    `json:"tables"`
	Charts             []struct {
		ChartID int `json:"chartId"`
		Spec    struct {
			Title string `json:"title"`
		} `json:"spec"`
	} `json:"charts"`
}

type namedRange struct {
	NamedRangeID string    `json:"namedRangeId"`
	Name         string    `json:"name"`
	Range        gridRange `json:"range"`
}

type spreadsheet struct {
	SpreadsheetID  string `json:"spreadsheetId"`
	SpreadsheetURL string `json:"spreadsheetUrl"`
	Properties     struct {
		Title    string `json:"title"`
		Locale   string `json:"locale"`
		TimeZone string `json:"timeZone"`
	} `json:"properties"`
	Sheets      []sheet      `json:"sheets"`
	NamedRanges []namedRange `json:"namedRanges"`
}

// Field masks for spreadsheets.get.
const (
	propsFields   = "sheets(properties(sheetId,title,index,sheetType,hidden,gridProperties(rowCount,columnCount,frozenRowCount,frozenColumnCount)))"
	resolveFields = "sheets(properties(sheetId,title,index,sheetType,hidden,gridProperties(rowCount,columnCount,frozenRowCount,frozenColumnCount))),namedRanges(namedRangeId,name,range)"
)

func spreadsheetPath(id string) string { return gapi.Path("/spreadsheets/%s", id) }

// valuesPath is /spreadsheets/{id}/values/{range}[:verb]. Colons inside the
// range are escaped too so a custom verb (":append", ":clear") is unambiguous.
func valuesPath(id, rangeA1, verb string) string {
	p := gapi.Path("/spreadsheets/%s/values/", id) + strings.ReplaceAll(url.PathEscape(rangeA1), ":", "%3A")
	if verb != "" {
		p += ":" + verb
	}
	return p
}

// checkSpreadsheetID accepts an ID or a Sheets URL.
func checkSpreadsheetID(name, raw string) (string, error) {
	id := ws.IDFromURL(raw)
	return id, ws.CheckID(name, id)
}

// get calls spreadsheets.get with a field mask.
func (s *Service) get(ctx context.Context, id, fields string) (*spreadsheet, error) {
	var ss spreadsheet
	if err := s.API.Get(ctx, gapi.Sheets, spreadsheetPath(id), gapi.Q("fields", fields), &ss); err != nil {
		return nil, err
	}
	return &ss, nil
}

// batchUpdate sends spreadsheets.batchUpdate and decodes the replies.
func (s *Service) batchUpdate(ctx context.Context, id string, requests []any) ([]map[string]json.RawMessage, error) {
	var out struct {
		Replies []map[string]json.RawMessage `json:"replies"`
	}
	err := s.API.Post(ctx, gapi.Sheets, spreadsheetPath(id)+":batchUpdate", nil, map[string]any{"requests": requests}, &out)
	return out.Replies, err
}

// reply decodes the named reply of request i (e.g. "addSheet") into v.
func reply(replies []map[string]json.RawMessage, i int, name string, v any) error {
	if i >= len(replies) || replies[i][name] == nil {
		return fmt.Errorf("Google Sheets: batchUpdate returned no %s reply", name)
	}
	return json.Unmarshal(replies[i][name], v)
}

// titles maps sheet IDs to titles.
func (ss *spreadsheet) titles() map[int]string {
	m := make(map[int]string, len(ss.Sheets))
	for _, sh := range ss.Sheets {
		m[sh.Properties.SheetID] = sh.Properties.Title
	}
	return m
}

func (ss *spreadsheet) sheetNames() string {
	names := make([]string, 0, len(ss.Sheets))
	for _, sh := range ss.Sheets {
		names = append(names, strconv.Quote(sh.Properties.Title))
	}
	return strings.Join(names, ", ")
}

// lookup finds a sheet by title (exact, then case-insensitive: Sheets titles
// are unique regardless of case). nil when absent.
func (ss *spreadsheet) lookup(title string) *sheet {
	for i := range ss.Sheets {
		if ss.Sheets[i].Properties.Title == title {
			return &ss.Sheets[i]
		}
	}
	for i := range ss.Sheets {
		if strings.EqualFold(ss.Sheets[i].Properties.Title, title) {
			return &ss.Sheets[i]
		}
	}
	return nil
}

func (ss *spreadsheet) byID(id int) *sheet {
	for i := range ss.Sheets {
		if ss.Sheets[i].Properties.SheetID == id {
			return &ss.Sheets[i]
		}
	}
	return nil
}

// findSheet returns the named sheet, or the first visible sheet for "" (what
// A1 ranges without a sheet name refer to).
func (ss *spreadsheet) findSheet(title string) (*sheet, error) {
	if len(ss.Sheets) == 0 {
		return nil, mcp.UserErr("the spreadsheet has no sheets")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		for i := range ss.Sheets {
			if !ss.Sheets[i].Properties.Hidden {
				return &ss.Sheets[i], nil
			}
		}
		return &ss.Sheets[0], nil
	}
	if sh := ss.lookup(title); sh != nil {
		return sh, nil
	}
	return nil, mcp.UserErr("sheet %q not found; the spreadsheet has %s", title, ss.sheetNames())
}

// resolve converts an A1 range, a sheet name or a named range name to a
// GridRange on its sheet. Like Google, a bare name means the named range when
// one has that name and the tab otherwise; a quoted name ('Archive') is
// always the tab.
func (ss *spreadsheet) resolve(name, rangeName string) (gridRange, *sheet, error) {
	rangeName = strings.TrimSpace(rangeName)
	if rangeName == "" {
		return gridRange{}, nil, mcp.UserErr("%s is required (A1 notation like Sheet1!A1:C10)", name)
	}
	r, perr := parseA1(rangeName)
	if perr == nil {
		sh, err := ss.findSheet(r.Sheet)
		if err != nil {
			return gridRange{}, nil, err
		}
		return r.grid(sh.Properties.SheetID), sh, nil
	}
	if !strings.Contains(rangeName, "!") && !strings.HasPrefix(rangeName, "'") {
		if nr := findNamedRange(ss.NamedRanges, "", rangeName); nr != nil {
			if sh := ss.byID(nr.Range.SheetID); sh != nil {
				return nr.Range, sh, nil
			}
		}
		if sh := ss.lookup(rangeName); sh != nil {
			return gridRange{SheetID: sh.Properties.SheetID}, sh, nil
		}
	}
	if _, ok := perr.(mcp.ToolError); ok {
		return gridRange{}, nil, mcp.UserErr("%s: %s", name, perr.Error())
	}
	return gridRange{}, nil, perr
}

// ---------------------------------------------------------------------------
// Colors

// parseHexColor converts #RRGGBB (or RRGGBB) to a Sheets Color.
func parseHexColor(name, v string) (map[string]any, error) {
	h := strings.TrimPrefix(strings.TrimSpace(v), "#")
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	n, err := strconv.ParseUint(h, 16, 32)
	if len(h) != 6 || err != nil {
		return nil, mcp.UserErr("%s %q is not a hex color like #1A73E8", name, v)
	}
	c := func(shift uint) float64 { return math.Round(float64((n>>shift)&0xFF)/255*10000) / 10000 }
	return map[string]any{"red": c(16), "green": c(8), "blue": c(0)}, nil
}

// hexColor formats a Sheets Color (or a ColorStyle with rgbColor) as #RRGGBB;
// "" when absent. Theme colors are returned by name.
func hexColor(v any) string {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return ""
	}
	if rgb, ok := m["rgbColor"]; ok {
		return hexColor(rgb)
	}
	if t, ok := m["themeColor"].(string); ok {
		return strings.ToLower(t)
	}
	comp := func(k string) int {
		f, _ := m[k].(float64)
		return max(0, min(255, int(math.Round(f*255))))
	}
	return fmt.Sprintf("#%02X%02X%02X", comp("red"), comp("green"), comp("blue"))
}
