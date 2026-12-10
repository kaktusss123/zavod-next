package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/codex"
	drivertransport "github.com/kaktusss123/zavod-next/internal/driver/transport"
	"github.com/kaktusss123/zavod-next/internal/engine"
	"github.com/kaktusss123/zavod-next/internal/store"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

// TestHelperCrashOwnerProcess is an OS subprocess entry point that runs a real
// store + engine + codex.Driver + fake Codex CLI so parent tests can deliver
// a real OS SIGKILL at exact boundaries around the stdin write.
func TestHelperCrashOwnerProcess(t *testing.T) {
	mode := os.Getenv("ZAVOD_INTEGRATION_CRASH_OWNER_MODE")
	if mode == "" {
		return
	}

	ctx := context.Background()
	dataDir := os.Getenv("ZAVOD_INTEGRATION_DATA_DIR")
	readyFile := os.Getenv("ZAVOD_INTEGRATION_READY_FILE")
	pidFile := os.Getenv("ZAVOD_INTEGRATION_PID_FILE")
	descendantPIDFile := os.Getenv("ZAVOD_INTEGRATION_DESCENDANT_PID_FILE")
	stdinLog := os.Getenv("ZAVOD_INTEGRATION_STDIN_LOG")
	sessionIDFile := os.Getenv("ZAVOD_INTEGRATION_SESSION_ID_FILE")

	st, err := store.OpenSeeded(ctx, filepath.Join(dataDir, "zavod.sqlite"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "owner store.Open: %v\n", err)
		os.Exit(2)
	}

	scenario := "sigkill_hold_no_reply"
	if mode == "after_ack" {
		scenario = "sigkill_hold_after_ack"
	}
	drv := codex.New(codex.Config{
		BinaryPath: os.Args[0],
		BaseArgs:   []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_INTEGRATION_CODEX_SCENARIO":      scenario,
			"ZAVOD_INTEGRATION_PID_FILE":            pidFile,
			"ZAVOD_INTEGRATION_DESCENDANT_PID_FILE": descendantPIDFile,
			"ZAVOD_INTEGRATION_STDIN_LOG":           stdinLog,
		},
		CloseGrace:       200 * time.Millisecond,
		InitTimeout:      5 * time.Second,
		InterruptTimeout: 500 * time.Millisecond,
		Models:           codex.DefaultModels(),
	})

	var fp engine.FailpointFunc
	if mode == "before_stdin" {
		fp = func(_ context.Context, point engine.FailpointPoint, _ string) error {
			if point == engine.FailpointBeforeDriverSend {
				tmp := readyFile + ".tmp"
				if wErr := os.WriteFile(tmp, []byte("ready\n"), 0o600); wErr == nil {
					_ = os.Rename(tmp, readyFile)
				}
				// Block until the parent test delivers a real SIGKILL to this OS process.
				select {}
			}
			return nil
		}
	}

	eng, err := engine.New(engine.Config{
		NodeName:  "sigkill-owner",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{drv.Name(): drv},
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
		Failpoint: fp,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "owner engine.New: %v\n", err)
		os.Exit(3)
	}
	if err := eng.Start(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "owner engine.Start: %v\n", err)
		os.Exit(4)
	}

	created, err := eng.CreateSession(ctx, domain.CreateSessionCmd{
		CommandID: "sigkill-create-" + mode,
		Title:     "SIGKILL Owner " + mode,
		Harness:   "codex",
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "owner CreateSession: %v\n", err)
		os.Exit(5)
	}
	if sessionIDFile != "" {
		tmp := sessionIDFile + ".tmp"
		if wErr := os.WriteFile(tmp, []byte(created.Session.ID+"\n"), 0o600); wErr == nil {
			_ = os.Rename(tmp, sessionIDFile)
		}
	}

	// For "before_stdin": blocks inside FailpointBeforeDriverSend after BeginDirectInput(dispatching).
	// For "after_stdin": writes turn/start to fake CLI stdin and blocks waiting for response.
	out, err := eng.SubmitInput(ctx, domain.SubmitInputCmd{
		CommandID: "sigkill-send-" + mode,
		SessionID: created.Session.ID,
		Mode:      domain.InputModeSend,
		Text:      "sigkill-payload-" + mode,
	})
	if mode == "after_ack" && err == nil && out.DeliveryState == domain.DeliveryStateDelivered {
		waitUntil(t, 3*time.Second, "live child and completed sibling persisted", func() bool {
			snapshot, err := st.ReadSessionSnapshot(ctx, created.Session.ID)
			if err != nil {
				return false
			}
			var active, completed bool
			for _, child := range snapshot.Streams {
				switch child.ID {
				case "active-child":
					active = child.Status == domain.StreamStatusRunning && child.FinishedAt == nil
				case "finished-child":
					completed = child.Status == domain.StreamStatusCompleted && child.FinishedAt != nil
				}
			}
			return active && completed
		})
		if err := os.WriteFile(readyFile, []byte("delivered"), 0o600); err != nil {
			t.Fatal(err)
		}
		for {
			time.Sleep(time.Second)
		}
	}
	// The parent should kill the owner while its turn is in progress.
	os.Exit(9)
}

