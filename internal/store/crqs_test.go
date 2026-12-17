package store

import (
	"context"
	"path/filepath"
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

func createCRQSession(t *testing.T, st *Store) string {
	t.Helper()
	res, err := st.CreateSession(t.Context(), domain.CreateSessionCmd{Title: "CRQ test", Harness: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	return res.Session.ID
}

func TestStoreSessionChangeRequestsSourceAndStatus(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	sid := createCRQSession(t, st)
	current := domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/project", Number: 9,
		Source: domain.ChangeRequestSourceEvent, State: domain.ChangeRequestStateOpen, UpdatedAt: time.Now().UTC(),
	}
	upsert := func(item domain.ChangeRequest, want domain.ChangeRequestSource) {
		t.Helper()
		if _, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{item}); err != nil || !changed {
			t.Fatalf("upsert %s: changed=%v, err=%v", item.Source, changed, err)
		}
		got, err := st.ListSessionChangeRequests(ctx, sid)
		if err != nil || len(got) != 1 || got[0].Source != want || got[0].State != current.State || !got[0].UpdatedAt.Equal(current.UpdatedAt) {
			t.Fatalf("expected source %s with state %s at %v, got %+v, err=%v", want, current.State, current.UpdatedAt, got, err)
		}
	}
	upsert(current, current.Source)
	for _, stronger := range []domain.ChangeRequestSource{
		domain.ChangeRequestSourceMessage, domain.ChangeRequestSourceAction,
		domain.ChangeRequestSourceBranch, domain.ChangeRequestSourceManual,
	} {
		older := current
		older.Source = stronger
		older.State = domain.ChangeRequestStateClosed
		older.UpdatedAt = current.UpdatedAt.Add(-time.Minute)
		upsert(older, stronger)

		current.Authoritative = true
		current.UpdatedAt = current.UpdatedAt.Add(time.Minute)
		if current.State == domain.ChangeRequestStateOpen {
			current.State = domain.ChangeRequestStateDraft
		} else {
			current.State = domain.ChangeRequestStateOpen
		}
		upsert(current, stronger)
		current.Source = stronger
	}
}

func TestStoreSessionChangeRequestLinkIsNotAStatusObservation(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	sid := createCRQSession(t, st)
	poll := domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/project", Number: 9,
		Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateOpen, UpdatedAt: time.Now().UTC(),
	}
	link := poll
	link.Source, link.State, link.UpdatedAt = domain.ChangeRequestSourceManual, "", poll.UpdatedAt.Add(time.Minute)
	refresh := poll
	refresh.Source, refresh.State, refresh.Authoritative = domain.ChangeRequestSourceEvent, domain.ChangeRequestStateClosed, true
	refresh.UpdatedAt = poll.UpdatedAt.Add(time.Second)
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{poll, link, refresh}); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || got[0].State != refresh.State || got[0].Source != link.Source || !got[0].UpdatedAt.Equal(refresh.UpdatedAt) {
		t.Fatalf("link blocked a fresher status: %+v, err=%v", got, err)
	}
}

func TestStoreSessionChangeRequestPrune(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	sid := createCRQSession(t, st)
	legacy := domain.ChangeRequest{
		Provider: domain.ForgeProviderGitLab, Host: "GITLAB.com", RepoPath: "/Org/Project/", Number: 1,
		Source: domain.ChangeRequestSourceEvent,
	}
	promoted, unlisted := legacy, legacy
	promoted.Number, unlisted.Number = 2, 3
	if _, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{legacy, promoted, unlisted}); err != nil {
		t.Fatal(err)
	}
	discard := []domain.ChangeRequest{legacy, promoted}
	promoted.Source = domain.ChangeRequestSourceMessage
	before, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{promoted})
	if err != nil {
		t.Fatal(err)
	}
	seq, changed, err := st.PruneLegacySessionChangeRequests(ctx, sid, discard)
	if err != nil || !changed || seq != before+1 {
		t.Fatalf("prune = (%d, %v, %v), want seq=%d", seq, changed, err, before+1)
	}
	if seq, changed, err := st.PruneLegacySessionChangeRequests(ctx, sid, discard); err != nil || changed || seq != 0 {
		t.Fatalf("repeat prune = (%d, %v, %v)", seq, changed, err)
	}
	poll := legacy
	poll.Authoritative, poll.State = true, domain.ChangeRequestStateOpen
	if seq, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{poll}); err != nil || changed || seq != 0 {
		t.Fatalf("late number poll restored a pruned link: (%d, %v, %v)", seq, changed, err)
	}
	got, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 2 || got[0].Source != promoted.Source || got[0].Number != promoted.Number || got[1].Number != unlisted.Number {
		t.Fatalf("prune removed another link: %+v, err=%v", got, err)
	}
	poll.Source = domain.ChangeRequestSourceAction
	if next, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{poll}); err != nil || !changed || next != seq+1 {
		t.Fatalf("new evidence blocked after prune: (%d, %v, %v)", next, changed, err)
	}
}

