package agy

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const promptMethod = "session/prompt"

type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MIMEType string `json:"mimeType,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
}

type promptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

// CheckInputSize runs on trusted upload metadata before the engine reads inline images.
func (d *Driver) CheckInputSize(text string, hasAttachments bool, spec domain.LaunchSpec, _ domain.InputMode) (func(domain.AttachmentRef) error, error) {
	id := spec.NativeSessionID
	if id == "" {
		// Native IDs are bounded at launch. JSON can expand a byte to six.
		id = strings.Repeat("<", maxSessionIDBytes)
	}
	return newPromptBudget(d.cfg.MaxWriteFrameBytes, id, spec.WorkspaceDir, text, hasAttachments)
}

func newPromptBudget(limit int, id, cwd, text string, hasAttachments bool) (func(domain.AttachmentRef) error, error) {
	if limit <= 0 {
		limit = transport.DefaultMaxWriteFrameBytes
	}
	params := promptParams{SessionID: id, Prompt: []contentBlock{}}
	if text != "" || !hasAttachments {
		params.Prompt = append(params.Prompt, contentBlock{Type: "text", Text: text})
	}
	size, err := transport.RequestFrameSize(promptMethod, params)
	if err != nil {
		return nil, err
	}
	if size > limit {
		return nil, domain.ErrPayloadTooLarge
	}
	hasBlock := len(params.Prompt) > 0
	emptySize, err := transport.RequestFrameSize(promptMethod, promptParams{SessionID: id, Prompt: []contentBlock{}})
	if err != nil {
		return nil, err
	}
	var totalImageBytes int64
	return func(attachment domain.AttachmentRef) error {
		block, err := attachmentBlock(cwd, attachment)
		if err != nil {
			return err
		}
		encodedSize := 0
		if attachment.IsImage() {
			if attachment.SizeBytes <= 0 {
				return fmt.Errorf("%w: image must have nonempty verified data", domain.ErrBadRequest)
			}
			if attachment.SizeBytes > domain.MaxInlineImageBytes {
				return fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
			}
			if totalImageBytes+attachment.SizeBytes > domain.MaxTurnInlineImageBytes {
				return fmt.Errorf("%w: total inline image attachments are limited to %d bytes per message", domain.ErrPayloadTooLarge, domain.MaxTurnInlineImageBytes)
			}
			encodedSize = base64.StdEncoding.EncodedLen(int(attachment.SizeBytes)) - 1
			block.Data = "A"
		}
		unitSize, err := transport.RequestFrameSize(promptMethod, promptParams{SessionID: id, Prompt: []contentBlock{block}})
		if err != nil {
			return err
		}
		nextSize := size + unitSize - emptySize + encodedSize
		if hasBlock {
			nextSize++
		}
		if nextSize > limit {
			return domain.ErrPayloadTooLarge
		}
		size = nextSize
		hasBlock = true
		if attachment.IsImage() {
			totalImageBytes += attachment.SizeBytes
		}
		return nil
	}, nil
}

func attachmentBlock(cwd string, attachment domain.AttachmentRef) (contentBlock, error) {
	rel := attachment.RelativePath
	if !domain.IsSafeUploadRelativePath(rel) {
		return contentBlock{}, fmt.Errorf("%w: invalid upload path", domain.ErrForbidden)
	}
	if attachment.IsImage() {
		return contentBlock{Type: "image", MIMEType: attachment.MimeType}, nil
	}
	// The ACP agent can read verified uploads under cwd with its own tools.
	return contentBlock{Type: "text", Text: "Attached file: " + filepath.Join(cwd, filepath.FromSlash(rel))}, nil
}

func buildPrompt(limit int, id, cwd string, input domain.TurnInput) (promptParams, error) {
	params := promptParams{SessionID: id, Prompt: make([]contentBlock, 0, len(input.Attachments)+1)}
	budget, err := newPromptBudget(limit, id, cwd, input.Text, len(input.Attachments) > 0)
	if err != nil {
		return params, err
	}
	if input.Text != "" {
		params.Prompt = append(params.Prompt, contentBlock{Type: "text", Text: input.Text})
	}
	for _, attachment := range input.Attachments {
		if err := budget(attachment); err != nil {
			return params, err
		}
		block, err := attachmentBlock(cwd, attachment)
		if err != nil {
			return params, err
		}
		if attachment.IsImage() {
			if int64(len(attachment.Data)) != attachment.SizeBytes {
				return params, fmt.Errorf("%w: missing verified image data", domain.ErrForbidden)
			}
			block.Data = base64.StdEncoding.EncodeToString(attachment.Data)
		}
		params.Prompt = append(params.Prompt, block)
	}
	if len(params.Prompt) == 0 {
		return params, fmt.Errorf("%w: prompt requires text or attachments", domain.ErrBadRequest)
	}
	return params, nil
}
