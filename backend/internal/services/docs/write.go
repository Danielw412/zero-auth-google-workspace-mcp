package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// bodyIndex maps index 0 of a body (the leading section break) to 1, the
// first position text can go.
func bodyIndex(i int, segmentID string) int {
	if i == 0 && segmentID == "" {
		return 1
	}
	return i
}

// ---------------------------------------------------------------------------

type createArgs struct {
	Title         string `json:"title"`
	Content       string `json:"content"`
	ContentFormat string `json:"content_format"`
	FolderID      string `json:"folder_id"`
}

func (s *Service) createDoc(ctx context.Context, a createArgs) (any, error) {
	if err := ws.Need("title", a.Title); err != nil {
		return nil, err
	}
	format := nonEmpty(a.ContentFormat, "plain")
	if err := ws.OneOf("content_format", format, "plain", "markdown"); err != nil {
		return nil, err
	}
	folder := ws.IDFromURL(a.FolderID)
	if folder != "" && folder != "root" {
		if err := ws.CheckID("folder_id", folder); err != nil {
			return nil, err
		}
	}
	content := cleanText(a.Content)
	var reqs []request
	if content != "" {
		if format == "markdown" {
			reqs = markdownRequests(content, "", 1)
		} else {
			reqs = []request{insertText(1, content, "", "")}
		}
	}
	var doc struct {
		DocumentID string `json:"documentId"`
		Title      string `json:"title"`
	}
	if err := s.API.Post(ctx, gapi.Docs, "/documents", gapi.Q("fields", "documentId,title"), map[string]any{"title": a.Title}, &doc); err != nil {
		return nil, err
	}
	out := map[string]any{"created": true, "document_id": doc.DocumentID, "title": nonEmpty(doc.Title, a.Title), "url": docURL(doc.DocumentID)}
	if len(reqs) > 0 {
		if _, err := s.batchUpdate(ctx, doc.DocumentID, reqs, ""); err != nil {
			return nil, userErr("created the document %q (%s, %s) but inserting its content failed: %s. Do not create it again; add the content with "+
				"modify_doc_text or batch_update_doc.", a.Title, doc.DocumentID, docURL(doc.DocumentID), errText(err))
		}
		out["content_format"] = format
		out["content_chars"] = len([]rune(content))
	}
	if folder != "" && folder != "root" {
		if err := s.MoveToFolder(ctx, doc.DocumentID, folder); err != nil {
			out["warning"] = "the document was created in My Drive because moving it to the folder failed: " + errText(err)
		} else {
			out["folder_id"] = folder
		}
	}
	out["next_step"] = "The body starts at index 1. Append with modify_doc_text end_of_segment=true; call inspect_doc_structure for exact indices before formatting."
	return out, nil
}

// errText is the message the model should see for err.
func errText(err error) string {
	if uf, ok := err.(interface{ UserFacing() string }); ok {
		return uf.UserFacing()
	}
	return err.Error()
}

// ---------------------------------------------------------------------------

type modifyArgs struct {
	DocumentID   string  `json:"document_id"`
	StartIndex   *int    `json:"start_index"`
	EndIndex     *int    `json:"end_index"`
	Text         *string `json:"text"`
	EndOfSegment bool    `json:"end_of_segment"`
	Heading      *string `json:"heading"`
	HeadingLevel int     `json:"heading_level"`
	TabID        string  `json:"tab_id"`
	SegmentID    string  `json:"segment_id"`
	TextStyleArgs
}

