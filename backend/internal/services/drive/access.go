package drive

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

// sharingFields are the file fields the sharing tools read.
const sharingFields = "webViewLink,webContentLink,shared,driveId,capabilities(canShare),permissions(" + permFields + ")"

type fileIDArgs struct {
	FileID string `json:"file_id"`
}

// linkSharing is the "anyone with the link" role, "off", or "unknown" when the
// permissions are not visible.
func linkSharing(perms []permission, known bool) string {
	if !known {
		return "unknown"
	}
	if r := anyoneRole(perms); r != "" {
		return r
	}
	return "off"
}

func (s *Service) getShareableLink(ctx context.Context, a fileIDArgs) (any, error) {
	f, err := s.resolve(ctx, "file_id", a.FileID, sharingFields, true)
	if err != nil {
		return nil, err
	}
	perms, known, err := s.permissionsOf(ctx, f)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"file_id": f.ID, "name": f.Name, "mime_type": f.MimeType, "shared": sharedState(f, perms),
		"view_url": f.WebViewLink, "link_sharing": linkSharing(perms, known)}
	if f.WebContentLink != "" {
		out["download_url"] = f.WebContentLink
	}
	if f.via != "" {
		out["opened_via_shortcut"] = f.via
	}
	switch {
	case !known:
		out["permissions_visible"] = false
		out["note"] = hiddenSharingNote + " view_url works for this account."
	case anyoneRole(perms) == "":
		out["permissions"] = permSummaries(perms)
		out["note"] = "Only the people listed in permissions can open view_url. To let anyone with the link open it, use set_drive_file_permissions with link_sharing \"reader\"."
	default:
		out["permissions"] = permSummaries(perms)
	}
	return out, nil
}

func (s *Service) getPermissions(ctx context.Context, a fileIDArgs) (any, error) {
	f, err := s.resolve(ctx, "file_id", a.FileID,
		"size,createdTime,modifiedTime,trashed,description,owners(displayName,emailAddress),sharingUser(displayName,emailAddress),"+
			"writersCanShare,copyRequiresWriterPermission,"+sharingFields, true)
	if err != nil {
		return nil, err
	}
	perms, known, err := s.permissionsOf(ctx, f)
	if err != nil {
		return nil, err
	}
	info := f.summary()
	delete(info, "owner")
	var owners []string
	for i := range f.Owners {
		owners = append(owners, personText(&f.Owners[i]))
	}
	if len(owners) > 0 {
		info["owners"] = owners
	} else if f.DriveID != "" {
		info["owners"] = []string{"the shared drive " + f.DriveID}
	}
	if len(f.Parents) == 0 {
		info["parents"] = []string{}
	}
	if f.WebContentLink != "" {
		info["download_url"] = f.WebContentLink
	}
	sharing := map[string]any{"shared": sharedState(f, perms), "link_sharing": linkSharing(perms, known)}
	switch {
	case !known:
		sharing["permissions_visible"] = false
		sharing["note"] = hiddenSharingNote
	case len(perms) == 0:
		sharing["permissions"], sharing["permission_count"] = []map[string]any{}, 0
		sharing["note"] = "Google Drive lists no permissions for this item."
	default:
		sharing["permissions"], sharing["permission_count"] = permSummaries(perms), len(perms)
	}
	if f.SharingUser != nil {
		sharing["shared_by"] = personText(f.SharingUser)
	}
	if f.WritersCanShare != nil {
		sharing["writers_can_share"] = *f.WritersCanShare
	}
	if f.CopyRequiresWriterPermission != nil {
		sharing["copy_requires_writer_permission"] = *f.CopyRequiresWriterPermission
	}
	return map[string]any{"file": info, "sharing": sharing}, nil
}

type publicAccessArgs struct {
	FileName string `json:"file_name"`
	DriveID  string `json:"drive_id"`
}

