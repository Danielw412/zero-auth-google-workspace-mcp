// Package contacts is the Google Contacts service module (People API): the
// user's contacts, "other contacts" (people they emailed), the Workspace
// directory, and contact groups, through Apps Script (Workspace.gs).
package contacts

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/server"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/store"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const instructions = `Google Contacts (live through Apps Script):
- search_contacts finds people by name, email or phone in the user's contacts, their "other contacts" (people they have emailed) and, for Workspace accounts, the organization directory: use it to look up email addresses before sending mail or sharing files.
- list_contacts / get_contact read contacts; manage_contact and manage_contacts_batch create, update (merge, replace or remove phone numbers, emails, ...) and delete them; list_contact_groups, get_contact_group and manage_contact_group handle labels/groups. Only change contacts the user asked about.`

const (
	defaultFields  = "names,emailAddresses,phoneNumbers,organizations,metadata"
	detailedFields = "names,nicknames,emailAddresses,phoneNumbers,organizations,biographies,addresses,birthdays,urls,userDefined,relations,memberships,metadata"
	groupFields    = "name,groupType,memberCount,metadata"
)

// Service implements server.Service for Google Contacts.
type Service struct{ ws.Kit }

func New(d server.Deps) *Service { return &Service{Kit: ws.NewKit(d)} }

func (s *Service) Name() string                                      { return "contacts" }
func (s *Service) RegisterStore(context.Context, *store.Store) error { return nil }
func (s *Service) RegisterRoutes(server.RouteRegistrar)              {}
func (s *Service) RegisterActions(server.ActionRegistrar)            {}

const entrySchemas = `
	"phones":{"type":"array","items":{"type":"object","properties":{"number":{"type":"string"},"type":{"type":"string","description":"home, work, mobile, ... or custom"}},"required":["number"],"additionalProperties":false}},
	"emails":{"type":"array","items":{"type":"object","properties":{"address":{"type":"string"},"type":{"type":"string"}},"required":["address"],"additionalProperties":false}},
	"organizations":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"title":{"type":"string"},"department":{"type":"string"}},"additionalProperties":false}},
	"nicknames":{"type":"array","items":{"type":"string"}},
	"urls":{"type":"array","items":{"type":"object","properties":{"url":{"type":"string"},"type":{"type":"string"}},"required":["url"],"additionalProperties":false}},
	"user_defined":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}},"required":["key","value"],"additionalProperties":false}},
	"relations":{"type":"array","items":{"type":"object","properties":{"person":{"type":"string"},"type":{"type":"string","description":"spouse, child, mother, father, parent, sibling, friend, manager, assistant, ... or custom"}},"required":["person"],"additionalProperties":false}},
	"phones_mode":{"type":"string","enum":["merge","replace","remove"],"description":"How phones change an existing contact (default merge: add new ones)"},
	"emails_mode":{"type":"string","enum":["merge","replace","remove"]},
	"organizations_mode":{"type":"string","enum":["merge","replace","remove"]},
	"nicknames_mode":{"type":"string","enum":["merge","replace","remove"]},
	"urls_mode":{"type":"string","enum":["merge","replace","remove"]},
	"user_defined_mode":{"type":"string","enum":["merge","replace","remove"]},
	"relations_mode":{"type":"string","enum":["merge","replace","remove"]},
	"given_name":{"type":"string"},"family_name":{"type":"string"},
	"notes":{"type":"string","description":"Biography/notes text (replaces existing notes)"},
	"address":{"type":"string","description":"Postal address as one line (replaces existing addresses)"},
	"birthday":{"type":"string","description":"YYYY-MM-DD or --MM-DD"}`

