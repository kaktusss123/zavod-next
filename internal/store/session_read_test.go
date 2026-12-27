package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestListSessionsFilteringSearchAndBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "list-sessions.sqlite"), WithNodeID("node-local"), WithNodeEpoch("ep-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-alpha",
		Title:     "Alpha API work",
		Harness:   "codex",
		Projects: []domain.ProjectRef{
			{Name: "backend", CanonicalPath: "/repos/backend", Kind: domain.ProjectKindRepo},
			{Name: "shared-lib", CanonicalPath: "/repos/shared-lib", Kind: domain.ProjectKindRepo},
		},
		Task: &domain.SessionTask{Key: "ENG-101", Title: "Session listing"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.UpdateSessionRuntime(ctx, "sess-alpha", domain.SessionStatusRunning, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-beta",
		Title:     "Beta debugging",
		Harness:   "agy",
	}); err != nil {
		t.Fatal(err)
	}
	rawMsg, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage,
		Role: "assistant",
		Text: "Investigated UniqueFtsToken42 in the worker loop",
	})
	if _, err := s.AppendEvents(ctx, "sess-beta", []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindMessage, PayloadJSON: rawMsg,
	}}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-archived",
		Title:     "Archived legacy job",
		Harness:   "pi",
	}); err != nil {
		t.Fatal(err)
	}
	archived := true
	if _, _, err := s.PatchSession(ctx, domain.PatchSessionCmd{
		SessionID: "sess-archived",
		Archived:  &archived,
	}); err != nil {
		t.Fatal(err)
	}

	// Default listing excludes archived sessions and attaches project names.
	active, err := s.ListSessions(ctx, domain.SessionListFilter{})
	if err != nil {
		t.Fatalf("ListSessions default: %v", err)
	}
	if len(active) != 2 {
		t.Fatalf("default ListSessions count = %d, want 2 (%+v)", len(active), active)
	}
	var foundAlpha bool
	for _, item := range active {
		if item.ID == "sess-archived" {
			t.Fatalf("archived session leaked into default ListSessions")
		}
		if item.ID == "sess-alpha" {
			foundAlpha = true
			if len(item.ProjectNames) != 2 || item.ProjectNames[0] != "backend" || item.ProjectNames[1] != "shared-lib" {
				t.Fatalf("sess-alpha ProjectNames = %v, want [backend shared-lib]", item.ProjectNames)
			}
			if item.NodeID != "node-local" {
				t.Fatalf("sess-alpha NodeID = %q, want node-local", item.NodeID)
			}
		}
	}
	if !foundAlpha {
		t.Fatal("sess-alpha missing from ListSessions")
	}

	// IncludeArchived returns all 3 sessions.
	all, err := s.ListSessions(ctx, domain.SessionListFilter{IncludeArchived: true})
	if err != nil || len(all) != 3 {
		t.Fatalf("ListSessions(IncludeArchived) = %d (%v), want 3", len(all), err)
	}

	// Status filter narrows to running only.
	running, err := s.ListSessions(ctx, domain.SessionListFilter{Status: "running"})
	if err != nil || len(running) != 1 || running[0].ID != "sess-alpha" {
		t.Fatalf("ListSessions(status=running) = %+v (%v), want [sess-alpha]", running, err)
	}

	// Query matches FTS5 message body, project name, and task key.
	byBody, err := s.ListSessions(ctx, domain.SessionListFilter{Query: "UniqueFtsToken42"})
	if err != nil || len(byBody) != 1 || byBody[0].ID != "sess-beta" {
		t.Fatalf("ListSessions(query body) = %+v (%v), want [sess-beta]", byBody, err)
	}
	byProject, err := s.ListSessions(ctx, domain.SessionListFilter{Query: "shared-lib"})
	if err != nil || len(byProject) != 1 || byProject[0].ID != "sess-alpha" {
		t.Fatalf("ListSessions(query project) = %+v (%v), want [sess-alpha]", byProject, err)
	}
	byTask, err := s.ListSessions(ctx, domain.SessionListFilter{Query: "ENG-101"})
	if err != nil || len(byTask) != 1 || byTask[0].ID != "sess-alpha" {
		t.Fatalf("ListSessions(query task) = %+v (%v), want [sess-alpha]", byTask, err)
	}

	// Limit caps returned count.
	limited, err := s.ListSessions(ctx, domain.SessionListFilter{IncludeArchived: true, Limit: 1})
	if err != nil || len(limited) != 1 {
		t.Fatalf("ListSessions(limit=1) = %d (%v), want 1", len(limited), err)
	}

	// Invalid status and negative limit return ErrBadRequest.
	if _, err := s.ListSessions(ctx, domain.SessionListFilter{Status: "bogus"}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ListSessions(bad status) err = %v, want ErrBadRequest", err)
	}
	if _, err := s.ListSessions(ctx, domain.SessionListFilter{Limit: -1}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("ListSessions(negative limit) err = %v, want ErrBadRequest", err)
	}
}

