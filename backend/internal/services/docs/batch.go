package docs

import (
	"context"
	"encoding/json"
	"fmt"

	ws "github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/workspace"
)

const batchDescription = "Apply several edits to a Google Doc in one atomic batch (all or nothing). operations are friendly objects with a type: " +
	"insert_text (text + location), delete_text / replace_text (start_index, end_index[, text]), format_text (start_index, end_index + bold, italic, " +
	"font_size, text_color, link_url, ...), update_paragraph_style (start_index, end_index + heading_level, named_style_type, alignment, line_spacing, " +
	"indents, spacing, borders), create_bullet_list (start_index, end_index, list_type UNORDERED/ORDERED/CHECKBOX/NONE, nesting_level), insert_table " +
	"(rows, columns + location), insert_page_break, insert_section_break (section_type), insert_image (image_uri), insert_person (email), find_replace " +
	"(find_text, replace_text, match_case), table edits (insert/delete_table_row, insert/delete_table_column, merge/unmerge_table_cells, " +
	"update_table_cell_style, update_table_column_properties, update_table_row_style, pin_table_header_rows; all with table_start_index from " +
	"inspect_doc_structure), update_document_style (margins, page size, background), create/delete_named_range, replace_named_range_content, " +
	"create_header_footer, insert_doc_tab / update_doc_tab / delete_doc_tab. Every operation takes optional tab_id (default: the tab a " +
	"document URL's ?tab= names; pass the plain document ID to find_replace in every tab) and, for text, list, table, image, person and " +
	"named-range operations, segment_id (page and section breaks only go in the body; tables and images not in a footnote). A location is exactly one of: index, end_of_segment=true (append, no index math), after_heading / before_heading (exact heading " +
	"text), or anchor_text with anchor_position before/after; anchored insertions are resolved against the current document and must be sent " +
	"alone in their batch (after a heading that ends the body or is followed by a table, a new normal-text paragraph is opened for the insertion). " +
	"requests passes raw Docs API batchUpdate requests through unchanged (applied after operations) for anything else; with a URL's ?tab= " +
	"each raw request must name its tabId (or tabsCriteria). " +
	"Operations apply in order and each shifts later indices: append with end_of_segment, or order index-based edits from the end of the " +
	"document backwards; use find_replace when possible."

const batchSchema = `{"type":"object","properties":{` + docIDProp + `,
	"operations":{"type":"array","description":"Friendly operations, applied in order","items":{"type":"object","properties":{
		"type":{"type":"string","enum":["insert_text","delete_text","replace_text","format_text","update_paragraph_style","create_bullet_list",
			"insert_table","insert_page_break","insert_section_break","insert_image","insert_person","find_replace","insert_table_row",
			"delete_table_row","insert_table_column","delete_table_column","merge_table_cells","unmerge_table_cells","pin_table_header_rows",
			"update_table_cell_style","update_table_column_properties","update_table_row_style","update_document_style","create_named_range",
			"delete_named_range","replace_named_range_content","create_header_footer","insert_doc_tab","delete_doc_tab","update_doc_tab"]},
		"tab_id":{"type":"string"},"segment_id":{"type":"string","description":"Header/footer/footnote ID from inspect_doc_structure"},
		"index":{"type":"integer","minimum":0},"end_of_segment":{"type":"boolean"},
		"after_heading":{"type":"string"},"before_heading":{"type":"string"},
		"anchor_text":{"type":"string","description":"Text that occurs exactly once inside one paragraph"},
		"anchor_position":{"type":"string","enum":["before","after"]},
		"start_index":{"type":"integer","minimum":0},"end_index":{"type":"integer","minimum":1},
		"text":{"type":"string"},
		` + textStyleProps + `,
		` + paragraphStyleProps + `,
		"rows":{"type":"integer","minimum":1,"maximum":1000},"columns":{"type":"integer","minimum":1,"maximum":20},
		"find_text":{"type":"string"},"replace_text":{"type":"string"},"match_case":{"type":"boolean"},
		"list_type":{"type":"string","enum":["UNORDERED","ORDERED","CHECKBOX","NONE"]},
		"nesting_level":{"type":"integer","minimum":0,"maximum":8},
		"paragraph_start_indices":{"type":"array","items":{"type":"integer"},"description":"Start of each paragraph to nest (with nesting_level)"},
		"bullet_preset":{"type":"string"},
		"section_type":{"type":"string","description":"insert_section_break: NEXT_PAGE or CONTINUOUS; create_header_footer: header or footer"},
		"image_uri":{"type":"string","description":"Public https image URL"},
		"width":{"type":"number","description":"Points"},"height":{"type":"number","description":"Points"},
		"email":{"type":"string"},
		"table_start_index":{"type":"integer","minimum":0},"row_index":{"type":"integer","minimum":0},"column_index":{"type":"integer","minimum":0},
		"row_span":{"type":"integer","minimum":1},"column_span":{"type":"integer","minimum":1},
		"insert_below":{"type":"boolean"},"insert_right":{"type":"boolean"},
		"column_indices":{"type":"array","items":{"type":"integer"}},"width_type":{"type":"string","enum":["FIXED_WIDTH","EVENLY_DISTRIBUTED"]},
		"row_indices":{"type":"array","items":{"type":"integer"}},"min_row_height":{"type":"number"},
		"pinned_header_rows_count":{"type":"integer","minimum":0},
		"padding_top":{"type":"number"},"padding_bottom":{"type":"number"},"padding_left":{"type":"number"},"padding_right":{"type":"number"},
		"content_alignment":{"type":"string","enum":["TOP","MIDDLE","BOTTOM"]},
		"name":{"type":"string"},"named_range_id":{"type":"string"},"named_range_name":{"type":"string"},
		"title":{"type":"string"},"parent_tab_id":{"type":"string"},
		"header_footer_type":{"type":"string","enum":["DEFAULT"]},"section_break_index":{"type":"integer"},
		"margin_top":{"type":"number"},"margin_bottom":{"type":"number"},"margin_left":{"type":"number"},"margin_right":{"type":"number"},
		"margin_header":{"type":"number"},"margin_footer":{"type":"number"},"page_width":{"type":"number"},"page_height":{"type":"number"},
		"page_number_start":{"type":"integer"},"use_even_page_header_footer":{"type":"boolean"},"use_first_page_header_footer":{"type":"boolean"},
		"flip_page_orientation":{"type":"boolean"},"document_mode":{"type":"string","enum":["PAGES","PAGELESS"]}},
		"required":["type"],"additionalProperties":false}},
	"requests":{"type":"array","items":{"type":"object"},"description":"Raw Docs API Request objects, e.g. {\"insertText\":{\"location\":{\"index\":1},\"text\":\"Hi\"}}"},
	"required_revision_id":{"type":"string","description":"Refuse the edit if the document changed since this revision_id (from inspect_doc_structure or get_doc_content)"}},
	"required":["document_id"],"additionalProperties":false}`

