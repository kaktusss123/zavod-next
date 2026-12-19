package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestAnalysisProjectScope(t *testing.T) {
	ctx := t.Context()
	s := openTestStore(t)
	create := func(name string) string {
		t.Helper()
		c, err := s.CreateSession(ctx, domain.CreateSessionCmd{Title: name, Harness: "pi"})
		if err != nil {
			t.Fatal(err)
		}
		return c.Session.ID
	}
	ordinary, protected := create("manual"), create("observing")
	if _, err := s.UpdateSchedule(ctx, protected, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true, Target: &domain.AnalysisTarget{ModelID: "local/model"}}, nil
	}); err != nil {
		t.Fatal(err)
	}

	check := func(id string, ev domain.StreamEvent, want bool) {
		t.Helper()
		var payload domain.SessionEventPayload
		if err := json.Unmarshal(ev.PayloadJSON, &payload); err != nil {
			t.Fatal(err)
		}
		sess, err := s.GetSession(ctx, id)
		if err != nil || sess.SandboxRestartRequired != want || payload.SandboxRestartRequired == nil || *payload.SandboxRestartRequired != want {
			t.Errorf("restart flag for %s: stored=%v event=%s err=%v, want %v", id, sess.SandboxRestartRequired, ev.PayloadJSON, err, want)
		}
	}
	for _, item := range []struct{ id, name string }{
		{ordinary, "common"}, {protected, "common"}, {protected, "private"}, {protected, "temporary"},
	} {
		_, ev, err := s.AttachProject(ctx, item.id, domain.ProjectRef{Name: item.name, CanonicalPath: "/repo/" + item.name}, true)
		if err != nil {
			t.Fatal(err)
		}
		check(item.id, ev, item.id == ordinary)
	}
	ev, err := s.DetachProject(ctx, protected, "temporary", true)
	if err != nil {
		t.Fatal(err)
	}
	check(protected, ev, false)
	// A common path is still a valid suggestion through an ordinary association.
	if _, err = s.UpdateSchedule(ctx, protected, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: false}, nil
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := s.ListProjectPaths(ctx)
	if err != nil || !slices.Equal(paths, []string{"/repo/common", "/repo/private"}) {
		t.Errorf("operator paths: %v, %v", paths, err)
	}
	agent := domain.AgentContext(ctx)
	paths, err = s.ListProjectPaths(agent)
	if err != nil || !slices.Equal(paths, []string{"/repo/common"}) {
		t.Errorf("agent paths: %v, %v", paths, err)
	}
	recent, err := s.ListRecentProjects(agent, 10)
	if err != nil || len(recent) != 1 || recent[0].CanonicalPath != "/repo/common" {
		t.Errorf("agent suggestions: %+v %v", recent, err)
	}
}

