package codex_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestFetchQuotaClassifiesByWindowDurationMins(t *testing.T) {
	t.Run("openai_pro_weekly_only_in_primary_slot", func(t *testing.T) {
		rateLimits := `{
			"rateLimits": {
				"limitId": "codex",
				"limitName": null,
				"primary": {"usedPercent": 24, "windowDurationMins": 10080, "resetsAt": 1765900000},
				"secondary": null,
				"planType": "pro"
			},
			"rateLimitsByLimitId": {
				"codex": {
					"limitId": "codex",
					"primary": {"usedPercent": 24, "windowDurationMins": 10080, "resetsAt": 1765900000},
					"secondary": null,
					"planType": "pro"
				},
				"codex_spark": {
					"limitId": "codex_spark",
					"limitName": "Codex Spark",
					"primary": {"usedPercent": 15, "windowDurationMins": 300, "resetsAt": 1765810000},
					"secondary": {"usedPercent": 60, "windowDurationMins": 10080, "resetsAt": 1765900000}
				}
			}
		}`
		account := `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt","email":"secret@example.com","planType":"pro","accountId":"acc_pro_123"}}`
		d := dynamicFakeDriver("quota", map[string]string{
			"ZAVOD_CODEX_RATE_LIMITS": rateLimits,
			"ZAVOD_CODEX_ACCOUNT":     account,
		}, nil)

		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota error: %v", err)
		}
		if got.Harness != "codex" || got.Status != domain.QuotaStatusOK {
			t.Fatalf("unexpected header: %+v", got)
		}
		if got.PlanType != "pro" || got.AccountID != "acc_pro_123" {
			t.Fatalf("planType=%q accountId=%q, want pro / acc_pro_123", got.PlanType, got.AccountID)
		}
		if strings.Contains(got.AccountID, "@") || strings.Contains(got.PlanType, "@") {
			t.Fatalf("PII leaked into quota response: %+v", got)
		}
		// Must not duplicate "codex" from rateLimitsByLimitId; must include codex_spark as secondary.
		if len(got.Pools) != 2 {
			t.Fatalf("pools len = %d, want 2: %+v", len(got.Pools), got.Pools)
		}
		primary := got.Pools[0]
		if !primary.IsPrimary || primary.ID != "codex" || primary.Name != "Codex" {
			t.Fatalf("primary pool = %+v", primary)
		}
		if len(primary.Windows) != 1 {
			t.Fatalf("pro primary windows = %+v, want 1 weekly window", primary.Windows)
		}
		w := primary.Windows[0]
		if w.Kind != domain.QuotaWindowKindWeekly || w.DurationMinutes != 10080 ||
			w.UsedPercent != 24 || w.RemainingPercent != 76 ||
			w.ResetAt == nil || !w.ResetAt.Equal(time.Unix(1765900000, 0).UTC()) {
			t.Fatalf("pro weekly window = %+v", w)
		}

		secondary := got.Pools[1]
		if secondary.IsPrimary || secondary.ID != "codex_spark" || secondary.Name != "Codex Spark" {
			t.Fatalf("secondary pool = %+v", secondary)
		}
		if len(secondary.Windows) != 2 ||
			secondary.Windows[0].Kind != domain.QuotaWindowKind5h ||
			secondary.Windows[1].Kind != domain.QuotaWindowKindWeekly {
			t.Fatalf("secondary windows = %+v, want [5h, weekly]", secondary.Windows)
		}
	})

	t.Run("openai_plus_dual_window_and_reversed_slots", func(t *testing.T) {
		// Even when primary is weekly (10080) and secondary is 5h (300), windows must be
		// classified strictly by windowDurationMins and ordered 5h before weekly.
		rateLimits := `{
			"rateLimits": {
				"limitId": "codex",
				"primary": {"usedPercent": 80.5, "windowDurationMins": 10080, "resetsAt": 1765900000},
				"secondary": {"usedPercent": 12.25, "windowDurationMins": 300, "resetsAt": 1765805000},
				"planType": "plus"
			}
		}`
		d := dynamicFakeDriver("quota", map[string]string{
			"ZAVOD_CODEX_RATE_LIMITS": rateLimits,
			"ZAVOD_CODEX_ACCOUNT":     `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt","email":"plus@example.com","planType":"plus"}}`,
		}, nil)

		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota error: %v", err)
		}
		if got.Status != domain.QuotaStatusOK || got.PlanType != "plus" || len(got.Pools) != 1 {
			t.Fatalf("got = %+v", got)
		}
		wins := got.Pools[0].Windows
		if len(wins) != 2 {
			t.Fatalf("windows = %+v, want 2", wins)
		}
		if wins[0].Kind != domain.QuotaWindowKind5h || wins[0].UsedPercent != 12.25 || wins[0].RemainingPercent != 87.75 || wins[0].DurationMinutes != 300 {
			t.Fatalf("first window = %+v, want 5h", wins[0])
		}
		if wins[1].Kind != domain.QuotaWindowKindWeekly || wins[1].UsedPercent != 80.5 || wins[1].RemainingPercent != 19.5 || wins[1].DurationMinutes != 10080 {
			t.Fatalf("second window = %+v, want weekly", wins[1])
		}
	})
}

