package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/drivertest"
)

func writeFakeAgyQuotaCLI(t *testing.T, body string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "fake-agy.sh")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatalf("write fake agy CLI: %v", err)
	}
	return bin
}

func TestFetchQuotaParsesGeminiPrimaryAndDisabledSecondaryBucket(t *testing.T) {
	// Secondary pool intentionally appears BEFORE Gemini Models in raw JSON so we
	// prove Gemini Models is promoted to index 0 with IsPrimary=true while
	// Claude and GPT models stays secondary and preserves disabled=true on 3p-5h.
	payload := `{
  "command": {
    "name": "usage",
    "status": "ok",
    "data": {
      "groups": [
        {
          "name": "Claude and GPT models",
          "buckets": [
            {
              "id": "3p-5h",
              "window": "5h",
              "remaining_fraction": 0.4,
              "disabled": true
            },
            {
              "id": "3p-weekly",
              "window": "weekly",
              "remaining_fraction": 0.0,
              "reset_time": "2026-12-20T12:00:00Z"
            }
          ]
        },
        {
          "name": "Gemini Models",
          "buckets": [
            {
              "id": "gemini-weekly",
              "window": "weekly",
              "remaining_fraction": 0.85,
              "reset_time": "2026-12-21T08:30:00Z"
            },
            {
              "id": "gemini-5h",
              "window": "5h",
              "remaining_fraction": 0.3,
              "reset_time": "2026-12-15T06:00:00Z"
            }
          ]
        }
      ]
    }
  }
}`
	argsLog := filepath.Join(t.TempDir(), "args.log")
	bin := writeFakeAgyQuotaCLI(t,
		`printf '%s\n' "$*" > `+drivertest.ShellQuote(argsLog)+`
echo "E1215 04:42:36.675214 1 main.go:835] noisy stderr log" >&2
cat <<'JSON'
`+payload+`
JSON`)

	d := New(Config{BinaryPath: bin, QuotaTimeout: 5 * time.Second})
	got, err := d.FetchQuota(t.Context())
	if err != nil {
		t.Fatalf("FetchQuota error: %v", err)
	}
	if got.Harness != "agy" || got.Status != domain.QuotaStatusOK || got.Error != "" {
		t.Fatalf("unexpected header: %+v", got)
	}
	if len(got.Pools) != 2 {
		t.Fatalf("pools count = %d, want 2: %+v", len(got.Pools), got.Pools)
	}

	// Verify exact invocation args.
	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read args log: %v", err)
	}
	if strings.TrimSpace(string(rawArgs)) != "usage --json" {
		t.Fatalf("cli args = %q, want %q", strings.TrimSpace(string(rawArgs)), "usage --json")
	}

	// Primary pool must be Gemini Models ordered first with 5h before weekly.
	gemini := got.Pools[0]
	if !gemini.IsPrimary || gemini.ID != "gemini" || gemini.Name != "Gemini Models" {
		t.Fatalf("primary pool = %+v, want Gemini Models primary", gemini)
	}
	if len(gemini.Windows) != 2 {
		t.Fatalf("gemini windows = %+v, want 2", gemini.Windows)
	}
	if gemini.Windows[0].Kind != domain.QuotaWindowKind5h ||
		gemini.Windows[0].RemainingPercent != 30 ||
		gemini.Windows[0].UsedPercent != 70 ||
		gemini.Windows[0].DurationMinutes != 300 ||
		gemini.Windows[0].Disabled ||
		gemini.Windows[0].ResetAt == nil ||
		!gemini.Windows[0].ResetAt.Equal(time.Date(2026, 12, 15, 6, 0, 0, 0, time.UTC)) {
		t.Fatalf("gemini 5h window = %+v", gemini.Windows[0])
	}
	if gemini.Windows[1].Kind != domain.QuotaWindowKindWeekly ||
		gemini.Windows[1].RemainingPercent != 85 ||
		gemini.Windows[1].UsedPercent != 15 ||
		gemini.Windows[1].DurationMinutes != 10080 {
		t.Fatalf("gemini weekly window = %+v", gemini.Windows[1])
	}

	// Secondary pool must be Claude and GPT models with IsPrimary=false and honest disabled=true on 3p-5h.
	thirdParty := got.Pools[1]
	if thirdParty.IsPrimary || thirdParty.ID != "3p" || thirdParty.Name != "Claude and GPT models" {
		t.Fatalf("secondary pool = %+v, want non-primary 3p", thirdParty)
	}
	if len(thirdParty.Windows) != 2 {
		t.Fatalf("3p windows = %+v, want 2", thirdParty.Windows)
	}
	if thirdParty.Windows[0].Kind != domain.QuotaWindowKind5h ||
		!thirdParty.Windows[0].Disabled ||
		thirdParty.Windows[0].ResetAt != nil ||
		thirdParty.Windows[0].RemainingPercent != 40 ||
		thirdParty.Windows[0].UsedPercent != 60 {
		t.Fatalf("3p 5h disabled window = %+v", thirdParty.Windows[0])
	}
	if thirdParty.Windows[1].Kind != domain.QuotaWindowKindWeekly ||
		thirdParty.Windows[1].Disabled ||
		thirdParty.Windows[1].RemainingPercent != 0 ||
		thirdParty.Windows[1].UsedPercent != 100 ||
		thirdParty.Windows[1].ResetAt == nil {
		t.Fatalf("3p weekly window = %+v", thirdParty.Windows[1])
	}
}

