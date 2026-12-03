package drive

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"unicode"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/bridge"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// Upload limits.
const (
	// maxURLUpload is Workspace.gs's limit for content it downloads from
	// file_url and uploads (WS_MAX_UPLOAD_BYTES: UrlFetchApp's 50 MB request
	// limit, multipart framing included).
	maxURLUpload = 49 << 20
	// maxInlineUpload is the most content or base64_content can carry. The
	// bytes travel base64-encoded (4/3 of their size) inside one request to
	// Apps Script, which is capped at bridge.MaxRPCRequestBytes (8 MiB of
	// JSON); 64 KiB are left for the file's metadata and the envelope. About
	// 6 MB, well inside the MCP endpoint's own request limit.
	maxInlineUpload = (bridge.MaxRPCRequestBytes - 64<<10) / 4 * 3
)

// inlineTooLarge is the error for content or base64_content over maxInlineUpload.
func inlineTooLarge(what string, n int64) error {
	return mcp.UserErr("%s is %s, over the %s limit for content sent inline (requests to Apps Script are capped at 8 MiB and the bytes travel "+
		"base64-encoded). Put the file at a public https:// URL and pass file_url instead (up to %s).",
		what, humanBytes(n), humanBytes(maxInlineUpload), humanBytes(maxURLUpload))
}

// base64Size is the decoded size of base64 text (data: prefix and whitespace
// ignored), without decoding it.
func base64Size(s string) int64 {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "data:") {
		if i := strings.Index(s, ";base64,"); i >= 0 {
			s = s[i+len(";base64,"):]
		}
	}
	var n int64
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n', '\f', '\v', '=':
		default:
			n++
		}
	}
	return n * 3 / 4
}

// uploadErr explains the bridge's size errors for an upload: Apps Script
// reports an oversized file_url download as a generic "too_large" error.
func uploadErr(err error, m *gapi.Media) error {
	var be bridge.Error
	if !errors.As(err, &be) {
		return err
	}
	msg := strings.ToLower(be.Msg)
	switch {
	case m.URL != "" && (strings.Contains(msg, "larger than") || strings.Contains(msg, "too large") || strings.Contains(msg, "exceeds")):
		return mcp.UserErr("the file at file_url is too large to upload: Apps Script can upload at most %s (UrlFetchApp's 50 MB request limit). "+
			"Upload it on the Google Drive website instead.", humanBytes(maxURLUpload))
	case m.URL == "" && strings.Contains(msg, "request to apps script is too large"):
		return mcp.UserErr("the upload (content plus file metadata) is too large to send inline: requests to Apps Script are capped at 8 MiB. "+
			"Put the file at a public https:// URL and pass file_url instead (up to %s), or shorten the description.", humanBytes(maxURLUpload))
	}
	return err
}

// createdFields are the fields returned for created or changed files.
const createdFields = "id,name,mimeType,size,webViewLink,parents,driveId,description,starred,trashed,shortcutDetails(targetId,targetMimeType)"

// contentSource is new file content: text, base64 bytes, or a URL Apps Script downloads.
type contentSource struct {
	Content       *string `json:"content"`
	Base64Content string  `json:"base64_content"`
	Base64SHA256  string  `json:"base64_sha256"`
	FileURL       string  `json:"file_url"`
}

func (c contentSource) count() int {
	n := 0
	if c.Content != nil {
		n++
	}
	if c.Base64Content != "" {
		n++
	}
	if c.FileURL != "" {
		n++
	}
	return n
}

func (c contentSource) check(required bool) error {
	switch n := c.count(); {
	case n == 0 && required:
		return mcp.UserErr("give the content as one of content (text), base64_content or file_url")
	case n > 1:
		return mcp.UserErr("give only one of content, base64_content or file_url")
	}
	if c.Base64SHA256 != "" && c.Base64Content == "" {
		return mcp.UserErr("base64_sha256 can only be used with base64_content")
	}
	// Sizes are checked before anything is sent.
	if c.Content != nil && len(*c.Content) > maxInlineUpload {
		return inlineTooLarge("content", int64(len(*c.Content)))
	}
	if c.Base64Content != "" {
		if n := base64Size(c.Base64Content); n > maxInlineUpload {
			return inlineTooLarge("base64_content", n)
		}
	}
	if c.FileURL != "" {
		u, err := url.Parse(strings.TrimSpace(c.FileURL))
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return mcp.UserErr("file_url must be a public https:// URL (Google's servers download it; local paths and http:// do not work)")
		}
	}
	return nil
}