func (s *Service) modifyDocText(ctx context.Context, a modifyArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	tab, seg := nonEmpty(a.TabID, urlTab), a.SegmentID
	formatting := a.TextStyleArgs.set()
	if a.Text == nil && !formatting {
		return nil, userErr("give text to insert or replace, and/or formatting fields (bold, italic, underline, font_size, text_color, link_url, ...)")
	}
	var style map[string]any
	var fields []string
	if formatting {
		var err error
		if style, fields, err = a.TextStyleArgs.build(); err != nil {
			return nil, err
		}
	}
	if a.Heading != nil {
		return s.modifyByHeading(ctx, id, tab, a, style, fields)
	}
	// Reject inconsistent location arguments before building any request.
	switch {
	case a.EndOfSegment && (a.StartIndex != nil || a.EndIndex != nil):
		return nil, userErr("end_of_segment cannot be combined with start_index or end_index")
	case a.StartIndex == nil && !a.EndOfSegment:
		if a.EndIndex != nil {
			return nil, userErr("end_index needs start_index: give the range start_index..end_index to replace or format")
		}
		return nil, userErr("start_index is required (or end_of_segment=true to append, or heading to edit a section)")
	case a.StartIndex != nil && *a.StartIndex < 0, a.EndIndex != nil && *a.EndIndex < 0:
		return nil, userErr("start_index and end_index must not be negative")
	case a.StartIndex != nil && a.EndIndex != nil && *a.EndIndex <= bodyIndex(*a.StartIndex, seg):
		return nil, userErr("end_index must be greater than start_index (got start_index %d, end_index %d); to insert without replacing anything, leave out end_index",
			bodyIndex(*a.StartIndex, seg), *a.EndIndex)
	}
	var reqs []request
	var ops []string
	revision := "" // set when the edit was computed from a read of the document
	out := map[string]any{"document_id": id, "url": docURL(id)}
	if a.Text != nil {
		text := cleanText(*a.Text)
		n := u16(text)
		var insertAt int
		switch {
		case a.EndOfSegment:
			if n == 0 {
				return nil, userErr("text is empty")
			}
			if !formatting {
				reqs = append(reqs, insertTextAtEnd(text, tab, seg))
				ops = append(ops, "appended text at the end of "+nonEmpty(seg, "the body"))
				break
			}
			// Formatting the appended text needs its position.
			d, err := s.getDoc(ctx, id, structureFields, "")
			if err != nil {
				return nil, err
			}
			content, err := d.segment(tab, seg)
			if err != nil {
				return nil, err
			}
			revision = d.RevisionID
			insertAt = max(bodyIndex(0, seg), endIndex(content)-1)
			reqs = append(reqs, insertText(insertAt, text, tab, seg))
			ops = append(ops, fmt.Sprintf("appended text at %d", insertAt))
		case a.EndIndex != nil:
			start, end := bodyIndex(*a.StartIndex, seg), *a.EndIndex
			reqs = append(reqs, deleteRange(start, end, tab, seg))
			if n > 0 {
				reqs = append(reqs, insertText(start, text, tab, seg))
			}
			insertAt = start
			ops = append(ops, fmt.Sprintf("replaced %d-%d", start, end))
		default:
			if n == 0 {
				return nil, userErr("text is empty; to delete text give start_index and end_index with text \"\"")
			}
			insertAt = bodyIndex(*a.StartIndex, seg)
			reqs = append(reqs, insertText(insertAt, text, tab, seg))
			ops = append(ops, fmt.Sprintf("inserted text at %d", insertAt))
		}
		if formatting && n > 0 && !a.EndOfSegment {
			// The style range assumes the text lands exactly at insertAt, which
			// Google does not do inside a grapheme cluster: check the index.
			next := insertAt
			if a.EndIndex != nil {
				next = *a.EndIndex
			}
			d, err := s.getDoc(ctx, id, structureFields, "")
			if err != nil {
				return nil, err
			}
			content, err := d.segment(tab, seg)
			if err != nil {
				return nil, err
			}
			if insideCluster(content, insertAt, next) {
				if next != insertAt {
					return nil, userErr("the range %d-%d starts or ends inside a grapheme cluster (characters shown as one, such as an emoji "+
						"sequence or a letter with combining accents), so Google would not insert the text exactly at %d: widen the range to whole "+
						"characters (see inspect_doc_structure)", insertAt, next, insertAt)
				}
				return nil, clusterError(content, "start_index", insertAt)
			}
			revision = d.RevisionID
		}
		if n > 0 && !(a.EndOfSegment && !formatting) {
			out["inserted_range"] = map[string]any{"start_index": insertAt, "end_index": insertAt + n}
		}
		if formatting && n > 0 {
			reqs = append(reqs, updateTextStyle(insertAt, insertAt+n, style, fields, tab, seg))
			ops = append(ops, fmt.Sprintf("formatted %d-%d (%s)", insertAt, insertAt+n, strings.Join(a.TextStyleArgs.describe(), ", ")))
		}
		out["text_length"] = n
	} else {
		if a.EndOfSegment {
			return nil, userErr("end_of_segment only works with text; give start_index and end_index to format existing text")
		}
		if a.EndIndex == nil {
			return nil, userErr("end_index is required to format existing text")
		}
		start, end := bodyIndex(*a.StartIndex, seg), *a.EndIndex
		reqs = append(reqs, updateTextStyle(start, end, style, fields, tab, seg))
		ops = append(ops, fmt.Sprintf("formatted %d-%d (%s)", start, end, strings.Join(a.TextStyleArgs.describe(), ", ")))
	}
	if _, err := s.batchUpdate(ctx, id, reqs, revision); err != nil {
		return nil, explain(err, seg)
	}
	out["operations"] = ops
	return out, nil
}

// modifyByHeading replaces, appends to or formats the section under a heading,
// guarded by the document revision it was computed from.
func (s *Service) modifyByHeading(ctx context.Context, id, tab string, a modifyArgs, style map[string]any, fields []string) (any, error) {
	switch {
	case a.StartIndex != nil || a.EndIndex != nil:
		return nil, userErr("start_index/end_index cannot be combined with heading: the range comes from the heading")
	case a.SegmentID != "":
		return nil, userErr("heading addresses the document body; segment_id cannot be combined with it")
	case a.Text != nil && style != nil:
		return nil, userErr("in heading mode text is Markdown: use **bold**, *italic* etc. instead of formatting fields")
	case a.Text == nil && a.EndOfSegment:
		return nil, userErr("end_of_segment needs text")
	}
	d, err := s.getDoc(ctx, id, structureFields, "")
	if err != nil {
		return nil, err
	}
	if tab == "" && len(d.documentTabs()) > 1 {
		return nil, userErr("the document has several tabs; give tab_id with heading (tabs: %s)", d.tabList())
	}
	content, err := d.segment(tab, "")
	if err != nil {
		return nil, err
	}
	sec, err := findSection(content, *a.Heading, a.HeadingLevel)
	if err != nil {
		return nil, err
	}
	var reqs []request
	var op string
	if a.Text == nil {
		if sec.SectionEnd <= sec.BodyStart {
			return nil, userErr("the section under heading %q has no content to format", *a.Heading)
		}
		reqs = []request{updateTextStyle(sec.BodyStart, sec.SectionEnd, style, fields, tab, "")}
		op = fmt.Sprintf("formatted the section body %d-%d", sec.BodyStart, sec.SectionEnd)
	} else {
		if !a.EndOfSegment && sec.FootnoteRef > 0 {
			return nil, userErr("the section under heading %q has %d footnote reference(s) that replacing it would delete; append with end_of_segment=true or edit by index", *a.Heading, sec.FootnoteRef)
		}
		reqs = sectionMarkdownRequests(sec, cleanText(*a.Text), a.EndOfSegment, tab)
		if len(reqs) == 0 {
			return nil, userErr("text has no content to insert")
		}
		op = "replaced the section body"
		if a.EndOfSegment || sec.SectionEnd <= sec.BodyStart {
			op = "appended to the section"
		}
	}
	if _, err := s.batchUpdate(ctx, id, reqs, d.RevisionID); err != nil {
		return nil, explain(err, "")
	}
	return map[string]any{"document_id": id, "url": docURL(id), "heading": strings.TrimSpace(paragraphText(content[sec.Match].Paragraph)),
		"operation": op, "section_start_index": sec.BodyStart}, nil
}