func TestFetchQuotaReusesWarmSharedAppServer(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "warm.log")
	projectDir := filepath.Join(dir, "proj")
	wsDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))

	rateLimits := `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":10,"windowDurationMins":10080,"resetsAt":1765900000},"planType":"pro"}}`
	d := dynamicFakeDriver("quota", map[string]string{
		"ZAVOD_CODEX_LOG_FILE":    logPath,
		"ZAVOD_CODEX_RATE_LIMITS": rateLimits,
		"ZAVOD_CODEX_ACCOUNT":     `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt","planType":"pro","accountId":"acc_warm"}}`,
	}, func(cfg *codex.Config) {
		cfg.ShareAppServer = true
	})

	sess, err := d.Start(t.Context(), domain.LaunchSpec{
		SessionID:       "s-warm",
		LaunchAttemptID: 1,
		WorkspaceDir:    wsDir,
		PermissionMode:  "on-request",
		Projects:        []domain.ProjectRef{{Name: "proj", CanonicalPath: projectDir, Kind: domain.ProjectKindDir}},
	}, nil, nil)
	if err != nil {
		t.Fatalf("Start warm shared session: %v", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sess.Close(closeCtx)
	}()

	got, err := d.FetchQuota(t.Context())
	if err != nil {
		t.Fatalf("FetchQuota on warm server: %v", err)
	}
	if got.Status != domain.QuotaStatusOK || len(got.Pools) != 1 || got.Pools[0].Windows[0].RemainingPercent != 90 {
		t.Fatalf("unexpected warm quota: %+v", got)
	}
	// Warm reuse must NOT spawn a second app-server (`initialize` appears exactly once).
	if count := countLogOccurrences(t, logPath, `"method":"initialize"`); count != 1 {
		t.Fatalf("initialize count = %d, want 1 (warm reuse)", count)
	}
	if count := countLogOccurrences(t, logPath, `"method":"account/rateLimits/read"`); count != 1 {
		t.Fatalf("rateLimits/read count = %d, want 1", count)
	}
}