func TestStoreSessionChangeRequestManualLink(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "crqs.sqlite")
	open := func() *Store {
		t.Helper()
		st, err := OpenSeeded(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	st := open()
	sid, other := createCRQSession(t, st), createCRQSession(t, st)
	item := domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/project", Number: 1,
		Source: domain.ChangeRequestSourceBranch, State: domain.ChangeRequestStateOpen,
	}
	for _, id := range []string{sid, other} {
		if _, changed, err := st.UpsertSessionChangeRequests(ctx, id, []domain.ChangeRequest{item}); err != nil || !changed {
			t.Fatalf("initial branch in %s: %v, %v", id, changed, err)
		}
	}
	key := item
	key.Host, key.RepoPath = "GitHub.com", " /Org/Project/ "
	seq, changed, err := st.SetSessionChangeRequestLink(ctx, sid, key, false)
	if err != nil || !changed || seq == 0 {
		t.Fatalf("unlink = (%d, %v, %v)", seq, changed, err)
	}
	if next, changed, err := st.SetSessionChangeRequestLink(ctx, sid, key, false); err != nil || changed || next != 0 {
		t.Fatalf("repeat unlink = (%d, %v, %v)", next, changed, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	for _, source := range []domain.ChangeRequestSource{
		domain.ChangeRequestSourceBranch, domain.ChangeRequestSourceEvent, domain.ChangeRequestSourceMessage,
		domain.ChangeRequestSourceAction, domain.ChangeRequestSourceManual,
	} {
		incoming := item
		incoming.Source = source
		if next, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{incoming}); err != nil || changed || next != 0 {
			t.Fatalf("automatic %s restored a detached link: (%d, %v, %v)", source, next, changed, err)
		}
	}
	snap, err := st.ListShellSnapshot(ctx)
	if err != nil || snap.Seq != seq || len(snap.Items) != 2 {
		t.Fatalf("after unlink: snapshot=%+v, err=%v", snap, err)
	}
	for _, session := range snap.Items {
		if (session.ID == sid && len(session.ChangeRequests) != 0) || (session.ID == other && len(session.ChangeRequests) != 1) {
			t.Fatalf("unlink not isolated to session %s: %+v", sid, session)
		}
	}
	if got, err := st.GetShellSession(ctx, snap.NodeID, sid); err != nil || len(got.ChangeRequests) != 0 {
		t.Fatalf("unlinked item still visible: %+v, err=%v", got.ChangeRequests, err)
	}
	next, changed, err := st.SetSessionChangeRequestLink(ctx, sid, key, true)
	if err != nil || !changed || next != seq+1 {
		t.Fatalf("relink = (%d, %v, %v)", next, changed, err)
	}
	if seq, changed, err := st.SetSessionChangeRequestLink(ctx, sid, item, true); err != nil || changed || seq != 0 {
		t.Fatalf("repeat relink = (%d, %v, %v)", seq, changed, err)
	}
	item.State = domain.ChangeRequestStateMerged
	if _, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{item}); err != nil || !changed {
		t.Fatalf("poll after relink: changed=%v, err=%v", changed, err)
	}
	got, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || got[0].Source != domain.ChangeRequestSourceManual || got[0].State != item.State {
		t.Fatalf("relinked item: %+v, err=%v", got, err)
	}
}

