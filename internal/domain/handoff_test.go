package domain

import "testing"

func TestResolveHandoffPermissionModeNonEscalating(t *testing.T) {
	t.Parallel()

	agyCaps := Capabilities{
		Harness:               "agy",
		PermissionModes:       []string{"default", "accept-edits", "auto", "plan", PermissionModeZavodAutoApprove},
		DefaultPermissionMode: "accept-edits",
		PermissionModeKinds: map[string]PermissionModeKind{
			"default":                      PermissionModeKindManual,
			"accept-edits":                 PermissionModeKindAcceptEdits,
			"auto":                         PermissionModeKindAutomatic,
			"plan":                         PermissionModeKindPlan,
			PermissionModeZavodAutoApprove: PermissionModeKindZavodAutoApprove,
		},
	}
	codexCaps := Capabilities{
		Harness:               "codex",
		PermissionModes:       []string{"read-only", "on-request", "auto", "never"},
		DefaultPermissionMode: "on-request",
		PermissionModeKinds: map[string]PermissionModeKind{
			"read-only":  PermissionModeKindReadOnly,
			"on-request": PermissionModeKindWorkspaceOnRequest,
			"auto":       PermissionModeKindAutomatic,
			"never":      PermissionModeKindUnrestricted,
		},
	}
	piCaps := Capabilities{
		Harness: "pi",
	}

	cases := []struct {
		name      string
		requested string
		source    string
		srcCaps   Capabilities
		dstCaps   Capabilities
		want      string
	}{
		{
			name:      "explicit supported target mode wins",
			requested: "never",
			source:    "plan",
			srcCaps:   agyCaps,
			dstCaps:   codexCaps,
			want:      "never",
		},
		{
			name:    "agy plan maps to codex read-only without escalation",
			source:  "plan",
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "read-only",
		},
		{
			name:    "agy manual maps to codex read-only rather than escalating to on-request",
			source:  "default",
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "read-only",
		},
		{
			name:    "agy accept-edits maps to codex read-only rather than escalating to on-request",
			source:  "accept-edits",
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "read-only",
		},
		{
			name:    "agy automatic matches codex automatic",
			source:  "auto",
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "auto",
		},
		{
			name:    "agy zavod-auto-approve steps down to codex auto instead of unrestricted",
			source:  PermissionModeZavodAutoApprove,
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "auto",
		},
		{
			name:    "codex read-only maps to agy plan",
			source:  "read-only",
			srcCaps: codexCaps,
			dstCaps: agyCaps,
			want:    "plan",
		},
		{
			name:    "codex on-request maps to agy accept-edits",
			source:  "on-request",
			srcCaps: codexCaps,
			dstCaps: agyCaps,
			want:    "accept-edits",
		},
		{
			name:    "codex auto matches agy auto",
			source:  "auto",
			srcCaps: codexCaps,
			dstCaps: agyCaps,
			want:    "auto",
		},
		{
			name:    "codex unrestricted steps down to agy auto without auto-opting into zavod-auto-approve",
			source:  "never",
			srcCaps: codexCaps,
			dstCaps: agyCaps,
			want:    "auto",
		},
		{
			name:      "unsupported requested mode falls back via source mode mapping",
			requested: "bogus-mode",
			source:    "read-only",
			srcCaps:   codexCaps,
			dstCaps:   agyCaps,
			want:      "plan",
		},
		{
			name:    "unknown source mode falls back to target default",
			source:  "",
			srcCaps: agyCaps,
			dstCaps: codexCaps,
			want:    "on-request",
		},
		{
			name:    "target without permission modes returns empty",
			source:  "auto",
			srcCaps: codexCaps,
			dstCaps: piCaps,
			want:    "",
		},
		{
			name:    "target with only modes more permissive than source picks strictest ranked mode instead of default",
			source:  "plan",
			srcCaps: agyCaps,
			dstCaps: Capabilities{
				Harness:               "permissive-target",
				PermissionModes:       []string{"auto", "on-request", "never"},
				DefaultPermissionMode: "auto",
				PermissionModeKinds: map[string]PermissionModeKind{
					"auto":       PermissionModeKindAutomatic,
					"on-request": PermissionModeKindWorkspaceOnRequest,
					"never":      PermissionModeKindUnrestricted,
				},
			},
			want: "on-request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ResolveHandoffPermissionMode(tc.requested, tc.source, tc.srcCaps, tc.dstCaps)
			if got != tc.want {
				t.Fatalf("ResolveHandoffPermissionMode(%q, %q) = %q, want %q", tc.requested, tc.source, got, tc.want)
			}
		})
	}
}

