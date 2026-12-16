package driver_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/agy"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	"github.com/kaktusss123/zavod-next/internal/driver/pi"
)

func TestDefaultRegistry(t *testing.T) {
	codexModels := []domain.ModelInfo{{ID: "gpt-5.4", DisplayName: "GPT-5.4", ThinkingLevels: []string{"low", "high"}}}
	reg := driver.NewDefaultRegistry(codex.Config{Models: codexModels}, agy.Config{Models: []domain.ModelInfo{}}, pi.Config{Models: []domain.ModelInfo{}})

	names := reg.Names()
	if len(names) != 3 || names[0] != "agy" || names[1] != "codex" || names[2] != "pi" {
		t.Fatalf("expected [agy codex pi], got %v", names)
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
	if len(caps) != 3 || caps[0].Harness != "agy" || caps[1].Harness != "codex" || caps[2].Harness != "pi" {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
}
