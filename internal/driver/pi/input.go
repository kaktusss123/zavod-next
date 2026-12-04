package pi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type imageInput struct {
	Type     string `json:"type"`
	Data     string `json:"data"`
	MIMEType string `json:"mimeType"`
}

func (d *Driver) CheckInputSize(text string, _ bool, spec domain.LaunchSpec, mode domain.InputMode) (func(domain.AttachmentRef) error, error) {
	command := "prompt"
	if mode == domain.InputModeSteer {
		command = "steer"
	}
	return inputBudget(d.cfg.MaxFrameBytes, command, spec.WorkspaceDir, text)
}

func inputBudget(limit int, command, cwd, message string) (func(domain.AttachmentRef) error, error) {
	id := strconv.FormatUint(math.MaxUint64, 10)
	empty, err := encodeFrame(id, command, map[string]any{"message": message})
	if err != nil {
		return nil, err
	}
	size := len(empty) + 1
	if size > limit {
		return nil, domain.ErrPayloadTooLarge
	}
	hasImage := false
	return func(attachment domain.AttachmentRef) error {
		file, err := attachmentPath(cwd, attachment.RelativePath)
		if err != nil {
			return err
		}
		if attachment.IsImage() {
			if attachment.SizeBytes <= 0 {
				return invalidInput("image must have nonempty verified data")
			}
			if attachment.SizeBytes > domain.MaxInlineImageBytes {
				return domain.ErrPayloadTooLarge
			}
			unit, err := json.Marshal(imageInput{Type: "image", MIMEType: attachment.MimeType})
			if err != nil {
				return err
			}
			size += len(unit) + base64.StdEncoding.EncodedLen(int(attachment.SizeBytes))
			if hasImage {
				size++ // separator between images
			} else {
				size += len(`,"images":[]`)
			}
			hasImage = true
		} else {
			suffix, err := json.Marshal("\nAttached file: " + file)
			if err != nil {
				return err
			}
			size += len(suffix) - 2 // the surrounding string quotes are already counted
		}
		if size > limit {
			return domain.ErrPayloadTooLarge
		}
		return nil
	}, nil
}

func buildInput(limit int, command, cwd string, input domain.TurnInput) (map[string]any, error) {
	if input.Text == "" && len(input.Attachments) == 0 {
		return nil, invalidInput("prompt requires text or attachments")
	}
	budget, err := inputBudget(limit, command, cwd, input.Text)
	if err != nil {
		return nil, err
	}
	var message strings.Builder
	message.WriteString(input.Text)
	var images []imageInput
	for _, attachment := range input.Attachments {
		if err := budget(attachment); err != nil {
			return nil, err
		}
		if attachment.IsImage() {
			if int64(len(attachment.Data)) != attachment.SizeBytes {
				return nil, fmt.Errorf("%w: missing verified image data", domain.ErrForbidden)
			}
			images = append(images, imageInput{
				Type: "image", Data: base64.StdEncoding.EncodeToString(attachment.Data), MIMEType: attachment.MimeType,
			})
		} else {
			file, _ := attachmentPath(cwd, attachment.RelativePath) // The budget already validated the path.
			message.WriteString("\nAttached file: " + file)
		}
	}
	params := map[string]any{"message": message.String()}
	if len(images) != 0 {
		params["images"] = images
	}
	return params, nil
}

func attachmentPath(cwd, rel string) (string, error) {
	if !strings.HasPrefix(rel, "uploads/") || len(rel) <= len("uploads/") ||
		path.Clean(rel) != rel || strings.Contains(rel, "..") || strings.ContainsAny(rel, "\\\x00") ||
		strings.HasSuffix(rel, ".meta.json") {
		return "", fmt.Errorf("%w: invalid upload path", domain.ErrForbidden)
	}
	return filepath.Join(cwd, filepath.FromSlash(rel)), nil
}