// sourceName is the name used to detect the content format: the URL's file name or name.
func (c contentSource) sourceName(name string) string {
	if c.FileURL != "" {
		if u, err := url.Parse(c.FileURL); err == nil {
			if base := path.Base(u.Path); strings.Contains(base, ".") {
				return base
			}
		}
	}
	return name
}

// media builds the upload. mime may be "" for a URL (Apps Script then uses
// the download's Content-Type).
func (c contentSource) media(mime string) (*gapi.Media, error) {
	switch {
	case c.Content != nil:
		if len(*c.Content) > maxInlineUpload {
			return nil, inlineTooLarge("content", int64(len(*c.Content)))
		}
		return gapi.MediaBytes([]byte(*c.Content), orDefault(mime, "text/plain")), nil
	case c.Base64Content != "":
		data, err := decodeBase64(c.Base64Content)
		if err != nil {
			return nil, err
		}
		if len(data) > maxInlineUpload {
			return nil, inlineTooLarge("base64_content", int64(len(data)))
		}
		if want := strings.ToLower(strings.TrimSpace(c.Base64SHA256)); want != "" {
			sum := sha256.Sum256(data)
			if got := hex.EncodeToString(sum[:]); got != want {
				return nil, mcp.UserErr("base64_content does not match base64_sha256 (decoded SHA-256 is %s); the content was damaged, send it again", got)
			}
		}
		return gapi.MediaBytes(data, orDefault(mime, "application/octet-stream")), nil
	case c.FileURL != "":
		return &gapi.Media{URL: strings.TrimSpace(c.FileURL), MimeType: mime}, nil
	}
	return nil, mcp.UserErr("no content given")
}

