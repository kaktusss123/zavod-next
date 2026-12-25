package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type ForgeProvider string

const (
	ForgeProviderGitHub ForgeProvider = "github"
	ForgeProviderGitLab ForgeProvider = "gitlab"
)

func ParseForgeProvider(raw string) (ForgeProvider, error) {
	switch ForgeProvider(strings.ToLower(strings.TrimSpace(raw))) {
	case ForgeProviderGitHub:
		return ForgeProviderGitHub, nil
	case ForgeProviderGitLab:
		return ForgeProviderGitLab, nil
	default:
		return "", fmt.Errorf("%w: unsupported forge provider %q (expected github or gitlab)", ErrBadRequest, raw)
	}
}

type ChangeRequestState string

const (
	ChangeRequestStateOpen    ChangeRequestState = "open"
	ChangeRequestStateDraft   ChangeRequestState = "draft"
	ChangeRequestStateMerged  ChangeRequestState = "merged"
	ChangeRequestStateClosed  ChangeRequestState = "closed"
	ChangeRequestStateUnknown ChangeRequestState = "unknown"
)

type ChangeRequestCIState string

const (
	ChangeRequestCIStatePassed        ChangeRequestCIState = "passed"
	ChangeRequestCIStateFailed        ChangeRequestCIState = "failed"
	ChangeRequestCIStateRunning       ChangeRequestCIState = "running"
	ChangeRequestCIStatePending       ChangeRequestCIState = "pending"
	ChangeRequestCIStateManual        ChangeRequestCIState = "manual"
	ChangeRequestCIStateManualClean   ChangeRequestCIState = "manual_clean"
	ChangeRequestCIStateManualWarning ChangeRequestCIState = "manual_warning"
	ChangeRequestCIStateCancelled     ChangeRequestCIState = "cancelled"
	ChangeRequestCIStateSkipped       ChangeRequestCIState = "skipped"
	ChangeRequestCIStateNone          ChangeRequestCIState = "none"
	ChangeRequestCIStateUnknown       ChangeRequestCIState = "unknown"
)

func (s ChangeRequestCIState) IsManual() bool {
	switch s {
	case ChangeRequestCIStateManual, ChangeRequestCIStateManualClean, ChangeRequestCIStateManualWarning:
		return true
	default:
		return false
	}
}

func (s ChangeRequestCIState) IsActive() bool {
	return s == ChangeRequestCIStatePending || s == ChangeRequestCIStateRunning || s.IsManual()
}

// WireStates keeps manual waits readable by older hubs and web clients.
func (s ChangeRequestCIState) WireStates() (state, manual ChangeRequestCIState) {
	if s.IsManual() {
		return ChangeRequestCIStatePending, s
	}
	return s, ""
}

type ChangeRequestSource string

const (
	ChangeRequestSourceManual  ChangeRequestSource = "manual"
	ChangeRequestSourceBranch  ChangeRequestSource = "branch"
	ChangeRequestSourceAction  ChangeRequestSource = "action"
	ChangeRequestSourceMessage ChangeRequestSource = "message"
	ChangeRequestSourceEvent   ChangeRequestSource = "event"
)

// AllowsDiscussion permits offering a watch on verified session links (manual,
// user message, confirmed tool action, or attached branch/worktree). Legacy
// unscoped event links remain excluded; only the operator can activate a watch.
func (s ChangeRequestSource) AllowsDiscussion() bool {
	switch s {
	case ChangeRequestSourceManual, ChangeRequestSourceMessage, ChangeRequestSourceAction, ChangeRequestSourceBranch:
		return true
	default:
		return false
	}
}

// Priority ranks the evidence for a link independently of status freshness.
func (s ChangeRequestSource) Priority() int {
	switch s {
	case ChangeRequestSourceManual:
		return 4
	case ChangeRequestSourceBranch:
		return 3
	case ChangeRequestSourceAction:
		return 2
	case ChangeRequestSourceMessage:
		return 1
	default:
		return 0
	}
}

