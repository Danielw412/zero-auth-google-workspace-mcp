// Package mcp implements a stateless Streamable HTTP Model Context Protocol
// server with a pluggable tool, resource, and instructions registry.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ErrResourceNotFound signals that a resource URI does not exist.
var ErrResourceNotFound = errors.New("resource not found")

// UserFacingError is implemented by errors whose message is safe and useful to
// show directly to the MCP client/model (e.g. validation or bridge errors).
type UserFacingError interface {
	error
	UserFacing() string
}

// ToolError is a problem the model should see and can fix (bad id, invalid
// address, ...). Other errors are logged and reported generically.
type ToolError struct{ Msg string }

func (e ToolError) Error() string      { return e.Msg }
func (e ToolError) UserFacing() string { return e.Msg }

// UserErr constructs a user-facing tool error.
func UserErr(format string, a ...any) error { return ToolError{Msg: fmt.Sprintf(format, a...)} }

type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

type Tool struct {
	Name        string                                                       `json:"name"`
	Title       string                                                       `json:"title,omitempty"`
	Description string                                                       `json:"description"`
	InputSchema json.RawMessage                                              `json:"inputSchema"`
	Annotations ToolAnnotations                                              `json:"annotations"`
	Run         func(ctx context.Context, args json.RawMessage) (any, error) `json:"-"`
}

// ToolContent is a text block, or an image block (base64 data and its MIME type).
type ToolContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type ToolResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError"`
}

type Resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

type ResourceTemplate struct {
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

type ResourceItem struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

type ResourceReadResult struct {
	Contents []ResourceItem `json:"contents"`
}

// ResourceProvider exposes a URI scheme (e.g. "gmail-attachment://", "gdrive://")
// through MCP resources/list, resources/templates/list, and resources/read.
type ResourceProvider interface {
	SchemePrefix() string
	Template() ResourceTemplate
	List(ctx context.Context) ([]Resource, error)
	Read(ctx context.Context, uri string) (*ResourceReadResult, error)
}

func MustSchema(s string) json.RawMessage {
	if !json.Valid([]byte(s)) {
		panic("invalid tool schema: " + s)
	}
	return json.RawMessage(s)
}

func DecodeArgs(args json.RawMessage, v any) error {
	if err := json.Unmarshal(args, v); err != nil {
		return UserErr("invalid arguments: %v", err)
	}
	return nil
}

func JSONText(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep <addresses> and & readable for the model
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSpace(buf.String()), nil
}
