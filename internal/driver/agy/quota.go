package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.QuotaProvider = (*Driver)(nil)

const (
	maxQuotaOutputBytes = 1 << 20
	maxQuotaErrLen      = 160
)

type agyUsageEnvelope struct {
	Command *agyUsageCommand `json:"command"`
	Data    *agyUsageData    `json:"data"`
	Groups  []agyUsageGroup  `json:"groups"`
	Status  string           `json:"status"`
	Error   json.RawMessage  `json:"error"`
	Message string           `json:"message"`
}

type agyUsageCommand struct {
	Name    string          `json:"name"`
	Status  string          `json:"status"`
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
	Data    *agyUsageData   `json:"data"`
}

type agyUsageData struct {
	PlanType  string          `json:"plan_type"`
	PlanCamel string          `json:"planType"`
	Plan      string          `json:"plan"`
	Tier      string          `json:"tier"`
	AccountID string          `json:"account_id"`
	Account   string          `json:"accountId"`
	Groups    []agyUsageGroup `json:"groups"`
}

type agyUsageGroup struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Buckets []agyUsageBucket `json:"buckets"`
}

type agyUsageBucket struct {
	ID                string   `json:"id"`
	Window            string   `json:"window"`
	RemainingFraction *float64 `json:"remaining_fraction"`
	ResetTime         string   `json:"reset_time"`
	Disabled          bool     `json:"disabled"`
}

type cappedQuotaBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedQuotaBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		take := min(rem, len(p))
		_, _ = b.buf.Write(p[:take])
	}
	return len(p), nil
}

// FetchQuota probes subscription quotas via `agy usage --json`.
func (d *Driver) FetchQuota(ctx context.Context) (domain.HarnessQuota, error) {
	if err := ctx.Err(); err != nil {
		return domain.HarnessQuota{}, err
	}
	now := time.Now().UTC()
	timeout := d.cfg.QuotaTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	binary, launchArgs, extraEnv := transport.ResolveLaunch(
		d.cfg.BinaryPath,
		[]string{"usage", "--json"},
		d.cfg.ExtraEnv,
		d.currentLaunchSpec(),
	)
	env := transport.ScrubEnv(os.Environ(), []string{"AGY_", "ANTIGRAVITY_", "GEMINI_"}, extraEnv)

	resolvedBinary, err := resolveBinary(binary, env)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusUnavailable,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
			}, nil
		}
		return domain.HarnessQuota{
			Harness:   HarnessName,
			Status:    domain.QuotaStatusError,
			Pools:     []domain.QuotaPool{},
			FetchedAt: now,
			Error:     "failed to execute agy binary",
		}, nil
	}

	cmd := exec.CommandContext(probeCtx, resolvedBinary, launchArgs...)
	cmd.Env = env
	cmd.Stdin = nil
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	var stdout, stderr cappedQuotaBuffer
	stdout.limit = maxQuotaOutputBytes
	stderr.limit = maxQuotaOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		return domain.HarnessQuota{}, ctx.Err()
	}

	if runErr != nil {
		if errors.Is(runErr, exec.ErrNotFound) || errors.Is(runErr, os.ErrNotExist) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusUnavailable,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
			}, nil
		}
		if envMsg := extractAgyErrorText(stdout.buf.Bytes()); isAuthErrorText(envMsg) || isAuthErrorText(stderr.buf.String()) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusUnauthenticated,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
			}, nil
		}
		if errors.Is(probeCtx.Err(), context.DeadlineExceeded) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusError,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
				Error:     "agy usage timed out",
			}, nil
		}
		return domain.HarnessQuota{
			Harness:   HarnessName,
			Status:    domain.QuotaStatusError,
			Pools:     []domain.QuotaPool{},
			FetchedAt: now,
			Error:     formatAgyRunError(runErr, stdout.buf.Bytes()),
		}, nil
	}

	return parseAgyUsageJSON(stdout.buf.Bytes(), now), nil
}

