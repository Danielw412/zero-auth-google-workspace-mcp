package drive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const googleAppsPrefix = "application/vnd.google-apps."

// file is a Drive file resource with the fields beyond ws.File the tools use.
type file struct {
	ws.File
	Version                      string            `json:"version,omitempty"`
	WritersCanShare              *bool             `json:"writersCanShare,omitempty"`
	CopyRequiresWriterPermission *bool             `json:"copyRequiresWriterPermission,omitempty"`
	Properties                   map[string]string `json:"properties,omitempty"`
	Permissions                  []permission      `json:"permissions,omitempty"`
	SharingUser                  *ws.Person        `json:"sharingUser,omitempty"`
	LastModifyingUser            *ws.Person        `json:"lastModifyingUser,omitempty"`

	via       string // the shortcut ID this file was reached through
	key       string // resource key the file was reached with ("" = none)
	targetKey string // a shortcut's shortcutDetails.targetResourceKey
}

// ref names the file with the resource key it was reached with, for follow-up
// requests about it.
func (f *file) ref() itemRef { return itemRef{id: f.ID, key: f.key} }

func (f *file) isShortcut() bool { return f.MimeType == ws.MimeShortcut }

func (f *file) isGoogleType() bool { return strings.HasPrefix(f.MimeType, googleAppsPrefix) }

// summary is the compact description used in tool output.
func (f *file) summary() map[string]any {
	m := f.File.Summary()
	if f.CreatedTime != "" {
		m["created_time"] = f.CreatedTime
	}
	if f.LastModifyingUser != nil {
		if p := personText(f.LastModifyingUser); p != "" {
			m["last_modified_by"] = p
		}
	}
	if f.via != "" {
		m["opened_via_shortcut"] = f.via
	}
	return m
}

func personText(p *ws.Person) string {
	if p == nil {
		return ""
	}
	if p.EmailAddress == "" {
		return p.DisplayName
	}
	if p.DisplayName == "" {
		return p.EmailAddress
	}
	return p.DisplayName + " <" + p.EmailAddress + ">"
}

// baseFields are always requested so shortcuts can be followed.
const baseFields = "id,name,mimeType,parents,shortcutDetails(targetId,targetMimeType,targetResourceKey)"

func filePath(id string) string { return gapi.Path("/files/%s", id) }

func fileQuery(fields string) url.Values {
	return gapi.Q("fields", fields, "supportsAllDrives", "true")
}

// ---------------------------------------------------------------------------
// Item references and resource keys
//
// Files shared by link before 2021 may need a resource key: their links carry
// ?resourcekey=0-..., shortcuts to them carry shortcutDetails.targetResourceKey,
// and Drive answers 404 to someone who has never opened the link unless the
// request sends the key in the X-Goog-Drive-Resource-Keys header. Every request
// about such an item (metadata, content, changes, permissions, copies, and the
// folders a request names as parents) sends the known keys in that header; a
// 404 is explained to the user (keyedNotFound).

// resourceKeyRE matches a Drive resource key such as "0-AbC_d-123". Workspace.gs
// accepts the same characters for both halves of a "fileId/resourceKey" pair.
var resourceKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

// maxResourceKeys is the most fileId/resourceKey pairs Workspace.gs forwards in one header.
const maxResourceKeys = 50

// itemRef is a Drive item named by the caller: its ID and, when it came from a
// link or shortcut that carries one, its resource key.
type itemRef struct {
	id, key string
	link    string // the link the user can open to gain access ("" = build one)
}

// parseRef accepts an ID or a Google URL (keeping a resourcekey parameter) and
// validates the ID.
func parseRef(param, v string) (itemRef, error) {
	id := ws.IDFromURL(v)
	if err := ws.CheckID(param, id); err != nil {
		return itemRef{}, err
	}
	r := itemRef{id: id, key: resourceKeyFromURL(v)}
	if r.key != "" {
		r.link = strings.TrimSpace(v)
	}
	return r, nil
}

