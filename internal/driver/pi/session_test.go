package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

func TestSteerAndStopWhilePromptResponseIsPending(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan domain.DeliveryOutcome, 1)
	go func() {
		first <- s.SendInput(ctx, domain.TurnInput{Text: "park", TurnID: "busy"}, domain.DeliveryGuard{})
	}()
	started := receive(t, sink.events)
	if got := decode[domain.TurnEventPayload](t, started.PayloadJSON); got.Status != domain.TurnStatusStarted {
		t.Fatalf("Pi did not start the turn: %+v", got)
	}
	outcome := s.Steer(t.Context(), domain.TurnInput{TurnID: "busy", Text: "additional action", Attachments: []domain.AttachmentRef{{
		Name: "image.png", RelativePath: "uploads/image.png", MimeType: "image/png", SizeBytes: 3, Data: []byte{1, 2, 3},
	}}}, domain.DeliveryGuard{})
	if outcome.State != domain.DeliveryStateDelivered {
		t.Fatalf("steer: %+v", outcome)
	}
	row := awaitTrace(t, trace, func(row fakeTrace) bool { return row.Request.Type == "steer" })
	if row.Request.Message != "additional action" || len(row.Request.Images) != 1 ||
		row.Request.Images[0] != (imageInput{Type: "image", MIMEType: "image/png", Data: "AQID"}) {
		t.Fatalf("unexpected steer frame: %+v", row.Request)
	}
	if err := s.StopTurn(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := decode[domain.TurnEventPayload](t, receive(t, sink.events).PayloadJSON); got.Status != domain.TurnStatusInterrupted {
		t.Fatalf("abort did not interrupt the active turn: %+v", got)
	}
	select {
	case got := <-first:
		t.Fatalf("fixture acknowledged the prompt before abort could be tested: %+v", got)
	default:
	}
	cancel()
	if got := receive(t, first); got.State != domain.DeliveryStateUncertain {
		t.Fatalf("fully written prompt with unobserved reply: %+v", got)
	}
	if got := countCommands(readTrace(t, trace), "abort"); got != 1 {
		t.Fatalf("abort commands: %d", got)
	}
}

func TestHandledPromptSettlesWithoutAgentEvents(t *testing.T) {
	for _, name := range []string{"acknowledged", "late acknowledgement"} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := fakeConfig(t, "")
			sink := newTestSink()
			s := startSession(t, New(cfg), launchSpec(t), sink)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outcomes := make(chan domain.DeliveryOutcome, 1)
			go func() {
				outcomes <- s.SendInput(ctx, domain.TurnInput{TurnID: "handled", Text: "/extension"}, domain.DeliveryGuard{})
			}()
			dialog := receive(t, sink.dialogs)
			if name == "late acknowledgement" {
				cancel()
				if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
					t.Fatalf("cancelled call with unobserved reply: %+v", got)
				}
			}
			if got := s.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("extension dialog answer: %+v", got)
			}
			if name == "acknowledged" {
				if got := receive(t, outcomes); got.State != domain.DeliveryStateDelivered {
					t.Fatalf("handled prompt: %+v", got)
				}
			}
			terminal := receive(t, sink.events)
			if got := decode[domain.TurnEventPayload](t, terminal.PayloadJSON); terminal.TurnID != "handled" || got.Status != domain.TurnStatusCompleted {
				t.Fatalf("handled turn did not complete: %q %+v", terminal.TurnID, got)
			}
			if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "next", Text: "ordinary prompt"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("next prompt: %+v", got)
			}
			for _, want := range []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusCompleted} {
				event := receive(t, sink.events)
				if got := decode[domain.TurnEventPayload](t, event.PayloadJSON); event.TurnID != "next" || got.Status != want {
					t.Fatalf("unexpected event for next prompt: %q %+v", event.TurnID, got)
				}
			}
		})
	}
}

func TestRejectedPromptSettlesWithoutAgentEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		late   bool
		stop   bool
		status domain.TurnStatus
	}{
		{name: "synchronous"},
		{name: "late", late: true, status: domain.TurnStatusFailed},
		{name: "late during stop", late: true, stop: true, status: domain.TurnStatusInterrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := fakeConfig(t, "")
			sink := newTestSink()
			s := startSession(t, New(cfg), launchSpec(t), sink)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outcomes := make(chan domain.DeliveryOutcome, 1)
			go func() {
				input := domain.TurnInput{TurnID: "rejected", Text: "/extension-reject"}
				outcomes <- s.SendInput(ctx, input, domain.DeliveryGuard{DeliveryAttemptID: "att-rejected"})
			}()
			dialog := receive(t, sink.dialogs)
			if tc.late {
				cancel()
				if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
					t.Fatalf("cancelled call with unobserved reply: %+v", got)
				}
			}
			if tc.stop {
				if err := s.StopTurn(t.Context()); err != nil {
					t.Fatalf("stop turn: %v", err)
				}
			} else {
				answer := []byte(`{"decision":"accept"}`)
				if got := s.RespondDialog(t.Context(), dialog.RequestID, answer, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
					t.Fatalf("extension dialog answer: %+v", got)
				}
			}
			const leakedSecret = "fake-secret-pi-prompt-9f3a"
			if !tc.late {
				if got := receive(t, outcomes); got.State != domain.DeliveryStateNotSent || got.ErrorCode != "pi_command_rejected" {
					t.Fatalf("synchronous prompt rejection: %+v", got)
				}
			}
			rejEv := receive(t, sink.events)
			rej := decode[domain.TurnEventPayload](t, rejEv.PayloadJSON)
			if rejEv.TurnID != "rejected" ||
				rej.DeliveryAttemptID != "att-rejected" ||
				rej.DeliveryEvidence != domain.DeliveryEvidenceRejected ||
				rej.ErrorCode != "pi_command_rejected" ||
				rej.ErrorMessage != "" ||
				strings.Contains(string(rejEv.PayloadJSON), leakedSecret) {
				t.Fatalf("unexpected rejected delivery evidence: %q %s", rejEv.TurnID, rejEv.PayloadJSON)
			}
			if tc.late {
				event := receive(t, sink.events)
				got := decode[domain.TurnEventPayload](t, event.PayloadJSON)
				if event.TurnID != "rejected" || got.Status != tc.status {
					t.Fatalf("late rejection did not settle turn: %q %+v", event.TurnID, got)
				}
				if strings.Contains(string(event.PayloadJSON), leakedSecret) {
					t.Fatalf("late rejection leaked raw RPC error: %s", event.PayloadJSON)
				}
				if !tc.stop && (got.ErrorCode != "pi_turn_failed" || got.ErrorMessage != "Pi rejected prompt") {
					t.Fatalf("late rejection unexpected error fields: %+v", got)
				}
			}
			input := domain.TurnInput{TurnID: "next", Text: "ordinary prompt"}
			if got := s.SendInput(t.Context(), input, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("next prompt: %+v", got)
			}
			for _, want := range []domain.TurnStatus{domain.TurnStatusStarted, domain.TurnStatusCompleted} {
				event := receive(t, sink.events)
				if got := decode[domain.TurnEventPayload](t, event.PayloadJSON); event.TurnID != "next" || got.Status != want {
					t.Fatalf("unexpected event for next prompt: %q %+v", event.TurnID, got)
				}
			}
		})
	}
}

func TestDialogRequestsRepliesAndDismissal(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)
	if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "dialog", Text: "dialog"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	respond := func(wantKind, wantID, native string) domain.Dialog {
		t.Helper()
		d := receive(t, sink.dialogs)
		if d.Kind != wantKind || !strings.HasSuffix(d.RequestID, ":"+wantID) || d.StreamID != "root" {
			t.Fatalf("unexpected dialog %+v", d)
		}
		got := s.RespondDialog(t.Context(), d.RequestID, []byte(native), domain.DeliveryGuard{})
		if got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond to %s: %+v", wantID, got)
		}
		return d
	}
	d := respond("confirm", "confirm", `{"decision":"accept"}`)
	if !strings.Contains(string(d.PayloadJSON), "Proceed?") {
		t.Fatalf("confirm prompt not propagated: %s", d.PayloadJSON)
	}
	selectDialog := receive(t, sink.dialogs)
	if selectDialog.Kind != "user_input" || !strings.Contains(string(selectDialog.PayloadJSON), `"options":["A","B"]`) {
		t.Fatalf("invalid select dialog: %+v", selectDialog)
	}
	got := s.RespondDialog(t.Context(), selectDialog.RequestID, []byte(`{"answers":{"value":{"answers":["C"]}}}`), domain.DeliveryGuard{})
	if got.State != domain.DeliveryStateNotSent || !errors.Is(got.Err, domain.ErrBadRequest) {
		t.Fatalf("unexpected result for invalid select option: %+v", got)
	}
	got = s.RespondDialog(t.Context(), selectDialog.RequestID, []byte(`{"answers":{"value":{"answers":["B"]}}}`), domain.DeliveryGuard{})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("respond to select: %+v", got)
	}
	respond("user_input", "input", `{"answers":{"value":{"answers":["operator value"]}}}`)
	editor := respond("editor", "editor", `{"value":"updated\ntext"}`)
	if !strings.Contains(string(editor.PayloadJSON), `"prefill":"old\ntext"`) {
		t.Fatalf("editor prefill missing: %s", editor.PayloadJSON)
	}
	dismissed := receive(t, sink.dialogs)
	if got := receive(t, sink.cancels); got != dismissed.RequestID || !strings.HasSuffix(got, ":dismissed") {
		t.Fatalf("cancelled wrong dialog: %q, want %q", got, dismissed.RequestID)
	}
	select {
	case dialog := <-sink.dialogs:
		t.Fatalf("unsolicited notification became a dialog: %+v", dialog)
	default:
	}
	replies := make(map[string]fakeRequest)
	for _, row := range readTrace(t, trace) {
		if row.Request.Type == "extension_ui_response" {
			replies[row.Request.ID] = row.Request
		}
	}
	if len(replies) != 4 || replies["confirm"].Confirmed == nil || !*replies["confirm"].Confirmed ||
		replies["select"].Value != "B" || replies["input"].Value != "operator value" ||
		replies["editor"].Value != "updated\ntext" {
		t.Fatalf("unexpected Pi UI responses: %+v", replies)
	}
}

