package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/process"
)

func TestParseGitCloneProgressLine(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		line      string
		wantOK    bool
		wantPhase domain.ProjectClonePhase
		wantPct   *int
		wantDone  *int
		wantTotal *int
		wantBytes string
		wantRate  string
	}{
		{
			name:      "cloning into connecting",
			line:      "Cloning into '/srv/workspace/repos/.zavod-clone-1234'...",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseConnecting,
		},
		{
			name:      "enumerating objects without percent",
			line:      "remote: Enumerating objects: 12450, done.",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseEnumerating,
			wantDone:  intPtr(12450),
		},
		{
			name:      "counting objects with percent",
			line:      "remote: Counting objects:  45% (5602/12450)",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseCounting,
			wantPct:   intPtr(45),
			wantDone:  intPtr(5602),
			wantTotal: intPtr(12450),
		},
		{
			name:      "compressing objects",
			line:      "remote: Compressing objects: 100% (4330/4330), done.",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseCompressing,
			wantPct:   intPtr(100),
			wantDone:  intPtr(4330),
			wantTotal: intPtr(4330),
		},
		{
			name:      "receiving objects with bytes and rate",
			line:      "Receiving objects:  38% (4731/12450), 18.40 MiB | 2.15 MiB/s",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseReceiving,
			wantPct:   intPtr(38),
			wantDone:  intPtr(4731),
			wantTotal: intPtr(12450),
			wantBytes: "18.40 MiB",
			wantRate:  "2.15 MiB/s",
		},
		{
			name:      "receiving objects with bytes only",
			line:      "Receiving objects:  12% (150/1250), 512.00 KiB",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseReceiving,
			wantPct:   intPtr(12),
			wantDone:  intPtr(150),
			wantTotal: intPtr(1250),
			wantBytes: "512.00 KiB",
		},
		{
			name:      "resolving deltas with ansi",
			line:      "\x1b[KResolving deltas:  64% (4102/6410)",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseResolving,
			wantPct:   intPtr(64),
			wantDone:  intPtr(4102),
			wantTotal: intPtr(6410),
		},
		{
			name:      "updating files checkout",
			line:      "Updating files:  51% (890/1745)",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseCheckout,
			wantPct:   intPtr(51),
			wantDone:  intPtr(890),
			wantTotal: intPtr(1745),
		},
		{
			name:      "checking out files legacy wording",
			line:      "Checking out files: 100% (10/10), done.",
			wantOK:    true,
			wantPhase: domain.ProjectClonePhaseCheckout,
			wantPct:   intPtr(100),
			wantDone:  intPtr(10),
			wantTotal: intPtr(10),
		},
		{
			name:   "fatal error ignored by progress parser",
			line:   "fatal: repository 'https://github.com/org/repo.git' not found",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseGitCloneProgressLine(tc.line)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.Phase != tc.wantPhase {
				t.Fatalf("Phase = %q, want %q", got.Phase, tc.wantPhase)
			}
			assertIntPtrEq(t, "Percent", got.Percent, tc.wantPct)
			assertIntPtrEq(t, "ObjectsDone", got.ObjectsDone, tc.wantDone)
			assertIntPtrEq(t, "ObjectsTotal", got.ObjectsTotal, tc.wantTotal)
			if got.BytesReceived != tc.wantBytes {
				t.Fatalf("BytesReceived = %q, want %q", got.BytesReceived, tc.wantBytes)
			}
			if got.TransferRate != tc.wantRate {
				t.Fatalf("TransferRate = %q, want %q", got.TransferRate, tc.wantRate)
			}
		})
	}
}

func assertIntPtrEq(t *testing.T, field string, got, want *int) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Fatalf("%s = %v, want %v", field, got, want)
	}
	if got != nil && *got != *want {
		t.Fatalf("%s = %d, want %d", field, *got, *want)
	}
}

func TestCloneProgressWriter_TailPreservesFatalAfterLargeProgress(t *testing.T) {
	t.Parallel()

	w := newCloneProgressWriter(4096, nil, nil, nil)
	for i := 0; i < 600; i++ {
		_, _ = fmt.Fprintf(w, "Receiving objects: %2d%% (%d/600), %d.00 KiB | 1.50 MiB/s\r", (i*100)/600, i, i*4)
	}
	_, _ = w.Write([]byte("\nfatal: early EOF\n"))
	w.Flush()

	summary := summarizeCloneFailure(w.TailOutput())
	if !strings.Contains(summary, "fatal: early EOF") {
		t.Fatalf("summarizeCloneFailure = %q, want fatal: early EOF preserved in tail", summary)
	}
}