func (s *Service) checkPublicAccess(ctx context.Context, a publicAccessArgs) (any, error) {
	name := strings.TrimSpace(a.FileName)
	if err := ws.Need("file_name", name); err != nil {
		return nil, err
	}
	o := listOpts{q: "name = " + ws.QuoteQuery(name) + " and trashed = false", pageSize: 10, fields: "id,name,mimeType,webViewLink", allDrives: true}
	if a.DriveID != "" {
		id, err := fileID("drive_id", a.DriveID)
		if err != nil {
			return nil, err
		}
		o.driveID = id
	}
	l, err := s.list(ctx, o)
	if err != nil {
		return nil, err
	}
	if len(l.Files) == 0 {
		return map[string]any{"file_name": name, "found": false,
			"note": "No file has exactly this name. Use search_drive_files to find it (names are matched exactly here, including the extension)."}, nil
	}
	f, err := s.resolve(ctx, "file_id", l.Files[0].ID, sharingFields, true)
	if err != nil {
		return nil, err
	}
	perms, known, err := s.permissionsOf(ctx, f)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"file_name": name, "found": true, "file_id": f.ID, "name": f.Name, "mime_type": f.MimeType,
		"url": f.WebViewLink, "shared": sharedState(f, perms), "link_sharing": linkSharing(perms, known)}
	if len(l.Files) > 1 {
		var matches []map[string]any
		for _, m := range l.Files {
			matches = append(matches, map[string]any{"id": m.ID, "name": m.Name, "mime_type": m.MimeType})
		}
		out["matches"] = matches
		out["note"] = "Several files have this name; the first one was checked. Use get_drive_shareable_link with a file_id to check another."
	}
	role := anyoneRole(perms)
	switch {
	case !known:
		// Not false: Drive hides the permissions from people who cannot share the file.
		out["public"] = "unknown"
		out["permissions_visible"] = false
		out["hint"] = hiddenSharingNote
	case role != "":
		out["public"] = true
		out["image_url"] = "https://drive.google.com/uc?export=view&id=" + f.ID
		out["hint"] = "Anyone with the link can open it; image_url can be used to insert a Drive image into a Google Doc."
	default:
		out["public"] = false
		out["hint"] = "Not public. To allow it, use set_drive_file_permissions with link_sharing \"reader\" (only if the user wants that)."
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// manage_drive_access

type recipient struct {
	Email          string `json:"email"`
	Domain         string `json:"domain"`
	Role           string `json:"role"`
	ShareType      string `json:"share_type"`
	ExpirationTime string `json:"expiration_time"`
}

type accessArgs struct {
	FileID              string     `json:"file_id"`
	Action              string     `json:"action"`
	ShareWith           string     `json:"share_with"`
	Role                string     `json:"role"`
	ShareType           string     `json:"share_type"`
	PermissionID        string     `json:"permission_id"`
	Recipients          ws.JSONArg `json:"recipients"`
	SendNotification    *bool      `json:"send_notification"`
	EmailMessage        string     `json:"email_message"`
	ExpirationTime      string     `json:"expiration_time"`
	AllowFileDiscovery  *bool      `json:"allow_file_discovery"`
	NewOwnerEmail       string     `json:"new_owner_email"`
	MoveToNewOwnersRoot bool       `json:"move_to_new_owners_root"`
}

var rfc3339RE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)

func checkExpiration(v string) error {
	if v != "" && !rfc3339RE.MatchString(v) {
		return mcp.UserErr("expiration_time %q must be an RFC 3339 time such as 2026-12-31T00:00:00Z", v)
	}
	return nil
}

func checkRole(role string) error { return ws.OneOf("role", role, "reader", "commenter", "writer") }

// permissionBody builds a new permission and its create query.
func permissionBody(shareType, who, role, expiration string, discover *bool) (map[string]any, error) {
	if shareType == "" {
		shareType = "user"
	}
	if err := ws.OneOf("share_type", shareType, "user", "group", "domain", "anyone"); err != nil {
		return nil, err
	}
	if role == "" {
		role = "reader"
	}
	if err := checkRole(role); err != nil {
		return nil, err
	}
	if err := checkExpiration(expiration); err != nil {
		return nil, err
	}
	who = strings.TrimSpace(who)
	body := map[string]any{"type": shareType, "role": role}
	switch shareType {
	case "user", "group":
		if !strings.Contains(who, "@") {
			return nil, mcp.UserErr("share_type %s needs an email address to share with (got %q)", shareType, who)
		}
		body["emailAddress"] = who
	case "domain":
		if who == "" || strings.Contains(who, "@") {
			return nil, mcp.UserErr("share_type domain needs a domain name such as example.com (got %q)", who)
		}
		body["domain"] = who
	case "anyone":
		if who != "" && !strings.EqualFold(who, "anyone") {
			return nil, mcp.UserErr("share_type anyone shares with everyone who has the link; leave out share_with (got %q)", who)
		}
	}
	if expiration != "" {
		body["expirationTime"] = expiration
	}
	if discover != nil && (shareType == "domain" || shareType == "anyone") {
		body["allowFileDiscovery"] = *discover
	}
	return body, nil
}