func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "data:") {
		if i := strings.Index(s, ";base64,"); i >= 0 {
			s = s[i+len(";base64,"):]
		}
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, mcp.UserErr("base64_content is not valid base64")
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// extMimes maps file extensions to MIME types (a fixed table, so results do
// not depend on the operating system's MIME database).
var extMimes = map[string]string{
	".txt": "text/plain", ".text": "text/plain", ".md": "text/markdown", ".markdown": "text/markdown", ".csv": "text/csv",
	".tsv": "text/tab-separated-values", ".html": "text/html", ".htm": "text/html", ".css": "text/css", ".js": "text/javascript",
	".json": "application/json", ".xml": "application/xml", ".yaml": "application/x-yaml", ".yml": "application/x-yaml",
	".ics": "text/calendar", ".py": "text/x-python", ".go": "text/x-go", ".java": "text/x-java", ".c": "text/x-c", ".cpp": "text/x-c++",
	".tex": "text/x-tex", ".rtf": "application/rtf", ".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg",
	".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp", ".svg": "image/svg+xml", ".heic": "image/heic",
	".docx": mimeDocx, ".xlsx": mimeXlsx, ".pptx": mimePptx, ".doc": "application/msword", ".xls": "application/vnd.ms-excel",
	".ppt": "application/vnd.ms-powerpoint", ".odt": "application/vnd.oasis.opendocument.text",
	".ods": "application/vnd.oasis.opendocument.spreadsheet", ".odp": "application/vnd.oasis.opendocument.presentation",
	".epub": "application/epub+zip", ".zip": "application/zip", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".wav": "audio/wav",
	".mp4": "video/mp4", ".mov": "video/quicktime",
}

func mimeFromName(name string) string { return extMimes[strings.ToLower(path.Ext(name))] }

func createdResult(key string, f *file, extra map[string]any) map[string]any {
	out := map[string]any{key: true, "file": f.summary()}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// create_drive_file / create_drive_folder

type createFileArgs struct {
	FileName string `json:"file_name"`
	contentSource
	FileURLAlias     string `json:"fileUrl"`
	MimeType         string `json:"mime_type"`
	ContentMimeType  string `json:"content_mime_type"`
	FolderID         string `json:"folder_id"`
	Description      string `json:"description"`
	ShortcutTargetID string `json:"shortcut_target_id"`
}

func (s *Service) createFile(ctx context.Context, a createFileArgs) (any, error) {
	if err := ws.Need("file_name", a.FileName); err != nil {
		return nil, err
	}
	if a.FileURL == "" {
		a.FileURL = a.FileURLAlias
	} else if a.FileURLAlias != "" && a.FileURLAlias != a.FileURL {
		return nil, mcp.UserErr("give file_url or fileUrl, not both")
	}
	mime := strings.ToLower(strings.TrimSpace(a.MimeType))
	if cm := strings.ToLower(strings.TrimSpace(a.ContentMimeType)); cm != "" {
		if mime != "" && mime != cm {
			return nil, mcp.UserErr("mime_type and content_mime_type differ; give only mime_type")
		}
		mime = cm
	}
	if a.ShortcutTargetID != "" {
		return s.createShortcut(ctx, a)
	}
	switch {
	case mime == ws.MimeFolder:
		if a.count() > 0 {
			return nil, mcp.UserErr("a folder cannot have content; leave out content, base64_content and file_url")
		}
		return s.createFolder(ctx, createFolderArgs{FolderName: a.FileName, ParentFolderID: a.FolderID})
	case mime == ws.MimeShortcut:
		return nil, mcp.UserErr("to create a shortcut, give shortcut_target_id (the file or folder it points to)")
	case strings.HasPrefix(mime, googleAppsPrefix):
		if a.count() > 0 {
			return nil, mcp.UserErr("Google Docs, Sheets and Slides cannot be created from raw bytes here: use import_to_google_doc, import_to_google_sheets " +
				"or import_to_google_slides, which convert the content, or leave out the content to create an empty file")
		}
	default:
		if err := a.check(true); err != nil {
			return nil, err
		}
	}
	if err := a.check(false); err != nil {
		return nil, err
	}
	if mime == "" { // from the extension; else a URL's Content-Type decides
		mime = mimeFromName(a.FileName)
		if mime == "" && a.Content != nil {
			mime = "text/plain"
		}
	}
	folder, err := s.resolveFolder(ctx, "folder_id", a.FolderID)
	if err != nil {
		return nil, err
	}
	meta := map[string]any{"name": a.FileName, "parents": []string{folder.id}}
	if mime != "" {
		meta["mimeType"] = mime
	}
	if a.Description != "" {
		meta["description"] = a.Description
	}
	q := gapi.Q("supportsAllDrives", "true", "fields", createdFields)
	hdr := keyHeaders(folder)
	var f file
	if a.count() == 0 { // an empty Google Doc/Sheet/... (metadata only)
		if err := s.call(ctx, &gapi.Request{API: gapi.Drive, Method: "POST", Path: "/files", Query: q, Body: meta, Headers: hdr}, &f); err != nil {
			return nil, keyedNotFound(err, folder, hdr)
		}
		return createdResult("created", &f, nil), nil
	}
	media, err := a.media(mime)
	if err != nil {
		return nil, err
	}
	if err := s.call(ctx, &gapi.Request{API: gapi.DriveUpload, Method: "POST", Path: "/files", Query: q, Body: meta, Media: media, Headers: hdr}, &f); err != nil {
		return nil, keyedNotFound(uploadErr(err, media), folder, hdr)
	}
	return createdResult("created", &f, nil), nil
}

func (s *Service) createShortcut(ctx context.Context, a createFileArgs) (any, error) {
	if a.count() > 0 || a.Base64SHA256 != "" {
		return nil, mcp.UserErr("a shortcut has no content; leave out content, base64_content and file_url")
	}
	if m := strings.TrimSpace(a.MimeType); m != "" && m != ws.MimeShortcut {
		return nil, mcp.UserErr("leave out mime_type when creating a shortcut")
	}
	target, err := parseRef("shortcut_target_id", a.ShortcutTargetID)
	if err != nil {
		return nil, err
	}
	folder, err := s.resolveFolder(ctx, "folder_id", a.FolderID)
	if err != nil {
		return nil, err
	}
	meta := map[string]any{"name": a.FileName, "parents": []string{folder.id}, "mimeType": ws.MimeShortcut,
		"shortcutDetails": map[string]any{"targetId": target.id}}
	hdr := keyHeaders(target, folder)
	var f file
	req := &gapi.Request{API: gapi.Drive, Method: "POST", Path: "/files", Query: gapi.Q("supportsAllDrives", "true", "fields", createdFields), Body: meta, Headers: hdr}
	if err := s.call(ctx, req, &f); err != nil {
		return nil, keyedNotFound(err, target, hdr)
	}
	return createdResult("created", &f, nil), nil
}

type createFolderArgs struct {
	FolderName     string `json:"folder_name"`
	ParentFolderID string `json:"parent_folder_id"`
}

func (s *Service) createFolder(ctx context.Context, a createFolderArgs) (any, error) {
	if err := ws.Need("folder_name", a.FolderName); err != nil {
		return nil, err
	}
	parent, err := s.resolveFolder(ctx, "parent_folder_id", a.ParentFolderID)
	if err != nil {
		return nil, err
	}
	var f file
	body := map[string]any{"name": a.FolderName, "mimeType": ws.MimeFolder, "parents": []string{parent.id}}
	hdr := keyHeaders(parent)
	req := &gapi.Request{API: gapi.Drive, Method: "POST", Path: "/files", Query: gapi.Q("supportsAllDrives", "true", "fields", createdFields), Body: body, Headers: hdr}
	if err := s.call(ctx, req, &f); err != nil {
		return nil, keyedNotFound(err, parent, hdr)
	}
	return createdResult("created", &f, nil), nil
}

// ---------------------------------------------------------------------------
// import_to_google_doc / _sheets / _slides

type importFormat struct{ ext, mime string }

type importKind struct {
	tool, label, idKey, target string
	formats                    []importFormat
	text                       bool // accepts text content
}

var (
	importDoc = importKind{tool: "import_to_google_doc", label: "Google Doc", idKey: "document_id", target: ws.MimeDoc, text: true,
		formats: []importFormat{{"md", "text/markdown"}, {"markdown", "text/markdown"}, {"txt", "text/plain"}, {"text", "text/plain"},
			{"html", "text/html"}, {"htm", "text/html"}, {"docx", mimeDocx}, {"doc", "application/msword"}, {"rtf", "application/rtf"},
			{"odt", "application/vnd.oasis.opendocument.text"}}}
	importSheets = importKind{tool: "import_to_google_sheets", label: "Google Sheets spreadsheet", idKey: "spreadsheet_id", target: ws.MimeSheet, text: true,
		formats: []importFormat{{"csv", "text/csv"}, {"tsv", "text/tab-separated-values"}, {"xlsx", mimeXlsx}, {"xls", "application/vnd.ms-excel"},
			{"ods", "application/vnd.oasis.opendocument.spreadsheet"}}}
	importSlides = importKind{tool: "import_to_google_slides", label: "Google Slides presentation", idKey: "presentation_id", target: ws.MimeSlides,
		formats: []importFormat{{"pptx", mimePptx}, {"ppt", "application/vnd.ms-powerpoint"}, {"odp", "application/vnd.oasis.opendocument.presentation"}}}
)

func (k importKind) names() string {
	var out []string
	for _, f := range k.formats {
		out = append(out, f.ext)
	}
	return strings.Join(out, ", ")
}

func (k importKind) byExt(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	for _, f := range k.formats {
		if f.ext == ext {
			return f.mime
		}
	}
	return ""
}

func textFormat(mime string) bool {
	return strings.HasPrefix(mime, "text/") || mime == "application/rtf"
}

// sourceMime works out the MIME type of the uploaded source (Drive converts
// from it). It returns "" for a URL whose type only the download can tell.
func (k importKind) sourceMime(src contentSource, format, name string) (string, error) {
	if format = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(format), ".")); format != "" {
		for _, f := range k.formats {
			if f.ext == format || f.mime == format {
				return f.mime, nil
			}
		}
		return "", mcp.UserErr("%s cannot import source_format %q; supported: %s", k.tool, format, k.names())
	}
	if m := k.byExt(src.sourceName(name)); m != "" {
		return m, nil
	}
	if m := k.byExt(name); m != "" {
		return m, nil
	}
	switch {
	case src.Content != nil && k.target == ws.MimeDoc:
		c := *src.Content
		if strings.HasPrefix(strings.TrimSpace(c), "#") || strings.Contains(c, "```") || strings.Contains(c, "**") || strings.Contains(c, "\n- ") {
			return "text/markdown", nil
		}
		if strings.Contains(c, "</") && strings.Contains(c, ">") {
			return "text/html", nil
		}
		return "text/plain", nil
	case src.Content != nil && k.target == ws.MimeSheet:
		first, _, _ := strings.Cut(*src.Content, "\n")
		if strings.Contains(first, "\t") && !strings.Contains(first, ",") {
			return "text/tab-separated-values", nil
		}
		return "text/csv", nil
	case src.FileURL != "":
		return "", nil
	}
	return "", mcp.UserErr("set source_format (one of %s) or give file_name an extension so Google Drive knows how to convert the file", k.names())
}

