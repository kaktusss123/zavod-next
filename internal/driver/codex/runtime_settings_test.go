package codex

import (
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestExecutionSettingsFromTurnStart(t *testing.T) {
	cases := []struct {
		name  string
		spec  domain.LaunchSpec
		model string
		want  *domain.ExecutionSettings
	}{
		{"default omits override", domain.LaunchSpec{WorkspaceDir: "/repo"}, "", nil},
		{"on-request", domain.LaunchSpec{WorkspaceDir: "/repo", PermissionMode: "on-request"}, "", &domain.ExecutionSettings{PermissionMode: "on-request"}},
		{"auto", domain.LaunchSpec{WorkspaceDir: "/repo", PermissionMode: "auto"}, "", &domain.ExecutionSettings{PermissionMode: "auto"}},
		{"full-access", domain.LaunchSpec{WorkspaceDir: "/repo", ThinkingLevel: "high", PermissionMode: "full-access"}, "gpt-5.4", &domain.ExecutionSettings{ModelID: "gpt-5.4", ThinkingLevel: "high", PermissionMode: "never"}},
		{"service-tier-priority", domain.LaunchSpec{WorkspaceDir: "/repo", ThinkingLevel: "medium", ServiceTier: "priority", PermissionMode: "on-request"}, "gpt-6.2-sol", &domain.ExecutionSettings{ModelID: "gpt-6.2-sol", ThinkingLevel: "medium", ServiceTier: "priority", PermissionMode: "on-request"}},
		{"service-tier-default", domain.LaunchSpec{WorkspaceDir: "/repo", ServiceTier: "default"}, "", &domain.ExecutionSettings{ServiceTier: "default"}},
		{"readonly", domain.LaunchSpec{WorkspaceDir: "/repo", PermissionMode: "readonly"}, "", &domain.ExecutionSettings{PermissionMode: "read-only"}},
		{"untrusted", domain.LaunchSpec{WorkspaceDir: "/repo", PermissionMode: "untrusted"}, "", &domain.ExecutionSettings{PermissionMode: "untrusted"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := executionSettingsFromTurnStart(newTurnStartParams(tc.spec, nil, "thr-1", "", tc.model))
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestParseThreadSettings(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want *domain.ExecutionSettings
	}{
		{"valid+unknown", `{"model":"gpt-5.4","effort":"high","approvalPolicy":"on-request","sandboxPolicy":{"type":"workspaceWrite","networkAccess":false},"extra":{"nested":true}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", ThinkingLevel: "high", PermissionMode: "on-request"}},
		{"service-tier", `{"model":"gpt-6.2-sol","effort":"high","serviceTier":"ultrafast","approvalPolicy":"on-request","approvalsReviewer":"auto_review","sandboxPolicy":{"type":"workspaceWrite","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-6.2-sol", ThinkingLevel: "high", ServiceTier: "ultrafast", PermissionMode: "auto"}},
		{"service-tier-default", `{"serviceTier":"default"}`, &domain.ExecutionSettings{ServiceTier: "default"}},
		{"on-request+user", `{"model":"gpt-5.4","approvalPolicy":"on-request","approvalsReviewer":"user","sandboxPolicy":{"type":"workspaceWrite","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "on-request"}},
		{"auto-review", `{"model":"gpt-5.4","approvalPolicy":"on-request","approvalsReviewer":"auto_review","sandboxPolicy":{"type":"workspaceWrite","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "auto"}},
		{"guardian-subagent", `{"model":"gpt-5.4","approvalPolicy":"on-request","approvalsReviewer":"guardian_subagent","sandboxPolicy":{"type":"workspaceWrite","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "auto"}},
		{"read-only+on-request", `{"model":"gpt-5.4","approvalPolicy":"on-request","approvalsReviewer":"user","sandboxPolicy":{"type":"readOnly","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "read-only"}},
		{"read-only+untrusted", `{"model":"gpt-5.4","approvalPolicy":"untrusted","sandboxPolicy":{"type":"readOnly","networkAccess":false}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", PermissionMode: "read-only"}},
		{"approval-only", `{"model":"gpt-5.4","approvalPolicy":"never"}`, &domain.ExecutionSettings{ModelID: "gpt-5.4"}},
		{"sandbox-only", `{"model":"gpt-5.4","sandboxPolicy":{"type":"dangerFullAccess"}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4"}},
		{"mismatched-policy", `{"approvalPolicy":"never","sandboxPolicy":{"type":"workspaceWrite"}}`, nil},
		{"workspaceWrite+network", `{"model":"gpt-5.4","approvalPolicy":"on-request","sandboxPolicy":{"type":"workspaceWrite","networkAccess":true}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4"}},
		{"structured-approval", `{"model":"gpt-5.4","effort":"medium","approvalPolicy":{"reject":{"sandbox":true}},"sandboxPolicy":{"type":"workspaceWrite"}}`, &domain.ExecutionSettings{ModelID: "gpt-5.4", ThinkingLevel: "medium"}},
		{"empty", `{}`, nil},
		{"null", `null`, nil},
		{"invalid-field", `{"model":123}`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseThreadSettings(json.RawMessage(tc.raw))
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSessionObservedSettingsScopeAndReplacement(t *testing.T) {
	spec := domain.LaunchSpec{Harness: HarnessName, ModelID: "gpt-5.4", ThinkingLevel: "medium", PermissionMode: "on-request"}
	sess := newSession(Config{}, spec, nil)

	// Spec fallback without confirmed model produces no observed/scope.
	sess.setNativeThread("thr-root", spec.ModelID)
	if rs := sess.rootRuntimeSettings(&domain.ExecutionSettings{ModelID: spec.ModelID, PermissionMode: "on-request"}); rs.Observed != nil || rs.Scope != "" {
		t.Fatalf("spec fallback produced observed/scope: %+v", rs)
	}

	// Pre-registration notifications and seeds are ignored and never picked up after registration.
	sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(`{"threadId":"thr-early","threadSettings":{"model":"gpt-5.4","effort":"high"}}`))
	sess.seedObservedThreadModel("thr-early", "gpt-5.4")
	sess.streamByThread["thr-early"] = "thr-early"
	if sess.childRuntimeSettings("thr-early") != nil {
		t.Fatalf("pre-registration update leaked after registration: %+v", sess.childRuntimeSettings("thr-early"))
	}
	// Seed applies to a registered thread when no observation exists yet.
	sess.seedObservedThreadModel("thr-early", "gpt-5.4")
	if earlyRS := sess.childRuntimeSettings("thr-early"); earlyRS == nil || earlyRS.Scope != domain.RuntimeSettingsScopeThread ||
		earlyRS.Observed == nil || *earlyRS.Observed != (domain.ExecutionSettings{ModelID: "gpt-5.4"}) {
		t.Fatalf("registered seed did not apply: %+v", earlyRS)
	}

	// Thread ID matching is exact; padded or unknown IDs are ignored.
	sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(`{"threadId":" thr-root ","threadSettings":{"model":"gpt-5.4"}}`))
	sess.seedObservedThreadModel(" thr-root ", "gpt-5.4")
	if rs := sess.rootRuntimeSettings(nil); rs.Observed != nil || rs.Scope != "" {
		t.Fatalf("whitespace-padded threadId matched root: %+v", rs)
	}
	if _, exists := sess.threadObserved[" thr-root "]; exists {
		t.Fatalf("unregistered padded threadId stored in threadObserved")
	}

	// Child settings do not leak to root; child never inherits parent Launch/Sent.
	sess.streamByThread["thr-child"] = "thr-child"
	sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(`{"threadId":"thr-child","threadSettings":{"model":"gpt-5.3-codex","effort":"low"}}`))
	if rs := sess.rootRuntimeSettings(nil); rs.Observed != nil || rs.Scope != "" {
		t.Fatalf("child update leaked into root: %+v", rs)
	}
	if childRS := sess.childRuntimeSettings("thr-child"); childRS == nil || childRS.Launch != nil || childRS.Sent != nil ||
		childRS.Scope != domain.RuntimeSettingsScopeThread || childRS.Observed == nil ||
		*childRS.Observed != (domain.ExecutionSettings{ModelID: "gpt-5.3-codex", ThinkingLevel: "low"}) {
		t.Fatalf("unexpected child runtime settings: %+v", childRS)
	}
	if sess.childRuntimeSettings("thr-unknown") != nil {
		t.Fatalf("expected nil for unobserved child")
	}

	// Replacement drops stale fields; empty, null, or invalid threadSettings clears stale observed/scope
	// and blocks a later seed from reinstating an older model.
	setFull := json.RawMessage(`{"threadId":"thr-root","threadSettings":{"model":"gpt-5.4","effort":"high","approvalPolicy":"never","sandboxPolicy":{"type":"dangerFullAccess"}}}`)
	sess.onThreadSettingsUpdated(t.Context(), setFull)
	sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(`{"threadId":"thr-root","threadSettings":{"model":"gpt-5.4-mini"}}`))
	if rs := sess.rootRuntimeSettings(nil); rs.Scope != domain.RuntimeSettingsScopeThread || rs.Observed == nil || *rs.Observed != (domain.ExecutionSettings{ModelID: "gpt-5.4-mini"}) {
		t.Fatalf("replacement kept stale fields: %+v", rs)
	}
	for _, clearMsg := range []string{
		`{"threadId":"thr-root","threadSettings":{}}`,
		`{"threadId":"thr-root","threadSettings":null}`,
		`{"threadId":"thr-root","threadSettings":{"model":123}}`,
	} {
		sess.onThreadSettingsUpdated(t.Context(), setFull)
		sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(clearMsg))
		sess.seedObservedThreadModel("thr-root", "gpt-5.4")
		if rs := sess.rootRuntimeSettings(nil); rs.Observed != nil || rs.Scope != "" {
			t.Fatalf("update %s failed to clear stale snapshot or allowed stale seed: %+v", clearMsg, rs)
		}
	}
}

func TestThreadSettingsUpdatedPropagatesToSubagentStream(t *testing.T) {
	sink := &localEventSink{}
	sess := newSession(Config{}, domain.LaunchSpec{
		SessionID: "sess-1",
		Harness:   HarnessName,
	}, sink)
	sess.setNativeThread("thr-root", "gpt-5.4")
	sess.registerSubagentStream(t.Context(), "thr-sub", "root", "tc-1", "Reviewer", "gpt-5.4-mini", "", domain.StreamStatusRunning)
	sess.onThreadSettingsUpdated(t.Context(), json.RawMessage(`{"threadId":"thr-sub","threadSettings":{"model":"gpt-5.4","effort":"xhigh"}}`))

	sink.mu.Lock()
	upserted := append([]domain.Stream(nil), sink.streams...)
	sink.mu.Unlock()
	if len(upserted) < 2 {
		t.Fatalf("expected subagent stream upsert after thread settings update, got %d", len(upserted))
	}
	last := upserted[len(upserted)-1]
	if last.ID != "thr-sub" || last.ModelID != "gpt-5.4" || last.ThinkingLevel != "xhigh" {
		t.Fatalf("last subagent stream = %+v, want model=gpt-5.4 thinking=xhigh", last)
	}
}