func (s *Service) RegisterMCP(reg *mcp.Registry) {
	s.Register(reg, []ws.Tool{
		{
			Name: "search_contacts", Title: "Search contacts", Tier: ws.Core, Kind: ws.Read,
			Description: "Search people by name, email address or phone number. source: contacts (the user's saved contacts), other (people the user has emailed but not saved), directory (the user's Workspace organization), or all (default; contacts, then other, then directory).",
			Schema: `{"type":"object","properties":{
				"query":{"type":"string"},
				"source":{"type":"string","enum":["all","contacts","other","directory"]},
				"page_size":{"type":"integer","minimum":1,"maximum":30,"description":"Results per source (default 10)"}},
				"required":["query"],"additionalProperties":false}`,
			Run: ws.Handler(s.search),
		},
		{
			Name: "get_contact", Title: "Get a contact", Tier: ws.Core, Kind: ws.Read,
			Description: "Get one contact in detail (names, emails, phones, organizations, addresses, birthday, notes, URLs, relations, custom fields, groups).",
			Schema:      `{"type":"object","properties":{"contact_id":{"type":"string","description":"Contact ID (c123...) or resource name (people/c123...)"}},"required":["contact_id"],"additionalProperties":false}`,
			Run:         ws.Handler(s.get),
		},
		{
			Name: "list_contacts", Title: "List contacts", Tier: ws.Core, Kind: ws.Read,
			Description: "List the user's saved contacts with names, emails, phones and organizations.",
			Schema: `{"type":"object","properties":{
				"page_size":{"type":"integer","minimum":1,"maximum":1000,"description":"Default 100"},
				"page_token":{"type":"string"},
				"sort_order":{"type":"string","enum":["LAST_MODIFIED_ASCENDING","LAST_MODIFIED_DESCENDING","FIRST_NAME_ASCENDING","LAST_NAME_ASCENDING"]}},
				"additionalProperties":false}`,
			Run: ws.Handler(s.list),
		},
		{
			Name: "manage_contact", Title: "Create, update or delete a contact", Tier: ws.Core, Kind: ws.Destructive,
			Description: "Create, update or delete one contact. update changes only the given fields; for list fields (phones, emails, organizations, nicknames, urls, user_defined, relations) the *_mode argument says whether to merge (add, default), replace the whole list, or remove the given entries.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete"]},
				"contact_id":{"type":"string","description":"Required for update and delete"},` + entrySchemas + `},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manage),
		},
		{
			Name: "list_contact_groups", Title: "List contact groups", Tier: ws.Extended, Kind: ws.Read,
			Description: "List contact groups (labels), user-defined and system ones, with member counts.",
			Schema: `{"type":"object","properties":{
				"page_size":{"type":"integer","minimum":1,"maximum":1000},"page_token":{"type":"string"}},"additionalProperties":false}`,
			Run: ws.Handler(s.listGroups),
		},
		{
			Name: "get_contact_group", Title: "Get a contact group", Tier: ws.Extended, Kind: ws.Read,
			Description: "Get a contact group with its members' names and email addresses.",
			Schema: `{"type":"object","properties":{
				"group_id":{"type":"string","description":"Group ID or resource name (contactGroups/...)"},
				"max_members":{"type":"integer","minimum":1,"maximum":1000,"description":"Default 100"}},
				"required":["group_id"],"additionalProperties":false}`,
			Run: ws.Handler(s.getGroup),
		},
		{
			Name: "manage_contacts_batch", Title: "Change many contacts", Tier: ws.Complete, Kind: ws.Destructive,
			Description: "Create (contacts: list of contact objects with the same fields as manage_contact), update (updates: list of objects with contact_id plus fields; list fields replace the existing ones) or delete (contact_ids) up to 200 contacts in one request.",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete"]},
				"contacts":{"type":"array","items":{"type":"object"},"maxItems":200},
				"updates":{"type":"array","items":{"type":"object"},"maxItems":200},
				"contact_ids":{"type":"array","items":{"type":"string"},"maxItems":500}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.batch),
		},
		{
			Name: "manage_contact_group", Title: "Manage a contact group", Tier: ws.Complete, Kind: ws.Destructive,
			Description: "Create a contact group (name), rename it (update), delete it (delete_contacts=true also deletes its contacts), or add/remove members (modify_members with add_contact_ids / remove_contact_ids).",
			Schema: `{"type":"object","properties":{
				"action":{"type":"string","enum":["create","update","delete","modify_members"]},
				"group_id":{"type":"string"},
				"name":{"type":"string"},
				"delete_contacts":{"type":"boolean"},
				"add_contact_ids":{"type":"array","items":{"type":"string"}},
				"remove_contact_ids":{"type":"array","items":{"type":"string"}}},
				"required":["action"],"additionalProperties":false}`,
			Run: ws.Handler(s.manageGroup),
		},
	})
	reg.AddInstructions(instructions)
}

// ---------------------------------------------------------------------------
// People resources

type person map[string]any

func personName(id string) (string, error) {
	id = strings.TrimSpace(id)
	if !strings.HasPrefix(id, "people/") && !strings.HasPrefix(id, "otherContacts/") {
		id = "people/" + id
	}
	rest := id[strings.Index(id, "/")+1:]
	if err := ws.CheckID("contact_id", rest); err != nil {
		return "", err
	}
	return id, nil
}

