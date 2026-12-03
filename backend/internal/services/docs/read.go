package docs

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

var suggestionModes = []string{"DEFAULT_FOR_CURRENT_ACCESS", "SUGGESTIONS_INLINE", "PREVIEW_SUGGESTIONS_ACCEPTED", "PREVIEW_WITHOUT_SUGGESTIONS"}

func checkSuggestions(mode string) error {
	if mode == "" {
		return nil
	}
	return ws.OneOf("suggestions_view_mode", mode, suggestionModes...)
}

// pickTabs resolves which tabs to show: tabID (explicit, or from the URL)
// or every document tab. notice explains a tab picked from a URL.
func pickTabs(d *Document, tabID string, fromURL bool) ([]tabRef, string, error) {
	all := d.documentTabs()
	if tabID == "" {
		return all, "", nil
	}
	t := d.findTab(tabID)
	if t == nil {
		return nil, "", userErr("tab %q not found in the document (tabs: %s)", tabID, d.tabList())
	}
	if t.DocumentTab == nil {
		return nil, "", userErr("tab %q is not a document tab and has no body", tabID)
	}
	notice := ""
	if fromURL && len(all) > 1 {
		notice = fmt.Sprintf("Showing only tab %q (%s) from the URL; pass tab_id \"\" to read every tab.", t.TabProperties.Title, tabID)
	}
	return []tabRef{{ID: tabID, Title: t.TabProperties.Title, Doc: t.DocumentTab}}, notice, nil
}

// headingSection cuts the single selected tab down to the section under heading.
func headingSection(d *Document, tabs []tabRef, heading string, level int) (tabRef, []Element, error) {
	if len(tabs) != 1 {
		return tabRef{}, nil, userErr("the document has %d tabs; give tab_id with heading (tabs: %s)", len(tabs), d.tabList())
	}
	content := tabs[0].Doc.content()
	sec, err := findSection(content, heading, level)
	if err != nil {
		return tabRef{}, nil, err
	}
	return tabs[0], content[sec.Match:sec.End], nil
}

func docMeta(d *Document, id string) map[string]any {
	m := map[string]any{"document_id": id, "title": d.Title, "url": docURL(id)}
	if d.RevisionID != "" {
		m["revision_id"] = d.RevisionID
	}
	if tabs := d.documentTabs(); len(tabs) > 1 {
		var list []map[string]any
		for _, t := range tabs {
			list = append(list, map[string]any{"tab_id": t.ID, "title": t.Title})
		}
		m["tabs"] = list
	}
	return m
}

func pageResult(meta map[string]any, text string, offset, maxChars int) (any, error) {
	page, pm, err := ws.Page(text, offset, ws.Clamp(maxChars, 50000, 1000, 200000))
	if err != nil {
		return nil, err
	}
	for k, v := range pm {
		meta[k] = v
	}
	return ws.TextResult(meta, page)
}

// ---------------------------------------------------------------------------

type contentArgs struct {
	DocumentID          string  `json:"document_id"`
	TabID               *string `json:"tab_id"`
	SuggestionsViewMode string  `json:"suggestions_view_mode"`
	Heading             *string `json:"heading"`
	HeadingLevel        int     `json:"heading_level"`
	IndexAligned        bool    `json:"index_aligned"`
	Offset              int     `json:"offset"`
	MaxChars            int     `json:"max_chars"`
}