func parseAgyUsageJSON(raw []byte, fetchedAt time.Time) domain.HarnessQuota {
	base := domain.HarnessQuota{
		Harness:   HarnessName,
		Pools:     []domain.QuotaPool{},
		FetchedAt: fetchedAt,
	}

	env, ok := decodeAgyEnvelope(raw)
	if !ok {
		base.Status = domain.QuotaStatusError
		base.Error = "invalid JSON response from agy usage"
		return base
	}

	errText := extractEnvelopeError(env)
	statusText := strings.ToLower(strings.TrimSpace(env.Status))
	if env.Command != nil && strings.TrimSpace(env.Command.Status) != "" {
		statusText = strings.ToLower(strings.TrimSpace(env.Command.Status))
	}
	if statusText == "error" || statusText == "failed" || errText != "" {
		if isAuthErrorText(errText) {
			base.Status = domain.QuotaStatusUnauthenticated
			return base
		}
		base.Status = domain.QuotaStatusError
		if sanitized := sanitizeQuotaMessage(errText); sanitized != "" {
			base.Error = sanitized
		} else {
			base.Error = "agy usage returned an error"
		}
		return base
	}

	var data *agyUsageData
	switch {
	case env.Command != nil && env.Command.Data != nil:
		data = env.Command.Data
	case env.Data != nil:
		data = env.Data
	case len(env.Groups) > 0:
		data = &agyUsageData{Groups: env.Groups}
	}

	if data == nil {
		base.Status = domain.QuotaStatusError
		base.Error = "agy usage response missing quota data"
		return base
	}

	base.PlanType = safeQuotaLabel(firstNonEmpty(data.PlanType, data.PlanCamel, data.Plan, data.Tier))
	base.AccountID = safeOpaqueAccountID(firstNonEmpty(data.AccountID, data.Account))

	primaryIdx := selectAgyPrimaryGroupIndex(data.Groups)
	pools := make([]domain.QuotaPool, 0, len(data.Groups))
	for i, group := range data.Groups {
		isPrimary := i == primaryIdx
		pool := mapAgyGroupToPool(group, i, isPrimary)
		pools = append(pools, pool)
	}
	if primaryIdx > 0 && primaryIdx < len(pools) {
		primary := pools[primaryIdx]
		copy(pools[1:primaryIdx+1], pools[0:primaryIdx])
		pools[0] = primary
	}

	base.Status = domain.QuotaStatusOK
	base.Pools = pools
	return base
}

func decodeAgyEnvelope(raw []byte) (agyUsageEnvelope, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return agyUsageEnvelope{}, false
	}
	var env agyUsageEnvelope
	if json.Unmarshal(trimmed, &env) == nil && hasAgyEnvelopeShape(env) {
		return env, true
	}
	// Fall back to scanning NDJSON lines from the end in case the CLI emitted
	// stream-json records alongside the final command result.
	lines := bytes.Split(trimmed, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var candidate agyUsageEnvelope
		if json.Unmarshal(line, &candidate) == nil && hasAgyEnvelopeShape(candidate) {
			return candidate, true
		}
	}
	return agyUsageEnvelope{}, false
}

func hasAgyEnvelopeShape(env agyUsageEnvelope) bool {
	return env.Command != nil || env.Data != nil || len(env.Groups) > 0 || len(env.Error) > 0 || strings.TrimSpace(env.Status) != ""
}

func selectAgyPrimaryGroupIndex(groups []agyUsageGroup) int {
	for i, group := range groups {
		if isAgyGeminiGroup(group) {
			return i
		}
	}
	if len(groups) == 1 {
		return 0
	}
	return -1
}

func isAgyGeminiGroup(group agyUsageGroup) bool {
	if strings.Contains(strings.ToLower(group.Name), "gemini") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(group.ID), "gemini") {
		return true
	}
	for _, b := range group.Buckets {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(b.ID)), "gemini-") {
			return true
		}
	}
	return false
}

func mapAgyGroupToPool(group agyUsageGroup, index int, isPrimary bool) domain.QuotaPool {
	name := strings.TrimSpace(group.Name)
	id := deriveAgyPoolID(group, index, isPrimary)
	if name == "" {
		name = id
	}
	windows := make([]domain.QuotaWindow, 0, len(group.Buckets))
	for _, b := range group.Buckets {
		kind, durationMins := classifyAgyWindow(b.Window)
		remFrac := 0.0
		if b.RemainingFraction != nil {
			remFrac = clampFloat(*b.RemainingFraction, 0, 1)
		}
		remPct := roundPercent(remFrac * 100)
		usedPct := roundPercent(100 - remPct)
		var resetAt *time.Time
		if rawTime := strings.TrimSpace(b.ResetTime); rawTime != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, rawTime); err == nil {
				u := parsed.UTC()
				resetAt = &u
			} else if parsed, err := time.Parse(time.RFC3339, rawTime); err == nil {
				u := parsed.UTC()
				resetAt = &u
			}
		}
		windows = append(windows, domain.QuotaWindow{
			Kind:             kind,
			RemainingPercent: remPct,
			UsedPercent:      usedPct,
			DurationMinutes:  durationMins,
			ResetAt:          resetAt,
			Disabled:         b.Disabled,
		})
	}
	sortQuotaWindows(windows)
	return domain.QuotaPool{
		ID:        id,
		Name:      name,
		IsPrimary: isPrimary,
		Windows:   windows,
	}
}

func deriveAgyPoolID(group agyUsageGroup, index int, isPrimary bool) string {
	if id := strings.TrimSpace(group.ID); id != "" {
		return id
	}
	for _, b := range group.Buckets {
		bid := strings.TrimSpace(b.ID)
		if bid == "" {
			continue
		}
		win := strings.TrimSpace(b.Window)
		if win != "" && strings.HasSuffix(strings.ToLower(bid), "-"+strings.ToLower(win)) {
			prefix := strings.TrimSpace(bid[:len(bid)-len(win)-1])
			if prefix != "" {
				return prefix
			}
		}
		if prefix, _, ok := strings.Cut(bid, "-"); ok && strings.TrimSpace(prefix) != "" {
			return strings.TrimSpace(prefix)
		}
	}
	if isPrimary {
		return "gemini"
	}
	if slug := slugifyPoolName(group.Name); slug != "" {
		return slug
	}
	return fmt.Sprintf("pool-%d", index+1)
}