// ChangeRequest represents a tracked GitHub Pull Request or GitLab Merge Request
// linked to a session manually, by branch, or through session activity.
type ChangeRequest struct {
	Provider      ForgeProvider        `json:"provider"`
	Host          string               `json:"host"`
	RepoPath      string               `json:"repoPath"`
	Number        int                  `json:"number"`
	ProjectName   string               `json:"projectName,omitempty"`
	Branch        string               `json:"branch,omitempty"`
	Title         string               `json:"title,omitempty"`
	URL           string               `json:"url"`
	State         ChangeRequestState   `json:"state"`
	CIState       ChangeRequestCIState `json:"ciState"`
	CIURL         string               `json:"ciUrl,omitempty"`
	CIRunID       string               `json:"ciRunId,omitempty"`
	Source        ChangeRequestSource  `json:"source"`
	UpdatedAt     time.Time            `json:"updatedAt"`
	Authoritative bool                 `json:"-"`
}

// Peer RPC and shell snapshots serialize domain requests directly.
type changeRequestFields ChangeRequest

type changeRequestJSON struct {
	changeRequestFields
	Manual ChangeRequestCIState `json:"ciManualState,omitempty"`
}

func (c ChangeRequest) MarshalJSON() ([]byte, error) {
	wire := changeRequestJSON{changeRequestFields: changeRequestFields(c)}
	wire.CIState, wire.Manual = c.CIState.WireStates()
	return json.Marshal(wire)
}

