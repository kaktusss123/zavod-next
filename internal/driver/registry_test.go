package driver_test

import (
	"context"
	"errors"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
)

func TestDefaultRegistry(t *testing.T) {
	reg := driver.NewDefaultRegistry(codex.Config{Models: codex.DefaultModels()})

	names := reg.Names()
	if len(names) != 1 || names[0] != "codex" {
		t.Fatalf("expected [codex], got %v", names)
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
	if len(caps) != 1 || caps[0].Harness != "codex" {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
}