func startCrashOwnerSubprocess(t *testing.T, mode, dataDir, readyFile, pidFile, stdinLog, sessionIDFile string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperCrashOwnerProcess$")
	cmd.Env = append(os.Environ(),
		"ZAVOD_INTEGRATION_CRASH_OWNER_MODE="+mode,
		"ZAVOD_INTEGRATION_DATA_DIR="+dataDir,
		"ZAVOD_INTEGRATION_READY_FILE="+readyFile,
		"ZAVOD_INTEGRATION_PID_FILE="+pidFile,
		"ZAVOD_INTEGRATION_STDIN_LOG="+stdinLog,
		"ZAVOD_INTEGRATION_SESSION_ID_FILE="+sessionIDFile,
	)
	if mode == "after_stdin" {
		cmd.Env = append(cmd.Env, "ZAVOD_INTEGRATION_DESCENDANT_PID_FILE="+pidFile+".descendant")
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start crash owner (%s): %v", mode, err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	})
	return cmd
}

func readTrimmedFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "", false
	}
	return s, true
}

func queryDeliveryAttemptStates(t *testing.T, dbPath, sessionID string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open(%s): %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT state FROM delivery_attempts WHERE session_id = ? ORDER BY created_at ASC`, sessionID)
	if err != nil {
		t.Fatalf("query delivery_attempts: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var states []string
	for rows.Next() {
		var st string
		if err := rows.Scan(&st); err != nil {
			t.Fatalf("scan delivery_attempt state: %v", err)
		}
		states = append(states, st)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}
	return states
}

func TestRealSIGKILLBeforeStdinWriteRecoversAsUncertain(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	auxDir := t.TempDir()
	readyFile := filepath.Join(auxDir, "owner.ready")
	pidFile := filepath.Join(auxDir, "cli.pid")
	stdinLog := filepath.Join(auxDir, "cli.stdin.log")
	sessionIDFile := filepath.Join(auxDir, "session.id")

	owner := startCrashOwnerSubprocess(t, "before_stdin", dataDir, readyFile, pidFile, stdinLog, sessionIDFile)

	// Wait until owner has committed BeginDirectInput(dispatching) and parked at FailpointBeforeDriverSend.
	var sessID string
	var fakePID int
	waitUntil(t, 8*time.Second, "owner ready before stdin write and fake CLI PID recorded", func() bool {
		if _, err := os.Stat(readyFile); err != nil {
			return false
		}
		sid, okSID := readTrimmedFile(sessionIDFile)
		pidStr, okPID := readTrimmedFile(pidFile)
		if !okSID || !okPID {
			return false
		}
		p, err := strconv.Atoi(pidStr)
		if err != nil || p <= 0 {
			return false
		}
		sessID = sid
		fakePID = p
		return true
	})

	leaderPID, groupErr := syscall.Getpgid(fakePID)
	if groupErr != nil || leaderPID <= 0 {
		t.Fatalf("inspect CLI process %d group: %d, %v", fakePID, leaderPID, groupErr)
	}
	if leaderPID == fakePID {
		t.Fatalf("CLI PID %d is the group leader, want a watchdog", fakePID)
	}

	// Deliver real OS SIGKILL to the owner process.
	if err := syscall.Kill(owner.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL owner pid %d: %v", owner.Process.Pid, err)
	}
	_ = owner.Wait()

	// Verify 0 bytes were written to fake CLI turn stdin before SIGKILL.
	if raw, err := os.ReadFile(stdinLog); err == nil && len(raw) != 0 {
		t.Fatalf("expected 0 bytes in fake CLI stdin log before stdin write, got %d bytes: %q", len(raw), string(raw))
	}

	// Restart a fresh store + engine on the same SQLite database.
	dbPath := filepath.Join(dataDir, "zavod.sqlite")
	st2, err := store.OpenSeeded(ctx, dbPath)
	if err != nil {
		t.Fatalf("restart store.Open: %v", err)
	}
	defer func() { _ = st2.Close() }()

	drv2 := codex.New(codex.Config{
		BinaryPath: os.Args[0],
		BaseArgs:   []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_INTEGRATION_CODEX_SCENARIO": "sigkill_hold_no_reply",
			"ZAVOD_INTEGRATION_STDIN_LOG":      stdinLog,
		},
	})
	eng2, err := engine.New(engine.Config{
		NodeName:  "sigkill-restarted",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st2,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{drv2.Name(): drv2},
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
	})
	if err != nil {
		t.Fatalf("restart engine.New: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("restart engine.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	// (a) 0 bytes in fake CLI stdin log.
	if raw, err := os.ReadFile(stdinLog); err == nil && len(raw) != 0 {
		t.Fatalf("expected 0 bytes in fake CLI stdin log after restart, got %d bytes: %q", len(raw), string(raw))
	}

	// (b) Neither the CLI nor its group leader may remain live.
	waitUntil(t, 3*time.Second, "fake CLI process dead after SIGKILL recovery", func() bool {
		_, cliErr := drivertransport.InspectProcessIdentity(fakePID)
		_, leaderErr := drivertransport.InspectProcessIdentity(leaderPID)
		return errors.Is(cliErr, os.ErrNotExist) && errors.Is(leaderErr, os.ErrNotExist)
	})

	// (c) runtime_leases cleared, delivery_attempts in 'uncertain', HasUncertain == true, no auto-retry.
	leases, err := st2.ListStaleLeases(ctx)
	if err != nil || len(leases) != 0 {
		t.Fatalf("expected 0 stale runtime leases after restart, got %+v (err=%v)", leases, err)
	}

	states := queryDeliveryAttemptStates(t, dbPath, sessID)
	if len(states) != 1 || states[0] != string(domain.DeliveryStateUncertain) {
		t.Fatalf("delivery_attempts states = %v, want [%s]", states, domain.DeliveryStateUncertain)
	}

	sessAfter, err := st2.GetSession(ctx, sessID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if !sessAfter.HasUncertain {
		t.Fatalf("expected HasUncertain=true after SIGKILL recovery, got %+v", sessAfter)
	}
	if sessAfter.Status != domain.SessionStatusInterrupted {
		t.Fatalf("expected Status=interrupted after SIGKILL recovery, got %q", sessAfter.Status)
	}

	assertUncertainDeliveryInSnapshot(t, st2, sessID)

	// Confirm NO silent auto-retry occurs after restart.
	time.Sleep(150 * time.Millisecond)
	if raw, err := os.ReadFile(stdinLog); err == nil && len(raw) != 0 {
		t.Fatalf("restarted engine must not auto-retry uncertain delivery; stdin log grew to %d bytes", len(raw))
	}
	statesAfterWait := queryDeliveryAttemptStates(t, dbPath, sessID)
	if len(statesAfterWait) != 1 || statesAfterWait[0] != string(domain.DeliveryStateUncertain) {
		t.Fatalf("unexpected delivery_attempts after wait: %v", statesAfterWait)
	}
}

func TestRealSIGKILLAfterStdinWriteRecoversAsUncertain(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	auxDir := t.TempDir()
	readyFile := filepath.Join(auxDir, "owner.ready")
	pidFile := filepath.Join(auxDir, "cli.pid")
	stdinLog := filepath.Join(auxDir, "cli.stdin.log")
	sessionIDFile := filepath.Join(auxDir, "session.id")

	owner := startCrashOwnerSubprocess(t, "after_stdin", dataDir, readyFile, pidFile, stdinLog, sessionIDFile)

	// Wait until turn/start has REALLY been written to fake CLI stdin and logged on disk.
	var sessID string
	var fakePID int
	waitUntil(t, 8*time.Second, "turn/start written to fake CLI stdin", func() bool {
		sid, okSID := readTrimmedFile(sessionIDFile)
		pidStr, okPID := readTrimmedFile(pidFile)
		if !okSID || !okPID {
			return false
		}
		p, err := strconv.Atoi(pidStr)
		if err != nil || p <= 0 {
			return false
		}
		raw, err := os.ReadFile(stdinLog)
		if err != nil {
			return false
		}
		s := string(raw)
		if !strings.Contains(s, `"method":"turn/start"`) || !strings.Contains(s, "sigkill-payload-after_stdin") {
			return false
		}
		sessID = sid
		fakePID = p
		return true
	})

	leaderPID, groupErr := syscall.Getpgid(fakePID)
	if groupErr != nil || leaderPID <= 0 {
		t.Fatalf("inspect CLI process %d group: %d, %v", fakePID, leaderPID, groupErr)
	}
	if leaderPID == fakePID {
		t.Fatalf("CLI PID %d is the group leader, want a watchdog", fakePID)
	}
	descendantText, ok := readTrimmedFile(pidFile + ".descendant")
	descendantPID, err := strconv.Atoi(descendantText)
	if !ok || err != nil || descendantPID <= 0 {
		t.Fatalf("expected CLI descendant PID before crash, got %q", descendantText)
	}
	descendantGroup, err := syscall.Getpgid(descendantPID)
	if err != nil || descendantGroup != leaderPID {
		t.Fatalf("descendant's group = %d, %v, want %d", descendantGroup, err, leaderPID)
	}
	descendantIdentity, err := drivertransport.InspectProcessIdentity(descendantPID)
	if err != nil {
		t.Fatalf("CLI descendant must be alive before crash: %v", err)
	}
	t.Cleanup(func() {
		if identity, err := drivertransport.InspectProcessIdentity(descendantPID); err == nil && identity == descendantIdentity {
			_ = syscall.Kill(descendantPID, syscall.SIGKILL)
		}
	})

	// Deliver real OS SIGKILL to the owner process BEFORE fake CLI sends any response.
	if err := syscall.Kill(owner.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL owner pid %d: %v", owner.Process.Pid, err)
	}
	_ = owner.Wait()

	dbPath := filepath.Join(dataDir, "zavod.sqlite")

	// Before restart engine.Start runs, runtime_leases MUST still retain the crashed owner's lease
	// and delivery_attempts MUST still be in dispatching (not prematurely cleared).
	stPre, err := store.OpenSeeded(ctx, dbPath)
	if err != nil {
		t.Fatalf("pre-restart store.Open: %v", err)
	}
	preLeases, err := stPre.ListStaleLeases(ctx)
	_ = stPre.Close()
	if err != nil || len(preLeases) != 1 || preLeases[0].PID != leaderPID || preLeases[0].PGID != leaderPID || preLeases[0].ProcessIdentity == "" {
		t.Fatalf("expected 1 stale runtime lease with leader PID=%d and non-empty ProcessIdentity before restart, got %+v (err=%v)", leaderPID, preLeases, err)
	}
	preStates := queryDeliveryAttemptStates(t, dbPath, sessID)
	if len(preStates) != 1 || preStates[0] != string(domain.DeliveryStateDispatching) {
		t.Fatalf("expected dispatching attempt before restart, got %v", preStates)
	}

	// Start fresh store + engine on the same SQLite database.
	st2, err := store.OpenSeeded(ctx, dbPath)
	if err != nil {
		t.Fatalf("restart store.Open: %v", err)
	}
	defer func() { _ = st2.Close() }()

	drv2 := codex.New(codex.Config{
		BinaryPath: os.Args[0],
		BaseArgs:   []string{"-test.run=^TestHelperIntegrationCodexProcess$"},
		ExtraEnv: map[string]string{
			"ZAVOD_INTEGRATION_CODEX_SCENARIO": "sigkill_hold_no_reply",
			"ZAVOD_INTEGRATION_STDIN_LOG":      stdinLog,
		},
	})
	eng2, err := engine.New(engine.Config{
		NodeName:  "sigkill-restarted-after",
		NodeRole:  domain.NodeRoleLocal,
		Store:     st2,
		Workspace: workspace.New(dataDir),
		Drivers:   map[string]domain.HarnessDriver{drv2.Name(): drv2},
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
	})
	if err != nil {
		t.Fatalf("restart engine.New: %v", err)
	}
	if err := eng2.Start(ctx); err != nil {
		t.Fatalf("restart engine.Start: %v", err)
	}
	defer func() { _ = eng2.Shutdown(ctx) }()

	// (a) turn/start really reached fake CLI stdin.
	rawLog, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatalf("read stdinLog: %v", err)
	}
	if got := strings.Count(string(rawLog), `"method":"turn/start"`); got != 1 {
		t.Fatalf("expected exactly 1 turn/start in fake CLI stdin log, got %d:\n%s", got, string(rawLog))
	}

	// (b) The watchdog, CLI and its descendant must all be dead.
	waitUntil(t, 3*time.Second, "fake CLI, descendant and watchdog dead after restart", func() bool {
		_, cliErr := drivertransport.InspectProcessIdentity(fakePID)
		_, leaderErr := drivertransport.InspectProcessIdentity(leaderPID)
		_, descendantErr := drivertransport.InspectProcessIdentity(descendantPID)
		return errors.Is(cliErr, os.ErrNotExist) && errors.Is(leaderErr, os.ErrNotExist) && errors.Is(descendantErr, os.ErrNotExist)
	})

	// (c) runtime_leases cleared only after confirmed process exit.
	postLeases, err := st2.ListStaleLeases(ctx)
	if err != nil || len(postLeases) != 0 {
		t.Fatalf("expected runtime_leases cleared after confirmed exit, got %+v (err=%v)", postLeases, err)
	}

	assertUncertainDeliveryInSnapshot(t, st2, sessID)

	// (d) delivery_attempts survived restart as uncertain, HasUncertain == true, no auto-retry.
	postStates := queryDeliveryAttemptStates(t, dbPath, sessID)
	if len(postStates) != 1 || postStates[0] != string(domain.DeliveryStateUncertain) {
		t.Fatalf("delivery_attempts states after restart = %v, want [%s]", postStates, domain.DeliveryStateUncertain)
	}

	sessAfter, err := st2.GetSession(ctx, sessID)
	if err != nil {
		t.Fatalf("GetSession after restart: %v", err)
	}
	if !sessAfter.HasUncertain {
		t.Fatalf("expected HasUncertain=true after restart, got %+v", sessAfter)
	}
	if sessAfter.Status != domain.SessionStatusInterrupted {
		t.Fatalf("expected Status=interrupted after restart, got %q", sessAfter.Status)
	}

	// Confirm NO silent auto-retry occurs after restart.
	time.Sleep(150 * time.Millisecond)
	rawLogLater, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatalf("re-read stdinLog: %v", err)
	}
	if got := strings.Count(string(rawLogLater), `"method":"turn/start"`); got != 1 {
		t.Fatalf("restarted engine auto-retried uncertain turn/start! count=%d", got)
	}
	statesLater := queryDeliveryAttemptStates(t, dbPath, sessID)
	if len(statesLater) != 1 || statesLater[0] != string(domain.DeliveryStateUncertain) {
		t.Fatalf("unexpected delivery_attempts after wait: %v", statesLater)
	}
}

func assertUncertainDeliveryInSnapshot(t *testing.T, st *store.Store, sessionID string) {
	t.Helper()
	snapshot, err := st.ReadSessionSnapshot(context.Background(), sessionID)
	if err != nil {
		t.Fatal(err)
	}

	var attemptID, turnID string
	for _, event := range snapshot.Events {
		if event.Kind != domain.StreamEventKindMessage {
			continue
		}
		var user domain.MessageEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &user); err != nil {
			t.Fatal(err)
		}
		if user.Role == "user" && user.DeliveryAttemptID != "" {
			attemptID, turnID = user.DeliveryAttemptID, event.TurnID
			break
		}
	}
	for _, event := range snapshot.Events {
		if event.Kind != domain.StreamEventKindTurn || event.TurnID == "" || event.TurnID != turnID {
			continue
		}
		var turn domain.TurnEventPayload
		if err := json.Unmarshal(event.PayloadJSON, &turn); err != nil {
			t.Fatal(err)
		}
		if attemptID != "" && turn.DeliveryAttemptID == attemptID &&
			turn.Status == domain.TurnStatusUncertain && turn.DeliveryState == domain.DeliveryStateUncertain &&
			turn.ErrorCode == "process_restarted" {
			return
		}
	}
	t.Fatalf("snapshot lacks recovered delivery for attempt %q (turn %q)", attemptID, turnID)
}

func TestRealSIGKILLAfterDeliveredACKTerminatesRecoveredTurn(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	aux := t.TempDir()
	readyFile := filepath.Join(aux, "owner.ready")
	sessionIDFile := filepath.Join(aux, "session.id")
	owner := startCrashOwnerSubprocess(t, "after_ack", dataDir, readyFile,
		filepath.Join(aux, "cli.pid"), filepath.Join(aux, "cli.stdin.log"), sessionIDFile)

	waitUntil(t, 8*time.Second, "delivered ACK committed before SIGKILL", func() bool {
		state, _ := readTrimmedFile(readyFile)
		return state == "delivered"
	})
	id, ok := readTrimmedFile(sessionIDFile)
	if !ok {
		t.Fatal("missing session ID")
	}
	dbPath := filepath.Join(dataDir, "zavod.sqlite")
	if states := queryDeliveryAttemptStates(t, dbPath, id); len(states) != 1 || states[0] != "delivered" {
		t.Fatalf("before SIGKILL: delivery attempts = %v", states)
	}
	if err := owner.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = owner.Wait()

	st, err := store.OpenSeeded(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	eng, err := engine.New(engine.Config{
		Store: st,
		ProcessKiller: &engine.UnixProcessKiller{
			IdentityFunc: drivertransport.InspectProcessIdentity,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Shutdown(ctx) }()
	if err := eng.Start(ctx); err != nil {
		t.Fatalf("repeated recovery: %v", err)
	}
	snap, err := st.ReadSessionSnapshot(ctx, id)
	if err != nil || snap.Session.Status != domain.SessionStatusInterrupted {
		t.Fatalf("recovered session = %+v, %v", snap.Session, err)
	}
	child := assertChildStream(t, snap, "active-child", domain.StreamStatusInterrupted, nil)
	assertChildLifecycleEvent(t, snap, child)
	completed := assertChildStream(t, snap, "finished-child", domain.StreamStatusCompleted, nil)
	assertChildLifecycleEvent(t, snap, completed)
	if got := terminalStatuses(snap.Events, "active-child-turn"); !slices.Equal(got, []domain.TurnStatus{domain.TurnStatusInterrupted}) {
		t.Fatalf("recovered child turn terminal events = %v, want [interrupted]", got)
	}
	if got := terminalStatuses(snap.Events, "finished-child-turn"); !slices.Equal(got, []domain.TurnStatus{domain.TurnStatusCompleted}) {
		t.Fatalf("completed child turn terminal events = %v, want [completed]", got)
	}
	var startedTurn string
	for _, event := range snap.Events {
		if event.Kind != domain.StreamEventKindTurn {
			continue
		}
		var payload domain.TurnEventPayload
		if json.Unmarshal(event.PayloadJSON, &payload) == nil && payload.DeliveryState == domain.DeliveryStateDelivered {
			startedTurn = event.TurnID
		}
	}
	if got := terminalStatuses(snap.Events, startedTurn); startedTurn == "" || len(got) != 1 || got[0] != domain.TurnStatusInterrupted {
		t.Fatalf("recovered turn = %q, terminal statuses = %v", startedTurn, got)
	}
	if states := queryDeliveryAttemptStates(t, dbPath, id); len(states) != 1 || states[0] != "delivered" {
		t.Fatalf("after recovery: delivery attempts = %v", states)
	}
}