// rnPath turns a resource name (people/c1, otherContacts/c2, contactGroups/g)
// into a URL path with the ID escaped as one segment.
func rnPath(rn string) string {
	i := strings.Index(rn, "/")
	return "/" + rn[:i] + gapi.Path("/%s", rn[i+1:])
}

type batchPerson struct {
	RequestedResourceName string `json:"requestedResourceName"`
	Person                person `json:"person"`
}

// maxNamesQuery keeps each people:batchGet URL well under UrlFetchApp's
// 2,082-character URL limit.
const maxNamesQuery = 1500

// batchGetPeople reads many contacts: the resource names are split into
// GETs short enough for Apps Script, all sent in one bridge round trip.
func (s *Service) batchGetPeople(ctx context.Context, names []string, fields string) ([]batchPerson, error) {
	var reqs []*gapi.Request
	var cur url.Values
	size := 0
	for _, n := range names {
		enc := len(url.QueryEscape(n)) + len("&resourceNames=")
		if cur == nil || size+enc > maxNamesQuery || len(cur["resourceNames"]) >= 200 {
			cur = gapi.Q("personFields", fields)
			size = 0
			reqs = append(reqs, &gapi.Request{API: gapi.People, Method: "GET", Path: "/people:batchGet", Query: cur})
		}
		cur.Add("resourceNames", n)
		size += enc
	}
	var out []batchPerson
	for start := 0; start < len(reqs); start += gapi.MaxBatch {
		resps, err := s.API.Batch(ctx, true, reqs[start:min(len(reqs), start+gapi.MaxBatch)]...)
		if err != nil {
			return nil, err
		}
		for _, r := range resps {
			if err := r.Err(); err != nil {
				return nil, err
			}
			var got struct {
				Responses []batchPerson `json:"responses"`
			}
			if err := r.Decode(&got); err != nil {
				return nil, err
			}
			out = append(out, got.Responses...)
		}
	}
	return out, nil
}

func groupName(id string) (string, error) {
	id = strings.TrimPrefix(strings.TrimSpace(id), "contactGroups/")
	if err := ws.CheckID("group_id", id); err != nil {
		return "", err
	}
	return "contactGroups/" + id, nil
}

