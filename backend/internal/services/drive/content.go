package drive

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const (
	mimeDocx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	mimeXlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	mimePptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

// readFields are the metadata get_drive_file_content needs (with baseFields).
const readFields = "size,webViewLink,version,modifiedTime,capabilities(canDownload)"

// ---------------------------------------------------------------------------
// Downloads

// acquire takes a download/conversion slot (shared with Gmail attachments).
func (s *Service) acquire(ctx context.Context) (func(), error) {
	wait := s.Cfg.AttachmentFetchTimeout
	if wait <= 0 {
		wait = 40 * time.Second
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, mcp.UserErr("other files are being downloaded right now; try again in a moment")
	}
}

// fetch downloads raw bytes (alt=media or an export) within the fetch timeout.
func (s *Service) fetch(ctx context.Context, f *file, path string, q url.Values) ([]byte, error) {
	fctx := ctx
	if t := s.Cfg.AttachmentFetchTimeout; t > 0 {
		var cancel context.CancelFunc
		fctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}
	hdr := keyHeaders(f.ref())
	resp, err := s.API.Do(fctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: path, Query: q, Download: true, Headers: hdr})
	if err != nil {
		var ufe mcp.UserFacingError
		if !errors.As(err, &ufe) && fctx.Err() != nil && ctx.Err() == nil {
			return nil, mcp.UserErr("Google Drive did not deliver %q within %s; try again", f.Name, s.Cfg.AttachmentFetchTimeout)
		}
		return nil, keyedNotFound(err, f.ref(), hdr)
	}
	return resp.Data, nil
}

// download returns a binary file's bytes, refusing files over the size limit.
func (s *Service) download(ctx context.Context, f *file) ([]byte, error) {
	if err := s.checkSize(f); err != nil {
		return nil, err
	}
	return s.fetch(ctx, f, filePath(f.ID), gapi.Q("alt", "media", "supportsAllDrives", "true"))
}

func (s *Service) checkSize(f *file) error {
	limit := s.Cfg.AttachmentMaxBytes
	if n := sizeOf(f); limit > 0 && n > limit {
		where := ""
		if f.WebViewLink != "" {
			where = ": " + f.WebViewLink
		}
		return mcp.UserErr("%q is %s, over this server's %s limit for reading files (ATTACHMENT_MAX_BYTES); open it in Google Drive instead%s",
			f.Name, humanBytes(n), humanBytes(limit), where)
	}
	return nil
}

// export downloads a Google Docs/Sheets/Slides/Drawings file converted to mime.
func (s *Service) export(ctx context.Context, f *file, mime string) ([]byte, error) {
	return s.fetch(ctx, f, gapi.Path("/files/%s/export", f.ID), gapi.Q("mimeType", mime))
}

// convert turns downloaded bytes into text or images within the convert timeout.
func (s *Service) convert(ctx context.Context, f *file, data []byte, name, mime string) (*convert.Result, error) {
	t := s.Cfg.AttachmentConvertTimeout
	if t <= 0 {
		t = 15 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, t)
	defer cancel()
	res, err := s.Conv.Convert(cctx, data, name, mime)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, mcp.UserErr("reading %q took longer than %s; open it in Google Drive instead: %s", f.Name, t, f.WebViewLink)
		}
		return nil, err
	}
	return res, nil
}

func exportedText(data []byte) string {
	return strings.TrimRight(strings.TrimPrefix(strings.ToValidUTF8(string(data), "\uFFFD"), "\uFEFF"), " \t\r\n")
}

// Google Docs' Markdown export embeds images as base64 data URIs.
var dataImageRE = regexp.MustCompile(`data:image/[A-Za-z0-9.+-]+;base64,[A-Za-z0-9+/=]+`)