// ---------------------------------------------------------------------------

type replaceArgs struct {
	DocumentID  string  `json:"document_id"`
	FindText    string  `json:"find_text"`
	ReplaceText *string `json:"replace_text"`
	MatchCase   bool    `json:"match_case"`
	TabID       *string `json:"tab_id"`
}

func (s *Service) findAndReplace(ctx context.Context, a replaceArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if a.FindText == "" {
		return nil, userErr("find_text is required")
	}
	if a.ReplaceText == nil {
		return nil, userErr("replace_text is required (\"\" deletes the matches)")
	}
	// A URL's ?tab= limits the replacement to that tab, like every other
	// tool; an explicit tab_id (even "") overrides it.
	tab := urlTab
	if a.TabID != nil {
		tab = *a.TabID
	}
	reply, err := s.batchUpdate(ctx, id, []request{replaceAll(a.FindText, cleanText(*a.ReplaceText), a.MatchCase, tab)}, "")
	if err != nil {
		return nil, explain(err, "")
	}
	n := 0
	if len(reply.Replies) > 0 {
		n = occurrences(reply.Replies[0])
	}
	out := map[string]any{"document_id": id, "url": docURL(id), "find_text": a.FindText, "replace_text": *a.ReplaceText, "occurrences_changed": n}
	if tab != "" {
		out["tab_id"] = tab
	} else {
		out["tabs"] = "all"
	}
	return out, nil
}

func occurrences(reply map[string]json.RawMessage) int {
	var r struct {
		OccurrencesChanged int `json:"occurrencesChanged"`
	}
	if raw, ok := reply["replaceAllText"]; ok {
		_ = json.Unmarshal(raw, &r)
	}
	return r.OccurrencesChanged
}

// ---------------------------------------------------------------------------

type elementsArgs struct {
	DocumentID   string `json:"document_id"`
	ElementType  string `json:"element_type"`
	Index        *int   `json:"index"`
	EndOfSegment bool   `json:"end_of_segment"`
	Rows         int    `json:"rows"`
	Columns      int    `json:"columns"`
	ListType     string `json:"list_type"`
	Text         string `json:"text"`
	TabID        string `json:"tab_id"`
	SegmentID    string `json:"segment_id"` // not supported: refused instead of ignored
}

func (s *Service) insertElements(ctx context.Context, a elementsArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if err := ws.OneOf("element_type", a.ElementType, "table", "list", "page_break", "horizontal_rule"); err != nil {
		return nil, err
	}
	if (a.Index == nil) == !a.EndOfSegment {
		return nil, userErr("give exactly one of index or end_of_segment=true")
	}
	if a.SegmentID != "" {
		return nil, userErr("insert_doc_elements only inserts into the body, so segment_id cannot be used: for a table or list in a header or footer use " +
			"batch_update_doc (insert_table / insert_text + create_bullet_list with segment_id); page breaks, and tables in a footnote, are not possible")
	}
	tab := nonEmpty(a.TabID, urlTab)
	index := 0
	if a.Index != nil {
		index = bodyIndex(*a.Index, "")
	}
	// position reads the body and resolves the insertion index (the body end
	// for end_of_segment). An explicit index the follow-up requests depend
	// on must not fall inside a grapheme cluster, where Google would move it.
	// The edit is then guarded by the revision it was computed from.
	var content []Element
	revision := ""
	position := func() (int, error) {
		d, err := s.getDoc(ctx, id, structureFields, "")
		if err != nil {
			return 0, err
		}
		if content, err = d.segment(tab, ""); err != nil {
			return 0, err
		}
		revision = d.RevisionID
		if a.EndOfSegment {
			return max(1, endIndex(content)-1), nil
		}
		if insideCluster(content, index, index) {
			return 0, clusterError(content, "index", index)
		}
		return index, nil
	}
	var reqs []request
	var desc string
	listStart := -1
	switch a.ElementType {
	case "table":
		if a.Rows < 1 || a.Columns < 1 || a.Rows > maxTableRows || a.Columns > maxTableCols {
			return nil, userErr("rows (1-%d) and columns (1-%d) are required for a table", maxTableRows, maxTableCols)
		}
		reqs = []request{insertTable(index, a.EndOfSegment, a.Rows, a.Columns, tab, "")}
		desc = fmt.Sprintf("%dx%d table", a.Rows, a.Columns)
	case "page_break":
		reqs = []request{insertPageBreak(index, a.EndOfSegment, tab)}
		desc = "page break"
	case "list":
		lt := strings.ToUpper(nonEmpty(a.ListType, "UNORDERED"))
		preset, err := presetFor(lt, "")
		if err != nil {
			return nil, err
		}
		var items []string
		for _, l := range strings.Split(cleanText(a.Text), "\n") {
			if strings.TrimSpace(l) != "" {
				items = append(items, l)
			}
		}
		if len(items) == 0 {
			items = []string{"List item"}
		}
		if index, err = position(); err != nil {
			return nil, err
		}
		reqs, listStart = listRequests(content, index, items, preset, tab)
		desc = fmt.Sprintf("%s list with %d item(s)", strings.ToLower(lt), len(items))
	case "horizontal_rule":
		var err error
		if index, err = position(); err != nil {
			return nil, err
		}
		// The new empty paragraph's position depends on where index falls in its paragraph.
		newlines, rule := "\n", index
		if e := findParagraph(content, index); e != nil {
			switch {
			case index == e.StartIndex:
			case index == e.EndIndex-1:
				rule = index + 1
			default:
				newlines, rule = "\n\n", index+1
			}
		}
		reqs = []request{insertText(index, newlines, tab, ""), bottomRule(rule, rule+1, tab, "")}
		desc = "horizontal rule (empty paragraph with a bottom border)"
	}
	if _, err := s.batchUpdate(ctx, id, reqs, revision); err != nil {
		return nil, explain(err, "")
	}
	out := map[string]any{"document_id": id, "url": docURL(id), "inserted": desc}
	if a.EndOfSegment && a.ElementType != "list" && a.ElementType != "horizontal_rule" {
		out["index"] = "end of body"
	} else {
		out["index"] = index
	}
	if listStart >= 0 {
		out["list_start_index"] = listStart
	}
	return out, nil
}

