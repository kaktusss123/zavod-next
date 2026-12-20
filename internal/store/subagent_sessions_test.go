package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSubagentSessionsShellVisibilityAndArchiveGuard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)

	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	parent, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "parent-1",
		Title:     "Parent Session",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}
	if parent.Session.Kind != domain.SessionKindUser {
		t.Fatalf("parent kind = %q, want %q", parent.Session.Kind, domain.SessionKindUser)
	}

	child, err := st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:       "sub-1",
		Title:           "Codex Subagent",
		TitleManual:     true,
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    meta.NodeID,
		ParentSessionID: parent.Session.ID,
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession subagent: %v", err)
	}
	if child.Session.Kind != domain.SessionKindSubagent ||
		child.Session.ParentNodeID != meta.NodeID ||
		child.Session.ParentSessionID != parent.Session.ID ||
		child.Session.SubagentDepth != 1 {
		t.Fatalf("unexpected subagent session fields: %+v", child.Session)
	}

	// Shell snapshot must hide subagents.
	snap, err := st.ListShellSnapshot(ctx)
	if err != nil {
		t.Fatalf("ListShellSnapshot: %v", err)
	}
	if len(snap.Items) != 1 || snap.Items[0].ID != parent.Session.ID {
		t.Fatalf("ListShellSnapshot items = %+v, want only parent", snap.Items)
	}

	// GetShellSession MUST remain unfiltered so idle cleanup and publishShellUpsert never see ErrNotFound.
	subSummary, err := st.GetShellSession(ctx, meta.NodeID, child.Session.ID)
	if err != nil {
		t.Fatalf("GetShellSession(subagent): %v", err)
	}
	if subSummary.Kind != domain.SessionKindSubagent || subSummary.ParentSessionID != parent.Session.ID {
		t.Fatalf("GetShellSession(subagent) = %+v, want kind=subagent parent=%s", subSummary, parent.Session.ID)
	}

	// ListSessions hides subagents by default, includes them with IncludeSubagents, and filters by ParentSessionID.
	defaultList, err := st.ListSessions(ctx, domain.SessionListFilter{})
	if err != nil {
		t.Fatalf("ListSessions default: %v", err)
	}
	if len(defaultList) != 1 || defaultList[0].ID != parent.Session.ID {
		t.Fatalf("ListSessions default = %+v, want only parent", defaultList)
	}

	allList, err := st.ListSessions(ctx, domain.SessionListFilter{IncludeSubagents: true})
	if err != nil {
		t.Fatalf("ListSessions includeSubagents: %v", err)
	}
	if len(allList) != 2 {
		t.Fatalf("ListSessions includeSubagents len = %d, want 2", len(allList))
	}

	byParent, err := st.ListSessions(ctx, domain.SessionListFilter{ParentSessionID: parent.Session.ID})
	if err != nil {
		t.Fatalf("ListSessions parentSessionId: %v", err)
	}
	if len(byParent) != 1 || byParent[0].ID != child.Session.ID || byParent[0].Kind != domain.SessionKindSubagent {
		t.Fatalf("ListSessions parentSessionId = %+v, want only sub-1", byParent)
	}

	// Archiving/unarchiving a subagent must fail with ErrBadRequest.
	archiveTrue := true
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: child.Session.ID,
		Archived:  &archiveTrue,
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("PatchSession archive subagent err = %v, want ErrBadRequest", err)
	}

	// Deleting a subagent reports its Kind on DeleteResult.
	delRes, err := st.DeleteSession(ctx, child.Session.ID)
	if err != nil {
		t.Fatalf("DeleteSession subagent: %v", err)
	}
	if !delRes.Deleted || delRes.Kind != domain.SessionKindSubagent {
		t.Fatalf("DeleteSession result = %+v, want Deleted=true Kind=subagent", delRes)
	}
}

