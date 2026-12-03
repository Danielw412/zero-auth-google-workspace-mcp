package drive

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

type updateArgs struct {
	FileID                       string        `json:"file_id"`
	Name                         *string       `json:"name"`
	Description                  *string       `json:"description"`
	MimeType                     string        `json:"mime_type"`
	AddParents                   ws.StringList `json:"add_parents"`
	RemoveParents                ws.StringList `json:"remove_parents"`
	Starred                      *bool         `json:"starred"`
	Trashed                      *bool         `json:"trashed"`
	WritersCanShare              *bool         `json:"writers_can_share"`
	CopyRequiresWriterPermission *bool         `json:"copy_requires_writer_permission"`
	Properties                   ws.JSONArg    `json:"properties"`
	contentSource
	SourceFormat string `json:"source_format"`
	Mode         string `json:"mode"`
}

const updateFields = "description,size,webViewLink,starred,trashed,writersCanShare,copyRequiresWriterPermission,properties,driveId"

// splice joins added text onto existing text with a newline at the seam.
func splice(existing, addition, mode string) string {
	head, tail := existing, addition
	if mode == "prepend" {
		head, tail = addition, existing
	}
	if head != "" && !strings.HasSuffix(head, "\n") && !strings.HasPrefix(tail, "\n") {
		return head + "\n" + tail
	}
	return head + tail
}

