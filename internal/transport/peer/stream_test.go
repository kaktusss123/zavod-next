package peer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestBidirectionalFileStreamsUnlimitedChunksBackpressureAndCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "stream-a", "Stream A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "stream-b", "Stream B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Stream B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "stream-b", "Stream B")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	client, err := NewClient(ClientConfig{
		HubURL:     nodeA.server.URL,
		Credential: cred,
		Engine:     nodeB.engine,
		Hub:        nodeB.hub,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	clientCtx, stopClient := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- client.Run(clientCtx)
	}()
	t.Cleanup(func() {
		stopClient()
		if err := <-doneCh; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("client.Run exited with unexpected error: %v", err)
		}
	})

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitForPeerState(t, nodeA.hub, "stream-b", true)
	waitForPeerState(t, nodeB.hub, "stream-a", true)

	// 1. Create sessions on both nodes so we test symmetric streaming in both directions.
	sessB, err := nodeA.hub.CreateSession(ctx, "stream-b", domain.CreateSessionCmd{
		CommandID: "stream-create-b",
		Title:     "Stream B Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession on B: %v", err)
	}
	sessA, err := nodeB.hub.CreateSession(ctx, "stream-a", domain.CreateSessionCmd{
		CommandID: "stream-create-a",
		Title:     "Stream A Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession on A: %v", err)
	}

	// 6 MiB payload spans 12 × 512 KiB chunks (> 4-chunk window) to exercise credit refills.
	payload := make([]byte, 6<<20)
	for i := range payload {
		payload[i] = byte((i*31 + 7) & 0xff)
	}
	wantSum := sha256.Sum256(payload)

	// 2. Hub (A) -> Peer (B) streaming SaveUpload + PutUpload + AcceptCommandUpload.
	saved, err := nodeA.hub.SaveUpload(ctx, "stream-b", sessB.Session.ID, "big.bin", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("A->B SaveUpload: %v", err)
	}
	if saved.SizeBytes != int64(len(payload)) {
		t.Fatalf("A->B SaveUpload size = %d, want %d", saved.SizeBytes, len(payload))
	}

	putID := uuid.NewString()
	putAtt, err := nodeA.hub.PutUpload(ctx, "stream-b", sessB.Session.ID, putID, "idempotent.bin", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("A->B PutUpload: %v", err)
	}
	if putAtt.ID != putID || putAtt.SizeBytes != int64(len(payload)) {
		t.Fatalf("A->B PutUpload = %+v", putAtt)
	}

	// Stream upload via CommandIntake (AcceptCommandUpload).
	metaB, err := nodeB.engine.NodeInfo(ctx)
	if err != nil {
		t.Fatalf("NodeInfo B: %v", err)
	}
	intakeAttID := uuid.NewString()
	intakeCmdID := uuid.NewString()
	receipt, err := nodeA.hub.AcceptCommandUpload(ctx, domain.IntakeUploadRequest{
		Address: domain.IntakeAddress{
			NodeID:    "stream-b",
			NodeEpoch: metaB.NodeEpoch,
			CommandID: intakeCmdID,
		},
		SessionID:    sessB.Session.ID,
		AttachmentID: intakeAttID,
		Filename:     "intake-stream.bin",
		MIMEType:     "application/octet-stream",
	}, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("A->B AcceptCommandUpload: %v", err)
	}
	if receipt.ResultID != intakeAttID {
		t.Fatalf("AcceptCommandUpload receipt = %+v, want attachment %s", receipt, intakeAttID)
	}

	// 3. Peer (B) -> Hub (A) streaming OpenFileContent and OpenUploadContent, plus
	// backpressure check (concurrent RPC while download stream is paused after first chunk).
	reportPath := filepath.Join(sessB.Session.WorkspaceDir, "report.html")
	if err := os.WriteFile(reportPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	fs, err := nodeA.hub.OpenFileContent(ctx, "stream-b", sessB.Session.ID, reportPath, "")
	if err != nil {
		t.Fatalf("A->B OpenFileContent: %v", err)
	}
	if fs.Name != "report.html" || fs.SizeBytes != int64(len(payload)) || fs.MimeType != "text/html; charset=utf-8" {
		_ = fs.Reader.Close()
		t.Fatalf("unexpected FileStream meta: %+v", fs)
	}

	// Read first 64 KiB, pause, verify concurrent RPC completes immediately under backpressure.
	firstChunk := make([]byte, 64<<10)
	if _, err := io.ReadFull(fs.Reader, firstChunk); err != nil {
		_ = fs.Reader.Close()
		t.Fatalf("read first chunk: %v", err)
	}
	if _, err := nodeA.hub.FetchShellSnapshot(ctx, "stream-b"); err != nil {
		_ = fs.Reader.Close()
		t.Fatalf("concurrent RPC while stream paused: %v", err)
	}
	rest, err := io.ReadAll(fs.Reader)
	if err != nil {
		_ = fs.Reader.Close()
		t.Fatalf("read rest of stream: %v", err)
	}
	if err := fs.Reader.Close(); err != nil {
		t.Fatalf("close file stream: %v", err)
	}
	got := append(append([]byte(nil), firstChunk...), rest...)
	if sha256.Sum256(got) != wantSum {
		t.Fatalf("streamed file content mismatch: got %d bytes, want %d", len(got), len(payload))
	}

	// 4. Reverse direction (B -> A) streaming upload + OpenUploadContent download.
	savedOnA, err := nodeB.hub.SaveUpload(ctx, "stream-a", sessA.Session.ID, "reverse.bin", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("B->A SaveUpload: %v", err)
	}
	gotAtt, upReader, err := nodeB.hub.OpenUploadContent(ctx, "stream-a", sessA.Session.ID, savedOnA.ID)
	if err != nil {
		t.Fatalf("B->A OpenUploadContent: %v", err)
	}
	upBytes, err := io.ReadAll(upReader)
	_ = upReader.Close()
	if err != nil || gotAtt.ID != savedOnA.ID || sha256.Sum256(upBytes) != wantSum {
		t.Fatalf("B->A OpenUploadContent mismatch: len=%d err=%v", len(upBytes), err)
	}

	// 5. Early cancel mid-stream leaves tunnel clean and healthy.
	cancelStream, err := nodeA.hub.OpenFileContent(ctx, "stream-b", sessB.Session.ID, reportPath, "")
	if err != nil {
		t.Fatalf("OpenFileContent for cancel: %v", err)
	}
	buf := make([]byte, 4096)
	if _, err := io.ReadFull(cancelStream.Reader, buf); err != nil {
		t.Fatalf("read before cancel: %v", err)
	}
	if err := cancelStream.Reader.Close(); err != nil {
		t.Fatalf("early close: %v", err)
	}

	// 6. Mid-upload error (oversized image > 3 MB) aborts sender cleanly with ErrPayloadTooLarge.
	bigPNG := make([]byte, domain.MaxInlineImageBytes+1024)
	copy(bigPNG, "\x89PNG\r\n\x1a\n")
	if _, err := nodeA.hub.SaveUpload(ctx, "stream-b", sessB.Session.ID, "huge.png", "image/png", bytes.NewReader(bigPNG)); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized image stream err = %v, want ErrPayloadTooLarge", err)
	}

	// Tunnel stays online and responsive after cancel and upload rejection.
	if _, err := nodeA.hub.FetchShellSnapshot(ctx, "stream-b"); err != nil {
		t.Fatalf("FetchShellSnapshot after cancel/reject: %v", err)
	}
}