func list(p person, field string) []map[string]any {
	raw, _ := p[field].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func str(m map[string]any, k string) string { v, _ := m[k].(string); return v }

// format turns a People API person into compact output.
func format(p person, detailed bool) map[string]any {
	rn := str(p, "resourceName")
	out := map[string]any{"resource_name": rn, "contact_id": rn[strings.Index(rn, "/")+1:]}
	if names := list(p, "names"); len(names) > 0 {
		out["name"] = str(names[0], "displayName")
		if detailed {
			out["given_name"], out["family_name"] = str(names[0], "givenName"), str(names[0], "familyName")
		}
	}
	typed := func(field, key string) []string {
		var vals []string
		for _, e := range list(p, field) {
			v := str(e, key)
			if v == "" {
				continue
			}
			if t := str(e, "formattedType"); t != "" {
				v += " (" + t + ")"
			} else if t := str(e, "type"); t != "" {
				v += " (" + t + ")"
			}
			vals = append(vals, v)
		}
		return vals
	}
	if v := typed("emailAddresses", "value"); len(v) > 0 {
		out["emails"] = v
	}
	if v := typed("phoneNumbers", "value"); len(v) > 0 {
		out["phones"] = v
	}
	var orgs []string
	for _, o := range list(p, "organizations") {
		parts := []string{}
		for _, k := range []string{"title", "department", "name"} {
			if v := str(o, k); v != "" {
				parts = append(parts, v)
			}
		}
		if len(parts) > 0 {
			orgs = append(orgs, strings.Join(parts, ", "))
		}
	}
	if len(orgs) > 0 {
		out["organizations"] = orgs
	}
	if !detailed {
		return out
	}
	if v := typed("addresses", "formattedValue"); len(v) > 0 {
		out["addresses"] = v
	}
	if v := typed("urls", "value"); len(v) > 0 {
		out["urls"] = v
	}
	var nicks []string
	for _, n := range list(p, "nicknames") {
		nicks = append(nicks, str(n, "value"))
	}
	if len(nicks) > 0 {
		out["nicknames"] = nicks
	}
	for _, b := range list(p, "birthdays") {
		if d, ok := b["date"].(map[string]any); ok {
			y, _ := d["year"].(float64)
			mo, _ := d["month"].(float64)
			da, _ := d["day"].(float64)
			if y > 0 {
				out["birthday"] = fmt.Sprintf("%04d-%02d-%02d", int(y), int(mo), int(da))
			} else {
				out["birthday"] = fmt.Sprintf("--%02d-%02d", int(mo), int(da))
			}
		} else if t := str(b, "text"); t != "" {
			out["birthday"] = t
		}
	}
	if bio := list(p, "biographies"); len(bio) > 0 {
		out["notes"] = str(bio[0], "value")
	}
	var rel []string
	for _, r := range list(p, "relations") {
		rel = append(rel, strings.TrimSpace(str(r, "person")+" ("+str(r, "type")+")"))
	}
	if len(rel) > 0 {
		out["relations"] = rel
	}
	ud := map[string]string{}
	for _, u := range list(p, "userDefined") {
		ud[str(u, "key")] = str(u, "value")
	}
	if len(ud) > 0 {
		out["custom_fields"] = ud
	}
	var groups []string
	for _, m := range list(p, "memberships") {
		if g, ok := m["contactGroupMembership"].(map[string]any); ok {
			groups = append(groups, str(g, "contactGroupResourceName"))
		}
	}
	if len(groups) > 0 {
		out["groups"] = groups
	}
	return out
}

// ---------------------------------------------------------------------------

type searchArgs struct {
	Query    string `json:"query"`
	Source   string `json:"source"`
	PageSize int    `json:"page_size"`
}

func (s *Service) search(ctx context.Context, a searchArgs) (any, error) {
	if err := ws.Need("query", a.Query); err != nil {
		return nil, err
	}
	src := a.Source
	if src == "" {
		src = "all"
	}
	if err := ws.OneOf("source", src, "all", "contacts", "other", "directory"); err != nil {
		return nil, err
	}
	size := strconv.Itoa(ws.Clamp(a.PageSize, 10, 1, 30))
	var reqs []*gapi.Request
	var kinds []string
	if src == "all" || src == "contacts" {
		// The People API answers searches from a cache that an empty query warms up.
		warm := gapi.Q("readMask", "names", "pageSize", "1")
		warm.Set("query", "")
		reqs = append(reqs,
			&gapi.Request{API: gapi.People, Method: "GET", Path: "/people:searchContacts", Query: warm},
			&gapi.Request{API: gapi.People, Method: "GET", Path: "/people:searchContacts", Query: gapi.Q("query", a.Query, "readMask", defaultFields, "pageSize", size)})
		kinds = append(kinds, "warmup", "contacts")
	}
	if src == "all" || src == "other" {
		warm := gapi.Q("readMask", "names", "pageSize", "1")
		warm.Set("query", "")
		reqs = append(reqs, &gapi.Request{API: gapi.People, Method: "GET", Path: "/otherContacts:search", Query: warm})
		kinds = append(kinds, "warmup")
		reqs = append(reqs, &gapi.Request{API: gapi.People, Method: "GET", Path: "/otherContacts:search",
			Query: gapi.Q("query", a.Query, "readMask", "names,emailAddresses,phoneNumbers,metadata", "pageSize", size)})
		kinds = append(kinds, "other")
	}
	if src == "all" || src == "directory" {
		reqs = append(reqs, &gapi.Request{API: gapi.People, Method: "GET", Path: "/people:searchDirectoryPeople",
			Query: gapi.Q("query", a.Query, "readMask", defaultFields, "pageSize", size, "sources", "DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE")})
		kinds = append(kinds, "directory")
	}
	resps, err := s.API.Batch(ctx, false, reqs...)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"query": a.Query}
	var notes []string
	total := 0
	for i, r := range resps {
		kind := kinds[i]
		if kind == "warmup" {
			continue
		}
		if err := r.Err(); err != nil {
			if src != "all" {
				return nil, err
			}
			msg := err.Error()
			if e, ok := err.(*gapi.Error); ok {
				msg = e.Message
			}
			notes = append(notes, kind+": "+msg)
			continue
		}
		var body struct {
			Results []struct {
				Person person `json:"person"`
			} `json:"results"`
			People []person `json:"people"`
		}
		if err := r.Decode(&body); err != nil {
			return nil, err
		}
		var found []map[string]any
		for _, res := range body.Results {
			found = append(found, format(res.Person, false))
		}
		for _, p := range body.People {
			found = append(found, format(p, false))
		}
		if found == nil {
			found = []map[string]any{}
		}
		out[kind] = found
		total += len(found)
	}
	out["count"] = total
	if len(notes) > 0 {
		out["unavailable"] = notes
	}
	return out, nil
}

