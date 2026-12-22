package forge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (c *Client) ProbeStatus(
	ctx context.Context,
	extraHosts map[domain.ForgeProvider][]string,
	force bool,
) (domain.NodeForgeStatus, error) {
	if err := ctx.Err(); err != nil {
		return domain.NodeForgeStatus{}, err
	}

	cfgSnap, gen := c.snapshotConfig()

	if !force {
		c.statusMu.RLock()
		now := c.now()
		if c.statusGen == gen && c.cachedStatus != nil && now.Before(c.statusExpireAt) && statusFreshForExtraHosts(*c.cachedStatus, extraHosts, now) {
			snap := cloneNodeForgeStatus(*c.cachedStatus)
			c.statusMu.RUnlock()
			return snap, nil
		}
		c.statusMu.RUnlock()
	}

	probeKey := fmt.Sprintf("g%d|f%t|%s", gen, force, buildProbeSingleflightKey(extraHosts))
	res, err := c.doSingleflight(ctx, probeKey, func() (any, error) {
		// Run probe on an independent bounded context so a single caller's cancellation
		// cannot abort concurrent waiters or poison the shared status cache.
		probeCtx, cancel := context.WithTimeout(context.Background(), probeCmdTimeout*2)
		defer cancel()

		var (
			ghStatus domain.ForgeProviderStatus
			glStatus domain.ForgeProviderStatus
			wg       sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			ghStatus = c.probeProvider(probeCtx, cfgSnap, domain.ForgeProviderGitHub, extraHosts[domain.ForgeProviderGitHub])
		}()
		go func() {
			defer wg.Done()
			glStatus = c.probeProvider(probeCtx, cfgSnap, domain.ForgeProviderGitLab, extraHosts[domain.ForgeProviderGitLab])
		}()
		wg.Wait()

		if probeCtx.Err() != nil {
			return nil, probeCtx.Err()
		}

		status := domain.NodeForgeStatus{
			Providers: []domain.ForgeProviderStatus{ghStatus, glStatus},
			CheckedAt: c.now(),
		}

		// Only mark explicitly configured or authenticated hosts as trusted for future CLI queries.
		// Repo-discovered unauthenticated hosts stay visible in UI without auto-trusting arbitrary domains.
		configuredGH := hostSetFromSlice(c.readConfiguredHostsFromFiles(cfgSnap, domain.ForgeProviderGitHub))
		configuredGL := hostSetFromSlice(c.readConfiguredHostsFromFiles(cfgSnap, domain.ForgeProviderGitLab))

		type probeFailureLog struct {
			provider   domain.ForgeProvider
			host       string
			status     domain.ForgeHostStatusKind
			message    string
			suppressed bool
		}
		var failureLogs []probeFailureLog

		c.statusMu.Lock()
		if c.statusGen == gen {
			hasSuppressedTransient := false
			for pi := range status.Providers {
				prov := status.Providers[pi].Provider
				for hi := range status.Providers[pi].Hosts {
					h := &status.Providers[pi].Hosts[hi]
					key := forgeHostKey{provider: prov, host: strings.ToLower(h.Host)}
					rawStatus := h.Status
					rawMessage := h.Message
					suppressed := false

					switch h.Status {
					case domain.ForgeHostStatusAuthenticated:
						delete(c.transientFailures, key)
					case domain.ForgeHostStatusNetworkError:
						if force {
							delete(c.transientFailures, key)
							break
						}
						if c.transientFailures[key] == 0 {
							if prev, ok := previousAuthenticatedHost(c.cachedStatus, prov, h.Host); ok {
								c.transientFailures[key] = 1
								prev.DetectedFromRepos = h.DetectedFromRepos
								prev.TokenURL = h.TokenURL
								*h = prev
								suppressed = true
								hasSuppressedTransient = true
								break
							}
						}
						c.transientFailures[key]++
					default:
						delete(c.transientFailures, key)
					}

					if rawStatus == domain.ForgeHostStatusNetworkError || rawStatus == domain.ForgeHostStatusTokenInvalid {
						failureLogs = append(failureLogs, probeFailureLog{
							provider:   prov,
							host:       h.Host,
							status:     rawStatus,
							message:    rawMessage,
							suppressed: suppressed,
						})
					}
				}
			}

			c.cachedStatus = &status
			c.statusExpireAt = c.now().Add(statusCacheTTLFor(status, hasSuppressedTransient))
			for _, h := range status.Providers[0].Hosts {
				if configuredGH[h.Host] || (h.Host == "github.com" && h.Status == domain.ForgeHostStatusAuthenticated) {
					c.knownGitHub[h.Host] = struct{}{}
				}
			}
			for _, h := range status.Providers[1].Hosts {
				if configuredGL[h.Host] || (h.Host == "gitlab.com" && h.Status == domain.ForgeHostStatusAuthenticated) {
					c.knownGitLab[h.Host] = struct{}{}
				}
			}
		}
		c.statusMu.Unlock()

		for _, fl := range failureLogs {
			c.logger.Warn("forge auth probe failed",
				"provider", fl.provider,
				"host", fl.host,
				"status", fl.status,
				"suppressed", fl.suppressed,
				"force", force,
				"message", fl.message,
			)
		}
		return cloneNodeForgeStatus(status), nil
	})
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	return cloneNodeForgeStatus(res.(domain.NodeForgeStatus)), nil
}