type batchArgs struct {
	DocumentID         string     `json:"document_id"`
	Operations         ws.JSONArg `json:"operations"`
	Requests           ws.JSONArg `json:"requests"`
	RequiredRevisionID string     `json:"required_revision_id"`
}

func (s *Service) batchUpdateDoc(ctx context.Context, a batchArgs) (any, error) {
	id, urlTab := docRef(a.DocumentID)
	if err := ws.CheckID("document_id", id); err != nil {
		return nil, err
	}
	var ops []operation
	var err error
	if !a.Operations.Empty() {
		if ops, err = decodeOperations(a.Operations); err != nil {
			return nil, err
		}
	}
	// A URL's ?tab= is the default tab of every content operation (not of
	// the tab-management ones, where tab_id names the tab to rename or delete).
	for i := range ops {
		if urlTab != "" && ops[i].TabID == "" && !tabOps[ops[i].Type] {
			ops[i].TabID = urlTab
		}
	}
	var raw []map[string]any
	if !a.Requests.Empty() {
		if err := a.Requests.Decode(&raw); err != nil {
			return nil, err
		}
		for i, r := range raw {
			if len(r) != 1 {
				return nil, userErr("requests[%d] must be one Docs API request object with exactly one key, like {\"insertText\": {...}}", i)
			}
			// Raw requests are sent unchanged, and one without a tab ID edits
			// the first tab (replaceAllText: every tab), not the URL's tab.
			for kind, body := range r {
				if urlTab != "" && kind != "addDocumentTab" && !namesTab(body) {
					return nil, userErr("requests[%d] (%s) names no tab, but document_id's URL selects tab %q: raw requests are sent unchanged and "+
						"would edit the first tab (replaceAllText: every tab). Add \"tabId\": %q to its location/range (tabsCriteria for "+
						"replaceAllText), or pass the plain document ID.", i, kind, urlTab, urlTab)
				}
			}
		}
	}
	if len(ops) == 0 && len(raw) == 0 {
		return nil, userErr("give operations and/or requests")
	}
	anchored := 0
	for i := range ops {
		if ops[i].anchored() {
			anchored++
		}
	}
	var d *Document // the document, once read
	if anchored > 0 {
		if anchored != len(ops) || len(raw) > 0 {
			return nil, userErr("anchored insertions (after_heading, before_heading, anchor_text) cannot be mixed with other operations or requests: " +
				"send them in their own batch so earlier edits cannot move their targets")
		}
		if d, err = s.getDoc(ctx, id, structureFields, ""); err != nil {
			return nil, err
		}
		for i := range ops {
			op := &ops[i]
			if !insertionTypes[op.Type] {
				return nil, userErr("operation %d (%s): anchors only work with insertions", i+1, op.Type)
			}
			if err := op.checkLocation(); err != nil {
				return nil, userErr("operation %d (%s): %v", i+1, op.Type, err)
			}
			content, err := d.segment(op.TabID, op.SegmentID)
			if err != nil {
				return nil, err
			}
			idx, err := resolveAnchor(content, op)
			if err != nil {
				return nil, userErr("operation %d (%s): %v", i+1, op.Type, err)
			}
			op.openParagraph, op.dropBullet = needsParagraph(content, idx)
			op.Index, op.AfterHeading, op.BeforeHeading, op.AnchorText = &idx, nil, nil, nil
		}
		orderAnchored(ops)
		if a.RequiredRevisionID == "" {
			a.RequiredRevisionID = d.RevisionID
		}
	}
	var reqs []request
	var summary []string
	var targets []segmentTarget
	for i := range ops {
		r, desc, err := ops[i].build()
		if err != nil {
			return nil, userErr("operation %d (%s): %v", i+1, ops[i].Type, err)
		}
		reqs = append(reqs, r...)
		summary = append(summary, desc)
		if kind := opRequest[ops[i].Type]; needsSegmentCheck(kind, ops[i].SegmentID) {
			targets = append(targets, segmentTarget{fmt.Sprintf("operation %d (%s)", i+1, ops[i].Type), kind, ops[i].TabID, ops[i].SegmentID})
		}
	}
	for i, r := range raw {
		reqs = append(reqs, request(r))
		for kind, body := range r {
			if tab, seg := rawSegment(body); needsSegmentCheck(kind, seg) {
				targets = append(targets, segmentTarget{fmt.Sprintf("requests[%d] (%s)", i, kind), kind, tab, seg})
			}
		}
	}
	// Tables and images cannot go into a footnote: refuse them before sending.
	if err := s.checkSegments(ctx, id, d, targets); err != nil {
		return nil, err
	}
	reply, err := s.batchUpdate(ctx, id, reqs, a.RequiredRevisionID)
	if err != nil {
		return nil, explain(err, "")
	}
	out := map[string]any{"document_id": id, "url": docURL(id), "operations_applied": len(ops), "raw_requests_applied": len(raw),
		"requests_sent": len(reqs), "replies": len(reply.Replies)}
	if len(summary) > 0 {
		out["summary"] = summary
	}
	if rev := reply.WriteControl.RequiredRevisionID; rev != "" {
		out["revision_id"] = rev
	}
	for k, v := range replyDetails(reply) {
		out[k] = v
	}
	out["next_step"] = "Indices changed: call inspect_doc_structure before more index-based edits."
	return out, nil
}

