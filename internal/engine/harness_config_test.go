package engine_test

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/engine"
)

type configurableMockDriver struct {
	name          string
	defaultBinary string

	mu      sync.Mutex
	applied []domain.HarnessLaunchSpec
}

var (
	_ domain.HarnessDriver             = (*configurableMockDriver)(nil)
	_ domain.ConfigurableHarnessDriver = (*configurableMockDriver)(nil)
)

func (d *configurableMockDriver) Name() string { return d.name }

func (d *configurableMockDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}

func (d *configurableMockDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, errors.New("not used")
}

func (d *configurableMockDriver) DefaultBinary() string {
	return d.defaultBinary
}

func (d *configurableMockDriver) ApplyLaunchSpec(spec domain.HarnessLaunchSpec) {
	d.mu.Lock()
	d.applied = append(d.applied, spec.Clone())
	d.mu.Unlock()
}

func (d *configurableMockDriver) appliedSpecs() []domain.HarnessLaunchSpec {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]domain.HarnessLaunchSpec, len(d.applied))
	for i, s := range d.applied {
		out[i] = s.Clone()
	}
	return out
}

type plainMockDriver struct {
	name string
}

func (d *plainMockDriver) Name() string { return d.name }

func (d *plainMockDriver) Capabilities(context.Context) (domain.Capabilities, error) {
	return domain.Capabilities{Harness: d.name}, nil
}

func (d *plainMockDriver) Start(
	context.Context,
	domain.LaunchSpec,
	func(domain.RuntimeLease) error,
	domain.DriverEventSink,
) (domain.DriverSession, error) {
	return nil, errors.New("not used")
}