func TestSubagentAndWakeExcludedFromFTSAndAutoRename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	_, err = st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "parent-fts",
		Title:     "Parent Visible",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}
	_, err = st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID:       "sub-fts",
		Title:           "UniqueSubagentNeedleTitle",
		Kind:            domain.SessionKindSubagent,
		ParentNodeID:    meta.NodeID,
		ParentSessionID: "parent-fts",
		SubagentDepth:   1,
		Harness:         "codex",
	})
	if err != nil {
		t.Fatalf("CreateSession subagent: %v", err)
	}

	// Subagent title update + messages (both non-delta and delta+turn-done) must stay out of FTS5.
	newTitle := "RenamedSubagentNeedleTitle"
	if _, _, err := st.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sub-fts",
		Title:     &newTitle,
	}); err != nil {
		t.Fatalf("PatchSession subagent title: %v", err)
	}
	subMsgRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "SubagentSecretBodyNeedle",
	})
	subDeltaRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind:  domain.StreamEventKindMessage,
		Role:  "assistant",
		Text:  "SubagentDeltaBodyNeedle",
		Delta: true,
	})
	subTurnDoneRaw, _ := json.Marshal(domain.TurnEventPayload{
		Kind:   domain.StreamEventKindTurn,
		Status: domain.TurnStatusCompleted,
	})
	if _, err := st.AppendEvents(ctx, "sub-fts", []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: subMsgRaw},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindMessage, PayloadJSON: subDeltaRaw},
		{StreamID: "root", TurnID: "t2", Kind: domain.StreamEventKindTurn, PayloadJSON: subTurnDoneRaw},
	}); err != nil {
		t.Fatalf("AppendEvents subagent: %v", err)
	}

	// Parent receives a regular user message and a subagent_wake message.
	parentUserRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "user",
		Text: "ParentRealUserNeedle",
	})
	parentWakeRaw, _ := json.Marshal(domain.MessageEventPayload{
		Kind:   domain.StreamEventKindMessage,
		Role:   "user",
		Origin: domain.MessageOriginSubagentWake,
		Text:   "ParentSubagentWakeNeedle",
	})
	if _, err := st.AppendEvents(ctx, "parent-fts", []domain.NewStreamEvent{
		{StreamID: "root", TurnID: "pt1", Kind: domain.StreamEventKindMessage, PayloadJSON: parentUserRaw},
		{StreamID: "root", TurnID: "pt2", Kind: domain.StreamEventKindMessage, PayloadJSON: parentWakeRaw},
	}); err != nil {
		t.Fatalf("AppendEvents parent: %v", err)
	}

	for _, needle := range []string{
		"UniqueSubagentNeedleTitle",
		"RenamedSubagentNeedleTitle",
		"SubagentSecretBodyNeedle",
		"SubagentDeltaBodyNeedle",
		"ParentSubagentWakeNeedle",
	} {
		res, err := st.SearchSessions(ctx, meta.NodeID, needle, 10, true)
		if err != nil {
			t.Fatalf("SearchSessions(%q): %v", needle, err)
		}
		if len(res.Hits) != 0 {
			t.Fatalf("SearchSessions(%q) returned unexpected hits: %+v", needle, res.Hits)
		}
	}

	// Positive control: real parent message IS indexed and searchable.
	res, err := st.SearchSessions(ctx, meta.NodeID, "ParentRealUserNeedle", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions positive control: %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].SessionID != "parent-fts" {
		t.Fatalf("SearchSessions positive control = %+v, want parent-fts", res.Hits)
	}

	// Auto-rename dialogue reader must skip subagent_wake.
	dialogue, err := st.ReadSessionDialogue(ctx, "parent-fts")
	if err != nil {
		t.Fatalf("ReadSessionDialogue: %v", err)
	}
	if len(dialogue) != 1 || dialogue[0].Text != "ParentRealUserNeedle" {
		t.Fatalf("ReadSessionDialogue = %+v, want only ParentRealUserNeedle", dialogue)
	}
}

