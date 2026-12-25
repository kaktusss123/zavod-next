package claude

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func imageBlock(a domain.AttachmentRef) map[string]any {
	return map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": a.MimeType, "data": a.Data}}
}

func fileHint(dir string, a domain.AttachmentRef) string {
	return "\nAttached file: " + filepath.Join(dir, filepath.FromSlash(a.RelativePath))
}

func prompt(id, sessionID, text string, images []any) ([]byte, error) {
	if text != "" {
		images = append(images, map[string]string{"type": "text", "text": text})
	}
	return json.Marshal(map[string]any{"type": "user", "uuid": id, "session_id": sessionID, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": images}})
}

func (*Driver) CheckInputSize(text string, _ bool, spec domain.LaunchSpec, _ domain.InputMode) (func(domain.AttachmentRef) error, error) {
	return inputBudget(spec.WorkspaceDir, text)
}

func inputBudget(dir, text string) (func(domain.AttachmentRef) error, error) {
	// Reserve the text block even for an initially empty attachments-only turn.
	id := strings.Repeat("0", 36)
	base, _ := prompt(id, id, text+"x", nil)
	size := len(base)
	if size > transport.DefaultMaxWriteFrameBytes {
		return nil, domain.ErrPayloadTooLarge
	}
	var total int64
	return func(a domain.AttachmentRef) error {
		if !domain.IsSafeUploadRelativePath(a.RelativePath) {
			return domain.ErrForbidden
		}
		if a.IsImage() {
			if a.SizeBytes <= 0 || a.SizeBytes > domain.MaxInlineImageBytes || a.SizeBytes+total > domain.MaxTurnInlineImageBytes {
				return domain.ErrPayloadTooLarge
			}
			total += a.SizeBytes
			a.Data = []byte{}
			raw, _ := json.Marshal(imageBlock(a))
			size += len(raw) + 1 + base64.StdEncoding.EncodedLen(int(a.SizeBytes))
		} else {
			raw, _ := json.Marshal(fileHint(dir, a))
			size += len(raw) - 2
		}
		if size > transport.DefaultMaxWriteFrameBytes {
			return domain.ErrPayloadTooLarge
		}
		return nil
	}, nil
}

func (s *session) userFrame(id string, in domain.TurnInput) ([]byte, error) {
	if in.Text == "" && len(in.Attachments) == 0 {
		return nil, domain.ErrBadRequest
	}
	check, err := inputBudget(s.spec.WorkspaceDir, in.Text)
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	text.WriteString(in.Text)
	var blocks []any
	for _, a := range in.Attachments {
		if err = check(a); err != nil {
			return nil, err
		}
		if a.IsImage() {
			if int64(len(a.Data)) != a.SizeBytes {
				return nil, domain.ErrForbidden
			}
			blocks = append(blocks, imageBlock(a))
		} else {
			text.WriteString(fileHint(s.spec.WorkspaceDir, a))
		}
	}
	return prompt(id, s.NativeSessionID(), text.String(), blocks)
}