func TestFetchQuotaLaunchSpecAndEnvScrubbing(t *testing.T) {
	t.Setenv("ZAVOD_TEST_SECRET", "top-secret-value")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("AGY_CUSTOM_REGION", "eu-west")

	envLog := filepath.Join(t.TempDir(), "env.log")
	realBin := writeFakeAgyQuotaCLI(t,
		`printf 'zavod=%s|aws=%s|agy=%s|custom=%s\n' "$ZAVOD_TEST_SECRET" "$AWS_SECRET_ACCESS_KEY" "$AGY_CUSTOM_REGION" "$CUSTOM_PROXY_FLAG" > `+drivertest.ShellQuote(envLog)+`
printf '{"command":{"status":"ok","data":{"groups":[{"name":"Solo Pool","buckets":[{"id":"solo-weekly","window":"weekly","remaining_fraction":0.5}]}]}}}'`)

	wrapperLog := filepath.Join(t.TempDir(), "wrapper.log")
	wrapperBin := drivertest.WriteLaunchWrapper(t, wrapperLog)

	d := New(Config{BinaryPath: "/nonexistent/default-agy", QuotaTimeout: 5 * time.Second})
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{wrapperBin, "--wrapped", realBin},
		Env: map[string]string{
			"HTTPS_PROXY":       "http://proxy.corp:8443",
			"CUSTOM_PROXY_FLAG": "yes",
		},
	})

	got, err := d.FetchQuota(t.Context())
	if err != nil {
		t.Fatalf("FetchQuota error: %v", err)
	}
	if got.Status != domain.QuotaStatusOK || len(got.Pools) != 1 || !got.Pools[0].IsPrimary {
		t.Fatalf("single group should become primary: %+v", got)
	}

	rawEnv, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatalf("read env log: %v", err)
	}
	wantEnv := "zavod=|aws=|agy=eu-west|custom=yes"
	if strings.TrimSpace(string(rawEnv)) != wantEnv {
		t.Fatalf("env = %q, want %q", strings.TrimSpace(string(rawEnv)), wantEnv)
	}
}

