package peer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestResolveSessionFilePeerCompatibility(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	hub, conn := dialRawTestPeer(t, ctx, "peer-resolve-compat")

	// 1. Older peer without MethodResolveSessionFile replies with unknown peer method -> ErrUnsupportedCapability.
	errCh := make(chan error, 1)
	go func() {
		_, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "tfvalidator-531.md")
		errCh <- err
	}()
	req := readTextEnvelope(t, ctx, conn)
	if req.Type != FrameRPCRequest || req.Method != MethodResolveSessionFile {
		t.Fatalf("expected MethodResolveSessionFile request, got %+v", req)
	}
	var payload resolveSessionFileReq
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		t.Fatalf("unmarshal resolveSessionFileReq: %v", err)
	}
	if payload.SessionID != "s-1" || payload.ReqPath != "tfvalidator-531.md" {
		t.Fatalf("unexpected resolveSessionFileReq: %+v", payload)
	}
	writeTextEnvelope(t, ctx, conn, Envelope{
		Type:  FrameRPCResponse,
		ID:    req.ID,
		Error: encodeRPCError(fmt.Errorf("%w: unknown peer method %q", domain.ErrBadRequest, req.Method)),
	}, nil)
	if err := <-errCh; !errors.Is(err, domain.ErrUnsupportedCapability) {
		t.Fatalf("legacy ResolveSessionFile err = %v, want ErrUnsupportedCapability", err)
	}

	// 2. Capable peer returning candidates succeeds.
	resCh := make(chan domain.ResolveSessionFileResult, 1)
	go func() {
		res, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "tfvalidator-531.md")
		errCh <- err
		resCh <- res
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.ResolveSessionFileResult{
		Path: "tfvalidator-531.md",
		Candidates: []domain.ResolvedFileCandidate{
			{
				RootKind:      domain.ResolvedFileRootSession,
				CanonicalPath: "/tmp/session",
				FullPath:      "/tmp/session/tfvalidator-531.md",
				RelativePath:  "tfvalidator-531.md",
			},
		},
	})
	if err := <-errCh; err != nil {
		t.Fatalf("capable ResolveSessionFile err = %v, want nil", err)
	}
	got := <-resCh
	if len(got.Candidates) != 1 || got.Candidates[0].FullPath != "/tmp/session/tfvalidator-531.md" {
		t.Fatalf("unexpected resolved result: %+v", got)
	}

	// 3. Capable peer returning nil/empty candidates normalizes to non-nil empty slice.
	go func() {
		res, err := hub.ResolveSessionFile(ctx, "peer-resolve-compat", "s-1", "missing.md")
		errCh <- err
		resCh <- res
	}()
	req = readTextEnvelope(t, ctx, conn)
	writeTextEnvelope(t, ctx, conn, Envelope{Type: FrameRPCResponse, ID: req.ID}, domain.ResolveSessionFileResult{
		Path: "missing.md",
	})
	if err := <-errCh; err != nil {
		t.Fatalf("empty ResolveSessionFile err = %v, want nil", err)
	}
	gotEmpty := <-resCh
	if gotEmpty.Candidates == nil || len(gotEmpty.Candidates) != 0 {
		t.Fatalf("expected non-nil empty candidates, got %#v", gotEmpty.Candidates)
	}
}
