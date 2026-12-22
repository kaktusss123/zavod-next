package engine

import (
	"context"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type shellStubStore struct {
	domain.Store
	cards map[string]domain.SessionSummary
}

func (s *shellStubStore) GetShellSession(_ context.Context, _, sessionID string) (domain.SessionSummary, error) {
	row, ok := s.cards[sessionID]
	if !ok {
		return domain.SessionSummary{}, domain.ErrNotFound
	}
	return row, nil
}

type pendingActivityStub struct {
	domain.UpdateActivityStore
	pending bool
	err     error
}

func (p pendingActivityStub) SessionHasPendingOrUncertainDelivery(context.Context, string) (bool, error) {
	return p.pending, p.err
}

func TestScheduleBlockIgnoresEmptyQueueProbe(t *testing.T) {
	sess := domain.Session{ID: "work", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}
	store := &shellStubStore{
		cards: map[string]domain.SessionSummary{sess.ID: {ID: sess.ID, Status: sess.Status}},
	}
	e := &Engine{
		store:               store,
		updateActivityStore: pendingActivityStub{},
		sessions:            map[string]*sessionRuntime{},
	}
	rt := e.getOrCreateRuntime(sess.ID)
	rt.dispatching = true
	rt.queuePending = true
	if got := e.scheduleBlock(t.Context(), sess); got != "" {
		t.Fatalf("empty queue probe blocked delivery: %q", got)
	}
	card := store.cards[sess.ID]
	card.QueuedCount = 1
	store.cards[sess.ID] = card
	if got := e.scheduleBlock(t.Context(), sess); got != "queue" {
		t.Fatalf("pending message: got %q, want queue", got)
	}
	card.QueuedCount = 0
	store.cards[sess.ID] = card
	rt.turnActive = true
	if got := e.scheduleBlock(t.Context(), sess); got != "busy" {
		t.Fatalf("claimed message: got %q, want busy", got)
	}
}

func TestScheduleBlockColdPersistedStatusesAndPriority(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()

	run := func(sess domain.Session, summary domain.SessionSummary, pending bool) string {
		st := &shellStubStore{
			cards: map[string]domain.SessionSummary{sess.ID: summary},
		}
		e := &Engine{
			store:               st,
			updateActivityStore: pendingActivityStub{pending: pending},
			sessions:            map[string]*sessionRuntime{}, // Cold state: no in-memory runtime.
		}
		return e.scheduleBlock(ctx, sess)
	}

	baseSess := domain.Session{ID: "s1", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}
	baseSummary := domain.SessionSummary{ID: "s1", Kind: domain.SessionKindUser, Status: domain.SessionStatusIdle}

	// Ordinary cold sessions (idle / error / interrupted) must NOT be falsely blocked.
	for _, st := range []domain.SessionStatus{domain.SessionStatusIdle, domain.SessionStatusError, domain.SessionStatusInterrupted} {
		s, sum := baseSess, baseSummary
		s.Status, sum.Status = st, st
		if got := run(s, sum, false); got != "" {
			t.Fatalf("cold ordinary status %q got blocked with %q", st, got)
		}
	}

	// Cold persisted active statuses (running / stopping / waiting_input) MUST block with "busy".
	for _, st := range []domain.SessionStatus{domain.SessionStatusRunning, domain.SessionStatusStopping, domain.SessionStatusWaitingInput} {
		s, sum := baseSess, baseSummary
		s.Status, sum.Status = st, st
		if got := run(s, sum, false); got != "busy" {
			t.Fatalf("cold persisted status %q = %q, want %q", st, got, "busy")
		}
	}

	// Priorities: session_changed > paused > uncertain > dialog > queue > busy.
	archivedSess := baseSess
	archivedSess.ArchivedAt = &now
	archivedSess.Status = domain.SessionStatusRunning
	runningSummary := baseSummary
	runningSummary.Status = domain.SessionStatusRunning
	if got := run(archivedSess, runningSummary, true); got != "session_changed" {
		t.Fatalf("archived + running = %q, want session_changed", got)
	}

	uncSess := baseSess
	uncSess.HasUncertain = true
	uncSummary := runningSummary
	uncSummary.PendingDialogsCount = 1
	uncSummary.QueuedCount = 1
	if got := run(uncSess, uncSummary, false); got != "uncertain" {
		t.Fatalf("hasUncertain + dialog + queue + running = %q, want uncertain", got)
	}

	dlgSummary := runningSummary
	dlgSummary.PendingDialogsCount = 1
	dlgSummary.QueuedCount = 1
	if got := run(baseSess, dlgSummary, false); got != "dialog" {
		t.Fatalf("dialog + queue + running = %q, want dialog", got)
	}

	qSummary := runningSummary
	qSummary.QueuedCount = 1
	if got := run(baseSess, qSummary, false); got != "queue" {
		t.Fatalf("queue + running = %q, want queue", got)
	}

	// Out-of-snapshot pending/uncertain delivery check still fires on an idle cold session.
	if got := run(baseSess, baseSummary, true); got != "uncertain" {
		t.Fatalf("idle + pending delivery = %q, want uncertain", got)
	}
}