func TestExternalStreamHistoryCoalesceWakeAndDirectIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	_, err = st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "parent-wake",
		Title:     "Parent Wake",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Upsert an external subagent stream with target metadata and pending dialog flag.
	ev, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:child-1",
		SessionID:        "parent-wake",
		ParentStreamID:   "parent-wake:root",
		ParentToolCallID: "tc-1",
		Role:             domain.StreamRoleSubagent,
		Title:            "Codex worker",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		TargetNodeID:     "peer-remote-1",
		TargetSessionID:  "child-1",
		HasPendingDialog: true,
	})
	if err != nil || ev == nil {
		t.Fatalf("UpsertStream external = %v, %v; want event", ev, err)
	}
	// Identical upsert must be a no-op (no duplicate lifecycle event).
	dupEv, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:child-1",
		SessionID:        "parent-wake",
		ParentStreamID:   "parent-wake:root",
		ParentToolCallID: "tc-1",
		Role:             domain.StreamRoleSubagent,
		Title:            "Codex worker",
		Harness:          "codex",
		Status:           domain.StreamStatusRunning,
		TargetNodeID:     "peer-remote-1",
		TargetSessionID:  "child-1",
		HasPendingDialog: true,
	})
	if err != nil || dupEv != nil {
		t.Fatalf("identical UpsertStream = %v, %v; want nil event", dupEv, err)
	}

	// Also create a second local external stream to verify InterruptRunningSubagents preserves remote-peer streams.
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "ext:child-local",
		SessionID:        "parent-wake",
		ParentStreamID:   "parent-wake:root",
		ParentToolCallID: "tc-2",
		Role:             domain.StreamRoleSubagent,
		Title:            "Local worker",
		Harness:          "pi",
		Status:           domain.StreamStatusRunning,
		TargetNodeID:     meta.NodeID,
		TargetSessionID:  "child-local",
		HasPendingDialog: true,
	}); err != nil {
		t.Fatalf("UpsertStream local external: %v", err)
	}

	// Pause queue first to verify CoalesceSubagentWake respects queue_paused and does NOT unpause.
	if _, err := st.SetQueuePaused(ctx, "parent-wake", true); err != nil {
		t.Fatalf("SetQueuePaused: %v", err)
	}

	// 1) Coalesce first wake.
	w1, err := st.CoalesceSubagentWake(ctx, domain.CoalesceSubagentWakeCmd{
		ParentSessionID: "parent-wake",
		StreamID:        "ext:child-1",
		WakeToken:       "turn-a",
		SteerTurnID:     "active-but-paused",
		Text:            "First subagent finished",
	})
	if err != nil {
		t.Fatalf("CoalesceSubagentWake 1: %v", err)
	}
	if w1.Steer != nil || w1.AlreadyDelivered || w1.Coalesced || !w1.QueuePaused || w1.Message.State != domain.QueuedMessageStatePaused || w1.Message.Origin != domain.MessageOriginSubagentWake || w1.Event == nil {
		t.Fatalf("unexpected first wake result: %+v", w1)
	}

	// 2) Duplicate wake with same (streamID, wakeToken) must be idempotent no-op.
	w1Dup, err := st.CoalesceSubagentWake(ctx, domain.CoalesceSubagentWakeCmd{
		ParentSessionID: "parent-wake",
		StreamID:        "ext:child-1",
		WakeToken:       "turn-a",
		Text:            "First subagent finished",
	})
	if err != nil {
		t.Fatalf("CoalesceSubagentWake dup: %v", err)
	}
	if !w1Dup.AlreadyDelivered || w1Dup.Event != nil {
		t.Fatalf("expected AlreadyDelivered=true and nil event, got %+v", w1Dup)
	}

	// 3) Second wake from another subagent coalesces into the same queued row.
	w2, err := st.CoalesceSubagentWake(ctx, domain.CoalesceSubagentWakeCmd{
		ParentSessionID: "parent-wake",
		StreamID:        "ext:child-local",
		WakeToken:       "turn-b",
		Text:            "Second subagent finished",
	})
	if err != nil {
		t.Fatalf("CoalesceSubagentWake 2: %v", err)
	}
	if !w2.Coalesced || w2.Message.ID != w1.Message.ID || w2.Message.Version != 2 ||
		!strings.Contains(w2.Message.Text, "First subagent finished\n\n---\n\nSecond subagent finished") {
		t.Fatalf("unexpected coalesced wake result: %+v", w2)
	}

	// Verify ReadSessionHistory streams external stream fields AND queued_messages.origin.
	var (
		histStreams []domain.Stream
		histQueue   []domain.QueuedMessage
	)
	if err := st.ReadSessionHistory(ctx, "parent-wake", "", 0, domain.SessionHistoryOpts{}, func(page domain.SessionHistoryPage) error {
		histStreams = append(histStreams, page.Streams...)
		histQueue = append(histQueue, page.Queue...)
		return nil
	}); err != nil {
		t.Fatalf("ReadSessionHistory: %v", err)
	}
	foundRemote := false
	for _, hs := range histStreams {
		if hs.ID == "ext:child-1" {
			foundRemote = true
			if hs.TargetNodeID != "peer-remote-1" || hs.TargetSessionID != "child-1" || !hs.HasPendingDialog || hs.WakeDeliveredTurnID != "turn-a" {
				t.Fatalf("ReadSessionHistory stream fields lost: %+v", hs)
			}
		}
	}
	if !foundRemote {
		t.Fatalf("ext:child-1 missing from ReadSessionHistory streams: %+v", histStreams)
	}
	if len(histQueue) != 1 || histQueue[0].Origin != domain.MessageOriginSubagentWake {
		t.Fatalf("ReadSessionHistory queue = %+v, want 1 item with origin=subagent_wake", histQueue)
	}

	// Unpause queue and verify ClaimNextQueuedForDispatch preserves Origin on MessageEventPayload.
	if _, err := st.SetQueuePaused(ctx, "parent-wake", false); err != nil {
		t.Fatalf("unpause queue: %v", err)
	}
	lease, err := st.ClaimNextQueuedForDispatch(ctx, "parent-wake")
	if err != nil || lease == nil || lease.MessageEvent == nil {
		t.Fatalf("ClaimNextQueuedForDispatch = %+v, %v", lease, err)
	}
	var claimedPayload domain.MessageEventPayload
	if err := json.Unmarshal(lease.MessageEvent.PayloadJSON, &claimedPayload); err != nil {
		t.Fatalf("unmarshal claimed message payload: %v", err)
	}
	if claimedPayload.Origin != domain.MessageOriginSubagentWake {
		t.Fatalf("claimed message origin = %q, want %q", claimedPayload.Origin, domain.MessageOriginSubagentWake)
	}
	if _, err := st.FinishDelivery(ctx, lease.AttemptID, domain.DeliveryStateDelivered, ""); err != nil {
		t.Fatalf("FinishDelivery: %v", err)
	}

	// BeginDirectInput: atomic wake idempotency + must NOT clear queue_paused when Origin == subagent_wake.
	if _, err := st.SetQueuePaused(ctx, "parent-wake", true); err != nil {
		t.Fatalf("re-pause queue: %v", err)
	}
	direct1, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID:    "parent-wake",
		StreamID:     rootStreamID("parent-wake"),
		TurnID:       "direct-turn-1",
		Mode:         domain.InputModeSend,
		Text:         "Direct wake",
		Origin:       domain.MessageOriginSubagentWake,
		WakeStreamID: "ext:child-1",
		WakeToken:    "turn-direct-1",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput direct wake 1: %v", err)
	}
	if direct1.WakeAlreadyDelivered || direct1.Event == nil || direct1.QueueEvent != nil {
		t.Fatalf("direct wake 1 should succeed without clearing queue_paused: %+v", direct1)
	}
	sessAfterDirect, err := st.GetSession(ctx, "parent-wake")
	if err != nil {
		t.Fatalf("GetSession after direct wake: %v", err)
	}
	if !sessAfterDirect.QueuePaused {
		t.Fatalf("BeginDirectInput with subagent_wake unexpectedly cleared queue_paused")
	}

	// Duplicate direct wake with same token must return WakeAlreadyDelivered=true without creating a second turn.
	directDup, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		SessionID:    "parent-wake",
		StreamID:     rootStreamID("parent-wake"),
		TurnID:       "direct-turn-dup",
		Mode:         domain.InputModeSend,
		Text:         "Direct wake",
		Origin:       domain.MessageOriginSubagentWake,
		WakeStreamID: "ext:child-1",
		WakeToken:    "turn-direct-1",
	})
	if err != nil {
		t.Fatalf("BeginDirectInput direct wake dup: %v", err)
	}
	if !directDup.WakeAlreadyDelivered || directDup.Event != nil {
		t.Fatalf("expected WakeAlreadyDelivered=true with nil event, got %+v", directDup)
	}

	// Crash recovery (MarkInflightUncertain) must interrupt local external streams and clear has_pending_dialog,
	// while preserving remote-peer external streams for coordinator reconciliation.
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatalf("MarkInflightUncertain: %v", err)
	}
	localAfter, err := st.GetSessionStream(ctx, "parent-wake", "ext:child-local")
	if err != nil {
		t.Fatalf("GetSessionStream local: %v", err)
	}
	if localAfter.Status != domain.StreamStatusInterrupted || localAfter.HasPendingDialog {
		t.Fatalf("local external stream after recovery = %+v, want interrupted + hasPendingDialog=false", localAfter)
	}
	remoteAfter, err := st.GetSessionStream(ctx, "parent-wake", "ext:child-1")
	if err != nil {
		t.Fatalf("GetSessionStream remote: %v", err)
	}
	if remoteAfter.Status != domain.StreamStatusRunning {
		t.Fatalf("remote external stream after recovery = %+v, want still running", remoteAfter)
	}

	runningExt, err := st.ListRunningExternalSubagentStreams(ctx)
	if err != nil {
		t.Fatalf("ListRunningExternalSubagentStreams: %v", err)
	}
	if len(runningExt) != 1 || runningExt[0].ID != "ext:child-1" {
		t.Fatalf("ListRunningExternalSubagentStreams = %+v, want only ext:child-1", runningExt)
	}

	byTarget, err := st.ListExternalStreamsByParentTarget(ctx, "parent-wake", "peer-remote-1", "child-1")
	if err != nil {
		t.Fatalf("ListExternalStreamsByParentTarget: %v", err)
	}
	if len(byTarget) != 1 || byTarget[0].ID != "ext:child-1" {
		t.Fatalf("ListExternalStreamsByParentTarget = %+v, want ext:child-1", byTarget)
	}

	// InterruptSessionRunningSubagents interrupts in-process driver subagents only
	// and preserves external subagent streams (which survive restart/handoff and
	// are stopped via SubagentCoordinator on parent stop/delete).
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:               "inproc-sub-1",
		SessionID:        "parent-wake",
		ParentStreamID:   "parent-wake:root",
		Role:             domain.StreamRoleSubagent,
		Title:            "In-process subagent",
		Harness:          "agy",
		Status:           domain.StreamStatusRunning,
		HasPendingDialog: true,
	}); err != nil {
		t.Fatalf("UpsertStream in-process subagent: %v", err)
	}
	if _, err := st.InterruptSessionRunningSubagents(ctx, "parent-wake"); err != nil {
		t.Fatalf("InterruptSessionRunningSubagents: %v", err)
	}
	inprocAfter, err := st.GetSessionStream(ctx, "parent-wake", "inproc-sub-1")
	if err != nil {
		t.Fatalf("GetSessionStream in-process after interrupt: %v", err)
	}
	if inprocAfter.Status != domain.StreamStatusInterrupted || inprocAfter.HasPendingDialog || inprocAfter.FinishedAt == nil || inprocAfter.FinishedAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("in-process stream after InterruptSessionRunningSubagents = %+v, want interrupted + hasPendingDialog=false", inprocAfter)
	}
	remotePreserved, err := st.GetSessionStream(ctx, "parent-wake", "ext:child-1")
	if err != nil {
		t.Fatalf("GetSessionStream remote after interrupt: %v", err)
	}
	if remotePreserved.Status != domain.StreamStatusRunning || !remotePreserved.HasPendingDialog || remotePreserved.FinishedAt != nil {
		t.Fatalf("external stream after InterruptSessionRunningSubagents = %+v, want still running + hasPendingDialog=true", remotePreserved)
	}
}