// readContent downloads (or exports) a file and turns it into text and images.
// exportedAs names the export format for Google files.
func (s *Service) readContent(ctx context.Context, f *file) (res *convert.Result, exportedAs string, size int, err error) {
	unsupported := func(note string) (*convert.Result, string, int, error) {
		return &convert.Result{Kind: "unsupported", Notes: []string{note}}, "", 0, nil
	}
	switch {
	case f.MimeType == ws.MimeFolder:
		return nil, "", 0, mcp.UserErr("%q is a folder; use list_drive_items with folder_id %s to see what is in it", f.Name, f.ID)
	case f.MimeType == ws.MimeForm:
		return unsupported("This is a Google Form: read its questions with get_form and its answers with list_form_responses (form_id " + f.ID + ").")
	case f.MimeType == ws.MimeShortcut:
		return unsupported("This shortcut's target could not be opened.")
	case f.isGoogleType() && f.MimeType != ws.MimeDoc && f.MimeType != ws.MimeSheet && f.MimeType != ws.MimeSlides && f.MimeType != ws.MimeDrawing:
		return unsupported("Google Drive cannot export this kind of Google file (" + f.MimeType + ") as text; open it in the browser: " + f.WebViewLink)
	case strings.HasPrefix(f.MimeType, "audio/") || strings.HasPrefix(f.MimeType, "video/"):
		return unsupported("Audio and video files cannot be read here; open it in Google Drive instead: " + f.WebViewLink)
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return nil, "", 0, err
	}
	defer release()

	switch f.MimeType {
	case ws.MimeDoc:
		exportedAs = "text/markdown"
		data, err := s.export(ctx, f, exportedAs)
		if gapi.StatusOf(err) == 400 { // older export backends: plain text
			exportedAs = "text/plain"
			data, err = s.export(ctx, f, exportedAs)
		}
		if err != nil {
			return nil, "", 0, err
		}
		text := exportedText(data)
		res = &convert.Result{Kind: "markdown", Text: text}
		if exportedAs == "text/plain" {
			res.Kind = "text"
		}
		if n := len(dataImageRE.FindAllStringIndex(text, -1)); n > 0 {
			res.Text = dataImageRE.ReplaceAllString(text, "(embedded image omitted)")
			res.Notes = append(res.Notes, "The document's images are not included.")
		}
		return res, exportedAs, len(data), nil
	case ws.MimeSheet:
		data, err := s.export(ctx, f, "text/csv")
		if err != nil {
			return nil, "", 0, err
		}
		return &convert.Result{Kind: "csv", Text: exportedText(data), Notes: []string{
			"Only the first sheet (tab) is exported as CSV. Use read_sheet_values with the spreadsheet ID and a range like 'Sheet2!A1:Z100' for other sheets, formulas or exact cell values.",
		}}, "text/csv", len(data), nil
	case ws.MimeSlides:
		data, err := s.export(ctx, f, "text/plain")
		if err != nil {
			return nil, "", 0, err
		}
		return &convert.Result{Kind: "text", Text: exportedText(data)}, "text/plain", len(data), nil
	case ws.MimeDrawing:
		data, err := s.export(ctx, f, "image/png")
		if err != nil {
			return nil, "", 0, err
		}
		res, err := s.convert(ctx, f, data, f.Name+".png", "image/png")
		if err != nil {
			return nil, "", 0, err
		}
		return res, "image/png", len(data), nil
	}

	data, err := s.download(ctx, f)
	if err != nil {
		return nil, "", 0, err
	}
	res, err = s.convert(ctx, f, data, f.Name, f.MimeType)
	if err != nil {
		return nil, "", 0, err
	}
	return res, "", len(data), nil
}

func resourceURI(id string) string { return resourcePrefix + url.PathEscape(id) }

type contentArgs struct {
	FileID      string `json:"file_id"`
	Offset      int    `json:"offset"`
	MaxChars    int    `json:"max_chars"`
	FullContent bool   `json:"full_content"`
}

func (s *Service) getFileContent(ctx context.Context, raw json.RawMessage) (any, error) {
	var a contentArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := mcp.DecodeArgs(raw, &a); err != nil {
			return nil, err
		}
	}
	if a.Offset < 0 {
		return nil, mcp.UserErr("offset must not be negative")
	}
	maxChars := ws.Clamp(a.MaxChars, 40000, 1000, 200000)
	if a.FullContent {
		maxChars = 200000
	}
	f, err := s.resolve(ctx, "file_id", a.FileID, readFields, true)
	if err != nil {
		return nil, err
	}
	conv, exportedAs, size, err := s.readContent(ctx, f)
	if err != nil {
		return nil, err
	}

	meta := map[string]any{"file_id": f.ID, "name": f.Name, "mime_type": f.MimeType, "format": conv.Kind, "resource_uri": resourceURI(f.ID)}
	if f.WebViewLink != "" {
		meta["url"] = f.WebViewLink
	}
	if f.via != "" {
		meta["opened_via_shortcut"] = f.via
	}
	if exportedAs != "" {
		meta["exported_as"] = exportedAs
	}
	if f.Version != "" {
		meta["version"] = f.Version
	}
	if f.ModifiedTime != "" {
		meta["modified_time"] = f.ModifiedTime
	}
	if size > 0 {
		meta["size_bytes"] = size
	}
	if conv.Pages > 0 {
		meta["pages"] = conv.Pages
	}
	notes := append([]string(nil), conv.Notes...)
	content := []mcp.ToolContent{{Type: "text"}}
	if conv.Text != "" {
		text, pm, err := ws.Page(conv.Text, a.Offset, maxChars)
		if err != nil {
			return nil, err
		}
		for k, v := range pm {
			meta[k] = v
		}
		content = append(content, mcp.ToolContent{Type: "text", Text: text})
	} else if a.Offset > 0 {
		return nil, mcp.UserErr("this file has no text to continue")
	}
	if a.Offset == 0 && len(conv.Images) > 0 {
		var labels []string
		for _, img := range conv.Images {
			content = append(content, mcp.ToolContent{Type: "image", MimeType: img.MimeType, Data: base64.StdEncoding.EncodeToString(img.Data)})
			if img.Label != "" {
				labels = append(labels, img.Label)
			}
		}
		if len(labels) > 0 {
			meta["images"] = labels
		}
		notes = append(notes, "The image is attached as MCP image content. Some clients (ChatGPT) do not pass MCP images to the model: "+
			"if you cannot see it, tell the user briefly that this app cannot show you images and give them the url to open it.")
	}
	if conv.Text == "" && len(conv.Images) == 0 && len(conv.Notes) == 0 {
		notes = append(notes, "The file contains no readable text.")
	}
	if len(notes) > 0 {
		meta["notes"] = notes
	}
	text, err := mcp.JSONText(meta)
	if err != nil {
		return nil, err
	}
	content[0].Text = text
	return mcp.ToolResult{Content: content}, nil
}