func TestGetSessionDetailRedactsSecretDialogsAndRejectsDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "detail-secret.sqlite"), WithNodeID("node-1"), WithNodeEpoch("ep-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	const (
		sessionID      = "sess-detail"
		retroSentinel  = "RETROACTIVE_SECRET_DIALOG_9988"
		inlineSentinel = "INLINE_SECRET_DIALOG_7766"
		publicTitle    = "Approve git status"
		resolvedTitle  = "Already resolved"
	)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID,
		Title:     "Detail Secret Test",
		Harness:   "agy",
		Projects:  []domain.ProjectRef{{Name: "proj-a", CanonicalPath: "/repos/proj-a", Kind: domain.ProjectKindRepo}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.EnqueueMessage(ctx, domain.EnqueueCmd{
		CommandID: "q-1", BodyHash: "bh-1", SessionID: sessionID, MessageID: "msg-1", Text: "follow up",
	}); err != nil {
		t.Fatal(err)
	}

	permSchema := func(turnID, toolCallID string) json.RawMessage {
		raw, _, err := domain.BuildPermissionDialog(
			domain.PermissionMetadata{TurnID: turnID, ToolCallID: toolCallID, AnswerMode: domain.DialogAckModeWrittenToStdin},
			[]domain.PermissionDecisionOption{
				{Const: "approved", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindAllowOnce}},
				{Const: "cancel", Option: domain.PermissionOptionMetadata{Kind: domain.PermissionOptionKindCancel}},
			},
		)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	// Open a dialog before its tool call is marked secret, then retroactively record the secret mark.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-retro",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-secret"),
		PayloadJSON: json.RawMessage(`{"title":"Run ` + retroSentinel + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	safeRaw, _ := json.Marshal(domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-secret", Name: "tool", Status: domain.ToolCallStatusFailed,
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "root", TurnID: "t1", Kind: domain.StreamEventKindToolCall, PayloadJSON: safeRaw, SecretToolCallID: "tc-secret",
	}}); err != nil {
		t.Fatal(err)
	}

	// Open a directly secret-marked dialog, a normal pending dialog, and a cancelled dialog.
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-inline-secret",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{}`),
		PayloadJSON: json.RawMessage(`{"title":"` + inlineSentinel + `","isSecret":true}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-public",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  permSchema("t1", "tc-public"),
		PayloadJSON: json.RawMessage(`{"title":"` + publicTitle + `","availableDecisions":["approved","cancel"]}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenDialog(ctx, domain.Dialog{
		RequestID:   "dlg-cancelled",
		SessionID:   sessionID,
		Kind:        "confirm",
		SchemaJSON:  json.RawMessage(`{}`),
		PayloadJSON: json.RawMessage(`{"title":"` + resolvedTitle + `"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CancelDialog(ctx, "dlg-cancelled"); err != nil {
		t.Fatal(err)
	}

	detail, err := s.GetSessionDetail(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetSessionDetail: %v", err)
	}
	if detail.NodeID != "node-1" || detail.NodeEpoch != "ep-1" || detail.Session.ID != sessionID {
		t.Fatalf("unexpected detail header: %+v", detail)
	}
	if len(detail.Projects) != 1 || detail.Projects[0].Name != "proj-a" {
		t.Fatalf("detail.Projects = %+v, want [proj-a]", detail.Projects)
	}
	if detail.QueuedCount != 1 {
		t.Fatalf("detail.QueuedCount = %d, want 1", detail.QueuedCount)
	}
	if detail.Archive == nil || detail.Archive.Revision < 1 || detail.Archive.BlockedBy != domain.ArchiveBlockReasonDialog {
		t.Fatalf("detail.Archive = %+v, want blocked by dialog with revision >= 1", detail.Archive)
	}
	if len(detail.PendingDialogs) != 3 {
		t.Fatalf("detail.PendingDialogs len = %d, want 3 (%+v)", len(detail.PendingDialogs), detail.PendingDialogs)
	}

	encoded, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), retroSentinel) || strings.Contains(string(encoded), inlineSentinel) {
		t.Fatalf("GetSessionDetail leaked secret sentinel: %s", string(encoded))
	}
	if !strings.Contains(string(encoded), publicTitle) {
		t.Fatalf("GetSessionDetail missing public pending dialog: %s", string(encoded))
	}
	if strings.Contains(string(encoded), resolvedTitle) {
		t.Fatalf("GetSessionDetail included non-pending cancelled dialog: %s", string(encoded))
	}

	// Unknown and deleted sessions return ErrNotFound.
	if _, err := s.GetSessionDetail(ctx, "does-not-exist"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetSessionDetail(unknown) err = %v, want ErrNotFound", err)
	}
	if _, err := s.DeleteSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSessionDetail(ctx, sessionID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetSessionDetail(deleted) err = %v, want ErrNotFound", err)
	}
}

func TestReadSessionMessagesProjectionPaginationAndSecretRedaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "messages-read.sqlite"), WithNodeID("node-1"), WithNodeEpoch("ep-2"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	const (
		sessionID          = "sess-msgs"
		retroToolSentinel  = "SECRET_TOOL_RETRO_445566"
		inlineToolSentinel = "SECRET_TOOL_INLINE_778899"
		secretMsgSentinel  = "SECRET_MSG_PAYLOAD_112233"
		subagentSecretText = "SECRET_CHILD_STREAM_554433"
	)

	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: sessionID,
		Title:     "Messages Read Test",
		Harness:   "codex",
	}); err != nil {
		t.Fatal(err)
	}

	appendRoot := func(turnID string, kind domain.StreamEventKind, payload any, secretToolID string) domain.StreamEvent {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		evs, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
			StreamID:         "root",
			TurnID:           turnID,
			Kind:             kind,
			PayloadJSON:      raw,
			SecretToolCallID: secretToolID,
			CreatedAt:        time.Now().UTC(),
		}})
		if err != nil || len(evs) != 1 {
			t.Fatalf("AppendEvents: %v (%d)", err, len(evs))
		}
		return evs[0]
	}

	// Turn 1: user message + codex-style streaming deltas finalized by non-delta assistant message.
	appendRoot("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "First question",
		Attachments: []domain.AttachmentRef{{Name: "spec.txt"}},
	}, "")
	appendRoot("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "Final ",
	}, "")
	appendRoot("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: true, Text: "answer",
	}, "")
	appendRoot("t1", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", MessageID: "m1", Delta: false, Phase: domain.MessagePhaseFinalAnswer, Text: "Final answer",
	}, "")

	// Synthetic update_resume user prompt must be skipped.
	appendRoot("t-resume", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Origin: domain.MessageOriginUpdateResume, Text: "Continue after restart",
	}, "")

	// Secret-marked message payload must be excluded completely.
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID:    "root",
		TurnID:      "t-secret-msg",
		Kind:        domain.StreamEventKindMessage,
		PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","text":"` + secretMsgSentinel + `","isSecret":true}`),
	}}); err != nil {
		t.Fatal(err)
	}

	// Turn 2: delta-only assistant text -> public tool call (running + completed) ->
	// retroactively secret tool call -> inline secret tool call -> post-tool delta-only assistant text.
	appendRoot("t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "user", Text: "Check files",
	}, "")
	appendRoot("t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "Checking ",
	}, "")
	appendRoot("t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "now...",
	}, "")
	appendRoot("t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-pub", Name: "bash", Category: domain.ToolCallCategoryBash,
		Status: domain.ToolCallStatusRunning, Summary: "ls -la",
	}, "")
	appendRoot("t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-pub", Name: "bash", Category: domain.ToolCallCategoryBash,
		Status: domain.ToolCallStatusCompleted, Summary: "ls -la", Output: "README.md\nMakefile",
	}, "")
	// Retroactively marked secret tool call: initial running event holds secret sentinel before mark arrives.
	appendRoot("t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-retro-sec", Name: "bash", Category: domain.ToolCallCategoryBash,
		Status: domain.ToolCallStatusRunning, Summary: "curl " + retroToolSentinel, RawArguments: `{"cmd":"` + retroToolSentinel + `"}`,
	}, "")
	appendRoot("t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-retro-sec", Name: "bash", Category: domain.ToolCallCategoryBash,
		Status: domain.ToolCallStatusCompleted, Output: retroToolSentinel,
	}, "tc-retro-sec")
	// Inline secret marker in tool output.
	appendRoot("t2", domain.StreamEventKindToolCall, domain.ToolCallEventPayload{
		Kind: domain.StreamEventKindToolCall, ToolCallID: "tc-inline-sec", Name: "read", Category: domain.ToolCallCategoryRead,
		Status: domain.ToolCallStatusCompleted, Output: `{"is_secret":true,"token":"` + inlineToolSentinel + `"}`,
	}, "")
	appendRoot("t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "All ",
	}, "")
	appendRoot("t2", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Delta: true, Text: "done!",
	}, "")

	// Subagent child stream must never appear in root dialogue projection.
	if _, err := s.UpsertStream(ctx, domain.Stream{
		ID: "sub-1", SessionID: sessionID, ParentStreamID: "root", Role: domain.StreamRoleSubagent,
		Title: "helper", Harness: "codex", Status: domain.StreamStatusCompleted,
	}); err != nil {
		t.Fatal(err)
	}
	subMsg, _ := json.Marshal(domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: subagentSecretText,
	})
	if _, err := s.AppendEvents(ctx, sessionID, []domain.NewStreamEvent{{
		StreamID: "sub-1", TurnID: "st1", Kind: domain.StreamEventKindMessage, PayloadJSON: subMsg,
	}}); err != nil {
		t.Fatal(err)
	}

	// 1. Default projection (IncludeTools: false): 5 clean dialogue messages, no duplicates, no secrets, no update_resume.
	page, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{Tail: 20})
	if err != nil {
		t.Fatalf("ReadSessionMessages(no tools): %v", err)
	}
	if page.SessionID != sessionID || page.NodeEpoch != "ep-2" || page.LastSeq <= 0 || page.HasMore {
		t.Fatalf("unexpected page metadata: %+v", page)
	}
	wantTexts := []struct{ role, text string }{
		{"user", "First question"},
		{"assistant", "Final answer"},
		{"user", "Check files"},
		{"assistant", "Checking now..."},
		{"assistant", "All done!"},
	}
	if len(page.Messages) != len(wantTexts) {
		t.Fatalf("messages len = %d, want %d: %+v", len(page.Messages), len(wantTexts), page.Messages)
	}
	for i, w := range wantTexts {
		got := page.Messages[i]
		if got.Kind != domain.DialogueEntryKindMessage || got.Role != w.role || got.Text != w.text {
			t.Fatalf("msg[%d] = %+v, want role=%s text=%q", i, got, w.role, w.text)
		}
		if i > 0 && got.Seq <= page.Messages[i-1].Seq {
			t.Fatalf("messages not strictly ascending by seq: %+v", page.Messages)
		}
	}
	if len(page.Messages[0].Attachments) != 1 || page.Messages[0].Attachments[0] != "spec.txt" {
		t.Fatalf("msg[0].Attachments = %v, want [spec.txt]", page.Messages[0].Attachments)
	}
	if page.Messages[1].Phase != domain.MessagePhaseFinalAnswer {
		t.Fatalf("msg[1].Phase = %q, want final_answer", page.Messages[1].Phase)
	}

	// 2. IncludeTools: true coalesces tc-pub and redacts both tc-retro-sec and tc-inline-sec.
	withTools, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{Tail: 50, IncludeTools: true})
	if err != nil {
		t.Fatalf("ReadSessionMessages(includeTools): %v", err)
	}
	rawToolsJSON, _ := json.Marshal(withTools)
	for _, secret := range []string{retroToolSentinel, inlineToolSentinel, secretMsgSentinel, subagentSecretText, "Continue after restart"} {
		if strings.Contains(string(rawToolsJSON), secret) {
			t.Fatalf("ReadSessionMessages(includeTools) leaked forbidden string %q: %s", secret, string(rawToolsJSON))
		}
	}
	// Expect 5 messages + 3 coalesced tool calls = 8 entries in strict seq order.
	if len(withTools.Messages) != 8 {
		t.Fatalf("withTools len = %d, want 8: %+v", len(withTools.Messages), withTools.Messages)
	}
	var pubCount, redactedCount int
	for i, e := range withTools.Messages {
		if i > 0 && e.Seq <= withTools.Messages[i-1].Seq {
			t.Fatalf("withTools entries not monotonic at %d: %+v", i, withTools.Messages)
		}
		if e.Kind == domain.DialogueEntryKindToolCall {
			if e.ToolCall == nil {
				t.Fatalf("tool_call entry missing ToolCall: %+v", e)
			}
			switch e.ToolCall.ToolCallID {
			case "tc-pub":
				pubCount++
				if e.ToolCall.Status != domain.ToolCallStatusCompleted || !strings.Contains(e.ToolCall.Output, "README.md") || e.ToolCall.Redacted {
					t.Fatalf("unexpected tc-pub entry: %+v", e.ToolCall)
				}
			case "tc-retro-sec", "tc-inline-sec":
				redactedCount++
				if !e.ToolCall.Redacted || e.ToolCall.Name != "tool" || e.ToolCall.Summary != "" || e.ToolCall.Output != "" || e.ToolCall.Error != "" {
					t.Fatalf("secret tool call not fully redacted: %+v", e.ToolCall)
				}
			}
		}
	}
	if pubCount != 1 || redactedCount != 2 {
		t.Fatalf("pubCount=%d redactedCount=%d, want 1 and 2", pubCount, redactedCount)
	}

	// 3. Tail pagination + forward AfterSeq pagination cover exact boundaries.
	tail2, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{Tail: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !tail2.HasMore || len(tail2.Messages) != 2 || tail2.Messages[0].Text != "Checking now..." || tail2.Messages[1].Text != "All done!" {
		t.Fatalf("tail2 = %+v", tail2)
	}

	firstSeq := page.Messages[0].Seq
	fwd1, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{AfterSeq: new(firstSeq), Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !fwd1.HasMore || len(fwd1.Messages) != 2 || fwd1.Messages[0].Text != "Final answer" || fwd1.Messages[1].Text != "Check files" {
		t.Fatalf("fwd1 = %+v", fwd1)
	}
	fwd2, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{AfterSeq: new(fwd1.NextAfterSeq), Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if fwd2.HasMore || len(fwd2.Messages) != 2 || fwd2.Messages[0].Text != "Checking now..." || fwd2.Messages[1].Text != "All done!" {
		t.Fatalf("fwd2 = %+v", fwd2)
	}
	// Polling past tip returns empty slice without error.
	fwd3, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{AfterSeq: new(fwd2.NextAfterSeq), Limit: 10})
	if err != nil || len(fwd3.Messages) != 0 || fwd3.HasMore || fwd3.NextAfterSeq < fwd2.LastSeq {
		t.Fatalf("fwd3 = %+v (%v)", fwd3, err)
	}

	// 4. Oversized message text truncates cleanly with TextTruncated=true.
	hugeText := strings.Repeat("Я", domain.MaxDialogueTextRunes+250)
	appendRoot("t3", domain.StreamEventKindMessage, domain.MessageEventPayload{
		Kind: domain.StreamEventKindMessage, Role: "assistant", Text: hugeText,
	}, "")
	truncPage, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{Tail: 1})
	if err != nil || len(truncPage.Messages) != 1 {
		t.Fatalf("truncPage = %+v (%v)", truncPage, err)
	}
	if !truncPage.Messages[0].TextTruncated || utf8.RuneCountInString(truncPage.Messages[0].Text) != domain.MaxDialogueTextRunes {
		t.Fatalf("expected truncated text of %d runes, got truncated=%v runes=%d",
			domain.MaxDialogueTextRunes, truncPage.Messages[0].TextTruncated, utf8.RuneCountInString(truncPage.Messages[0].Text))
	}

	// 5. Mutually exclusive afterSeq + tail returns ErrBadRequest; deleted session returns ErrNotFound.
	if _, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{AfterSeq: new(int64(1)), Tail: 5}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("afterSeq+tail err = %v, want ErrBadRequest", err)
	}
	if _, err := s.DeleteSession(ctx, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadSessionMessages(ctx, sessionID, domain.ReadSessionMessagesOpts{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReadSessionMessages(deleted) err = %v, want ErrNotFound", err)
	}
}

func TestReadSessionMessagesAtTip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := openTestStore(t, WithNodeEpoch("ep-poll"))
	const id = "poll"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Harness: "codex"}); err != nil {
		t.Fatal(err)
	}
	delta := domain.NewStreamEvent{
		StreamID: "root", TurnID: "turn", Kind: domain.StreamEventKindMessage,
		PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","delta":true,"text":"part"}`),
	}
	batch := make([]domain.NewStreamEvent, historyChunkMinRawRows)
	for i := range batch {
		batch[i] = delta
	}
	events, err := s.AppendEvents(ctx, id, batch)
	if err != nil {
		t.Fatal(err)
	}
	tip := events[len(events)-1].Seq
	checkEmpty := func() {
		t.Helper()
		for _, after := range []int64{tip, tip + 1} {
			opts := domain.ReadSessionMessagesOpts{AfterSeq: &after, IncludeTools: true}
			page, err := s.ReadSessionMessages(ctx, id, opts)
			if err != nil || page.SessionID != id || page.NodeEpoch != "ep-poll" || page.LastSeq != tip ||
				page.NextAfterSeq != after || page.HasMore || page.Messages == nil || len(page.Messages) != 0 {
				t.Fatalf("poll after %d = %+v (%v)", after, page, err)
			}
		}
	}
	checkEmpty()
	if n, err := s.CompactSessionHistory(ctx, id); err != nil || n == 0 {
		t.Fatalf("compacted %d chunks: %v", n, err)
	}
	checkEmpty()

	// A continuation after the cursor still needs the entire sealed prefix.
	if _, err := s.AppendEvents(ctx, id, []domain.NewStreamEvent{delta}); err != nil {
		t.Fatal(err)
	}
	page, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{AfterSeq: &tip})
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Text != strings.Repeat("part", len(batch)+1) ||
		page.LastSeq <= tip || page.NextAfterSeq != page.LastSeq || page.HasMore {
		t.Fatalf("poll after continuation = %+v (%v)", page, err)
	}
	if _, err := s.DeleteSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadSessionMessages(ctx, id, domain.ReadSessionMessagesOpts{AfterSeq: &page.LastSeq}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("poll deleted session: %v, want ErrNotFound", err)
	}
}

