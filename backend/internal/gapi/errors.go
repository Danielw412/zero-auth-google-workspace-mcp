package gapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Error is a Google API error response (status >= 300). It implements
// mcp.UserFacingError, so tools can return it unchanged.
type Error struct {
	API     string
	Status  int
	Reason  string // e.g. notFound, insufficientPermissions, SERVICE_DISABLED
	Code    string // google.rpc status, e.g. NOT_FOUND, PERMISSION_DENIED
	Message string
	// HTTPStatus is Google's status when Status is 0 because the answer was
	// too large to return (the request was performed).
	HTTPStatus int
	// Write is set for a request that could change data.
	Write bool
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s API error %d %s: %s", DisplayName(e.API), e.Status, e.reasonText(), e.Message)
}

func (e *Error) reasonText() string {
	switch {
	case e.Reason != "":
		return e.Reason
	case e.Code != "":
		return e.Code
	}
	return ""
}

// UserFacing explains the error to the model, with setup hints for errors the
// user has to fix in Apps Script.
func (e *Error) UserFacing() string {
	name := DisplayName(e.API)
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "no details"
	}
	if e.Status == 0 && e.HTTPStatus >= 200 && e.HTTPStatus < 300 {
		return fmt.Sprintf("%s performed the request (HTTP %d), but its answer was too large to return.", name, e.HTTPStatus)
	}
	if e.Status == 0 {
		return fmt.Sprintf("%s request did not complete (%s). It may or may not have been applied: check before retrying.", name, msg)
	}
	base := fmt.Sprintf("%s returned HTTP %d", name, e.Status)
	if r := e.reasonText(); r != "" {
		base += " (" + r + ")"
	}
	base += ": " + msg
	lower := strings.ToLower(e.Reason + " " + e.Code + " " + msg)
	switch {
	case strings.Contains(lower, "service_disabled") || strings.Contains(lower, "accessnotconfigured") ||
		strings.Contains(lower, "has not been used in project") || strings.Contains(lower, "it is disabled"):
		svc := advancedService[e.API]
		if svc == "" {
			return base + ". This API is not enabled for the Apps Script project, and it cannot be enabled in a default Apps Script project."
		}
		return base + ". The API is not enabled for the Apps Script project: open the Apps Script editor, add \"" + svc +
			"\" under Services (or paste the repository's appsscript.json), save, run any function once and accept the permissions, then try again."
	case e.Status == 403 && (strings.Contains(lower, "insufficientfilepermissions") || strings.Contains(lower, "does not have sufficient permissions for file")):
		return base + ". The account this server uses cannot do this with that file (ask its owner for access)."
	case e.Status == 403 && (strings.Contains(lower, "scope") || strings.Contains(lower, "insufficientpermissions") ||
		strings.Contains(lower, "access_token_scope_insufficient")):
		return base + ". Apps Script has not been granted the OAuth scope this needs: copy the repository's apps-script/appsscript.json " +
			"into the Apps Script project (Project Settings -> Show appsscript.json), run any function in the editor and accept the new permissions, " +
			"and publish a new web app version."
	case e.Status == 401:
		return base + ". Apps Script's Google authorization failed: run any function in the Apps Script editor to re-authorize."
	case e.Write && (e.Status == 408 || e.Status >= 500):
		return base + ". The change may or may not have been applied: check the current state before trying again."
	case e.Status == 429 || e.Status >= 500:
		return base + ". Google is rate limiting or temporarily unavailable; try again in a minute."
	}
	return base
}

// googleErrorBody is the standard Google API error envelope.
type googleErrorBody struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
		Errors  []struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"errors"`
		Details []struct {
			Type   string `json:"@type"`
			Reason string `json:"reason"`
		} `json:"details"`
	} `json:"error"`
	// OAuth-style errors: {"error": "invalid_grant", "error_description": "..."}
}

func newError(api string, status int, body json.RawMessage, text string) *Error {
	e := &Error{API: api, Status: status}
	var g googleErrorBody
	if len(body) > 0 && json.Unmarshal(body, &g) == nil && (g.Error.Message != "" || g.Error.Status != "") {
		e.Message, e.Code = g.Error.Message, g.Error.Status
		for _, d := range g.Error.Details {
			if d.Reason != "" {
				e.Reason = d.Reason
				break
			}
		}
		if e.Reason == "" && len(g.Error.Errors) > 0 {
			e.Reason = g.Error.Errors[0].Reason
		}
	} else {
		var oauth struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if len(body) > 0 && json.Unmarshal(body, &oauth) == nil && oauth.Error != "" {
			e.Reason, e.Message = oauth.Error, oauth.Description
		} else if len(body) > 0 {
			e.Message = string(body)
		} else {
			e.Message = text
		}
	}
	e.Message = clip(strings.Join(strings.Fields(e.Message), " "), 600)
	return e
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// StatusOf returns the HTTP status of a Google API error, or 0.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// IsNotFound reports a 404 from Google.
func IsNotFound(err error) bool { return StatusOf(err) == 404 }
