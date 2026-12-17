package pi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestParseAskV2Select(t *testing.T) {
	t.Run("plain select is untouched", func(t *testing.T) {
		if _, ok := parseAskV2Select("Choose", []string{"A", "B"}); ok {
			t.Fatal("plain select must not be parsed as ask-v2")
		}
	})

	t.Run("single question with rec, desc, other and hidden meta", func(t *testing.T) {
		raw := []string{
			`{"v":1,"kind":"meta","label":"ask-v2","qid":"task_identity","invocationId":"inv-1","i":0,"n":2,"header":"Git task"}`,
			`{"v":1,"kind":"option","label":"Yes, ticketless","desc":"Create fix branch","rec":true}`,
			`{"v":1,"kind":"option","label":"I have a ticket","desc":"Provide ticket key"}`,
			`{"v":1,"kind":"other","label":"Type a response…"}`,
		}
		parsed, ok := parseAskV2Select("Need a Git task?", raw)
		if !ok {
			t.Fatal("expected ask-v2 to parse")
		}
		if parsed.isReview || parsed.multi {
			t.Fatalf("unexpected flags: review=%v multi=%v", parsed.isReview, parsed.multi)
		}
		if parsed.header != "1 из 2 · Git task" {
			t.Fatalf("header = %q, want %q", parsed.header, "1 из 2 · Git task")
		}
		if len(parsed.options) != 2 {
			t.Fatalf("expected 2 visible options (meta & other hidden), got %+v", parsed.options)
		}
		if parsed.options[0].Label != "Yes, ticketless" || parsed.options[0].Description != "Рекомендуется · Create fix branch" {
			t.Fatalf("unexpected option 0: %+v", parsed.options[0])
		}
		if parsed.otherWire != raw[3] {
			t.Fatalf("otherWire = %q, want %q", parsed.otherWire, raw[3])
		}

		payload := parsed.questionPayload()
		if payload["isOther"] != true {
			t.Fatalf("expected isOther=true, got %+v", payload)
		}
		if _, hasMulti := payload["multiSelect"]; hasMulti {
			t.Fatalf("did not expect multiSelect on single question: %+v", payload)
		}

		// Choosing option resolves directly to exact wire string.
		wire, cont, err := parsed.resolveAnswers([]string{"Yes, ticketless"})
		if err != nil || wire != raw[1] || cont != nil {
			t.Fatalf("option resolve = (%q, %+v, %v)", wire, cont, err)
		}
		// Choosing free-form text resolves to otherWire + input continuation.
		wire, cont, err = parsed.resolveAnswers([]string{"PROJ-123"})
		if err != nil || wire != raw[3] || cont == nil || len(cont.steps) != 1 || cont.steps[0] != (askV2Step{method: "input", value: "PROJ-123"}) {
			t.Fatalf("other resolve = (%q, %+v, %v)", wire, cont, err)
		}
	})

	t.Run("multi question hides done and sequences toggles", func(t *testing.T) {
		raw := []string{
			`{"v":1,"kind":"meta","label":"ask-v2","qid":"checks","invocationId":"inv-2","i":0,"n":1,"multi":true}`,
			`{"v":1,"kind":"option","label":"Unit"}`,
			`{"v":1,"kind":"option","label":"Race"}`,
			`{"v":1,"kind":"done","label":"✓ Done selecting"}`,
			`{"v":1,"kind":"other","label":"Type a response…"}`,
		}
		parsed, ok := parseAskV2Select("Which checks?", raw)
		if !ok || !parsed.multi {
			t.Fatalf("expected multi ask-v2, got ok=%v parsed=%+v", ok, parsed)
		}
		if len(parsed.options) != 2 {
			t.Fatalf("expected 2 visible options, got %+v", parsed.options)
		}
		if parsed.questionPayload()["multiSelect"] != true {
			t.Fatalf("expected multiSelect=true")
		}

		wire, cont, err := parsed.resolveAnswers([]string{"Unit", "Race"})
		if err != nil || wire != raw[1] || cont == nil {
			t.Fatalf("multi resolve = (%q, %+v, %v)", wire, cont, err)
		}
		wantSteps := []askV2Step{
			{method: "select", value: raw[2]},
			{method: "select", value: raw[3]},
		}
		if !slices.Equal(cont.steps, wantSteps) {
			t.Fatalf("steps = %+v, want %+v", cont.steps, wantSteps)
		}

		// With custom text: selected options followed by other + input (no done).
		wire, cont, err = parsed.resolveAnswers([]string{"Unit", "Custom smoke"})
		if err != nil || wire != raw[1] || cont == nil {
			t.Fatalf("multi+other resolve = (%q, %+v, %v)", wire, cont, err)
		}
		wantOtherSteps := []askV2Step{
			{method: "select", value: raw[4]},
			{method: "input", value: "Custom smoke"},
		}
		if !slices.Equal(cont.steps, wantOtherSteps) {
			t.Fatalf("steps = %+v, want %+v", cont.steps, wantOtherSteps)
		}
	})

	t.Run("duplicate labels get disambiguated", func(t *testing.T) {
		raw := []string{
			`{"v":1,"kind":"meta","label":"ask-v2","qid":"dup","invocationId":"inv-3","i":0,"n":1}`,
			`{"v":1,"kind":"option","label":"Same"}`,
			`{"v":1,"kind":"option","label":"Same","dup":2}`,
		}
		parsed, ok := parseAskV2Select("Pick", raw)
		if !ok || len(parsed.options) != 2 {
			t.Fatalf("unexpected parsed: %+v", parsed)
		}
		if parsed.options[0].Label != "Same" || parsed.options[1].Label != "Same (2)" {
			t.Fatalf("unexpected labels: %+v", parsed.options)
		}
		w1, _, err1 := parsed.resolveAnswers([]string{"Same"})
		w2, _, err2 := parsed.resolveAnswers([]string{"Same (2)"})
		if err1 != nil || err2 != nil || w1 != raw[1] || w2 != raw[2] {
			t.Fatalf("disambiguated resolve failed: (%q, %v) (%q, %v)", w1, err1, w2, err2)
		}
	})
}