// ---------------------------------------------------------------------------
// Download links

// exportFormatNames maps export MIME types to short format names.
var exportFormatNames = map[string]string{
	"application/pdf": "pdf", mimeDocx: "docx", mimeXlsx: "xlsx", mimePptx: "pptx",
	"application/vnd.oasis.opendocument.text":           "odt",
	"application/vnd.oasis.opendocument.spreadsheet":    "ods",
	"application/x-vnd.oasis.opendocument.spreadsheet":  "ods",
	"application/vnd.oasis.opendocument.presentation":   "odp",
	"application/x-vnd.oasis.opendocument.presentation": "odp",
	"application/rtf": "rtf", "text/plain": "txt", "text/html": "html", "application/zip": "zip",
	"application/epub+zip": "epub", "text/markdown": "md", "text/x-markdown": "md", "text/csv": "csv",
	"text/tab-separated-values": "tsv", "image/png": "png", "image/jpeg": "jpg", "image/svg+xml": "svg",
	"application/vnd.google-apps.script+json": "json",
}

var formatAliases = map[string]string{"jpeg": "jpg", "markdown": "md", "text": "txt", "htm": "html", "excel": "xlsx", "word": "docx", "powerpoint": "pptx"}

var defaultExport = map[string]string{ws.MimeDoc: "pdf", ws.MimeSheet: "xlsx", ws.MimeSlides: "pdf", ws.MimeDrawing: "png"}

type downloadArgs struct {
	FileID       string `json:"file_id"`
	ExportFormat string `json:"export_format"`
}

