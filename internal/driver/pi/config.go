package pi

import (
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

const (
	HarnessName                = "pi"
	defaultLateResponseTimeout = 5 * time.Minute
)

// Config configures a Pi RPC driver.
type Config struct {
	BinaryPath string
	// AnalysisRoot holds empty working directories for new analysis histories.
	AnalysisRoot string
	// ExtraEnv injects additional environment variables into the scrubbed child env.
	ExtraEnv                 map[string]string
	InitTimeout              time.Duration
	ModelListTimeout         time.Duration
	ModelListCacheTTL        time.Duration
	ModelListFailureCooldown time.Duration
	InterruptTimeout         time.Duration
	LateResponseTimeout      time.Duration
	CloseGrace               time.Duration
	MaxFrameBytes            int
	MaxWriteFrameBytes       int
	// Models overrides catalog discovery when non-nil.
	Models []domain.ModelInfo
}

func (c Config) withDefaults() Config {
	if c.BinaryPath == "" {
		c.BinaryPath = "pi"
	}
	if c.InitTimeout <= 0 {
		c.InitTimeout = 30 * time.Second
	}
	if c.ModelListTimeout <= 0 {
		c.ModelListTimeout = 15 * time.Second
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
	if c.LateResponseTimeout <= 0 {
		c.LateResponseTimeout = defaultLateResponseTimeout
	}
	if c.CloseGrace <= 0 {
		c.CloseGrace = 500 * time.Millisecond
	}
	c.MaxFrameBytes, c.MaxWriteFrameBytes = transport.ResolveFrameLimits(c.MaxFrameBytes, c.MaxWriteFrameBytes)
	return c
}
