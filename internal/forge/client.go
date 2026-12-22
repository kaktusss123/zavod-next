package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	forgeConfigFileName   = "forges.json"
	maxCLIOutputBytes     = 2 << 20
	probeCmdTimeout       = 12 * time.Second
	queryCmdTimeout       = 15 * time.Second
	authCmdTimeout        = 20 * time.Second
	statusCacheTTL        = 60 * time.Second
	healthyStatusCacheTTL = 10 * time.Minute
	activeQueryTTL        = 30 * time.Second
	settledOpenQueryTTL   = 90 * time.Second
	closedQueryTTL        = 5 * time.Minute
	negativeQueryTTL      = 45 * time.Second
	maxQueryCacheSize     = 512
)

var _ domain.ForgeClient = (*Client)(nil)

// ExecRequest describes a single bounded CLI invocation.
type ExecRequest struct {
	Binary string
	Args   []string
	Env    []string
	Stdin  string
}

// ExecResult captures bounded stdout/stderr and exit code from a CLI invocation.
type ExecResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Err      error
}

// CommandRunner abstracts process execution for deterministic unit tests.
type CommandRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, req ExecRequest) ExecResult
}

type osCommandRunner struct{}

func (osCommandRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (osCommandRunner) Run(ctx context.Context, req ExecRequest) ExecResult {
	cmd := exec.CommandContext(ctx, req.Binary, req.Args...)
	cmd.Env = req.Env
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	var stdout, stderr cappedBuffer
	stdout.limit = maxCLIOutputBytes
	stderr.limit = maxCLIOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return ExecResult{
		Stdout:   stdout.buf.Bytes(),
		Stderr:   stderr.buf.Bytes(),
		ExitCode: exitCode,
		Err:      err,
	}
}

type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		take := min(rem, len(p))
		_, _ = b.buf.Write(p[:take])
	}
	return len(p), nil
}

type queryCacheEntry struct {
	crqs      []domain.ChangeRequest
	single    *domain.ChangeRequest
	expiresAt time.Time
}

type inflightCall struct {
	done chan struct{}
	res  any
	err  error
}

type forgeHostKey struct {
	provider domain.ForgeProvider
	host     string
}

// Client manages node-local gh/glab CLI configuration, health probing,
// authentication, and cached PR/MR + CI lookups.
type Client struct {
	dataDir string
	runner  CommandRunner
	now     func() time.Time
	homeDir func() (string, error)
	logger  *slog.Logger
	goos    string

	cfgMu     sync.RWMutex
	cfg       domain.NodeForgeConfig
	configGen uint64

	statusMu          sync.RWMutex
	statusGen         uint64
	cachedStatus      *domain.NodeForgeStatus
	statusExpireAt    time.Time
	transientFailures map[forgeHostKey]int
	knownGitHub       map[string]struct{}
	knownGitLab       map[string]struct{}

	queryMu    sync.RWMutex
	queryGen   uint64
	queryCache map[string]queryCacheEntry

	flightMu sync.Mutex
	inflight map[string]*inflightCall
}

// ClientOption configures a forge Client (primarily for tests).
type ClientOption func(*Client)

func WithRunner(r CommandRunner) ClientOption {
	return func(c *Client) {
		if r != nil {
			c.runner = r
		}
	}
}

func WithClock(fn func() time.Time) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.now = fn
		}
	}
}

func WithHomeDir(fn func() (string, error)) ClientOption {
	return func(c *Client) {
		if fn != nil {
			c.homeDir = fn
		}
	}
}

