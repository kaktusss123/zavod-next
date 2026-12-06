package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

func TestLookupCreateReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	for _, bad := range []string{"", "   ", "\t"} {
		if _, err := st.LookupCreateReceipt(ctx, bad); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("LookupCreateReceipt(%q) err = %v, want ErrBadRequest", bad, err)
		}
	}
	if _, err := st.LookupCreateReceipt(ctx, "missing-cmd"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(missing) err = %v, want ErrNotFound", err)
	}

	created, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-1",
		BodyHash:  "hash-create-1",
		SessionID: "sess-create-1",
		Title:     "First",
		Harness:   "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	gotID, err := st.LookupCreateReceipt(ctx, "cmd-create-1")
	if err != nil {
		t.Fatalf("LookupCreateReceipt: %v", err)
	}
	if gotID != created.Session.ID {
		t.Fatalf("LookupCreateReceipt = %q, want %q", gotID, created.Session.ID)
	}

	// Input receipt under another command ID must not be returned by create lookup.
	if _, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-input-only",
		BodyHash:  "hash-input-only",
		SessionID: created.Session.ID,
		TurnID:    "turn-1",
		AttemptID: "att-1",
		Mode:      domain.InputModeSend,
		Text:      "hello",
	}); err != nil {
		t.Fatalf("BeginDirectInput: %v", err)
	}
	if _, err := st.LookupCreateReceipt(ctx, "cmd-input-only"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(input cmd) err = %v, want ErrNotFound", err)
	}

	// Existing body_hash check on create replay remains strict.
	if _, err := st.LookupCreateReplay(ctx, "cmd-create-1", "wrong-hash"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LookupCreateReplay(wrong hash) err = %v, want ErrConflict", err)
	}

	// Deleting the session hides the receipt from lookup AND keeps the command key reserved.
	if _, err := st.DeleteSession(ctx, created.Session.ID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.LookupCreateReceipt(ctx, "cmd-create-1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupCreateReceipt(deleted) err = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-1",
		BodyHash:  "hash-create-1",
		Title:     "Retry after delete",
		Harness:   "codex",
	}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("CreateSession(deleted key same hash) err = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "cmd-create-1",
		BodyHash:  "different-hash",
		Title:     "Reuse deleted key",
		Harness:   "codex",
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("CreateSession(deleted key different hash) err = %v, want ErrConflict", err)
	}
}