// listRequests inserts items as a new list at index of content and returns
// the requests and the index of the first item. The items always become
// paragraphs of their own: in an empty paragraph they replace it; at the
// start of a paragraph they go before it; at the end or in the middle of a
// non-empty paragraph a new paragraph is opened first, so the paragraph's
// text is not pulled into the list. New paragraphs copy the style, list and
// text style of the paragraph they split, so the items are reset to normal
// text and taken out of that paragraph's list before the bullets are created.
func listRequests(content []Element, index int, items []string, preset, tab string) ([]request, int) {
	text := strings.Join(items, "\n")
	lead, trail := "", "\n"
	bullet := false
	if p := findParagraph(content, index); p != nil {
		bullet = p.Paragraph.Bullet != nil
		switch {
		case p.EndIndex-p.StartIndex == 1:
			trail = "" // empty paragraph: the items fill it
		case index == p.EndIndex-1:
			lead, trail = "\n", "" // end of the paragraph's text
		case index > p.StartIndex:
			lead = "\n" // middle: split the paragraph around the list
		}
	}
	start := index + u16(lead)
	end := start + u16(text)
	reqs := []request{
		insertText(index, lead+text+trail, tab, ""),
		updateParagraphStyle(start, end, normalStyle(), []string{"namedStyleType"}, tab, ""),
		updateTextStyle(start, end, map[string]any{}, resetFields, tab, ""),
	}
	if bullet {
		reqs = append(reqs, deleteBullets(start, end, tab, ""))
	}
	reqs = append(reqs, request{"createParagraphBullets": map[string]any{"range": rangeOf(start, end, tab, ""), "bulletPreset": preset}})
	return reqs, start
}

// ---------------------------------------------------------------------------

type paragraphArgs struct {
	DocumentID string `json:"document_id"`
	StartIndex *int   `json:"start_index"`
	EndIndex   *int   `json:"end_index"`
	ParagraphStyleArgs
	ListType         string `json:"list_type"`
	ListNestingLevel *int   `json:"list_nesting_level"`
	BulletPreset     string `json:"bullet_preset"`
	TabID            string `json:"tab_id"`
	SegmentID        string `json:"segment_id"`
}

func (s *Service) updateParagraphStyle(ctx context.Context, a paragraphArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if a.StartIndex == nil || a.EndIndex == nil {
		return nil, userErr("start_index and end_index are required")
	}
	tab, seg := nonEmpty(a.TabID, urlTab), a.SegmentID
	start, end := bodyIndex(*a.StartIndex, seg), *a.EndIndex
	if *a.StartIndex < 0 || end <= start {
		return nil, userErr("end_index must be greater than start_index")
	}
	lt := strings.ToUpper(a.ListType)
	if lt != "" {
		if err := ws.OneOf("list_type", lt, "UNORDERED", "ORDERED", "CHECKBOX", "NONE"); err != nil {
			return nil, err
		}
	}
	nesting := 0
	if a.ListNestingLevel != nil {
		switch {
		case lt == "":
			return nil, userErr("list_nesting_level needs list_type")
		case lt == "NONE":
			return nil, userErr("list_nesting_level cannot be used with list_type NONE")
		case *a.ListNestingLevel < 0 || *a.ListNestingLevel > 8:
			return nil, userErr("list_nesting_level must be between 0 and 8")
		}
		nesting = *a.ListNestingLevel
	}
	if a.BulletPreset != "" && (lt == "" || lt == "NONE") {
		return nil, userErr("bullet_preset needs list_type UNORDERED, ORDERED or CHECKBOX")
	}
	style, fields, err := a.ParagraphStyleArgs.build()
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 && lt == "" {
		return nil, userErr("nothing to change: give paragraph style fields (heading_level, alignment, line_spacing, ...) and/or list_type")
	}
	var reqs []request
	applied := append([]string{}, fields...)
	if len(fields) > 0 {
		reqs = append(reqs, updateParagraphStyle(start, end, style, fields, tab, seg))
	}
	revision := "" // the nesting tabs go at paragraph starts read from this revision
	switch {
	case lt == "NONE":
		reqs = append(reqs, deleteBullets(start, end, tab, seg))
		applied = append(applied, "removed bullets")
	case lt != "":
		var starts []int
		if nesting > 0 {
			d, err := s.getDoc(ctx, id, structureFields, "")
			if err != nil {
				return nil, err
			}
			content, err := d.segment(tab, seg)
			if err != nil {
				return nil, err
			}
			revision = d.RevisionID
			for _, e := range content {
				if e.Paragraph != nil && e.EndIndex > start && e.StartIndex < end {
					starts = append(starts, e.StartIndex)
				}
			}
		}
		br, err := bulletRequests(start, end, lt, nesting, starts, a.BulletPreset, tab, seg)
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, br...)
		applied = append(applied, fmt.Sprintf("%s list (level %d)", strings.ToLower(lt), nesting))
	}
	if _, err := s.batchUpdate(ctx, id, reqs, revision); err != nil {
		return nil, explain(err, seg)
	}
	return map[string]any{"document_id": id, "url": docURL(id), "start_index": start, "end_index": end, "applied": applied}, nil
}