func (c *Client) LoginWithToken(
	ctx context.Context,
	cmd domain.ForgeAuthLoginCmd,
	extraHosts map[domain.ForgeProvider][]string,
) (domain.NodeForgeStatus, error) {
	prov, err := domain.ParseForgeProvider(string(cmd.Provider))
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	host, err := domain.NormalizeForgeHost(prov, cmd.Host)
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	token := strings.TrimSpace(cmd.Token)
	if token == "" {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: token is required", domain.ErrBadRequest)
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: token must be a single line", domain.ErrBadRequest)
	}

	cfgSnap, _ := c.snapshotConfig()
	bin := providerBinaryFromConfig(cfgSnap, prov)
	resolved, lookErr := c.runner.LookPath(bin)
	if lookErr != nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: %s CLI not found (%s)", domain.ErrBadRequest, bin, c.installHint(prov))
	}

	proto := strings.ToLower(strings.TrimSpace(cmd.GitProtocol))
	if proto != "https" {
		proto = "ssh"
	}

	var args []string
	switch prov {
	case domain.ForgeProviderGitHub:
		args = []string{"auth", "login", "--hostname", host, "--git-protocol", proto, "--with-token"}
	case domain.ForgeProviderGitLab:
		args = []string{"auth", "login", "--hostname", host, "--api-protocol", "https", "--git-protocol", proto, "--stdin"}
	}

	runCtx, cancel := context.WithTimeout(ctx, authCmdTimeout)
	defer cancel()
	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolved,
		Args:   args,
		Env:    buildEnvFromConfig(cfgSnap, prov),
		Stdin:  token + "\n",
	})
	if res.Err != nil {
		msg := sanitizeAuthFailure(combinedOutput(res), token)
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: %s login failed: %s", domain.ErrBadRequest, bin, msg)
	}

	c.invalidateForAuthChange(prov, host)
	c.statusMu.Lock()
	switch prov {
	case domain.ForgeProviderGitHub:
		c.knownGitHub[host] = struct{}{}
	case domain.ForgeProviderGitLab:
		c.knownGitLab[host] = struct{}{}
	}
	c.statusMu.Unlock()
	mergedExtra := mergeExtraHost(extraHosts, prov, host)
	return c.ProbeStatus(ctx, mergedExtra, true)
}