// googleName drops a known source extension: "Notes.md" becomes "Notes".
func (k importKind) googleName(name string) string {
	if k.byExt(name) != "" {
		return strings.TrimSuffix(name, path.Ext(name))
	}
	return name
}

func (s *Service) importTool(k importKind) ws.Tool {
	contentProp, binaryHelp := "", "Word, ODT or RTF"
	switch k.target {
	case ws.MimeDoc:
		contentProp = `"content":{"type":"string","description":"Text to import (up to about 6 MB): Markdown (headings, lists, bold, tables), HTML or plain text"},`
	case ws.MimeSheet:
		contentProp = `"content":{"type":"string","description":"CSV or TSV text to import (up to about 6 MB)"},`
		binaryHelp = "Excel or ODS"
	default:
		binaryHelp = "PowerPoint or ODP"
	}
	desc := map[string]string{
		ws.MimeDoc:    "Create a Google Doc by importing Markdown, HTML, plain text, Word (.docx/.doc), RTF or ODT: Google Drive converts it, keeping headings, lists, bold, links and tables. ",
		ws.MimeSheet:  "Create a Google Sheets spreadsheet by importing CSV, TSV, Excel (.xlsx/.xls) or ODS: Google Drive converts it, keeping sheets and values. ",
		ws.MimeSlides: "Create a Google Slides presentation by importing PowerPoint (.pptx/.ppt) or ODP: Google Drive converts it, keeping slides, layouts, text and images. ",
	}[k.target]
	return ws.Tool{
		Name: k.tool, Title: "Import to " + k.label, Tier: ws.Core, Kind: ws.Write,
		Description: desc + "Give the source as " + map[bool]string{true: "content (text) or ", false: ""}[k.text] +
			"base64_content (binary " + binaryHelp + " bytes), up to about 6 MB, or file_url (a public https:// URL Apps Script downloads, up to 49 MB: use it for larger files). " +
			"The format comes from source_format, else the file name's extension. This creates a file in the user's Drive; only use it when the user asked.",
		Schema: `{"type":"object","properties":{
			"file_name":{"type":"string","description":"Name of the new file; a source extension (e.g. .md, .csv, .pptx) sets the format and is dropped from the name"},
			` + contentProp + `
			"base64_content":{"type":"string","description":"Source file bytes as base64 (` + binaryHelp + `; up to about 6 MB decoded)"},
			"base64_sha256":{"type":"string","description":"Optional hex SHA-256 of the decoded base64_content"},
			"file_url":{"type":"string","description":"Public https:// URL to download the source from (up to 49 MB)"},
			"source_format":{"type":"string","enum":` + formatEnum(k) + `,"description":"Source format (default: from the file name or URL)"},
			"folder_id":{"type":"string","description":"Folder ID or URL for the new file (default root = My Drive)"}},
			"required":["file_name"],"additionalProperties":false}`,
		Run: ws.Handler(func(ctx context.Context, a importArgs) (any, error) { return s.importFile(ctx, k, a) }),
	}
}

