package pi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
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
	return inputBudget(d.cfg.MaxWriteFrameBytes, command, spec.WorkspaceDir, text)
}

func inputBudget(limit int, command, cwd, message string) (func(domain.AttachmentRef) error, error) {
	if limit <= 0 {
		limit = transport.DefaultMaxWriteFrameBytes
	}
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
	var totalImageBytes int64
	return func(attachment domain.AttachmentRef) error {
		file, err := attachmentPath(cwd, attachment.RelativePath)
		if err != nil {
			return err
		}
		nextSize := size
		nextHasImage := hasImage
		if attachment.IsImage() {
			if attachment.SizeBytes <= 0 {
				return invalidInput("image must have nonempty verified data")
			}
			if attachment.SizeBytes > domain.MaxInlineImageBytes {
				return fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
			}
			if totalImageBytes+attachment.SizeBytes > domain.MaxTurnInlineImageBytes {
				return fmt.Errorf("%w: total inline image attachments are limited to %d bytes per message", domain.ErrPayloadTooLarge, domain.MaxTurnInlineImageBytes)
			}
			unit, err := json.Marshal(imageInput{Type: "image", MIMEType: attachment.MimeType})
			if err != nil {
				return err
			}
			nextSize += len(unit) + base64.StdEncoding.EncodedLen(int(attachment.SizeBytes))
			if nextHasImage {
				nextSize++ // separator between images
			} else {
				nextSize += len(`,"images":[]`)
			}
			nextHasImage = true
		} else {
			suffix, err := json.Marshal("\nAttached file: " + file)
			if err != nil {
				return err
			}
			nextSize += len(suffix) - 2 // the surrounding string quotes are already counted
		}
		if nextSize > limit {
			return domain.ErrPayloadTooLarge
		}
		size = nextSize
		hasImage = nextHasImage
		if attachment.IsImage() {
			totalImageBytes += attachment.SizeBytes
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
	if !domain.IsSafeUploadRelativePath(rel) {
		return "", fmt.Errorf("%w: invalid upload path", domain.ErrForbidden)
	}
	return filepath.Join(cwd, filepath.FromSlash(rel)), nil
}