func (c *Client) LogoutHost(
	ctx context.Context,
	cmd domain.ForgeAuthLogoutCmd,
	extraHosts map[domain.ForgeProvider][]string,
) (domain.NodeForgeStatus, error) {
	prov, err := domain.ParseForgeProvider(string(cmd.Provider))
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	host, err := domain.NormalizeForgeHost(prov, cmd.Host)
	if err != nil {
		return domain.NodeForgeStatus{}, err
	}
	cfgSnap, _ := c.snapshotConfig()
	bin := providerBinaryFromConfig(cfgSnap, prov)
	resolved, lookErr := c.runner.LookPath(bin)
	if lookErr != nil {
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: %s CLI not found", domain.ErrBadRequest, bin)
	}

	runCtx, cancel := context.WithTimeout(ctx, authCmdTimeout)
	defer cancel()
	var args []string
	switch prov {
	case domain.ForgeProviderGitHub:
		args = []string{"auth", "logout", "--hostname", host}
		if user := c.cachedHostUsername(prov, host); user != "" {
			args = append(args, "--user", user)
		}
	case domain.ForgeProviderGitLab:
		args = []string{"auth", "logout", "--hostname", host}
	}
	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolved,
		Args:   args,
		Env:    buildEnvFromConfig(cfgSnap, prov),
		Stdin:  "y\n",
	})
	if res.Err != nil {
		msg := firstMeaningfulErrorLine(combinedOutput(res))
		if msg == "" {
			msg = res.Err.Error()
		}
		return domain.NodeForgeStatus{}, fmt.Errorf("%w: %s logout failed: %s", domain.ErrBadRequest, bin, msg)
	}

	c.invalidateForAuthChange(prov, host)
	mergedExtra := mergeExtraHost(extraHosts, prov, host)
	return c.ProbeStatus(ctx, mergedExtra, true)
}

func (c *Client) probeProvider(
	ctx context.Context,
	cfg domain.NodeForgeConfig,
	provider domain.ForgeProvider,
	repoHosts []string,
) domain.ForgeProviderStatus {
	bin := providerBinaryFromConfig(cfg, provider)
	out := domain.ForgeProviderStatus{
		Provider:    provider,
		Binary:      bin,
		InstallHint: c.installHint(provider),
		Env:         providerEnvOverridesFromConfig(cfg, provider),
		Hosts:       []domain.ForgeHostStatus{},
	}

	configHosts := c.readConfiguredHostsFromFiles(cfg, provider)
	hosts, repoHostSet := mergeOrderedHosts(provider, configHosts, repoHosts)

	resolved, err := c.runner.LookPath(bin)
	if err != nil {
		out.Installed = false
		for _, host := range hosts {
			out.Hosts = append(out.Hosts, domain.ForgeHostStatus{
				Host:              host,
				Status:            domain.ForgeHostStatusNotInstalled,
				DetectedFromRepos: repoHostSet[host],
				Message:           fmt.Sprintf("Утилита %s не найдена в PATH (%s)", bin, out.InstallHint),
				TokenURL:          domain.ForgeTokenCreationURL(provider, host),
			})
		}
		return out
	}

	out.Installed = true
	out.ResolvedPath = resolved
	env := buildEnvFromConfig(cfg, provider)

	verCtx, verCancel := context.WithTimeout(ctx, probeCmdTimeout)
	verRes := c.runner.Run(verCtx, ExecRequest{
		Binary: resolved,
		Args:   []string{"--version"},
		Env:    env,
	})
	verCancel()
	if verRes.Err == nil {
		out.Version = extractVersionLine(string(verRes.Stdout))
	}

	configuredSet := hostSetFromSlice(configHosts)

	hostStatuses := make([]domain.ForgeHostStatus, len(hosts))
	var hostWG sync.WaitGroup
	for idx, host := range hosts {
		// Never run network auth probes against repo-discovered hosts that are
		// neither configured in CLI files nor already trusted (avoids sending
		// ambient env tokens to untrusted remote domains and auto-trusting them).
		if !configuredSet[host] && !c.IsTrustedHost(provider, host) {
			hostStatuses[idx] = domain.ForgeHostStatus{
				Host:              host,
				Status:            domain.ForgeHostStatusUnauthenticated,
				DetectedFromRepos: repoHostSet[host],
				Message:           fmt.Sprintf("Хост %s найден в репозитории, но не настроен в %s", host, bin),
				TokenURL:          domain.ForgeTokenCreationURL(provider, host),
			}
			continue
		}
		hostWG.Add(1)
		go func(i int, h string) {
			defer hostWG.Done()
			hostStatuses[i] = c.probeHostStatus(ctx, provider, resolved, env, h, repoHostSet[h])
		}(idx, host)
	}
	hostWG.Wait()
	out.Hosts = hostStatuses
	return out
}