func (s *Service) createQuery(shareType string, a accessArgs) url.Values {
	q := gapi.Q("supportsAllDrives", "true", "fields", permFields)
	if shareType == "user" || shareType == "group" || shareType == "" {
		notify := a.SendNotification == nil || *a.SendNotification
		if notify {
			q.Set("sendNotificationEmail", "true")
			if a.EmailMessage != "" {
				q.Set("emailMessage", a.EmailMessage)
			}
		} else {
			q.Set("sendNotificationEmail", "false")
		}
	}
	return q
}

func (s *Service) manageAccess(ctx context.Context, a accessArgs) (any, error) {
	if err := ws.OneOf("action", a.Action, "grant", "grant_batch", "update", "revoke", "transfer_owner"); err != nil {
		return nil, err
	}
	// Validate before any request.
	var body map[string]any
	var recips []recipient
	switch a.Action {
	case "grant":
		var err error
		if body, err = permissionBody(a.ShareType, a.ShareWith, a.Role, a.ExpirationTime, a.AllowFileDiscovery); err != nil {
			return nil, err
		}
	case "grant_batch":
		if err := a.Recipients.Decode(&recips); err != nil {
			return nil, err
		}
		if len(recips) == 0 {
			return nil, mcp.UserErr("grant_batch needs recipients: [{\"email\": ..., \"role\": ...}, ...]")
		}
		if len(recips) > gapi.MaxBatch {
			return nil, mcp.UserErr("grant_batch takes at most %d recipients", gapi.MaxBatch)
		}
	case "update":
		if a.Role == "" && a.ExpirationTime == "" {
			return nil, mcp.UserErr("update needs role and/or expiration_time")
		}
		if a.Role != "" {
			if err := checkRole(a.Role); err != nil {
				return nil, err
			}
		}
		if err := checkExpiration(a.ExpirationTime); err != nil {
			return nil, err
		}
		fallthrough
	case "revoke":
		if a.PermissionID == "" && strings.TrimSpace(a.ShareWith) == "" {
			return nil, mcp.UserErr("%s needs permission_id, or share_with (an email, domain or \"anyone\") to find the permission", a.Action)
		}
	case "transfer_owner":
		if !strings.Contains(a.NewOwnerEmail, "@") {
			return nil, mcp.UserErr("transfer_owner needs new_owner_email")
		}
	}

	f, err := s.resolve(ctx, "file_id", a.FileID, "webViewLink,driveId,owners(displayName,emailAddress)", true)
	if err != nil {
		return nil, err
	}
	permsPath := gapi.Path("/files/%s/permissions", f.ID)
	fileInfo := map[string]any{"file_id": f.ID, "name": f.Name, "url": f.WebViewLink}
	hdr := keyHeaders(f.ref()) // every permission request carries the file's resource key

	switch a.Action {
	case "grant":
		var p permission
		req := &gapi.Request{API: gapi.Drive, Method: "POST", Path: permsPath, Query: s.createQuery(body["type"].(string), a), Body: body, Headers: hdr}
		if err := s.call(ctx, req, &p); err != nil {
			return nil, keyedNotFound(err, f.ref(), hdr)
		}
		return map[string]any{"shared": true, "file": fileInfo, "permission": p.summary()}, nil

	case "grant_batch":
		return s.grantBatch(ctx, a, recips, permsPath, hdr, fileInfo)

	case "update", "revoke":
		p, err := s.findPermission(ctx, f, a.PermissionID, a.ShareWith)
		if err != nil {
			return nil, err
		}
		ppath := permsPath + gapi.Path("/%s", p.ID)
		if a.Action == "revoke" {
			req := &gapi.Request{API: gapi.Drive, Method: "DELETE", Path: ppath, Query: gapi.Q("supportsAllDrives", "true"), Headers: hdr}
			if _, err := s.API.Do(ctx, req); err != nil {
				return nil, err
			}
			return map[string]any{"revoked": true, "file": fileInfo, "permission": p.summary()}, nil
		}
		upd := map[string]any{"role": orDefault(a.Role, p.Role)}
		if a.ExpirationTime != "" {
			upd["expirationTime"] = a.ExpirationTime
		}
		var got permission
		req := &gapi.Request{API: gapi.Drive, Method: "PATCH", Path: ppath, Query: gapi.Q("supportsAllDrives", "true", "fields", permFields), Body: upd, Headers: hdr}
		if err := s.call(ctx, req, &got); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true, "file": fileInfo, "permission": got.summary()}, nil
	}

	// transfer_owner
	q := gapi.Q("supportsAllDrives", "true", "fields", permFields, "transferOwnership", "true")
	if a.MoveToNewOwnersRoot {
		q.Set("moveToNewOwnersRoot", "true")
	}
	var p permission
	body = map[string]any{"type": "user", "role": "owner", "emailAddress": strings.TrimSpace(a.NewOwnerEmail)}
	if err := s.call(ctx, &gapi.Request{API: gapi.Drive, Method: "POST", Path: permsPath, Query: q, Body: body, Headers: hdr}, &p); err != nil {
		return nil, keyedNotFound(err, f.ref(), hdr)
	}
	var prev []string
	for i := range f.Owners {
		prev = append(prev, personText(&f.Owners[i]))
	}
	return map[string]any{"transferred": true, "file": fileInfo, "new_owner": a.NewOwnerEmail, "previous_owners": prev,
		"note": "The previous owner keeps editor access."}, nil
}