func TestCloneJobManager_LiveProgressCompletionAndDismiss(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	reposDir := filepath.Join(root, "repos")
	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGit := filepath.Join(root, "fake-git")
	script := `#!/bin/sh
set -eu
dest=""
for arg in "$@"; do
  dest="$arg"
done
printf "Cloning into '%s'...\n" "$dest" >&2
printf "remote: Enumerating objects: 200, done.\r" >&2
printf "remote: Counting objects:  50%% (100/200)\r" >&2
sleep 0.05
printf "Receiving objects:  42%% (84/200), 18.40 MiB | 2.15 MiB/s\r" >&2
sleep 0.05
printf "Resolving deltas: 100%% (40/40), done.\n" >&2
printf "Updating files: 100%% (12/12), done.\n" >&2
mkdir -p "$dest/.git"
`
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ins := New(root, WithHomeDir(root), WithGitBin(fakeGit))
	defer func() { _ = ins.Close() }()

	sub, err := ins.SubscribeCloneJobs(context.Background())
	if err != nil {
		t.Fatalf("SubscribeCloneJobs: %v", err)
	}
	defer sub.Close()
	if len(sub.Initial()) != 0 {
		t.Fatalf("Initial = %+v, want empty", sub.Initial())
	}

	started, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://user:secret-token@github.com/stablyai/orca.git",
		TargetDir: reposDir,
	})
	if err != nil {
		t.Fatalf("StartCloneJob: %v", err)
	}
	if started.State != domain.ProjectCloneStateRunning {
		t.Fatalf("started.State = %q, want running", started.State)
	}
	if strings.Contains(started.URL, "secret-token") {
		t.Fatalf("started.URL leaked credentials: %q", started.URL)
	}
	if started.FolderName != "orca" {
		t.Fatalf("started.FolderName = %q, want orca", started.FolderName)
	}

	var sawReceiving bool
	var completed domain.ProjectCloneJob
	deadline := time.After(5 * time.Second)
	for completed.State != domain.ProjectCloneStateCompleted {
		select {
		case snap, ok := <-sub.Events():
			if !ok {
				t.Fatal("subscription closed unexpectedly")
			}
			for _, job := range snap {
				if job.ID != started.ID {
					continue
				}
				if job.Progress != nil && job.Progress.Phase == domain.ProjectClonePhaseReceiving {
					sawReceiving = true
				}
				if job.State == domain.ProjectCloneStateCompleted {
					completed = job
				}
				if job.State == domain.ProjectCloneStateFailed {
					t.Fatalf("job failed unexpectedly: %s", job.Error)
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for clone job completion")
		}
	}

	if !sawReceiving {
		t.Fatal("expected to observe receiving progress phase over live subscription")
	}
	if completed.Project == nil || completed.Project.Name != "orca" || completed.Project.Kind != domain.ProjectKindRepo {
		t.Fatalf("completed.Project = %+v, want orca repo", completed.Project)
	}

	// Dismissing completed job removes it and notifies subscribers.
	dismissed, err := ins.CancelCloneJob(context.Background(), started.ID)
	if err != nil {
		t.Fatalf("CancelCloneJob(dismiss): %v", err)
	}
	if dismissed.ID != started.ID || dismissed.State != domain.ProjectCloneStateCompleted {
		t.Fatalf("dismissed = %+v, want completed job", dismissed)
	}
	jobs, err := ins.ListCloneJobs(context.Background())
	if err != nil {
		t.Fatalf("ListCloneJobs: %v", err)
	}
	if len(jobs) != 0 {
		t.Fatalf("ListCloneJobs after dismiss = %+v, want empty", jobs)
	}
}

func TestCloneJobManager_CancelKillsProcessTreeAndUnlocksDestination(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	reposDir := filepath.Join(root, "repos")
	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		t.Fatal(err)
	}
	startedMarker := filepath.Join(root, "git-started")

	fakeGit := filepath.Join(root, "slow-git")
	script := fmt.Sprintf(`#!/bin/sh
printf "Cloning into 'staging'...\n" >&2
sleep 30 &
echo $$ > %q
wait
`, startedMarker)
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ins := New(root, WithHomeDir(root), WithGitBin(fakeGit))
	defer func() { _ = ins.Close() }()

	job, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	})
	if err != nil {
		t.Fatalf("StartCloneJob: %v", err)
	}

	// The shell leads the process group. Check that the child is alive too.
	var pgid int
	waitDeadline := time.Now().Add(3 * time.Second)
	for {
		data, err := os.ReadFile(startedMarker)
		if err == nil && len(data) > 0 {
			pgid, err = strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil || pgid <= 0 {
				t.Fatalf("invalid git process group %q", data)
			}
			break
		}
		if time.Now().After(waitDeadline) {
			t.Fatalf("fake git did not start a child process: %v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
	if alive, err := process.GroupAlive(pgid, pgid); err != nil || !alive {
		t.Fatalf("git child in group %d before cancellation: alive=%t, err=%v", pgid, alive, err)
	}

	// Duplicate clone to same destination returns ErrConflict.
	if _, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("concurrent StartCloneJob err = %v, want ErrConflict", err)
	}

	cancelled, err := ins.CancelCloneJob(context.Background(), job.ID)
	if err != nil {
		t.Fatalf("CancelCloneJob: %v", err)
	}
	if cancelled.State != domain.ProjectCloneStateCancelled {
		t.Fatalf("cancelled.State = %q, want cancelled", cancelled.State)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := process.WaitGroupExit(ctx, pgid); err != nil {
		t.Fatalf("waiting for git process group %d after cancellation: %v", pgid, err)
	}

	// Destination and staging directories must not remain.
	entries, err := os.ReadDir(reposDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("reposDir after cancel has unexpected entries: %+v", entries)
	}

	// ListCloneJobs has no zombie cancelled job.
	remaining, err := ins.ListCloneJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 0 {
		t.Fatalf("remaining jobs = %+v, want empty", remaining)
	}

	// Destination is immediately unlocked for a new clone attempt.
	job2, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	})
	if err != nil {
		t.Fatalf("retry StartCloneJob after cancel: %v", err)
	}
	_, _ = ins.CancelCloneJob(context.Background(), job2.ID)
}