func (c *Client) probeHostStatus(
	ctx context.Context,
	provider domain.ForgeProvider,
	resolvedBin string,
	env []string,
	host string,
	detectedFromRepos bool,
) domain.ForgeHostStatus {
	runCtx, cancel := context.WithTimeout(ctx, probeCmdTimeout)
	defer cancel()

	res := c.runner.Run(runCtx, ExecRequest{
		Binary: resolvedBin,
		Args:   []string{"auth", "status", "--hostname", host},
		Env:    env,
	})
	if runCtx.Err() == context.DeadlineExceeded {
		return domain.ForgeHostStatus{
			Host:              host,
			Status:            domain.ForgeHostStatusNetworkError,
			DetectedFromRepos: detectedFromRepos,
			Message:           fmt.Sprintf("Таймаут подключения к %s — проверьте сеть или прокси", host),
			TokenURL:          domain.ForgeTokenCreationURL(provider, host),
		}
	}
	raw := combinedOutput(res)
	hs := parseHostAuthStatus(provider, host, raw, res.ExitCode, res.Err)
	hs.DetectedFromRepos = detectedFromRepos
	hs.TokenURL = domain.ForgeTokenCreationURL(provider, host)
	return hs
}

var (
	ghLoggedInRe   = regexp.MustCompile(`(?i)logged in to\s+\S+\s+(?:account|as)\s+([^\s(]+)`)
	glabLoggedInRe = regexp.MustCompile(`(?i)logged in to\s+\S+\s+as\s+([^\s(]+)`)
	gitProtoRe     = regexp.MustCompile(`(?i)(?:git operations[^\n]*protocol|git protocol):\s*(ssh|https?)`)
	glabProtoRe    = regexp.MustCompile(`(?i)configured to use\s+(ssh|https?)\s+protocol`)
)

func parseHostAuthStatus(
	provider domain.ForgeProvider,
	host string,
	output string,
	exitCode int,
	runErr error,
) domain.ForgeHostStatus {
	hs := domain.ForgeHostStatus{
		Host: host,
	}
	if m := gitProtoRe.FindStringSubmatch(output); len(m) > 1 {
		hs.Protocol = strings.ToLower(m[1])
	} else if m := glabProtoRe.FindStringSubmatch(output); len(m) > 1 {
		hs.Protocol = strings.ToLower(m[1])
	}

	// Check for explicit success line first.
	var userMatch []string
	if provider == domain.ForgeProviderGitHub {
		userMatch = ghLoggedInRe.FindStringSubmatch(output)
	} else {
		userMatch = glabLoggedInRe.FindStringSubmatch(output)
	}

	lower := strings.ToLower(output)
	// Note: `gh auth status` prints "Failed to log in..." on failure, which does not match ghLoggedInRe.
	if len(userMatch) > 1 && !strings.Contains(lower, "failed to log in") && !strings.Contains(lower, "api call failed") {
		hs.Status = domain.ForgeHostStatusAuthenticated
		hs.Username = strings.TrimSpace(userMatch[1])
		return hs
	}

	// Classify failure reason accurately so the user gets an actionable hint.
	switch {
	case looksLikeNetworkOrProxyError(lower):
		hs.Status = domain.ForgeHostStatusNetworkError
		hs.Message = summarizeDiagnostic(output, "Ошибка сети или прокси при обращении к "+host)
	case looksLikeMissingTokenError(lower):
		hs.Status = domain.ForgeHostStatusUnauthenticated
		hs.Message = fmt.Sprintf("Вход на %s не выполнен", host)
	case looksLikeInvalidTokenError(lower):
		hs.Status = domain.ForgeHostStatusTokenInvalid
		hs.Message = summarizeDiagnostic(output, "Токен недействителен или истёк")
	case exitCode == 0 && runErr == nil:
		hs.Status = domain.ForgeHostStatusAuthenticated
	default:
		hs.Status = domain.ForgeHostStatusUnauthenticated
		hs.Message = summarizeDiagnostic(output, fmt.Sprintf("Требуется авторизация на %s", host))
	}
	return hs
}