// Outcomes of one sharing change.
const (
	outcomeDone      = "done"      // Google confirmed the change
	outcomeFailed    = "failed"    // Google refused it; nothing changed
	outcomeUnknown   = "unknown"   // it may or may not have been applied
	outcomeNotSent   = "not_sent"  // it was never sent
	outcomeUnchanged = "unchanged" // nothing to do: it was already so
)

// sendInOrder sends sharing changes in one ordered batch (Drive rejects
// concurrent sharing changes to one file) and classifies each answer with
// gapi's outcome rules: 2xx is done (also when Google's answer was too large
// to return), a 4xx other than 408 is a refusal, and anything else (not
// performed for sure, 408, 5xx) is unknown. When the batch itself fails, every
// change is unknown: the bridge may have performed some before the failure.
func (s *Service) sendInOrder(ctx context.Context, reqs []*gapi.Request) ([]*gapi.Response, []string, []error) {
	outcomes, errs := make([]string, len(reqs)), make([]error, len(reqs))
	resps, err := s.API.Batch(ctx, false, reqs...)
	for i := range reqs {
		if err != nil {
			outcomes[i], errs[i] = outcomeUnknown, err
			continue
		}
		switch resps[i].Outcome() {
		case gapi.Done:
			outcomes[i] = outcomeDone
		case gapi.Failed:
			outcomes[i], errs[i] = outcomeFailed, resps[i].Err()
		default:
			outcomes[i], errs[i] = outcomeUnknown, resps[i].Err()
		}
	}
	if err != nil {
		resps = make([]*gapi.Response, len(reqs))
	}
	return resps, outcomes, errs
}

// unknownText explains an outcome-unknown error.
func unknownText(err error) string {
	msg := mcpText(err)
	switch {
	case strings.Contains(msg, "may or may not"):
		return msg
	case gapi.StatusOf(err) == 0:
		return "the request did not complete, so it may or may not have been applied (" + msg + ")"
	}
	return "Google's answer does not say whether it was applied, so it may or may not have been: check before retrying (" + msg + ")"
}