func (s *Service) updateFile(ctx context.Context, a updateArgs) (any, error) {
	id, err := fileID("file_id", a.FileID)
	if err != nil {
		return nil, err
	}
	mode := strings.ToLower(strings.TrimSpace(a.Mode))
	if mode == "" {
		mode = "replace"
	}
	if err := ws.OneOf("mode", mode, "replace", "append", "prepend"); err != nil {
		return nil, err
	}
	if err := a.check(false); err != nil {
		return nil, err
	}
	replacing := a.count() > 0
	mime := strings.ToLower(strings.TrimSpace(a.MimeType))
	if mode != "replace" && (a.Content == nil || a.count() != 1) {
		return nil, mcp.UserErr("mode %q needs content (the text to add); base64_content and file_url only work with mode replace", mode)
	}
	if mode != "replace" && mime != "" {
		return nil, mcp.UserErr("mime_type cannot be changed with mode %q", mode)
	}
	if !replacing && a.SourceFormat != "" {
		return nil, mcp.UserErr("source_format only applies together with new content")
	}
	var props map[string]any
	if !a.Properties.Empty() {
		if err := a.Properties.Decode(&props); err != nil {
			return nil, err
		}
		for k, v := range props {
			switch v.(type) {
			case string, nil:
			default:
				return nil, mcp.UserErr("properties[%q] must be a string (or null to remove it)", k)
			}
		}
	}
	// Metadata that belongs to the item itself (a shortcut's own name, place, ...).
	var local []string
	for _, x := range []struct {
		name string
		set  bool
	}{
		{"name", a.Name != nil}, {"description", a.Description != nil}, {"add_parents", len(a.AddParents) > 0},
		{"remove_parents", len(a.RemoveParents) > 0}, {"starred", a.Starred != nil}, {"trashed", a.Trashed != nil},
		{"writers_can_share", a.WritersCanShare != nil}, {"copy_requires_writer_permission", a.CopyRequiresWriterPermission != nil},
		{"properties", props != nil},
	} {
		if x.set {
			local = append(local, x.name)
		}
	}
	if !replacing && len(local) == 0 && mime == "" {
		return nil, mcp.UserErr("nothing to update: give a new name, description, add_parents/remove_parents, starred, trashed, " +
			"writers_can_share, copy_requires_writer_permission, properties, mime_type, or new content")
	}

	cur, err := s.resolve(ctx, "file_id", a.FileID, updateFields, false) // the raw value keeps a link's resource key
	if err != nil {
		return nil, err
	}
	if cur.isShortcut() {
		if replacing && len(local) > 0 {
			return nil, mcp.UserErr("%s is a shortcut: its own metadata (%s) and its target's content cannot be changed in one call; update them separately",
				id, strings.Join(local, ", "))
		}
		var bad []string
		if mime != "" && !replacing {
			bad = append(bad, "mime_type")
		}
		if a.WritersCanShare != nil {
			bad = append(bad, "writers_can_share")
		}
		if a.CopyRequiresWriterPermission != nil {
			bad = append(bad, "copy_requires_writer_permission")
		}
		if len(bad) > 0 {
			return nil, mcp.UserErr("%s cannot be set on a shortcut; use the target's ID (%s)", strings.Join(bad, ", "), cur.ShortcutDetails.TargetID)
		}
		if replacing {
			if cur, err = s.resolve(ctx, "file_id", a.FileID, updateFields, true); err != nil {
				return nil, err
			}
		}
	}

	body := map[string]any{}
	var changes []string
	if a.Name != nil {
		if strings.TrimSpace(*a.Name) == "" {
			return nil, mcp.UserErr("name must not be empty")
		}
		body["name"] = *a.Name
		if *a.Name != cur.Name {
			changes = append(changes, fmt.Sprintf("renamed from %q to %q", cur.Name, *a.Name))
		}
	}
	if a.Description != nil {
		body["description"] = *a.Description
		if *a.Description != cur.Description {
			changes = append(changes, "description changed")
		}
	}
	if a.Starred != nil {
		body["starred"] = *a.Starred
		if *a.Starred != cur.Starred {
			changes = append(changes, map[bool]string{true: "starred", false: "unstarred"}[*a.Starred])
		}
	}
	if a.Trashed != nil {
		body["trashed"] = *a.Trashed
		if *a.Trashed != cur.Trashed {
			changes = append(changes, map[bool]string{true: "moved to the trash", false: "restored from the trash"}[*a.Trashed])
		}
	}
	if a.WritersCanShare != nil {
		body["writersCanShare"] = *a.WritersCanShare
		changes = append(changes, map[bool]string{true: "editors can share", false: "only the owner can share"}[*a.WritersCanShare])
	}
	if a.CopyRequiresWriterPermission != nil {
		body["copyRequiresWriterPermission"] = *a.CopyRequiresWriterPermission
		changes = append(changes, map[bool]string{true: "viewers cannot copy, print or download", false: "viewers can copy, print and download"}[*a.CopyRequiresWriterPermission])
	}
	if props != nil {
		body["properties"] = props
		var set, removed []string
		for k, v := range props {
			if v == nil {
				removed = append(removed, k)
			} else {
				set = append(set, k)
			}
		}
		sort.Strings(set)
		sort.Strings(removed)
		if len(set) > 0 {
			changes = append(changes, "set properties "+strings.Join(set, ", "))
		}
		if len(removed) > 0 {
			changes = append(changes, "removed properties "+strings.Join(removed, ", "))
		}
	}
	q := gapi.Q("supportsAllDrives", "true", "fields", createdFields+",writersCanShare,copyRequiresWriterPermission,properties")
	keyed := []itemRef{cur.ref()} // the file and the folders named, for the resource-key header
	if len(a.AddParents) > 0 {
		added, err := s.resolveFolders(ctx, "add_parents", a.AddParents)
		if err != nil {
			return nil, err
		}
		keyed = append(keyed, added...)
		q.Set("addParents", strings.Join(ids(added), ","))
		changes = append(changes, "added to folder "+strings.Join(ids(added), ", "))
	}
	if len(a.RemoveParents) > 0 {
		var removed []itemRef
		for _, r := range a.RemoveParents {
			ref := itemRef{id: "root"}
			if !isRoot(ws.IDFromURL(r)) {
				var err error
				if ref, err = parseRef("remove_parents", r); err != nil {
					return nil, err
				}
			}
			removed = append(removed, ref)
		}
		keyed = append(keyed, removed...)
		q.Set("removeParents", strings.Join(ids(removed), ","))
		changes = append(changes, "removed from folder "+strings.Join(ids(removed), ", "))
	} else if added := q.Get("addParents"); added != "" {
		// A Drive item has one parent: adding a folder means moving it there.
		var old []string
		for _, p := range cur.Parents {
			if !strings.Contains(","+added+",", ","+p+",") {
				old = append(old, p)
			}
		}
		if len(old) > 0 {
			q.Set("removeParents", strings.Join(old, ","))
			changes = append(changes, "moved out of folder "+strings.Join(old, ", "))
		}
	}

	var f file
	hdr := keyHeaders(keyed...)
	if !replacing {
		if mime != "" {
			if cur.isGoogleType() {
				return nil, mcp.UserErr("the type of a Google file (%s) cannot be changed; export it with get_drive_file_download_url instead", cur.MimeType)
			}
			body["mimeType"] = mime
			changes = append(changes, "MIME type set to "+mime)
		}
		req := &gapi.Request{API: gapi.Drive, Method: "PATCH", Path: filePath(cur.ID), Query: q, Body: body, Headers: hdr}
		if err := s.call(ctx, req, &f); err != nil {
			return nil, keyedNotFound(err, cur.ref(), hdr)
		}
	} else {
		uploadMime, change, err := s.prepareContent(ctx, cur, &a, mode, mime)
		if err != nil {
			return nil, err
		}
		if mime != "" && !cur.isGoogleType() {
			body["mimeType"] = mime
		}
		media, err := a.media(uploadMime)
		if err != nil {
			return nil, err
		}
		var meta any
		if len(body) > 0 {
			meta = body
		}
		req := &gapi.Request{API: gapi.DriveUpload, Method: "PATCH", Path: filePath(cur.ID), Query: q, Body: meta, Media: media, Headers: hdr}
		if err := s.call(ctx, req, &f); err != nil {
			return nil, keyedNotFound(uploadErr(err, media), cur.ref(), hdr)
		}
		changes = append(changes, change)
	}
	out := f.summary()
	if f.WritersCanShare != nil {
		out["writers_can_share"] = *f.WritersCanShare
	}
	if f.CopyRequiresWriterPermission != nil {
		out["copy_requires_writer_permission"] = *f.CopyRequiresWriterPermission
	}
	if len(f.Properties) > 0 {
		out["properties"] = f.Properties
	}
	if len(changes) == 0 {
		changes = []string{"nothing changed (the file already had these values)"}
	}
	return map[string]any{"updated": true, "file": out, "changes": changes}, nil
}