// namesTab reports whether a raw request body names a tab anywhere (a tabId
// in a location, range or tab properties, or tabsCriteria).
func namesTab(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, sub := range x {
			if k == "tabId" || k == "tabsCriteria" || namesTab(sub) {
				return true
			}
		}
	case []any:
		for _, sub := range x {
			if namesTab(sub) {
				return true
			}
		}
	}
	return false
}

// opRequest maps the friendly insertions that need a segment check to the
// Docs request they send.
var opRequest = map[string]string{"insert_table": "insertTable", "insert_image": "insertInlineImage"}

// rawSegment returns the tab and segment IDs of a raw insertion request's
// location or endOfSegmentLocation.
func rawSegment(body any) (tab, seg string) {
	b, _ := body.(map[string]any)
	for _, key := range []string{"location", "endOfSegmentLocation"} {
		if loc, ok := b[key].(map[string]any); ok {
			tab, _ = loc["tabId"].(string)
			seg, _ = loc["segmentId"].(string)
			return tab, seg
		}
	}
	return "", ""
}

// replyDetails extracts the useful parts of batchUpdate replies: replacement
// counts and the IDs of created tabs, headers, footers, images and ranges.
func replyDetails(reply *batchReply) map[string]any {
	out := map[string]any{}
	var replaced []int
	var created []map[string]any
	for _, r := range reply.Replies {
		for key, raw := range r {
			var v struct {
				OccurrencesChanged int    `json:"occurrencesChanged"`
				ObjectID           string `json:"objectId"`
				HeaderID           string `json:"headerId"`
				FooterID           string `json:"footerId"`
				NamedRangeID       string `json:"namedRangeId"`
			}
			_ = json.Unmarshal(raw, &v)
			switch key {
			case "replaceAllText":
				replaced = append(replaced, v.OccurrencesChanged)
			case "insertInlineImage":
				created = append(created, map[string]any{"image_object_id": v.ObjectID})
			case "createHeader":
				created = append(created, map[string]any{"header_id": v.HeaderID})
			case "createFooter":
				created = append(created, map[string]any{"footer_id": v.FooterID})
			case "createNamedRange":
				created = append(created, map[string]any{"named_range_id": v.NamedRangeID})
			case "addDocumentTab":
				var t struct {
					TabProperties TabProperties `json:"tabProperties"`
				}
				_ = json.Unmarshal(raw, &t)
				created = append(created, map[string]any{"tab_id": t.TabProperties.TabID, "title": t.TabProperties.Title})
			}
		}
	}
	if len(replaced) > 0 {
		out["occurrences_changed"] = replaced
	}
	if len(created) > 0 {
		out["created"] = created
	}
	return out
}