func TestRejectingStartupDialogCancelsWithoutBlockingHandshake(t *testing.T) {
	cfg, trace := fakeConfig(t, "startup-dialog")
	sink := newTestSink()
	sink.onOpen = func(domain.Dialog) error { return errors.New("publication failed") }
	startSession(t, New(cfg), launchSpec(t), sink)
	awaitTrace(t, trace, func(row fakeTrace) bool {
		return row.Request.Type == "extension_ui_response" && row.Request.ID == "startup" && row.Request.Cancelled
	})
}

func TestStopAndCloseCancelOpenDialogs(t *testing.T) {
	for _, action := range []string{"stop", "close"} {
		t.Run(action, func(t *testing.T) {
			cfg, trace := fakeConfig(t, "drain")
			sink := newTestSink()
			s := startSession(t, New(cfg), launchSpec(t), sink)
			got := s.SendInput(t.Context(), domain.TurnInput{TurnID: action, Text: action + "-dialog"}, domain.DeliveryGuard{})
			if got.State != domain.DeliveryStateDelivered {
				t.Fatalf("send: %+v", got)
			}
			dialog := receive(t, sink.dialogs)
			if action == "stop" {
				if err := s.StopTurn(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				closeSession(t, s)
			}
			if got := receive(t, sink.cancels); got != dialog.RequestID {
				t.Fatalf("wrong dialog cancelled: %s", got)
			}
			awaitTrace(t, trace, func(row fakeTrace) bool {
				return row.Request.Type == "extension_ui_response" && row.Request.ID == "cancel" && row.Request.Cancelled
			})
		})
	}
}

func TestDeliveryGuardBeforeWriteAndPartialWrite(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	s := startSession(t, New(cfg), launchSpec(t), newTestSink())
	refused := errors.New("guard refused")
	before := domain.DeliveryGuard{BeforeWrite: func() error { return refused }}
	got := s.SendInput(t.Context(), domain.TurnInput{Text: "before", TurnID: "before"}, before)
	if got.State != domain.DeliveryStateNotSent || !errors.Is(got.Err, refused) ||
		countCommands(readTrace(t, trace), "prompt") != 0 {
		t.Fatalf("before write refusal: %+v", got)
	}
	started := false
	partial := domain.DeliveryGuard{
		WithWriteAttempt: func(write func()) error {
			if started {
				return refused
			}
			write()
			return nil
		},
		OnWriteStart: func() { started = true },
	}
	got = s.SendInput(t.Context(), domain.TurnInput{Text: strings.Repeat("x", 256<<10), TurnID: "partial"}, partial)
	if got.State != domain.DeliveryStateUncertain || !started || !errors.Is(got.Err, refused) {
		t.Fatalf("partial write: %+v, started=%v", got, started)
	}
	closeSession(t, s)
	closeSession(t, s)
	assertGroupGone(t, s.PGID())
}

func TestCloseStopsDescendantGroup(t *testing.T) {
	cfg, trace := fakeConfig(t, "group")
	s := startSession(t, New(cfg), launchSpec(t), nil)
	awaitTrace(t, trace, func(row fakeTrace) bool { return row.ChildPID > 0 })
	if alive, err := process.GroupAlive(s.PGID(), 0); err != nil || !alive {
		t.Fatalf("no process group before Close: alive=%v error=%v", alive, err)
	}
	done := make(chan struct{})
	go func() {
		closeSession(t, s)
		close(done)
	}()
	closeSession(t, s)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("parallel Close blocked")
	}
	assertGroupGone(t, s.PGID())
}

