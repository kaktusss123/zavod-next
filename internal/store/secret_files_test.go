package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSecretFilesStoreLifecycleAndTTL(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "zavod.db"), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	ctx := context.Background()
	s1, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: "sess-1", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession s1: %v", err)
	}
	s2, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: "sess-2", Harness: "codex"})
	if err != nil {
		t.Fatalf("CreateSession s2: %v", err)
	}

	// Default 24h TTL secret.
	rec1, err := st.CreateSecretFileCommand(ctx, domain.CreateSecretFileCmd{
		SecretID:  "sec-1",
		SessionID: s1.Session.ID,
		Name:      "prod-token",
	}, "opaque1.secret", 12, nil)
	if err != nil {
		t.Fatalf("CreateSecretFileCommand rec1: %v", err)
	}
	if rec1.ExpiresAt == nil || !rec1.ExpiresAt.Equal(now.Add(24*time.Hour)) {
		t.Fatalf("rec1.ExpiresAt = %v, want %v", rec1.ExpiresAt, now.Add(24*time.Hour))
	}

	// Keep-until-deleted secret.
	rec2, err := st.CreateSecretFileCommand(ctx, domain.CreateSecretFileCmd{
		SecretID:         "sec-2",
		SessionID:        s1.Session.ID,
		Name:             "long-lived-key",
		KeepUntilDeleted: true,
	}, "opaque2.secret", 24, nil)
	if err != nil {
		t.Fatalf("CreateSecretFileCommand rec2: %v", err)
	}
	if rec2.ExpiresAt != nil || !rec2.KeepUntilDeleted {
		t.Fatalf("rec2 = %+v, want keepUntilDeleted=true and nil ExpiresAt", rec2)
	}

	// Cross-session lookup denied.
	if _, err := st.GetSecretFile(ctx, s2.Session.ID, rec1.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session GetSecretFile err = %v, want ErrNotFound", err)
	}

	// Advance +2h: toggling keepUntilDeleted=false->false must NOT extend TTL.
	now = now.Add(2 * time.Hour)
	upd, _, err := st.UpdateSecretFileRetentionCommand(ctx, s1.Session.ID, rec1.ID, false, nil)
	if err != nil {
		t.Fatalf("UpdateSecretFileRetentionCommand(false->false): %v", err)
	}
	if upd.ExpiresAt == nil || !upd.ExpiresAt.Equal(rec1.ExpiresAt.UTC()) {
		t.Fatalf("false->false extended TTL: got %v, want %v", upd.ExpiresAt, rec1.ExpiresAt)
	}

	// Advance to exact +24h boundary: rec1 is expired and pruned; rec2 survives.
	now = rec1.CreatedAt.Add(24 * time.Hour)
	if !rec1.IsExpiredAt(now) {
		t.Fatalf("rec1.IsExpiredAt(+24h) = false, want true")
	}
	// Expired secret cannot be resurrected by toggling keepUntilDeleted=true.
	if _, expiredStorage, err := st.UpdateSecretFileRetentionCommand(ctx, s1.Session.ID, rec1.ID, true, nil); !errors.Is(err, domain.ErrNotFound) || expiredStorage != "opaque1.secret" {
		t.Fatalf("resurrect expired err=%v storage=%q, want ErrNotFound + opaque1.secret", err, expiredStorage)
	}
	pruned, err := st.PruneExpiredSecretFiles(ctx)
	if err != nil {
		t.Fatalf("PruneExpiredSecretFiles: %v", err)
	}
	if len(pruned) != 1 || pruned[0] != "opaque1.secret" {
		t.Fatalf("pruned = %v, want [opaque1.secret]", pruned)
	}

	list, err := st.ListSecretFiles(ctx, s1.Session.ID)
	if err != nil {
		t.Fatalf("ListSecretFiles: %v", err)
	}
	if len(list) != 1 || list[0].ID != rec2.ID {
		t.Fatalf("ListSecretFiles = %+v, want only rec2", list)
	}

	// Session delete cascades secret_files rows and returns storage names for unlink.
	delRes, err := st.DeleteSession(ctx, s1.Session.ID)
	if err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if len(delRes.SecretStorageNames) != 1 || delRes.SecretStorageNames[0] != "opaque2.secret" {
		t.Fatalf("DeleteSession SecretStorageNames = %v, want [opaque2.secret]", delRes.SecretStorageNames)
	}
	remaining, err := st.ListAllSecretStorageNames(ctx)
	if err != nil {
		t.Fatalf("ListAllSecretStorageNames: %v", err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining storage names after session delete = %v, want empty", remaining)
	}
}