func (s *Service) getDocContent(ctx context.Context, a contentArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if err := checkSuggestions(a.SuggestionsViewMode); err != nil {
		return nil, err
	}
	tabID, fromURL := urlTab, urlTab != ""
	if a.TabID != nil {
		tabID, fromURL = *a.TabID, false
	}
	// One round trip: the Drive metadata (is it a Google Doc?) and the document.
	resps, err := s.API.Batch(ctx, true,
		&gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s", id),
			Query: gapi.Q("fields", "id,name,mimeType,webViewLink,size,modifiedTime", "supportsAllDrives", "true")},
		&gapi.Request{API: gapi.Docs, Method: "GET", Path: docPath(id),
			Query: gapi.Q("includeTabsContent", "true", "suggestionsViewMode", a.SuggestionsViewMode)})
	if err != nil {
		return nil, err
	}
	var f ws.File
	fileErr := resps[0].Err()
	if fileErr == nil {
		_ = resps[0].Decode(&f)
	}
	docErr := resps[1].Err()
	if docErr != nil {
		if fileErr == nil && f.MimeType != ws.MimeDoc {
			if a.Heading != nil {
				return nil, userErr("heading only works for Google Docs; %q is %s", f.Name, f.MimeType)
			}
			return s.driveFileText(ctx, &f, a)
		}
		return nil, docErr
	}
	var d Document
	if err := resps[1].Decode(&d); err != nil {
		return nil, err
	}
	meta := docMeta(&d, id)
	if f.ModifiedTime != "" {
		meta["modified_time"] = f.ModifiedTime
	}
	tabs, notice, err := pickTabs(&d, tabID, fromURL)
	if err != nil {
		return nil, err
	}
	if len(tabs) == 1 && len(d.documentTabs()) > 1 {
		meta["tab_id"], meta["tab_title"] = tabs[0].ID, tabs[0].Title
	}
	var text string
	if a.Heading != nil {
		tab, content, err := headingSection(&d, tabs, *a.Heading, a.HeadingLevel)
		if err != nil {
			return nil, err
		}
		meta["section"] = map[string]any{"heading": strings.TrimSpace(paragraphText(content[0].Paragraph)),
			"start_index": content[0].StartIndex, "end_index": content[len(content)-1].EndIndex}
		if a.IndexAligned {
			text = alignedText(content, 0)
			meta["first_index"] = content[0].StartIndex
		} else {
			text = newRenderer(tab.Doc, false, false).document(content, false)
		}
	} else if a.IndexAligned {
		if len(tabs) == 1 {
			text = alignedText(tabs[0].Doc.content(), 0)
			meta["first_index"] = 1
		} else {
			var b strings.Builder
			for _, t := range tabs {
				fmt.Fprintf(&b, "\n--- TAB: %s%s (ID: %s) ---\n", strings.Repeat("    ", t.Level), t.Title, t.ID)
				b.WriteString(alignedText(t.Doc.content(), 0))
			}
			text = b.String()
			meta["index_note"] = "Each tab's text follows its --- TAB --- line; offset 0 after that line is index 1 of that tab."
		}
	} else {
		text = renderTabs(tabs, false, false, true)
	}
	if a.IndexAligned {
		meta["format"] = "index_aligned"
		if _, ok := meta["index_note"]; !ok {
			meta["index_note"] = "Text offset n is document index first_index + n while the text before it has no tables and no characters outside the BMP (emoji take two index units)."
		}
	} else {
		meta["format"] = "readable"
	}
	if notice != "" {
		meta["notice"] = notice
	}
	return pageResult(meta, text, a.Offset, a.MaxChars)
}

// driveFileText reads a non-Google-Docs file (Word, PDF, text) from Drive.
func (s *Service) driveFileText(ctx context.Context, f *ws.File, a contentArgs) (any, error) {
	switch {
	case f.MimeType == ws.MimeSheet:
		return nil, userErr("%q is a Google Sheet: use the Sheets tools (read_sheet_values)", f.Name)
	case f.MimeType == ws.MimeSlides:
		return nil, userErr("%q is a Google Slides presentation: use the Slides tools (get_presentation)", f.Name)
	case strings.HasPrefix(f.MimeType, "application/vnd.google-apps."):
		return nil, userErr("%q (%s) is not a Google Doc and cannot be read as text", f.Name, f.MimeType)
	}
	if f.Size != "" {
		var n int64
		fmt.Sscan(f.Size, &n)
		if n > s.API.MaxBytes() {
			return nil, userErr("%q is %d bytes, more than the %d byte download limit", f.Name, n, s.API.MaxBytes())
		}
	}
	resp, err := s.API.Download(ctx, gapi.Drive, gapi.Path("/files/%s", f.ID), gapi.Q("alt", "media", "supportsAllDrives", "true"))
	if err != nil {
		return nil, err
	}
	res, err := s.Conv.Convert(ctx, resp.Data, f.Name, f.MimeType)
	if err != nil {
		return nil, err
	}
	if res.Text == "" {
		msg := fmt.Sprintf("%q (%s) has no readable text", f.Name, f.MimeType)
		if len(res.Notes) > 0 {
			msg += ": " + strings.Join(res.Notes, " ")
		}
		return nil, userErr("%s", msg)
	}
	meta := map[string]any{"document_id": f.ID, "title": f.Name, "mime_type": f.MimeType, "kind": res.Kind, "format": "converted_file_text"}
	if f.WebViewLink != "" {
		meta["url"] = f.WebViewLink
	}
	if len(res.Notes) > 0 {
		meta["notes"] = res.Notes
	}
	return pageResult(meta, res.Text, a.Offset, a.MaxChars)
}

