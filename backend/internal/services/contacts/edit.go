package contacts

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/gapi"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

type phoneIn struct {
	Number string `json:"number"`
	Value  string `json:"value"` // alias
	Type   string `json:"type"`
}

type emailIn struct {
	Address string `json:"address"`
	Value   string `json:"value"` // alias
	Type    string `json:"type"`
}

type orgIn struct {
	Name       string `json:"name"`
	Title      string `json:"title"`
	Department string `json:"department"`
}

type urlIn struct {
	URL   string `json:"url"`
	Value string `json:"value"`
	Type  string `json:"type"`
}

type udIn struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type relIn struct {
	Person string `json:"person"`
	Type   string `json:"type"`
}

// contactArgs are the editable fields of one contact.
type contactArgs struct {
	ContactID    string        `json:"contact_id"`
	GivenName    *string       `json:"given_name"`
	FamilyName   *string       `json:"family_name"`
	Phones       []phoneIn     `json:"phones"`
	Emails       []emailIn     `json:"emails"`
	Orgs         []orgIn       `json:"organizations"`
	Nicknames    ws.StringList `json:"nicknames"`
	URLs         []urlIn       `json:"urls"`
	UserDefined  []udIn        `json:"user_defined"`
	Relations    []relIn       `json:"relations"`
	Notes        *string       `json:"notes"`
	Address      *string       `json:"address"`
	Birthday     *string       `json:"birthday"`
	PhonesMode   string        `json:"phones_mode"`
	EmailsMode   string        `json:"emails_mode"`
	OrgsMode     string        `json:"organizations_mode"`
	NicksMode    string        `json:"nicknames_mode"`
	URLsMode     string        `json:"urls_mode"`
	UDMode       string        `json:"user_defined_mode"`
	RelsMode     string        `json:"relations_mode"`
	Phone        string        `json:"phone"` // single-value shortcuts
	Email        string        `json:"email"`
	Organization string        `json:"organization"`
	JobTitle     string        `json:"job_title"`
}

type manageArgs struct {
	Action string `json:"action"`
	contactArgs
}

// listField is one multi-valued People API field with its merge key.
type listField struct {
	api  string // People API field
	mode string
	vals []map[string]any
	key  func(map[string]any) string
}

var nonDigits = regexp.MustCompile(`[^0-9+]`)

func lowerKey(field string) func(map[string]any) string {
	return func(m map[string]any) string { return strings.ToLower(strings.TrimSpace(str(m, field))) }
}

func (c *contactArgs) fields() []listField {
	var phones, emails, orgs, nicks, urls, ud, rels []map[string]any
	if c.Phone != "" {
		c.Phones = append(c.Phones, phoneIn{Number: c.Phone})
	}
	if c.Email != "" {
		c.Emails = append(c.Emails, emailIn{Address: c.Email})
	}
	if c.Organization != "" || c.JobTitle != "" {
		c.Orgs = append(c.Orgs, orgIn{Name: c.Organization, Title: c.JobTitle})
	}
	for _, p := range c.Phones {
		v := p.Number
		if v == "" {
			v = p.Value
		}
		phones = append(phones, omitEmpty(map[string]any{"value": v, "type": p.Type}))
	}
	for _, e := range c.Emails {
		v := e.Address
		if v == "" {
			v = e.Value
		}
		emails = append(emails, omitEmpty(map[string]any{"value": v, "type": e.Type}))
	}
	for _, o := range c.Orgs {
		orgs = append(orgs, omitEmpty(map[string]any{"name": o.Name, "title": o.Title, "department": o.Department}))
	}
	for _, n := range c.Nicknames {
		nicks = append(nicks, map[string]any{"value": n})
	}
	for _, u := range c.URLs {
		v := u.URL
		if v == "" {
			v = u.Value
		}
		urls = append(urls, omitEmpty(map[string]any{"value": v, "type": u.Type}))
	}
	for _, u := range c.UserDefined {
		ud = append(ud, map[string]any{"key": u.Key, "value": u.Value})
	}
	for _, r := range c.Relations {
		rels = append(rels, omitEmpty(map[string]any{"person": r.Person, "type": r.Type}))
	}
	return []listField{
		{"phoneNumbers", c.PhonesMode, phones, func(m map[string]any) string {
			if cf := str(m, "canonicalForm"); cf != "" {
				return cf
			}
			return nonDigits.ReplaceAllString(str(m, "value"), "")
		}},
		{"emailAddresses", c.EmailsMode, emails, lowerKey("value")},
		{"organizations", c.OrgsMode, orgs, func(m map[string]any) string {
			return strings.ToLower(str(m, "name") + "|" + str(m, "title") + "|" + str(m, "department"))
		}},
		{"nicknames", c.NicksMode, nicks, lowerKey("value")},
		{"urls", c.URLsMode, urls, lowerKey("value")},
		{"userDefined", c.UDMode, ud, lowerKey("key")},
		{"relations", c.RelsMode, rels, func(m map[string]any) string {
			return strings.ToLower(str(m, "person") + "|" + str(m, "type"))
		}},
	}
}

