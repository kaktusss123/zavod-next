package domain

import (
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
		{"ssh://git@git.sbercloud.tech:22/dp/platform/trino-helm.git", "git.sbercloud.tech", "dp/platform/trino-helm", true},
		{"git@git.sbercloud.tech:dp/sub1/sub2/repo.git", "git.sbercloud.tech", "dp/sub1/sub2/repo", true},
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
	knownGL := map[string]struct{}{"git.sbercloud.tech": {}}
	text := `
Created PR: https://github.com/kaktusss123/zavod-next/pull/26/files
Duplicate: https://github.com/kaktusss123/zavod-next/pull/26#discussion_r1
Corporate MR: https://git.sbercloud.tech/dp/platform/agent-kit/-/merge_requests/93/pipelines
Legacy MR: https://git.sbercloud.tech/dp/team/service/merge_requests/42
`
	refs := ExtractChangeRequestRefs(text, nil, knownGL)
	if len(refs) != 3 {
		t.Fatalf("got %d refs, want 3: %+v", len(refs), refs)
	}

	if refs[0].Provider != ForgeProviderGitHub || refs[0].Host != "github.com" || refs[0].RepoPath != "kaktusss123/zavod-next" || refs[0].Number != 26 {
		t.Errorf("unexpected ref[0]: %+v", refs[0])
	}
	if refs[1].Provider != ForgeProviderGitLab || refs[1].Host != "git.sbercloud.tech" || refs[1].RepoPath != "dp/platform/agent-kit" || refs[1].Number != 93 {
		t.Errorf("unexpected ref[1]: %+v", refs[1])
	}
	if refs[2].Provider != ForgeProviderGitLab || refs[2].Host != "git.sbercloud.tech" || refs[2].RepoPath != "dp/team/service" || refs[2].Number != 42 {
		t.Errorf("unexpected ref[2]: %+v", refs[2])
	}
}

func TestNormalizeForgeHost(t *testing.T) {
	got, err := NormalizeForgeHost(ForgeProviderGitHub, "")
	if err != nil || got != "github.com" {
		t.Fatalf("empty github host = (%q, %v)", got, err)
	}
	got, err = NormalizeForgeHost(ForgeProviderGitLab, "https://Git.Sbercloud.Tech/")
	if err != nil || got != "git.sbercloud.tech" {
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