type idArgs struct {
	ContactID string `json:"contact_id"`
}

func (s *Service) get(ctx context.Context, a idArgs) (any, error) {
	rn, err := personName(a.ContactID)
	if err != nil {
		return nil, err
	}
	var p person
	fields := detailedFields
	if strings.HasPrefix(rn, "otherContacts/") {
		return nil, mcp.UserErr("%s is an \"other contact\" (someone the user has emailed but not saved). The People API cannot read those "+
			"one by one: their name, email addresses and phone numbers are in the search_contacts results. To save one, use manage_contact "+
			"with action create and those details", rn)
	}
	if err := s.API.Get(ctx, gapi.People, rnPath(rn), gapi.Q("personFields", fields), &p); err != nil {
		return nil, err
	}
	return format(p, true), nil
}

type listArgs struct {
	PageSize  int    `json:"page_size"`
	PageToken string `json:"page_token"`
	SortOrder string `json:"sort_order"`
}

func (s *Service) list(ctx context.Context, a listArgs) (any, error) {
	var out struct {
		Connections   []person `json:"connections"`
		NextPageToken string   `json:"nextPageToken"`
		TotalPeople   int      `json:"totalPeople"`
	}
	q := gapi.Q("personFields", defaultFields, "pageSize", strconv.Itoa(ws.Clamp(a.PageSize, 100, 1, 1000)),
		"pageToken", a.PageToken, "sortOrder", a.SortOrder)
	if err := s.API.Get(ctx, gapi.People, "/people/me/connections", q, &out); err != nil {
		return nil, err
	}
	contacts := make([]map[string]any, 0, len(out.Connections))
	for _, p := range out.Connections {
		contacts = append(contacts, format(p, false))
	}
	res := map[string]any{"contacts": contacts, "total": out.TotalPeople}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

func (s *Service) listGroups(ctx context.Context, a struct {
	PageSize  int    `json:"page_size"`
	PageToken string `json:"page_token"`
}) (any, error) {
	var out struct {
		ContactGroups []map[string]any `json:"contactGroups"`
		NextPageToken string           `json:"nextPageToken"`
	}
	q := gapi.Q("groupFields", groupFields, "pageSize", strconv.Itoa(ws.Clamp(a.PageSize, 200, 1, 1000)), "pageToken", a.PageToken)
	if err := s.API.Get(ctx, gapi.People, "/contactGroups", q, &out); err != nil {
		return nil, err
	}
	groups := make([]map[string]any, 0, len(out.ContactGroups))
	for _, g := range out.ContactGroups {
		groups = append(groups, formatGroup(g))
	}
	res := map[string]any{"groups": groups}
	if out.NextPageToken != "" {
		res["next_page_token"] = out.NextPageToken
	}
	return res, nil
}

func formatGroup(g map[string]any) map[string]any {
	rn := str(g, "resourceName")
	out := map[string]any{"group_id": strings.TrimPrefix(rn, "contactGroups/"), "resource_name": rn, "name": str(g, "formattedName")}
	if out["name"] == "" {
		out["name"] = str(g, "name")
	}
	if t := str(g, "groupType"); t != "" {
		out["type"] = t
	}
	if n, ok := g["memberCount"].(float64); ok {
		out["member_count"] = int(n)
	}
	return out
}

func (s *Service) getGroup(ctx context.Context, a struct {
	GroupID    string `json:"group_id"`
	MaxMembers int    `json:"max_members"`
}) (any, error) {
	rn, err := groupName(a.GroupID)
	if err != nil {
		return nil, err
	}
	var g map[string]any
	if err := s.API.Get(ctx, gapi.People, rnPath(rn), gapi.Q("groupFields", groupFields, "maxMembers", strconv.Itoa(ws.Clamp(a.MaxMembers, 100, 1, 1000))), &g); err != nil {
		return nil, err
	}
	out := formatGroup(g)
	raw, _ := g["memberResourceNames"].([]any)
	var names []string
	for _, n := range raw {
		if sname, ok := n.(string); ok {
			names = append(names, sname)
		}
	}
	var members []map[string]any
	if len(names) > 0 {
		got, err := s.batchGetPeople(ctx, names, "names,emailAddresses,metadata")
		if err != nil {
			return nil, err
		}
		for _, r := range got {
			if r.Person != nil {
				members = append(members, format(r.Person, false))
			}
		}
	}
	if members == nil {
		members = []map[string]any{}
	}
	out["members"] = members
	return out, nil
}