func (c *ChangeRequest) UnmarshalJSON(data []byte) error {
	wire := changeRequestJSON{changeRequestFields: changeRequestFields(*c)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*c = ChangeRequest(wire.changeRequestFields)
	if c.CIState == ChangeRequestCIStatePending && wire.Manual.IsManual() {
		c.CIState = wire.Manual
	}
	return nil
}

// ChangeRequestRef is a normalized reference parsed from text or git metadata.
type ChangeRequestRef struct {
	Provider ForgeProvider
	Host     string
	RepoPath string
	Number   int
	URL      string
}

type ForgeHostStatusKind string

const (
	ForgeHostStatusAuthenticated   ForgeHostStatusKind = "authenticated"
	ForgeHostStatusUnauthenticated ForgeHostStatusKind = "unauthenticated"
	ForgeHostStatusTokenInvalid    ForgeHostStatusKind = "token_invalid"
	ForgeHostStatusNetworkError    ForgeHostStatusKind = "network_error"
	ForgeHostStatusNotInstalled    ForgeHostStatusKind = "not_installed"
)

type ForgeHostStatus struct {
	Host              string              `json:"host"`
	Status            ForgeHostStatusKind `json:"status"`
	Username          string              `json:"username,omitempty"`
	Protocol          string              `json:"protocol,omitempty"`
	DetectedFromRepos bool                `json:"detectedFromRepos,omitempty"`
	Message           string              `json:"message,omitempty"`
	TokenURL          string              `json:"tokenUrl,omitempty"`
}

type ForgeProviderStatus struct {
	Provider     ForgeProvider     `json:"provider"`
	Binary       string            `json:"binary"`
	Installed    bool              `json:"installed"`
	ResolvedPath string            `json:"resolvedPath,omitempty"`
	Version      string            `json:"version,omitempty"`
	InstallHint  string            `json:"installHint,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Hosts        []ForgeHostStatus `json:"hosts"`
}

type NodeForgeStatus struct {
	Providers []ForgeProviderStatus `json:"providers"`
	CheckedAt time.Time             `json:"checkedAt"`
}

// WorkspaceForgeIssue reports an actionable CLI/auth/proxy problem for a host
// referenced by an attached repository in the current session.
type WorkspaceForgeIssue struct {
	Provider    ForgeProvider       `json:"provider"`
	Host        string              `json:"host"`
	ProjectName string              `json:"projectName,omitempty"`
	Status      ForgeHostStatusKind `json:"status"`
	Message     string              `json:"message"`
}

type ForgeProviderConfig struct {
	Binary string            `json:"binary,omitempty"`
	Env    map[string]string `json:"env,omitempty"`
}

type NodeForgeConfig struct {
	Providers map[ForgeProvider]ForgeProviderConfig `json:"providers"`
}

type ForgeAuthLoginCmd struct {
	Provider    ForgeProvider `json:"provider"`
	Host        string        `json:"host"`
	Token       string        `json:"token"`
	GitProtocol string        `json:"gitProtocol,omitempty"`
}

type ForgeAuthLogoutCmd struct {
	Provider ForgeProvider `json:"provider"`
	Host     string        `json:"host"`
}

// GitRemoteRef is a parsed host + owner/repo path from a repository's git remotes.
type GitRemoteRef struct {
	RemoteName string
	Host       string
	RepoPath   string
}

// ForgeClient is the node-local adapter port for gh/glab health, authentication,
// configuration, and PR/MR + CI lookup.
type ForgeClient interface {
	ProbeStatus(ctx context.Context, extraHosts map[ForgeProvider][]string, force bool) (NodeForgeStatus, error)
	CachedStatus() (NodeForgeStatus, bool)
	LoginWithToken(ctx context.Context, cmd ForgeAuthLoginCmd, extraHosts map[ForgeProvider][]string) (NodeForgeStatus, error)
	LogoutHost(ctx context.Context, cmd ForgeAuthLogoutCmd, extraHosts map[ForgeProvider][]string) (NodeForgeStatus, error)
	GetConfig() NodeForgeConfig
	SetConfig(ctx context.Context, cfg NodeForgeConfig, extraHosts map[ForgeProvider][]string) (NodeForgeStatus, error)
	QueryByBranch(ctx context.Context, provider ForgeProvider, host, repoPath, branch string, force bool) ([]ChangeRequest, error)
	QueryByNumber(ctx context.Context, provider ForgeProvider, host, repoPath string, number int, force bool) (*ChangeRequest, error)
	KnownHosts() (githubHosts, gitlabHosts map[string]struct{})
	IsTrustedHost(provider ForgeProvider, host string) bool
}

// ForgeService is the engine-level service exposed via HTTP and Peer RPC.
type ForgeService interface {
	GetForgeStatus(ctx context.Context, force bool) (NodeForgeStatus, error)
	UpdateForgeConfig(ctx context.Context, cfg NodeForgeConfig) (NodeForgeStatus, error)
	LoginForgeHost(ctx context.Context, cmd ForgeAuthLoginCmd) (NodeForgeStatus, error)
	LogoutForgeHost(ctx context.Context, cmd ForgeAuthLogoutCmd) (NodeForgeStatus, error)
	RefreshSessionChangeRequests(ctx context.Context, sessionID string) ([]ChangeRequest, error)
}

var forgeHostnameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,251}[a-z0-9])?(?::[0-9]{1,5})?$`)

// NormalizeForgeHost validates and lowercases a forge hostname (optionally with port).
func NormalizeForgeHost(provider ForgeProvider, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if provider == ForgeProviderGitHub {
			return "github.com", nil
		}
		if provider == ForgeProviderGitLab {
			return "gitlab.com", nil
		}
		return "", fmt.Errorf("%w: host is required", ErrBadRequest)
	}
	// Strip accidental scheme or trailing slash if user pasted https://git.example.com/.
	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil || u.Host == "" {
			return "", fmt.Errorf("%w: invalid forge host %q", ErrBadRequest, raw)
		}
		trimmed = u.Host
	}
	trimmed = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(trimmed)), "/")
	if !forgeHostnameRe.MatchString(trimmed) || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("%w: invalid forge host %q", ErrBadRequest, raw)
	}
	return trimmed, nil
}