func TestPermissionModeExceeds(t *testing.T) {
	t.Parallel()

	agyCaps := Capabilities{
		Harness:               "agy",
		PermissionModes:       []string{"plan", "default", "accept-edits", "auto", PermissionModeZavodAutoApprove},
		DefaultPermissionMode: "default",
		PermissionModeKinds: map[string]PermissionModeKind{
			"plan":                         PermissionModeKindPlan,
			"default":                      PermissionModeKindManual,
			"accept-edits":                 PermissionModeKindAcceptEdits,
			"auto":                         PermissionModeKindAutomatic,
			PermissionModeZavodAutoApprove: PermissionModeKindZavodAutoApprove,
		},
	}
	codexCaps := Capabilities{
		Harness:               "codex",
		PermissionModes:       []string{"read-only", "on-request", "auto", "never"},
		DefaultPermissionMode: "on-request",
		PermissionModeKinds: map[string]PermissionModeKind{
			"read-only":  PermissionModeKindReadOnly,
			"on-request": PermissionModeKindWorkspaceOnRequest,
			"auto":       PermissionModeKindAutomatic,
			"never":      PermissionModeKindUnrestricted,
		},
	}
	codexNoDefaultCaps := Capabilities{
		Harness:               "codex",
		PermissionModes:       []string{"read-only", "on-request", "auto", "never"},
		DefaultPermissionMode: "",
		PermissionModeKinds:   codexCaps.PermissionModeKinds,
	}
	piCaps := Capabilities{Harness: "pi"}

	cases := []struct {
		name    string
		target  string
		dstCaps Capabilities
		source  string
		srcCaps Capabilities
		want    bool
	}{
		{"same mode allowed", "on-request", codexCaps, "on-request", codexCaps, false},
		{"more restrictive mode allowed", "read-only", codexCaps, "on-request", codexCaps, false},
		{"read-only to on-request blocked", "on-request", codexCaps, "read-only", codexCaps, true},
		{"read-only omitting target uses default and is blocked", "", codexCaps, "read-only", codexCaps, true},
		{"read-only omitting target with empty default fails closed", "", codexNoDefaultCaps, "read-only", codexNoDefaultCaps, true},
		{"read-only to full-access alias blocked", "full-access", codexCaps, "read-only", codexCaps, true},
		{"read-only to uppercase AUTO blocked", "AUTO", codexCaps, "read-only", codexCaps, true},
		{"read-only to workspace-write alias blocked", "workspace-write", codexCaps, "read-only", codexCaps, true},
		{"legacy readonly caller to on-request blocked", "on-request", codexCaps, "readonly", codexCaps, true},
		{"on-request to never blocked", "never", codexCaps, "on-request", codexCaps, true},
		{"auto to zavod-auto-approve blocked", PermissionModeZavodAutoApprove, agyCaps, "auto", agyCaps, true},
		{"zavod-auto-approve to zavod-auto-approve allowed", PermissionModeZavodAutoApprove, agyCaps, PermissionModeZavodAutoApprove, agyCaps, false},
		{"read-only to unprompted pi blocked", "", piCaps, "read-only", codexCaps, true},
		{"read-only to pi with explicit read-only blocked", "read-only", piCaps, "read-only", codexCaps, true},
		{"on-request to pi with explicit plan blocked", "plan", piCaps, "on-request", codexCaps, true},
		{"default agy to unprompted pi blocked", "", piCaps, "default", agyCaps, true},
		{"on-request to unprompted pi blocked", "", piCaps, "on-request", codexCaps, true},
		{"unknown default codex to unprompted pi blocked", "", piCaps, "", codexNoDefaultCaps, true},
		{"unrestricted never to pi allowed", "", piCaps, "never", codexCaps, false},
		{"pi to pi allowed", "", piCaps, "", piCaps, false},
		{"agy default to unprobed codex blocked", "", Capabilities{Harness: "codex"}, "default", agyCaps, true},
		{"read-only to unprobed codex with explicit plan blocked", "plan", Capabilities{Harness: "codex"}, "read-only", codexCaps, true},
		{"probed empty-default codex to unprobed remote codex blocked", "", Capabilities{Harness: "codex", Availability: HarnessUnavailable}, "", codexNoDefaultCaps, true},
		{"unverified agy to unverified remote agy blocked", "", Capabilities{Harness: "agy", Availability: HarnessUnverified}, "", Capabilities{Harness: "agy", Availability: HarnessUnverified}, true},
		{"literal never blocked even when kinds missing", "never", Capabilities{Harness: "codex"}, "workspace", Capabilities{Harness: "codex"}, true},
		{"unrecognized explicit mode on unprobed harness fails closed", "custom-exec", Capabilities{Harness: "codex"}, "read-only", Capabilities{Harness: "codex"}, true},
		{"same literal mode on same custom harness allowed", "workspace", Capabilities{Harness: "codex", PermissionModes: []string{"read-only", "workspace", "full"}}, "workspace", Capabilities{Harness: "codex", PermissionModes: []string{"read-only", "workspace", "full"}}, false},
		{"downgrade to read-only from custom mode allowed", "read-only", Capabilities{Harness: "codex", PermissionModes: []string{"read-only", "workspace", "full"}}, "workspace", Capabilities{Harness: "codex", PermissionModes: []string{"read-only", "workspace", "full"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := PermissionModeExceeds(tc.target, tc.dstCaps, tc.source, tc.srcCaps); got != tc.want {
				t.Fatalf("PermissionModeExceeds(%q, %q) = %v, want %v", tc.target, tc.source, got, tc.want)
			}
		})
	}
}
