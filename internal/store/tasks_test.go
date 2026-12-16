package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/store"
)

func TestSessionTaskPersistenceAndLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "zavod.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	initialTask := &domain.SessionTask{
		Key:    "TEAM-42",
		Title:  "Fix retry loop",
		URL:    "https://jira.example.org/browse/TEAM-42",
		Source: domain.SessionTaskSourceJira,
	}
	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-task-1",
		Harness:   "codex",
		Title:     "Fix retry loop",
		Task:      initialTask,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !created.Session.Task.Equal(initialTask) {
		t.Fatalf("created task = %+v, want %+v", created.Session.Task, initialTask)
	}

	// GetSession, ReadSessionSnapshot, and ListShellSnapshot all expose Task.
	got, err := st.GetSession(ctx, created.Session.ID)
	if err != nil || !got.Task.Equal(initialTask) {
		t.Fatalf("GetSession task = %+v, err=%v", got.Task, err)
	}
	snap, err := st.ReadSessionSnapshot(ctx, created.Session.ID)
	if err != nil || !snap.Session.Task.Equal(initialTask) {
		t.Fatalf("ReadSessionSnapshot task = %+v, err=%v", snap.Session.Task, err)
	}
	shellSnap, err := st.ListShellSnapshot(ctx)
	if err != nil || len(shellSnap.Items) != 1 || !shellSnap.Items[0].Task.Equal(initialTask) {
		t.Fatalf("ListShellSnapshot task = %+v, err=%v", shellSnap.Items, err)
	}

	// Patching title without TaskPatch preserves existing task.
	newTitle := "Renamed session"
	patchedTitle, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: created.Session.ID,
		Title:     &newTitle,
	})
	if err != nil || !patchedTitle.Task.Equal(initialTask) {
		t.Fatalf("PatchSession title wiped task: %+v, err=%v", patchedTitle.Task, err)
	}

	// Replacing task via TaskPatch updates stored task.
	replacement := &domain.SessionTask{
		Key:    "OPS-99",
		Title:  "Follow-up ticket",
		Source: domain.SessionTaskSourceManual,
	}
	patchedTask, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: created.Session.ID,
		TaskPatch: &domain.SessionTaskPatch{Task: replacement},
	})
	if err != nil || !patchedTask.Task.Equal(replacement) {
		t.Fatalf("PatchSession replace task = %+v, err=%v", patchedTask.Task, err)
	}

	// Clearing task via TaskPatch{Task: nil} removes it cleanly.
	cleared, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: created.Session.ID,
		TaskPatch: &domain.SessionTaskPatch{Task: nil},
	})
	if err != nil || cleared.Task != nil {
		t.Fatalf("PatchSession clear task = %+v, err=%v", cleared.Task, err)
	}
}