func BenchmarkReadSessionMessagesAtTip(b *testing.B) {
	ctx := b.Context()
	s := openTestStore(b, WithNodeEpoch("ep-poll"))
	const id = "poll"
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{SessionID: id, Harness: "codex"}); err != nil {
		b.Fatal(err)
	}
	batch := make([]domain.NewStreamEvent, 20_000)
	for i := range batch {
		batch[i] = domain.NewStreamEvent{
			StreamID: "root", TurnID: fmt.Sprintf("turn-%d", i/100),
			Kind:        domain.StreamEventKindMessage,
			PayloadJSON: json.RawMessage(`{"kind":"message","role":"assistant","delta":true,"text":"next part "}`),
		}
	}
	events, err := s.AppendEvents(ctx, id, batch)
	if err != nil || len(events) != len(batch) {
		b.Fatalf("appended %d events: %v", len(events), err)
	}
	tip := events[len(events)-1].Seq
	poll := func(b *testing.B) {
		opts := domain.ReadSessionMessagesOpts{AfterSeq: &tip}
		b.ReportAllocs()
		for b.Loop() {
			page, err := s.ReadSessionMessages(ctx, id, opts)
			if err != nil || page.SessionID != id || page.NodeEpoch != "ep-poll" || page.LastSeq != tip ||
				page.NextAfterSeq != tip || page.HasMore || page.Messages == nil || len(page.Messages) != 0 {
				b.Fatalf("poll at %d = %+v (%v)", tip, page, err)
			}
		}
	}
	b.Run("raw", poll)
	if n, err := s.CompactSessionHistory(ctx, id); err != nil || n == 0 {
		b.Fatalf("compacted %d chunks: %v", n, err)
	}
	b.Run("compacted", poll)
}