// ---------------------------------------------------------------------------

type pdfArgs struct {
	DocumentID  string `json:"document_id"`
	PDFFilename string `json:"pdf_filename"`
	FolderID    string `json:"folder_id"`
}

func (s *Service) exportPDF(ctx context.Context, a pdfArgs) (any, error) {
	id, err := checkDoc(a.DocumentID)
	if err != nil {
		return nil, err
	}
	folder := ws.IDFromURL(a.FolderID)
	if folder != "" {
		if err := ws.CheckID("folder_id", folder); err != nil {
			return nil, err
		}
	}
	f, err := s.GetFile(ctx, id, "id,name,mimeType,webViewLink")
	if err != nil {
		return nil, err
	}
	if f.MimeType != ws.MimeDoc {
		return nil, userErr("%q is not a Google Doc (%s); only Google Docs can be exported to PDF here", f.Name, f.MimeType)
	}
	resp, err := s.API.Download(ctx, gapi.Drive, gapi.Path("/files/%s/export", id), gapi.Q("mimeType", "application/pdf"))
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(a.PDFFilename)
	if name == "" {
		name = f.Name
	}
	if !strings.HasSuffix(strings.ToLower(name), ".pdf") {
		name += ".pdf"
	}
	meta := map[string]any{"name": name, "mimeType": "application/pdf"}
	if folder != "" {
		meta["parents"] = []string{folder}
	}
	var up ws.File
	if err := s.API.Upload(ctx, "POST", "/files", gapi.Q("fields", "id,name,webViewLink,parents", "supportsAllDrives", "true"),
		meta, gapi.MediaBytes(resp.Data, "application/pdf"), &up); err != nil {
		return nil, err
	}
	out := map[string]any{"pdf_file_id": up.ID, "name": up.Name, "size_bytes": len(resp.Data),
		"source": map[string]any{"document_id": id, "title": f.Name, "url": f.WebViewLink}}
	if up.WebViewLink != "" {
		out["url"] = up.WebViewLink
	}
	if len(up.Parents) > 0 {
		out["folder_id"] = up.Parents[0]
	}
	return out, nil
}

// ---------------------------------------------------------------------------

type imageArgs struct {
	DocumentID   string   `json:"document_id"`
	ImageSource  string   `json:"image_source"`
	Index        *int     `json:"index"`
	EndOfSegment bool     `json:"end_of_segment"`
	Width        *float64 `json:"width"`
	Height       *float64 `json:"height"`
	TabID        string   `json:"tab_id"`
	SegmentID    string   `json:"segment_id"`
}

func isDriveURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Host == "drive.google.com" || u.Host == "docs.google.com")
}

const drivePublicNote = "Google Docs downloads inserted images without signing in, so a Drive image must be shared as \"Anyone with the link\" " +
	"(e.g. with manage_drive_access) or given as another public https URL."

func (s *Service) insertImage(ctx context.Context, a imageArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if (a.Index == nil) == !a.EndOfSegment {
		return nil, userErr("give exactly one of index or end_of_segment=true")
	}
	src := strings.TrimSpace(a.ImageSource)
	if src == "" {
		return nil, userErr("image_source is required")
	}
	if strings.HasPrefix(src, "http://") {
		return nil, userErr("image_source must be an https:// URL")
	}
	tab := nonEmpty(a.TabID, urlTab)
	// Google refuses images in a footnote; check before looking up a Drive image.
	if needsSegmentCheck("insertInlineImage", a.SegmentID) {
		if err := s.checkSegments(ctx, id, nil, []segmentTarget{{"", "insertInlineImage", tab, a.SegmentID}}); err != nil {
			return nil, err
		}
	}
	var uri string
	fromDrive := false
	out := map[string]any{"document_id": id, "url": docURL(id)}
	switch {
	case strings.HasPrefix(src, "https://") && !isDriveURL(src):
		uri = src
		out["source"] = src
	default:
		img, err := s.driveImage(ctx, src)
		if err != nil {
			return nil, err
		}
		uri = img.uri
		fromDrive = true
		out["source"] = map[string]any{"drive_file_id": img.id, "name": img.name}
		if img.note != "" {
			out["note"] = img.note
		}
	}
	w, h := 0.0, 0.0
	if a.Width != nil {
		w = *a.Width
	}
	if a.Height != nil {
		h = *a.Height
	}
	index := 0
	if a.Index != nil {
		index = bodyIndex(*a.Index, a.SegmentID)
		out["index"] = index
	}
	reply, err := s.batchUpdate(ctx, id, []request{insertImage(index, a.EndOfSegment, uri, w, h, tab, a.SegmentID)}, "")
	if err != nil {
		if fromDrive && gapi.StatusOf(err) == 400 {
			return nil, userErr("%s. %s", errText(err), drivePublicNote)
		}
		return nil, explain(err, a.SegmentID)
	}
	if len(reply.Replies) > 0 {
		var r struct {
			ObjectID string `json:"objectId"`
		}
		_ = json.Unmarshal(reply.Replies[0]["insertInlineImage"], &r)
		if r.ObjectID != "" {
			out["object_id"] = r.ObjectID
		}
	}
	out["inserted"] = true
	return out, nil
}

// resourceKeyRE matches a Drive resource key such as "0-AbC_d-123".
var resourceKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