// ---------------------------------------------------------------------------

type searchArgs struct {
	Query         string `json:"query"`
	SearchContent bool   `json:"search_content"`
	PageSize      int    `json:"page_size"`
	PageToken     string `json:"page_token"`
	DriveID       string `json:"drive_id"`
	Corpora       string `json:"corpora"`
}

const listFields = "id,name,mimeType,modifiedTime,createdTime,webViewLink,owners(displayName,emailAddress),parents,shared,driveId"

func fileList(fl *ws.FileList) map[string]any {
	docs := make([]map[string]any, 0, len(fl.Files))
	for i := range fl.Files {
		docs = append(docs, fl.Files[i].Summary())
	}
	out := map[string]any{"documents": docs, "count": len(docs)}
	if fl.NextPageToken != "" {
		out["next_page_token"] = fl.NextPageToken
	}
	if fl.Incomplete {
		out["incomplete_search"] = true
	}
	return out
}

func (s *Service) searchDocs(ctx context.Context, a searchArgs) (any, error) {
	if err := ws.Need("query", a.Query); err != nil {
		return nil, err
	}
	if a.Corpora != "" {
		if err := ws.OneOf("corpora", a.Corpora, "user", "domain", "drive", "allDrives"); err != nil {
			return nil, err
		}
	}
	quoted := ws.QuoteQuery(a.Query)
	q := fmt.Sprintf("mimeType = '%s' and name contains %s", ws.MimeDoc, quoted)
	order := "modifiedTime desc"
	if a.SearchContent {
		q = fmt.Sprintf("mimeType = '%s' and (name contains %s or fullText contains %s)", ws.MimeDoc, quoted, quoted)
		order = "" // Drive cannot sort fullText searches
	}
	corpora := a.Corpora
	if corpora == "" && a.DriveID == "" {
		corpora = "allDrives"
	}
	fl, err := s.ListFiles(ctx, ws.ListOptions{Query: q, PageSize: ws.Clamp(a.PageSize, 10, 1, 100), PageToken: a.PageToken,
		OrderBy: order, DriveID: a.DriveID, Corpora: corpora, AllDrives: true, Fields: listFields})
	if err != nil {
		return nil, err
	}
	out := fileList(fl)
	out["query"] = a.Query
	return out, nil
}

type folderArgs struct {
	FolderID  string `json:"folder_id"`
	PageSize  int    `json:"page_size"`
	PageToken string `json:"page_token"`
}

func (s *Service) listDocsInFolder(ctx context.Context, a folderArgs) (any, error) {
	folder := ws.IDFromURL(a.FolderID)
	if folder == "" {
		folder = "root"
	}
	if err := ws.CheckID("folder_id", folder); err != nil {
		return nil, err
	}
	q := fmt.Sprintf("%s in parents and mimeType = '%s'", ws.QuoteQuery(folder), ws.MimeDoc)
	fl, err := s.ListFiles(ctx, ws.ListOptions{Query: q, PageSize: ws.Clamp(a.PageSize, 100, 1, 1000), PageToken: a.PageToken,
		OrderBy: "modifiedTime desc", AllDrives: true, Fields: listFields})
	if err != nil {
		return nil, err
	}
	out := fileList(fl)
	out["folder_id"] = folder
	return out, nil
}

