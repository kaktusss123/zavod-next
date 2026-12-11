package store

import (
	"context"
	"testing"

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
}
