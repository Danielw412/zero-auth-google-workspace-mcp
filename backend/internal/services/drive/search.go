package drive

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

type listCommon struct {
	PageSize         int    `json:"page_size"`
	PageToken        string `json:"page_token"`
	DriveID          string `json:"drive_id"`
	IncludeAllDrives *bool  `json:"include_items_from_all_drives"`
	Corpora          string `json:"corpora"`
	FileType         string `json:"file_type"`
	OrderBy          string `json:"order_by"`
	Detailed         *bool  `json:"detailed"`
}

// opts validates the shared listing arguments.
func (a listCommon) opts(defaultSize int) (listOpts, error) {
	o := listOpts{pageToken: a.PageToken, pageSize: ws.Clamp(a.PageSize, defaultSize, 1, 1000),
		allDrives: a.IncludeAllDrives == nil || *a.IncludeAllDrives, fields: listFieldsShort}
	if a.Detailed == nil || *a.Detailed {
		o.fields = listFieldsDetailed
	}
	if a.DriveID != "" {
		id, err := fileID("drive_id", a.DriveID)
		if err != nil {
			return o, err
		}
		o.driveID = id
	}
	if a.Corpora != "" {
		if err := ws.OneOf("corpora", a.Corpora, "user", "domain", "drive", "allDrives"); err != nil {
			return o, err
		}
		if a.Corpora == "drive" && o.driveID == "" {
			return o, mcp.UserErr("corpora \"drive\" needs drive_id (the shared drive to search)")
		}
		if a.Corpora != "drive" {
			o.corpora = a.Corpora
		}
	}
	var err error
	if o.orderBy, err = checkOrderBy(a.OrderBy); err != nil {
		return o, err
	}
	return o, nil
}

func (a listCommon) detailed() bool { return a.Detailed == nil || *a.Detailed }

type searchArgs struct {
	Query string `json:"query"`
	listCommon
	IncludeTrashed bool `json:"include_trashed"`
}

func (s *Service) searchFiles(ctx context.Context, a searchArgs) (any, error) {
	query := strings.TrimSpace(a.Query)
	if err := ws.Need("query", query); err != nil {
		return nil, err
	}
	o, err := a.opts(10)
	if err != nil {
		return nil, err
	}
	if o.fields == listFieldsDetailed {
		o.fields += ",permissions(type,role)"
	}
	q := ""
	if isStructuredQuery(query) {
		q = normalizeV2(query)
	} else {
		lit := ws.QuoteQuery(query)
		q = "name contains " + lit + " or fullText contains " + lit
	}
	if !a.IncludeTrashed && !hasTrashedClause(q) {
		q = and(q, "trashed = false")
	}
	clause, err := fileTypeClause(a.FileType)
	if err != nil {
		return nil, err
	}
	o.q = and(q, clause)
	l, err := s.list(ctx, o)
	if err != nil {
		return nil, err
	}
	out := listResult(l, a.detailed(), map[string]any{"query": o.q})
	if len(l.Files) == 0 && l.NextPageToken == "" {
		out["note"] = "No files matched. Try fewer or different words, or a Drive query such as name contains '...'."
	}
	return out, nil
}

type listItemsArgs struct {
	FolderID string `json:"folder_id"`
	listCommon
	ResourceType      string `json:"resource_type"`
	Query             string `json:"query"`
	IncludeOrganizers bool   `json:"include_organizers"`
}

func (s *Service) listItems(ctx context.Context, a listItemsArgs) (any, error) {
	switch strings.ToLower(strings.TrimSpace(a.ResourceType)) {
	case "shared_drives":
		return s.listSharedDrives(ctx, a)
	case "", "items":
	default:
		return nil, ws.OneOf("resource_type", a.ResourceType, "items", "shared_drives")
	}
	if strings.TrimSpace(a.Query) != "" || a.IncludeOrganizers {
		return nil, mcp.UserErr("query and include_organizers only apply with resource_type \"shared_drives\"; use search_drive_files to search")
	}
	o, err := a.opts(100)
	if err != nil {
		return nil, err
	}
	if o.orderBy == "" {
		o.orderBy = "folder,modifiedTime desc"
	}
	clause, err := fileTypeClause(a.FileType)
	if err != nil {
		return nil, err
	}
	folder := ws.IDFromURL(a.FolderID)
	if isRoot(folder) && o.driveID != "" {
		folder = o.driveID
	}
	query := func(id string) string {
		return and(ws.QuoteQuery(id)+" in parents and trashed = false", clause)
	}
	if isRoot(folder) {
		o.q = query("root")
		l, err := s.list(ctx, o)
		if err != nil {
			return nil, err
		}
		return listResult(l, a.detailed(), map[string]any{"folder": map[string]any{"id": "root", "name": "My Drive"}}), nil
	}
	// The shared drive in drive_id (already checked), or folder_id with its link's resource key.
	ref := itemRef{id: folder}
	if !isRoot(ws.IDFromURL(a.FolderID)) {
		if ref, err = parseRef("folder_id", a.FolderID); err != nil {
			return nil, err
		}
	}
	// Folder metadata and its listing in one round trip, both with the folder's resource key.
	hdr := keyHeaders(ref)
	o.q, o.headers = query(folder), hdr
	resps, err := s.API.Batch(ctx, true,
		&gapi.Request{API: gapi.Drive, Method: "GET", Path: filePath(folder), Query: fileQuery(baseFields + ",driveId,webViewLink"), Headers: hdr},
		listRequest(o))
	if err != nil {
		return nil, err
	}
	if err := resps[0].Err(); err != nil {
		return nil, keyedNotFound(err, ref, hdr)
	}
	meta, err := decodeFile(resps[0], ref.key)
	if err != nil {
		return nil, err
	}
	target, err := folderTarget("folder_id", meta)
	if err != nil {
		return nil, err
	}
	info := map[string]any{"id": target.id, "name": meta.Name}
	if meta.WebViewLink != "" && target.id == meta.ID {
		info["url"] = meta.WebViewLink
	}
	var l fileList
	if target.id != meta.ID { // a shortcut to a folder: list the target instead, with its own key
		info["opened_via_shortcut"] = meta.ID
		o.q, o.headers = query(target.id), keyHeaders(target)
		got, err := s.list(ctx, o)
		if err != nil {
			return nil, keyedNotFound(err, target, o.headers)
		}
		l = *got
	} else {
		if err := resps[1].Err(); err != nil {
			return nil, keyedNotFound(err, ref, hdr)
		}
		if err := resps[1].Decode(&l); err != nil {
			return nil, err
		}
	}
	out := listResult(&l, a.detailed(), map[string]any{"folder": info})
	if len(l.Files) == 0 && l.NextPageToken == "" {
		out["note"] = "The folder is empty (or holds nothing of this file_type)."
	}
	return out, nil
}

