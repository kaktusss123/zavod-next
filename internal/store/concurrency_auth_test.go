package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestConcurrentReadWriteStressNoSQLiteBusy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, WithMaxReaders(8))

	const numSessions = 6
	sessionIDs := make([]string, numSessions)
	for i := range numSessions {
		id := fmt.Sprintf("stress-sess-%d", i)
		sessionIDs[i] = id
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: id,
			Title:     "Stress " + id,
			Harness:   "pi",
		}); err != nil {
			t.Fatalf("CreateSession %s: %v", id, err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 128)
	done := make(chan struct{})

	// Concurrent writers: append events, enqueue/edit/claim/finish queue, patch sessions.
	for w := range numSessions {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sid := sessionIDs[idx]
			for step := range 25 {
				if _, err := s.AppendEvents(ctx, sid, []domain.NewStreamEvent{
					{
						StreamID:    "root",
						TurnID:      fmt.Sprintf("turn-%d", step),
						Kind:        domain.StreamEventKindMessage,
						PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"chunk"}`),
					},
				}); err != nil {
					errCh <- fmt.Errorf("writer %d AppendEvents step %d: %w", idx, step, err)
					return
				}

				msg, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
					CommandID: fmt.Sprintf("stress-cmd-%d-%d", idx, step),
					BodyHash:  fmt.Sprintf("stress-hash-%d-%d", idx, step),
					SessionID: sid,
					Text:      fmt.Sprintf("msg-%d", step),
				})
				if err != nil {
					errCh <- fmt.Errorf("writer %d EnqueueMessage step %d: %w", idx, step, err)
					return
				}

				if _, _, err := s.UpdateQueuedMessage(ctx, sid, msg.ID, fmt.Sprintf("msg-%d-edited", step)); err != nil {
					errCh <- fmt.Errorf("writer %d UpdateQueuedMessage step %d: %w", idx, step, err)
					return
				}

				lease, err := s.ClaimNextQueuedForDispatch(ctx, sid)
				if err != nil {
					errCh <- fmt.Errorf("writer %d ClaimNext step %d: %w", idx, step, err)
					return
				}
				if lease != nil {
					if _, err := s.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
						errCh <- fmt.Errorf("writer %d FinishDelivery step %d: %w", idx, step, err)
						return
					}
				}
			}
		}(w)
	}

	// Concurrent readers: continuous snapshots and event reads while writers hammer the DB.
	var readerWG sync.WaitGroup
	for r := range 8 {
		readerWG.Add(1)
		go func(idx int) {
			defer readerWG.Done()
			sid := sessionIDs[idx%numSessions]
			var lastSeq int64
			for {
				select {
				case <-done:
					return
				default:
				}
				shell, err := s.ListShellSnapshot(ctx)
				if err != nil {
					errCh <- fmt.Errorf("reader %d ListShellSnapshot: %w", idx, err)
					return
				}
				if shell.Seq < lastSeq {
					errCh <- fmt.Errorf("reader %d non-monotonic shell seq: %d < %d", idx, shell.Seq, lastSeq)
					return
				}
				lastSeq = shell.Seq

				snap, err := s.ReadSessionSnapshot(ctx, sid)
				if err != nil {
					errCh <- fmt.Errorf("reader %d ReadSessionSnapshot: %w", idx, err)
					return
				}
				if len(snap.Events) > 0 && snap.Seq < snap.Events[len(snap.Events)-1].Seq {
					errCh <- fmt.Errorf("reader %d inconsistent snapshot seq %d < last event %d", idx, snap.Seq, snap.Events[len(snap.Events)-1].Seq)
					return
				}
				if _, _, err := s.ReadEventsAfter(ctx, sid, 0, 10); err != nil {
					errCh <- fmt.Errorf("reader %d ReadEventsAfter: %w", idx, err)
					return
				}
			}
		}(r)
	}

	wg.Wait()
	close(done)
	readerWG.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent stress error: %v", err)
	}
}

func TestAuthPeerStoreLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	s := openTestStore(t, WithClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}))

	// 1. Create peer invite -> consume -> verify -> touch -> list -> revoke.
	inv, err := s.CreatePeerInvite(ctx, "work-mac", "inv-hash-1", now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("CreatePeerInvite: %v", err)
	}
	if inv.ID == "" || inv.Name != "work-mac" || inv.TokenHash != "inv-hash-1" {
		t.Fatalf("unexpected invite: %+v", inv)
	}

	peer, err := s.ConsumePeerInvite(ctx, "inv-hash-1", domain.Peer{
		PeerID:         "peer-mac-1",
		Role:           domain.PeerRoleNode,
		CredentialHash: "cred-hash-1",
	})
	if err != nil {
		t.Fatalf("ConsumePeerInvite: %v", err)
	}
	if peer.PeerID != "peer-mac-1" || peer.Name != "work-mac" || peer.Role != domain.PeerRoleNode {
		t.Fatalf("unexpected consumed peer: %+v", peer)
	}

	// Reusing the same one-time invite fails with ErrUnauthorized.
	if _, err := s.ConsumePeerInvite(ctx, "inv-hash-1", domain.Peer{
		PeerID:         "peer-mac-2",
		CredentialHash: "cred-hash-2",
	}); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized reusing consumed invite, got %v", err)
	}

	// Expired invite fails with ErrUnauthorized.
	if _, err := s.CreatePeerInvite(ctx, "expired-node", "inv-hash-exp", now.Add(-1*time.Second)); err != nil {
		t.Fatalf("CreatePeerInvite expired: %v", err)
	}
	if _, err := s.ConsumePeerInvite(ctx, "inv-hash-exp", domain.Peer{
		PeerID:         "peer-exp",
		CredentialHash: "cred-hash-exp",
	}); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for expired invite, got %v", err)
	}

	// Unknown invite fails with ErrUnauthorized.
	if _, err := s.ConsumePeerInvite(ctx, "missing-hash", domain.Peer{CredentialHash: "c"}); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unknown invite, got %v", err)
	}

	// Verify active credential.
	verified, err := s.VerifyPeerCredential(ctx, "cred-hash-1")
	if err != nil || verified == nil || verified.PeerID != "peer-mac-1" {
		t.Fatalf("VerifyPeerCredential: peer=%+v err=%v", verified, err)
	}
	if _, err := s.VerifyPeerCredential(ctx, "wrong-cred"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unknown peer cred, got %v", err)
	}

	// TouchPeer updates last_seen_at.
	seenAt := now.Add(2 * time.Minute)
	if err := s.TouchPeer(ctx, "peer-mac-1", seenAt); err != nil {
		t.Fatalf("TouchPeer: %v", err)
	}
	if err := s.TouchPeer(ctx, "peer-missing", seenAt); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound touching unknown peer, got %v", err)
	}

	peers, err := s.ListPeers(ctx)
	if err != nil || len(peers) != 1 || peers[0].LastSeenAt == nil || !peers[0].LastSeenAt.Equal(seenAt) {
		t.Fatalf("ListPeers: %+v err=%v", peers, err)
	}

	// RevokePeer invalidates VerifyPeerCredential and is idempotent.
	if err := s.RevokePeer(ctx, "peer-mac-1"); err != nil {
		t.Fatalf("RevokePeer: %v", err)
	}
	if err := s.RevokePeer(ctx, "peer-mac-1"); err != nil {
		t.Fatalf("idempotent RevokePeer: %v", err)
	}
	if err := s.RevokePeer(ctx, "peer-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound revoking unknown peer, got %v", err)
	}
	if _, err := s.VerifyPeerCredential(ctx, "cred-hash-1"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after RevokePeer, got %v", err)
	}

	// 2. Auth sessions: create -> touch -> revoke -> touch unauthorized.
	authSess, err := s.CreateAuthSession(ctx, "iPhone WireGuard", "tok-hash-1")
	if err != nil {
		t.Fatalf("CreateAuthSession: %v", err)
	}
	if authSess.ID == "" || authSess.Label != "iPhone WireGuard" || authSess.RevokedAt != nil {
		t.Fatalf("unexpected auth session: %+v", authSess)
	}

	usedAt := now.Add(5 * time.Minute)
	touched, err := s.TouchAuthSession(ctx, "tok-hash-1", usedAt)
	if err != nil || touched == nil || !touched.LastUsedAt.Equal(usedAt) {
		t.Fatalf("TouchAuthSession: %+v err=%v", touched, err)
	}
	if _, err := s.TouchAuthSession(ctx, "tok-missing", usedAt); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for unknown auth token, got %v", err)
	}

	if err := s.RevokeAuthSession(ctx, authSess.ID); err != nil {
		t.Fatalf("RevokeAuthSession: %v", err)
	}
	if err := s.RevokeAuthSession(ctx, authSess.ID); err != nil {
		t.Fatalf("idempotent RevokeAuthSession: %v", err)
	}
	if err := s.RevokeAuthSession(ctx, "auth-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound revoking unknown auth session, got %v", err)
	}
	if _, err := s.TouchAuthSession(ctx, "tok-hash-1", usedAt.Add(time.Minute)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after RevokeAuthSession, got %v", err)
	}
}

func TestConsumePeerInviteProtectsActivePeerAndAllowsRevokedRejoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	s := openTestStore(t, WithClock(func() time.Time { return now }))

	// 1. Pair active peer B.
	if _, err := s.CreatePeerInvite(ctx, "peer-b", "inv-b", now.Add(10*time.Minute)); err != nil {
		t.Fatalf("CreatePeerInvite B: %v", err)
	}
	if _, err := s.ConsumePeerInvite(ctx, "inv-b", domain.Peer{
		PeerID:         "node-b",
		Name:           "Node B",
		Role:           domain.PeerRoleNode,
		CredentialHash: "cred-b-original",
	}); err != nil {
		t.Fatalf("ConsumePeerInvite B: %v", err)
	}

	// 2. Redeeming another invite with active peer B's ID must fail with ErrConflict,
	// leave peer B's credentials intact, and NOT consume the invite.
	if _, err := s.CreatePeerInvite(ctx, "peer-c", "inv-c", now.Add(10*time.Minute)); err != nil {
		t.Fatalf("CreatePeerInvite C: %v", err)
	}
	if _, err := s.ConsumePeerInvite(ctx, "inv-c", domain.Peer{
		PeerID:         "node-b",
		Name:           "Hijacker",
		Role:           domain.PeerRoleNode,
		CredentialHash: "cred-hijack",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict overwriting active peer, got %v", err)
	}

	verifiedB, err := s.VerifyPeerCredential(ctx, "cred-b-original")
	if err != nil || verifiedB == nil || verifiedB.PeerID != "node-b" || verifiedB.Name != "Node B" {
		t.Fatalf("active peer credential must remain intact: peer=%+v err=%v", verifiedB, err)
	}
	if _, err := s.VerifyPeerCredential(ctx, "cred-hijack"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("hijack credential must be rejected, got %v", err)
	}

	// Invite C was rolled back and can still be redeemed for peer C.
	peerC, err := s.ConsumePeerInvite(ctx, "inv-c", domain.Peer{
		PeerID:         "node-c",
		Name:           "Node C",
		Role:           domain.PeerRoleNode,
		CredentialHash: "cred-c",
	})
	if err != nil || peerC.PeerID != "node-c" {
		t.Fatalf("unconsumed invite C should still work for node-c: peer=%+v err=%v", peerC, err)
	}

	// 3. Revoking peer B allows re-joining under node-b and clears revoked_at.
	if err := s.RevokePeer(ctx, "node-b"); err != nil {
		t.Fatalf("RevokePeer node-b: %v", err)
	}
	if _, err := s.CreatePeerInvite(ctx, "peer-b-rejoin", "inv-b-rejoin", now.Add(10*time.Minute)); err != nil {
		t.Fatalf("CreatePeerInvite B rejoin: %v", err)
	}
	rejoined, err := s.ConsumePeerInvite(ctx, "inv-b-rejoin", domain.Peer{
		PeerID:         "node-b",
		Name:           "Node B Rejoined",
		Role:           domain.PeerRoleNode,
		CredentialHash: "cred-b-rejoined",
	})
	if err != nil {
		t.Fatalf("ConsumePeerInvite revoked rejoin: %v", err)
	}
	if rejoined.PeerID != "node-b" || rejoined.RevokedAt != nil {
		t.Fatalf("unexpected rejoined peer: %+v", rejoined)
	}

	verifiedRejoined, err := s.VerifyPeerCredential(ctx, "cred-b-rejoined")
	if err != nil || verifiedRejoined == nil || verifiedRejoined.PeerID != "node-b" || verifiedRejoined.Name != "Node B Rejoined" {
		t.Fatalf("rejoined credential should verify: peer=%+v err=%v", verifiedRejoined, err)
	}
	if _, err := s.VerifyPeerCredential(ctx, "cred-b-original"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("old revoked credential must stay invalid, got %v", err)
	}
}