func TestLookupInputReceiptStatesScopeAndLegacyOp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	for _, tc := range []struct {
		sid string
		cid string
	}{
		{"", "cmd"},
		{"sess", ""},
		{"  ", "cmd"},
		{"sess", "  "},
	} {
		if _, err := st.LookupInputReceipt(ctx, tc.sid, tc.cid); !errors.Is(err, domain.ErrBadRequest) {
			t.Fatalf("LookupInputReceipt(%q, %q) err = %v, want ErrBadRequest", tc.sid, tc.cid, err)
		}
	}

	for _, sid := range []string{"sess-a", "sess-b"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
			SessionID: sid,
			Title:     sid,
			Harness:   "codex",
		}); err != nil {
			t.Fatalf("CreateSession(%s): %v", sid, err)
		}
	}

	if _, err := st.LookupInputReceipt(ctx, "sess-a", "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(missing) err = %v, want ErrNotFound", err)
	}

	// 1. Dispatching -> Delivered transition is reflected live.
	lease1, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-delivered",
		BodyHash:  "hash-1",
		SessionID: "sess-a",
		TurnID:    "turn-1",
		AttemptID: "att-1",
		Mode:      domain.InputModeSend,
		Text:      "first",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(1): %v", err)
	}
	got, err := st.LookupInputReceipt(ctx, "sess-a", "cmd-delivered")
	if err != nil {
		t.Fatalf("LookupInputReceipt(dispatching): %v", err)
	}
	if got.SessionID != "sess-a" || got.DeliveryAttemptID != lease1.Attempt.AttemptID || got.DeliveryState != domain.DeliveryStateDispatching {
		t.Fatalf("got dispatching receipt %+v", got)
	}

	if _, err := st.FinishDelivery(ctx, lease1.Attempt.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatalf("FinishDelivery(delivered): %v", err)
	}
	got, err = st.LookupInputReceipt(ctx, "sess-a", "cmd-delivered")
	if err != nil {
		t.Fatalf("LookupInputReceipt(delivered): %v", err)
	}
	if got.SessionID != "sess-a" || got.DeliveryAttemptID != lease1.Attempt.AttemptID || got.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("got delivered receipt %+v", got)
	}

	// 2. Foreign session scope must not see sess-a's receipt.
	if _, err := st.LookupInputReceipt(ctx, "sess-b", "cmd-delivered"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(foreign session) err = %v, want ErrNotFound", err)
	}

	// 3. NotSent state.
	lease2, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-not-sent",
		BodyHash:  "hash-2",
		SessionID: "sess-a",
		TurnID:    "turn-2",
		AttemptID: "att-2",
		Mode:      domain.InputModeSend,
		Text:      "second",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(2): %v", err)
	}
	if _, err := st.FinishDelivery(ctx, lease2.Attempt.AttemptID, domain.DeliveryStateNotSent, "guard_rejected"); err != nil {
		t.Fatalf("FinishDelivery(not_sent): %v", err)
	}
	got, err = st.LookupInputReceipt(ctx, "sess-a", "cmd-not-sent")
	if err != nil {
		t.Fatalf("LookupInputReceipt(not_sent): %v", err)
	}
	if got.DeliveryAttemptID != lease2.Attempt.AttemptID || got.DeliveryState != domain.DeliveryStateNotSent {
		t.Fatalf("got not_sent receipt %+v", got)
	}

	// 4. Uncertain state after crash recovery.
	lease3, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-uncertain",
		BodyHash:  "hash-3",
		SessionID: "sess-a",
		TurnID:    "turn-3",
		AttemptID: "att-3",
		Mode:      domain.InputModeSend,
		Text:      "third",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput(3): %v", err)
	}
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}
	got, err = st.LookupInputReceipt(ctx, "sess-a", "cmd-uncertain")
	if err != nil {
		t.Fatalf("LookupInputReceipt(uncertain): %v", err)
	}
	if got.DeliveryAttemptID != lease3.Attempt.AttemptID || got.DeliveryState != domain.DeliveryStateUncertain {
		t.Fatalf("got uncertain receipt %+v", got)
	}

	// 5. Legacy "direct_input" operation name is recognized.
	if err := st.withWriterTx(ctx, func(q *db.Queries) error {
		nowStr := formatTime(st.now())
		if err := q.InsertDeliveryAttempt(ctx, db.InsertDeliveryAttemptParams{
			AttemptID:     "att-legacy",
			SessionID:     "sess-b",
			SourceKind:    string(domain.DeliverySourceInput),
			SourceID:      "cmd-legacy",
			SourceVersion: 1,
			State:         string(domain.DeliveryStateDelivered),
			ErrorCode:     "",
			CreatedAt:     nowStr,
		}); err != nil {
			return err
		}
		raw, _ := json.Marshal(domain.DeliveryAttempt{AttemptID: "att-legacy"})
		return q.InsertCommandReceipt(ctx, db.InsertCommandReceiptParams{
			CommandID:  "cmd-legacy",
			SessionID:  "sess-b",
			Operation:  "direct_input",
			TargetID:   "sess-b",
			BodyHash:   "hash-legacy",
			ResultJson: string(raw),
			CreatedAt:  nowStr,
		})
	}); err != nil {
		t.Fatalf("insert legacy direct_input receipt: %v", err)
	}
	got, err = st.LookupInputReceipt(ctx, "sess-b", "cmd-legacy")
	if err != nil {
		t.Fatalf("LookupInputReceipt(legacy): %v", err)
	}
	if got.SessionID != "sess-b" || got.DeliveryAttemptID != "att-legacy" || got.DeliveryState != domain.DeliveryStateDelivered {
		t.Fatalf("got legacy receipt %+v", got)
	}

	// 6. Queued input receipts are excluded from direct input lookup.
	if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "cmd-queued",
		BodyHash:  "hash-queued",
		SessionID: "sess-a",
		MessageID: "qmsg-1",
		Text:      "queued",
	}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	if _, err := st.LookupInputReceipt(ctx, "sess-a", "cmd-queued"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(queued) err = %v, want ErrNotFound", err)
	}

	// 7. Existing body_hash verification on LookupInputReplay remains intact.
	if _, err := st.LookupInputReplay(ctx, domain.SubmitInputCmd{
		CommandID: "cmd-delivered",
		SessionID: "sess-a",
		Mode:      domain.InputModeSend,
	}, "wrong-hash"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("LookupInputReplay(wrong hash) err = %v, want ErrConflict", err)
	}

	// 8. Deleted session returns ErrNotFound.
	if _, err := st.DeleteSession(ctx, "sess-a"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := st.LookupInputReceipt(ctx, "sess-a", "cmd-delivered"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("LookupInputReceipt(deleted session) err = %v, want ErrNotFound", err)
	}
}

func TestListProjectPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	empty, err := st.ListProjectPaths(ctx)
	if err != nil {
		t.Fatalf("ListProjectPaths(empty): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("ListProjectPaths(empty) = %v, want empty", empty)
	}

	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-1",
		Title:     "S1",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "zeta", CanonicalPath: "/repos/zeta", Kind: domain.ProjectKindRepo},
			{Name: "alpha", CanonicalPath: "/repos/alpha", Kind: domain.ProjectKindRepo},
		},
	}); err != nil {
		t.Fatalf("CreateSession(1): %v", err)
	}
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-2",
		Title:     "S2",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "alpha-dup", CanonicalPath: "/repos/alpha", Kind: domain.ProjectKindRepo},
			{Name: "mid", CanonicalPath: "/repos/mid", Kind: domain.ProjectKindDir},
		},
	}); err != nil {
		t.Fatalf("CreateSession(2): %v", err)
	}

	// Archived session projects remain known paths on the node.
	archived := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-2",
		Archived:  &archived,
	}); err != nil {
		t.Fatalf("PatchSession(archive): %v", err)
	}

	paths, err := st.ListProjectPaths(ctx)
	if err != nil {
		t.Fatalf("ListProjectPaths: %v", err)
	}
	want := []string{"/repos/alpha", "/repos/mid", "/repos/zeta"}
	if !slices.Equal(paths, want) {
		t.Fatalf("ListProjectPaths = %v, want %v", paths, want)
	}

	// Deleting sess-1 removes its unique path /repos/zeta while keeping shared /repos/alpha.
	if _, err := st.DeleteSession(ctx, "sess-1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	paths, err = st.ListProjectPaths(ctx)
	if err != nil {
		t.Fatalf("ListProjectPaths(after delete): %v", err)
	}
	wantAfter := []string{"/repos/alpha", "/repos/mid"}
	if !slices.Equal(paths, wantAfter) {
		t.Fatalf("ListProjectPaths(after delete) = %v, want %v", paths, wantAfter)
	}
}
