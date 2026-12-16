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

	// 6. Mid-upload error (oversized image > 3 MB) aborts sender mid-stream well before EOF.
	bigPNG := make([]byte, 10<<20)
	copy(bigPNG, "\x89PNG\r\n\x1a\n")
	countingSrc := &countingReader{r: bytes.NewReader(bigPNG)}
	if _, err := nodeA.hub.SaveUpload(ctx, "stream-b", sessB.Session.ID, "huge.png", "image/png", countingSrc); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("oversized image stream err = %v, want ErrPayloadTooLarge", err)
	}
	if countingSrc.n >= 6<<20 {
		t.Fatalf("oversized image streamed %d bytes before abort; want mid-stream abort < 6 MiB", countingSrc.n)
	}

	// Tunnel stays online and responsive after cancel and upload rejection.
	if _, err := nodeA.hub.FetchShellSnapshot(ctx, "stream-b"); err != nil {
		t.Fatalf("FetchShellSnapshot after cancel/reject: %v", err)
	}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func TestFileStreamDisconnectDuringUploadDoesNotDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "disc-a", "Disc A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "disc-b", "Disc B", domain.NodeRoleNode)

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Disc B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "disc-b", "Disc B")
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
	clientDone := make(chan struct{})
	var clientErr error
	go func() {
		clientErr = client.Run(clientCtx)
		close(clientDone)
	}()
	defer func() {
		stopClient()
		select {
		case <-clientDone:
		case <-time.After(5 * time.Second):
			t.Errorf("client.Run deadlocked on cleanup")
		}
	}()

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitForPeerState(t, nodeA.hub, "disc-b", true)

	sessB, err := nodeA.hub.CreateSession(ctx, "disc-b", domain.CreateSessionCmd{
		CommandID: "disc-create-b",
		Title:     "Disc B Session",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	firstChunkWritten := make(chan struct{})
	go func() {
		_, _ = pw.Write(bytes.Repeat([]byte("z"), 128<<10))
		close(firstChunkWritten)
		// Block until pipe is closed so the responder stays parked inside serveUploadStream.
		<-ctx.Done()
		_ = pw.Close()
	}()

	uploadErrCh := make(chan error, 1)
	go func() {
		_, upErr := nodeA.hub.SaveUpload(ctx, "disc-b", sessB.Session.ID, "stalled.bin", "application/octet-stream", pr)
		uploadErrCh <- upErr
	}()

	select {
	case <-firstChunkWritten:
	case <-ctx.Done():
		t.Fatal("timed out waiting for first upload chunk")
	}

	// Wait briefly until responder has registered the active upload stream, then sever the tunnel.
	time.Sleep(50 * time.Millisecond)
	stopClient()

	select {
	case <-clientDone:
		if clientErr != nil && !errors.Is(clientErr, context.Canceled) {
			t.Fatalf("client.Run unexpected error: %v", clientErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: client.Run did not exit when tunnel disconnected mid-upload")
	}

	_ = pw.Close()
	select {
	case upErr := <-uploadErrCh:
		if upErr == nil {
			t.Fatal("expected upload error after mid-stream disconnect")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: SaveUpload did not return after mid-stream disconnect")
	}
}

type blockingFileContentEngine struct {
	domain.EngineService
	entered  chan struct{}
	canceled chan struct{}
}

func (b *blockingFileContentEngine) OpenFileContent(ctx context.Context, _, _, _ string) (domain.FileStream, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	select {
	case b.canceled <- struct{}{}:
	default:
	}
	return domain.FileStream{}, ctx.Err()
}

func TestFileStreamEarlyCancelBeforeReadyCleansUpResponder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	nodeA := newBidirTestNode(t, "cancel-a", "Cancel A", domain.NodeRoleHub)
	nodeB := newBidirTestNode(t, "cancel-b", "Cancel B", domain.NodeRoleNode)

	blockingEng := &blockingFileContentEngine{
		EngineService: nodeB.engine,
		entered:       make(chan struct{}, 1),
		canceled:      make(chan struct{}, 1),
	}

	_, token, err := nodeA.authSvc.CreatePeerInvite(ctx, "Cancel B", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	_, cred, err := nodeA.authSvc.JoinPeer(ctx, token, "cancel-b", "Cancel B")
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}

	client, err := NewClient(ClientConfig{
		HubURL:     nodeA.server.URL,
		Credential: cred,
		Engine:     blockingEng,
		Hub:        nodeB.hub,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	clientCtx, stopClient := context.WithCancel(ctx)
	doneCh := make(chan error, 1)
	go func() { doneCh <- client.Run(clientCtx) }()
	t.Cleanup(func() {
		stopClient()
		if err := <-doneCh; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("client.Run exited with unexpected error: %v", err)
		}
	})

	if err := client.WaitConnected(ctx); err != nil {
		t.Fatalf("WaitConnected: %v", err)
	}
	waitForPeerState(t, nodeA.hub, "cancel-b", true)

	openCtx, cancelOpen := context.WithCancel(ctx)
	openErrCh := make(chan error, 1)
	go func() {
		_, openErr := nodeA.hub.OpenFileContent(openCtx, "cancel-b", "sess-1", "/tmp/slow.bin", "")
		openErrCh <- openErr
	}()

	select {
	case <-blockingEng.entered:
	case <-ctx.Done():
		t.Fatal("timed out waiting for responder OpenFileContent")
	}

	// Cancel before FrameStreamReady is ever sent.
	cancelOpen()

	select {
	case openErr := <-openErrCh:
		if !errors.Is(openErr, context.Canceled) {
			t.Fatalf("OpenFileContent err = %v, want context.Canceled", openErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OpenFileContent did not return on early cancel")
	}

	select {
	case <-blockingEng.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("responder OpenFileContent context was not canceled on early FrameStreamClose")
	}
}

func TestReadBoundedUploadPreservesPayloadTooLarge(t *testing.T) {
	h := NewHub(HubConfig{MaxUploadBytes: 1024})
	_, err := h.readBoundedUpload(errReader{err: domain.ErrPayloadTooLarge})
	if !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("err = %v, want ErrPayloadTooLarge", err)
	}
	if errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("err = %v, must not wrap ErrBadRequest", err)
	}
}

type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}
