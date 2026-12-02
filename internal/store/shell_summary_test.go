package store

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestGetShellSessionMatchesSnapshot(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t, WithNodeID("summary-node"))
	for _, id := range []string{"target", "other", "deleted"} {
		if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Harness: "codex", Title: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"target", "other"} {
		if _, _, _, err := st.EnqueueMessage(ctx, domain.EnqueueCmd{SessionID: id, Text: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenDialog(ctx, domain.Dialog{RequestID: id, SessionID: id, Kind: "confirm"}); err != nil {
			t.Fatal(err)
		}
	}
	attempt, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		AttemptID: "uncertain", SessionID: "target", TurnID: "turn", Mode: domain.InputModeSend, Text: "input",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishDelivery(ctx, attempt.Attempt.AttemptID, domain.DeliveryStateUncertain, "write_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	archived := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{SessionID: "target", Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetQueuePaused(ctx, "target", true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writer.ExecContext(ctx, "UPDATE sessions SET deleted_at = updated_at WHERE id = 'deleted'"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 2 {
		t.Fatalf("snapshot items = %+v", snapshot.Items)
	}
	for _, want := range snapshot.Items {
		got, err := st.GetShellSession(ctx, snapshot.NodeID, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("summary %q = %+v, %v; want %+v", want.ID, got, err, want)
		}
		if want.ID == "target" && (got.PendingDialogsCount != 1 || got.QueuedCount != 1 || !got.HasUncertain ||
			!got.QueuePaused || got.ArchivedAt == nil || got.NodeID != "summary-node") {
			t.Fatalf("target summary lost populated fields: %+v", got)
		}
	}
	for _, id := range []string{"deleted", "missing"} {
		if _, err := st.GetShellSession(ctx, snapshot.NodeID, id); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("summary for %q: %v, want not found", id, err)
		}
	}
}