// ForgeTokenCreationURL returns a direct browser link for creating a PAT with
// the minimal scopes needed by ZAVOD to inspect PR/MRs and CI status.
func ForgeTokenCreationURL(provider ForgeProvider, host string) string {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		if provider == ForgeProviderGitHub {
			h = "github.com"
		} else {
			h = "gitlab.com"
		}
	}
	switch provider {
	case ForgeProviderGitHub:
		return fmt.Sprintf("https://%s/settings/tokens/new?scopes=repo,read:org&description=ZAVOD", h)
	case ForgeProviderGitLab:
		return fmt.Sprintf("https://%s/-/user_settings/personal_access_tokens?name=ZAVOD&scopes=api,read_repository", h)
	default:
		return ""
	}
}

// ValidateAndNormalizeForgeConfig validates binary paths and environment variable overrides.
// Unlike harness env validation, empty env values are intentionally permitted so users can
// unset an inherited proxy variable (for example HTTPS_PROXY=) for a specific forge CLI.
func ValidateAndNormalizeForgeConfig(cfg NodeForgeConfig) (NodeForgeConfig, error) {
	out := NodeForgeConfig{
		Providers: make(map[ForgeProvider]ForgeProviderConfig, len(cfg.Providers)),
	}
	for rawProv, pcfg := range cfg.Providers {
		prov, err := ParseForgeProvider(string(rawProv))
		if err != nil {
			return NodeForgeConfig{}, err
		}
		bin := strings.TrimSpace(pcfg.Binary)
		if strings.ContainsAny(bin, "\x00\r\n") {
			return NodeForgeConfig{}, fmt.Errorf("%w: invalid binary path for %s", ErrBadRequest, prov)
		}
		env := make(map[string]string, len(pcfg.Env))
		for k, v := range pcfg.Env {
			key := strings.TrimSpace(k)
			if key == "" || !isValidEnvKey(key) {
				return NodeForgeConfig{}, fmt.Errorf("%w: invalid environment variable name %q", ErrBadRequest, k)
			}
			if isDisallowedForgeEnvOverride(key) {
				return NodeForgeConfig{}, fmt.Errorf("%w: disallowed environment variable override %q", ErrBadRequest, key)
			}
			if strings.ContainsAny(v, "\x00\r\n") {
				return NodeForgeConfig{}, fmt.Errorf("%w: invalid environment variable value for %q", ErrBadRequest, key)
			}
			env[key] = v
		}
		out.Providers[prov] = ForgeProviderConfig{
			Binary: bin,
			Env:    env,
		}
	}
	return out, nil
}

// IsDangerousExecEnvKey reports environment variable names that can hijack
// dynamic loader, shell, or git subprocess execution.
func IsDangerousExecEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") || strings.HasPrefix(upper, "GIT_CONFIG_") {
		return true
	}
	switch upper {
	case "BASH_ENV", "ENV", "IFS", "CDPATH", "GIT_SSH_COMMAND", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR":
		return true
	default:
		return false
	}
}

func isDisallowedForgeEnvOverride(key string) bool {
	if IsDangerousExecEnvKey(key) {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "PATH", "EDITOR", "VISUAL", "PAGER", "GH_EDITOR", "GLAB_EDITOR", "BROWSER":
		return true
	default:
		return false
	}
}

