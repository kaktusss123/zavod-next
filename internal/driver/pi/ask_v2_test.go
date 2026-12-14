package pi

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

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
		cont, inv, answered := piSession.askV2Cont, piSession.askV2SeenInvocation, piSession.askV2AnsweredAny
		piSession.mu.Unlock()
		if cont != nil || inv != "" || answered {
			t.Fatalf("failed write must not install ask-v2 state: cont=%+v inv=%q answered=%v", cont, inv, answered)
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
		cont, inv, answered := piSession.askV2Cont, piSession.askV2SeenInvocation, piSession.askV2AnsweredAny
		piSession.mu.Unlock()
		if cont != nil || inv != "" || answered {
			t.Fatalf("cancel must not install ask-v2 state: cont=%+v inv=%q answered=%v", cont, inv, answered)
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

	t.Run("unexpected follow-up dialog clears askV2Cont and opens for user", func(t *testing.T) {
		cfg, _ := fakeConfig(t, "")
		sink := newTestSink()
		s := startSession(t, New(cfg), launchSpec(t), sink)

		if got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "ask-unexp", Text: "ask-v2-unexpected-followup"}, domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("send: %+v", got)
		}
		dlg1 := receive(t, sink.dialogs)
		if got := s.RespondDialog(t.Context(), dlg1.RequestID, []byte(`{"answers":{"value":{"answers":["custom"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond: %+v", got)
		}
		dlg2 := receive(t, sink.dialogs)
		piSession := s.(*Session)
		piSession.mu.Lock()
		remainingCont := piSession.askV2Cont
		piSession.mu.Unlock()
		if remainingCont != nil {
			t.Fatalf("unexpected dialog must clear askV2Cont, still got %+v", remainingCont)
		}
		if got := s.RespondDialog(t.Context(), dlg2.RequestID, []byte(`{"answers":{"value":{"answers":["manual"]}}}`), domain.DeliveryGuard{}); got.State != domain.DeliveryStateDelivered {
			t.Fatalf("respond second: %+v", got)
		}
		_, terminal := collectTurnUntilTerminal(t, sink, "ask-unexp")
		if terminal.Status != domain.TurnStatusCompleted {
			t.Fatalf("terminal: %+v", terminal)
		}
	})
}