func TestCloneJobManager_StallTimeoutAndRetentionExpiry(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	reposDir := filepath.Join(root, "repos")
	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fakeGit := filepath.Join(root, "stalled-git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nsleep 10\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ins := New(
		root,
		WithHomeDir(root),
		WithGitBin(fakeGit),
		WithCloneTimeouts(150*time.Millisecond, 5*time.Second),
		WithCloneRetention(150*time.Millisecond),
	)
	defer func() { _ = ins.Close() }()

	sub, err := ins.SubscribeCloneJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	job, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	})
	if err != nil {
		t.Fatalf("StartCloneJob: %v", err)
	}

	var failed domain.ProjectCloneJob
	var pruned bool
	deadline := time.After(5 * time.Second)
	for !pruned {
		select {
		case snap := <-sub.Events():
			if failed.State != domain.ProjectCloneStateFailed {
				for _, cur := range snap {
					if cur.ID == job.ID && cur.State == domain.ProjectCloneStateFailed {
						failed = cur
					}
				}
			} else if len(snap) == 0 {
				pruned = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for stall failure and retention prune (failed=%+v)", failed)
		}
	}

	if !strings.Contains(failed.Error, "stalled without progress") {
		t.Fatalf("failed.Error = %q, want stall timeout message", failed.Error)
	}
}