func TestAskV2SessionFlows(t *testing.T) {
	t.Run("single option + auto-submits legacy review", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-single", Text: "ask-v2-single"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)
		if dlg.Kind != "user_input" {
			t.Fatalf("kind = %q, want user_input", dlg.Kind)
		}
		var payload struct {
			Questions []struct {
				Header   string        `json:"header"`
				Question string        `json:"question"`
				IsOther  bool          `json:"isOther"`
				Options  []askV2Option `json:"options"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(dlg.PayloadJSON, &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if len(payload.Questions) != 1 || !payload.Questions[0].IsOther || len(payload.Questions[0].Options) != 2 {
			t.Fatalf("unexpected decoded ask-v2 payload: %+v", payload)
		}
		if payload.Questions[0].Options[0].Label != "Ticketless" {
			t.Fatalf("expected clean option label, got %+v", payload.Questions[0].Options)
		}

		// Answer with the clean human label; driver maps to wire JSON and auto-submits legacy review.
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["Ticketless"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-single")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		select {
		case extra := <-sink.dialogs:
			t.Fatalf("legacy ask-v2 review should be auto-submitted, not shown to user: %+v", extra)
		default:
		}
		replies := map[string]string{}
		for _, row := range readTrace(t, trace) {
			if row.Request.Type == "extension_ui_response" {
				replies[row.Request.ID] = row.Request.Value
			}
		}
		if replies["ask-q1"] == "" || replies["ask-review"] == "" {
			t.Fatalf("expected wire replies for ask-q1 and ask-review, got %+v", replies)
		}
	})

	t.Run("custom other input completes in one UI answer", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-other", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-777"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond other: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-other")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		select {
		case extra := <-sink.dialogs:
			t.Fatalf("follow-up input and review must be handled automatically, got %+v", extra)
		default:
		}
		replies := map[string]string{}
		for _, row := range readTrace(t, trace) {
			if row.Request.Type == "extension_ui_response" {
				replies[row.Request.ID] = row.Request.Value
			}
		}
		if replies["ask-other-input"] != "PROJ-777" {
			t.Fatalf("expected follow-up input reply PROJ-777, got %+v", replies)
		}
	})

	t.Run("multi-select with custom text plays through toggles and input", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-multi", Text: "ask-v2-multi"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["Alpha","Beta","Extra note"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond multi: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-multi")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		select {
		case extra := <-sink.dialogs:
			t.Fatalf("multi-select toggles and input must not re-open UI dialog: %+v", extra)
		default:
		}
		replies := map[string]string{}
		for _, row := range readTrace(t, trace) {
			if row.Request.Type == "extension_ui_response" {
				replies[row.Request.ID] = row.Request.Value
			}
		}
		if replies["ask-m-input"] != "Extra note" {
			t.Fatalf("expected multi custom input reply, got %+v", replies)
		}
	})

	t.Run("rejected write leaves askV2 state untouched until write succeeds", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-fail", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		failed := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-9"]}}}`), domain.DeliveryGuard{
			BeforeWrite: func() error { return errors.New("guard rejected") },
		})
		if failed.State != domain.DeliveryStateNotSent {
			t.Fatalf("expected NotSent on BeforeWrite failure, got %+v", failed)
		}
		piSession := s.(*Session)
		piSession.mu.Lock()
		waiter, inv, answered := piSession.askV2Wait, piSession.askV2SeenInvocation, piSession.askV2AnsweredAny
		piSession.mu.Unlock()
		if waiter != nil || inv != "" || answered {
			t.Fatalf("failed write must not install ask-v2 state: wait=%+v inv=%q answered=%v", waiter, inv, answered)
		}

		// A subsequent valid write succeeds and completes the flow.
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-9"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("retry respond: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-fail")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
	})

	t.Run("cancel sends cancelled:true and leaves askV2 state clean", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-cancel", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"cancelled":true}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("cancel respond: %+v", got)
		}
		piSession := s.(*Session)
		piSession.mu.Lock()
		waiter, inv, answered := piSession.askV2Wait, piSession.askV2SeenInvocation, piSession.askV2AnsweredAny
		piSession.mu.Unlock()
		if waiter != nil || inv != "" || answered {
			t.Fatalf("cancel must not install ask-v2 state: wait=%+v inv=%q answered=%v", waiter, inv, answered)
		}
		row := awaitTrace(t, trace, func(r fakeTrace) bool {
			return r.Request.Type == "extension_ui_response" && r.Request.ID == "ask-o1"
		})
		if !row.Request.Cancelled {
			t.Fatalf("expected cancelled:true wire response, got %+v", row.Request)
		}
	})

	t.Run("unsolicited legacy review is rendered cleanly instead of auto-submitted", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-unsol", Text: "ask-v2-unsolicited-review"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)
		var payload struct {
			Questions []struct {
				Options []askV2Option `json:"options"`
			} `json:"questions"`
		}
		if err := json.Unmarshal(dlg.PayloadJSON, &payload); err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		if len(payload.Questions) != 1 || len(payload.Questions[0].Options) != 3 || payload.Questions[0].Options[1].Label != "Submit answers" {
			t.Fatalf("unexpected unsolicited review options: %+v", payload)
		}
		if got := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["Submit answers"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-unsol")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
	})

	t.Run("unexpected follow-up dialog returns uncertain and opens for user without leaking text", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-unexp", Text: "ask-v2-unexpected-followup"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg1 := receive(t, sink.dialogs)
		if got := s.RespondDialog(t.Context(), dlg1.RequestID, []byte(`{"answers":{"value":{"answers":["custom"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateUncertain {
			t.Fatalf("respond: got %+v, want uncertain", got)
		}
		dlg2 := receive(t, sink.dialogs)
		piSession := s.(*Session)
		piSession.mu.Lock()
		remainingWait := piSession.askV2Wait
		_, stillRegistered := piSession.dialogs[dlg1.RequestID]
		piSession.mu.Unlock()
		if remainingWait != nil || stillRegistered {
			t.Fatalf("unexpected dialog must clear waiter and retire first dialog, got wait=%+v stillRegistered=%v", remainingWait, stillRegistered)
		}
		if got := s.RespondDialog(t.Context(), dlg2.RequestID, []byte(`{"answers":{"value":{"answers":["manual"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond second: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-unexp")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
		for _, row := range readTrace(t, trace) {
			if row.Request.Type == "extension_ui_response" && row.Request.ID == "ask-unexp2" && row.Request.Value != "manual" {
				t.Fatalf("unexpected text leaked to second dialog: %+v", row.Request)
			}
		}
	})

	t.Run("single-select other pre-byte failure on follow-up input retries text only", func(t *testing.T) {
		cfg, trace := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-other-retry", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		var beforeWriteCalls atomic.Int32
		first := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-777"]}}}`), domain.DeliveryGuard{
			BeforeWrite: func() error {
				if beforeWriteCalls.Add(1) == 2 {
					return errors.New("pre-byte guard rejection on follow-up text")
				}
				return nil
			},
		})
		if first.State != domain.DeliveryStateNotSent {
			t.Fatalf("first respond = %+v, want NotSent (never false delivered)", first)
		}

		piSession := s.(*Session)
		piSession.mu.Lock()
		pending := piSession.dialogs[dlg.RequestID]
		var wireID, method string
		var askV2 *askV2Select
		if pending != nil {
			wireID, method, askV2 = pending.wireID, pending.method, pending.askV2
		}
		piSession.mu.Unlock()
		if pending == nil || wireID != "ask-other-input" || method != "input" || askV2 != nil {
			t.Fatalf("expected dialog converted in-place to follow-up input, got pending=%v wireID=%q method=%q askV2=%+v", pending != nil, wireID, method, askV2)
		}

		// Retry sends ONLY the follow-up text to ask-other-input and completes cleanly.
		retry := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-777"]}}}`), domain.DeliveryGuard{})
		if retry.State != domain.DeliveryStateDelivered {
			t.Fatalf("retry respond = %+v, want Delivered", retry)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-other-retry")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}

		var selectCount, inputCount int
		var inputVal string
		for _, row := range readTrace(t, trace) {
			if row.Request.Type != "extension_ui_response" {
				continue
			}
			switch row.Request.ID {
			case "ask-o1":
				selectCount++
			case "ask-other-input":
				inputCount++
				inputVal = row.Request.Value
			}
		}
		if selectCount != 1 || inputCount != 1 || inputVal != "PROJ-777" {
			t.Fatalf("expected 1 select and 1 input ('PROJ-777'), got select=%d input=%d val=%q", selectCount, inputCount, inputVal)
		}
	})

	t.Run("extension_ui_dismiss matches converted follow-up wireID", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-dismiss", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		var calls atomic.Int32
		if first := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-5"]}}}`), domain.DeliveryGuard{
			BeforeWrite: func() error {
				if calls.Add(1) == 2 {
					return errors.New("pre-byte failure")
				}
				return nil
			},
		}); first.State != domain.DeliveryStateNotSent {
			t.Fatalf("first respond = %+v, want NotSent", first)
		}

		piSession := s.(*Session)
		if err := piSession.handleDialogEvent("extension_ui_dismiss", json.RawMessage(`{"id":"ask-other-input"}`)); err != nil {
			t.Fatalf("handleDialogEvent(dismiss): %v", err)
		}
		if cancelledID := receive(t, sink.cancels); cancelledID != dlg.RequestID {
			t.Fatalf("cancelled requestID = %q, want %q", cancelledID, dlg.RequestID)
		}
		if retry := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-5"]}}}`), domain.DeliveryGuard{}); retry.State != domain.DeliveryStateNotSent || retry.ErrorCode != "dialog_not_pending" {
			t.Fatalf("retry after dismiss = %+v, want NotSent(dialog_not_pending)", retry)
		}
	})

	t.Run("partial write error on follow-up input returns uncertain and retires dialog", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-partial", Text: "ask-v2-other"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		// A >64 KiB answer triggers multi-chunk WriteFrameGuarded so canceling ctx in
		// OnWriteStart on step 1 deterministically interrupts after the first bytes were written.
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var starts atomic.Int32
		largeText := strings.Repeat("A", 96*1024)
		body, err := json.Marshal(map[string]any{
			"answers": map[string]any{"value": map[string]any{"answers": []string{largeText}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		res := s.RespondDialog(ctx, dlg.RequestID, body, domain.DeliveryGuard{
			OnWriteStart: func() {
				if starts.Add(1) == 2 {
					cancel()
				}
			},
		})
		if res.State != domain.DeliveryStateUncertain {
			t.Fatalf("partial write on follow-up = %+v, want Uncertain", res)
		}
		if retry := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["retry"]}}}`), domain.DeliveryGuard{}); retry.State != domain.DeliveryStateNotSent || retry.ErrorCode != "dialog_not_pending" {
			t.Fatalf("retry after uncertain follow-up = %+v, want NotSent(dialog_not_pending)", retry)
		}
	})

	t.Run("multi-select failure after step 0 returns uncertain and retires dialog", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-multi-fail", Text: "ask-v2-multi"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		var calls atomic.Int32
		res := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["Alpha","Beta","Extra note"]}}}`), domain.DeliveryGuard{
			BeforeWrite: func() error {
				if calls.Add(1) == 2 {
					return errors.New("guard failed on second multi-select step")
				}
				return nil
			},
		})
		if res.State != domain.DeliveryStateUncertain {
			t.Fatalf("multi-select step 1 failure = %+v, want Uncertain", res)
		}
		if retry := s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["Alpha"]}}}`), domain.DeliveryGuard{}); retry.State != domain.DeliveryStateNotSent || retry.ErrorCode != "dialog_not_pending" {
			t.Fatalf("retry after multi-select uncertain = %+v, want NotSent(dialog_not_pending)", retry)
		}
	})

	t.Run("wait timeout after step 0 returns uncertain and clears waiter", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-timeout", Text: "ask-v2-other-no-followup"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		waitCtx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
		defer cancel()
		res := s.RespondDialog(waitCtx, dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-TIMEOUT"]}}}`), domain.DeliveryGuard{})
		if res.State != domain.DeliveryStateUncertain {
			t.Fatalf("timed-out continuation = %+v, want Uncertain", res)
		}

		piSession := s.(*Session)
		piSession.mu.Lock()
		waiter := piSession.askV2Wait
		_, registered := piSession.dialogs[dlg.RequestID]
		piSession.mu.Unlock()
		if waiter != nil || registered {
			t.Fatalf("expected waiter cleared and dialog removed after timeout, got waiter=%+v registered=%v", waiter, registered)
		}
	})

	t.Run("StopTurn while waiting for follow-up aborts wait as uncertain", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-stop-wait", Text: "ask-v2-other-no-followup"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg := receive(t, sink.dialogs)

		outcomeCh := make(chan domain.DeliveryOutcome, 1)
		go func() {
			outcomeCh <- s.RespondDialog(t.Context(), dlg.RequestID, []byte(`{"answers":{"value":{"answers":["PROJ-STOP"]}}}`), domain.DeliveryGuard{})
		}()

		piSession := s.(*Session)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			piSession.mu.Lock()
			waiting := piSession.askV2Wait != nil
			piSession.mu.Unlock()
			if waiting {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		if err := s.StopTurn(t.Context()); err != nil {
			t.Fatalf("StopTurn: %v", err)
		}
		res := receive(t, outcomeCh)
		if res.State != domain.DeliveryStateUncertain {
			t.Fatalf("StopTurn during continuation = %+v, want Uncertain", res)
		}
	})
}

func TestAttachmentPathAcceptsMetaJSONAndRejectsTraversal(t *testing.T) {
	cwd := t.TempDir()
	got, err := attachmentPath(cwd, "uploads/att-1-report.meta.json")
	if err != nil {
		t.Fatalf("attachmentPath(.meta.json): %v", err)
	}
	want := filepath.Join(cwd, "uploads", "att-1-report.meta.json")
	if got != want {
		t.Fatalf("attachmentPath = %q, want %q", got, want)
	}
	for _, bad := range []string{"uploads/../secret.meta.json", "other/report.meta.json", "uploads/", "uploads/a\\b.meta.json"} {
		if _, err := attachmentPath(cwd, bad); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("attachmentPath(%q) err = %v, want ErrForbidden", bad, err)
		}
	}
}