func TestProjectChangesRefreshAvailableScheduleTargets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t)
	const id = "schedule-targets"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Title: "Targets", Harness: "pi"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSchedule(ctx, id, nil, func(domain.SessionSchedules) (domain.ScheduleUpdate, error) {
		return domain.ScheduleUpdate{Enabled: true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	assertTargets := func(event domain.StreamEvent, count int) {
		t.Helper()
		view, err := s.SessionSchedules(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !view.Enabled || view.Seq != event.Seq || len(view.GitTargets) != count {
			t.Fatalf("after project event %d, want %d targets at the same revision, got %+v", event.Seq, count, view)
		}
	}
	ref, attached, err := s.AttachProject(ctx, id, domain.ProjectRef{
		Name: "repo", CanonicalPath: "/project/repo", Kind: domain.ProjectKindRepo,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	assertTargets(attached, 1)
	detached, err := s.DetachProject(ctx, id, ref.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	assertTargets(detached, 0)
}

func TestAttachProjectDisambiguationAndConcurrencyInWriteTx(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	const sessionID = "sess-attach-concurrent"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID,
		Title:     "Concurrent attach",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "repo", CanonicalPath: "/a/repo", Kind: domain.ProjectKindDir},
		},
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	inputs := []domain.ProjectRef{
		{Name: "repo", CanonicalPath: "/b/repo", Kind: domain.ProjectKindDir},
		{Name: "repo", CanonicalPath: "/b/repo", Kind: domain.ProjectKindDir},
		{Name: "repo", CanonicalPath: "/c/repo", Kind: domain.ProjectKindDir},
	}
	type attachResult struct {
		path string
		ref  domain.ProjectRef
		ev   domain.StreamEvent
		err  error
	}
	results := make([]attachResult, len(inputs))

	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, in := range inputs {
		wg.Add(1)
		go func(idx int, req domain.ProjectRef) {
			defer wg.Done()
			<-start
			ref, ev, err := s.AttachProject(ctx, sessionID, req, false)
			results[idx] = attachResult{path: req.CanonicalPath, ref: ref, ev: ev, err: err}
		}(i, in)
	}
	close(start)
	wg.Wait()

	var (
		bSuccess  int
		bConflict int
		cSuccess  int
		byName    = map[string]string{"repo": "/a/repo"}
	)
	for _, r := range results {
		if r.err != nil {
			if r.path == "/b/repo" && errors.Is(r.err, domain.ErrConflict) {
				bConflict++
				continue
			}
			t.Fatalf("AttachProject(%q) unexpected err = %v", r.path, r.err)
		}
		switch r.path {
		case "/b/repo":
			bSuccess++
		case "/c/repo":
			cSuccess++
		}
		if r.ref.CanonicalPath != r.path {
			t.Fatalf("AttachProject(%q) CanonicalPath = %q", r.path, r.ref.CanonicalPath)
		}
		if prev, dup := byName[r.ref.Name]; dup {
			t.Fatalf("duplicate assigned project name %q for %q and %q", r.ref.Name, prev, r.path)
		}
		byName[r.ref.Name] = r.path

		var payload domain.SessionEventPayload
		if err := json.Unmarshal(r.ev.PayloadJSON, &payload); err != nil {
			t.Fatalf("unmarshal attach event: %v", err)
		}
		if r.ev.Kind != domain.StreamEventKindSession ||
			payload.Action != domain.SessionMutationProjectAttached ||
			payload.ProjectName != r.ref.Name ||
			payload.Project == nil ||
			payload.Project.Name != r.ref.Name ||
			payload.Project.CanonicalPath != r.path {
			t.Fatalf("attach event mismatch for %q: ev=%+v payload=%+v", r.path, r.ev, payload)
		}
	}

	if bSuccess != 1 || bConflict != 1 || cSuccess != 1 {
		t.Fatalf("counts: bSuccess=%d bConflict=%d cSuccess=%d, want 1, 1, 1", bSuccess, bConflict, cSuccess)
	}
	for _, wantName := range []string{"repo", "repo-2", "repo-3"} {
		if _, ok := byName[wantName]; !ok {
			t.Fatalf("missing expected project name %q in %+v", wantName, byName)
		}
	}

	stored, err := s.ListProjects(ctx, sessionID)
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("ListProjects len = %d (%+v), want 3", len(stored), stored)
	}
	for _, p := range stored {
		if byName[p.Name] != p.CanonicalPath {
			t.Fatalf("stored project %q -> %q, want %q", p.Name, p.CanonicalPath, byName[p.Name])
		}
	}
}

func TestDetachProjectCommandByBindingIDPreventsStaleSameNameDetach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)

	meta, err := s.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}
	const (
		sessionA = "sess-detach-binding-a"
		sessionB = "sess-detach-binding-b"
	)
	for _, sid := range []string{sessionA, sessionB} {
		if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: sid,
			Title:     "Binding detach safety",
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	intakeFor := func(op domain.IntakeOperation, cmdID string) *domain.IntakeIdentity {
		return &domain.IntakeIdentity{
			Address: domain.IntakeAddress{
				NodeID:    meta.NodeID,
				NodeEpoch: meta.NodeEpoch,
				CommandID: cmdID,
			},
			Operation:   op,
			Fingerprint: "fp-" + cmdID,
		}
	}

	first, _, err := s.AttachProjectCommand(ctx, sessionA, domain.ProjectRef{
		Name: "repo", CanonicalPath: "/srv/a/repo", Kind: domain.ProjectKindRepo,
	}, false, intakeFor(domain.IntakeAttachProject, "attach-1"))
	if err != nil || first.BindingID == "" || first.Name != "repo" {
		t.Fatalf("AttachProjectCommand(first) = (%+v, %v)", first, err)
	}

	if _, err := s.DetachProjectCommand(ctx, sessionA, first.BindingID, false, intakeFor(domain.IntakeDetachProject, "detach-1")); err != nil {
		t.Fatalf("DetachProjectCommand(first): %v", err)
	}

	// Re-attach a different directory under the freed name "repo".
	second, _, err := s.AttachProjectCommand(ctx, sessionA, domain.ProjectRef{
		Name: "repo", CanonicalPath: "/srv/b/repo", Kind: domain.ProjectKindRepo,
	}, false, intakeFor(domain.IntakeAttachProject, "attach-2"))
	if err != nil || second.BindingID == "" || second.Name != "repo" || second.BindingID == first.BindingID {
		t.Fatalf("AttachProjectCommand(second) = (%+v, %v), want fresh bindingId", second, err)
	}

	// A delayed detach referencing the old bindingId must fail and keep the new same-named project attached.
	if _, err := s.DetachProjectCommand(ctx, sessionA, first.BindingID, false, intakeFor(domain.IntakeDetachProject, "detach-stale-1")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("stale DetachProjectCommand(first.BindingID) err = %v, want ErrNotFound", err)
	}
	stored, err := s.ListProjects(ctx, sessionA)
	if err != nil || len(stored) != 1 || stored[0].BindingID != second.BindingID || stored[0].CanonicalPath != "/srv/b/repo" {
		t.Fatalf("projects after stale detach = (%+v, %v), want second binding intact", stored, err)
	}

	// Detaching and re-attaching the exact same canonical path mints a fresh bindingId,
	// so a stale detach for the previous binding of that same path is also rejected.
	if _, err := s.DetachProjectCommand(ctx, sessionA, second.BindingID, false, intakeFor(domain.IntakeDetachProject, "detach-2")); err != nil {
		t.Fatalf("DetachProjectCommand(second): %v", err)
	}
	third, _, err := s.AttachProjectCommand(ctx, sessionA, domain.ProjectRef{
		Name: "repo", CanonicalPath: "/srv/b/repo", Kind: domain.ProjectKindRepo,
	}, false, intakeFor(domain.IntakeAttachProject, "attach-3"))
	if err != nil || third.BindingID == "" || third.BindingID == second.BindingID {
		t.Fatalf("AttachProjectCommand(third) = (%+v, %v), want fresh bindingId", third, err)
	}
	if _, err := s.DetachProjectCommand(ctx, sessionA, second.BindingID, false, intakeFor(domain.IntakeDetachProject, "detach-stale-2")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("stale DetachProjectCommand(second.BindingID) err = %v, want ErrNotFound", err)
	}

	// Cross-session detach using sessionA's active bindingId must also be rejected.
	if _, err := s.DetachProjectCommand(ctx, sessionB, third.BindingID, false, intakeFor(domain.IntakeDetachProject, "detach-cross-session")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cross-session DetachProjectCommand err = %v, want ErrNotFound", err)
	}
	stored, err = s.ListProjects(ctx, sessionA)
	if err != nil || len(stored) != 1 || stored[0].BindingID != third.BindingID {
		t.Fatalf("projects after cross-session detach = (%+v, %v), want third binding intact", stored, err)
	}
}

func TestListRecentProjectsOrderingAndDeletedExclusion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	now := time.Date(2026, 12, 10, 12, 0, 1, 0, time.UTC)
	s, err := Open(ctx, ":memory:", WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// Exact whole second ("...01Z") followed by sub-second ("...01.5Z") verifies real time.Time
	// ordering rather than ASCII RFC3339Nano string sort (where 'Z' > '.').
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-1",
		Title:     "First",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "alpha", CanonicalPath: "/work/alpha", Kind: domain.ProjectKindRepo},
		},
	}); err != nil {
		t.Fatalf("CreateSession sess-1: %v", err)
	}

	now = time.Date(2026, 12, 10, 12, 0, 1, 500_000_000, time.UTC)
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-2",
		Title:     "Second",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "beta", CanonicalPath: "/work/beta", Kind: domain.ProjectKindDir},
		},
	}); err != nil {
		t.Fatalf("CreateSession sess-2: %v", err)
	}

	// Deleted session's exclusive project must not appear in recents.
	now = time.Date(2026, 12, 10, 12, 0, 5, 0, time.UTC)
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-deleted",
		Title:     "Deleted",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "gone", CanonicalPath: "/work/gone", Kind: domain.ProjectKindRepo},
		},
	}); err != nil {
		t.Fatalf("CreateSession sess-deleted: %v", err)
	}
	if _, err := s.DeleteSession(ctx, "sess-deleted"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}

	// Updating sess-1 bumps /work/alpha ahead of /work/beta.
	now = time.Date(2026, 12, 10, 12, 0, 10, 0, time.UTC)
	title := "First Updated"
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-1",
		Title:     &title,
	}); err != nil {
		t.Fatalf("PatchSession: %v", err)
	}

	recent, err := s.ListRecentProjects(ctx, 10)
	if err != nil {
		t.Fatalf("ListRecentProjects: %v", err)
	}
	if len(recent) != 2 {
		t.Fatalf("ListRecentProjects len = %d (%+v), want 2", len(recent), recent)
	}
	if recent[0].CanonicalPath != "/work/alpha" || recent[1].CanonicalPath != "/work/beta" {
		t.Fatalf("ListRecentProjects order = [%s, %s], want [/work/alpha, /work/beta]", recent[0].CanonicalPath, recent[1].CanonicalPath)
	}
	if recent[0].Kind != domain.ProjectKindRepo || !recent[0].LastUsedAt.Equal(now) {
		t.Fatalf("recent[0] = %+v, want kind=repo lastUsedAt=%v", recent[0], now)
	}

	limited, err := s.ListRecentProjects(ctx, 1)
	if err != nil {
		t.Fatalf("ListRecentProjects(limit=1): %v", err)
	}
	if len(limited) != 1 || limited[0].CanonicalPath != "/work/alpha" {
		t.Fatalf("ListRecentProjects(limit=1) = %+v, want only /work/alpha", limited)
	}
}