// resourceKeyFromURL returns the resourcekey parameter of a Google link, or "".
// Files shared by link before 2021 need it: Drive answers 404 to someone who
// has not opened the link unless the key is sent with the request.
func resourceKeyFromURL(v string) string {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil || u.Host == "" || !strings.HasSuffix(strings.ToLower(u.Hostname()), "google.com") {
		return ""
	}
	for k, vals := range u.Query() {
		if strings.EqualFold(k, "resourcekey") && len(vals) > 0 && resourceKeyRE.MatchString(vals[0]) {
			return vals[0]
		}
	}
	return ""
}

// driveImageRef is a Drive image file Google Docs can fetch.
type driveImageRef struct {
	id, name, uri string
	note          string // set when Drive did not say whether the file is public
}

// driveImage checks that a Drive file (ID or link) is an image that anyone
// with the link can open, and builds the anonymous download URL Google Docs
// fetches it from, keeping the file's resource key (from the link or the
// file's metadata) so link-shared files with a key stay reachable.
func (s *Service) driveImage(ctx context.Context, src string) (*driveImageRef, error) {
	fid := ws.IDFromURL(src)
	if err := ws.CheckID("image_source", fid); err != nil {
		return nil, err
	}
	key := resourceKeyFromURL(src)
	headers := func() map[string]string {
		if key == "" {
			return nil
		}
		return map[string]string{gapi.ResourceKeyHeader: fid + "/" + key}
	}
	resp, err := s.API.Do(ctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s", fid),
		Query:   gapi.Q("fields", "id,name,mimeType,resourceKey,driveId,permissions(type)", "supportsAllDrives", "true"),
		Headers: headers()})
	if err != nil {
		return nil, err
	}
	var f struct {
		Name        string            `json:"name"`
		MimeType    string            `json:"mimeType"`
		ResourceKey string            `json:"resourceKey"`
		DriveID     string            `json:"driveId"`
		Permissions []drivePermission `json:"permissions"`
	}
	if err := resp.Decode(&f); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(f.MimeType, "image/") {
		return nil, userErr("Drive file %q is not an image (%s)", f.Name, f.MimeType)
	}
	if key == "" && resourceKeyRE.MatchString(f.ResourceKey) {
		key = f.ResourceKey
	}
	perms, known := f.Permissions, len(f.Permissions) > 0
	if f.DriveID != "" {
		// files.get leaves permissions out for shared drive items.
		if perms, known, err = s.listPermissions(ctx, fid, headers()); err != nil {
			return nil, err
		}
	}
	public := false
	for _, p := range perms {
		public = public || p.Type == "anyone"
	}
	if known && !public {
		return nil, userErr("Drive image %q is not shared publicly. %s", f.Name, drivePublicNote)
	}
	img := &driveImageRef{id: fid, name: f.Name, uri: "https://drive.google.com/uc?export=view&id=" + url.QueryEscape(fid)}
	if key != "" {
		img.uri += "&resourcekey=" + url.QueryEscape(key)
	}
	if !known {
		img.note = "Google Drive does not show this account the image's sharing settings, so it was not checked that anyone with the link can open it."
	}
	return img, nil
}

type drivePermission struct {
	Type string `json:"type"`
}