func TestStoreSessionChangeRequestConcurrentUnlink(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	sid := createCRQSession(t, st)
	item := domain.ChangeRequest{
		Provider: domain.ForgeProviderGitHub, Host: "github.com", RepoPath: "org/project", Number: 1,
		Source: domain.ChangeRequestSourceBranch,
	}
	// The same outcome is required whether discovery or unlink commits first.
	discovered := make(chan error, 1)
	go func() {
		_, _, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{item})
		discovered <- err
	}()
	_, _, unlinkErr := st.SetSessionChangeRequestLink(ctx, sid, item, false)
	if err := <-discovered; err != nil || unlinkErr != nil {
		t.Fatalf("discover: %v, unlink: %v", err, unlinkErr)
	}
	if got, err := st.ListSessionChangeRequests(ctx, sid); err != nil || len(got) != 0 {
		t.Fatalf("concurrent discovery restored an unlinked request: %+v, err=%v", got, err)
	}
}

func TestStoreSessionChangeRequestPersistsNewerObservationTimestampWithoutSeqBump(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "crq-timestamps.sqlite")
	open := func() *Store {
		t.Helper()
		st, err := OpenSeeded(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	st := open()
	sid := createCRQSession(t, st)
	t1000 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	t1001 := t1000.Add(time.Minute)
	t1002 := t1000.Add(2 * time.Minute)
	t1003 := t1000.Add(3 * time.Minute)

	base := domain.ChangeRequest{
		Provider:      domain.ForgeProviderGitHub,
		Host:          "github.com",
		RepoPath:      "org/project",
		Number:        42,
		Title:         "Fix reliability",
		URL:           "https://github.com/org/project/pull/42",
		State:         domain.ChangeRequestStateOpen,
		CIState:       domain.ChangeRequestCIStateFailed,
		CIURL:         "https://github.com/org/project/actions/runs/100",
		CIRunID:       "100",
		Source:        domain.ChangeRequestSourceBranch,
		UpdatedAt:     t1000,
		Authoritative: true,
	}

	// 10:00 failed -> persisted and advances last_seq.
	seq1, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{base})
	if err != nil || !changed || seq1 == 0 {
		t.Fatalf("10:00 failed upsert = (%d, %v, %v), want changed=true", seq1, changed, err)
	}

	// 10:02 failed (identical visible fields) -> must persist UpdatedAt=10:02 without advancing last_seq.
	reconfirmed := base
	reconfirmed.UpdatedAt = t1002
	seq2, changed2, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{reconfirmed})
	if err != nil || changed2 || seq2 != 0 {
		t.Fatalf("10:02 failed upsert = (%d, %v, %v), want (0, false, nil)", seq2, changed2, err)
	}

	// Close and reopen SQLite to verify UpdatedAt=10:02 survived restart.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	defer func() { _ = st.Close() }()

	snap, err := st.ListShellSnapshot(ctx)
	if err != nil || snap.Seq != seq1 {
		t.Fatalf("reopened shell snapshot seq = %d (want %d), err=%v", snap.Seq, seq1, err)
	}
	got, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || got[0].CIState != domain.ChangeRequestCIStateFailed || !got[0].UpdatedAt.Equal(t1002) {
		t.Fatalf("after reopen got %+v, want failed at %v, err=%v", got, t1002, err)
	}

	// 10:01 stale passed observation must be rejected because 10:02 was persisted.
	stalePassed := base
	stalePassed.CIState = domain.ChangeRequestCIStatePassed
	stalePassed.CIRunID = "99"
	stalePassed.UpdatedAt = t1001
	seqStale, changedStale, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{stalePassed})
	if err != nil || changedStale || seqStale != 0 {
		t.Fatalf("10:01 stale passed upsert = (%d, %v, %v), want (0, false, nil)", seqStale, changedStale, err)
	}
	got, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || got[0].CIState != domain.ChangeRequestCIStateFailed || !got[0].UpdatedAt.Equal(t1002) {
		t.Fatalf("stale 10:01 observation overwrote 10:02 failure: %+v, err=%v", got, err)
	}

	// 10:03 newer passed observation must be accepted and advance last_seq.
	freshPassed := base
	freshPassed.CIState = domain.ChangeRequestCIStatePassed
	freshPassed.CIRunID = "101"
	freshPassed.UpdatedAt = t1003
	seq3, changed3, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{freshPassed})
	if err != nil || !changed3 || seq3 != seq1+1 {
		t.Fatalf("10:03 fresh passed upsert = (%d, %v, %v), want (%d, true, nil)", seq3, changed3, err, seq1+1)
	}
	got, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || got[0].CIState != domain.ChangeRequestCIStatePassed || !got[0].UpdatedAt.Equal(t1003) {
		t.Fatalf("after 10:03 passed got %+v, want passed at %v, err=%v", got, t1003, err)
	}
}

