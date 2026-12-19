package pi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

type testSink struct {
	events  chan domain.NewStreamEvent
	dialogs chan domain.Dialog
	cancels chan string
	exits   chan error
	onOpen  func(domain.Dialog) error
}

func newTestSink() *testSink {
	return &testSink{
		events: make(chan domain.NewStreamEvent, 64), dialogs: make(chan domain.Dialog, 16),
		cancels: make(chan string, 16), exits: make(chan error, 1),
	}
}

func (s *testSink) OnEvent(_ context.Context, event domain.NewStreamEvent) error {
	s.events <- event
	return nil
}

func (*testSink) OnStreamUpsert(context.Context, domain.Stream) error { return nil }

func (s *testSink) OnDialogOpen(_ context.Context, dialog domain.Dialog) error {
	if s.onOpen != nil {
		return s.onOpen(dialog)
	}
	s.dialogs <- dialog
	return nil
}

func (s *testSink) OnDialogCancel(_ context.Context, id string) error {
	s.cancels <- id
	return nil
}

func (s *testSink) OnProcessExit(_ context.Context, _ int64, err error) { s.exits <- err }

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for subprocess event")
		var zero T
		return zero
	}
}

func fakeConfig(t *testing.T, behavior string) (Config, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(t.TempDir(), "trace.jsonl")
	t.Setenv(fakeTraceEnv, trace)
	t.Setenv(fakeBehaviorEnv, behavior)
	return Config{BinaryPath: exe, CloseGrace: 50 * time.Millisecond, InterruptTimeout: 2 * time.Second}, trace
}

func launchSpec(t *testing.T) domain.LaunchSpec {
	t.Helper()
	return domain.LaunchSpec{SessionID: "test-session", LaunchAttemptID: 1, WorkspaceDir: t.TempDir()}
}

func startSession(t *testing.T, d *Driver, spec domain.LaunchSpec, sink domain.DriverEventSink) domain.DriverSession {
	t.Helper()
	session, err := d.Start(t.Context(), spec, nil, sink)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSession(t, session) })
	return session
}

func closeSession(t *testing.T, s domain.DriverSession) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Errorf("close Pi session: %v", err)
	}
}