func omitEmpty(m map[string]any) map[string]any {
	for k, v := range m {
		if s, ok := v.(string); ok && s == "" {
			delete(m, k)
		}
	}
	return m
}

func merge(existing []map[string]any, f listField) ([]map[string]any, error) {
	switch f.mode {
	case "", "merge":
		out := append([]map[string]any(nil), existing...)
		seen := map[string]bool{}
		for _, e := range existing {
			seen[f.key(e)] = true
		}
		for _, v := range f.vals {
			if k := f.key(v); !seen[k] {
				out = append(out, v)
				seen[k] = true
			}
		}
		return out, nil
	case "replace":
		return f.vals, nil
	case "remove":
		drop := map[string]bool{}
		for _, v := range f.vals {
			drop[f.key(v)] = true
		}
		var out []map[string]any
		for _, e := range existing {
			if !drop[f.key(e)] {
				out = append(out, e)
			}
		}
		return out, nil
	}
	return nil, mcp.UserErr("%s mode must be merge, replace or remove", f.api)
}

var birthdayRE = regexp.MustCompile(`^(\d{4}|-)-(\d{2})-(\d{2})$`)

func parseBirthday(s string) (map[string]any, error) {
	m := birthdayRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return nil, mcp.UserErr("birthday must be YYYY-MM-DD or --MM-DD")
	}
	d := map[string]any{}
	mo, _ := strconv.Atoi(m[2])
	da, _ := strconv.Atoi(m[3])
	if m[1] != "-" {
		y, _ := strconv.Atoi(m[1])
		d["year"] = y
	}
	if mo < 1 || mo > 12 || da < 1 || da > 31 {
		return nil, mcp.UserErr("birthday %q is not a valid date", s)
	}
	d["month"], d["day"] = mo, da
	return d, nil
}

// body builds a Person body (and its update mask) from the arguments; existing
// is the current contact for updates (nil for create).
func (c *contactArgs) body(existing person) (map[string]any, []string, error) {
	p := map[string]any{}
	var mask []string
	if c.GivenName != nil || c.FamilyName != nil {
		name := map[string]any{}
		if names := list(existing, "names"); len(names) > 0 {
			// Keep the other writable parts (middle name, prefix, suffix, phonetic names).
			for _, k := range []string{"givenName", "familyName", "middleName", "honorificPrefix", "honorificSuffix",
				"phoneticGivenName", "phoneticFamilyName", "phoneticMiddleName", "phoneticHonorificPrefix", "phoneticHonorificSuffix"} {
				if v := str(names[0], k); v != "" {
					name[k] = v
				}
			}
		}
		if c.GivenName != nil {
			name["givenName"] = *c.GivenName
		}
		if c.FamilyName != nil {
			name["familyName"] = *c.FamilyName
		}
		p["names"] = []any{omitEmpty(name)}
		mask = append(mask, "names")
	}
	for _, f := range c.fields() {
		if len(f.vals) == 0 && f.mode != "replace" {
			continue
		}
		vals, err := merge(list(existing, f.api), f)
		if err != nil {
			return nil, nil, err
		}
		if vals == nil {
			vals = []map[string]any{}
		}
		p[f.api] = vals
		mask = append(mask, f.api)
	}
	if c.Notes != nil {
		p["biographies"] = []any{map[string]any{"value": *c.Notes, "contentType": "TEXT_PLAIN"}}
		mask = append(mask, "biographies")
	}
	if c.Address != nil {
		p["addresses"] = []any{map[string]any{"formattedValue": *c.Address}}
		if strings.TrimSpace(*c.Address) == "" {
			p["addresses"] = []any{}
		}
		mask = append(mask, "addresses")
	}
	if c.Birthday != nil {
		if strings.TrimSpace(*c.Birthday) == "" {
			p["birthdays"] = []any{}
		} else {
			d, err := parseBirthday(*c.Birthday)
			if err != nil {
				return nil, nil, err
			}
			p["birthdays"] = []any{map[string]any{"date": d}}
		}
		mask = append(mask, "birthdays")
	}
	sort.Strings(mask)
	return p, mask, nil
}

