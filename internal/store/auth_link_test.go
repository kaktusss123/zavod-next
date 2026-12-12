package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestAuthLinkConcurrencyAndReopenReplay(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "auth-link-concurrency.db")
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	st, err := Open(ctx, dbPath, WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	pendingHash := "pending:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	link, err := st.CreateAuthLink(ctx, "phone", pendingHash, 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink: %v", err)
	}

	// Pending hash must never authenticate as a live session.
	if _, err := st.TouchAuthSession(ctx, pendingHash, now); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("TouchAuthSession(pendingHash) = %v, want ErrUnauthorized", err)
	}

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int32
	var winningHashMu sync.Mutex
	var winningHash string

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			candHash := fmt.Sprintf("livehash-%02d-00000000000000000000000000000000000000000000000000000", idx)
			sess, err := st.RedeemAuthLink(ctx, link.ID, pendingHash, candHash)
			if err == nil {
				winners.Add(1)
				winningHashMu.Lock()
				winningHash = candHash
				winningHashMu.Unlock()
				if sess.ID != link.ID {
					t.Errorf("redeemed session ID = %q, want %q", sess.ID, link.ID)
				}
				if sess.ExchangeExpiresAt != nil {
					t.Errorf("expected nil ExchangeExpiresAt after redeem, got %v", sess.ExchangeExpiresAt)
				}
			} else if !errors.Is(err, domain.ErrUnauthorized) {
				t.Errorf("worker %d unexpected err: %v", idx, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if winners.Load() != 1 {
		t.Fatalf("concurrent RedeemAuthLink winners = %d, want 1", winners.Load())
	}

	// Close and reopen SQLite DB to prove durability and post-reopen replay rejection.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st2, err := Open(ctx, dbPath, WithClock(func() time.Time { return now.Add(time.Second) }))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = st2.Close() }()

	if _, err := st2.RedeemAuthLink(ctx, link.ID, pendingHash, "replay-hash"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("replay after reopen = %v, want ErrUnauthorized", err)
	}
	if _, err := st2.TouchAuthSession(ctx, pendingHash, now.Add(2*time.Second)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("TouchAuthSession(pendingHash) after redeem = %v, want ErrUnauthorized", err)
	}
	touched, err := st2.TouchAuthSession(ctx, winningHash, now.Add(2*time.Second))
	if err != nil || touched.ID != link.ID {
		t.Fatalf("TouchAuthSession(winningHash) after reopen: sess=%+v err=%v", touched, err)
	}
}

func TestAuthLinkExpiryBoundariesAndWriterWait(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) // exact second boundary
	var cur atomic.Int64
	cur.Store(base.UnixNano())

	st, err := Open(ctx, filepath.Join(t.TempDir(), "auth-link-expiry.db"), WithClock(func() time.Time {
		return time.Unix(0, cur.Load()).UTC()
	}))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// 1. Exact boundary: now == expiresAt must fail.
	link1, err := st.CreateAuthLink(ctx, "exact-exp", "pending:exp1", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink 1: %v", err)
	}
	cur.Store(base.Add(5 * time.Minute).UnixNano())
	if _, err := st.RedeemAuthLink(ctx, link1.ID, "pending:exp1", "live-exp1"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("redeem at exact expiresAt = %v, want ErrUnauthorized", err)
	}

	// 2. 1ns before second boundary (12:04:59.999999999 < 12:05:00.000000000) must succeed.
	cur.Store(base.UnixNano())
	link2, err := st.CreateAuthLink(ctx, "before-sec-boundary", "pending:exp2", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink 2: %v", err)
	}
	cur.Store(base.Add(5*time.Minute - time.Nanosecond).UnixNano())
	if sess, err := st.RedeemAuthLink(ctx, link2.ID, "pending:exp2", "live-exp2"); err != nil || sess.ID != link2.ID {
		t.Fatalf("redeem 1ns before expiry: sess=%+v err=%v", sess, err)
	}

	// 3. Writer-wait across expiry: caller starts before expiry, deterministically waits
	// on the single SQLite writer connection (proven by WaitCount increment), clock advances
	// past expiry while waiting, and in-tx clock check rejects redemption.
	start3 := time.Date(2026, 12, 8, 12, 5, 0, 0, time.UTC)
	exp3 := start3.Add(5 * time.Minute)
	cur.Store(start3.UnixNano())
	link3, err := st.CreateAuthLink(ctx, "writer-wait", "pending:exp3", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink 3: %v", err)
	}
	cur.Store(exp3.Add(-time.Second).UnixNano())

	txHeld := make(chan struct{})
	releaseTx := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- st.withWriterTx(ctx, func(_ *db.Queries) error {
			close(txHeld)
			<-releaseTx
			return nil
		})
	}()
	<-txHeld

	beforeWaits := st.writer.Stats().WaitCount
	redeemDone := make(chan error, 1)
	go func() {
		_, err := st.RedeemAuthLink(ctx, link3.ID, "pending:exp3", "live-exp3")
		redeemDone <- err
	}()

	waitCtx, cancelWait := context.WithTimeout(ctx, 2*time.Second)
	defer cancelWait()
	for st.writer.Stats().WaitCount <= beforeWaits {
		if waitCtx.Err() != nil {
			close(releaseTx)
			t.Fatalf("timed out waiting for RedeemAuthLink to block on writer pool (WaitCount=%d)", st.writer.Stats().WaitCount)
		}
		time.Sleep(time.Millisecond)
	}

	// Advance clock past expiry only after confirming RedeemAuthLink is waiting on the writer.
	cur.Store(exp3.Add(time.Millisecond).UnixNano())
	close(releaseTx)

	if err := <-txDone; err != nil {
		t.Fatalf("blocker tx: %v", err)
	}
	if err := <-redeemDone; !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("redeem after writer-wait past expiry = %v, want ErrUnauthorized", err)
	}
	if _, err := st.TouchAuthSession(ctx, "live-exp3", exp3.Add(2*time.Millisecond)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("rejected writer-wait hash must not authenticate: %v", err)
	}
}

