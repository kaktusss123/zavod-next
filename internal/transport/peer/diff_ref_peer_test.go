package peer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestDiffModeAndReadFileAtRefPeerCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "peer-compat")

	// 1. Legacy peer returning empty Mode for non-working diff must fail with ErrUnsupportedCapability.
	errCh := make(chan error, 1)
	go func() {
		_, err := hub.LocalDiff(ctx, "peer-compat", "s-1", domain.DiffOpts{Mode: domain.DiffModeCommits})
		errCh <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodLocalDiff {
		t.Fatalf("expected MethodLocalDiff request, got %+v", req)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.WorkspaceDiff{
		Files: []domain.DiffFile{},
	})
	if err := <-errCh; !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("legacy LocalDiff(commits) err = %v, want ErrUnsupportedCapability", err)
	}

	// 2. Capable peer returning Mode succeeds.
	go func() {
		res, err := hub.LocalDiff(ctx, "peer-compat", "s-1", domain.DiffOpts{Mode: domain.DiffModeCommits})
		if err == nil && res.Mode != domain.DiffModeCommits {
			err = errors.New("unexpected mode")
		}
		errCh <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.WorkspaceDiff{
		Files: []domain.DiffFile{},
		Mode:  domain.DiffModeCommits,
	})
	if err := <-errCh; err != nil {
		t.Fatalf("capable LocalDiff(commits) err = %v, want nil", err)
	}

	// 3. ReadFileAtRef uses dedicated MethodReadFileAtRef and rejects missing Ref in response.
	go func() {
		_, err := hub.ReadFileAtRef(ctx, "peer-compat", "s-1", "repo/a.txt", "abc1234")
		errCh <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodReadFileAtRef {
		t.Fatalf("expected MethodReadFileAtRef request, got %+v", req)
	}
	var rfReq readFileReq
	if err := json.Unmarshal(req.Payload, &rfReq); err != nil {
		t.Fatalf("unmarshal readFileReq: %v", err)
	}
	if rfReq.Ref != "abc1234" || rfReq.ReqPath != "repo/a.txt" {
		t.Fatalf("unexpected readFileReq: %+v", rfReq)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.FileContent{
		Path:    "repo/a.txt",
		Content: "wrong working tree content",
	})
	if err := <-errCh; !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("legacy ReadFileAtRef with empty Ref err = %v, want ErrUnsupportedCapability", err)
	}

	// 4. Capable peer returning matching Ref succeeds.
	go func() {
		fc, err := hub.ReadFileAtRef(ctx, "peer-compat", "s-1", "repo/a.txt", "abc1234")
		if err == nil && (fc.Ref != "abc1234" || fc.Content != "historical") {
			err = errors.New("unexpected historical file content")
		}
		errCh <- err
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.FileContent{
		Path:    "repo/a.txt",
		Ref:     "abc1234",
		Content: "historical",
	})
	if err := <-errCh; err != nil {
		t.Fatalf("capable ReadFileAtRef err = %v, want nil", err)
	}
}