func looksLikeNetworkOrProxyError(lower string) bool {
	needles := []string{
		"proxyconnect",
		"no such host",
		"temporary failure in name resolution",
		"server misbehaving",
		"dial tcp",
		"read tcp",
		"write tcp",
		"connection refused",
		"connection reset",
		"broken pipe",
		"i/o timeout",
		"tls handshake timeout",
		"client.timeout",
		"context deadline exceeded",
		"net/http:",
		"tls:",
		"x509:",
		"http2:",
		"network is unreachable",
		"network is down",
		"no route to host",
		"host is down",
		"unexpected eof",
		": eof",
		"http 500",
		"http 502",
		"http 503",
		"http 504",
		"500 internal server error",
		"502 bad gateway",
		"503 service unavailable",
		"504 gateway timeout",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"http 429",
		"too many requests",
		"rate limit",
	}
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

func looksLikeMissingTokenError(lower string) bool {
	needles := []string{
		"not logged into",
		"you are not logged in",
		"no token found",
		"no oauth token",
		"not authenticated",
	}
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

func looksLikeInvalidTokenError(lower string) bool {
	needles := []string{
		"token in keyring is invalid",
		"token is invalid",
		"bad credentials",
		"401 unauthorized",
		"http 401",
		"invalid_token",
		"failed to log in",
		"authentication failed",
		"gh auth refresh",
	}
	for _, n := range needles {
		if strings.Contains(lower, n) {
			return true
		}
	}
	return false
}

func looksLikeQueryAuthError(lower string) bool {
	if looksLikeNetworkOrProxyError(lower) {
		return false
	}
	return looksLikeMissingTokenError(lower) ||
		looksLikeInvalidTokenError(lower) ||
		strings.Contains(lower, "gh auth login") ||
		strings.Contains(lower, "glab auth login") ||
		strings.Contains(lower, "requires authentication")
}

func summarizeDiagnostic(raw, fallback string) string {
	line := firstMeaningfulErrorLine(raw)
	if line == "" {
		return fallback
	}
	if len(line) > 220 {
		return line[:220] + "…"
	}
	return line
}

func firstMeaningfulErrorLine(raw string) string {
	lines := strings.Split(raw, "\n")
	var (
		specificErr string
		genericErr  string
		fallback    string
	)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimLeft(trimmed, "-!×✓•* ")
		if strings.HasPrefix(trimmed, "X ") || strings.HasPrefix(trimmed, "x ") {
			trimmed = strings.TrimSpace(trimmed[2:])
		}
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "could not send telemetry") ||
			strings.HasPrefix(lower, "to re-authenticate") ||
			strings.HasPrefix(lower, "to forget about") ||
			strings.HasPrefix(lower, "active account:") ||
			strings.HasPrefix(lower, "git operations") ||
			strings.HasPrefix(lower, "api calls") ||
			strings.HasPrefix(lower, "rest api endpoint") ||
			strings.HasPrefix(lower, "graphql endpoint") ||
			lower == "error" {
			continue
		}
		// Prefer explicit root-cause lines (e.g. gh's `- Error: ...` or glab's `api call failed: ...`)
		// over gh's generic wrapper lines that appear on any failure including network errors.
		if strings.HasPrefix(lower, "error:") ||
			strings.HasPrefix(lower, "the error was:") ||
			strings.Contains(lower, "api call failed:") {
			return trimmed
		}
		isGenericGHWrapper := strings.HasPrefix(lower, "failed to log in") ||
			(strings.HasPrefix(lower, "the token in ") && strings.HasSuffix(lower, " is invalid."))
		if isGenericGHWrapper {
			if genericErr == "" || strings.HasPrefix(lower, "the token in ") {
				genericErr = trimmed
			}
			continue
		}
		if specificErr == "" && (looksLikeNetworkOrProxyError(lower) ||
			strings.Contains(lower, "error:") ||
			strings.Contains(lower, "failed") ||
			strings.Contains(lower, "invalid") ||
			strings.Contains(lower, "unauthorized") ||
			strings.Contains(lower, "401") ||
			strings.Contains(lower, "403")) {
			specificErr = trimmed
		}
		if fallback == "" {
			fallback = trimmed
		}
	}
	if specificErr != "" {
		return specificErr
	}
	if genericErr != "" {
		return genericErr
	}
	return fallback
}