func (s *Service) manage(ctx context.Context, a manageArgs) (any, error) {
	switch a.Action {
	case "create":
		body, mask, err := a.body(nil)
		if err != nil {
			return nil, err
		}
		if len(mask) == 0 {
			return nil, mcp.UserErr("give at least a name, email or phone number for the new contact")
		}
		var p person
		if err := s.API.Post(ctx, gapi.People, "/people:createContact", gapi.Q("personFields", detailedFields), body, &p); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "contact": format(p, true)}, nil
	case "update":
		rn, err := personName(a.ContactID)
		if err != nil {
			return nil, err
		}
		var cur person
		if err := s.API.Get(ctx, gapi.People, rnPath(rn), gapi.Q("personFields", detailedFields), &cur); err != nil {
			return nil, err
		}
		body, mask, err := a.body(cur)
		if err != nil {
			return nil, err
		}
		if len(mask) == 0 {
			return nil, mcp.UserErr("nothing to update: give the fields to change")
		}
		setSources(body, cur)
		var p person
		if err := s.API.Patch(ctx, gapi.People, rnPath(rn)+":updateContact",
			gapi.Q("updatePersonFields", strings.Join(mask, ","), "personFields", detailedFields), body, &p); err != nil {
			if gapi.StatusOf(err) == 400 && strings.Contains(err.Error(), "etag") {
				return nil, mcp.UserErr("the contact changed while it was being updated; try again")
			}
			return nil, err
		}
		return map[string]any{"updated": true, "updated_fields": mask, "contact": format(p, true)}, nil
	case "delete":
		rn, err := personName(a.ContactID)
		if err != nil {
			return nil, err
		}
		if err := s.API.Delete(ctx, gapi.People, rnPath(rn)+":deleteContact", nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "resource_name": rn}, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete")
}

type batchArgs struct {
	Action     string            `json:"action"`
	Contacts   []json.RawMessage `json:"contacts"`
	Updates    []json.RawMessage `json:"updates"`
	ContactIDs ws.StringList     `json:"contact_ids"`
}

func decodeContact(raw json.RawMessage) (contactArgs, error) {
	var c contactArgs
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, mcp.UserErr("invalid contact %s: %v", clip(string(raw)), err)
	}
	return c, nil
}

func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

