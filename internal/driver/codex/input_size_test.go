package codex_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

func TestInputPreflightAccountsForTurnStartMetadata(t *testing.T) {
	driver := codex.New(codex.Config{MaxFrameBytes: 16 << 10})
	spec := domain.LaunchSpec{WorkspaceDir: "/workspace/session", PermissionMode: "on-request"}
	if _, err := driver.CheckInputSize("short message", false, spec, domain.InputModeSend); err != nil {
		t.Fatalf("short input with one root: %v", err)
	}
	for i := range 256 {
		spec.Projects = append(spec.Projects, domain.ProjectRef{
			CanonicalPath: fmt.Sprintf("/workspace/%d/%s", i, strings.Repeat("nested/", 12)),
		})
	}
	if _, err := driver.CheckInputSize("short message", false, spec, domain.InputModeQueue); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("expected project roots to exceed the turn/start budget, got %v", err)
	}
	if _, err := driver.CheckInputSize("short message", false, spec, domain.InputModeSteer); err != nil {
		t.Fatalf("steer does not include sandbox roots: %v", err)
	}
}

func TestAttachmentBudgetMatchesWireFrameBoundary(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "uploads"), 0o700); err != nil {
		t.Fatal(err)
	}
	relativeName := "uploads/notes<&>.txt"
	if err := os.WriteFile(filepath.Join(dir, relativeName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	image := []byte("\x89PNG\r\n\x1a\ncontent")
	text := "compare <left> & \"right\"\n\u2028"
	attachments := []domain.AttachmentRef{
		{RelativePath: relativeName, MimeType: "text/plain", SizeBytes: 16 << 20},
		{MimeType: "image/png", SizeBytes: int64(len(image))},
		{MimeType: "image/gif", SizeBytes: 1},
	}
	worstID := strings.Repeat("<", 256)
	wire, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": int64(-1 << 63), "method": "turn/steer",
		"params": map[string]any{
			"threadId": worstID, "clientUserMessageId": worstID, "expectedTurnId": worstID,
			"input": []map[string]string{
				{"type": "text", "text": text},
				{"type": "text", "text": "[Attachment: " + filepath.Join(dir, relativeName) + "]"},
				{"type": "image", "url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(image)},
				{"type": "image", "url": "data:image/gif;base64," + base64.StdEncoding.EncodeToString([]byte{0})},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	frameBytes := len(wire) + 1
	addAttachments := func(limit int) (int, error) {
		t.Helper()
		driver := codex.New(codex.Config{MaxFrameBytes: limit})
		add, err := driver.CheckInputSize(text, true, domain.LaunchSpec{WorkspaceDir: dir}, domain.InputModeSteer)
		if err != nil {
			t.Fatalf("check input envelope at limit %d: %v", limit, err)
		}
		for i, attachment := range attachments {
			if err := add(attachment); err != nil {
				return i, err
			}
		}
		return len(attachments), nil
	}
	if _, err := addAttachments(frameBytes); err != nil {
		t.Fatalf("rejected a %d-byte frame at its exact limit: %v", frameBytes, err)
	}
	if at, err := addAttachments(frameBytes - 1); at != 2 || !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("off-by-one frame overflow rejected at attachment %d with %v", at, err)
	}
}

func TestCodexInputBudgetStopsReadingUploadsAtFirstOversize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ws := &countingUploadInspector{Inspector: workspace.New(dir)}
	drv := codex.New(codex.Config{
		BinaryPath:         filepath.Join(dir, "must-not-spawn"),
		MaxWriteFrameBytes: 4 << 20,
	})
	eng, err := engine.New(engine.Config{Store: st, Workspace: ws, Drivers: map[string]domain.HarnessDriver{"codex": drv}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	sess, err := eng.CreateSession(ctx, domain.CreateSessionCmd{CommandID: "create", Harness: "codex", Title: "Upload budget"})
	if err != nil {
		t.Fatal(err)
	}
	saveUpload := func(name, mime string, data []byte) domain.AttachmentRef {
		t.Helper()
		attachment, err := ws.SaveUpload(ctx, sess.Session.WorkspaceDir, name, mime, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return domain.AttachmentRef{ID: attachment.ID}
	}
	const imageSize = 2 << 20
	png := make([]byte, imageSize)
	copy(png, "\x89PNG\r\n\x1a\n")
	cmd := domain.SubmitInputCmd{
		SessionID: sess.Session.ID, CommandID: "over-budget", Mode: domain.InputModeSend, Text: "read these",
		Attachments: []domain.AttachmentRef{
			saveUpload("document.txt", "text/plain", make([]byte, 8<<20)),
			saveUpload("image1.png", "image/png", png),
			saveUpload("image2.png", "image/png", png),
			saveUpload("image3.png", "image/png", png),
		},
	}
	if _, err := eng.SubmitInput(ctx, cmd); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized input returned %v", err)
	}
	if ws.resolutions != 3 || ws.resolvedBytes != imageSize {
		t.Errorf("resolved %d attachments and read %d blob bytes, want three metadata entries and %d blob bytes", ws.resolutions, ws.resolvedBytes, imageSize)
	}
	hash, err := cmd.RequestBodyHash()
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := st.LookupInputReplay(ctx, cmd, hash); err != nil || receipt != nil {
		t.Fatalf("rejected input left a receipt: %+v, %v", receipt, err)
	}
	if saved, err := st.GetSession(ctx, sess.Session.ID); err != nil || saved.ActiveLaunchID != 0 {
		t.Fatalf("rejected input reserved a launch: %+v, %v", saved, err)
	}
}

type countingUploadInspector struct {
	*workspace.Inspector
	resolutions   int
	resolvedBytes int
}

func (w *countingUploadInspector) ResolveUpload(ctx context.Context, sessionDir, id string, prepare func(domain.AttachmentRef) (bool, error)) (domain.AttachmentRef, []byte, error) {
	w.resolutions++
	ref, data, err := w.Inspector.ResolveUpload(ctx, sessionDir, id, prepare)
	w.resolvedBytes += len(data)
	return ref, data, err
}

func TestCodexDefaultInlineImageLimits(t *testing.T) {
	drv := codex.New(codex.Config{})
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}

	// Multi-image > 4 MiB combined raw (3 x 2 MiB = 6 MiB raw, ~8 MiB base64) passes default 64 MiB write limit.
	add, err := drv.CheckInputSize("compare screenshots", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize envelope: %v", err)
	}
	for i := range 3 {
		if err := add(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/shot-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    2 << 20,
		}); err != nil {
			t.Fatalf("2 MiB image #%d rejected under default write limit: %v", i, err)
		}
	}

	// Single image > 10 MiB fails ErrPayloadTooLarge.
	addSingle, err := drv.CheckInputSize("one huge image", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize single: %v", err)
	}
	if err := addSingle(domain.AttachmentRef{
		RelativePath: "uploads/huge.png",
		MimeType:     "image/png",
		SizeBytes:    domain.MaxInlineImageBytes + 1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("single image above 10 MiB err = %v, want ErrPayloadTooLarge", err)
	}

	// Exact 48 MiB raw inline images (4 x 10 MiB + 8 MiB) plus user text and a 56 KiB brief fit under the 68 MiB write limit.
	promptWithBrief := strings.Repeat("b", 56<<10) + "\nCompare all five screenshots"
	addExactTurn, err := drv.CheckInputSize(promptWithBrief, true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize exact 48 MiB turn: %v", err)
	}
	for i := range 4 {
		if err := addExactTurn(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/exact-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    domain.MaxInlineImageBytes,
		}); err != nil {
			t.Fatalf("10 MiB image #%d failed: %v", i, err)
		}
	}
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/exact-4.png",
		MimeType:     "image/png",
		SizeBytes:    8 << 20,
	}); err != nil {
		t.Fatalf("exact 48 MiB total with text+brief rejected: %v", err)
	}

	// 48 MiB + 1 byte fails ErrPayloadTooLarge.
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/overflow-1b.png",
		MimeType:     "image/png",
		SizeBytes:    1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("48 MiB + 1 byte err = %v, want ErrPayloadTooLarge", err)
	}
}