func TestCloneJobManager_SlowSamePhaseProgressNotDroppedAndStagingPathScrubbed(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	reposDir := filepath.Join(root, "repos")
	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Hold a frozen clock per progress step and advance it by 2s only between writes.
	// If raw activity stole the shared broadcast throttle inside the same Write,
	// the 42% update would see elapsed == 0 < 200ms and be dropped.
	var clockOffsetSec atomic.Int64
	baseTime := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		return baseTime.Add(time.Duration(clockOffsetSec.Load()) * time.Second)
	}

	gate42 := filepath.Join(root, "gate-42")
	gateFail := filepath.Join(root, "gate-fail")
	fakeGit := filepath.Join(root, "slow-progress-git")
	script := fmt.Sprintf(`#!/bin/sh
dest=""
for arg in "$@"; do dest="$arg"; done
printf "Receiving objects:  10%%%% (10/100), 1.00 MiB | 0.50 MiB/s\r" >&2
while [ ! -f %q ]; do sleep 0.01; done
printf "Receiving objects:  42%%%% (42/100), 4.20 MiB | 0.50 MiB/s\r" >&2
while [ ! -f %q ]; do sleep 0.01; done
printf "\nfatal: could not create work tree dir '%%s': No space left on device\n" "$dest" >&2
exit 128
`, gate42, gateFail)
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ins := New(root, WithHomeDir(root), WithGitBin(fakeGit), WithClock(clock))
	defer func() { _ = ins.Close() }()

	sub, err := ins.SubscribeCloneJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	job, err := ins.StartCloneJob(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	})
	if err != nil {
		t.Fatalf("StartCloneJob: %v", err)
	}

	var saw10 bool
	deadline := time.After(5 * time.Second)
	for !saw10 {
		select {
		case snap := <-sub.Events():
			for _, cur := range snap {
				if cur.ID == job.ID && cur.Progress != nil && cur.Progress.Percent != nil && *cur.Progress.Percent == 10 {
					saw10 = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for initial 10%% progress update")
		}
	}

	// Advance the frozen clock by 2s (>1s activity throttle), then release the 42% write.
	clockOffsetSec.Store(2)
	if err := os.WriteFile(gate42, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}

	var saw42 bool
	deadline = time.After(5 * time.Second)
	for !saw42 {
		select {
		case snap := <-sub.Events():
			for _, cur := range snap {
				if cur.ID == job.ID && cur.Progress != nil && cur.Progress.Percent != nil && *cur.Progress.Percent == 42 {
					saw42 = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for 42%% same-phase progress update (throttle stolen by raw activity)")
		}
	}

	// Release fake git to fail referencing its staging path and verify .zavod-clone-* is scrubbed.
	if err := os.WriteFile(gateFail, []byte("go"), 0o644); err != nil {
		t.Fatal(err)
	}
	var failedErr string
	deadline = time.After(5 * time.Second)
	for failedErr == "" {
		select {
		case snap := <-sub.Events():
			for _, cur := range snap {
				if cur.ID == job.ID && cur.State == domain.ProjectCloneStateFailed {
					failedErr = cur.Error
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for failed clone error")
		}
	}
	if strings.Contains(failedErr, ".zavod-clone-") {
		t.Fatalf("failed.Error leaked staging directory path: %q", failedErr)
	}
	if !strings.Contains(failedErr, "No space left on device") {
		t.Fatalf("failed.Error = %q, want preserved git error message", failedErr)
	}
}

func TestCloneJobSub_MonotonicSeqDropsOutOfOrderSnapshots(t *testing.T) {
	t.Parallel()

	sub := &cloneJobSub{
		ch:      make(chan []domain.ProjectCloneJob, cloneSubBufSize),
		lastSeq: 2,
	}

	newer := []domain.ProjectCloneJob{{ID: "j1", State: domain.ProjectCloneStateCompleted}}
	stale := []domain.ProjectCloneJob{{ID: "j1", State: domain.ProjectCloneStateRunning}}

	// Seq <= initial lastSeq is ignored.
	sub.sendLatest(2, stale)
	select {
	case got := <-sub.ch:
		t.Fatalf("expected seq 2 to be ignored, got %+v", got)
	default:
	}

	// Higher seq delivers, then lower seq is dropped so stale state cannot overwrite terminal state.
	sub.sendLatest(5, newer)
	sub.sendLatest(4, stale)

	got := <-sub.ch
	if len(got) != 1 || got[0].State != domain.ProjectCloneStateCompleted {
		t.Fatalf("got = %+v, want completed snapshot from seq 5", got)
	}
}

func TestRunGitCloneWithProgress_ForcesCLocaleEnvironment(t *testing.T) {
	t.Setenv("LANG", "ru_RU.UTF-8")
	t.Setenv("LANGUAGE", "ru_RU:ru")

	root := t.TempDir()
	reposDir := filepath.Join(root, "repos")
	if err := os.MkdirAll(reposDir, 0o755); err != nil {
		t.Fatal(err)
	}

	envOut := filepath.Join(root, "git-locale.txt")
	fakeGit := filepath.Join(root, "locale-git")
	script := fmt.Sprintf(`#!/bin/sh
dest=""
for arg in "$@"; do dest="$arg"; done
printf "LC_ALL=%%s\nLANGUAGE=%%s\n" "${LC_ALL:-}" "${LANGUAGE:-}" > %q
mkdir -p "$dest/.git"
`, envOut)
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ins := New(root, WithHomeDir(root), WithGitBin(fakeGit))
	defer func() { _ = ins.Close() }()

	if _, err := ins.CloneProject(context.Background(), domain.CloneProjectRequest{
		URL:       "https://github.com/stablyai/orca.git",
		TargetDir: reposDir,
	}); err != nil {
		t.Fatalf("CloneProject: %v", err)
	}

	raw, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("read locale output: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, "LC_ALL=C\n") || !strings.Contains(got, "LANGUAGE=C\n") {
		t.Fatalf("git subprocess env = %q, want LC_ALL=C and LANGUAGE=C", got)
	}
}