// grantBatch shares a file with several recipients in one ordered round trip
// and reports every recipient's outcome.
func (s *Service) grantBatch(ctx context.Context, a accessArgs, recips []recipient, permsPath string, hdr map[string]string, fileInfo map[string]any) (any, error) {
	type result struct {
		Who        string         `json:"who"`
		OK         bool           `json:"ok"`
		Outcome    string         `json:"outcome"` // shared, failed, unknown, invalid (not sent)
		Permission map[string]any `json:"permission,omitempty"`
		Error      string         `json:"error,omitempty"`
	}
	results := make([]result, len(recips))
	var reqs []*gapi.Request
	var idx []int
	for i, r := range recips {
		who := r.Email
		if r.ShareType == "domain" {
			who = r.Domain
		}
		results[i].Who = who
		if r.ShareType == "anyone" {
			results[i].Who = "anyone with the link"
		}
		b, err := permissionBody(r.ShareType, who, r.Role, r.ExpirationTime, nil)
		if err != nil {
			results[i].Outcome, results[i].Error = "invalid", mcpText(err)+" (not sent)"
			continue
		}
		reqs = append(reqs, &gapi.Request{API: gapi.Drive, Method: "POST", Path: permsPath, Query: s.createQuery(b["type"].(string), a), Body: b, Headers: hdr})
		idx = append(idx, i)
	}
	if len(reqs) > 0 {
		resps, outcomes, errs := s.sendInOrder(ctx, reqs)
		for j, i := range idx {
			switch outcomes[j] {
			case outcomeDone:
				results[i].OK, results[i].Outcome = true, "shared"
				var p permission
				if resps[j].Decode(&p) == nil && p.ID != "" {
					results[i].Permission = p.summary()
				}
			case outcomeUnknown:
				results[i].Outcome, results[i].Error = outcomeUnknown, unknownText(errs[j])
			default:
				results[i].Outcome, results[i].Error = outcomeFailed, mcpText(errs[j])
			}
		}
	}
	counts := map[string]int{}
	for _, r := range results {
		counts[r.Outcome]++
	}
	out := map[string]any{"file": fileInfo, "succeeded": counts["shared"], "failed": len(results) - counts["shared"], "results": results}
	if n := counts[outcomeUnknown]; n > 0 {
		out["unknown"] = n
		out["warning"] = fmt.Sprintf("%d share(s) may or may not have been applied (outcome \"unknown\"): check get_drive_file_permissions before retrying them.", n)
	}
	if counts["shared"] == 0 { // nothing was confirmed: report it as an error, with every recipient's outcome
		text, err := mcp.JSONText(out)
		if err != nil {
			return nil, err
		}
		return mcp.ToolResult{Content: []mcp.ToolContent{{Type: "text", Text: text}}, IsError: true}, nil
	}
	return out, nil
}

// findPermission returns the permission with permissionID, or the one for
// who (an email, a domain, or "anyone").
func (s *Service) findPermission(ctx context.Context, f *file, permissionID, who string) (*permission, error) {
	perms, err := s.listPermissions(ctx, f.ref())
	if err != nil {
		return nil, err
	}
	who = strings.ToLower(strings.TrimSpace(who))
	for i := range perms {
		p := &perms[i]
		switch {
		case permissionID != "" && p.ID == permissionID,
			permissionID == "" && who == "anyone" && p.Type == "anyone",
			permissionID == "" && who != "" && (strings.EqualFold(p.EmailAddress, who) || (p.Type == "domain" && strings.EqualFold(p.Domain, who))):
			return p, nil
		}
	}
	var have []string
	for _, p := range perms {
		id := p.EmailAddress
		if id == "" {
			id = p.Domain
		}
		if p.Type == "anyone" {
			id = "anyone"
		}
		have = append(have, p.ID+" ("+strings.TrimSpace(id+" "+p.Role)+")")
	}
	target := permissionID
	if target == "" {
		target = who
	}
	return nil, mcp.UserErr("%q has no permission %q; its permissions are: %s", f.Name, target, strings.Join(have, ", "))
}

// ---------------------------------------------------------------------------
// set_drive_file_permissions