func previousAuthenticatedHost(
	prev *domain.NodeForgeStatus,
	provider domain.ForgeProvider,
	host string,
) (domain.ForgeHostStatus, bool) {
	if prev == nil {
		return domain.ForgeHostStatus{}, false
	}
	for _, p := range prev.Providers {
		if p.Provider != provider {
			continue
		}
		for _, h := range p.Hosts {
			if strings.EqualFold(h.Host, host) && h.Status == domain.ForgeHostStatusAuthenticated {
				return h, true
			}
		}
	}
	return domain.ForgeHostStatus{}, false
}

func statusCacheTTLFor(status domain.NodeForgeStatus, hasSuppressedTransient bool) time.Duration {
	if hasSuppressedTransient {
		return statusCacheTTL
	}
	hasAuthenticated := false
	for _, p := range status.Providers {
		for _, h := range p.Hosts {
			switch h.Status {
			case domain.ForgeHostStatusAuthenticated:
				hasAuthenticated = true
			case domain.ForgeHostStatusNetworkError, domain.ForgeHostStatusTokenInvalid:
				return statusCacheTTL
			default:
				if h.DetectedFromRepos {
					return statusCacheTTL
				}
			}
		}
	}
	if !hasAuthenticated {
		return statusCacheTTL
	}
	return healthyStatusCacheTTL
}

func sanitizeAuthFailure(raw, secret string) string {
	cleaned := raw
	if secret != "" {
		cleaned = strings.ReplaceAll(cleaned, secret, "[REDACTED]")
	}
	msg := firstMeaningfulErrorLine(cleaned)
	if msg == "" {
		return "не удалось выполнить вход"
	}
	if len(msg) > 220 {
		return msg[:220] + "…"
	}
	return msg
}

func combinedOutput(res ExecResult) string {
	a := strings.TrimSpace(string(res.Stdout))
	b := strings.TrimSpace(string(res.Stderr))
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + "\n" + b
}

func extractVersionLine(stdout string) string {
	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if len(trimmed) > 80 {
				return trimmed[:80]
			}
			return trimmed
		}
	}
	return ""
}

func (c *Client) installHint(provider domain.ForgeProvider) string {
	if c.goos == "darwin" {
		if provider == domain.ForgeProviderGitHub {
			return "brew install gh"
		}
		return "brew install glab"
	}
	if provider == domain.ForgeProviderGitHub {
		return "https://cli.github.com"
	}
	return "https://gitlab.com/gitlab-org/cli"
}