func isValidEnvKey(key string) bool {
	if len(key) == 0 || len(key) > 128 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		if i == 0 {
			if !isLetter {
				return false
			}
		} else if !isLetter && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// ParseGitRemoteURL extracts a normalized lowercase host and owner/repo path from
// SSH (SCP-like or ssh://) and HTTP(S) git remote URLs.
func ParseGitRemoteURL(raw string) (host, repoPath string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}

	var parsedHost, parsedPath string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.Host == "" {
			return "", "", false
		}
		if strings.EqualFold(u.Scheme, "ssh") {
			// Corporate GitLab/GitHub SSH remotes often use non-standard ports (e.g. :2222),
			// whereas the forge HTTPS API runs on the bare hostname.
			parsedHost = u.Hostname()
		} else {
			parsedHost = u.Host
		}
		parsedPath = u.Path
	} else if atIdx := strings.IndexByte(s, '@'); atIdx >= 0 {
		// SCP-like syntax: git@github.com:owner/repo.git
		rest := s[atIdx+1:]
		colonIdx := strings.IndexByte(rest, ':')
		if colonIdx <= 0 {
			return "", "", false
		}
		parsedHost = rest[:colonIdx]
		parsedPath = rest[colonIdx+1:]
	} else {
		return "", "", false
	}

	parsedHost = strings.ToLower(strings.TrimSpace(parsedHost))
	// Strip standard SSH port if present in ssh://git@host:22/org/repo.git
	parsedHost = strings.TrimSuffix(parsedHost, ":22")
	parsedPath = strings.Trim(strings.TrimSpace(parsedPath), "/")
	parsedPath = strings.TrimSuffix(parsedPath, ".git")
	parsedPath = strings.Trim(parsedPath, "/")

	if parsedHost == "" || parsedPath == "" || !strings.Contains(parsedPath, "/") {
		return "", "", false
	}
	return parsedHost, parsedPath, true
}

// InferForgeProvider determines whether a git host belongs to GitHub or GitLab.
// Returns empty string when the host cannot be confidently classified.
func InferForgeProvider(host string, knownGitHub, knownGitLab map[string]struct{}) ForgeProvider {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return ""
	}
	if h == "github.com" || strings.HasSuffix(h, ".github.com") {
		return ForgeProviderGitHub
	}
	if _, ok := knownGitHub[h]; ok {
		return ForgeProviderGitHub
	}
	if h == "gitlab.com" || strings.HasSuffix(h, ".gitlab.com") || strings.Contains(h, "gitlab") {
		return ForgeProviderGitLab
	}
	if _, ok := knownGitLab[h]; ok {
		return ForgeProviderGitLab
	}
	return ""
}

// InferForgeProviderForRepo infers the forge provider for a repository remote host,
// treating enterprise git.* hosts as GitLab candidates when not otherwise registered.
func InferForgeProviderForRepo(host string, knownGitHub, knownGitLab map[string]struct{}) ForgeProvider {
	if prov := InferForgeProvider(host, knownGitHub, knownGitLab); prov != "" {
		return prov
	}
	h := strings.ToLower(strings.TrimSpace(host))
	if strings.HasPrefix(h, "git.") {
		return ForgeProviderGitLab
	}
	return ""
}

// ChangeRequestKey returns a canonical case-insensitive deduplication key for a CRQ.
func ChangeRequestKey(provider ForgeProvider, host, repoPath string, number int) string {
	return fmt.Sprintf(
		"%s|%s|%s|%d",
		provider,
		strings.ToLower(strings.TrimSpace(host)),
		strings.ToLower(strings.Trim(strings.TrimSpace(repoPath), "/")),
		number,
	)
}

// IsDefaultBaseBranch reports whether a branch is a standard base branch that should
// not be queried as a PR/MR head branch.
func IsDefaultBaseBranch(branch string) bool {
	switch strings.ToLower(strings.TrimSpace(branch)) {
	case "", "head", "main", "master", "develop", "dev", "trunk":
		return true
	default:
		return false
	}
}

