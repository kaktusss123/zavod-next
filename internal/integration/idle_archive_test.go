package integration_test

import (
	"context"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestArchiveReleasesProcessWithoutInvalidatingUndo(t *testing.T) {
	ctx := context.Background()
	drv := newScriptedDriver("codex")
	st, eng, _ := newRealNodeStack(t, t.TempDir(), drv, nil)
	defer func() { _ = eng.Shutdown(ctx); _ = st.Close() }()
	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	id := created.Session.ID
	send := func(command string) {
		t.Helper()
		if _, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{CommandID: command, SessionID: id, Mode: domain.InputModeSend, Text: command}); err != nil {
			t.Fatal(err)
		}
	}
	send("first")
	old := drv.latestSession(id)
	if err := old.completeLatestTurn(ctx, "ok"); err != nil {
		t.Fatal(err)
	}
	hide := true
	archived, err := eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, Archived: &hide})
	if err != nil || archived.ArchiveRevision == nil {
		t.Fatalf("archive failed: %v", err)
	}
	waitUntil(t, 3*time.Second, "archive release", func() bool {
		leases, err := st.ListStaleLeases(ctx)
		return err == nil && len(leases) == 0
	})
	current, err := st.GetSession(ctx, id)
	if err != nil || current.QueuePaused || current.Status != domain.SessionStatusIdle ||
		!current.UpdatedAt.Equal(archived.UpdatedAt) || current.NativeSessionID != old.nativeID {
		t.Fatalf("release changed session: %+v, %v", current, err)
	}
	if _, err = eng.PatchSession(ctx, domain.PatchSessionCmd{SessionID: id, GuardedArchive: &domain.GuardedArchiveCmd{
		Action: domain.GuardedArchiveActionRestore, ExpectedRevision: *archived.ArchiveRevision,
	}}); err != nil {
		t.Fatal(err)
	}
	send("next")
	currentDS := drv.latestSession(id)
	if currentDS == old || currentDS.nativeID != old.nativeID || drv.sendCount.Load() != 2 {
		t.Fatal("incorrect resume or duplicate delivery")
	}
}