func (c *Client) seedKnownHostsFromConfigFiles() {
	cfgSnap, _ := c.snapshotConfig()
	for _, h := range c.readConfiguredHostsFromFiles(cfgSnap, domain.ForgeProviderGitHub) {
		c.knownGitHub[h] = struct{}{}
	}
	for _, h := range c.readConfiguredHostsFromFiles(cfgSnap, domain.ForgeProviderGitLab) {
		c.knownGitLab[h] = struct{}{}
	}
}

// readConfiguredHostsFromFiles parses host keys from standard gh/glab YAML config files
// without pulling a YAML dependency into the binary.
func (c *Client) readConfiguredHostsFromFiles(cfg domain.NodeForgeConfig, provider domain.ForgeProvider) []string {
	home, err := c.homeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil
	}

	overrides := providerEnvOverridesFromConfig(cfg, provider)
	var paths []string
	switch provider {
	case domain.ForgeProviderGitHub:
		if dir := strings.TrimSpace(overrides["GH_CONFIG_DIR"]); dir != "" {
			paths = append(paths, filepath.Join(dir, "hosts.yml"))
		} else if dir := strings.TrimSpace(os.Getenv("GH_CONFIG_DIR")); dir != "" {
			paths = append(paths, filepath.Join(dir, "hosts.yml"))
		}
		paths = append(paths, filepath.Join(home, ".config", "gh", "hosts.yml"))
	case domain.ForgeProviderGitLab:
		if dir := strings.TrimSpace(overrides["GLAB_CONFIG_DIR"]); dir != "" {
			paths = append(paths, filepath.Join(dir, "config.yml"))
		} else if dir := strings.TrimSpace(os.Getenv("GLAB_CONFIG_DIR")); dir != "" {
			paths = append(paths, filepath.Join(dir, "config.yml"))
		}
		paths = append(paths,
			filepath.Join(home, "Library", "Application Support", "glab-cli", "config.yml"),
			filepath.Join(home, ".config", "glab-cli", "config.yml"),
		)
	}

	seen := make(map[string]struct{})
	var out []string
	for _, path := range paths {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			continue
		}
		var hosts []string
		if provider == domain.ForgeProviderGitHub {
			hosts = parseGHHostsYAML(string(raw))
		} else {
			hosts = parseGLabHostsYAML(string(raw))
		}
		for _, h := range hosts {
			norm, normErr := domain.NormalizeForgeHost(provider, h)
			if normErr != nil {
				continue
			}
			if _, dup := seen[norm]; !dup {
				seen[norm] = struct{}{}
				out = append(out, norm)
			}
		}
	}
	return out
}

func parseGHHostsYAML(content string) []string {
	var hosts []string
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if key, _, ok := strings.Cut(trimmed, ":"); ok {
			key = strings.Trim(strings.TrimSpace(key), `"'`)
			if strings.Contains(key, ".") {
				hosts = append(hosts, key)
			}
		}
	}
	return hosts
}

func parseGLabHostsYAML(content string) []string {
	var hosts []string
	inHosts := false
	hostIndent := -1
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent == 0 {
			inHosts = strings.HasPrefix(trimmed, "hosts:")
			hostIndent = -1
			continue
		}
		if !inHosts {
			continue
		}
		if hostIndent < 0 {
			hostIndent = indent
		}
		if indent == hostIndent {
			if key, _, ok := strings.Cut(trimmed, ":"); ok {
				key = strings.Trim(strings.TrimSpace(key), `"'`)
				if strings.Contains(key, ".") {
					hosts = append(hosts, key)
				}
			}
		}
	}
	return hosts
}

