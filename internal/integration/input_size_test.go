package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestAttachmentFrameLimitRejectsBeforeAcceptingInput(t *testing.T) {
	ctx := context.Background()
	logDir := t.TempDir()
	dataDir, st, eng, baseURL, cleanup := startCodexHTTPNodeWithDir(t, t.TempDir(), "echo_attachments", map[string]string{
		"ZAVOD_INTEGRATION_CODEX_LOG_DIR": logDir,
	})
	defer cleanup()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "attachment-frame-create", Title: "Attachments", Harness: "codex",
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := created.Session
	upload := func(size int) (domain.AttachmentRef, error) {
		return eng.SaveUpload(ctx, sess.ID, "picture.png", "image/png", bytes.NewReader(pngWithPadding(size)))
	}

	if _, err := upload(domain.MaxInlineImageBytes + 1); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("upload immediately above image limit: %v", err)
	}
	const legacySize = domain.MaxInlineImageBytes + 1_000_000
	if _, err := upload(legacySize); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("upload of %d-byte image: %v", legacySize, err)
	}
	boundary, err := upload(domain.MaxInlineImageBytes)
	if err != nil {
		t.Fatalf("upload exactly at image limit: %v", err)
	}
	exactTurnTail, err := upload(8 << 20)
	if err != nil {
		t.Fatal(err)
	}
	overByOneTail, err := upload((8 << 20) + 1)
	if err != nil {
		t.Fatal(err)
	}
	multiShotA, err := upload(3 << 20)
	if err != nil {
		t.Fatal(err)
	}
	multiShotB, err := upload(3 << 20)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate metadata and immutable blob left by an older higher upload cap.
	legacy := domain.AttachmentRef{
		ID: "legacy-picture", Name: "legacy.png", RelativePath: "uploads/legacy-picture.png",
		MimeType: "image/png", SizeBytes: legacySize, CreatedAt: time.Now().UTC(),
	}
	metadata, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	registry := filepath.Join(dataDir, "upload-registry", sess.ID)
	if err := os.WriteFile(filepath.Join(registry, legacy.ID+".meta.json"), metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess.WorkspaceDir, filepath.FromSlash(legacy.RelativePath)), pngWithPadding(legacySize), 0o600); err != nil {
		t.Fatal(err)
	}

	inputURL := fmt.Sprintf("%s/api/nodes/local/sessions/%s/input", baseURL, sess.ID)
	overTurnImages := []api.AttachmentRef{
		{Id: boundary.ID},
		{Id: boundary.ID},
		{Id: boundary.ID},
		{Id: boundary.ID},
		{Id: overByOneTail.ID},
	}
	for _, mode := range []api.InputMode{api.InputModeSend, api.InputModeQueue, api.InputModeSteer} {
		for _, tc := range []struct {
			name string
			ids  []api.AttachmentRef
			want string
		}{
			{"legacy", []api.AttachmentRef{{Id: legacy.ID}}, fmt.Sprintf("image attachments are limited to %d bytes", domain.MaxInlineImageBytes)},
			{"aggregate", overTurnImages, fmt.Sprintf("total inline image attachments are limited to %d bytes per message", domain.MaxTurnInlineImageBytes)},
		} {
			command := string(mode) + "-" + tc.name
			status, body := httpJSON(t, http.MethodPost, inputURL, command, api.SubmitInputRequest{
				Mode: mode, Text: "Describe the images", Attachments: tc.ids,
			})
			var res api.ErrorResponse
			err := json.Unmarshal(body, &res)
			if err != nil || status != http.StatusRequestEntityTooLarge || res.Code != api.ErrorCodePayloadTooLarge || !strings.Contains(res.Message, tc.want) {
				t.Fatalf("%s: status=%d, body=%s, decode=%v", command, status, body, err)
			}
		}
	}

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, table := range []string{"command_receipts", "delivery_attempts", "queued_messages", "runtime_leases"} {
		var count int
		// The session-create command is the only expected receipt.
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table+" WHERE session_id = ?", sess.ID).Scan(&count)
		want := 0
		if table == "command_receipts" {
			want = 1
		}
		if err != nil || count != want {
			t.Fatalf("%s rows=%d, want %d, err=%v", table, count, want, err)
		}
	}
	logs, err := os.ReadDir(logDir)
	if err != nil || len(logs) != 0 {
		t.Fatalf("Codex was started by rejected input: logs=%v, err=%v", logs, err)
	}

	if err := eng.StopSession(ctx, sess.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "queued-exact-48mib", SessionID: sess.ID, Mode: domain.InputModeQueue,
		Text: strings.Repeat("b", 56<<10) + "\nOriginal text",
		Attachments: []domain.AttachmentRef{
			{ID: boundary.ID},
			{ID: boundary.ID},
			{ID: boundary.ID},
			{ID: boundary.ID},
			{ID: exactTurnTail.ID},
		},
	})
	if err != nil || receipt.QueuedMessage == nil {
		t.Fatalf("enqueue exact 48 MiB + 56 KiB brief: %+v, %v", receipt, err)
	}
	msgID := receipt.QueuedMessage.ID
	status, body := httpJSON(t, http.MethodPatch,
		fmt.Sprintf("%s/api/nodes/local/sessions/%s/queue/%s", baseURL, sess.ID, msgID), "",
		api.UpdateQueuedMessageRequest{Text: strings.Repeat("<", 700_000)})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized queue patch: status=%d, body=%s", status, body)
	}
	saved, err := st.GetQueuedMessage(ctx, sess.ID, msgID)
	if err != nil || saved.Text != receipt.QueuedMessage.Text || saved.Version != receipt.QueuedMessage.Version {
		t.Fatalf("rejected patch changed saved message: %+v, %v", saved, err)
	}

	// A receipt issued before the limit still answers a replay of the original
	// request. This does not retry, enqueue or dispatch the legacy image.
	accepted, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "legacy-accepted", SessionID: sess.ID, BodyHash: "original-request",
		Text: "Original upload", Attachments: []domain.AttachmentRef{legacy},
	})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "legacy-accepted", SessionID: sess.ID, BodyHash: "original-request",
		Mode: domain.InputModeQueue, Text: "Original upload", Attachments: []domain.AttachmentRef{{ID: legacy.ID}},
	})
	if err != nil || !replay.Replayed || replay.QueuedMessage == nil || replay.QueuedMessage.ID != accepted.ID {
		t.Fatalf("legacy receipt did not replay: %+v, %v", replay, err)
	}
	if err := eng.DeleteQueuedMessage(ctx, sess.ID, msgID); err != nil {
		t.Fatal(err)
	}
	if err := eng.DeleteQueuedMessage(ctx, sess.ID, accepted.ID); err != nil {
		t.Fatal(err)
	}

	// Multi-image turn exceeding 4 MiB total raw (2 x 3 MiB = 6 MiB raw, ~8 MiB base64) delivers cleanly.
	status, body = httpJSON(t, http.MethodPost, inputURL, "multi-over-4mib", api.SubmitInputRequest{
		Mode: api.InputModeSend, Text: "Compare both screenshots", Attachments: []api.AttachmentRef{{Id: multiShotA.ID}, {Id: multiShotB.ID}},
	})
	var multiSent api.SubmitInputResponse
	if err := json.Unmarshal(body, &multiSent); err != nil || status != http.StatusOK || multiSent.DeliveryState == nil || *multiSent.DeliveryState != api.DeliveryStateDelivered {
		t.Fatalf("multi-image >4 MiB not delivered: status=%d body=%s, err=%v", status, body, err)
	}
	waitUntil(t, 5*time.Second, "multi-image turn idle", func() bool {
		cur, err := st.GetSession(ctx, sess.ID)
		return err == nil && cur.Status == domain.SessionStatusIdle
	})

	// Exact 48 MiB raw image set (4 x 10 MiB + 8 MiB) plus 56 KiB brief + text delivers cleanly under the 68 MiB write limit.
	status, body = httpJSON(t, http.MethodPost, inputURL, "exact-48mib", api.SubmitInputRequest{
		Mode: api.InputModeSend,
		Text: strings.Repeat("b", 56<<10) + "\nDescribe all five images",
		Attachments: []api.AttachmentRef{
			{Id: boundary.ID},
			{Id: boundary.ID},
			{Id: boundary.ID},
			{Id: boundary.ID},
			{Id: exactTurnTail.ID},
		},
	})
	var sent api.SubmitInputResponse
	if err := json.Unmarshal(body, &sent); err != nil || status != http.StatusOK || sent.DeliveryState == nil || *sent.DeliveryState != api.DeliveryStateDelivered {
		t.Fatalf("exact 48 MiB image set not delivered: status=%d body=%s, err=%v", status, body, err)
	}

	if leases, err := st.ListStaleLeases(ctx); err != nil || len(leases) != 1 {
		t.Fatalf("expected a runtime lease after the at-limit image was delivered: %v, %v", leases, err)
	}
}

func pngWithPadding(size int) []byte {
	png := make([]byte, size)
	copy(png, "\x89PNG\r\n\x1a\n")
	return png
}
