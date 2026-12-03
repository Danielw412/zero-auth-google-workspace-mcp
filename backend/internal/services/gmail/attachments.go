package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/convert"
	"github.com/Danielw412/zero-auth-google-workspace-mcp/backend/internal/mcp"
)

const attachmentURIPrefix = "gmail-attachment://"

func attachmentURI(messageID, partID string) string {
	return attachmentURIPrefix + messageID + "/" + url.PathEscape(partID)
}

func humanBytes(n int64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%d KB", (n+1023)>>10)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func (s *Service) findAttachment(ctx context.Context, messageID, partID string) (*MessageOut, AttachmentOut, error) {
	m, err := s.loadEmail(ctx, messageID)
	if err != nil {
		return nil, AttachmentOut{}, err
	}
	for _, a := range m.Attachments {
		if a.PartID == partID {
			return m, a, nil
		}
	}
	var ids []string
	for _, a := range attachmentList(m.Attachments, false, false) {
		ids = append(ids, fmt.Sprintf("%s (%s)", a["attachment_id"], a["filename"]))
	}
	if len(ids) == 0 {
		return nil, AttachmentOut{}, mcp.UserErr("email %s has no attachments", m.ID)
	}
	return nil, AttachmentOut{}, mcp.UserErr("email %s has no attachment_id %q; its attachments are: %s", m.ID, truncateForError(partID), strings.Join(ids, ", "))
}

func (s *Service) downloadAttachment(ctx context.Context, messageID string, a AttachmentOut) ([]byte, error) {
	if a.Size > s.cfg.AttachmentMaxBytes {
		return nil, mcp.UserErr("%s is %s, over this server's %s limit for attachments (ATTACHMENT_MAX_BYTES); open it in Gmail instead",
			a.Filename, humanBytes(a.Size), humanBytes(s.cfg.AttachmentMaxBytes))
	}
	fctx, cancel := context.WithTimeout(ctx, s.cfg.AttachmentFetchTimeout)
	defer cancel()
	select {
	case s.attachSem <- struct{}{}:
		defer func() { <-s.attachSem }()
	case <-fctx.Done():
		return nil, mcp.UserErr("other attachments are being downloaded; try again in a moment")
	}
	start := time.Now()
	data, err := s.fetcher.Fetch(fctx, messageID, a.PartID, s.cfg.AttachmentMaxBytes)
	if err != nil {
		var ufe mcp.UserFacingError
		if !errors.As(err, &ufe) && fctx.Err() != nil && ctx.Err() == nil {
			return nil, mcp.UserErr("Gmail did not deliver the attachment within %s; try again", s.cfg.AttachmentFetchTimeout)
		}
		return nil, err
	}
	s.log.Info("attachment downloaded", "bytes", len(data), "ms", time.Since(start).Milliseconds())
	return data, nil
}