func formatEnum(k importKind) string {
	var parts []string
	for _, f := range k.formats {
		parts = append(parts, `"`+f.ext+`"`)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

type importArgs struct {
	FileName string `json:"file_name"`
	contentSource
	SourceFormat string `json:"source_format"`
	FolderID     string `json:"folder_id"`
}

func (s *Service) importFile(ctx context.Context, k importKind, a importArgs) (any, error) {
	if err := ws.Need("file_name", a.FileName); err != nil {
		return nil, err
	}
	if a.Content != nil && !k.text {
		return nil, mcp.UserErr("%s takes no text content; give base64_content or file_url", k.tool)
	}
	if err := a.check(true); err != nil {
		return nil, err
	}
	srcMime, err := k.sourceMime(a.contentSource, a.SourceFormat, a.FileName)
	if err != nil {
		return nil, err
	}
	if a.Content != nil && !textFormat(srcMime) {
		return nil, mcp.UserErr("content only works for text formats, but the source is %s (binary): give base64_content or file_url instead", srcMime)
	}
	folder, err := s.resolveFolder(ctx, "folder_id", a.FolderID)
	if err != nil {
		return nil, err
	}
	media, err := a.media(srcMime)
	if err != nil {
		return nil, err
	}
	name := k.googleName(a.FileName)
	meta := map[string]any{"name": name, "mimeType": k.target, "parents": []string{folder.id}}
	hdr := keyHeaders(folder)
	var f file
	req := &gapi.Request{API: gapi.DriveUpload, Method: "POST", Path: "/files", Query: gapi.Q("supportsAllDrives", "true", "fields", createdFields),
		Body: meta, Media: media, Headers: hdr}
	if err := s.call(ctx, req, &f); err != nil {
		return nil, keyedNotFound(uploadErr(err, media), folder, hdr)
	}
	extra := map[string]any{k.idKey: f.ID, "source_format": orDefault(srcMime, "from the download's Content-Type")}
	if f.MimeType != k.target {
		extra["warning"] = fmt.Sprintf("Google Drive stored the file as %s instead of converting it to a %s; check the source format.", f.MimeType, k.label)
	}
	return createdResult("imported", &f, extra), nil
}

// ---------------------------------------------------------------------------
// copy_drive_file

type copyArgs struct {
	FileID         string `json:"file_id"`
	NewName        string `json:"new_name"`
	ParentFolderID string `json:"parent_folder_id"`
}

func (s *Service) copyFile(ctx context.Context, a copyArgs) (any, error) {
	ref, err := parseRef("file_id", a.FileID)
	if err != nil {
		return nil, err
	}
	// The file and the destination folder in one round trip.
	refs := []itemRef{ref}
	parent := ws.IDFromURL(a.ParentFolderID)
	if parent != "" && !isRoot(parent) {
		pref, err := parseRef("parent_folder_id", a.ParentFolderID)
		if err != nil {
			return nil, err
		}
		refs = append(refs, pref)
	}
	files, err := s.getMany(ctx, baseFields, refs...)
	if err != nil {
		return nil, err
	}
	src, srcRef := files[0], ref
	if src.isShortcut() {
		if src, err = s.resolve(ctx, "file_id", a.FileID, "", true); err != nil {
			return nil, err
		}
		srcRef = src.ref() // the target, with the key its shortcut carries
	}
	if src.MimeType == ws.MimeFolder {
		return nil, mcp.UserErr("%q is a folder; Google Drive cannot copy folders (create a folder and copy the files into it)", src.Name)
	}
	body := map[string]any{}
	if a.NewName != "" {
		body["name"] = a.NewName
	}
	keyed := []itemRef{srcRef}
	switch {
	case len(files) > 1:
		folder, err := folderTarget("parent_folder_id", files[1])
		if err != nil {
			return nil, err
		}
		body["parents"] = []string{folder.id}
		keyed = append(keyed, folder)
	case isRoot(parent) && parent != "":
		body["parents"] = []string{"root"}
	}
	hdr := keyHeaders(keyed...)
	var f file
	req := &gapi.Request{API: gapi.Drive, Method: "POST", Path: gapi.Path("/files/%s/copy", src.ID), Query: gapi.Q("supportsAllDrives", "true", "fields", createdFields),
		Body: body, Headers: hdr}
	if err := s.call(ctx, req, &f); err != nil {
		return nil, keyedNotFound(err, srcRef, hdr)
	}
	return createdResult("copied", &f, map[string]any{"original_file_id": src.ID, "original_name": src.Name}), nil
}

// ---------------------------------------------------------------------------
// delete_drive_file

type deleteArgs struct {
	FileID    string `json:"file_id"`
	Permanent bool   `json:"permanent"`
}

func (s *Service) deleteFile(ctx context.Context, a deleteArgs) (any, error) {
	ref, err := parseRef("file_id", a.FileID)
	if err != nil {
		return nil, err
	}
	hdr := keyHeaders(ref)
	if a.Permanent {
		if _, err := s.API.Do(ctx, &gapi.Request{API: gapi.Drive, Method: "DELETE", Path: filePath(ref.id), Query: gapi.Q("supportsAllDrives", "true"), Headers: hdr}); err != nil {
			return nil, keyedNotFound(err, ref, hdr)
		}
		return map[string]any{"deleted": true, "permanent": true, "file_id": ref.id}, nil
	}
	var f file
	req := &gapi.Request{API: gapi.Drive, Method: "PATCH", Path: filePath(ref.id), Query: gapi.Q("supportsAllDrives", "true", "fields", createdFields),
		Body: map[string]any{"trashed": true}, Headers: hdr}
	if err := s.call(ctx, req, &f); err != nil {
		return nil, keyedNotFound(err, ref, hdr)
	}
	return map[string]any{"trashed": true, "file": f.summary(),
		"note": "Moved to the trash; restore it with update_drive_file trashed=false within 30 days."}, nil
}
