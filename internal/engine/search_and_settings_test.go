package engine

import (
	"encoding/json"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestMatchPermissionDialogAgainstRules(t *testing.T) {
	rules := domain.HarnessPermissionRules{
		Allow: []string{"git status*", "read(*)"},
		Deny:  []string{"rm -rf*", "git status --force*"},
	}

	t.Run("codex command approval with mixed string and object availableDecisions", func(t *testing.T) {
		payload := json.RawMessage(`{
			"command": "git status --short",
			"availableDecisions": ["accept", "acceptForSession", "decline", {"acceptWithExecpolicyAmendment": {"execpolicy_amendment": ["git", "status"]}}]
		}`)
		decision, rule := matchPermissionDialogAgainstRules(payload, rules)
		if decision != "accept" || rule != "git status*" {
			t.Fatalf("got (%q, %q), want (accept, git status*)", decision, rule)
		}
	})

	t.Run("deny rule overrides allow rule on codex payload", func(t *testing.T) {
		payload := json.RawMessage(`{
			"command": "git status --force",
			"availableDecisions": ["accept", "decline", "cancel"]
		}`)
		decision, rule := matchPermissionDialogAgainstRules(payload, rules)
		if decision != "decline" || rule != "git status --force*" {
			t.Fatalf("got (%q, %q), want (decline, git status --force*)", decision, rule)
		}
	})

	t.Run("agy permission dialog extracts toolCall.rawInput and maps to approved/denied", func(t *testing.T) {
		payload := json.RawMessage(`{
			"title": "Run shell command",
			"toolCall": {
				"kind": "execute",
				"title": "Delete folder",
				"rawInput": {"command": "rm -rf /tmp/test"}
			},
			"availableDecisions": ["approved", "denied", "cancel"]
		}`)
		decision, rule := matchPermissionDialogAgainstRules(payload, rules)
		if decision != "denied" || rule != "rm -rf*" {
			t.Fatalf("got (%q, %q), want (denied, rm -rf*)", decision, rule)
		}
	})

	t.Run("returns empty when matched verdict has no compatible availableDecision", func(t *testing.T) {
		payload := json.RawMessage(`{
			"command": "git status",
			"availableDecisions": ["decline", "cancel"]
		}`)
		decision, rule := matchPermissionDialogAgainstRules(payload, rules)
		if decision != "" || rule != "" {
			t.Fatalf("got (%q, %q), want empty when allow option unavailable", decision, rule)
		}
	})
}
