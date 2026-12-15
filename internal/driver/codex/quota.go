package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.QuotaProvider = (*Driver)(nil)

const maxCodexQuotaErrLen = 160

type codexRateLimitWindowWire struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int     `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"`
}

type codexRateLimitSnapshotWire struct {
	LimitID   string                    `json:"limitId"`
	LimitName *string                   `json:"limitName"`
	Primary   *codexRateLimitWindowWire `json:"primary"`
	Secondary *codexRateLimitWindowWire `json:"secondary"`
	PlanType  *string                   `json:"planType"`
	AccountID *string                   `json:"accountId"`
}

type codexRateLimitsReadResponse struct {
	RateLimits          *codexRateLimitSnapshotWire            `json:"rateLimits"`
	RateLimitsByLimitID map[string]*codexRateLimitSnapshotWire `json:"rateLimitsByLimitId"`
	PlanType            *string                                `json:"planType"`
	AccountID           *string                                `json:"accountId"`
}

type codexAccountReadResponse struct {
	RequiresOpenAIAuth *bool `json:"requiresOpenaiAuth"`
	Account            *struct {
		Type      string `json:"type"`
		PlanType  string `json:"planType"`
		AccountID string `json:"accountId"`
	} `json:"account"`
}

// FetchQuota probes subscription rate limits via `codex app-server`.
// It prefers reusing an active warm shared app-server when one is running, and
// otherwise spawns a short-lived app-server process and closes it cleanly.
func (d *Driver) FetchQuota(ctx context.Context) (domain.HarnessQuota, error) {
	if err := ctx.Err(); err != nil {
		return domain.HarnessQuota{}, err
	}
	now := time.Now().UTC()
	timeout := d.cfg.QuotaTimeout
	if timeout <= 0 {
		timeout = defaultQuotaTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if warm := d.pickWarmServerTransport(); warm != nil {
		quota, err := d.queryQuotaOnTransport(probeCtx, warm, now)
		if err == nil {
			return quota, nil
		}
		if ctx.Err() != nil {
			return domain.HarnessQuota{}, ctx.Err()
		}
		if errors.Is(err, transport.ErrAuthRequired) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusUnauthenticated,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
			}, nil
		}
		// If the shared server exited or closed while we were querying it (including
		// SIGTERM or non-zero exit when the last active session closes), fall back
		// once to a fresh short-lived app-server while probeCtx still has budget.
		if probeCtx.Err() != nil || !shouldFallbackFromWarmTransport(warm, err) {
			return domain.HarnessQuota{
				Harness:   HarnessName,
				Status:    domain.QuotaStatusError,
				Pools:     []domain.QuotaPool{},
				FetchedAt: now,
				Error:     sanitizeCodexQuotaError(err),
			}, nil
		}
	}

	quota, err := d.fetchQuotaFresh(probeCtx, now)
	if err == nil {
		return quota, nil
	}
	if ctx.Err() != nil {
		return domain.HarnessQuota{}, ctx.Err()
	}
	switch {
	case transport.ProbeFailure(err) == domain.HarnessMissing:
		return domain.HarnessQuota{
			Harness:   HarnessName,
			Status:    domain.QuotaStatusUnavailable,
			Pools:     []domain.QuotaPool{},
			FetchedAt: now,
		}, nil
	case errors.Is(err, transport.ErrAuthRequired):
		return domain.HarnessQuota{
			Harness:   HarnessName,
			Status:    domain.QuotaStatusUnauthenticated,
			Pools:     []domain.QuotaPool{},
			FetchedAt: now,
		}, nil
	default:
		return domain.HarnessQuota{
			Harness:   HarnessName,
			Status:    domain.QuotaStatusError,
			Pools:     []domain.QuotaPool{},
			FetchedAt: now,
			Error:     sanitizeCodexQuotaError(err),
		}, nil
	}
}

func (d *Driver) pickWarmServerTransport() *transport.JsonRpcStdioTransport {
	d.launchMu.RLock()
	defer d.launchMu.RUnlock()
	for _, srv := range d.servers {
		if srv == nil || srv.tr == nil || len(srv.members) == 0 {
			continue
		}
		select {
		case <-srv.ready:
		default:
			continue
		}
		select {
		case <-srv.tr.Done():
			continue
		default:
		}
		return srv.tr
	}
	return nil
}