func mergeOrderedHosts(provider domain.ForgeProvider, configured, fromRepos []string) ([]string, map[string]bool) {
	seen := make(map[string]struct{})
	repoSet := make(map[string]bool)
	var hosts []string

	add := func(raw string, fromRepo bool) {
		norm, err := domain.NormalizeForgeHost(provider, raw)
		if err != nil {
			return
		}
		if fromRepo {
			repoSet[norm] = true
		}
		if _, dup := seen[norm]; !dup {
			seen[norm] = struct{}{}
			hosts = append(hosts, norm)
		}
	}

	for _, h := range fromRepos {
		add(h, true)
	}
	for _, h := range configured {
		add(h, false)
	}
	if len(hosts) == 0 {
		if provider == domain.ForgeProviderGitHub {
			add("github.com", false)
		} else {
			add("gitlab.com", false)
		}
	}

	sort.SliceStable(hosts, func(i, j int) bool {
		if repoSet[hosts[i]] != repoSet[hosts[j]] {
			return repoSet[hosts[i]]
		}
		return hosts[i] < hosts[j]
	})
	return hosts, repoSet
}

func statusFreshForExtraHosts(status domain.NodeForgeStatus, extra map[domain.ForgeProvider][]string, now time.Time) bool {
	if len(extra) == 0 {
		return true
	}
	byProvider := make(map[domain.ForgeProvider]map[string]domain.ForgeHostStatusKind, len(status.Providers))
	for _, p := range status.Providers {
		m := make(map[string]domain.ForgeHostStatusKind, len(p.Hosts))
		for _, h := range p.Hosts {
			m[h.Host] = h.Status
		}
		byProvider[p.Provider] = m
	}
	shortCacheFresh := now.Before(status.CheckedAt.Add(statusCacheTTL))
	for prov, hosts := range extra {
		known := byProvider[prov]
		for _, raw := range hosts {
			norm, err := domain.NormalizeForgeHost(prov, raw)
			if err != nil {
				continue
			}
			st, ok := known[norm]
			if !ok {
				return false
			}
			// A healthy 10m cache populated by another session must not delay recovery
			// checks beyond statusCacheTTL for an unauthenticated/unhealthy repo host.
			if st != domain.ForgeHostStatusAuthenticated && !shortCacheFresh {
				return false
			}
		}
	}
	return true
}

func mergeExtraHost(
	extra map[domain.ForgeProvider][]string,
	prov domain.ForgeProvider,
	host string,
) map[domain.ForgeProvider][]string {
	out := make(map[domain.ForgeProvider][]string, len(extra)+1)
	for k, v := range extra {
		out[k] = append([]string(nil), v...)
	}
	out[prov] = append(out[prov], host)
	return out
}

func buildProbeSingleflightKey(extra map[domain.ForgeProvider][]string) string {
	if len(extra) == 0 {
		return "probe:status"
	}
	var parts []string
	for _, prov := range []domain.ForgeProvider{domain.ForgeProviderGitHub, domain.ForgeProviderGitLab} {
		hosts := extra[prov]
		if len(hosts) == 0 {
			continue
		}
		normed := make([]string, 0, len(hosts))
		for _, h := range hosts {
			if n, err := domain.NormalizeForgeHost(prov, h); err == nil {
				normed = append(normed, n)
			}
		}
		sort.Strings(normed)
		normed = slices.Compact(normed)
		parts = append(parts, string(prov)+"="+strings.Join(normed, ","))
	}
	if len(parts) == 0 {
		return "probe:status"
	}
	return "probe:status:" + strings.Join(parts, ";")
}

func hostSetFromSlice(hosts []string) map[string]bool {
	m := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		m[h] = true
	}
	return m
}

func (c *Client) cachedHostUsername(provider domain.ForgeProvider, host string) string {
	c.statusMu.RLock()
	defer c.statusMu.RUnlock()
	if c.cachedStatus == nil {
		return ""
	}
	for _, p := range c.cachedStatus.Providers {
		if p.Provider != provider {
			continue
		}
		for _, h := range p.Hosts {
			if strings.EqualFold(h.Host, host) && h.Username != "" {
				return h.Username
			}
		}
	}
	return ""
}