func TestPromoteQueuedSubagentWakePreservesOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTestStore(t)
	meta, err := st.NodeMeta(ctx)
	if err != nil {
		t.Fatalf("NodeMeta: %v", err)
	}

	_, err = st.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "parent-promote-wake",
		Title:     "Parent Promote",
		Harness:   "agy",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID:              "ext:child-promote",
		SessionID:       "parent-promote-wake",
		ParentStreamID:  "parent-promote-wake:root",
		Role:            domain.StreamRoleSubagent,
		Title:           "Worker",
		Harness:         "codex",
		Status:          domain.StreamStatusRunning,
		TargetNodeID:    meta.NodeID,
		TargetSessionID: "child-promote",
	}); err != nil {
		t.Fatalf("UpsertStream: %v", err)
	}

	wakeRes, err := st.CoalesceSubagentWake(ctx, domain.CoalesceSubagentWakeCmd{
		ParentSessionID: "parent-promote-wake",
		StreamID:        "ext:child-promote",
		WakeToken:       "child-turn-promote-1",
		Text:            "[Subagent completed] PromotedSubagentWakeNeedle",
	})
	if err != nil {
		t.Fatalf("CoalesceSubagentWake: %v", err)
	}
	if wakeRes.Message.Origin != domain.MessageOriginSubagentWake {
		t.Fatalf("queued wake origin = %q, want %q", wakeRes.Message.Origin, domain.MessageOriginSubagentWake)
	}

	lease, err := st.BeginDirectInput(ctx, domain.BeginDirectInputReq{
		CommandID: "cmd-promote-wake",
		SessionID: "parent-promote-wake",
		StreamID:  rootStreamID("parent-promote-wake"),
		TurnID:    "turn-promoted-wake",
		Mode:      domain.InputModeSteer,
		Origin:    "",
		QueuedMessage: &domain.SteerQueuedMessageRef{
			ID:      wakeRes.Message.ID,
			Version: wakeRes.Message.Version,
		},
	})
	if err != nil {
		t.Fatalf("BeginDirectInput promote queued wake: %v", err)
	}
	if lease.Event == nil {
		t.Fatal("expected emitted message event on promoted wake")
	}

	var payload domain.MessageEventPayload
	if err := json.Unmarshal(lease.Event.PayloadJSON, &payload); err != nil {
		t.Fatalf("unmarshal promoted message payload: %v", err)
	}
	if payload.Origin != domain.MessageOriginSubagentWake {
		t.Fatalf("promoted message origin = %q, want %q", payload.Origin, domain.MessageOriginSubagentWake)
	}
	if !strings.Contains(payload.Text, "PromotedSubagentWakeNeedle") {
		t.Fatalf("promoted message text = %q, want PromotedSubagentWakeNeedle", payload.Text)
	}

	searchRes, err := st.SearchSessions(ctx, meta.NodeID, "PromotedSubagentWakeNeedle", 10, true)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(searchRes.Hits) != 0 {
		t.Fatalf("promoted subagent_wake leaked into FTS5 search: %+v", searchRes.Hits)
	}

	dialogue, err := st.ReadSessionDialogue(ctx, "parent-promote-wake")
	if err != nil {
		t.Fatalf("ReadSessionDialogue: %v", err)
	}
	if len(dialogue) != 0 {
		t.Fatalf("promoted subagent_wake leaked into ReadSessionDialogue: %+v", dialogue)
	}
}