func TestReadSessionMessagesExplicitAfterSeqZero(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "afterseq-zero.sqlite"), WithNodeID("node-1"), WithNodeEpoch("ep-zero"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	appendEntries := func(sessionID string, count int) {
		t.Helper()
		batch := make([]domain.NewStreamEvent, 0, count)
		for i := 1; i <= count; i++ {
			raw, err := json.Marshal(domain.MessageEventPayload{
				Kind: domain.StreamEventKindMessage,
				Role: "user",
				Text: fmt.Sprintf("entry-%03d", i),
			})
			if err != nil {
				t.Fatal(err)
			}
			batch = append(batch, domain.NewStreamEvent{
				StreamID:    "root",
				TurnID:      fmt.Sprintf("t-%03d", i),
				Kind:        domain.StreamEventKindMessage,
				PayloadJSON: raw,
				CreatedAt:   time.Now().UTC(),
			})
		}
		if _, err := s.AppendEvents(ctx, sessionID, batch); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Poll from a truly empty session (lastSeq == 0 -> nextAfterSeq == 0), add >20 entries starting at seq=1,
	// then pass afterSeq=0 -> returns from entry 1 (including seq=1), NOT tail 20.
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-empty-poll",
		Title:     "Empty Poll",
		Harness:   "codex",
	}); err != nil {
		t.Fatal(err)
	}
	// Reset stream_events and node_meta.last_seq so this session starts at seq=0 (no events yet)
	// and its first appended dialogue entry gets seq=1.
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM stream_events WHERE session_id = ?`, "sess-empty-poll"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `UPDATE node_meta SET last_seq = 0`); err != nil {
		t.Fatal(err)
	}

	initial, err := s.ReadSessionMessages(ctx, "sess-empty-poll", domain.ReadSessionMessagesOpts{})
	if err != nil {
		t.Fatalf("initial empty read: %v", err)
	}
	if len(initial.Messages) != 0 || initial.LastSeq != 0 || initial.NextAfterSeq != 0 || initial.HasMore {
		t.Fatalf("initial empty page = %+v, want empty with lastSeq=0 nextAfterSeq=0", initial)
	}

	appendEntries("sess-empty-poll", 25)
	polled, err := s.ReadSessionMessages(ctx, "sess-empty-poll", domain.ReadSessionMessagesOpts{
		AfterSeq: new(initial.NextAfterSeq),
	})
	if err != nil {
		t.Fatalf("poll afterSeq=0: %v", err)
	}
	if len(polled.Messages) != 25 || polled.HasMore || polled.Messages[0].Seq != 1 || polled.Messages[0].Text != "entry-001" || polled.Messages[24].Text != "entry-025" {
		t.Fatalf("afterSeq=0 returned %d entries (first=%+v), want all 25 starting from seq=1 entry-001", len(polled.Messages), polled.Messages[0])
	}

	// 2. Read the start of a >100-entry session (including an entry at seq=1) with afterSeq=0 and limit=50.
	if _, err := s.CreateSession(ctx, domain.CreateSessionCmd{
		SessionID: "sess-long",
		Title:     "Long History",
		Harness:   "codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM stream_events WHERE session_id = ?`, "sess-long"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM stream_events WHERE session_id = ?`, "sess-empty-poll"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, `UPDATE node_meta SET last_seq = 0`); err != nil {
		t.Fatal(err)
	}
	appendEntries("sess-long", 115)

	p1, err := s.ReadSessionMessages(ctx, "sess-long", domain.ReadSessionMessagesOpts{
		AfterSeq: new(int64(0)),
		Limit:    50,
	})
	if err != nil {
		t.Fatalf("page1 afterSeq=0: %v", err)
	}
	if len(p1.Messages) != 50 || !p1.HasMore || p1.Messages[0].Seq != 1 || p1.Messages[0].Text != "entry-001" || p1.Messages[49].Text != "entry-050" {
		t.Fatalf("page1 = len %d hasMore=%v first=%+v last=%+v", len(p1.Messages), p1.HasMore, p1.Messages[0], p1.Messages[len(p1.Messages)-1])
	}

	p2, err := s.ReadSessionMessages(ctx, "sess-long", domain.ReadSessionMessagesOpts{
		AfterSeq: new(p1.NextAfterSeq),
		Limit:    50,
	})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if len(p2.Messages) != 50 || !p2.HasMore || p2.Messages[0].Text != "entry-051" || p2.Messages[49].Text != "entry-100" {
		t.Fatalf("page2 = len %d hasMore=%v", len(p2.Messages), p2.HasMore)
	}

	p3, err := s.ReadSessionMessages(ctx, "sess-long", domain.ReadSessionMessagesOpts{
		AfterSeq: new(p2.NextAfterSeq),
		Limit:    50,
	})
	if err != nil {
		t.Fatalf("page3: %v", err)
	}
	if len(p3.Messages) != 15 || p3.HasMore || p3.Messages[0].Text != "entry-101" || p3.Messages[14].Text != "entry-115" {
		t.Fatalf("page3 = len %d hasMore=%v", len(p3.Messages), p3.HasMore)
	}

	// 3. Explicit afterSeq=0 combined with tail>0 and negative afterSeq both fail with ErrBadRequest.
	if _, err := s.ReadSessionMessages(ctx, "sess-long", domain.ReadSessionMessagesOpts{
		AfterSeq: new(int64(0)),
		Tail:     5,
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("afterSeq=0&tail=5 err = %v, want ErrBadRequest", err)
	}
	if _, err := s.ReadSessionMessages(ctx, "sess-long", domain.ReadSessionMessagesOpts{
		AfterSeq: new(int64(-1)),
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("afterSeq=-1 err = %v, want ErrBadRequest", err)
	}
}