func (s *Service) batch(ctx context.Context, a batchArgs) (any, error) {
	switch a.Action {
	case "create":
		if len(a.Contacts) == 0 || len(a.Contacts) > 200 {
			return nil, mcp.UserErr("contacts must hold 1 to 200 contacts")
		}
		var items []map[string]any
		for _, raw := range a.Contacts {
			c, err := decodeContact(raw)
			if err != nil {
				return nil, err
			}
			body, mask, err := c.body(nil)
			if err != nil {
				return nil, err
			}
			if len(mask) == 0 {
				return nil, mcp.UserErr("every contact needs at least a name, email or phone")
			}
			items = append(items, map[string]any{"contactPerson": body})
		}
		var out struct {
			CreatedPeople []struct {
				Person person `json:"person"`
			} `json:"createdPeople"`
		}
		if err := s.API.Post(ctx, gapi.People, "/people:batchCreateContacts", nil, map[string]any{"contacts": items, "readMask": defaultFields}, &out); err != nil {
			return nil, err
		}
		var created []map[string]any
		for _, c := range out.CreatedPeople {
			created = append(created, format(c.Person, false))
		}
		return map[string]any{"created": len(created), "contacts": created}, nil
	case "update":
		if len(a.Updates) == 0 || len(a.Updates) > 200 {
			return nil, mcp.UserErr("updates must hold 1 to 200 objects with contact_id and fields")
		}
		var ups []contactArgs
		var names []string
		for _, raw := range a.Updates {
			c, err := decodeContact(raw)
			if err != nil {
				return nil, err
			}
			rn, err := personName(c.ContactID)
			if err != nil {
				return nil, err
			}
			c.ContactID = rn
			ups = append(ups, c)
			names = append(names, rn)
		}
		cur, err := s.batchGetPeople(ctx, names, detailedFields)
		if err != nil {
			return nil, err
		}
		byName := map[string]person{}
		for _, r := range cur {
			byName[r.RequestedResourceName] = r.Person
		}
		contacts := map[string]any{}
		maskSet := map[string]bool{}
		for _, c := range ups {
			existing := byName[c.ContactID]
			if existing == nil {
				return nil, mcp.UserErr("contact %s was not found", c.ContactID)
			}
			// In a batch every list field given replaces the old list.
			for _, f := range []struct {
				given bool
				mode  *string
			}{
				{len(c.Phones) > 0 || c.Phone != "", &c.PhonesMode}, {len(c.Emails) > 0 || c.Email != "", &c.EmailsMode},
				{len(c.Orgs) > 0 || c.Organization != "" || c.JobTitle != "", &c.OrgsMode}, {len(c.Nicknames) > 0, &c.NicksMode},
				{len(c.URLs) > 0, &c.URLsMode}, {len(c.UserDefined) > 0, &c.UDMode}, {len(c.Relations) > 0, &c.RelsMode},
			} {
				if f.given && *f.mode == "" {
					*f.mode = "replace"
				}
			}
			body, mask, err := c.body(existing)
			if err != nil {
				return nil, err
			}
			setSources(body, existing)
			contacts[c.ContactID] = body
			for _, f := range mask {
				maskSet[f] = true
			}
		}
		if len(maskSet) == 0 {
			return nil, mcp.UserErr("nothing to update")
		}
		var mask []string
		for f := range maskSet {
			mask = append(mask, f)
		}
		sort.Strings(mask)
		// Fields in the shared mask that one contact did not set keep their current values.
		for name, b := range contacts {
			body := b.(map[string]any)
			for _, f := range mask {
				if _, ok := body[f]; !ok {
					body[f] = byName[name][f]
				}
			}
		}
		var out struct {
			UpdateResult map[string]struct {
				Person person `json:"person"`
			} `json:"updateResult"`
		}
		if err := s.API.Post(ctx, gapi.People, "/people:batchUpdateContacts", nil,
			map[string]any{"contacts": contacts, "updateMask": strings.Join(mask, ","), "readMask": defaultFields}, &out); err != nil {
			return nil, err
		}
		var updated []map[string]any
		for _, r := range out.UpdateResult {
			updated = append(updated, format(r.Person, false))
		}
		return map[string]any{"updated": len(updated), "updated_fields": mask, "contacts": updated}, nil
	case "delete":
		if len(a.ContactIDs) == 0 || len(a.ContactIDs) > 500 {
			return nil, mcp.UserErr("contact_ids must hold 1 to 500 IDs")
		}
		var names []string
		for _, id := range a.ContactIDs {
			rn, err := personName(id)
			if err != nil {
				return nil, err
			}
			names = append(names, rn)
		}
		if err := s.API.Post(ctx, gapi.People, "/people:batchDeleteContacts", nil, map[string]any{"resourceNames": names}, nil); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": len(names), "resource_names": names}, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete")
}