func (d *Driver) fetchQuotaFresh(ctx context.Context, now time.Time) (_ domain.HarnessQuota, err error) {
	tr, err := transport.Start(ctx, d.baseTransportConfig())
	if tr != nil {
		defer func() {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			defer closeCancel()
			err = errors.Join(err, d.closeTr(closeCtx, tr), tr.ProcessStartError())
		}()
	}
	if err != nil {
		return domain.HarnessQuota{}, err
	}
	if err := d.initialize(ctx, tr); err != nil {
		return domain.HarnessQuota{}, err
	}
	return d.queryQuotaOnTransport(ctx, tr, now)
}

func (d *Driver) queryQuotaOnTransport(
	ctx context.Context,
	tr *transport.JsonRpcStdioTransport,
	now time.Time,
) (domain.HarnessQuota, error) {
	rlRes := tr.Call(ctx, "account/rateLimits/read", struct{}{}, nil)
	if rlRes.Err != nil {
		// Check account/read only after a live RPC rejection to distinguish
		// signed-out state from generic RPC errors.
		if rlRes.RPCError != nil {
			if _, _, acctErr := readCodexAccountMeta(ctx, tr); errors.Is(acctErr, transport.ErrAuthRequired) {
				return domain.HarnessQuota{}, transport.ErrAuthRequired
			}
		}
		return domain.HarnessQuota{}, fmt.Errorf("codex account/rateLimits/read: %w", rlRes.Err)
	}

	var rl codexRateLimitsReadResponse
	if err := json.Unmarshal(rlRes.Result, &rl); err != nil {
		return domain.HarnessQuota{}, fmt.Errorf("decode codex account/rateLimits/read response: %w", err)
	}

	planType, accountID, pools := mapCodexRateLimits(rl)
	if len(pools) == 0 || planType == "" || accountID == "" {
		acctPlan, acctID, acctErr := readCodexAccountMeta(ctx, tr)
		if errors.Is(acctErr, transport.ErrAuthRequired) {
			return domain.HarnessQuota{}, transport.ErrAuthRequired
		}
		if acctErr == nil {
			if planType == "" {
				planType = acctPlan
			}
			if accountID == "" {
				accountID = acctID
			}
		}
	}

	return domain.HarnessQuota{
		Harness:   HarnessName,
		Status:    domain.QuotaStatusOK,
		PlanType:  planType,
		AccountID: accountID,
		Pools:     pools,
		FetchedAt: now,
	}, nil
}

func readCodexAccountMeta(ctx context.Context, tr *transport.JsonRpcStdioTransport) (planType, accountID string, err error) {
	res := tr.Call(ctx, "account/read", map[string]bool{"refreshToken": false}, nil)
	if res.Err != nil {
		return "", "", res.Err
	}
	var state codexAccountReadResponse
	if err := json.Unmarshal(res.Result, &state); err != nil {
		return "", "", err
	}
	if state.RequiresOpenAIAuth != nil && *state.RequiresOpenAIAuth && state.Account == nil {
		return "", "", transport.ErrAuthRequired
	}
	if state.Account == nil {
		return "", "", nil
	}
	return safeCodexLabel(state.Account.PlanType), safeCodexAccountID(state.Account.AccountID), nil
}