func TestSubagentSteerRecoveryPreservesWakeAndNeverRequeuesUncertain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTestStore(t)
	if _, err := st.CreateSession(ctx, domain.CreateSessionCmd{SessionID: "parent", Title: "Parent", Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertStream(ctx, domain.Stream{
		ID: "ext:child", SessionID: "parent", ParentStreamID: "parent:root",
		Role: domain.StreamRoleSubagent, Title: "Child", Status: domain.StreamStatusRunning,
		TargetNodeID: "peer", TargetSessionID: "child",
	}); err != nil {
		t.Fatal(err)
	}
	cmd := domain.CoalesceSubagentWakeCmd{
		ParentSessionID: "parent", StreamID: "ext:child", WakeToken: "child-turn",
		Text: "child result", SteerTurnID: "active-turn",
	}
	res, err := st.CoalesceSubagentWake(ctx, cmd)
	if err != nil || res.Steer == nil || res.Steer.MessageEvent == nil {
		t.Fatalf("reserve steer: %+v, %v", res, err)
	}
	lease := res.Steer
	var p domain.MessageEventPayload
	if err := json.Unmarshal(lease.MessageEvent.PayloadJSON, &p); err != nil {
		t.Fatal(err)
	}
	if lease.MessageEvent.TurnID != cmd.SteerTurnID || p.Origin != domain.MessageOriginSubagentWake ||
		p.InputMode != domain.InputModeSteer || p.DeliveryAttemptID != lease.AttemptID ||
		p.QueueMessageID != lease.Message.ID || p.Text != cmd.Text {
		t.Fatalf("incorrect steer event: %+v", p)
	}
	if _, err := st.MarkInflightUncertain(ctx); err != nil {
		t.Fatal(err)
	}
	msg, err := st.GetQueuedMessage(ctx, "parent", lease.Message.ID)
	if err != nil || msg.State != domain.QueuedMessageStateUncertain {
		t.Fatalf("recovered wake: %+v, %v", msg, err)
	}
	dup, err := st.CoalesceSubagentWake(ctx, cmd)
	if err != nil || !dup.AlreadyDelivered || dup.Steer != nil {
		t.Fatalf("replayed wake: %+v, %v", dup, err)
	}
	if dispatch, err := st.ClaimNextQueuedForDispatch(ctx, "parent"); err != nil || dispatch != nil {
		t.Fatalf("uncertain wake dispatched: %+v, %v", dispatch, err)
	}
}
