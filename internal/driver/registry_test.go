package driver_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/claude"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

func TestDefaultRegistry(t *testing.T) {
	codexModels := []domain.ModelInfo{{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: []string{"low", "high"}}}
	reg := driver.NewDefaultRegistry(codex.Config{Models: codexModels}, agy.Config{Models: []domain.ModelInfo{}}, pi.Config{Models: []domain.ModelInfo{}}, claude.Config{BinaryPath: t.TempDir() + "/missing-claude"})

	names := reg.Names()
	if len(names) != 4 || names[0] != "agy" || names[1] != "claude" || names[2] != "codex" || names[3] != "pi" {
		t.Fatalf("expected [agy claude codex pi], got %v", names)
	}

	d, err := reg.Get("codex")
	if err != nil {
		t.Fatalf("Get(codex) failed: %v", err)
	}
	if d.Name() != "codex" {
		t.Fatalf("unexpected driver name %q", d.Name())
	}

	if _, err := reg.Get("unknown"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unknown harness, got %v", err)
	}

	caps, err := reg.Capabilities(context.Background())
	if err != nil {
		t.Fatalf("Capabilities failed: %v", err)
	}
	if len(caps) != 4 || caps[1].Harness != "claude" || caps[0].Harness != "agy" || caps[2].Harness != "codex" || caps[3].Harness != "pi" {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
}
func TestMain(m *testing.M) { transport.MaybeRunWatchdog(); os.Exit(m.Run()) }