func WithLogger(logger *slog.Logger) ClientOption {
	return func(c *Client) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// NewClient initializes a node-local forge client and loads any persisted forges.json.
func NewClient(dataDir string, opts ...ClientOption) (*Client, error) {
	c := &Client{
		dataDir: dataDir,
		runner:  osCommandRunner{},
		now:     func() time.Time { return time.Now().UTC() },
		homeDir: os.UserHomeDir,
		logger:  slog.Default(),
		goos:    runtime.GOOS,
		cfg: domain.NodeForgeConfig{
			Providers: make(map[domain.ForgeProvider]domain.ForgeProviderConfig),
		},
		transientFailures: make(map[forgeHostKey]int),
		knownGitHub:       map[string]struct{}{"github.com": {}},
		knownGitLab:       map[string]struct{}{"gitlab.com": {}},
		queryCache:        make(map[string]queryCacheEntry),
		inflight:          make(map[string]*inflightCall),
	}
	for _, opt := range opts {
		opt(c)
	}
	if err := c.loadConfigOnStart(); err != nil {
		return nil, err
	}
	// Seed known hosts from local CLI config files without spawning subprocesses.
	c.seedKnownHostsFromConfigFiles()
	return c, nil
}

func (c *Client) loadConfigOnStart() error {
	if c.dataDir == "" {
		return nil
	}
	path := filepath.Join(c.dataDir, forgeConfigFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read forge config %s: %w", path, err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var loaded domain.NodeForgeConfig
	if err := json.Unmarshal(trimmed, &loaded); err != nil {
		return fmt.Errorf("parse forge config %s: %w", path, err)
	}
	normalized, err := domain.ValidateAndNormalizeForgeConfig(loaded)
	if err != nil {
		return fmt.Errorf("invalid forge config %s: %w", path, err)
	}
	c.cfgMu.Lock()
	c.cfg = normalized
	c.cfgMu.Unlock()
	return nil
}

func (c *Client) GetConfig() domain.NodeForgeConfig {
	cfg, _ := c.snapshotConfig()
	return cfg
}

func (c *Client) snapshotConfig() (domain.NodeForgeConfig, uint64) {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return cloneNodeForgeConfig(c.cfg), c.configGen
}

func cloneNodeForgeConfig(in domain.NodeForgeConfig) domain.NodeForgeConfig {
	out := domain.NodeForgeConfig{
		Providers: make(map[domain.ForgeProvider]domain.ForgeProviderConfig, len(in.Providers)),
	}
	for prov, pcfg := range in.Providers {
		out.Providers[prov] = domain.ForgeProviderConfig{
			Binary: pcfg.Binary,
			Env:    maps.Clone(pcfg.Env),
		}
	}
	return out
}

func (c *Client) SetConfig(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	extraHosts map[domain.ForgeProvider][]string,
) (domain.NodeForgeStatus, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeForgeStatus{}, err
	}
	normalized, err := domain.ValidateAndNormalizeForgeConfig(cfg)
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	if c.dataDir != "" {
		if err := persistForgeConfig(c.dataDir, normalized); err != nil {
			return domain.NodeForgeStatus{}, err
		}
	}
	c.cfgMu.Lock()
	c.cfg = normalized
	c.configGen++
	c.invalidateAllCachesLocked(c.configGen)
	c.cfgMu.Unlock()

	return c.ProbeStatus(ctx, extraHosts, true)
}

func (c *Client) CachedStatus() (domain.NodeForgeStatus, bool) {
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	if c.cachedStatus == nil || c.now().After(c.statusExpireAt) {
		return domain.NodeForgeStatus{}, false
	}
	return cloneNodeForgeStatus(*c.cachedStatus), true
}

func (c *Client) IsTrustedHost(provider domain.ForgeProvider, host string) bool {
	norm, err := domain.NormalizeForgeHost(provider, host)
	if err != nil {
		return false
	}
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	switch provider {
	case domain.ForgeProviderGitHub:
		if norm == "github.com" {
			return true
		}
		_, ok := c.knownGitHub[norm]
		return ok
	case domain.ForgeProviderGitLab:
		if norm == "gitlab.com" {
			return true
		}
		_, ok := c.knownGitLab[norm]
		return ok
	default:
		return false
	}
}

func (c *Client) KnownHosts() (githubHosts, gitlabHosts map[string]struct{}) {
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	gh := make(map[string]struct{}, len(c.knownGitHub))
	for h := range c.knownGitHub {
		gh[h] = struct{}{}
	}
	gl := make(map[string]struct{}, len(c.knownGitLab))
	for h := range c.knownGitLab {
		gl[h] = struct{}{}
	}
	return gh, gl
}

// Caller holds c.cfgMu.Lock() so configGen, statusGen, and queryGen advance in lockstep.
func (c *Client) invalidateAllCachesLocked(gen uint64) {
	c.statusMu.Lock()
	c.statusGen = gen
	c.cachedStatus = nil
	c.statusExpireAt = time.Time{}
	c.transientFailures = make(map[forgeHostKey]int)
	c.statusMu.Unlock()

	c.queryMu.Lock()
	c.queryGen = gen
	c.queryCache = make(map[string]queryCacheEntry)
	c.queryMu.Unlock()
}

func (c *Client) invalidateForAuthChange(prov domain.ForgeProvider, host string) {
	c.cfgMu.Lock()
	c.configGen++
	gen := c.configGen
	c.statusMu.Lock()
	c.statusGen = gen
	c.cachedStatus = nil
	c.statusExpireAt = time.Time{}
	c.transientFailures = make(map[forgeHostKey]int)
	if prov == domain.ForgeProviderGitHub && host != "github.com" {
		delete(c.knownGitHub, host)
	} else if prov == domain.ForgeProviderGitLab && host != "gitlab.com" {
		delete(c.knownGitLab, host)
	}
	c.statusMu.Unlock()

	c.queryMu.Lock()
	c.queryGen = gen
	c.queryCache = make(map[string]queryCacheEntry)
	c.queryMu.Unlock()
	c.cfgMu.Unlock()
}

func (c *Client) expireStatusCache(gen uint64) {
	c.statusMu.Lock()
	if c.statusGen == gen {
		c.statusExpireAt = time.Time{}
	}
	c.statusMu.Unlock()
}

func providerBinaryFromConfig(cfg domain.NodeForgeConfig, provider domain.ForgeProvider) string {
	pcfg := cfg.Providers[provider]
	if strings.TrimSpace(pcfg.Binary) != "" {
		return strings.TrimSpace(pcfg.Binary)
	}
	if provider == domain.ForgeProviderGitHub {
		return "gh"
	}
	return "glab"
}

func providerEnvOverridesFromConfig(cfg domain.NodeForgeConfig, provider domain.ForgeProvider) map[string]string {
	pcfg := cfg.Providers[provider]
	if len(pcfg.Env) == 0 {
		return map[string]string{}
	}
	return maps.Clone(pcfg.Env)
}

// buildEnvFromConfig merges process environment with non-interactive flags and per-provider overrides.
// Setting an override key to "" explicitly removes that variable from the child environment
// (allowing operators to bypass a broken inherited corporate proxy for a single CLI).
func buildEnvFromConfig(cfg domain.NodeForgeConfig, provider domain.ForgeProvider) []string {
	overrides := providerEnvOverridesFromConfig(cfg, provider)
	envMap := make(map[string]string, 64)
	for _, entry := range os.Environ() {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" || isScrubbedForgeEnvKey(k) {
			continue
		}
		envMap[k] = v
	}
	envMap["GIT_TERMINAL_PROMPT"] = "0"
	envMap["NO_COLOR"] = "1"
	envMap["GH_PROMPT_DISABLED"] = "1"
	envMap["GLAB_CHECK_UPDATE"] = "0"
	envMap["GLAB_SEND_TELEMETRY"] = "false"

	// Pass 1: clear inherited proxy vars of either case for any proxy key being overridden.
	for k := range overrides {
		upper := strings.ToUpper(k)
		if isProxyEnvVar(upper) {
			delete(envMap, strings.ToLower(k))
			delete(envMap, upper)
		}
	}
	// Pass 2: apply explicit overrides deterministically (unsets first, then non-empty values).
	for k, v := range overrides {
		if v == "" {
			delete(envMap, k)
		}
	}
	for k, v := range overrides {
		if v != "" {
			envMap[k] = v
		}
	}

	out := make([]string, 0, len(envMap))
	for k, v := range envMap {
		out = append(out, k+"="+v)
	}
	return out
}

func isScrubbedForgeEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	for _, prefix := range []string{
		"ZAVOD_", "AWS_", "OPENAI_", "ANTHROPIC_", "GEMINI_", "ATLASSIAN_",
		"LD_", "DYLD_",
	} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	for _, suffix := range []string{"_SECRET", "_PASSWORD", "_API_KEY", "_PRIVATE_KEY"} {
		if strings.HasSuffix(upper, suffix) {
			return true
		}
	}
	switch upper {
	case "BASH_ENV", "ENV", "IFS", "CDPATH", "GIT_SSH_COMMAND", "GIT_EXEC_PATH", "GIT_TEMPLATE_DIR":
		return true
	default:
		return false
	}
}

func isProxyEnvVar(upper string) bool {
	switch upper {
	case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
		return true
	default:
		return false
	}
}

func (c *Client) doSingleflight(ctx context.Context, key string, fn func() (any, error)) (any, error) {
	c.flightMu.Lock()
	if call, ok := c.inflight[key]; ok {
		c.flightMu.Unlock()
		select {
		case <-call.done:
			return call.res, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	c.inflight[key] = call
	c.flightMu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				call.err = fmt.Errorf("forge singleflight panic: %v", r)
			}
			c.flightMu.Lock()
			delete(c.inflight, key)
			c.flightMu.Unlock()
			close(call.done)
		}()
		call.res, call.err = fn()
	}()

	select {
	case <-call.done:
		return call.res, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func persistForgeConfig(dataDir string, cfg domain.NodeForgeConfig) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	if cfg.Providers == nil {
		cfg.Providers = map[domain.ForgeProvider]domain.ForgeProviderConfig{}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal forge config: %w", err)
	}
	raw = append(raw, '\n')

	target := filepath.Join(dataDir, forgeConfigFileName)
	tmp, err := os.CreateTemp(dataDir, ".forges-*.json")
	if err != nil {
		return fmt.Errorf("create temp forge config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp forge config: %w", err)
	}
	if _, err := io.Copy(tmp, bytes.NewReader(raw)); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp forge config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp forge config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp forge config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename forge config: %w", err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return fmt.Errorf("chmod forge config: %w", err)
	}
	return nil
}

func cloneNodeForgeStatus(in domain.NodeForgeStatus) domain.NodeForgeStatus {
	out := domain.NodeForgeStatus{
		CheckedAt: in.CheckedAt,
		Providers: make([]domain.ForgeProviderStatus, len(in.Providers)),
	}
	for i, p := range in.Providers {
		pCopy := p
		if p.Env != nil {
			pCopy.Env = maps.Clone(p.Env)
		}
		if len(p.Hosts) > 0 {
			pCopy.Hosts = append([]domain.ForgeHostStatus(nil), p.Hosts...)
		} else {
			pCopy.Hosts = []domain.ForgeHostStatus{}
		}
		out.Providers[i] = pCopy
	}
	return out
}