// fileID accepts an ID or a Google URL and validates it.
func fileID(param, v string) (string, error) {
	r, err := parseRef(param, v)
	return r.id, err
}

// resourceKeyFromURL returns the resourcekey parameter of a Google link, or "".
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

// keyHeaders returns the resource-key header carrying the key of every ref
// that has one (the item a request is about and any folders it names), or nil.
func keyHeaders(refs ...itemRef) map[string]string {
	var pairs []string
	for _, r := range refs {
		if r.key == "" || !resourceKeyRE.MatchString(r.id) || !resourceKeyRE.MatchString(r.key) || len(pairs) == maxResourceKeys {
			continue
		}
		p := r.id + "/" + r.key
		dup := false
		for _, q := range pairs {
			dup = dup || q == p
		}
		if !dup {
			pairs = append(pairs, p)
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	return map[string]string{gapi.ResourceKeyHeader: strings.Join(pairs, ",")}
}

// sentKey reports whether request headers carried r's resource key.
func sentKey(headers map[string]string, r itemRef) bool {
	if r.key == "" {
		return false
	}
	for _, p := range strings.Split(headers[gapi.ResourceKeyHeader], ",") {
		if p == r.id+"/"+r.key {
			return true
		}
	}
	return false
}

// openLink is a link that gives the user access to a key-protected item once
// they open it in a browser.
func (r itemRef) openLink() string {
	if r.link != "" {
		return r.link
	}
	return "https://drive.google.com/open?id=" + url.QueryEscape(r.id) + "&resourcekey=" + url.QueryEscape(r.key)
}

// keyedNotFound explains a 404 for an item whose resource key is known.
// headers are those of the request Google answered: when they carried the key,
// Google had it and the item is gone or not shared with this account; when
// they did not, Drive hid the item because the account has never opened its
// link. Other errors are returned unchanged.
func keyedNotFound(err error, r itemRef, headers map[string]string) error {
	if err == nil || r.key == "" || !gapi.IsNotFound(err) {
		return err
	}
	if sentKey(headers, r) {
		return mcp.UserErr("Google Drive did not find %s, although the request included its resource key (resourcekey=%s). "+
			"The file may have been deleted, or it is not (or no longer) shared with the Google account this server uses, for example because its link sharing was turned off. "+
			"To check, open %s in a browser signed in to that account. (If it opens there, the Apps Script project may run an older Workspace.gs "+
			"that does not pass resource keys on to Google: update it.)",
			r.id, r.key, r.openLink())
	}
	return mcp.UserErr("Google Drive did not find %s. It is shared through a link that carries a resource key (resourcekey=%s), "+
		"and Drive only shows such files to people who have opened that link, but this request did not include the key. "+
		"Ask the user to open %s once in a browser signed in to the Google account this server uses (that adds the file to the account's access), then try again.",
		r.id, r.key, r.openLink())
}

// shortcutKey reads shortcutDetails.targetResourceKey, which ws.File leaves out.
type shortcutKey struct {
	ShortcutDetails *struct {
		TargetResourceKey string `json:"targetResourceKey"`
	} `json:"shortcutDetails"`
}

// decodeFile decodes a files.get answer for a request that sent key, keeping a
// shortcut's target resource key (which ws.File leaves out).
func decodeFile(resp *gapi.Response, key string) (*file, error) {
	var f file
	if err := resp.Decode(&f); err != nil {
		return nil, err
	}
	var sk shortcutKey
	if resp.Decode(&sk) == nil && sk.ShortcutDetails != nil && resourceKeyRE.MatchString(sk.ShortcutDetails.TargetResourceKey) {
		f.targetKey = sk.ShortcutDetails.TargetResourceKey
	}
	f.key = key
	return &f, nil
}

// resolve fetches a file's metadata (baseFields plus extra) and, with follow,
// follows shortcuts to their target (at most 5 hops).
func (s *Service) resolve(ctx context.Context, param, rawID, extra string, follow bool) (*file, error) {
	ref, err := parseRef(param, rawID)
	if err != nil {
		return nil, err
	}
	fields := baseFields
	if extra != "" {
		fields += "," + extra
	}
	first := ref.id
	for hop := 0; ; hop++ {
		hdr := keyHeaders(ref)
		resp, err := s.API.Do(ctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: filePath(ref.id), Query: fileQuery(fields), Headers: hdr})
		if err != nil {
			return nil, keyedNotFound(err, ref, hdr)
		}
		f, err := decodeFile(resp, ref.key)
		if err != nil {
			return nil, err
		}
		if !follow || !f.isShortcut() {
			if hop > 0 {
				f.via = first
			}
			return f, nil
		}
		if f.ShortcutDetails == nil || f.ShortcutDetails.TargetID == "" {
			return nil, mcp.UserErr("shortcut %s (%q) has no target", f.ID, f.Name)
		}
		if hop >= 5 {
			return nil, mcp.UserErr("shortcut %s points through more than 5 shortcuts", first)
		}
		ref = itemRef{id: f.ShortcutDetails.TargetID, key: f.targetKey}
	}
}

// getMany fetches several items' metadata in one round trip (no shortcut following).
func (s *Service) getMany(ctx context.Context, fields string, refs ...itemRef) ([]*file, error) {
	reqs := make([]*gapi.Request, len(refs))
	for i, r := range refs {
		reqs[i] = &gapi.Request{API: gapi.Drive, Method: "GET", Path: filePath(r.id), Query: fileQuery(fields), Headers: keyHeaders(r)}
	}
	resps, err := s.API.Batch(ctx, true, reqs...)
	if err != nil {
		return nil, err
	}
	out := make([]*file, len(resps))
	for i, r := range resps {
		if err := r.Err(); err != nil {
			return nil, keyedNotFound(err, refs[i], reqs[i].Headers)
		}
		if out[i], err = decodeFile(r, refs[i].key); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// folderTarget returns the folder f stands for, with the resource key requests
// naming it need: f itself, or the target of a shortcut to a folder.
func folderTarget(param string, f *file) (itemRef, error) {
	switch {
	case f.MimeType == ws.MimeFolder:
		return f.ref(), nil
	case f.isShortcut() && f.ShortcutDetails != nil && f.ShortcutDetails.TargetMimeType == ws.MimeFolder:
		return itemRef{id: f.ShortcutDetails.TargetID, key: f.targetKey}, nil
	}
	return itemRef{}, mcp.UserErr("%s %s is %q (%s), not a folder", param, f.ID, f.Name, f.MimeType)
}

func isRoot(id string) bool { return id == "" || strings.EqualFold(id, "root") }

// resolveFolder checks that id is a folder (following a shortcut to one) and
// returns it with its resource key; "" and "root" mean My Drive and need no lookup.
func (s *Service) resolveFolder(ctx context.Context, param, rawID string) (itemRef, error) {
	if isRoot(ws.IDFromURL(rawID)) {
		return itemRef{id: "root"}, nil
	}
	ref, err := parseRef(param, rawID)
	if err != nil {
		return itemRef{}, err
	}
	hdr := keyHeaders(ref)
	resp, err := s.API.Do(ctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: filePath(ref.id), Query: fileQuery(baseFields), Headers: hdr})
	if err != nil {
		return itemRef{}, keyedNotFound(err, ref, hdr)
	}
	f, err := decodeFile(resp, ref.key)
	if err != nil {
		return itemRef{}, err
	}
	return folderTarget(param, f)
}

// ids lists the IDs of refs.
func ids(refs []itemRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = r.id
	}
	return out
}

// resolveFolders checks several folder IDs in one round trip.
func (s *Service) resolveFolders(ctx context.Context, param string, raw []string) ([]itemRef, error) {
	var refs []itemRef
	for _, r := range raw {
		if isRoot(ws.IDFromURL(r)) {
			refs = append(refs, itemRef{id: "root"})
			continue
		}
		ref, err := parseRef(param, r)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	if len(refs) > gapi.MaxBatch {
		return nil, mcp.UserErr("%s: at most %d folders at once", param, gapi.MaxBatch)
	}
	files, err := s.getMany(ctx, baseFields, refs...)
	if err != nil {
		return nil, err
	}
	out := make([]itemRef, len(files))
	for i, f := range files {
		if refs[i].id == "root" {
			out[i] = itemRef{id: f.ID}
			continue
		}
		if out[i], err = folderTarget(param, f); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// files.list

type fileList struct {
	Files         []file `json:"files"`
	NextPageToken string `json:"nextPageToken,omitempty"`
	Incomplete    bool   `json:"incompleteSearch,omitempty"`
}

const (
	listFieldsShort    = "id,name,mimeType,shortcutDetails(targetId,targetMimeType)"
	listFieldsDetailed = "id,name,mimeType,size,modifiedTime,createdTime,webViewLink,parents,driveId,starred,trashed,shared," +
		"shortcutDetails(targetId,targetMimeType),lastModifyingUser(displayName,emailAddress)"
)

type listOpts struct {
	q, pageToken, orderBy, driveID, corpora, fields string
	pageSize                                        int
	allDrives                                       bool
	headers                                         map[string]string // resource key of the folder listed
}

func listRequest(o listOpts) *gapi.Request {
	v := gapi.Q("q", o.q, "pageToken", o.pageToken, "orderBy", o.orderBy,
		"fields", "nextPageToken,incompleteSearch,files("+o.fields+")", "supportsAllDrives", "true")
	v.Set("pageSize", strconv.Itoa(o.pageSize))
	all := o.allDrives
	switch {
	case o.driveID != "":
		v.Set("driveId", o.driveID)
		v.Set("corpora", "drive")
		all = true
	case o.corpora != "":
		v.Set("corpora", o.corpora)
		all = all || o.corpora == "allDrives"
	case o.allDrives:
		// The default "user" corpus skips shared drives even with includeItemsFromAllDrives.
		v.Set("corpora", "allDrives")
	}
	if all {
		v.Set("includeItemsFromAllDrives", "true")
	}
	return &gapi.Request{API: gapi.Drive, Method: "GET", Path: "/files", Query: v, Headers: o.headers}
}

// call performs one request and decodes its JSON answer into out.
func (s *Service) call(ctx context.Context, req *gapi.Request, out any) error {
	resp, err := s.API.Do(ctx, req)
	if err != nil {
		return err
	}
	return resp.Decode(out)
}

func (s *Service) list(ctx context.Context, o listOpts) (*fileList, error) {
	resp, err := s.API.Do(ctx, listRequest(o))
	if err != nil {
		return nil, err
	}
	var out fileList
	if err := resp.Decode(&out); err != nil {
		return nil, err
	}
	return &out, nil
}

const incompleteWarning = "Google Drive did not search every shared drive (incompleteSearch), so these results may be incomplete. " +
	"Narrow the search (a drive_id, or corpora \"user\") to find the rest."

// listResult shapes a page of files for output.
func listResult(l *fileList, detailed bool, extra map[string]any) map[string]any {
	items := make([]map[string]any, 0, len(l.Files))
	for i := range l.Files {
		f := &l.Files[i]
		if !detailed {
			m := map[string]any{"id": f.ID, "name": f.Name, "mime_type": f.MimeType}
			if f.ShortcutDetails != nil {
				m["shortcut_target_id"] = f.ShortcutDetails.TargetID
			}
			items = append(items, m)
			continue
		}
		m := f.summary()
		if role := anyoneRole(f.Permissions); role != "" {
			m["anyone_with_link"] = role
		}
		items = append(items, m)
	}
	out := map[string]any{"files": items, "count": len(items)}
	for k, v := range extra {
		out[k] = v
	}
	if l.NextPageToken != "" {
		out["next_page_token"] = l.NextPageToken
	}
	if l.Incomplete {
		out["incomplete_search"] = true
		out["warning"] = incompleteWarning
	}
	return out
}

// ---------------------------------------------------------------------------
// Queries

var (
	// A Drive query string literal in either quote style, with backslash escapes.
	literalRE = regexp.MustCompile(`'(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*"`)
	trashedRE = regexp.MustCompile(`(?i)\btrashed\s*!?=\s*(true|false)\b`)
	v2FieldRE = regexp.MustCompile(`(?i)('(?:\\.|[^'\\])*'|"(?:\\.|[^"\\])*")|\b(title|createddate|modifieddate|lastviewedbymedate)\b`)
	v2Fields  = map[string]string{"title": "name", "createddate": "createdTime", "modifieddate": "modifiedTime", "lastviewedbymedate": "viewedByMeTime"}

	structuredQueryRE = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b\w+\s*(=|!=|>|<)\s*['"].*?['"]`),
		regexp.MustCompile(`(?i)\b\w+\s*(=|!=|>=|<=|>|<)\s*\d+`),
		regexp.MustCompile(`(?i)\bcontains\b`),
		regexp.MustCompile(`(?i)\bin\s+(parents|owners|writers|readers)\b`),
		regexp.MustCompile(`(?i)\bhas\s*\{`),
		trashedRE,
		regexp.MustCompile(`(?i)\bstarred\s*=\s*(true|false)\b`),
		regexp.MustCompile(`(?i)\bsharedWithMe\b`),
		regexp.MustCompile(`(?i)\bmimeType\s*(=|!=)`),
	}

	mimeTypeRE = regexp.MustCompile(`^[A-Za-z0-9!#$&^_.+-]+/([A-Za-z0-9!#$&^_.+-]+|\*)$`)
)

// isStructuredQuery reports whether q uses Drive query syntax (as opposed to plain words).
func isStructuredQuery(q string) bool {
	for _, re := range structuredQueryRE {
		if re.MatchString(q) {
			return true
		}
	}
	return false
}

// normalizeV2 rewrites Drive API v2 field names outside string literals to v3 names.
func normalizeV2(q string) string {
	return v2FieldRE.ReplaceAllStringFunc(q, func(m string) string {
		if m[0] == '\'' || m[0] == '"' {
			return m
		}
		return v2Fields[strings.ToLower(m)]
	})
}

// hasTrashedClause reports a real trashed = / != predicate (not text inside a literal).
func hasTrashedClause(q string) bool {
	return trashedRE.MatchString(literalRE.ReplaceAllString(q, "''"))
}

var fileTypes = map[string]string{
	"folder": ws.MimeFolder, "document": ws.MimeDoc, "doc": ws.MimeDoc, "spreadsheet": ws.MimeSheet, "sheet": ws.MimeSheet,
	"presentation": ws.MimeSlides, "slide": ws.MimeSlides, "slides": ws.MimeSlides, "form": ws.MimeForm, "drawing": ws.MimeDrawing,
	"pdf": "application/pdf", "shortcut": ws.MimeShortcut, "script": ws.MimeScript, "site": "application/vnd.google-apps.site",
	"jam": "application/vnd.google-apps.jam", "jamboard": "application/vnd.google-apps.jam",
	"word": mimeDocx, "docx": mimeDocx, "excel": mimeXlsx, "xlsx": mimeXlsx, "powerpoint": mimePptx, "pptx": mimePptx,
	"csv": "text/csv",
	// prefix matches (mimeType contains)
	"image": "image/*", "photo": "image/*", "picture": "image/*", "video": "video/*", "audio": "audio/*", "text": "text/*",
}

// fileTypeClause turns a friendly type name or MIME type into a mimeType clause.
func fileTypeClause(t string) (string, error) {
	t = strings.TrimSpace(t)
	if t == "" {
		return "", nil
	}
	mime := ""
	if strings.Contains(t, "/") {
		mime = strings.ToLower(t)
		if !mimeTypeRE.MatchString(mime) {
			return "", mcp.UserErr("file_type %q is not a valid MIME type (e.g. application/pdf or image/*)", t)
		}
	} else {
		key := strings.ToLower(t)
		mime = fileTypes[key]
		if mime == "" {
			mime = fileTypes[strings.TrimSuffix(key, "s")]
		}
		if mime == "" {
			return "", mcp.UserErr("unknown file_type %q; use %s", t, fileTypeHelp)
		}
	}
	if prefix, ok := strings.CutSuffix(mime, "/*"); ok {
		return "mimeType contains " + ws.QuoteQuery(prefix+"/"), nil
	}
	return "mimeType = " + ws.QuoteQuery(mime), nil
}

var orderKeys = map[string]bool{
	"createdTime": true, "folder": true, "modifiedByMeTime": true, "modifiedTime": true, "name": true, "name_natural": true,
	"quotaBytesUsed": true, "recency": true, "sharedWithMeTime": true, "starred": true, "viewedByMeTime": true,
}

// checkOrderBy validates an orderBy value ("folder,modifiedTime desc").
func checkOrderBy(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	var parts []string
	for _, p := range strings.Split(v, ",") {
		f := strings.Fields(p)
		if len(f) == 0 {
			continue
		}
		if !orderKeys[f[0]] || len(f) > 2 || (len(f) == 2 && !strings.EqualFold(f[1], "desc") && !strings.EqualFold(f[1], "asc")) {
			return "", mcp.UserErr("order_by %q is not valid. %s", strings.TrimSpace(p), orderByHelp)
		}
		if len(f) == 2 && strings.EqualFold(f[1], "desc") {
			parts = append(parts, f[0]+" desc")
		} else {
			parts = append(parts, f[0])
		}
	}
	return strings.Join(parts, ","), nil
}

func and(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return "(" + a + ") and " + b
}

// ---------------------------------------------------------------------------
// Permissions

type permission struct {
	ID                 string `json:"id"`
	Type               string `json:"type"`
	Role               string `json:"role"`
	EmailAddress       string `json:"emailAddress,omitempty"`
	Domain             string `json:"domain,omitempty"`
	DisplayName        string `json:"displayName,omitempty"`
	ExpirationTime     string `json:"expirationTime,omitempty"`
	AllowFileDiscovery *bool  `json:"allowFileDiscovery,omitempty"`
	Deleted            bool   `json:"deleted,omitempty"`
	PendingOwner       bool   `json:"pendingOwner,omitempty"`
	PermissionDetails  []struct {
		Inherited     bool   `json:"inherited"`
		InheritedFrom string `json:"inheritedFrom"`
	} `json:"permissionDetails,omitempty"`
}

const permFields = "id,type,role,emailAddress,domain,displayName,expirationTime,allowFileDiscovery,deleted,pendingOwner,permissionDetails(inherited,inheritedFrom)"

func (p permission) summary() map[string]any {
	m := map[string]any{"permission_id": p.ID, "type": p.Type, "role": p.Role}
	switch p.Type {
	case "user", "group":
		m["email"] = p.EmailAddress
	case "domain":
		m["domain"] = p.Domain
	case "anyone":
		m["who"] = "anyone with the link"
	}
	if p.DisplayName != "" {
		m["name"] = p.DisplayName
	}
	if p.ExpirationTime != "" {
		m["expiration_time"] = p.ExpirationTime
	}
	if p.AllowFileDiscovery != nil && (p.Type == "anyone" || p.Type == "domain") {
		m["discoverable"] = *p.AllowFileDiscovery
	}
	if p.PendingOwner {
		m["pending_owner"] = true
	}
	if p.Deleted {
		m["deleted_account"] = true
	}
	for _, d := range p.PermissionDetails {
		if d.Inherited && d.InheritedFrom != "" {
			m["inherited_from"] = d.InheritedFrom
			break
		}
	}
	return m
}

func permSummaries(perms []permission) []map[string]any {
	out := make([]map[string]any, 0, len(perms))
	for _, p := range perms {
		out = append(out, p.summary())
	}
	return out
}

// anyoneRole is the role of the "anyone with the link" permission, or "".
func anyoneRole(perms []permission) string {
	for _, p := range perms {
		if p.Type == "anyone" {
			return p.Role
		}
	}
	return ""
}

// sharedState derives whether a file is shared; Drive omits "shared" for shared drive items.
func sharedState(f *file, perms []permission) bool {
	if f.Shared || f.DriveID != "" {
		return true
	}
	people := 0
	for _, p := range perms {
		switch p.Type {
		case "anyone", "domain":
			return true
		case "user", "group":
			people++
		}
	}
	return people > 1
}

// listPermissions returns all permissions of a file via permissions.list
// (the only source for shared drive items), up to 500.
func (s *Service) listPermissions(ctx context.Context, r itemRef) ([]permission, error) {
	var all []permission
	token := ""
	hdr := keyHeaders(r)
	for page := 0; page < 5; page++ {
		var out struct {
			Permissions   []permission `json:"permissions"`
			NextPageToken string       `json:"nextPageToken"`
		}
		q := gapi.Q("fields", "nextPageToken,permissions("+permFields+")", "pageSize", "100", "pageToken", token, "supportsAllDrives", "true")
		err := s.call(ctx, &gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s/permissions", r.id), Query: q, Headers: hdr}, &out)
		if err != nil {
			return nil, keyedNotFound(err, r, hdr)
		}
		all = append(all, out.Permissions...)
		if out.NextPageToken == "" {
			break
		}
		token = out.NextPageToken
	}
	return all, nil
}

// permissionsOf returns a file's permissions and whether they are known: the
// inline list from files.get, or permissions.list for shared drive items
// (files.get leaves them out). Drive only shows permissions to people who can
// share the file (capabilities.canShare): for anyone else files.get omits the
// field and permissions.list is refused, so who has access (including whether
// anyone with the link can open it) is unknown, not "nobody". f must have been
// fetched with sharingFields.
func (s *Service) permissionsOf(ctx context.Context, f *file) ([]permission, bool, error) {
	if f.DriveID == "" {
		return f.Permissions, f.Permissions != nil, nil
	}
	perms, err := s.listPermissions(ctx, f.ref())
	if gapi.StatusOf(err) == 403 {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return perms, true, nil
}

// canShare reports capabilities.canShare: true or false when Drive said so,
// ok=false when the field is missing.
func canShare(f *file) (can, ok bool) {
	can, ok = f.Capabilities["canShare"]
	return can, ok
}

// hiddenSharingNote explains why a file's permissions are unknown.
const hiddenSharingNote = "This Google account cannot see the file's sharing settings (Google Drive only shows them to people who can share the file), " +
	"so it is unknown who else has access and whether anyone with the link can open it. Ask the file's owner, " +
	"or open the link in a private browser window (signed out) to see whether it opens without signing in."

// ---------------------------------------------------------------------------
// Small helpers

func jsonEscape(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

func humanBytes(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d bytes", n)
	case n < 1<<20:
		return fmt.Sprintf("%d KB", (n+1023)>>10)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func sizeOf(f *file) int64 {
	n, _ := strconv.ParseInt(f.Size, 10, 64)
	return n
}

func boolPtr(b bool) *bool { return &b }