func TestFetchQuotaFallsBackWhenWarmSharedAppServerExitsMidQuery(t *testing.T) {
	rateLimits := `{"rateLimits":{"limitId":"codex","primary":{"usedPercent":35,"windowDurationMins":10080,"resetsAt":1765900000},"planType":"pro"}}`
	account := `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt","planType":"pro","accountId":"acc_fallback"}}`

	t.Run("non_zero_exit", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "fallback-exit.log")
		markerPath := filepath.Join(dir, "warm-crash-once.marker")
		projectDir := filepath.Join(dir, "proj")
		wsDir := filepath.Join(dir, "ws")
		if err := os.MkdirAll(projectDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(wsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))

		d := dynamicFakeDriver("quota_warm_exit_nonzero", map[string]string{
			"ZAVOD_CODEX_LOG_FILE":    logPath,
			"ZAVOD_CODEX_MARKER_FILE": markerPath,
			"ZAVOD_CODEX_RATE_LIMITS": rateLimits,
			"ZAVOD_CODEX_ACCOUNT":     account,
		}, func(cfg *codex.Config) {
			cfg.ShareAppServer = true
		})

		sess, err := d.Start(t.Context(), domain.LaunchSpec{
			SessionID:       "s-warm-crash",
			LaunchAttemptID: 1,
			WorkspaceDir:    wsDir,
			PermissionMode:  "on-request",
			Projects:        []domain.ProjectRef{{Name: "proj", CanonicalPath: projectDir, Kind: domain.ProjectKindDir}},
		}, nil, nil)
		if err != nil {
			t.Fatalf("Start warm shared session: %v", err)
		}
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = sess.Close(closeCtx)
		}()

		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota fallback error: %v", err)
		}
		if got.Status != domain.QuotaStatusOK || len(got.Pools) != 1 || got.Pools[0].Windows[0].RemainingPercent != 65 {
			t.Fatalf("got = %+v, want QuotaStatusOK with 65%% remaining", got)
		}
		if count := countLogOccurrences(t, logPath, `"method":"initialize"`); count != 2 {
			t.Fatalf("initialize count = %d, want 2 (warm + fresh fallback)", count)
		}
		if count := countLogOccurrences(t, logPath, `"method":"account/rateLimits/read"`); count != 2 {
			t.Fatalf("rateLimits/read count = %d, want 2", count)
		}
	})

	t.Run("last_session_close_sigterm_mid_query", func(t *testing.T) {
		dir := t.TempDir()
		logPath := filepath.Join(dir, "fallback-sigterm.log")
		markerPath := filepath.Join(dir, "warm-inflight.marker")
		projectDir := filepath.Join(dir, "proj")
		wsDir := filepath.Join(dir, "ws")
		if err := os.MkdirAll(projectDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(wsDir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("CODEX_HOME", filepath.Join(dir, "codex-home"))

		d := dynamicFakeDriver("quota_warm_sigterm", map[string]string{
			"ZAVOD_CODEX_LOG_FILE":    logPath,
			"ZAVOD_CODEX_MARKER_FILE": markerPath,
			"ZAVOD_CODEX_RATE_LIMITS": rateLimits,
			"ZAVOD_CODEX_ACCOUNT":     account,
		}, func(cfg *codex.Config) {
			cfg.ShareAppServer = true
		})

		sess, err := d.Start(t.Context(), domain.LaunchSpec{
			SessionID:       "s-warm-sigterm",
			LaunchAttemptID: 1,
			WorkspaceDir:    wsDir,
			PermissionMode:  "on-request",
			Projects:        []domain.ProjectRef{{Name: "proj", CanonicalPath: projectDir, Kind: domain.ProjectKindDir}},
		}, nil, nil)
		if err != nil {
			t.Fatalf("Start warm shared session: %v", err)
		}

		type fetchRes struct {
			q   domain.HarnessQuota
			err error
		}
		resCh := make(chan fetchRes, 1)
		go func() {
			q, fetchErr := d.FetchQuota(t.Context())
			resCh <- fetchRes{q: q, err: fetchErr}
		}()

		// Wait until the warm shared server has received account/rateLimits/read, then
		// close the last active session so shared.go terminates the server with SIGTERM.
		deadline := time.Now().Add(3 * time.Second)
		for {
			if _, statErr := os.Stat(markerPath); statErr == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for warm server to receive quota query")
			}
			time.Sleep(10 * time.Millisecond)
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := sess.Close(closeCtx); err != nil {
			t.Fatalf("sess.Close: %v", err)
		}

		res := <-resCh
		if res.err != nil {
			t.Fatalf("FetchQuota fallback error: %v", res.err)
		}
		if res.q.Status != domain.QuotaStatusOK || len(res.q.Pools) != 1 || res.q.Pools[0].Windows[0].RemainingPercent != 65 {
			t.Fatalf("got = %+v, want QuotaStatusOK with 65%% remaining", res.q)
		}
		if count := countLogOccurrences(t, logPath, `"method":"initialize"`); count != 2 {
			t.Fatalf("initialize count = %d, want 2 (warm + fresh fallback)", count)
		}
	})
}

func TestFetchQuotaFailureModes(t *testing.T) {
	t.Run("missing_binary", func(t *testing.T) {
		d := codex.New(codex.Config{
			BinaryPath:   filepath.Join(t.TempDir(), "nonexistent-codex"),
			QuotaTimeout: 2 * time.Second,
		})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusUnavailable || got.Error != "" {
			t.Fatalf("got = %+v, want unavailable", got)
		}
	})

	t.Run("unauthenticated_requires_openai_auth", func(t *testing.T) {
		d := dynamicFakeDriver("quota", map[string]string{
			"ZAVOD_CODEX_RATE_LIMITS": "auth_error",
			"ZAVOD_CODEX_ACCOUNT":     `{"requiresOpenaiAuth":true,"account":null}`,
		}, nil)
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusUnauthenticated || got.Error != "" {
			t.Fatalf("got = %+v, want unauthenticated", got)
		}
	})

	t.Run("rpc_failure", func(t *testing.T) {
		d := dynamicFakeDriver("quota", map[string]string{
			"ZAVOD_CODEX_RATE_LIMITS": "rpc_error",
			"ZAVOD_CODEX_ACCOUNT":     `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt"}}`,
		}, nil)
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusError || got.Error == "" {
			t.Fatalf("got = %+v, want error", got)
		}
	})

	t.Run("truncates_multibyte_utf8_rpc_error_safely", func(t *testing.T) {
		longMsg := "Ошибка: " + strings.Repeat("ж🚀", 120)
		d := dynamicFakeDriver("quota", map[string]string{
			"ZAVOD_CODEX_RATE_LIMITS": "rpc_error:" + longMsg,
			"ZAVOD_CODEX_ACCOUNT":     `{"requiresOpenaiAuth":true,"account":{"type":"chatgpt"}}`,
		}, nil)
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusError || got.Error == "" {
			t.Fatalf("got = %+v, want error", got)
		}
		if !utf8.ValidString(got.Error) {
			t.Fatalf("truncated error is invalid UTF-8: %q", got.Error)
		}
		if !strings.HasSuffix(got.Error, "…") {
			t.Fatalf("truncated error missing ellipsis: %q", got.Error)
		}
		if runes := utf8.RuneCountInString(got.Error); runes > 161 {
			t.Fatalf("truncated error rune count = %d, want <= 161: %q", runes, got.Error)
		}
	})
}