var (
	// Matches https://host/owner/repo/pull/123
	githubPRURLRe = regexp.MustCompile(`https?://([a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-zA-Z0-9._-]+)/([a-zA-Z0-9._-]+)/pull/([0-9]+)(?:[/#?][^\s)\]"'<>]*)?`)
	// Matches https://host/group[/subgroup...]/repo/-/merge_requests/123
	gitlabMRURLRe = regexp.MustCompile(`https?://([a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)+)/-/merge_requests/([0-9]+)(?:[/#?][^\s)\]"'<>]*)?`)
	// Matches legacy https://host/group[/subgroup...]/repo/merge_requests/123
	gitlabLegacyMRURLRe = regexp.MustCompile(`https?://([a-zA-Z0-9.-]+(?::[0-9]+)?)/([a-zA-Z0-9._-]+(?:/[a-zA-Z0-9._-]+)+)/merge_requests/([0-9]+)(?:[/#?][^\s)\]"'<>]*)?`)
)

// ExtractChangeRequestRefs scans free-form text (tool outputs, commands, assistant/user messages)
// for GitHub PR and GitLab MR URLs and returns deduplicated normalized references.
func ExtractChangeRequestRefs(text string, knownGitHub, knownGitLab map[string]struct{}) []ChangeRequestRef {
	if !strings.Contains(text, "http://") && !strings.Contains(text, "https://") {
		return nil
	}
	seen := make(map[string]struct{})
	var out []ChangeRequestRef

	add := func(ref ChangeRequestRef) {
		key := ChangeRequestKey(ref.Provider, ref.Host, ref.RepoPath, ref.Number)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, ref)
	}

	for _, m := range githubPRURLRe.FindAllStringSubmatch(text, -1) {
		host := strings.ToLower(m[1])
		// Accept github.com, any known GitHub Enterprise host, or any non-GitLab host using /pull/<n>.
		if _, isGL := knownGitLab[host]; isGL || strings.Contains(host, "gitlab") {
			continue
		}
		num, err := strconv.Atoi(m[4])
		if err != nil || num <= 0 {
			continue
		}
		repoPath := m[2] + "/" + m[3]
		scheme := "https"
		if strings.HasPrefix(strings.ToLower(m[0]), "http://") {
			scheme = "http"
		}
		add(ChangeRequestRef{
			Provider: ForgeProviderGitHub,
			Host:     host,
			RepoPath: repoPath,
			Number:   num,
			URL:      fmt.Sprintf("%s://%s/%s/pull/%d", scheme, host, repoPath, num),
		})
	}

	for _, m := range gitlabMRURLRe.FindAllStringSubmatch(text, -1) {
		host := strings.ToLower(m[1])
		if host == "github.com" {
			continue
		}
		if _, isGH := knownGitHub[host]; isGH {
			continue
		}
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			continue
		}
		repoPath := strings.Trim(m[2], "/")
		scheme := "https"
		if strings.HasPrefix(strings.ToLower(m[0]), "http://") {
			scheme = "http"
		}
		add(ChangeRequestRef{
			Provider: ForgeProviderGitLab,
			Host:     host,
			RepoPath: repoPath,
			Number:   num,
			URL:      fmt.Sprintf("%s://%s/%s/-/merge_requests/%d", scheme, host, repoPath, num),
		})
	}

	for _, m := range gitlabLegacyMRURLRe.FindAllStringSubmatch(text, -1) {
		host := strings.ToLower(m[1])
		repoPath := strings.Trim(m[2], "/")
		if strings.HasSuffix(repoPath, "/-") {
			// Already captured by gitlabMRURLRe.
			continue
		}
		if InferForgeProvider(host, knownGitHub, knownGitLab) != ForgeProviderGitLab {
			continue
		}
		num, err := strconv.Atoi(m[3])
		if err != nil || num <= 0 {
			continue
		}
		scheme := "https"
		if strings.HasPrefix(strings.ToLower(m[0]), "http://") {
			scheme = "http"
		}
		add(ChangeRequestRef{
			Provider: ForgeProviderGitLab,
			Host:     host,
			RepoPath: repoPath,
			Number:   num,
			URL:      fmt.Sprintf("%s://%s/%s/-/merge_requests/%d", scheme, host, repoPath, num),
		})
	}

	return out
}