func mapCodexRateLimits(rl codexRateLimitsReadResponse) (planType, accountID string, pools []domain.QuotaPool) {
	pools = []domain.QuotaPool{}
	planType = safeCodexLabel(derefString(rl.PlanType))
	accountID = safeCodexAccountID(derefString(rl.AccountID))

	primarySnap := rl.RateLimits
	if primarySnap == nil && rl.RateLimitsByLimitID != nil {
		primarySnap = rl.RateLimitsByLimitID["codex"]
	}

	primaryID := ""
	if primarySnap != nil {
		if planType == "" {
			planType = safeCodexLabel(derefString(primarySnap.PlanType))
		}
		if accountID == "" {
			accountID = safeCodexAccountID(derefString(primarySnap.AccountID))
		}
		id := strings.TrimSpace(primarySnap.LimitID)
		if id == "" {
			id = "codex"
		}
		primaryID = id
		name := strings.TrimSpace(derefString(primarySnap.LimitName))
		if name == "" {
			name = "Codex"
		}
		windows := mapCodexSnapshotWindows(primarySnap)
		if len(windows) > 0 {
			pools = append(pools, domain.QuotaPool{
				ID:        id,
				Name:      name,
				IsPrimary: true,
				Windows:   windows,
			})
		}
	}

	if len(rl.RateLimitsByLimitID) > 0 {
		keys := make([]string, 0, len(rl.RateLimitsByLimitID))
		for k := range rl.RateLimitsByLimitID {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		seenIDs := map[string]struct{}{}
		if primaryID != "" {
			seenIDs[strings.ToLower(primaryID)] = struct{}{}
		}
		for _, key := range keys {
			snap := rl.RateLimitsByLimitID[key]
			if snap == nil {
				continue
			}
			if planType == "" {
				planType = safeCodexLabel(derefString(snap.PlanType))
			}
			if accountID == "" {
				accountID = safeCodexAccountID(derefString(snap.AccountID))
			}
			id := strings.TrimSpace(snap.LimitID)
			if id == "" {
				id = strings.TrimSpace(key)
			}
			if id == "" {
				continue
			}
			normID := strings.ToLower(id)
			if _, dup := seenIDs[normID]; dup {
				continue
			}
			seenIDs[normID] = struct{}{}

			windows := mapCodexSnapshotWindows(snap)
			if len(windows) == 0 {
				continue
			}
			name := strings.TrimSpace(derefString(snap.LimitName))
			if name == "" {
				name = id
			}
			pools = append(pools, domain.QuotaPool{
				ID:        id,
				Name:      name,
				IsPrimary: false,
				Windows:   windows,
			})
		}
	}

	return planType, accountID, pools
}

func mapCodexSnapshotWindows(snap *codexRateLimitSnapshotWire) []domain.QuotaWindow {
	if snap == nil {
		return nil
	}
	windows := make([]domain.QuotaWindow, 0, 2)
	for _, raw := range []*codexRateLimitWindowWire{snap.Primary, snap.Secondary} {
		if raw == nil {
			continue
		}
		windows = append(windows, mapCodexWindow(*raw))
	}
	sortCodexWindows(windows)
	return windows
}

// mapCodexWindow classifies every Codex window strictly by windowDurationMins
// rather than slot name (`primary`/`secondary`), because single-window plans
// (such as OpenAI Pro) report the weekly window in `primary`.
func mapCodexWindow(w codexRateLimitWindowWire) domain.QuotaWindow {
	dur := 0
	if w.WindowDurationMins != nil && *w.WindowDurationMins > 0 {
		dur = *w.WindowDurationMins
	}
	var kind domain.QuotaWindowKind
	switch {
	case dur > 0 && dur <= 360:
		kind = domain.QuotaWindowKind5h
	case dur >= 1440:
		kind = domain.QuotaWindowKindWeekly
	default:
		kind = domain.QuotaWindowKindOther
	}

	used := 0.0
	if w.UsedPercent != nil {
		used = roundCodexPercent(*w.UsedPercent)
	}
	remaining := roundCodexPercent(100 - used)

	var resetAt *time.Time
	if w.ResetsAt != nil && *w.ResetsAt > 0 {
		ts := *w.ResetsAt
		var parsed time.Time
		if ts > 1_000_000_000_000 {
			parsed = time.UnixMilli(ts).UTC()
		} else {
			parsed = time.Unix(ts, 0).UTC()
		}
		resetAt = &parsed
	}

	return domain.QuotaWindow{
		Kind:             kind,
		RemainingPercent: remaining,
		UsedPercent:      used,
		DurationMinutes:  dur,
		ResetAt:          resetAt,
	}
}

func sortCodexWindows(windows []domain.QuotaWindow) {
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

func roundCodexPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		v = 0
	} else if v > 100 {
		v = 100
	}
	return math.Round(v*100) / 100
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func safeCodexLabel(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 48 || strings.ContainsAny(v, "@\r\n") {
		return ""
	}
	return v
}

func safeCodexAccountID(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || len(v) > 128 || strings.ContainsAny(v, "@ \t\r\n") {
		return ""
	}
	return v
}

func sanitizeCodexQuotaError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "codex quota request timed out"
	}
	var rpcErr *transport.RPCError
	if errors.As(err, &rpcErr) {
		msg := strings.TrimSpace(rpcErr.Message)
		if i := strings.IndexAny(msg, "\r\n"); i >= 0 {
			msg = strings.TrimSpace(msg[:i])
		}
		lower := strings.ToLower(msg)
		if msg != "" && !strings.Contains(msg, "@") && !strings.Contains(lower, "bearer ") && !strings.Contains(lower, "sk-") {
			return truncateUTF8Runes(msg, maxCodexQuotaErrLen)
		}
		return fmt.Sprintf("codex RPC error (%d)", rpcErr.Code)
	}
	return "failed to query codex quotas"
}

func shouldFallbackFromWarmTransport(warm *transport.JsonRpcStdioTransport, err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *transport.RPCError
	if errors.As(err, &rpcErr) {
		return false
	}
	if errors.Is(err, transport.ErrTransportClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, os.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) {
		return true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return true
	}
	select {
	case <-warm.Done():
		return true
	default:
		return false
	}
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