func TestAuthLinkPreCommitFailureGrantsNoPrivileges(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	st, err := Open(ctx, filepath.Join(t.TempDir(), "auth-link-abort.db"), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	link, err := st.CreateAuthLink(ctx, "phone", "pending:abort-1", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink: %v", err)
	}

	// Inject a real SQLite pre-commit abort on UPDATE of auth_sessions.
	if _, err := st.writer.ExecContext(ctx, `
		CREATE TRIGGER fail_auth_redeem
		BEFORE UPDATE ON auth_sessions
		BEGIN
			SELECT RAISE(ABORT, 'injected pre-commit failure');
		END;
	`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	if _, err := st.RedeemAuthLink(ctx, link.ID, "pending:abort-1", "candidate-live-hash"); err == nil {
		t.Fatal("expected pre-commit failure during RedeemAuthLink")
	}

	// Remove the fault and verify: candidate hash has NO privileges, and pending link was not consumed.
	if _, err := st.writer.ExecContext(ctx, `DROP TRIGGER fail_auth_redeem;`); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}

	if _, err := st.TouchAuthSession(ctx, "candidate-live-hash", now.Add(time.Second)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("candidate hash after aborted tx = %v, want ErrUnauthorized", err)
	}

	sess, err := st.RedeemAuthLink(ctx, link.ID, "pending:abort-1", "recovered-live-hash")
	if err != nil || sess.ID != link.ID {
		t.Fatalf("subsequent RedeemAuthLink after pre-commit failure: sess=%+v err=%v", sess, err)
	}
	if _, err := st.TouchAuthSession(ctx, "recovered-live-hash", now.Add(2*time.Second)); err != nil {
		t.Fatalf("recovered live hash failed TouchAuthSession: %v", err)
	}
}

func TestAuthLinkRevokeBeforeAndAfterRedeem(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	st, err := Open(ctx, filepath.Join(t.TempDir(), "auth-link-revoke.db"), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Revoke before redeem.
	link1, err := st.CreateAuthLink(ctx, "before", "pending:rev1", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink 1: %v", err)
	}
	if err := st.RevokeAuthSession(ctx, link1.ID); err != nil {
		t.Fatalf("RevokeAuthSession before redeem: %v", err)
	}
	if _, err := st.RedeemAuthLink(ctx, link1.ID, "pending:rev1", "live-rev1"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("redeem revoked link = %v, want ErrUnauthorized", err)
	}

	// Revoke after redeem using the exact same issued ID.
	link2, err := st.CreateAuthLink(ctx, "after", "pending:rev2", 5*time.Minute)
	if err != nil {
		t.Fatalf("CreateAuthLink 2: %v", err)
	}
	if _, err := st.RedeemAuthLink(ctx, link2.ID, "pending:rev2", "live-rev2"); err != nil {
		t.Fatalf("RedeemAuthLink 2: %v", err)
	}
	if _, err := st.TouchAuthSession(ctx, "live-rev2", now.Add(time.Second)); err != nil {
		t.Fatalf("TouchAuthSession before revoke: %v", err)
	}
	if err := st.RevokeAuthSession(ctx, link2.ID); err != nil {
		t.Fatalf("RevokeAuthSession after redeem: %v", err)
	}
	if _, err := st.TouchAuthSession(ctx, "live-rev2", now.Add(2*time.Second)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("TouchAuthSession after revoke = %v, want ErrUnauthorized", err)
	}
}

func TestListAuthSessionsOmitsCredentialsExpiredAndRevoked(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "devices.db"), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	pending, err := st.CreateAuthLink(ctx, "phone", "pending:phone", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.CreateAuthLink(ctx, "expired", "pending:expired", time.Second); err != nil {
		t.Fatal(err)
	}
	live, err := st.CreateAuthSession(ctx, "laptop", "live-hash")
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := st.CreateAuthSession(ctx, "old", "revoked-hash")
	if err != nil {
		t.Fatal(err)
	}
	if err = st.RevokeAuthSession(ctx, revoked.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	sessions, err := st.ListAuthSessions(ctx)
	if err != nil || len(sessions) != 2 {
		t.Fatalf("got %d sessions, want 2, err: %v", len(sessions), err)
	}
	for _, s := range sessions {
		if s.TokenHash != "" {
			t.Fatal("session list disclosed token hash")
		}
		switch s.ID {
		case live.ID:
			if s.Label != "laptop" || s.ExchangeExpiresAt != nil {
				t.Fatalf("unexpected live session: %+v", s)
			}
		case pending.ID:
			if s.Label != "phone" || s.ExchangeExpiresAt == nil || !s.ExchangeExpiresAt.Equal(*pending.ExchangeExpiresAt) {
				t.Fatalf("unexpected pending session: %+v", s)
			}
		default:
			t.Fatalf("unexpected session %q", s.ID)
		}
	}
	for id, want := range map[string]bool{live.ID: true, pending.ID: false, revoked.ID: false, "unknown": false} {
		if got, err := st.AuthSessionActive(ctx, id); err != nil || got != want {
			t.Fatalf("active %s: got %t, want %t, err %v", id, got, want, err)
		}
	}
}