// ---------------------------------------------------------------------------

type markdownArgs struct {
	DocumentID          string  `json:"document_id"`
	TabID               *string `json:"tab_id"`
	SuggestionsViewMode string  `json:"suggestions_view_mode"`
	IncludeComments     *bool   `json:"include_comments"`
	CommentMode         string  `json:"comment_mode"`
	IncludeResolved     bool    `json:"include_resolved"`
	IncludeColors       bool    `json:"include_colors"`
	Heading             *string `json:"heading"`
	HeadingLevel        int     `json:"heading_level"`
	Offset              int     `json:"offset"`
	MaxChars            int     `json:"max_chars"`
}

func (s *Service) getDocAsMarkdown(ctx context.Context, a markdownArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	if err := checkSuggestions(a.SuggestionsViewMode); err != nil {
		return nil, err
	}
	mode := nonEmpty(a.CommentMode, "inline")
	if err := ws.OneOf("comment_mode", mode, "inline", "appendix", "none"); err != nil {
		return nil, err
	}
	tabID, fromURL := urlTab, urlTab != ""
	if a.TabID != nil {
		tabID, fromURL = *a.TabID, false
	}
	wantComments := (a.IncludeComments == nil || *a.IncludeComments) && mode != "none"
	var comments []ws.Comment
	var commentErr error
	var wg sync.WaitGroup
	if wantComments {
		wg.Add(1)
		go func() {
			defer wg.Done()
			comments, commentErr = s.ListComments(ctx, id, a.IncludeResolved)
		}()
	}
	d, err := s.getDoc(ctx, id, "", a.SuggestionsViewMode)
	wg.Wait()
	if err != nil {
		return nil, err
	}
	meta := docMeta(d, id)
	tabs, notice, err := pickTabs(d, tabID, fromURL)
	if err != nil {
		return nil, err
	}
	var md string
	if a.Heading != nil {
		tab, content, err := headingSection(d, tabs, *a.Heading, a.HeadingLevel)
		if err != nil {
			return nil, err
		}
		md = newRenderer(tab.Doc, true, a.IncludeColors).document(content, false)
		meta["section"] = map[string]any{"start_index": content[0].StartIndex, "end_index": content[len(content)-1].EndIndex}
	} else {
		md = renderTabs(tabs, true, a.IncludeColors, false)
	}
	if notice != "" {
		md = "*" + notice + "*\n\n" + md
	}
	if wantComments {
		if commentErr != nil {
			meta["comments_error"] = commentErr.Error()
		} else {
			var mc []mdComment
			for _, c := range comments {
				m := mdComment{Author: authorName(c.Author), Content: c.Content, Resolved: c.Resolved}
				if c.QuotedFile != nil {
					m.Anchor = c.QuotedFile.Value
				}
				for _, r := range c.Replies {
					if !r.Deleted && r.Content != "" {
						m.Replies = append(m.Replies, [2]string{authorName(r.Author), r.Content})
					}
				}
				mc = append(mc, m)
			}
			meta["comment_count"] = len(mc)
			partial := a.Heading != nil || (len(tabs) == 1 && len(d.documentTabs()) > 1)
			switch {
			case len(mc) == 0:
			case mode == "inline" && !partial:
				md = commentsInline(md, mc)
			case partial:
				md = strings.TrimRight(md, "\n") + "\n\n" + commentsAppendix(mc, "Comments (entire document)")
			default:
				md = strings.TrimRight(md, "\n") + "\n\n" + commentsAppendix(mc, "Comments")
			}
		}
	}
	return pageResult(meta, md, a.Offset, a.MaxChars)
}

func authorName(p *ws.Person) string {
	switch {
	case p == nil:
		return "Unknown"
	case p.DisplayName != "":
		return p.DisplayName
	case p.EmailAddress != "":
		return p.EmailAddress
	}
	return "Unknown"
}

// ---------------------------------------------------------------------------