type sharedDrive struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	CreatedTime  string          `json:"createdTime,omitempty"`
	Hidden       bool            `json:"hidden,omitempty"`
	Capabilities map[string]bool `json:"capabilities,omitempty"`
	Restrictions map[string]bool `json:"restrictions,omitempty"`
}

func trueKeys(m map[string]bool) []string {
	var out []string
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Service) listSharedDrives(ctx context.Context, a listItemsArgs) (any, error) {
	if a.FolderID != "" || a.FileType != "" || a.OrderBy != "" || a.DriveID != "" || a.Corpora != "" {
		return nil, mcp.UserErr("with resource_type \"shared_drives\" only page_size, page_token, query and include_organizers apply")
	}
	q := gapi.Q("q", strings.TrimSpace(a.Query), "pageToken", a.PageToken,
		"fields", "nextPageToken,drives(id,name,createdTime,hidden,restrictions,capabilities(canEdit,canManageMembers,canAddChildren,canShare))")
	q.Set("pageSize", strconv.Itoa(ws.Clamp(a.PageSize, 100, 1, 100)))
	var out struct {
		Drives        []sharedDrive `json:"drives"`
		NextPageToken string        `json:"nextPageToken"`
	}
	if err := s.API.Get(ctx, gapi.Drive, "/drives", q, &out); err != nil {
		return nil, err
	}
	drives := make([]map[string]any, 0, len(out.Drives))
	for _, d := range out.Drives {
		m := map[string]any{"drive_id": d.ID, "name": d.Name}
		if d.CreatedTime != "" {
			m["created_time"] = d.CreatedTime
		}
		if d.Hidden {
			m["hidden"] = true
		}
		if c := trueKeys(d.Capabilities); len(c) > 0 {
			m["capabilities"] = c
		}
		if r := trueKeys(d.Restrictions); len(r) > 0 {
			m["restrictions"] = r
		}
		drives = append(drives, m)
	}
	if a.IncludeOrganizers && len(out.Drives) > 0 {
		// One permissions.list per drive, all in one round trip.
		reqs := make([]*gapi.Request, len(out.Drives))
		for i, d := range out.Drives {
			reqs[i] = &gapi.Request{API: gapi.Drive, Method: "GET", Path: gapi.Path("/files/%s/permissions", d.ID),
				Query: gapi.Q("supportsAllDrives", "true", "pageSize", "100", "fields", "permissions(type,role,emailAddress,domain,displayName)")}
		}
		resps, err := s.API.Batch(ctx, true, reqs...)
		if err != nil {
			return nil, err
		}
		for i, r := range resps {
			if err := r.Err(); err != nil {
				drives[i]["organizers_error"] = mcpText(err)
				continue
			}
			var perms struct {
				Permissions []permission `json:"permissions"`
			}
			if err := r.Decode(&perms); err != nil {
				return nil, err
			}
			orgs := []string{}
			for _, p := range perms.Permissions {
				if p.Role != "organizer" {
					continue
				}
				who := p.EmailAddress
				if who == "" {
					who = p.Domain
				}
				if p.DisplayName != "" && p.DisplayName != who {
					who = strings.TrimSpace(p.DisplayName + " <" + who + ">")
				}
				orgs = append(orgs, who)
			}
			drives[i]["organizers"] = orgs
		}
	}
	res := map[string]any{"shared_drives": drives, "count": len(drives)}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	if len(drives) == 0 {
		res["note"] = "No shared drives found."
	}
	return res, nil
}

// mcpText is the message the model would see for err.
func mcpText(err error) string {
	var ufe mcp.UserFacingError
	if errors.As(err, &ufe) {
		return ufe.UserFacing()
	}
	return err.Error()
}