func TestHarnessLaunchConfig_PersistReloadApplyAndReset(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dataDir := t.TempDir()

	agyDrv := &configurableMockDriver{name: "agy", defaultBinary: "/opt/bin/agy"}
	codexDrv := &configurableMockDriver{name: "codex", defaultBinary: "codex"}
	piDrv := &configurableMockDriver{name: "pi", defaultBinary: "/usr/local/bin/pi"}
	alphaDrv := &plainMockDriver{name: "alpha"}
	zetaDrv := &plainMockDriver{name: "zeta"}

	eng, err := engine.New(engine.Config{
		DataDir: dataDir,
		Store:   newMockStore("node-1", "epoch-1"),
		Drivers: map[string]domain.HarnessDriver{
			"zeta":  zetaDrv,
			"pi":    piDrv,
			"alpha": alphaDrv,
			"codex": codexDrv,
			"agy":   agyDrv,
		},
	})
	if err != nil {
		t.Fatalf("engine.New: %v", err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("eng.Start: %v", err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()

	// Initial GET returns deterministic order: agy, codex, pi, alpha, zeta.
	initial, err := eng.GetHarnessLaunchConfig(ctx)
	if err != nil {
		t.Fatalf("GetHarnessLaunchConfig: %v", err)
	}
	wantOrder := []string{"agy", "codex", "pi", "alpha", "zeta"}
	gotOrder := make([]string, len(initial.Harnesses))
	for i, e := range initial.Harnesses {
		gotOrder[i] = e.Harness
		if e.Command == nil || len(e.Command) != 0 {
			t.Fatalf("entry %q Command = %#v, want non-nil empty slice", e.Harness, e.Command)
		}
		if e.Env == nil || len(e.Env) != 0 {
			t.Fatalf("entry %q Env = %#v, want non-nil empty map", e.Harness, e.Env)
		}
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("order = %v, want %v", gotOrder, wantOrder)
	}
	if initial.Harnesses[0].DefaultBinary != "/opt/bin/agy" || initial.Harnesses[3].DefaultBinary != "alpha" {
		t.Fatalf("unexpected default binaries: %+v", initial.Harnesses)
	}

	// Set overrides and verify file permissions + live driver application.
	updated, err := eng.SetHarnessLaunchConfig(ctx, domain.NodeHarnessLaunchConfig{
		Harnesses: map[string]domain.HarnessLaunchSpec{
			"agy": {
				Command: []string{"proxychains4", "-q", "agy"},
				Env:     map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8080"},
			},
			"codex": {
				Env: map[string]string{"NO_PROXY": "localhost,127.0.0.1"},
			},
		},
	})
	if err != nil {
		t.Fatalf("SetHarnessLaunchConfig: %v", err)
	}
	if !slices.Equal(updated.Harnesses[0].Command, []string{"proxychains4", "-q", "agy"}) ||
		updated.Harnesses[0].Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" {
		t.Fatalf("unexpected agy state: %+v", updated.Harnesses[0])
	}
	if updated.Harnesses[1].Env["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Fatalf("unexpected codex state: %+v", updated.Harnesses[1])
	}

	// Mutating returned state must not leak into engine state.
	updated.Harnesses[0].Command[0] = "tampered"
	updated.Harnesses[0].Env["HTTPS_PROXY"] = "tampered"
	refetched, err := eng.GetHarnessLaunchConfig(ctx)
	if err != nil {
		t.Fatalf("GetHarnessLaunchConfig after mutation: %v", err)
	}
	if refetched.Harnesses[0].Command[0] != "proxychains4" || refetched.Harnesses[0].Env["HTTPS_PROXY"] != "http://127.0.0.1:8080" {
		t.Fatalf("returned state aliased internal state: %+v", refetched.Harnesses[0])
	}

	// Verify file exists with 0600 permissions.
	cfgPath := filepath.Join(dataDir, "harnesses.json")
	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("Stat(%s): %v", cfgPath, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("harnesses.json mode = %o, want 0600", fi.Mode().Perm())
	}

	// Verify ApplyLaunchSpec was called on all configurable drivers.
	if specs := agyDrv.appliedSpecs(); len(specs) != 1 || !slices.Equal(specs[0].Command, []string{"proxychains4", "-q", "agy"}) {
		t.Fatalf("agy applied specs = %+v", specs)
	}
	if specs := codexDrv.appliedSpecs(); len(specs) != 1 || specs[0].Env["NO_PROXY"] != "localhost,127.0.0.1" {
		t.Fatalf("codex applied specs = %+v", specs)
	}
	if specs := piDrv.appliedSpecs(); len(specs) != 1 || !specs[0].IsEmpty() {
		t.Fatalf("pi applied specs = %+v, want single empty spec", specs)
	}

	// Unknown harness validation failure must not mutate persisted or live config.
	if _, err := eng.SetHarnessLaunchConfig(ctx, domain.NodeHarnessLaunchConfig{
		Harnesses: map[string]domain.HarnessLaunchSpec{
			"unknown": {Command: []string{"unknown"}},
		},
	}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("unknown harness err = %v, want ErrBadRequest", err)
	}
	if len(agyDrv.appliedSpecs()) != 1 {
		t.Fatalf("invalid Set mutated drivers: %+v", agyDrv.appliedSpecs())
	}

	// Reload on a new Engine instance using the same DataDir.
	agyDrv2 := &configurableMockDriver{name: "agy", defaultBinary: "/opt/bin/agy"}
	codexDrv2 := &configurableMockDriver{name: "codex", defaultBinary: "codex"}
	piDrv2 := &configurableMockDriver{name: "pi", defaultBinary: "/usr/local/bin/pi"}

	eng2, err := engine.New(engine.Config{
		DataDir: dataDir,
		Store:   newMockStore("node-1", "epoch-2"),
		Drivers: map[string]domain.HarnessDriver{
			"agy":   agyDrv2,
			"codex": codexDrv2,
			"pi":    piDrv2,
		},
	})
	if err != nil {
		t.Fatalf("engine.New #2: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("eng2.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	if specs := agyDrv2.appliedSpecs(); len(specs) != 1 ||
		!slices.Equal(specs[0].Command, []string{"proxychains4", "-q", "agy"}) ||
		!maps.Equal(specs[0].Env, map[string]string{"HTTPS_PROXY": "http://127.0.0.1:8080"}) {
		t.Fatalf("reloaded agy applied specs = %+v", specs)
	}
	if specs := codexDrv2.appliedSpecs(); len(specs) != 1 ||
		!maps.Equal(specs[0].Env, map[string]string{"NO_PROXY": "localhost,127.0.0.1"}) {
		t.Fatalf("reloaded codex applied specs = %+v", specs)
	}

	// Reset all harnesses to empty; verify ApplyLaunchSpec receives empty spec and disk stores {"harnesses":{}}.
	resetState, err := eng2.SetHarnessLaunchConfig(ctx, domain.NodeHarnessLaunchConfig{
		Harnesses: map[string]domain.HarnessLaunchSpec{},
	})
	if err != nil {
		t.Fatalf("SetHarnessLaunchConfig reset: %v", err)
	}
	for _, entry := range resetState.Harnesses {
		if len(entry.Command) != 0 || len(entry.Env) != 0 {
			t.Fatalf("entry %q not cleared after reset: %+v", entry.Harness, entry)
		}
	}
	if specs := agyDrv2.appliedSpecs(); len(specs) != 2 || !specs[1].IsEmpty() {
		t.Fatalf("agy after reset = %+v, want second call empty", specs)
	}
	if specs := codexDrv2.appliedSpecs(); len(specs) != 2 || !specs[1].IsEmpty() {
		t.Fatalf("codex after reset = %+v, want second call empty", specs)
	}
	fi, err = os.Stat(cfgPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("harnesses.json after reset stat = (%v, %v), want 0600", fi, err)
	}
}

func TestHarnessLaunchConfig_StartFailsOnCorruptOrInvalidFile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
	}{
		{name: "corrupt json", content: "{not-json"},
		{name: "null json", content: "null"},
		{name: "reserved env key", content: `{"harnesses":{"agy":{"env":{"ZAVOD_WATCHDOG_MODE":"1"}}}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dataDir, "harnesses.json"), []byte(tc.content), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}
			eng, err := engine.New(engine.Config{
				DataDir: dataDir,
				Store:   newMockStore("node-1", "epoch-1"),
				Drivers: map[string]domain.HarnessDriver{
					"agy": &configurableMockDriver{name: "agy", defaultBinary: "agy"},
				},
			})
			if err != nil {
				t.Fatalf("engine.New: %v", err)
			}
			if err := eng.Start(context.Background()); err == nil {
				_ = eng.Shutdown(context.Background())
				t.Fatalf("expected Start() to fail for %s", tc.name)
			}
		})
	}
}
