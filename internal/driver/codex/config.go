package codex

import (
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	HarnessName = "codex"

	defaultBinaryPath               = "codex"
	defaultClientName               = "zavod"
	defaultClientTitle              = "ZAVOD"
	defaultClientVersion            = "0.1.0"
	defaultInitTimeout              = 15 * time.Second
	defaultInterruptTimeout         = 5 * time.Second
	defaultLateResponseTimeout      = 5 * time.Minute
	defaultCloseGrace               = 500 * time.Millisecond
	defaultModelListTimeout         = 5 * time.Second
	defaultQuotaTimeout             = 15 * time.Second
	defaultModelListCacheTTL        = 5 * time.Minute
	defaultModelListFailureCooldown = 15 * time.Second
)

// Config configures the Codex app-server driver.
type Config struct {
	// ShareAppServer opts single-project sessions into one process per compatible launch.
	ShareAppServer bool

	// BinaryPath overrides the codex CLI executable path (defaults to "codex").
	BinaryPath string

	// BaseArgs overrides the default subcommand arguments (["app-server", "--stdio"]).
	// Leave nil for production codex app-server; set explicitly in tests (e.g. fake-CLI).
	BaseArgs []string

	// ExtraArgs are appended after BaseArgs on every launch.
	ExtraArgs []string

	// ExtraEnv injects additional environment variables into the scrubbed child env.
	ExtraEnv map[string]string

	// MaxFrameBytes bounds NDJSON frames on stdin/stdout (defaults to 4 MiB).
	MaxFrameBytes int

	// CloseGrace sets SIGTERM -> SIGKILL grace period (defaults to 500ms).
	CloseGrace time.Duration

	// InitTimeout bounds the initialize + thread/start|resume handshake (defaults to 15s).
	InitTimeout time.Duration

	// InterruptTimeout bounds how long StopTurn waits for a pending turnId before
	// escalating to closing the process (defaults to 5s).
	InterruptTimeout time.Duration

	// LateResponseTimeout bounds background observation of a fully written turn/start
	// or turn/steer RPC after its turn ends and the caller's context has ended (defaults to 5m).
	LateResponseTimeout time.Duration

	// ClientName, ClientTitle, and ClientVersion identify the client in initialize.
	ClientName    string
	ClientTitle   string
	ClientVersion string

	// Models optionally overrides the static capability catalog reported by Capabilities().
	// When non-empty, Capabilities returns a copy without querying codex app-server.
	Models []domain.ModelInfo

	// ModelListTimeout bounds dynamic model/list discovery (defaults to 5s).
	ModelListTimeout time.Duration

	// QuotaTimeout bounds account/rateLimits/read quota probing (defaults to 15s).
	QuotaTimeout time.Duration

	// ModelListCacheTTL caches successful model/list results (defaults to 5m).
	ModelListCacheTTL time.Duration

	// ModelListFailureCooldown throttles retries after a failed model/list probe (defaults to 15s).
	ModelListFailureCooldown time.Duration
}

func (c Config) withDefaults() Config {
	if c.BinaryPath == "" {
		c.BinaryPath = defaultBinaryPath
	}
	if c.BaseArgs == nil {
		c.BaseArgs = []string{"app-server", "--stdio"}
	}
	if c.CloseGrace <= 0 {
		c.CloseGrace = defaultCloseGrace
	}
	if c.InitTimeout <= 0 {
		c.InitTimeout = defaultInitTimeout
	}
	if c.InterruptTimeout <= 0 {
		c.InterruptTimeout = defaultInterruptTimeout
	}
	if c.LateResponseTimeout <= 0 {
		c.LateResponseTimeout = defaultLateResponseTimeout
	}
	if c.ModelListTimeout <= 0 {
		c.ModelListTimeout = defaultModelListTimeout
	}
	if c.QuotaTimeout <= 0 {
		c.QuotaTimeout = defaultQuotaTimeout
	}
	if c.ModelListCacheTTL <= 0 {
		c.ModelListCacheTTL = defaultModelListCacheTTL
	}
	if c.ModelListFailureCooldown <= 0 {
		c.ModelListFailureCooldown = defaultModelListFailureCooldown
	}
	if c.ClientName == "" {
		c.ClientName = defaultClientName
	}
	if c.ClientTitle == "" {
		c.ClientTitle = defaultClientTitle
	}
	if c.ClientVersion == "" {
		c.ClientVersion = defaultClientVersion
	}
	return c
}

func (c Config) commandArgs() []string {
	args := make([]string, 0, len(c.BaseArgs)+len(c.ExtraArgs))
	args = append(args, c.BaseArgs...)
	args = append(args, c.ExtraArgs...)
	return args
}

// DefaultModels returns the default Codex model list advertised in Capabilities.
func DefaultModels() []domain.ModelInfo {
	levels := []string{"low", "medium", "high", "xhigh"}
	return []domain.ModelInfo{
		{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "gpt-5.3-codex", DisplayName: "GPT-5.3 Codex", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "gpt-5.2-codex", DisplayName: "GPT-5.2 Codex", ThinkingLevels: append([]string(nil), levels...)},
		{ID: "o3", DisplayName: "o3", ThinkingLevels: []string{"low", "medium", "high"}},
	}
}

// DefaultPermissionModes returns the Codex AskForApproval modes advertised in Capabilities.
func DefaultPermissionModes() []string {
	return []string{"on-request", "untrusted", "never"}
}

// DefaultPermissionModeKinds returns semantic kinds for the Codex modes
// advertised in Capabilities, matching resolveApprovalAndSandbox.
func DefaultPermissionModeKinds() map[string]domain.PermissionModeKind {
	return map[string]domain.PermissionModeKind{
		"on-request": domain.PermissionModeKindWorkspaceOnRequest,
		"untrusted":  domain.PermissionModeKindWorkspaceUntrusted,
		"never":      domain.PermissionModeKindUnrestricted,
	}
}
