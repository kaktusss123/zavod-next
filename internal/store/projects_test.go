package store

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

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
