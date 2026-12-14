package store

import (
	"context"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestStoreSessionChangeRequestsLifecycle(t *testing.T) {
	st := openTestStore(t)
	ctx := context.Background()

	res, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-crq-1",
		Title:     "CRQ test",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	sid := res.Session.ID

	seq1, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider: domain.ForgeProviderGitHub,
			Host:     "github.com",
			RepoPath: "kaktusss123/zavod-next",
			Number:   26,
			URL:      "https://github.com/kaktusss123/zavod-next/pull/26",
			State:    domain.ChangeRequestStateUnknown,
			CIState:  domain.ChangeRequestCIStateUnknown,
			Source:   domain.ChangeRequestSourceEvent,
		},
	})
	if err != nil || !changed || seq1 == 0 {
		t.Fatalf("initial upsert = (%d, %v, %v), want changed=true", seq1, changed, err)
	}

	// Idempotent repeat does not advance seq.
	seqDup, changedDup, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider: domain.ForgeProviderGitHub,
			Host:     "github.com",
			RepoPath: "kaktusss123/zavod-next",
			Number:   26,
			URL:      "https://github.com/kaktusss123/zavod-next/pull/26",
			State:    domain.ChangeRequestStateUnknown,
			CIState:  domain.ChangeRequestCIStateUnknown,
			Source:   domain.ChangeRequestSourceEvent,
		},
	})
	if err != nil || changedDup || seqDup != 0 {
		t.Fatalf("duplicate upsert = (%d, %v, %v), want changed=false", seqDup, changedDup, err)
	}

	// Enriched poll update merges cleanly and advances seq.
	seq2, changed2, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:    domain.ForgeProviderGitHub,
			Host:        "github.com",
			RepoPath:    "kaktusss123/zavod-next",
			Number:      26,
			ProjectName: "zavod-next",
			Branch:      "feat/crq",
			Title:       "Add CRQ badges",
			URL:         "https://github.com/kaktusss123/zavod-next/pull/26",
			State:       domain.ChangeRequestStateOpen,
			CIState:     domain.ChangeRequestCIStateFailed,
			CIURL:       "https://github.com/kaktusss123/zavod-next/actions/runs/9241",
			CIRunID:     "9241",
			Source:      domain.ChangeRequestSourceBranch,
		},
	})
	if err != nil || !changed2 || seq2 <= seq1 {
		t.Fatalf("enriched upsert = (%d, %v, %v), want seq>%d", seq2, changed2, err, seq1)
	}

	// Later event-only stub must not overwrite known state/title/CI.
	_, changed3, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider: domain.ForgeProviderGitHub,
			Host:     "github.com",
			RepoPath: "kaktusss123/zavod-next",
			Number:   26,
			URL:      "https://github.com/kaktusss123/zavod-next/pull/26",
			State:    domain.ChangeRequestStateUnknown,
			CIState:  domain.ChangeRequestCIStateUnknown,
			Source:   domain.ChangeRequestSourceEvent,
		},
	})
	if err != nil || changed3 {
		t.Fatalf("event stub after poll = (%v, %v), want changed=false", changed3, err)
	}

	// Visible in ListShellSnapshot and GetShellSession.
	snap, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot: %v", err)
	}
	if len(snap.Items) != 1 || len(snap.Items[0].ChangeRequests) != 1 {
		t.Fatalf("unexpected shell snapshot crqs: %+v", snap.Items)
	}
	got := snap.Items[0].ChangeRequests[0]
	if got.State != domain.ChangeRequestStateOpen || got.CIState != domain.ChangeRequestCIStateFailed || got.CIRunID != "9241" || got.ProjectName != "zavod-next" {
		t.Fatalf("unexpected crq in snapshot: %+v", got)
	}

	// Case-insensitive repo_path deduplication + authoritative API response clearing CI back to unknown.
	_, changedCleared, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "GitHub.com",
			RepoPath:      "Kaktusss123/Zavod-Next",
			Number:        26,
			URL:           "https://github.com/kaktusss123/zavod-next/pull/26",
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStateUnknown,
			Source:        domain.ChangeRequestSourceBranch,
			Authoritative: true,
		},
	})
	if err != nil || !changedCleared {
		t.Fatalf("authoritative CI clear = (%v, %v), want changed=true", changedCleared, err)
	}
	list, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil {
		t.Fatalf("ListSessionChangeRequests: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 deduplicated row, got %d: %+v", len(list), list)
	}
	if list[0].CIState != domain.ChangeRequestCIStateUnknown || list[0].CIURL != "" || list[0].CIRunID != "" {
		t.Fatalf("expected cleared CI fields after authoritative poll, got %+v", list[0])
	}

	// F2: Stale cached observation (older UpdatedAt) must never overwrite fresher failed status.
	tOld := time.Now().UTC().Add(time.Minute)
	tNew := tOld.Add(30 * time.Second)
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        26,
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStateFailed,
			CIURL:         "https://github.com/kaktusss123/zavod-next/actions/runs/999",
			CIRunID:       "999",
			Source:        domain.ChangeRequestSourceEvent,
			UpdatedAt:     tNew,
			Authoritative: true,
		},
	}); err != nil {
		t.Fatalf("upsert fresh failed CRQ: %v", err)
	}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        26,
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStatePassed,
			CIURL:         "https://github.com/kaktusss123/zavod-next/actions/runs/888",
			CIRunID:       "888",
			Source:        domain.ChangeRequestSourceBranch,
			UpdatedAt:     tOld,
			Authoritative: true,
		},
	}); err != nil {
		t.Fatalf("upsert stale passed CRQ: %v", err)
	}
	list, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil {
		t.Fatalf("ListSessionChangeRequests after stale upsert: %v", err)
	}
	if len(list) != 1 || list[0].CIState != domain.ChangeRequestCIStateFailed || list[0].CIRunID != "999" {
		t.Fatalf("stale observation clobbered fresher failed CI: %+v", list)
	}

	// F7: Non-authoritative partial update (e.g. GitLab list item without head_pipeline)
	// must preserve previously known CI status and URL.
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        26,
			Title:         "Updated partial title",
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStateUnknown,
			Source:        domain.ChangeRequestSourceBranch,
			UpdatedAt:     tNew.Add(10 * time.Second),
			Authoritative: false,
		},
	}); err != nil {
		t.Fatalf("upsert non-authoritative partial CRQ: %v", err)
	}
	list, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil {
		t.Fatalf("ListSessionChangeRequests after partial upsert: %v", err)
	}
	if len(list) != 1 || list[0].CIState != domain.ChangeRequestCIStateFailed || list[0].CIRunID != "999" || list[0].Title != "Updated partial title" {
		t.Fatalf("non-authoritative partial update erased CI fields: %+v", list)
	}

	// F14: An unpolled unknown event stub with a newer timestamp must still accept
	// a cached authoritative poll result whose UpdatedAt is slightly older.
	stubTime := tNew.Add(2 * time.Minute)
	cachedPollTime := stubTime.Add(-30 * time.Second)
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        99,
			URL:           "https://github.com/kaktusss123/zavod-next/pull/99",
			State:         domain.ChangeRequestStateUnknown,
			CIState:       domain.ChangeRequestCIStateUnknown,
			Source:        domain.ChangeRequestSourceEvent,
			UpdatedAt:     stubTime,
			Authoritative: false,
		},
	}); err != nil {
		t.Fatalf("upsert unknown event stub #99: %v", err)
	}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        99,
			Title:         "Cached PR #99",
			URL:           "https://github.com/kaktusss123/zavod-next/pull/99",
			State:         domain.ChangeRequestStateOpen,
			CIState:       domain.ChangeRequestCIStatePassed,
			Source:        domain.ChangeRequestSourceEvent,
			UpdatedAt:     cachedPollTime,
			Authoritative: true,
		},
	}); err != nil {
		t.Fatalf("upsert cached authoritative #99: %v", err)
	}
	list, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil {
		t.Fatalf("ListSessionChangeRequests for #99: %v", err)
	}
	var got99 *domain.ChangeRequest
	for i := range list {
		if list[i].Number == 99 {
			got99 = &list[i]
			break
		}
	}
	if got99 == nil || got99.State != domain.ChangeRequestStateOpen || got99.CIState != domain.ChangeRequestCIStatePassed {
		t.Fatalf("expected cached authoritative result to populate unknown stub #99, got %+v", got99)
	}

	// Authoritative none replaces unknown/passed and survives a subsequent non-authoritative unknown stub.
	tNone := stubTime.Add(time.Minute)
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        99,
			URL:           "https://github.com/kaktusss123/zavod-next/pull/99",
			State:         domain.ChangeRequestStateMerged,
			CIState:       domain.ChangeRequestCIStateNone,
			Source:        domain.ChangeRequestSourceBranch,
			UpdatedAt:     tNone,
			Authoritative: true,
		},
	}); err != nil {
		t.Fatalf("upsert authoritative none #99: %v", err)
	}
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{
		{
			Provider:      domain.ForgeProviderGitHub,
			Host:          "github.com",
			RepoPath:      "kaktusss123/zavod-next",
			Number:        99,
			URL:           "https://github.com/kaktusss123/zavod-next/pull/99",
			State:         domain.ChangeRequestStateUnknown,
			CIState:       domain.ChangeRequestCIStateUnknown,
			Source:        domain.ChangeRequestSourceEvent,
			UpdatedAt:     tNone.Add(time.Second),
			Authoritative: false,
		},
	}); err != nil {
		t.Fatalf("upsert non-authoritative stub after none #99: %v", err)
	}
	list, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil {
		t.Fatalf("ListSessionChangeRequests after none: %v", err)
	}
	got99 = nil
	for i := range list {
		if list[i].Number == 99 {
			got99 = &list[i]
			break
		}
	}
	if got99 == nil || got99.State != domain.ChangeRequestStateMerged || got99.CIState != domain.ChangeRequestCIStateNone {
		t.Fatalf("expected authoritative none to persist across unknown stub, got %+v", got99)
	}
}