func TestFetchQuotaResolvesBareBinaryFromLaunchSpecEnvPATH(t *testing.T) {
	shadowDir := t.TempDir()
	binDir := t.TempDir()
	const binName = "zavod-custom-agy-quota-cli"

	// Non-executable file earlier in PATH must be skipped in favor of the executable binary later in PATH.
	if err := os.WriteFile(filepath.Join(shadowDir, binName), []byte("#!/bin/sh\nexit 99\n"), 0o600); err != nil {
		t.Fatalf("write non-executable shadow file: %v", err)
	}
	script := "#!/bin/sh\nprintf '{\"command\":{\"status\":\"ok\",\"data\":{\"groups\":[{\"name\":\"Gemini Models\",\"buckets\":[{\"id\":\"gemini-5h\",\"window\":\"5h\",\"remaining_fraction\":0.75}]}]}}}'\n"
	if err := os.WriteFile(filepath.Join(binDir, binName), []byte(script), 0o700); err != nil {
		t.Fatalf("write executable binary: %v", err)
	}

	d := New(Config{BinaryPath: "/nonexistent/default-agy", QuotaTimeout: 5 * time.Second})
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Command: []string{binName},
		Env: map[string]string{
			"PATH": shadowDir + string(os.PathListSeparator) + binDir,
		},
	})

	got, err := d.FetchQuota(t.Context())
	if err != nil {
		t.Fatalf("FetchQuota error: %v", err)
	}
	if got.Status != domain.QuotaStatusOK || len(got.Pools) != 1 || got.Pools[0].Windows[0].RemainingPercent != 75 {
		t.Fatalf("got = %+v, want QuotaStatusOK with 75%% remaining", got)
	}
}

func TestFetchQuotaFailureModes(t *testing.T) {
	t.Run("missing_binary", func(t *testing.T) {
		d := New(Config{BinaryPath: filepath.Join(t.TempDir(), "missing-agy")})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusUnavailable || got.Error != "" {
			t.Fatalf("got = %+v, want unavailable without error", got)
		}
	})

	t.Run("unauthenticated_from_stderr", func(t *testing.T) {
		bin := writeFakeAgyQuotaCLI(t, `echo "Error: user is not authenticated; please log in" >&2; exit 1`)
		d := New(Config{BinaryPath: bin})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusUnauthenticated || got.Error != "" {
			t.Fatalf("got = %+v, want unauthenticated", got)
		}
	})

	t.Run("unauthenticated_from_json", func(t *testing.T) {
		bin := writeFakeAgyQuotaCLI(t, `printf '{"command":{"status":"error","error":"Login required"}}'`)
		d := New(Config{BinaryPath: bin})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusUnauthenticated {
			t.Fatalf("got = %+v, want unauthenticated", got)
		}
	})

	t.Run("invalid_json", func(t *testing.T) {
		bin := writeFakeAgyQuotaCLI(t, `printf 'not-json'`)
		d := New(Config{BinaryPath: bin})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusError || got.Error == "" {
			t.Fatalf("got = %+v, want error", got)
		}
	})

	t.Run("sanitizes_email_and_tokens_from_errors", func(t *testing.T) {
		bin := writeFakeAgyQuotaCLI(t, `printf '{"command":{"status":"error","error":"quota failed for alice@example.com with Bearer secret123"}}'`)
		d := New(Config{BinaryPath: bin})
		got, err := d.FetchQuota(t.Context())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusError {
			t.Fatalf("status = %q, want error", got.Status)
		}
		if strings.Contains(got.Error, "alice@example.com") || strings.Contains(got.Error, "secret123") {
			t.Fatalf("error leaked PII/token: %q", got.Error)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		bin := writeFakeAgyQuotaCLI(t, `sleep 5`)
		d := New(Config{BinaryPath: bin, QuotaTimeout: 120 * time.Millisecond})
		got, err := d.FetchQuota(context.Background())
		if err != nil {
			t.Fatalf("FetchQuota err = %v", err)
		}
		if got.Status != domain.QuotaStatusError || !strings.Contains(got.Error, "timed out") {
			t.Fatalf("got = %+v, want timeout error", got)
		}
	})

	t.Run("truncates_multibyte_utf8_error_safely", func(t *testing.T) {
		longMsg := "Ошибка: " + strings.Repeat("ж🚀", 120)
		bin := writeFakeAgyQuotaCLI(t, `printf '{"command":{"status":"error","error":"`+longMsg+`"}}'`)
		d := New(Config{BinaryPath: bin})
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
		if runes := utf8.RuneCountInString(got.Error); runes > maxQuotaErrLen+1 {
			t.Fatalf("truncated error rune count = %d, want <= %d: %q", runes, maxQuotaErrLen+1, got.Error)
		}
	})
}
