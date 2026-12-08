package domain

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
)

const (
	// SecretFileDefaultTTL is the default retention window for newly saved secret files.
	SecretFileDefaultTTL = 24 * time.Hour

	// MaxSecretFileBytes bounds a single secret file payload (1 MiB).
	MaxSecretFileBytes = 1 << 20

	// MaxSecretFileNameLen bounds user-entered secret metadata names.
	MaxSecretFileNameLen = 120

	// DeliveryErrorSecretFileUnavailable is recorded when a referenced secret file
	// is missing, expired, deleted, or does not belong to the target session at use time.
	DeliveryErrorSecretFileUnavailable = "secret_file_unavailable"
)

type SecretFileSourceKind string

const (
	SecretFileSourceManual     SecretFileSourceKind = "manual"
	SecretFileSourceToolOutput SecretFileSourceKind = "tool_output"
)

// SecretFile is safe public metadata for one session-scoped 0600 secret file.
// It never carries secret bytes or internal filesystem paths.
type SecretFile struct {
	ID               string               `json:"id"`
	SessionID        string               `json:"sessionId"`
	Name             string               `json:"name"`
	SourceKind       SecretFileSourceKind `json:"sourceKind"`
	SourceRef        string               `json:"sourceRef,omitempty"`
	SizeBytes        int64                `json:"sizeBytes"`
	KeepUntilDeleted bool                 `json:"keepUntilDeleted"`
	CreatedAt        time.Time            `json:"createdAt"`
	ExpiresAt        *time.Time           `json:"expiresAt,omitempty"`
}

// SecretFileRef is the durable safe reference stored in user messages, queued
// messages, and redacted tool call events.
type SecretFileRef struct {
	ID         string               `json:"id"`
	Name       string               `json:"name"`
	SourceKind SecretFileSourceKind `json:"sourceKind,omitempty"`
	SourceRef  string               `json:"sourceRef,omitempty"`
}

// Ref returns the compact safe reference for this secret file.
func (s SecretFile) Ref() SecretFileRef {
	return SecretFileRef{
		ID:         s.ID,
		Name:       s.Name,
		SourceKind: s.SourceKind,
		SourceRef:  s.SourceRef,
	}
}

// IsExpiredAt reports whether the secret file has expired at timestamp now.
// Reaching the exact expiration boundary counts as expired.
func (s SecretFile) IsExpiredAt(now time.Time) bool {
	if s.KeepUntilDeleted || s.ExpiresAt == nil {
		return false
	}
	return !now.Before(*s.ExpiresAt)
}

// SecretFileRecord pairs public metadata with its private storage filename inside
// the owner's 0700 secret-files directory. It must never be serialized to APIs or events.
type SecretFileRecord struct {
	SecretFile
	StorageName string `json:"-"`
}

// ResolvedSecretFile is a runtime-only verified 0600 path passed to the executor
// right before dispatch. Never persist or publish it over APIs or WebSocket frames.
type ResolvedSecretFile struct {
	ID   string `json:"-"`
	Name string `json:"-"`
	Path string `json:"-"`
}

// CreateSecretFileCmd requests creating one session-scoped 0600 secret file.
type CreateSecretFileCmd struct {
	Intake           *IntakeIdentity      `json:"-"`
	SecretID         string               `json:"secretId,omitempty"`
	SessionID        string               `json:"sessionId"`
	Name             string               `json:"name"`
	SourceKind       SecretFileSourceKind `json:"sourceKind,omitempty"`
	SourceRef        string               `json:"sourceRef,omitempty"`
	KeepUntilDeleted bool                 `json:"keepUntilDeleted,omitempty"`
}

// ValidateSecretFileName validates and trims a user-supplied secret metadata label.
// Control characters and empty names are rejected; names are plain public metadata.
func ValidateSecretFileName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", fmt.Errorf("%w: secret name is required", ErrBadRequest)
	}
	if len(name) > MaxSecretFileNameLen {
		return "", fmt.Errorf("%w: secret name exceeds %d characters", ErrBadRequest, MaxSecretFileNameLen)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: secret name contains control characters", ErrBadRequest)
		}
	}
	return name, nil
}

// ValidateSecretFileID checks that an opaque secret file identifier is safe.
func ValidateSecretFileID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || len(id) > 128 {
		return fmt.Errorf("%w: invalid secret file id", ErrBadRequest)
	}
	if strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return fmt.Errorf("%w: invalid secret file id", ErrBadRequest)
	}
	for _, r := range id {
		if r == 0 || r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: invalid secret file id", ErrBadRequest)
		}
	}
	return nil
}

// SecretFileStorage is the narrow filesystem port for the owner's 0700 secret-files
// directory and 0600 opaque files.
type SecretFileStorage interface {
	SecretFilesDir() (string, error)
	WriteSecretFile(ctx context.Context, storageName string, data []byte) error
	VerifySecretFilePath(storageName string) (string, error)
	RemoveSecretFile(storageName string) error
	ListSecretStorageNames() ([]string, error)
}

// SecretFileService is the narrow application port for listing session secret metadata.
// Secret mutations flow through CommandIntake.
type SecretFileService interface {
	ListSecretFiles(ctx context.Context, sessionID string) ([]SecretFile, error)
}

// SecretFileCaptureSink is an optional interface implemented by DriverEventSink
// implementations that can save unambiguously attributed marked tool outputs
// directly to a session-scoped 0600 secret file before redaction.
type SecretFileCaptureSink interface {
	CaptureSecretToolOutput(ctx context.Context, name, sourceRef string, data []byte) (SecretFileRef, error)
}