type inspectArgs struct {
	DocumentID   string `json:"document_id"`
	TabID        string `json:"tab_id"`
	Detailed     bool   `json:"detailed"`
	PreviewChars *int   `json:"preview_chars"`
}

func preview(s string, n int) string {
	s = strings.TrimSuffix(s, "\n")
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "\u2026"
}

func isEmptyParagraph(e Element) bool {
	return e.Paragraph != nil && e.EndIndex-e.StartIndex == 1 && len(e.Paragraph.PositionedObjectIDs) == 0 && len(e.Paragraph.SuggestedPositionedObjectIDs) == 0
}

func (s *Service) inspectStructure(ctx context.Context, a inspectArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	tabID := nonEmpty(a.TabID, urlTab)
	pc := 100
	if a.PreviewChars != nil {
		pc = *a.PreviewChars
	}
	d, err := s.getDoc(ctx, id, structureFields, "")
	if err != nil {
		return nil, err
	}
	t, resolved, err := d.tabDoc(tabID)
	if err != nil {
		return nil, err
	}
	return inspect(d, t, resolved, a.Detailed, pc), nil
}

// inspect summarizes a tab's structure with the indices editing needs.
func inspect(d *Document, t *DocumentTab, tabID string, detailed bool, pc int) map[string]any {
	content := t.content()
	total := endIndex(content)
	out := map[string]any{
		"document_id": d.DocumentID, "title": d.Title, "url": docURL(d.DocumentID),
		"total_length": total, "body_start_index": 1, "append_index": max(1, total-1),
		"tabs": tabTree(d.Tabs),
	}
	if d.RevisionID != "" {
		out["revision_id"] = d.RevisionID
	}
	if tabID != "" {
		out["tab_id"] = tabID
	}
	var (
		paragraphs, listItems, sectionBreaks int
		headings, tables, elements, breaks   []map[string]any
		empty                                []map[string]any
		emptyCount                           int
		last                                 *Element
	)
	for i, e := range content {
		el := map[string]any{"start_index": e.StartIndex, "end_index": e.EndIndex}
		switch {
		case e.Paragraph != nil:
			p := e.Paragraph
			paragraphs++
			last = &content[i]
			el["type"] = "paragraph"
			el["text_preview"] = preview(paragraphAligned(p), pc)
			if ns := p.ParagraphStyle.NamedStyleType; ns != "" && ns != "NORMAL_TEXT" {
				el["style"] = ns
			}
			if p.Bullet != nil {
				listItems++
				el["is_list_item"] = true
				if p.Bullet.NestingLevel > 0 {
					el["nesting_level"] = p.Bullet.NestingLevel
				}
			}
			if len(p.PositionedObjectIDs) > 0 {
				el["positioned_object_ids"] = p.PositionedObjectIDs
			}
			if isHeadingStyle(p.ParagraphStyle.NamedStyleType) && len(headings) < 200 {
				headings = append(headings, map[string]any{"style": p.ParagraphStyle.NamedStyleType,
					"text": preview(strings.TrimSpace(paragraphText(p)), 200), "start_index": e.StartIndex, "end_index": e.EndIndex})
			}
			if isEmptyParagraph(e) {
				emptyCount++
				if len(empty) < 100 {
					empty = append(empty, map[string]any{"start": e.StartIndex, "end": e.EndIndex})
				}
			}
		case e.Table != nil:
			rows, cols := tableSize(e.Table)
			el["type"], el["rows"], el["columns"] = "table", rows, cols
			tm := map[string]any{"index": len(tables), "start_index": e.StartIndex, "end_index": e.EndIndex, "rows": rows, "columns": cols}
			if detailed {
				var pv [][]string
				for r, row := range e.Table.TableRows {
					if r >= 3 {
						break
					}
					var cells []string
					for _, c := range row.TableCells {
						cells = append(cells, preview(cellText(c), 50))
					}
					pv = append(pv, cells)
				}
				tm["preview"] = pv
			}
			tables = append(tables, tm)
		case e.SectionBreak != nil:
			el["type"] = "section_break"
			sectionBreaks++
			if i > 0 {
				b := map[string]any{"start_index": e.StartIndex, "end_index": e.EndIndex}
				if st, ok := e.SectionBreak.SectionStyle["sectionType"]; ok {
					b["section_type"] = st
				}
				breaks = append(breaks, b)
			}
		case e.TableOfContents != nil:
			el["type"] = "table_of_contents"
		default:
			el["type"] = "other"
		}
		if detailed {
			elements = append(elements, el)
		}
	}
	stats := map[string]any{"elements": len(content), "paragraphs": paragraphs, "list_items": listItems,
		"headings": len(headings), "tables": len(tables), "section_breaks": sectionBreaks, "empty_paragraphs": emptyCount}
	out["statistics"] = stats
	if len(headings) > 0 {
		out["headings"] = headings
	}
	if len(tables) > 0 {
		out["tables"] = tables
	}
	if len(breaks) > 0 {
		out["section_breaks"] = breaks
	}
	if emptyCount > 0 {
		out["empty_paragraph_ranges"] = empty
		if emptyCount > len(empty) {
			out["empty_paragraph_ranges_truncated"] = true
		}
	}
	if last != nil {
		out["last_paragraph"] = map[string]any{"start_index": last.StartIndex, "end_index": last.EndIndex,
			"is_list_item": last.Paragraph.Bullet != nil, "is_empty": isEmptyParagraph(*last)}
	}
	if detailed {
		if len(elements) > 1000 {
			elements = elements[:1000]
			out["elements_truncated"] = true
		}
		out["elements"] = elements
	}
	if h := segmentEntries(t, "header", pc); len(h) > 0 {
		out["headers"] = h
	}
	if f := segmentEntries(t, "footer", pc); len(f) > 0 {
		out["footers"] = f
	}
	if len(t.Footnotes) > 0 {
		var fns []map[string]any
		for _, fid := range sortedKeys(t.Footnotes) {
			fns = append(fns, map[string]any{"segment_id": fid, "content_preview": preview(segmentText(t.Footnotes[fid]), pc)})
		}
		out["footnotes"] = fns
	}
	if len(t.NamedRanges) > 0 {
		nr := map[string]any{}
		for name, rs := range t.NamedRanges {
			var list []map[string]any
			for _, r := range rs.NamedRanges {
				for _, rg := range r.Ranges {
					e := map[string]any{"named_range_id": r.NamedRangeID, "start_index": rg.StartIndex, "end_index": rg.EndIndex}
					if rg.SegmentID != "" {
						e["segment_id"] = rg.SegmentID
					}
					list = append(list, e)
				}
			}
			nr[name] = list
		}
		out["named_ranges"] = nr
	}
	return out
}