type groupArgs struct {
	Action           string        `json:"action"`
	GroupID          string        `json:"group_id"`
	Name             string        `json:"name"`
	DeleteContacts   bool          `json:"delete_contacts"`
	AddContactIDs    ws.StringList `json:"add_contact_ids"`
	RemoveContactIDs ws.StringList `json:"remove_contact_ids"`
}

func (s *Service) manageGroup(ctx context.Context, a groupArgs) (any, error) {
	if a.Action == "create" {
		if err := ws.Need("name", a.Name); err != nil {
			return nil, err
		}
		var g map[string]any
		if err := s.API.Post(ctx, gapi.People, "/contactGroups", nil, map[string]any{"contactGroup": map[string]any{"name": a.Name}}, &g); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "group": formatGroup(g)}, nil
	}
	rn, err := groupName(a.GroupID)
	if err != nil {
		return nil, err
	}
	switch a.Action {
	case "update":
		if err := ws.Need("name", a.Name); err != nil {
			return nil, err
		}
		var cur map[string]any
		if err := s.API.Get(ctx, gapi.People, rnPath(rn), gapi.Q("groupFields", groupFields), &cur); err != nil {
			return nil, err
		}
		var g map[string]any
		body := map[string]any{"contactGroup": map[string]any{"name": a.Name, "etag": cur["etag"]}, "updateGroupFields": "name"}
		if err := s.API.Put(ctx, gapi.People, rnPath(rn), nil, body, &g); err != nil {
			return nil, err
		}
		return map[string]any{"updated": true, "group": formatGroup(g)}, nil
	case "delete":
		q := gapi.Q()
		if a.DeleteContacts {
			q.Set("deleteContacts", "true")
		}
		if err := s.API.Delete(ctx, gapi.People, rnPath(rn), q); err != nil {
			return nil, err
		}
		return map[string]any{"deleted": true, "group_id": strings.TrimPrefix(rn, "contactGroups/"), "contacts_deleted": a.DeleteContacts}, nil
	case "modify_members":
		if len(a.AddContactIDs) == 0 && len(a.RemoveContactIDs) == 0 {
			return nil, mcp.UserErr("give add_contact_ids and/or remove_contact_ids")
		}
		conv := func(ids []string) ([]string, error) {
			var out []string
			for _, id := range ids {
				n, err := personName(id)
				if err != nil {
					return nil, err
				}
				out = append(out, n)
			}
			return out, nil
		}
		add, err := conv(a.AddContactIDs)
		if err != nil {
			return nil, err
		}
		remove, err := conv(a.RemoveContactIDs)
		if err != nil {
			return nil, err
		}
		body := map[string]any{}
		if len(add) > 0 {
			body["resourceNamesToAdd"] = add
		}
		if len(remove) > 0 {
			body["resourceNamesToRemove"] = remove
		}
		var out struct {
			NotFound      []string `json:"notFoundResourceNames"`
			CannotRemoveL []string `json:"canNotRemoveLastContactGroupResourceNames"`
		}
		if err := s.API.Post(ctx, gapi.People, rnPath(rn)+"/members:modify", nil, body, &out); err != nil {
			return nil, err
		}
		res := map[string]any{"ok": true, "added": len(add), "removed": len(remove)}
		if len(out.NotFound) > 0 {
			res["not_found"] = out.NotFound
		}
		if len(out.CannotRemoveL) > 0 {
			res["could_not_remove_last_group"] = out.CannotRemoveL
		}
		return res, nil
	}
	return nil, ws.OneOf("action", a.Action, "create", "update", "delete", "modify_members")
}

// setSources adds what updateContact checks for concurrent changes: the
// contact's etag and its CONTACT metadata sources (each with its own etag).
func setSources(body map[string]any, cur person) {
	body["etag"] = cur["etag"]
	md, _ := cur["metadata"].(map[string]any)
	srcs, _ := md["sources"].([]any)
	var keep []any
	for _, x := range srcs {
		if src, ok := x.(map[string]any); ok && str(src, "type") == "CONTACT" {
			keep = append(keep, map[string]any{"type": "CONTACT", "id": src["id"], "etag": src["etag"]})
		}
	}
	if len(keep) > 0 {
		body["metadata"] = map[string]any{"sources": keep}
	}
}
