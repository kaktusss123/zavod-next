package engine

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type shellOwnerStubStore struct {
	domain.Store
	meta      domain.NodeMeta
	cards     map[string][]domain.SessionSummary
	errs      map[string]error
	deadlines []time.Time
}

func (s *shellOwnerStubStore) NodeMeta(context.Context) (domain.NodeMeta, error) {
	return s.meta, nil
}

func (s *shellOwnerStubStore) GetShellSession(_ context.Context, _, sessionID string) (domain.SessionSummary, error) {
	return s.cards[sessionID][0], nil
}

func (s *shellOwnerStubStore) ListShellUpserts(ctx context.Context, _, sessionID string) ([]domain.SessionSummary, error) {
	deadline, _ := ctx.Deadline()
	s.deadlines = append(s.deadlines, deadline)
	if err := s.errs[sessionID]; err != nil {
		return nil, err
	}
	rows, ok := s.cards[sessionID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return rows, nil
}

func TestPublishShellIncludesBackgroundOwnerTitleAndErrors(t *testing.T) {
	child := domain.SessionSummary{ID: "child", Kind: domain.SessionKindUser, Background: &domain.Background{OwnerSessionID: "owner"}}
	owner := domain.SessionSummary{ID: "owner", Kind: domain.SessionKindUser, ScheduleAlert: "work_completed"}
	st := &shellOwnerStubStore{
		meta: domain.NodeMeta{NodeID: "node-1", NodeEpoch: "ep-1"},
		cards: map[string][]domain.SessionSummary{
			"child": {child, owner},
			"owner": {owner},
		},
		errs: map[string]error{},
	}
	broker := NewEventBroker(8, 8)
	e := &Engine{
		cfg:      Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
		store:    st,
		broker:   broker,
		sessions: map[string]*sessionRuntime{},
	}
	// Mark both child and owner as generating titles to prove each card gets its own flag.
	e.sessions["child"] = &sessionRuntime{sessionID: "child", autoRenameInFlight: true}
	e.sessions["owner"] = &sessionRuntime{sessionID: "owner", manualRenameInFlight: true}

	sub := broker.prepareShellSub()
	broker.activateShellSub(sub, domain.ShellSnapshot{NodeID: "node-1", NodeEpoch: "ep-1", Seq: 0})
	defer sub.Close()
	nextDelta := func() domain.ShellDelta {
		t.Helper()
		select {
		case d, ok := <-sub.Events():
			if !ok {
				t.Fatal("unexpected shell invalidation")
			}
			return d
		default:
			t.Fatal("no delta published")
			return domain.ShellDelta{}
		}
	}

	// Ordinary sessions still cost a single read. Both cards of an inbox run
	// must share one deadline while the publisher holds commitPublishMu.
	e.publishShellUpsert("owner", 1)
	if delta := nextDelta(); len(delta.Upserts) != 1 || len(st.deadlines) != 1 {
		t.Fatalf("ordinary session: %+v, reads=%d", delta, len(st.deadlines))
	}
	st.deadlines = nil

	// 1. Upsert child includes both child and owner in a single delta with independent TitleGenerating flags.
	e.publishShellUpsert("child", 2)
	delta := nextDelta()
	if len(st.deadlines) != 1 || st.deadlines[0].IsZero() {
		t.Fatalf("expected a single bounded read for child and owner: %v", st.deadlines)
	}
	if delta.Seq != 2 || len(delta.Upserts) != 2 ||
		delta.Upserts[0].ID != "child" || !delta.Upserts[0].TitleGenerating ||
		delta.Upserts[1].ID != "owner" || !delta.Upserts[1].TitleGenerating {
		t.Fatalf("unexpected combined upsert delta: %+v", delta)
	}

	// 2. Deleted owner (ErrNotFound) omits owner without invalidating the subscription.
	delete(st.cards, "owner")
	st.cards["child"] = []domain.SessionSummary{child}
	e.publishShellUpsert("child", 3)
	delta = nextDelta()
	if delta.Seq != 3 || len(delta.Upserts) != 1 || delta.Upserts[0].ID != "child" || sub.NeedsResync() {
		t.Fatalf("deleted owner upsert delta: %+v (resync=%v)", delta, sub.NeedsResync())
	}

	// 3. Removal with deleted owner omits owner without invalidating the subscription.
	e.publishShellRemoval("child", 4, "owner")
	delta = nextDelta()
	if delta.Seq != 4 || len(delta.Upserts) != 0 || len(delta.RemovedIDs) != 1 || delta.RemovedIDs[0] != "child" || sub.NeedsResync() {
		t.Fatalf("deleted owner removal delta: %+v (resync=%v)", delta, sub.NeedsResync())
	}

	// 4. Removal with live owner puts both RemovedIDs and owner Upsert in one delta with owner's TitleGenerating.
	owner.ScheduleAlert = "inbox_blocked"
	st.cards["owner"] = []domain.SessionSummary{owner}
	e.publishShellRemoval("child", 5, "owner")
	delta = nextDelta()
	if delta.Seq != 5 || len(delta.RemovedIDs) != 1 || delta.RemovedIDs[0] != "child" ||
		len(delta.Upserts) != 1 || delta.Upserts[0].ID != "owner" || !delta.Upserts[0].TitleGenerating {
		t.Fatalf("live owner removal delta: %+v", delta)
	}

	// 5. A failed read of the pair forces a resync.
	st.errs["child"] = context.DeadlineExceeded
	e.publishShellUpsert("child", 6)
	if _, ok := <-sub.Events(); ok || !sub.NeedsResync() {
		t.Fatalf("expected resync on owner read error during upsert (ok=%v resync=%v)", ok, sub.NeedsResync())
	}

	// 6. A failed owner read on removal also forces a resync.
	st.errs["owner"] = context.DeadlineExceeded
	sub2 := broker.prepareShellSub()
	broker.activateShellSub(sub2, domain.ShellSnapshot{NodeID: "node-1", NodeEpoch: "ep-1", Seq: 6})
	defer sub2.Close()
	e.publishShellRemoval("child", 7, "owner")
	if _, ok := <-sub2.Events(); ok || !sub2.NeedsResync() {
		t.Fatalf("expected resync on owner read error during removal (ok=%v resync=%v)", ok, sub2.NeedsResync())
	}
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
	store := &shellOwnerStubStore{
		cards: map[string][]domain.SessionSummary{sess.ID: {{ID: sess.ID, Status: sess.Status}}},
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
	store.cards[sess.ID][0].QueuedCount = 1
	if got := e.scheduleBlock(t.Context(), sess); got != "queue" {
		t.Fatalf("pending message: got %q, want queue", got)
	}
	store.cards[sess.ID][0].QueuedCount = 0
	rt.turnActive = true
	if got := e.scheduleBlock(t.Context(), sess); got != "busy" {
		t.Fatalf("claimed message: got %q, want busy", got)
	}
}

func TestScheduleBlockColdPersistedStatusesAndPriority(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()

	run := func(sess domain.Session, summary domain.SessionSummary, pending bool) string {
		st := &shellOwnerStubStore{
			cards: map[string][]domain.SessionSummary{sess.ID: {summary}},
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