func (s *Service) getDownloadURL(ctx context.Context, a downloadArgs) (any, error) {
	f, err := s.resolve(ctx, "file_id", a.FileID, "size,webViewLink,webContentLink,exportLinks,capabilities(canDownload)", true)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"file_id": f.ID, "name": f.Name, "mime_type": f.MimeType, "resource_uri": resourceURI(f.ID)}
	if f.WebViewLink != "" {
		out["view_url"] = f.WebViewLink
	}
	if f.via != "" {
		out["opened_via_shortcut"] = f.via
	}
	if n := sizeOf(f); n > 0 {
		out["size_bytes"] = n
	}
	var notes []string
	want := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(a.ExportFormat), "."))
	if alias := formatAliases[want]; alias != "" {
		want = alias
	}
	if f.isGoogleType() {
		type format struct {
			Format   string `json:"format"`
			MimeType string `json:"mime_type"`
			URL      string `json:"url"`
		}
		var formats []format
		for mime, link := range f.ExportLinks {
			name := exportFormatNames[mime]
			if name == "" {
				name = mime
			}
			formats = append(formats, format{name, mime, link})
		}
		sort.Slice(formats, func(i, j int) bool {
			return formats[i].Format+formats[i].MimeType < formats[j].Format+formats[j].MimeType
		})
		if len(formats) == 0 {
			if want != "" {
				return nil, mcp.UserErr("Google Drive offers no export formats for this file (%s)", f.MimeType)
			}
			notes = append(notes, "Google Drive offers no download for this kind of file; open view_url instead.")
		} else {
			pick := want
			if pick == "" {
				pick = defaultExport[f.MimeType]
			}
			chosen := -1
			for i, x := range formats {
				if x.Format == pick || x.MimeType == pick {
					chosen = i
					break
				}
			}
			if chosen < 0 && want != "" {
				var names []string
				for _, x := range formats {
					names = append(names, x.Format)
				}
				return nil, mcp.UserErr("export_format %q is not available for this file; choose one of: %s", a.ExportFormat, strings.Join(names, ", "))
			}
			if chosen < 0 {
				chosen = 0
			}
			out["download_url"] = formats[chosen].URL
			out["download_format"] = formats[chosen].Format
			out["download_mime_type"] = formats[chosen].MimeType
			out["export_formats"] = formats
			notes = append(notes, "Export links work in a browser signed in to a Google account that can open the file; they are not public links.")
		}
	} else {
		if want != "" {
			notes = append(notes, "export_format only applies to Google Docs, Sheets, Slides and Drawings; this file downloads in its own format.")
		}
		if f.WebContentLink != "" {
			out["download_url"] = f.WebContentLink
		} else {
			notes = append(notes, "Google Drive gave no direct download link for this file; open view_url instead.")
		}
		if limit := s.Cfg.AttachmentMaxBytes; limit > 0 && sizeOf(f) <= limit {
			notes = append(notes, "MCP clients can also fetch the original bytes through resource_uri.")
		}
	}
	if f.Capabilities != nil {
		if can, ok := f.Capabilities["canDownload"]; ok && !can {
			notes = append(notes, "Downloading, printing and copying are disabled for this file for the user.")
		}
	}
	if len(notes) > 0 {
		out["notes"] = notes
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// gdrive://file/{file_id} resources

const resourcePrefix = "gdrive://file/"

type resourceProvider struct{ svc *Service }

func (p *resourceProvider) SchemePrefix() string { return resourcePrefix }

func (p *resourceProvider) Template() mcp.ResourceTemplate {
	return mcp.ResourceTemplate{
		URITemplate: resourcePrefix + "{file_id}",
		Name:        "drive-file",
		Title:       "Google Drive file",
		Description: "A Google Drive file, downloaded on demand: Google Docs as Markdown, Sheets as CSV (first sheet), Slides as text, " +
			"other files as their original bytes (text files as text). file_id comes from search_drive_files or list_drive_items.",
	}
}

func (p *resourceProvider) List(context.Context) ([]mcp.Resource, error) { return nil, nil }

func textLike(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	return strings.HasPrefix(mime, "text/") || strings.HasSuffix(mime, "+json") || strings.HasSuffix(mime, "+xml") ||
		mime == "application/json" || mime == "application/xml" || mime == "application/javascript" || mime == "application/x-yaml"
}

func (p *resourceProvider) Read(ctx context.Context, uri string) (*mcp.ResourceReadResult, error) {
	rest, ok := strings.CutPrefix(uri, resourcePrefix)
	id, err := url.PathUnescape(rest)
	if !ok || err != nil || ws.CheckID("file_id", id) != nil {
		return nil, mcp.ErrResourceNotFound
	}
	s := p.svc
	f, err := s.resolve(ctx, "file_id", id, readFields, true)
	if err != nil {
		if gapi.IsNotFound(err) {
			return nil, mcp.ErrResourceNotFound
		}
		return nil, err
	}
	item := mcp.ResourceItem{URI: uri}
	export := map[string]string{ws.MimeDoc: "text/markdown", ws.MimeSheet: "text/csv", ws.MimeSlides: "text/plain", ws.MimeDrawing: "image/png"}[f.MimeType]
	if f.isGoogleType() && export == "" {
		return nil, mcp.UserErr("%q (%s) cannot be downloaded as a file", f.Name, f.MimeType)
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	var data []byte
	if export != "" {
		data, err = s.export(ctx, f, export)
		if gapi.StatusOf(err) == 400 && export == "text/markdown" {
			export = "text/plain"
			data, err = s.export(ctx, f, export)
		}
		item.MimeType = export
	} else {
		data, err = s.download(ctx, f)
		item.MimeType = f.MimeType
	}
	if err != nil {
		return nil, err
	}
	if item.MimeType == "" {
		item.MimeType = "application/octet-stream"
	}
	if textLike(item.MimeType) && utf8.Valid(data) {
		item.Text = strings.TrimPrefix(string(data), "\uFEFF")
	} else {
		item.Blob = base64.StdEncoding.EncodeToString(data)
	}
	if item.Text == "" && item.Blob == "" {
		item = emptyResourceItem(uri, f, item.MimeType)
	}
	return &mcp.ResourceReadResult{Contents: []mcp.ResourceItem{item}}, nil
}

// emptyResourceItem stands for a file with no content. MCP resource contents
// need a "text" or a "blob" field, and mcp.ResourceItem leaves out empty
// strings, so an empty file cannot be sent as text "" (or blob ""); it becomes
// a short text/plain notice instead (marked as such, so it is not mistaken for
// the file's bytes).
func emptyResourceItem(uri string, f *file, mime string) mcp.ResourceItem {
	return mcp.ResourceItem{URI: uri, MimeType: "text/plain",
		Text: fmt.Sprintf("[empty file: %q (%s) has no content, 0 bytes]", f.Name, mime)}
}