func TestStoreSessionChangeRequestPartialUpdatePreservesCITimestamp(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	sid := createCRQSession(t, st)
	t1000 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	t1100 := t1000.Add(time.Hour)
	t1105 := t1100.Add(5 * time.Minute)

	initial := domain.ChangeRequest{
		Provider:      domain.ForgeProviderGitLab,
		Host:          "gitlab.example.com",
		RepoPath:      "org/repo",
		Number:        93,
		Title:         "Old MR title",
		URL:           "https://gitlab.example.com/org/repo/-/merge_requests/93",
		State:         domain.ChangeRequestStateOpen,
		CIState:       domain.ChangeRequestCIStatePassed,
		CIURL:         "https://gitlab.example.com/org/repo/-/pipelines/700",
		CIRunID:       "700",
		Source:        domain.ChangeRequestSourceBranch,
		UpdatedAt:     t1000,
		Authoritative: true,
	}
	if _, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{initial}); err != nil || !changed {
		t.Fatalf("initial upsert: changed=%v err=%v", changed, err)
	}

	// Non-authoritative partial list item updates title at 11:00 without CI details.
	partial := domain.ChangeRequest{
		Provider:      domain.ForgeProviderGitLab,
		Host:          "gitlab.example.com",
		RepoPath:      "org/repo",
		Number:        93,
		Title:         "New MR title",
		URL:           initial.URL,
		State:         domain.ChangeRequestStateOpen,
		CIState:       domain.ChangeRequestCIStateUnknown,
		Source:        domain.ChangeRequestSourceBranch,
		UpdatedAt:     t1100,
		Authoritative: false,
	}
	if _, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{partial}); err != nil || !changed {
		t.Fatalf("partial title upsert: changed=%v err=%v", changed, err)
	}
	got, err := st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 {
		t.Fatalf("list after partial upsert: %+v, err=%v", got, err)
	}
	if got[0].Title != "New MR title" || got[0].CIState != domain.ChangeRequestCIStatePassed || got[0].CIRunID != "700" || !got[0].UpdatedAt.Equal(t1000) {
		t.Fatalf("partial update must keep CI state and 10:00 timestamp, got %+v", got[0])
	}

	// Subsequent authoritative CI check at 11:05 with same passed color advances timestamp without bumping seq.
	reconfirmed := initial
	reconfirmed.Title = "New MR title"
	reconfirmed.UpdatedAt = t1105
	if seq, changed, err := st.UpsertSessionChangeRequests(ctx, sid, []domain.ChangeRequest{reconfirmed}); err != nil || changed || seq != 0 {
		t.Fatalf("authoritative reconfirm = (%d, %v, %v), want (0, false, nil)", seq, changed, err)
	}
	got, err = st.ListSessionChangeRequests(ctx, sid)
	if err != nil || len(got) != 1 || !got[0].UpdatedAt.Equal(t1105) {
		t.Fatalf("reconfirmed timestamp not persisted: %+v, err=%v", got, err)
	}
}