func tableSize(t *Table) (int, int) {
	rows, cols := t.Rows, t.Columns
	if rows == 0 {
		rows = len(t.TableRows)
	}
	if cols == 0 && len(t.TableRows) > 0 {
		cols = len(t.TableRows[0].TableCells)
	}
	return rows, cols
}

func segmentText(seg Segment) string {
	var b strings.Builder
	for _, e := range seg.Content {
		if e.Paragraph != nil {
			b.WriteString(paragraphText(e.Paragraph))
		}
	}
	return b.String()
}

// segmentEntries lists a tab's headers or footers: the segments present and
// the IDs referenced by the document style and the first section break.
func segmentEntries(t *DocumentTab, kind string, pc int) []map[string]any {
	segs := t.Headers
	if kind == "footer" {
		segs = t.Footers
	}
	ids := segmentIDs(t, kind)
	variantOf := map[string]string{}
	for _, v := range []string{"DEFAULT", "FIRST_PAGE_ONLY", "EVEN_PAGE"} {
		if id := ids[v]; id != "" {
			if _, seen := variantOf[id]; !seen {
				variantOf[id] = v
			}
		}
	}
	var out []map[string]any
	seen := map[string]bool{}
	for _, id := range sortedKeys(segs) {
		seg := segs[id]
		e := map[string]any{"segment_id": id, "content_preview": preview(segmentText(seg), pc)}
		if len(seg.Content) > 0 {
			e["start_index"], e["end_index"] = seg.Content[0].StartIndex, seg.Content[len(seg.Content)-1].EndIndex
		}
		if v := variantOf[id]; v != "" {
			e["variant"] = v
		}
		out = append(out, e)
		seen[id] = true
	}
	var extra []string
	for id := range variantOf {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(extra)
	for _, id := range extra {
		out = append(out, map[string]any{"segment_id": id, "variant": variantOf[id], "content_preview": ""})
	}
	return out
}

// segmentIDs maps DEFAULT / FIRST_PAGE_ONLY / EVEN_PAGE to the header or
// footer IDs in effect for the first section (its section style overrides
// the document style).
func segmentIDs(t *DocumentTab, kind string) map[string]string {
	fields := map[string]string{"DEFAULT": "default", "FIRST_PAGE_ONLY": "firstPage", "EVEN_PAGE": "evenPage"}
	suffix := "HeaderId"
	if kind == "footer" {
		suffix = "FooterId"
	}
	out := map[string]string{}
	var first map[string]any
	for _, e := range t.content() {
		if e.SectionBreak != nil {
			first = e.SectionBreak.SectionStyle
			break
		}
	}
	ds := t.DocumentStyle
	if ds == nil {
		ds = &DocumentStyle{}
	}
	fromStyle := map[string]string{
		"defaultHeaderId": ds.DefaultHeaderID, "firstPageHeaderId": ds.FirstPageHeaderID, "evenPageHeaderId": ds.EvenPageHeaderID,
		"defaultFooterId": ds.DefaultFooterID, "firstPageFooterId": ds.FirstPageFooterID, "evenPageFooterId": ds.EvenPageFooterID,
	}
	for v, prefix := range fields {
		field := prefix + suffix
		if s, ok := first[field].(string); ok && s != "" {
			out[v] = s
		} else if s := fromStyle[field]; s != "" {
			out[v] = s
		}
	}
	return out
}

// ---------------------------------------------------------------------------

type tableArgs struct {
	DocumentID string `json:"document_id"`
	TableIndex int    `json:"table_index"`
	TabID      string `json:"tab_id"`
}

// bodyTables returns the top-level tables of content.
func bodyTables(content []Element) []Element {
	var out []Element
	for _, e := range content {
		if e.Table != nil {
			out = append(out, e)
		}
	}
	return out
}

// cellInsertion is where text typed into an (empty) cell goes: the start of
// its first paragraph.
func cellInsertion(c TableCell) int {
	for _, e := range c.Content {
		if e.Paragraph != nil && len(e.Paragraph.Elements) > 0 {
			return e.Paragraph.Elements[0].StartIndex
		}
	}
	return c.StartIndex + 1
}

func (s *Service) debugTable(ctx context.Context, a tableArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	d, err := s.getDoc(ctx, id, structureFields, "")
	if err != nil {
		return nil, err
	}
	t, _, err := d.tabDoc(nonEmpty(a.TabID, urlTab))
	if err != nil {
		return nil, err
	}
	tables := bodyTables(t.content())
	if a.TableIndex < 0 || a.TableIndex >= len(tables) {
		return nil, userErr("table_index %d not found: the document body has %d table(s)", a.TableIndex, len(tables))
	}
	tb := tables[a.TableIndex]
	rows, cols := tableSize(tb.Table)
	var cells [][]map[string]any
	for r, row := range tb.Table.TableRows {
		var rc []map[string]any
		for c, cell := range row.TableCells {
			rc = append(rc, map[string]any{"row": r, "column": c, "start_index": cell.StartIndex, "end_index": cell.EndIndex,
				"insertion_index": cellInsertion(cell), "content": strings.TrimSuffix(cellText(cell), "\n")})
		}
		cells = append(cells, rc)
	}
	return map[string]any{
		"document_id": id, "url": docURL(id), "table_index": a.TableIndex,
		"rows": rows, "columns": cols, "start_index": tb.StartIndex, "end_index": tb.EndIndex,
		"cells": cells,
		"note":  "Inserting text into a cell shifts every later index: fill cells from the last one to the first.",
	}, nil
}