type setPermsArgs struct {
	FileID                       string `json:"file_id"`
	LinkSharing                  string `json:"link_sharing"`
	WritersCanShare              *bool  `json:"writers_can_share"`
	CopyRequiresWriterPermission *bool  `json:"copy_requires_writer_permission"`
}

// linkRank orders "anyone with the link" access: off < reader < commenter < writer.
func linkRank(role string) int {
	switch role {
	case "reader":
		return 1
	case "commenter":
		return 2
	case "writer":
		return 3
	}
	return 0
}

// sharingStep is one change set_drive_file_permissions makes, with its outcome.
type sharingStep struct {
	Change  string `json:"change"`
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
	err     error
}

// setPermissions applies the restrictions (writers_can_share,
// copy_requires_writer_permission) first, as their own request, and changes
// link sharing only afterwards. A link-sharing change that opens the file up
// further is not sent unless Google confirmed the restrictions, so a file never
// becomes more public without the restrictions that were asked for; narrowing
// link sharing (off, or a lower role) is still sent, since it only removes
// access. Every step's outcome is reported.
func (s *Service) setPermissions(ctx context.Context, a setPermsArgs) (any, error) {
	if a.LinkSharing == "" && a.WritersCanShare == nil && a.CopyRequiresWriterPermission == nil {
		return nil, mcp.UserErr("give at least one of link_sharing, writers_can_share or copy_requires_writer_permission")
	}
	if a.LinkSharing != "" {
		if err := ws.OneOf("link_sharing", a.LinkSharing, "off", "reader", "commenter", "writer"); err != nil {
			return nil, err
		}
	}
	f, err := s.resolve(ctx, "file_id", a.FileID, sharingFields, true)
	if err != nil {
		return nil, err
	}

	// Plan every change before sending any.
	var restrict *gapi.Request
	var restrictChanges []string
	if a.WritersCanShare != nil || a.CopyRequiresWriterPermission != nil {
		body := map[string]any{}
		if a.WritersCanShare != nil {
			body["writersCanShare"] = *a.WritersCanShare
			restrictChanges = append(restrictChanges, map[bool]string{true: "editors can share", false: "only the owner can share"}[*a.WritersCanShare])
		}
		if a.CopyRequiresWriterPermission != nil {
			body["copyRequiresWriterPermission"] = *a.CopyRequiresWriterPermission
			restrictChanges = append(restrictChanges, map[bool]string{true: "viewers cannot copy, print or download", false: "viewers can copy, print and download"}[*a.CopyRequiresWriterPermission])
		}
		restrict = &gapi.Request{API: gapi.Drive, Method: "PATCH", Path: filePath(f.ID), Query: gapi.Q("supportsAllDrives", "true", "fields", "id"), Body: body,
			Headers: keyHeaders(f.ref())}
	}
	var linkReqs []*gapi.Request
	var linkChanges []string
	var linkNoop *sharingStep
	widens := false
	if a.LinkSharing != "" {
		perms, known, err := s.permissionsOf(ctx, f)
		if err != nil {
			return nil, err
		}
		if !known {
			why := "Google Drive only lets people who can share a file see and change its sharing"
			if can, ok := canShare(f); ok && !can {
				why = "this Google account is not allowed to share it"
			}
			return nil, mcp.UserErr("cannot change link sharing of %q: %s. Nothing was changed; ask the file's owner to do it.", f.Name, why)
		}
		var anyone []permission
		for _, p := range perms {
			if p.Type == "anyone" {
				anyone = append(anyone, p)
			}
		}
		current := ""
		if len(anyone) > 0 {
			current = anyone[0].Role
		}
		permsPath := gapi.Path("/files/%s/permissions", f.ID)
		hdr := keyHeaders(f.ref())
		switch {
		case a.LinkSharing == "off" && len(anyone) == 0:
			linkNoop = &sharingStep{Change: "link sharing was already off", Outcome: outcomeUnchanged}
		case a.LinkSharing == "off":
			for _, p := range anyone {
				linkReqs = append(linkReqs, &gapi.Request{API: gapi.Drive, Method: "DELETE", Path: permsPath + gapi.Path("/%s", p.ID), Query: gapi.Q("supportsAllDrives", "true"), Headers: hdr})
				linkChanges = append(linkChanges, "link sharing turned off: removed anyone-with-the-link "+p.Role+" access (only people with access can open it)")
			}
		case current == a.LinkSharing:
			linkNoop = &sharingStep{Change: "anyone with the link was already " + a.LinkSharing, Outcome: outcomeUnchanged}
		case len(anyone) > 0:
			linkReqs = append(linkReqs, &gapi.Request{API: gapi.Drive, Method: "PATCH", Path: permsPath + gapi.Path("/%s", anyone[0].ID),
				Query: gapi.Q("supportsAllDrives", "true", "fields", "id,type,role"), Body: map[string]any{"role": a.LinkSharing}, Headers: hdr})
			linkChanges = append(linkChanges, "anyone with the link: "+current+" -> "+a.LinkSharing)
		default:
			linkReqs = append(linkReqs, &gapi.Request{API: gapi.Drive, Method: "POST", Path: permsPath,
				Query:   gapi.Q("supportsAllDrives", "true", "fields", "id,type,role"),
				Body:    map[string]any{"type": "anyone", "role": a.LinkSharing, "allowFileDiscovery": false},
				Headers: hdr})
			linkChanges = append(linkChanges, "anyone with the link can now open it as "+a.LinkSharing)
		}
		widens = linkRank(a.LinkSharing) > linkRank(current)
	}

	// 1. The restrictions, on their own.
	var steps []sharingStep
	restrictionsOK := true
	if restrict != nil {
		_, outcomes, errs := s.sendInOrder(ctx, []*gapi.Request{restrict})
		steps = append(steps, sharingStep{Change: strings.Join(restrictChanges, "; "), Outcome: outcomes[0], err: errs[0]})
		restrictionsOK = outcomes[0] == outcomeDone
	}
	// 2. Link sharing, once the restrictions are confirmed (or when it only narrows access).
	if linkNoop != nil {
		steps = append(steps, *linkNoop)
	}
	if len(linkReqs) > 0 {
		if !restrictionsOK && widens {
			for _, c := range linkChanges {
				steps = append(steps, sharingStep{Change: c, Outcome: outcomeNotSent,
					Error: "not sent because the restrictions above were not confirmed, so the file was not made more widely available"})
			}
		} else {
			_, outcomes, errs := s.sendInOrder(ctx, linkReqs)
			for i := range linkReqs {
				steps = append(steps, sharingStep{Change: linkChanges[i], Outcome: outcomes[i], err: errs[i]})
			}
		}
	}

	complete, applied := true, 0
	for i := range steps {
		st := &steps[i]
		switch st.Outcome {
		case outcomeDone:
			applied++
		case outcomeUnchanged:
		case outcomeUnknown:
			complete, st.Error = false, unknownText(st.err)
		default:
			complete = false
			if st.err != nil {
				st.Error = mcpText(st.err)
			}
		}
	}
	if complete {
		var changes []string
		for i, st := range steps {
			if i == 0 && restrict != nil { // the restrictions step: list each one
				changes = append(changes, restrictChanges...)
				continue
			}
			changes = append(changes, st.Change)
		}
		return map[string]any{"updated": true, "file_id": f.ID, "name": f.Name, "url": f.WebViewLink, "changes": changes}, nil
	}
	if len(steps) == 1 && steps[0].Outcome == outcomeFailed {
		return nil, steps[0].err // one change, refused by Google: its own error says it all
	}
	summary := "The sharing change was not made."
	if applied > 0 {
		summary = "Only part of the sharing change was made."
	}
	out := map[string]any{"error": summary, "applied_steps": applied, "file_id": f.ID, "name": f.Name, "url": f.WebViewLink, "steps": steps,
		"next_step": "Check the file's current sharing with get_drive_file_permissions before retrying; a step with outcome \"unknown\" may or may not have been applied."}
	text, err := mcp.JSONText(out)
	if err != nil {
		return nil, err
	}
	return mcp.ToolResult{Content: []mcp.ToolContent{{Type: "text", Text: text}}, IsError: true}, nil
}