// prepareContent decides the MIME type the new content is uploaded as and,
// for append/prepend, splices it onto the current text.
func (s *Service) prepareContent(ctx context.Context, cur *file, a *updateArgs, mode, mime string) (string, string, error) {
	var kind *importKind
	switch cur.MimeType {
	case ws.MimeDoc:
		kind = &importDoc
	case ws.MimeSheet:
		kind = &importSheets
	case ws.MimeSlides:
		kind = &importSlides
	}
	if kind == nil && cur.isGoogleType() {
		return "", "", mcp.UserErr("the content of a %s file cannot be replaced; only Google Docs, Sheets, Slides and regular files can", cur.MimeType)
	}
	if kind != nil {
		if mode != "replace" {
			return "", "", mcp.UserErr("mode %q only works on plain text files; edit a Google Doc in place with the Docs tools "+
				"(modify_doc_text, insert_doc_elements, find_and_replace_doc)", mode)
		}
		if mime != "" && mime != cur.MimeType {
			return "", "", mcp.UserErr("a %s cannot change its type; leave out mime_type (use source_format to say what the new content is)", kind.label)
		}
		if a.Content != nil && !kind.text {
			return "", "", mcp.UserErr("a %s takes no text content; give base64_content or file_url (%s)", kind.label, kind.names())
		}
		name := cur.Name
		if a.Name != nil {
			name = *a.Name
		}
		src, err := kind.sourceMime(a.contentSource, a.SourceFormat, name)
		if err != nil {
			return "", "", err
		}
		if a.Content != nil && !textFormat(src) {
			return "", "", mcp.UserErr("content only works for text formats, but the source is %s (binary): give base64_content or file_url instead", src)
		}
		return src, "content replaced (converted from " + orDefault(src, "the download's type") + ")", nil
	}
	upload := orDefault(mime, cur.MimeType)
	if mode == "replace" {
		return upload, "content replaced (" + orDefault(upload, "unknown type") + ")", nil
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return "", "", err
	}
	data, err := s.download(ctx, cur)
	release()
	if err != nil {
		return "", "", err
	}
	if !utf8.Valid(data) {
		return "", "", mcp.UserErr("mode %q needs a UTF-8 text file, but %q (%s) is not text", mode, cur.Name, cur.MimeType)
	}
	joined := splice(string(data), *a.Content, mode)
	if len(joined) > maxInlineUpload {
		return "", "", mcp.UserErr("after the %s, %q would be %s, over the %s limit for content sent inline (the whole file is uploaded again). "+
			"Upload the combined file with file_url instead (up to %s).", mode, cur.Name, humanBytes(int64(len(joined))), humanBytes(maxInlineUpload), humanBytes(maxURLUpload))
	}
	a.Content = &joined
	verb := map[string]string{"append": "appended", "prepend": "prepended"}[mode]
	return upload, fmt.Sprintf("%s %d characters of text", verb, utf8.RuneCountInString(joined)-utf8.RuneCount(data)), nil
}