func (s *Service) toolGetAttachment(ctx context.Context, args json.RawMessage) (any, error) {
	var a struct {
		MessageID    string `json:"message_id"`
		AttachmentID string `json:"attachment_id"`
		MaxChars     int    `json:"max_chars"`
		Offset       int    `json:"offset"`
	}
	if err := mcp.DecodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Offset < 0 {
		return nil, mcp.UserErr("offset must not be negative")
	}
	m, att, err := s.findAttachment(ctx, a.MessageID, a.AttachmentID)
	if err != nil {
		return nil, err
	}
	size := int(att.Size)
	var conv *convert.Result
	if strings.HasPrefix(att.MimeType, "audio/") || strings.HasPrefix(att.MimeType, "video/") {
		conv = &convert.Result{Kind: "unsupported", Notes: []string{"Audio and video files cannot be converted to text or an image here; open it in Gmail instead."}}
	} else {
		data, err := s.downloadAttachment(ctx, m.ID, att)
		if err != nil {
			return nil, err
		}
		size = len(data)
		cctx, cancel := context.WithTimeout(ctx, s.cfg.AttachmentConvertTimeout)
		defer cancel()
		conv, err = s.conv.Convert(cctx, data, att.Filename, att.MimeType)
		data = nil
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return nil, mcp.UserErr("reading %s took longer than %s; open it in Gmail instead", att.Filename, s.cfg.AttachmentConvertTimeout)
			}
			return nil, err
		}
	}

	meta := map[string]any{
		"message_id": m.ID, "attachment_id": att.PartID, "filename": att.Filename, "mime_type": att.MimeType,
		"size_bytes": size, "format": conv.Kind, "gmail_url": s.gmailURL(ctx, m.ThreadID),
		"resource_uri": attachmentURI(m.ID, att.PartID),
	}
	if conv.Pages > 0 {
		meta["pages"] = conv.Pages
	}
	notes := conv.Notes
	content := []mcp.ToolContent{{Type: "text"}}
	if conv.Text != "" {
		runes := []rune(conv.Text)
		if a.Offset >= len(runes) {
			return nil, mcp.UserErr("offset %d is past the end of the text (%d characters)", a.Offset, len(runes))
		}
		end := min(len(runes), a.Offset+clamp(a.MaxChars, 40000, 1000, 200000))
		meta["text_chars"], meta["offset"] = len(runes), a.Offset
		if end < len(runes) {
			meta["truncated"], meta["next_offset"] = true, end
		}
		content = append(content, mcp.ToolContent{Type: "text", Text: string(runes[a.Offset:end])})
	} else if a.Offset > 0 {
		return nil, mcp.UserErr("this attachment has no text to continue")
	}
	if a.Offset == 0 && len(conv.Images) > 0 {
		var labels []string
		for _, img := range conv.Images {
			content = append(content, mcp.ToolContent{Type: "image", MimeType: img.MimeType, Data: base64.StdEncoding.EncodeToString(img.Data)})
			if img.Label != "" {
				labels = append(labels, img.Label)
			}
		}
		if len(labels) > 0 {
			meta["images"] = labels
		}
		notes = append(notes, "The image is attached as MCP image content. Some clients (ChatGPT) do not pass MCP images to the model: "+
			"if you cannot see it, tell the user briefly that this app cannot show you images and give them gmail_url to open it.")
	}
	if conv.Text == "" && len(conv.Images) == 0 && len(notes) == 0 {
		notes = append(notes, "The file contains no readable text.")
	}
	if len(notes) > 0 {
		meta["notes"] = notes
	}
	text, err := mcp.JSONText(meta)
	if err != nil {
		return nil, err
	}
	content[0].Text = text
	return mcp.ToolResult{Content: content}, nil
}

type attachmentResourceProvider struct {
	svc *Service
}

func (p *attachmentResourceProvider) SchemePrefix() string { return attachmentURIPrefix }

func (p *attachmentResourceProvider) Template() mcp.ResourceTemplate {
	return mcp.ResourceTemplate{
		URITemplate: attachmentURIPrefix + "{message_id}/{attachment_id}",
		Name:        "email-attachment",
		Title:       "Email attachment (original file)",
		Description: "The original file of an email attachment, downloaded from Gmail on demand. " +
			"message_id and attachment_id come from search_emails, get_email or get_thread.",
	}
}

func (p *attachmentResourceProvider) List(ctx context.Context) ([]mcp.Resource, error) {
	recent, err := p.svc.RecentAttachments(ctx, 50)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.Resource, 0, len(recent))
	for _, r := range recent {
		out = append(out, mcp.Resource{
			URI:         attachmentURI(r.MessageID, r.PartID),
			Name:        r.Filename,
			MimeType:    r.MimeType,
			Size:        r.Size,
			Description: fmt.Sprintf("Attachment of %q from %s, %s", r.Subject, displayName(r.From), localTime(r.InternalDate)),
		})
	}
	return out, nil
}

func (p *attachmentResourceProvider) Read(ctx context.Context, uri string) (*mcp.ResourceReadResult, error) {
	rest, ok := strings.CutPrefix(uri, attachmentURIPrefix)
	msgID, rawPart, ok2 := strings.Cut(rest, "/")
	partID, err := url.PathUnescape(rawPart)
	if !ok || !ok2 || err != nil || !utf8.ValidString(partID) {
		return nil, mcp.ErrResourceNotFound
	}
	m, att, err := p.svc.findAttachment(ctx, msgID, partID)
	if err != nil {
		return nil, err
	}
	data, err := p.svc.downloadAttachment(ctx, m.ID, att)
	if err != nil {
		return nil, err
	}
	mimeType := att.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	return &mcp.ResourceReadResult{
		Contents: []mcp.ResourceItem{{
			URI:      uri,
			MimeType: mimeType,
			Blob:     base64.StdEncoding.EncodeToString(data),
		}},
	}, nil
}
