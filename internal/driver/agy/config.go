package agy

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const HarnessName = "agy"

// Config configures the Antigravity CLI ACP driver.
type Config struct {
	BinaryPath string
	// ExtraEnv injects additional environment variables into the scrubbed child env.
	ExtraEnv map[string]string
	// AppDataDir selects the passive journal observer's root directory.
	// When empty, the observer uses ANTIGRAVITY_APP_DATA_DIR or the CLI's default location.
	AppDataDir               string
	InitTimeout              time.Duration
	ModelListCacheTTL        time.Duration
	ModelListFailureCooldown time.Duration
	ModelListTimeout         time.Duration
	QuotaTimeout             time.Duration
	InterruptTimeout         time.Duration
	CloseGrace               time.Duration
	MaxFrameBytes            int
	MaxWriteFrameBytes       int
	// Models, when non-nil, overrides discovery and is safe to use without agy.
	Models []domain.ModelInfo
	// EnableJournalObserver defaults to true when nil.
	EnableJournalObserver *bool
}

func (c Config) withDefaults() Config {
	if c.BinaryPath == "" {
		c.BinaryPath = "agy"
	}
	if c.InitTimeout <= 0 {
		c.InitTimeout = 30 * time.Second
	}
	if c.ModelListTimeout <= 0 {
		c.ModelListTimeout = 15 * time.Second
	}
	if c.QuotaTimeout <= 0 {
		c.QuotaTimeout = 15 * time.Second
	}
	if c.ModelListCacheTTL <= 0 {
		c.ModelListCacheTTL = 5 * time.Minute
	}
	if c.ModelListFailureCooldown <= 0 {
		c.ModelListFailureCooldown = 15 * time.Second
	}
	if c.InterruptTimeout <= 0 {
		c.InterruptTimeout = 5 * time.Second
	}
	if c.CloseGrace <= 0 {
		c.CloseGrace = 500 * time.Millisecond
	}
	c.MaxFrameBytes, c.MaxWriteFrameBytes = transport.ResolveFrameLimits(c.MaxFrameBytes, c.MaxWriteFrameBytes)
	return c
}

func resolveAppDataDir(cfg Config, launchEnv map[string]string) string {
	for _, candidate := range []string{
		launchEnv["ANTIGRAVITY_APP_DATA_DIR"],
		cfg.ExtraEnv["ANTIGRAVITY_APP_DATA_DIR"],
		cfg.AppDataDir,
		os.Getenv("ANTIGRAVITY_APP_DATA_DIR"),
	} {
		if dir := strings.TrimSpace(candidate); dir != "" {
			if abs, err := filepath.Abs(dir); err == nil {
				return abs
			}
			return dir
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func hasExplicitAppDataDir(cfg Config, launchEnv map[string]string) bool {
	return strings.TrimSpace(launchEnv["ANTIGRAVITY_APP_DATA_DIR"]) != "" ||
		strings.TrimSpace(cfg.ExtraEnv["ANTIGRAVITY_APP_DATA_DIR"]) != "" ||
		strings.TrimSpace(cfg.AppDataDir) != ""
}