func TestRPCEnvelopeKeepsCorrelationFields(t *testing.T) {
	frame, err := encodeFrame("trusted", "prompt", map[string]any{
		"id": "replacement", "type": "replacement", "message": "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(frame, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["id"] != "trusted" || fields["type"] != "prompt" || fields["message"] != "hello" || len(fields) != 3 {
		t.Fatalf("unexpected request frame: %s", frame)
	}
}

func TestOrphanedObserverLifecycle(t *testing.T) {
	callState := func(s *Session) (count, armed int) {
		s.rpc.mu.Lock()
		defer s.rpc.mu.Unlock()
		for _, call := range s.rpc.calls {
			if call.timer != nil {
				armed++
			}
		}
		return len(s.rpc.calls), armed
	}

	t.Run("ActiveTurnPreservesLatePromptReplyBeyondWindow", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		cfg.LateResponseTimeout = 40 * time.Millisecond
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink).(*Session)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		outcomes := make(chan domain.DeliveryOutcome, 1)
		go func() {
			outcomes <- s.SendInput(ctx, domain.TurnInput{TurnID: "ext-long", Text: "/extension"}, domain.DeliveryGuard{
				DeliveryAttemptID: "att-ext-long",
			})
		}()
		dialog := receive(t, sink.dialogs)
		cancel()
		if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
			t.Fatalf("cancelled prompt outcome: %+v", got)
		}

		// Hold longer than LateResponseTimeout while the turn is still waiting on the dialog.
		time.Sleep(90 * time.Millisecond)
		if count, armed := callState(s); count != 1 || armed != 0 {
			t.Fatalf("active turn observer state = (count=%d, armed=%d), want (1, 0)", count, armed)
		}

		if got := s.RespondDialog(t.Context(), dialog.RequestID, []byte(`{"decision":"accept"}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("dialog response: %+v", got)
		}
		evidences, terminal := collectTurnUntilTerminal(t, sink, "ext-long")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("late handled prompt terminal: %+v", terminal)
		}
		if len(evidences) != 1 || evidences[0].DeliveryAttemptID != "att-ext-long" || evidences[0].DeliveryEvidence != domain.DeliveryEvidenceAcknowledged {
			t.Fatalf("expected late acknowledged evidence, got %+v", evidences)
		}
		if count, armed := callState(s); count != 0 || armed != 0 {
			t.Fatalf("post-reply observer state = (count=%d, armed=%d), want (0, 0)", count, armed)
		}
	})

	for _, cancelBeforeEnd := range []bool{true, false} {
		name := "PostTurnExpiryCancelAfterEnd"
		if cancelBeforeEnd {
			name = "PostTurnExpiryCancelBeforeEnd"
		}
		t.Run(name, func(t *testing.T) {
			cfg, _ := fakeConfig(t, "")
			cfg.LateResponseTimeout = 40 * time.Millisecond
			sink := newTestSink()
			s := startSession(t, New(cfg), launchSpec(t), sink).(*Session)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			outcomes := make(chan domain.DeliveryOutcome, 1)
			go func() {
				outcomes <- s.SendInput(ctx, domain.TurnInput{TurnID: "park-expire", Text: "park"}, domain.DeliveryGuard{
					DeliveryAttemptID: "att-park",
				})
			}()
			_ = waitTurnStarted(t, sink, "park-expire")

			if cancelBeforeEnd {
				cancel()
				if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
					t.Fatalf("cancelled prompt outcome: %+v", got)
				}
			}
			if err := s.StopTurn(t.Context()); err != nil {
				t.Fatalf("StopTurn: %v", err)
			}
			_, terminal := collectTurnUntilTerminal(t, sink, "park-expire")
			if terminal.Status != domain.TurnStatusInterrupted {
				t.Fatalf("terminal: %+v", terminal)
			}
			if !cancelBeforeEnd {
				if count, armed := callState(s); count != 1 || armed != 0 {
					t.Fatalf("live waiter observer state = (count=%d, armed=%d), want (1, 0)", count, armed)
				}
				cancel()
				if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
					t.Fatalf("post-turn cancelled prompt outcome: %+v", got)
				}
			}

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if count, armed := callState(s); count == 0 && armed == 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if count, armed := callState(s); count != 0 || armed != 0 {
				t.Fatalf("expired observer leaked: count=%d armed=%d", count, armed)
			}

			if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "after-reap", Text: "ordinary"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
				t.Fatalf("follow-up prompt after reap: %+v", got)
			}
			_, nextTerm := collectTurnUntilTerminal(t, sink, "after-reap")
			if nextTerm.Status != domain.TurnStatusCompleted {
				t.Fatalf("follow-up turn terminal: %+v", nextTerm)
			}
		})
	}

	t.Run("ProcessExitClearsOrphanedObservers", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		cfg.LateResponseTimeout = time.Minute
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink).(*Session)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		outcomes := make(chan domain.DeliveryOutcome, 1)
		go func() {
			outcomes <- s.SendInput(ctx, domain.TurnInput{TurnID: "park-exit", Text: "park"}, domain.DeliveryGuard{})
		}()
		_ = waitTurnStarted(t, sink, "park-exit")
		cancel()
		if got := receive(t, outcomes); got.State != domain.DeliveryStateUncertain {
			t.Fatalf("cancelled prompt outcome: %+v", got)
		}

		closeSession(t, s)
		_ = receive(t, sink.exits)
		if count, armed := callState(s); count != 0 || armed != 0 {
			t.Fatalf("post-exit observer state = (count=%d, armed=%d), want (0, 0)", count, armed)
		}
	})
}

func TestPiDefaultInlineImageLimits(t *testing.T) {
	drv := New(Config{})
	spec := domain.LaunchSpec{WorkspaceDir: t.TempDir()}

	// Multi-image > 4 MiB combined raw passes default 64 MiB write limit.
	add, err := drv.CheckInputSize("compare", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize: %v", err)
	}
	for i := range 3 {
		if err := add(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/shot-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    2 << 20,
		}); err != nil {
			t.Fatalf("2 MiB image #%d rejected: %v", i, err)
		}
	}

	// Single image > 10 MiB fails ErrPayloadTooLarge.
	addSingle, err := drv.CheckInputSize("huge", true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize single: %v", err)
	}
	if err := addSingle(domain.AttachmentRef{
		RelativePath: "uploads/huge.png",
		MimeType:     "image/png",
		SizeBytes:    domain.MaxInlineImageBytes + 1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("single image >10 MiB err = %v, want ErrPayloadTooLarge", err)
	}

	// Exact 48 MiB raw inline images (4 x 10 MiB + 8 MiB) plus user text and a 56 KiB brief fit under the 68 MiB write limit.
	promptWithBrief := strings.Repeat("b", 56<<10) + "\nCompare all five screenshots"
	addExactTurn, err := drv.CheckInputSize(promptWithBrief, true, spec, domain.InputModeSend)
	if err != nil {
		t.Fatalf("CheckInputSize exact 48 MiB turn: %v", err)
	}
	for i := range 4 {
		if err := addExactTurn(domain.AttachmentRef{
			RelativePath: fmt.Sprintf("uploads/exact-%d.png", i),
			MimeType:     "image/png",
			SizeBytes:    domain.MaxInlineImageBytes,
		}); err != nil {
			t.Fatalf("10 MiB image #%d failed: %v", i, err)
		}
	}
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/exact-4.png",
		MimeType:     "image/png",
		SizeBytes:    8 << 20,
	}); err != nil {
		t.Fatalf("exact 48 MiB total with text+brief rejected: %v", err)
	}

	// 48 MiB + 1 byte fails ErrPayloadTooLarge.
	if err := addExactTurn(domain.AttachmentRef{
		RelativePath: "uploads/overflow-1b.png",
		MimeType:     "image/png",
		SizeBytes:    1,
	}); !errors.Is(err, domain.ErrPayloadTooLarge) {
		t.Fatalf("48 MiB + 1 byte err = %v, want ErrPayloadTooLarge", err)
	}

	// Explicit MaxFrameBytes inherits into MaxWriteFrameBytes when MaxWriteFrameBytes is unset.
	smallDrv := New(Config{MaxFrameBytes: 4096})
	if smallDrv.cfg.MaxWriteFrameBytes != 4096 {
		t.Fatalf("MaxWriteFrameBytes = %d, want inherited 4096", smallDrv.cfg.MaxWriteFrameBytes)
	}
}
