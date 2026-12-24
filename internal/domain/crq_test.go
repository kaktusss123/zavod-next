package domain

import (
	"encoding/json"
	"testing"
)

func TestParseGitRemoteURL(t *testing.T) {
	tests := []struct {
		raw      string
		wantHost string
		wantPath string
		wantOK   bool
	}{
		{"https://github.com/kaktusss123/zavod-next.git", "github.com", "kaktusss123/zavod-next", true},
		{"git@github.com:kaktusss123/zavod-next.git", "github.com", "kaktusss123/zavod-next", true},
		{"ssh://git@gitlab.example.com:22/org/platform/service.git", "gitlab.example.com", "org/platform/service", true},
		{"git@gitlab.example.com:org/sub1/sub2/repo.git", "gitlab.example.com", "org/sub1/sub2/repo", true},
		{"https://GitLab.com/org/repo/", "gitlab.com", "org/repo", true},
		{"not-a-url", "", "", false},
		{"https://github.com/only-owner", "", "", false},
	}

	for _, tc := range tests {
		host, path, ok := ParseGitRemoteURL(tc.raw)
		if ok != tc.wantOK || host != tc.wantHost || path != tc.wantPath {
			t.Errorf("ParseGitRemoteURL(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.raw, host, path, ok, tc.wantHost, tc.wantPath, tc.wantOK)
		}
	}
}

func TestExtractChangeRequestRefs(t *testing.T) {
	knownGL := map[string]struct{}{"gitlab.example.com": {}}
	text := `
Created PR: https://github.com/kaktusss123/zavod-next/pull/26/files
Duplicate: https://github.com/kaktusss123/zavod-next/pull/26#discussion_r1
Corporate MR: https://gitlab.example.com/org/platform/demo-kit/-/merge_requests/93/pipelines
Legacy MR: https://gitlab.example.com/org/team/service/merge_requests/42
`
	refs := ExtractChangeRequestRefs(text, nil, knownGL)
	if len(refs) != 3 {
		t.Fatalf("got %d refs, want 3: %+v", len(refs), refs)
	}

	if refs[0].Provider != ForgeProviderGitHub || refs[0].Host != "github.com" || refs[0].RepoPath != "kaktusss123/zavod-next" || refs[0].Number != 26 {
		t.Errorf("unexpected ref[0]: %+v", refs[0])
	}
	if refs[1].Provider != ForgeProviderGitLab || refs[1].Host != "gitlab.example.com" || refs[1].RepoPath != "org/platform/demo-kit" || refs[1].Number != 93 {
		t.Errorf("unexpected ref[1]: %+v", refs[1])
	}
	if refs[2].Provider != ForgeProviderGitLab || refs[2].Host != "gitlab.example.com" || refs[2].RepoPath != "org/team/service" || refs[2].Number != 42 {
		t.Errorf("unexpected ref[2]: %+v", refs[2])
	}
}

func TestNormalizeForgeHost(t *testing.T) {
	got, err := NormalizeForgeHost(ForgeProviderGitHub, "")
	if err != nil || got != "github.com" {
		t.Fatalf("empty github host = (%q, %v)", got, err)
	}
	got, err = NormalizeForgeHost(ForgeProviderGitLab, "https://GitLab.Example.Com/")
	if err != nil || got != "gitlab.example.com" {
		t.Fatalf("url host = (%q, %v)", got, err)
	}
	if _, err := NormalizeForgeHost(ForgeProviderGitLab, "bad host/path"); err == nil {
		t.Fatalf("expected error for invalid host")
	}
}

func TestValidateAndNormalizeForgeConfigAllowsEmptyEnvUnset(t *testing.T) {
	cfg, err := ValidateAndNormalizeForgeConfig(NodeForgeConfig{
		Providers: map[ForgeProvider]ForgeProviderConfig{
			ForgeProviderGitHub: {
				Binary: "/opt/homebrew/bin/gh",
				Env: map[string]string{
					"HTTPS_PROXY": "",
					"NO_PROXY":    "localhost,127.0.0.1",
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	gh := cfg.Providers[ForgeProviderGitHub]
	if gh.Binary != "/opt/homebrew/bin/gh" {
		t.Fatalf("binary = %q", gh.Binary)
	}
	if val, ok := gh.Env["HTTPS_PROXY"]; !ok || val != "" {
		t.Fatalf("expected empty HTTPS_PROXY key to remain present, got (%q, %v)", val, ok)
	}
}

func TestValidateAndNormalizeForgeConfigRejectsDangerousEnvOverrides(t *testing.T) {
	for _, key := range []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PATH", "BASH_ENV", "GIT_SSH_COMMAND", "GIT_CONFIG_PARAMETERS", "EDITOR"} {
		_, err := ValidateAndNormalizeForgeConfig(NodeForgeConfig{
			Providers: map[ForgeProvider]ForgeProviderConfig{
				ForgeProviderGitLab: {
					Env: map[string]string{key: "/tmp/evil"},
				},
			},
		})
		if err == nil {
			t.Fatalf("expected disallowed env override %q to be rejected", key)
		}
	}
}

func TestChangeRequestPeerCompatibility(t *testing.T) {
	for _, state := range []ChangeRequestCIState{ChangeRequestCIStateManual, ChangeRequestCIStateManualClean, ChangeRequestCIStateManualWarning} {
		request := ChangeRequest{CIState: state, Number: 42, CIRunID: "123"}
		data, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var old struct {
			CIState string `json:"ciState"`
		}
		if err := json.Unmarshal(data, &old); err != nil || old.CIState != "pending" {
			t.Fatalf("legacy hub: %s, %v", data, err)
		}
		var current ChangeRequest
		if err := json.Unmarshal(data, &current); err != nil || current != request {
			t.Fatalf("current hub: %+v, %v", current, err)
		}
		if err := json.Unmarshal([]byte(`{"ciState":"pending"}`), &current); err != nil || current.CIState != ChangeRequestCIStatePending {
			t.Fatalf("legacy node: %+v, %v", current, err)
		}
	}
}