func readTrace(t *testing.T, trace string) []fakeTrace {
	t.Helper()
	file, err := os.Open(trace)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var rows []fakeTrace
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var row fakeTrace
		if err := json.Unmarshal(scanner.Bytes(), &row); err == nil {
			rows = append(rows, row)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

func countCommands(rows []fakeTrace, command string) int {
	count := 0
	for _, row := range rows {
		if row.Request.Type == command {
			count++
		}
	}
	return count
}

func awaitTrace(t *testing.T, trace string, match func(fakeTrace) bool) fakeTrace {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, row := range readTrace(t, trace) {
			if match(row) {
				return row
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected command did not reach Pi")
	return fakeTrace{}
}

func TestCapabilitiesCatalogTTLAndConcurrentProbe(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	cfg.ModelListCacheTTL = 500 * time.Millisecond
	d := New(cfg)
	const callers = 12
	start := make(chan struct{})
	results := make(chan domain.Capabilities, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			<-start
			got, _ := d.Capabilities(t.Context())
			results <- got
		})
	}
	close(start)
	wg.Wait()
	close(results)
	for got := range results {
		if got.Availability != domain.HarnessReady || got.Harness != HarnessName || !got.SupportsNativeResume || !got.SupportsSteer || !got.SupportsThinking ||
			got.SupportsSubagents || len(got.PermissionModes) != 0 || got.DialogAnswerMode != domain.DialogAckModeWrittenToStdin {
			t.Fatalf("unexpected capabilities %+v", got)
		}
		want := []domain.ModelInfo{
			{ID: "example/mapped", DisplayName: "example/mapped", Provider: "example", IsDefault: true,
				ThinkingLevels: []string{"minimal", "medium", "high", "xhigh", "max"}},
			{ID: "example/plain", DisplayName: "Plain", Provider: "example"},
			{ID: "other/base", DisplayName: "other/base", Provider: "other", ThinkingLevels: []string{"off", "minimal", "low", "medium", "high"}},
			{ID: "other/strict", DisplayName: "other/strict", Provider: "other", ThinkingLevels: []string{"off", "minimal", "low", "medium", "high"}},
		}
		if !reflect.DeepEqual(got.Models, want) {
			t.Fatalf("models: got %+v, want %+v", got.Models, want)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"baseUrl", "Authorization", "test-secret", "fake.example", "cost"} {
			if strings.Contains(string(raw), forbidden) {
				t.Fatalf("capabilities leaked catalog metadata: %s", forbidden)
			}
		}
		got.Models[0].ThinkingLevels[0] = "changed"
	}
	cached, _ := d.Capabilities(t.Context())
	if cached.Models[0].ThinkingLevels[0] != "minimal" {
		t.Fatal("catalog was mutated through a capabilities result")
	}
	rows := readTrace(t, trace)
	if len(rows) != 2 || rows[0].Request.Type != "get_state" || rows[1].Request.Type != "get_available_models" ||
		!slices.Equal(rows[0].Args, []string{"--mode", "rpc", "--no-session"}) {
		t.Fatalf("unexpected cold probe: %+v", rows)
	}
	if _, err := os.Stat(rows[0].Cwd); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temporary probe cwd remains: %v", err)
	}
	defer d.Close()
	time.Sleep(cfg.ModelListCacheTTL + 20*time.Millisecond)
	got, _ := d.Capabilities(t.Context())
	if len(got.Models) != 4 {
		t.Fatalf("SWR expired read dropped models: %+v", got.Models)
	}
	deadline := time.Now().Add(2 * time.Second)
	for countCommands(readTrace(t, trace), "get_available_models") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if countCommands(readTrace(t, trace), "get_available_models") != 2 {
		t.Fatal("catalog was not refreshed after TTL")
	}
}

func TestCapabilitiesFallbackAndFailureCooldown(t *testing.T) {
	cfg, trace := fakeConfig(t, "reject-catalog")
	cfg.ModelListFailureCooldown = 250 * time.Millisecond
	d := New(cfg)
	defer d.Close()
	for range 4 {
		got, err := d.Capabilities(t.Context())
		if err != nil || len(got.Models) != 0 || got.Harness != HarnessName || !got.SupportsNativeResume {
			t.Fatalf("expected fallback capabilities, got %+v %v", got, err)
		}
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 1 {
		t.Fatalf("expected one failed probe during cooldown, got %d", got)
	}
	time.Sleep(cfg.ModelListFailureCooldown + 20*time.Millisecond)
	_, _ = d.Capabilities(t.Context())
	deadline := time.Now().Add(2 * time.Second)
	for countCommands(readTrace(t, trace), "get_available_models") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 2 {
		t.Fatalf("expected another probe after cooldown, got %d", got)
	}

	missing := New(Config{BinaryPath: filepath.Join(t.TempDir(), "missing"), ModelListTimeout: time.Second})
	got, err := missing.Capabilities(t.Context())
	if err != nil || got.Availability != domain.HarnessMissing || got.Harness != HarnessName || len(got.Models) != 0 {
		t.Fatalf("missing CLI should leave capabilities usable: got %+v %v", got, err)
	}
}

func TestSpawnLeasePrecedesFirstFrame(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	d := New(cfg)
	spec := launchSpec(t)
	var lease domain.RuntimeLease
	s, err := d.Start(t.Context(), spec, func(l domain.RuntimeLease) error {
		lease = l
		if len(readTrace(t, trace)) != 0 {
			t.Fatal("Pi received RPC before spawn was recorded")
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSession(t, s) })
	if lease.PGID <= 0 || lease.PID != s.PID() || lease.PGID != s.PGID() ||
		lease.SessionID != spec.SessionID || lease.LaunchAttemptID != spec.LaunchAttemptID || lease.ProcessIdentity == "" {
		t.Fatalf("unexpected runtime lease %+v", lease)
	}
	if countCommands(readTrace(t, trace), "get_state") != 1 {
		t.Fatal("handshake never reached Pi")
	}
}

func TestSpawnLeaseRejectionKillsProcessGroup(t *testing.T) {
	cfg, trace := fakeConfig(t, "group")
	d := New(cfg)
	rejected := errors.New("lease refused")
	var lease domain.RuntimeLease
	var child int
	s, err := d.Start(t.Context(), launchSpec(t), func(l domain.RuntimeLease) error {
		lease = l
		child = awaitTrace(t, trace, func(row fakeTrace) bool { return row.ChildPID > 0 }).ChildPID
		return rejected
	}, nil)
	if s != nil || !errors.Is(err, rejected) {
		t.Fatalf("got session %v, error %v", s, err)
	}
	if child == 0 || lease.PGID <= 0 || countCommands(readTrace(t, trace), "get_state") != 0 {
		t.Fatalf("unexpected spawn trace: %+v", readTrace(t, trace))
	}
	assertGroupGone(t, lease.PGID)
}

func assertGroupGone(t *testing.T, pgid int) {
	t.Helper()
	if alive, err := process.GroupAlive(pgid, 0); err != nil || alive {
		t.Fatalf("PGID %d alive=%v error=%v", pgid, alive, err)
	}
}

func TestSessionMCPExtensionLifecycle(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	spec := launchSpec(t)
	spec.WorkspaceDir = filepath.Join(spec.WorkspaceDir, "quote \" and space")
	if err := os.Mkdir(spec.WorkspaceDir, 0700); err != nil {
		t.Fatal(err)
	}
	spec.Projects = []domain.ProjectRef{{CanonicalPath: t.TempDir()}}
	sink := newTestSink()
	session := startSession(t, New(cfg), spec, sink)
	row := readTrace(t, trace)[0]
	i := slices.Index(row.Args, "--extension")
	if i < 0 || i+1 >= len(row.Args) {
		t.Fatalf("missing MCP extension: %q", row.Args)
	}
	path := row.Args[i+1]
	for _, name := range []string{path, filepath.Dir(path)} {
		if info, err := os.Stat(name); err != nil || info.Mode().Perm()&0277 != 0 {
			t.Fatalf("extension must be private and read-only: %s (%v)", name, err)
		}
	}
	if strings.HasPrefix(path, spec.WorkspaceDir) || strings.HasPrefix(path, spec.Projects[0].CanonicalPath) {
		t.Fatalf("extension installed into agent work area: %s", path)
	}
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	command, _ := json.Marshal(cfg.BinaryPath)
	args, _ := json.Marshal([]string{"mcp", "--session-dir", spec.WorkspaceDir})
	for _, part := range []string{`pi.registerMcpServer("zavod"`, string(command), string(args), `"direct"`} {
		if !strings.Contains(string(source), part) {
			t.Fatalf("extension missing %s: %s", part, source)
		}
	}
	closeSession(t, session)
	// A node can exit as soon as Close returns, before it receives the exit event.
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("extension directory still present: %v", err)
	}
	_ = receive(t, sink.exits)
}

func TestSessionConfigurationAndNativeResume(t *testing.T) {
	cfg, trace := fakeConfig(t, "")
	d := New(cfg)
	spec := launchSpec(t)
	spec.ModelID, spec.ThinkingLevel = "example/models/fast", "low"
	first := startSession(t, d, spec, nil)
	id := first.NativeSessionID()
	if filepath.Ext(id) != ".jsonl" || filepath.Base(filepath.Dir(id)) != "pi-sessions" {
		t.Fatalf("unexpected session file %q", id)
	}
	if _, err := os.Stat(id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh get_state should accept a lazily created path: %v", err)
	}
	rows := readTrace(t, trace)
	if len(rows) != 3 || rows[1].Request.Provider != "example" || rows[1].Request.ModelID != "models/fast" ||
		rows[2].Request.Level != "low" || rows[0].Request.Params != nil {
		t.Fatalf("unexpected RPC handshake %+v", rows)
	}
	got := first.SendInput(t.Context(), domain.TurnInput{TurnID: "first", Text: "hello"}, domain.DeliveryGuard{})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	closeSession(t, first)
	spec.NativeSessionID = id
	spec.LaunchAttemptID++
	resumed := startSession(t, d, spec, nil)
	if resumed.NativeSessionID() != id {
		t.Fatalf("expected native session %q, got %q", id, resumed.NativeSessionID())
	}
	resume := awaitTrace(t, trace, func(row fakeTrace) bool { return slices.Contains(row.Args, "--session") })
	if !slices.Contains(resume.Args, "--extension") {
		t.Fatal("resumed session missing MCP extension")
	}
	if i := slices.Index(resume.Args, "--session"); resume.Args[i+1] != id {
		t.Fatalf("resume did not use validated session file: %+v", resume.Args)
	}
	closeSession(t, resumed)
	if err := os.Remove(id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Start(t.Context(), spec, nil, nil); !errors.Is(err, domain.ErrNativeSessionNotFound) {
		t.Fatalf("expected missing native session error, got %v", err)
	}
	spec.AllowMissingNativeSession = true
	replacement := startSession(t, d, spec, nil)
	if replacement.NativeSessionID() == "" || replacement.NativeSessionID() == id {
		t.Fatalf("missing file was not replaced: %q", replacement.NativeSessionID())
	}
	spec.NativeSessionID = filepath.Join(spec.WorkspaceDir, "other.jsonl")
	if _, err := d.Start(t.Context(), spec, nil, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected forbidden error for native path outside private directory, got %v", err)
	}
	spec.NativeSessionID = id
	if err := os.Symlink(filepath.Join(spec.WorkspaceDir, "other.jsonl"), id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Start(t.Context(), spec, nil, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected forbidden error for native symlink, got %v", err)
	}
}

func TestFailedHandshakeStopsGroup(t *testing.T) {
	cfg, _ := fakeConfig(t, "reject-model")
	d := New(cfg)
	spec := launchSpec(t)
	spec.ModelID = "example/rejected"
	var pgid int
	session, err := d.Start(t.Context(), spec, func(l domain.RuntimeLease) error { pgid = l.PGID; return nil }, nil)
	if session != nil || err == nil || !strings.Contains(err.Error(), "model rejected") || pgid <= 0 {
		t.Fatalf("unexpected handshake outcome: session %v, error %v, pgid %d", session, err, pgid)
	}
	assertGroupGone(t, pgid)
}

func TestStreamingTurnSettlesAfterRetry(t *testing.T) {
	cfg, _ := fakeConfig(t, "")
	sink := newTestSink()
	s := startSession(t, New(cfg), launchSpec(t), sink)
	got := s.SendInput(t.Context(), domain.TurnInput{TurnID: "stream-turn", Text: "stream"}, domain.DeliveryGuard{})
	if got.State != domain.DeliveryStateDelivered {
		t.Fatalf("send: %+v", got)
	}
	var turns []domain.TurnEventPayload
	var messages []domain.MessageEventPayload
	var thinking []domain.ThinkingEventPayload
	var tools []domain.ToolCallEventPayload
	for len(turns) < 2 {
		event := receive(t, sink.events)
		if event.TurnID != "stream-turn" || event.StreamID != "root" {
			t.Fatalf("Pi event escaped its root turn: %+v", event)
		}
		switch event.Kind {
		case domain.StreamEventKindTurn:
			turns = append(turns, decode[domain.TurnEventPayload](t, event.PayloadJSON))
		case domain.StreamEventKindMessage:
			messages = append(messages, decode[domain.MessageEventPayload](t, event.PayloadJSON))
		case domain.StreamEventKindThinking:
			thinking = append(thinking, decode[domain.ThinkingEventPayload](t, event.PayloadJSON))
		case domain.StreamEventKindToolCall:
			tools = append(tools, decode[domain.ToolCallEventPayload](t, event.PayloadJSON))
		}
	}
	if turns[0].Status != domain.TurnStatusStarted || turns[1].Status != domain.TurnStatusCompleted {
		t.Fatalf("unexpected turn status after retry: %+v", turns)
	}
	usage := turns[1].Usage
	if usage == nil || usage.InputTokens != 12 || usage.OutputTokens != 7 ||
		usage.CacheReadTokens == nil || *usage.CacheReadTokens != 4 ||
		usage.CacheWriteTokens == nil || *usage.CacheWriteTokens != 2 ||
		usage.TotalTokens == nil || *usage.TotalTokens != 25 ||
		usage.CostUSD == nil || math.Abs(*usage.CostUSD-0.3) > 1e-8 ||
		usage.UsageScope != domain.TokenUsageScopeTurn {
		t.Fatalf("wrong usage: %+v", usage)
	}
	if len(messages) != 3 || !messages[0].Delta || !messages[1].Delta || messages[2].Delta || messages[2].Text != "hello" {
		t.Fatalf("unexpected message lifecycle %+v", messages)
	}
	if len(thinking) != 2 || !thinking[0].Delta || thinking[0].Text != "think" || !thinking[1].Finished {
		t.Fatalf("unexpected thinking lifecycle %+v", thinking)
	}
	if len(tools) != 3 || tools[0].Category != domain.ToolCallCategoryBash || tools[0].Status != domain.ToolCallStatusRunning ||
		tools[1].Output == "" || tools[2].Status != domain.ToolCallStatusCompleted || !tools[2].OutputTruncated ||
		len(tools[2].Output) > 64*1024 || tools[2].RawArguments != `{"command":"pwd"}` {
		t.Fatalf("unexpected tool lifecycle (statuses, variants, or truncation), count=%d", len(tools))
	}
	closeSession(t, s)
	_ = receive(t, sink.exits)
	select {
	case event := <-sink.events:
		t.Fatalf("unexpected duplicate event: %+v", event)
	default:
	}
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestEffectivePiCwd(t *testing.T) {
	wsDir := t.TempDir()
	projDir := t.TempDir()
	projDir2 := t.TempDir()

	if got := effectivePiCwd(wsDir, nil); got != wsDir {
		t.Fatalf("0 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectivePiCwd(wsDir, []domain.ProjectRef{{CanonicalPath: projDir}}); got != projDir {
		t.Fatalf("1 project cwd = %q, want %q", got, projDir)
	}
	if got := effectivePiCwd(wsDir, []domain.ProjectRef{{CanonicalPath: projDir}, {CanonicalPath: projDir2}}); got != wsDir {
		t.Fatalf("2 projects cwd = %q, want %q", got, wsDir)
	}
	if got := effectivePiCwd(wsDir, []domain.ProjectRef{{CanonicalPath: "relative/path"}}); got != wsDir {
		t.Fatalf("relative project cwd = %q, want %q", got, wsDir)
	}
}

func TestCapabilitiesTwoFailureFlakeFilterAndHonestClear(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	controlFile := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeControlEnv, controlFile)

	cfg, trace := fakeConfig(t, "control-catalog")
	cfg.ModelListCacheTTL = 5 * time.Second
	cfg.ModelListFailureCooldown = 5 * time.Second
	d := New(cfg)
	defer d.Close()

	var changes atomic.Int32
	d.SetCapabilitiesObserver(func() { changes.Add(1) })

	// 1. Populate cache.
	caps1, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps1.Availability != domain.HarnessReady || len(caps1.Models) != 4 || caps1.DefaultModelID != "example/mapped" || caps1.DefaultThinkingLevel != "high" {
		t.Fatalf("unexpected initial capabilities: %+v", caps1)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 1 {
		t.Fatalf("initial probe count = %d, want 1", got)
	}

	// 2. 1st transient failure preserves previously verified lastGood briefly without emitting onChange.
	if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	caps2, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if caps2.Availability != domain.HarnessReady || len(caps2.Models) != 4 || caps2.DefaultModelID != "example/mapped" || caps2.DefaultThinkingLevel != "high" {
		t.Fatalf("1st transient failure must preserve lastGood, got %+v", caps2)
	}
	if got := changes.Load(); got != 1 {
		t.Fatalf("1st transient failure must not fire onChange, got %d", got)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 2 {
		t.Fatalf("probe count after 1st failure = %d, want 2", got)
	}

	// Second call during cooldown must not re-spawn.
	caps3, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(caps3.Models) != 4 || caps3.DefaultModelID != "example/mapped" {
		t.Fatalf("expected preserved models during cooldown, got %+v", caps3)
	}
	if got := countCommands(readTrace(t, trace), "get_available_models"); got != 2 {
		t.Fatalf("cooldown call unexpectedly re-spawned (count=%d)", got)
	}

	// 3. 2nd consecutive transient failure (empty model list) clears models honestly and emits onChange.
	if err := os.WriteFile(controlFile, []byte("empty"), 0o600); err != nil {
		t.Fatal(err)
	}
	capsEmpty, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if capsEmpty.Availability != domain.HarnessUnavailable || len(capsEmpty.Models) != 0 || capsEmpty.DefaultModelID != "" {
		t.Fatalf("2nd consecutive transient failure must clear models honestly, got %+v", capsEmpty)
	}
	if got := changes.Load(); got != 2 {
		t.Fatalf("2nd transient failure must emit onChange, got %d", got)
	}

	// 4. Subsequent refresh succeeds, restores models, and emits onChange.
	if err := os.WriteFile(controlFile, []byte("updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	capsUpdated, err := d.RefreshCapabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if capsUpdated.Availability != domain.HarnessReady || len(capsUpdated.Models) != 1 || capsUpdated.Models[0].ID != "other/base" ||
		capsUpdated.DefaultModelID != "other/base" || capsUpdated.DefaultThinkingLevel != "medium" {
		t.Fatalf("expected updated catalog after recovery, got %+v", capsUpdated)
	}
	if got := changes.Load(); got != 3 {
		t.Fatalf("recovery must emit onChange, got %d", got)
	}

	// 5. ApplyLaunchSpec invalidates cache so a failure does not preserve old models.
	if err := os.WriteFile(controlFile, []byte("fail"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.ApplyLaunchSpec(domain.HarnessLaunchSpec{
		Env: map[string]string{fakeControlEnv: controlFile},
	})
	capsAfterApply, err := d.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(capsAfterApply.Models) != 0 {
		t.Fatalf("ApplyLaunchSpec must clear stale models, got %+v", capsAfterApply.Models)
	}
}

func TestCapabilitiesDefaultsFromSettingsAndState(t *testing.T) {
	t.Run("settings.json overrides get_state when valid", func(t *testing.T) {
		agentDir := t.TempDir()
		settings := `{"defaultProvider":"other","defaultModel":"base","defaultThinkingLevel":"low"}`
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PI_CODING_AGENT_DIR", agentDir)
		controlFile := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(fakeControlEnv, controlFile)

		cfg, _ := fakeConfig(t, "control-catalog")
		caps, err := New(cfg).Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if caps.DefaultModelID != "other/base" || caps.DefaultThinkingLevel != "low" {
			t.Fatalf("unexpected defaults from settings.json: model=%q thinking=%q", caps.DefaultModelID, caps.DefaultThinkingLevel)
		}
		if len(caps.Models) == 0 || caps.Models[0].ID != "other/base" || !caps.Models[0].IsDefault || caps.Models[0].Provider != "other" {
			t.Fatalf("settings.json default not aligned to leading IsDefault model: %+v", caps.Models)
		}
		for i := 1; i < len(caps.Models); i++ {
			if caps.Models[i].IsDefault {
				t.Fatalf("stale IsDefault on non-default model %+v", caps.Models[i])
			}
		}
	})

	t.Run("non-reasoning model drops thinking default and invalid settings fall back to state", func(t *testing.T) {
		agentDir := t.TempDir()
		settings := `{"defaultProvider":"example","defaultModel":"plain","defaultThinkingLevel":"high"}`
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PI_CODING_AGENT_DIR", agentDir)
		controlFile := filepath.Join(t.TempDir(), "state")
		if err := os.WriteFile(controlFile, []byte("ok"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(fakeControlEnv, controlFile)

		cfg, _ := fakeConfig(t, "control-catalog")
		caps, err := New(cfg).Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if caps.DefaultModelID != "example/plain" || caps.DefaultThinkingLevel != "" {
			t.Fatalf("expected non-reasoning model with empty thinking level, got model=%q thinking=%q", caps.DefaultModelID, caps.DefaultThinkingLevel)
		}

		// Unknown model in settings.json falls back to get_state model and thinking level.
		badSettings := `{"defaultProvider":"missing","defaultModel":"model","defaultThinkingLevel":"bogus"}`
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(badSettings), 0o600); err != nil {
			t.Fatal(err)
		}
		capsFallback, err := New(cfg).Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if capsFallback.DefaultModelID != "example/mapped" || capsFallback.DefaultThinkingLevel != "high" {
			t.Fatalf("expected fallback to get_state defaults, got model=%q thinking=%q", capsFallback.DefaultModelID, capsFallback.DefaultThinkingLevel)
		}
	})

	t.Run("settings.json preserved when no models are advertised", func(t *testing.T) {
		agentDir := t.TempDir()
		settings := `{"defaultProvider":"anthropic","defaultModel":"claude-sonnet-4","defaultThinkingLevel":"medium"}`
		if err := os.WriteFile(filepath.Join(agentDir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PI_CODING_AGENT_DIR", agentDir)

		d := New(Config{BinaryPath: filepath.Join(t.TempDir(), "missing"), ModelListTimeout: time.Second})
		caps, err := d.Capabilities(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(caps.Models) != 0 || caps.DefaultModelID != "anthropic/claude-sonnet-4" || caps.DefaultThinkingLevel != "medium" {
			t.Fatalf("expected settings defaults when models empty, got %+v", caps)
		}
	})
}