func slugifyPoolName(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case !lastDash && b.Len() > 0:
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func classifyAgyWindow(raw string) (domain.QuotaWindowKind, int) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "5h":
		return domain.QuotaWindowKind5h, 300
	case "weekly":
		return domain.QuotaWindowKindWeekly, 10080
	default:
		return domain.QuotaWindowKindOther, 0
	}
}

func sortQuotaWindows(windows []domain.QuotaWindow) {
	rank := func(kind domain.QuotaWindowKind) int {
		switch kind {
		case domain.QuotaWindowKind5h:
			return 0
		case domain.QuotaWindowKindWeekly:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(windows, func(i, j int) bool {
		return rank(windows[i].Kind) < rank(windows[j].Kind)
	})
}

func clampFloat(v, lo, hi float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func roundPercent(v float64) float64 {
	return math.Round(clampFloat(v, 0, 100)*100) / 100
}

func extractAgyErrorText(raw []byte) string {
	env, ok := decodeAgyEnvelope(raw)
	if !ok {
		return ""
	}
	return extractEnvelopeError(env)
}

func extractEnvelopeError(env agyUsageEnvelope) string {
	if env.Command != nil {
		if msg := decodeJSONErrorField(env.Command.Error); msg != "" {
			return msg
		}
		if strings.EqualFold(strings.TrimSpace(env.Command.Status), "error") && strings.TrimSpace(env.Command.Message) != "" {
			return strings.TrimSpace(env.Command.Message)
		}
	}
	if msg := decodeJSONErrorField(env.Error); msg != "" {
		return msg
	}
	if strings.EqualFold(strings.TrimSpace(env.Status), "error") && strings.TrimSpace(env.Message) != "" {
		return strings.TrimSpace(env.Message)
	}
	return ""
}

func decodeJSONErrorField(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Message string `json:"message"`
		Error   string `json:"error"`
		Code    string `json:"code"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		return firstNonEmpty(obj.Message, obj.Error, obj.Code)
	}
	return ""
}

func isAuthErrorText(s string) bool {
	lower := strings.ToLower(s)
	for _, needle := range []string{
		"unauthenticated",
		"not authenticated",
		"not logged in",
		"login required",
		"sign in",
		"please log in",
		"auth required",
		"authentication required",
		"no credentials",
		"token expired",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func formatAgyRunError(runErr error, stdout []byte) string {
	if msg := sanitizeQuotaMessage(extractAgyErrorText(stdout)); msg != "" {
		return msg
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) {
		return fmt.Sprintf("agy usage exited with status %d", exitErr.ExitCode())
	}
	return "failed to query agy usage"
}

func sanitizeQuotaMessage(raw string) string {
	line := strings.TrimSpace(raw)
	if line == "" {
		return ""
	}
	if i := strings.IndexAny(line, "\r\n"); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	// Strip anything resembling email addresses or bearer tokens before surfacing.
	lower := strings.ToLower(line)
	if strings.Contains(line, "@") || strings.Contains(lower, "bearer ") || strings.Contains(lower, "ya29.") || strings.Contains(lower, "sk-") {
		return "agy usage failed"
	}
	return truncateUTF8Runes(line, maxQuotaErrLen)
}

func truncateUTF8Runes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:i]) + "…"
		}
		count++
	}
	return s
}

func safeQuotaLabel(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 48 || strings.ContainsAny(v, "@\r\n") {
		return ""
	}
	return v
}

func safeOpaqueAccountID(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 128 || strings.ContainsAny(v, "@ \t\r\n") {
		return ""
	}
	return v
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// resolveBinary locates the executable once against either an explicit path
// (when binary contains a path separator) or PATH inside the scrubbed env.
func resolveBinary(binary string, env []string) (string, error) {
	binary = strings.TrimSpace(binary)
	if binary == "" {
		return "", exec.ErrNotFound
	}
	if strings.ContainsRune(binary, filepath.Separator) {
		info, err := os.Stat(binary)
		if err != nil {
			return "", err
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return "", os.ErrPermission
		}
		return binary, nil
	}
	var pathVal string
	for _, entry := range env {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			pathVal = v
			break
		}
	}
	if pathVal == "" {
		return "", exec.ErrNotFound
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, binary)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if !filepath.IsAbs(candidate) {
			if abs, absErr := filepath.Abs(candidate); absErr == nil {
				return abs, nil
			}
			if !strings.ContainsRune(candidate, filepath.Separator) {
				return "." + string(filepath.Separator) + candidate, nil
			}
		}
		return candidate, nil
	}
	return "", exec.ErrNotFound
}
