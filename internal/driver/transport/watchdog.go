package transport

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/process"
)

const (
	watchdogStartFailed      = 127
	watchdogBinaryMissing    = 126
	watchdogStartErrorPrefix = "zavod watchdog launch: "

	// WatchdogModeEnv activates the parent-death watchdog supervisor when set to "1".
	WatchdogModeEnv = "ZAVOD_WATCHDOG_MODE"

	// ParentWatchdogFDEnv exposes the inherited pipe file descriptor number whose EOF
	// signals immediate parent death (including via SIGKILL).
	ParentWatchdogFDEnv = "ZAVOD_PARENT_WATCHDOG_FD"
)

type procWatchdog struct {
	mu       sync.Mutex
	readEnd  *os.File
	writeEnd *os.File
}

func configureWatchdogProcAttr(cmd *exec.Cmd) (*procWatchdog, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create parent watchdog pipe: %w", err)
	}

	fdNum := 3 + len(cmd.ExtraFiles)
	cmd.ExtraFiles = append(cmd.ExtraFiles, r)
	cmd.Env = append(cmd.Env,
		WatchdogModeEnv+"=1",
		fmt.Sprintf("%s=%d", ParentWatchdogFDEnv, fdNum),
	)

	return &procWatchdog{
		readEnd:  r,
		writeEnd: w,
	}, nil
}

func (w *procWatchdog) afterStart() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.readEnd != nil {
		_ = w.readEnd.Close()
		w.readEnd = nil
	}
}

func (w *procWatchdog) closeParent() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.readEnd != nil {
		_ = w.readEnd.Close()
		w.readEnd = nil
	}
	if w.writeEnd != nil {
		_ = w.writeEnd.Close()
		w.writeEnd = nil
	}
}

// MaybeRunWatchdog checks whether the current process was spawned as a
// parent-death watchdog wrapper (ZAVOD_WATCHDOG_MODE=1). When active, it
// supervises the target binary in the same process group, forwards SIGTERM,
// and sends SIGKILL to the entire process group immediately on watchdog pipe EOF
// (which occurs instantaneously if the parent is terminated with SIGKILL).
func MaybeRunWatchdog() {
	if os.Getenv(WatchdogModeEnv) != "1" {
		return
	}

	targetBin, targetArgs, ok := parseWatchdogArgs(os.Args[1:])
	if !ok {
		os.Exit(127)
	}

	fdNum, err := strconv.Atoi(os.Getenv(ParentWatchdogFDEnv))
	if err != nil || fdNum < 3 {
		os.Exit(127)
	}
	syscall.CloseOnExec(fdNum)
	pipeFile := os.NewFile(uintptr(fdNum), "parent-watchdog")
	if pipeFile == nil {
		os.Exit(127)
	}

	pgid := os.Getpid()

	var mu sync.Mutex
	parentDead := false
	childStarted := false
	termReceived := false

	go func() {
		buf := make([]byte, 16)
		for {
			_, readErr := pipeFile.Read(buf)
			if readErr != nil {
				break
			}
		}
		_ = pipeFile.Close()

		mu.Lock()
		parentDead = true
		mu.Unlock()

		_ = signalProcessGroup(pgid, syscall.SIGKILL)
		os.Exit(137)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM)
	go func() {
		<-sigCh
		signal.Stop(sigCh)
		signal.Ignore(syscall.SIGTERM)

		mu.Lock()
		termReceived = true
		started := childStarted
		mu.Unlock()

		if started {
			_ = signalProcessGroup(pgid, syscall.SIGTERM)
		}
	}()

	child := exec.Command(targetBin, targetArgs...)
	child.Stdin = os.Stdin
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr
	child.Env = filterWatchdogEnv(os.Environ())
	configureWatchdogChild(child)

	mu.Lock()
	if parentDead {
		mu.Unlock()
		os.Exit(137)
	}
	startErr := child.Start()
	shouldTerm := false
	if startErr == nil {
		childStarted = true
		shouldTerm = termReceived
	}
	mu.Unlock()

	if startErr != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s%q\n", watchdogStartErrorPrefix, startErr.Error())
		if missingExecutable(child.Path, startErr) {
			os.Exit(watchdogBinaryMissing)
		}
		os.Exit(watchdogStartFailed)
	}
	if shouldTerm {
		_ = signalProcessGroup(pgid, syscall.SIGTERM)
	}

	waitErr := child.Wait()
	// The wrapper remains the group leader even when the CLI exits first.
	// Keep parent death covered for any descendants that outlive the CLI.
	if live, err := process.GroupAlive(pgid, os.Getpid()); err != nil || live {
		_ = signalProcessGroup(pgid, syscall.SIGKILL)
	}
	if waitErr == nil {
		os.Exit(0)
	}
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			os.Exit(code)
		}
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			os.Exit(128 + int(ws.Signal()))
		}
	}
	os.Exit(1)
}

// Inspect the actual launch environment. A broken interpreter or a file
// without execute permission needs attention, even if exec reports ENOENT.
func missingExecutable(binary string, err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if _, statErr := os.Stat(filepath.Join(dir, binary)); !errors.Is(statErr, os.ErrNotExist) {
				return false
			}
		}
		return true
	}
	if errors.Is(err, os.ErrNotExist) {
		_, statErr := os.Stat(binary)
		return errors.Is(statErr, os.ErrNotExist)
	}
	return false
}

func parseWatchdogArgs(args []string) (string, []string, bool) {
	for i, arg := range args {
		if arg == "--" {
			if i+1 >= len(args) || args[i+1] == "" {
				return "", nil, false
			}
			return args[i+1], args[i+2:], true
		}
	}
	return "", nil, false
}

func filterWatchdogEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		if strings.HasPrefix(entry, WatchdogModeEnv+"=") ||
			strings.HasPrefix(entry, ParentWatchdogFDEnv+"=") {
			continue
		}
		out = append(out, entry)
	}
	return out
}