// listPermissions lists a Drive item's permissions (permissions.list, needed
// for shared drive items). known is false when Drive refuses to show them
// (only people who can share an item see its permissions).
func (s *Service) listPermissions(ctx context.Context, fileID string, headers map[string]string) ([]drivePermission, bool, error) {
	var all []drivePermission
	token := ""
	for page := 0; page < 5; page++ {
		resp, err := s.API.Do(ctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s/permissions", fileID),
			Query:   gapi.Q("fields", "nextPageToken,permissions(type)", "pageSize", "100", "pageToken", token, "supportsAllDrives", "true"),
			Headers: headers})
		if gapi.StatusOf(err) == 403 {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		var out struct {
			Permissions   []drivePermission `json:"permissions"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := resp.Decode(&out); err != nil {
			return nil, false, err
		}
		all = append(all, out.Permissions...)
		if out.NextPageToken == "" {
			break
		}
		token = out.NextPageToken
	}
	return all, true, nil
}

// ---------------------------------------------------------------------------

type headerFooterArgs struct {
	DocumentID       string `json:"document_id"`
	SectionType      string `json:"section_type"`
	Content          string `json:"content"`
	HeaderFooterType string `json:"header_footer_type"`
	TabID            string `json:"tab_id"`
}

func (s *Service) updateHeaderFooter(ctx context.Context, a headerFooterArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	kind := strings.ToLower(a.SectionType)
	if err := ws.OneOf("section_type", kind, "header", "footer"); err != nil {
		return nil, err
	}
	variant := strings.ToUpper(nonEmpty(a.HeaderFooterType, "DEFAULT"))
	if err := ws.OneOf("header_footer_type", variant, "DEFAULT", "FIRST_PAGE_ONLY", "EVEN_PAGE"); err != nil {
		return nil, err
	}
	tab := nonEmpty(a.TabID, urlTab)
	d, err := s.getDoc(ctx, id, structureFields, "")
	if err != nil {
		return nil, err
	}
	t, _, err := d.tabDoc(tab)
	if err != nil {
		return nil, err
	}
	segID := segmentIDs(t, kind)[variant]
	created := false
	text := cleanText(a.Content)
	var reqs []request
	if segID == "" {
		if variant != "DEFAULT" {
			return nil, userErr("this document has no %s %s, and the Docs API can only create default headers and footers. Turn on "+
				"\"Different first page\" or \"Different odd & even\" in Google Docs (Insert > Headers & footers) first, or set the DEFAULT %s.",
				strings.ToLower(strings.ReplaceAll(variant, "_", " ")), kind, kind)
		}
		body := map[string]any{"type": "DEFAULT"}
		if tab != "" {
			body["sectionBreakLocation"] = location(0, tab, "")
		}
		key := "create" + strings.ToUpper(kind[:1]) + kind[1:]
		reply, err := s.batchUpdate(ctx, id, []request{{key: body}}, d.RevisionID)
		if err != nil {
			return nil, explain(err, "")
		}
		if len(reply.Replies) > 0 {
			var r struct {
				HeaderID string `json:"headerId"`
				FooterID string `json:"footerId"`
			}
			_ = json.Unmarshal(reply.Replies[0][key], &r)
			segID = nonEmpty(r.HeaderID, r.FooterID)
		}
		if segID == "" {
			return nil, userErr("Google created the %s but did not return its ID; call update_doc_headers_footers again", kind)
		}
		created = true
		if text != "" {
			reqs = append(reqs, insertTextAtEnd(text, tab, segID))
		}
	} else {
		segs := t.Headers
		if kind == "footer" {
			segs = t.Footers
		}
		content := segs[segID].Content
		if len(content) == 0 {
			if text != "" {
				reqs = append(reqs, insertTextAtEnd(text, tab, segID))
			}
		} else {
			start, end := content[0].StartIndex, content[len(content)-1].EndIndex
			if end-1 > start {
				reqs = append(reqs, deleteRange(start, end-1, tab, segID)) // the final newline stays
			}
			if text != "" {
				reqs = append(reqs, insertText(start, text, tab, segID))
			}
		}
	}
	if len(reqs) > 0 {
		// Replacing the text deletes the range read above: refuse the edit if
		// the document changed since. Text for a just-created segment is
		// appended without indices.
		revision := d.RevisionID
		if created {
			revision = ""
		}
		if _, err := s.batchUpdate(ctx, id, reqs, revision); err != nil {
			if created {
				return nil, userErr("created the %s (%s) but writing its text failed: %s", kind, segID, errText(err))
			}
			return nil, explain(err, segID)
		}
	}
	return map[string]any{"document_id": id, "url": docURL(id), "section_type": kind, "header_footer_type": variant,
		"segment_id": segID, "created": created, "updated": true}, nil
}

// ---------------------------------------------------------------------------

type createTableArgs struct {
	DocumentID  string     `json:"document_id"`
	TableData   ws.JSONArg `json:"table_data"`
	Index       *int       `json:"index"`
	BoldHeaders *bool      `json:"bold_headers"`
	HeaderRows  int        `json:"header_rows"`
	TabID       string     `json:"tab_id"`
	SegmentID   string     `json:"segment_id"` // not supported: refused instead of ignored
}

// tableData accepts rows of strings, numbers, booleans or nulls.
func tableData(arg ws.JSONArg) ([][]string, error) {
	var raw [][]any
	if arg.Empty() {
		return nil, userErr("table_data is required: a list of rows, each a list of cell strings")
	}
	if err := arg.Decode(&raw); err != nil {
		return nil, userErr("table_data must be a list of rows, each a list of cell strings")
	}
	cols := 0
	for _, r := range raw {
		cols = max(cols, len(r))
	}
	if len(raw) == 0 || cols == 0 {
		return nil, userErr("table_data must have at least one row with one cell")
	}
	if len(raw) > maxTableRows || cols > maxTableCols {
		return nil, userErr("tables can have at most %d rows and %d columns", maxTableRows, maxTableCols)
	}
	rows := make([][]string, len(raw))
	for i, r := range raw {
		rows[i] = make([]string, cols)
		for j, v := range r {
			switch x := v.(type) {
			case nil:
			case string:
				rows[i][j] = cleanText(x)
			case float64:
				rows[i][j] = strconv.FormatFloat(x, 'f', -1, 64)
			default:
				rows[i][j] = fmt.Sprint(x)
			}
		}
	}
	return rows, nil
}

func (s *Service) createTable(ctx context.Context, a createTableArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	rows, err := tableData(a.TableData)
	if err != nil {
		return nil, err
	}
	if a.HeaderRows < 0 || a.HeaderRows > len(rows) {
		return nil, userErr("header_rows must be between 0 and the number of rows (%d)", len(rows))
	}
	if a.SegmentID != "" {
		return nil, userErr("create_table_with_data only inserts into the body, so segment_id cannot be used: for a table in a header or footer use " +
			"batch_update_doc insert_table with segment_id (Google Docs allows no tables in a footnote)")
	}
	tab := nonEmpty(a.TabID, urlTab)
	d, err := s.getDoc(ctx, id, structureFields, "")
	if err != nil {
		return nil, err
	}
	content, err := d.segment(tab, "")
	if err != nil {
		return nil, err
	}
	end := endIndex(content)
	at := max(1, end-1)
	out := map[string]any{"document_id": id, "url": docURL(id)}
	if a.Index != nil {
		at = bodyIndex(*a.Index, "")
		if at >= end {
			at = max(1, end-1)
			out["note"] = fmt.Sprintf("index %d is at or past the end of the body; the table was added at the end (%d)", *a.Index, at)
		}
		for _, e := range content {
			if e.Table != nil && at >= e.StartIndex && at < e.EndIndex {
				return nil, userErr("index %d is inside the table at %d-%d; insert at %d (before it) or %d (after it)", at, e.StartIndex, e.EndIndex, max(1, e.StartIndex-1), e.EndIndex)
			}
		}
		// The cell fills are computed from at: Google must not move the table.
		if insideCluster(content, at, at) {
			return nil, clusterError(content, "index", at)
		}
	}
	bold := a.BoldHeaders == nil || *a.BoldHeaders
	reqs := []request{insertTable(at, false, len(rows), len(rows[0]), tab, "")}
	fills, _ := tableFill(rows, at, tab, false)
	reqs = append(reqs, fills...)
	if bold {
		reqs = boldFirstRow(reqs, rows, at, tab)
	}
	if a.HeaderRows > 0 {
		reqs = append(reqs, pinHeaderRows(at+1, a.HeaderRows, tab, ""))
	}
	if _, err := s.batchUpdate(ctx, id, reqs, d.RevisionID); err != nil {
		return nil, explain(err, "")
	}
	filled := 0
	for _, r := range rows {
		for _, c := range r {
			if c != "" {
				filled++
			}
		}
	}
	out["table_start_index"] = at + 1
	out["inserted_at"] = at
	out["rows"], out["columns"], out["cells_filled"] = len(rows), len(rows[0]), filled
	if a.HeaderRows > 0 {
		out["header_rows"] = a.HeaderRows
	}
	return out, nil
}

// boldFirstRow adds a bold style right after each first-row cell insert:
// cells are filled from the last to the first, so a first-row range is
// final once inserted (only earlier cells, at lower indices, follow).
func boldFirstRow(reqs []request, rows [][]string, at int, tab string) []request {
	stride := 1 + 2*len(rows[0])
	var out []request
	for _, r := range reqs {
		out = append(out, r)
		it, ok := r["insertText"].(map[string]any)
		if !ok {
			continue
		}
		idx := it["location"].(map[string]any)["index"].(int)
		c := idx - (at + 4)
		if c >= 0 && c < stride-1 && c%2 == 0 {
			n := u16(it["text"].(string))
			out = append(out, updateTextStyle(idx, idx+n, map[string]any{"bold": true}, []string{"bold"}, tab, ""))
		}
	}
	return out
}

// ---------------------------------------------------------------------------

type tabArgs struct {
	DocumentID      string  `json:"document_id"`
	Action          string  `json:"action"`
	TabID           string  `json:"tab_id"`
	Title           string  `json:"title"`
	Index           *int    `json:"index"`
	ParentTabID     string  `json:"parent_tab_id"`
	MarkdownText    *string `json:"markdown_text"`
	ReplaceExisting *bool   `json:"replace_existing"`
}

func (s *Service) manageTab(ctx context.Context, a tabArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	out := map[string]any{"document_id": id, "url": docURL(id), "action": a.Action}
	switch a.Action {
	case "create":
		if err := ws.Need("title", a.Title); err != nil {
			return nil, err
		}
		props := map[string]any{"title": a.Title}
		if a.Index != nil {
			props["index"] = *a.Index
		}
		if a.ParentTabID != "" {
			props["parentTabId"] = a.ParentTabID
		}
		reply, err := s.batchUpdate(ctx, id, []request{{"addDocumentTab": map[string]any{"tabProperties": props}}}, "")
		if err != nil {
			return nil, err
		}
		if len(reply.Replies) > 0 {
			var r struct {
				TabProperties TabProperties `json:"tabProperties"`
			}
			_ = json.Unmarshal(reply.Replies[0]["addDocumentTab"], &r)
			out["tab_id"] = r.TabProperties.TabID
		}
		out["title"] = a.Title
		return out, nil
	case "rename":
		if err := ws.Need("tab_id", a.TabID, "title", a.Title); err != nil {
			return nil, err
		}
		req := request{"updateDocumentTabProperties": map[string]any{"tabProperties": map[string]any{"tabId": a.TabID, "title": a.Title}, "fields": "title"}}
		if _, err := s.batchUpdate(ctx, id, []request{req}, ""); err != nil {
			return nil, err
		}
		out["tab_id"], out["title"] = a.TabID, a.Title
		return out, nil
	case "delete":
		if err := ws.Need("tab_id", a.TabID); err != nil {
			return nil, err
		}
		if _, err := s.batchUpdate(ctx, id, []request{{"deleteTab": map[string]any{"tabId": a.TabID}}}, ""); err != nil {
			return nil, err
		}
		out["tab_id"], out["deleted"] = a.TabID, true
		return out, nil
	case "populate_from_markdown":
		// The tab to fill: tab_id, or the tab a document URL's ?tab= names.
		a.TabID = nonEmpty(a.TabID, urlTab)
		if err := ws.Need("tab_id", a.TabID); err != nil {
			return nil, err
		}
		if a.MarkdownText == nil {
			return nil, userErr("markdown_text is required for populate_from_markdown")
		}
		d, err := s.getDoc(ctx, id, structureFields, "")
		if err != nil {
			return nil, err
		}
		content, err := d.segment(a.TabID, "")
		if err != nil {
			return nil, err
		}
		md := cleanText(*a.MarkdownText)
		tabEnd := endIndex(content)
		var reqs []request
		if a.ReplaceExisting == nil || *a.ReplaceExisting {
			if tabEnd > 2 {
				reqs = append(reqs, deleteRange(1, tabEnd-1, a.TabID, ""))
			}
			reqs = append(reqs, markdownRequests(md, a.TabID, 1)...)
		} else {
			insertAt := 1
			if tabEnd > 2 {
				insertAt = tabEnd - 1
			}
			var last Element
			if len(content) > 0 {
				last = content[len(content)-1]
			}
			split := last.Paragraph != nil && last.StartIndex < insertAt
			drop := last.Paragraph != nil && last.Paragraph.Bullet != nil
			reqs = markdownInsertRequests(md, insertAt, a.TabID, split, drop)
		}
		out["tab_id"] = a.TabID
		if len(reqs) == 0 {
			out["requests_applied"] = 0
			out["note"] = "markdown_text produced no content; nothing changed"
			return out, nil
		}
		if _, err := s.batchUpdate(ctx, id, reqs, d.RevisionID); err != nil {
			return nil, explain(err, "")
		}
		out["requests_applied"] = len(reqs)
		return out, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "rename", "delete", "populate_from_markdown")
}
