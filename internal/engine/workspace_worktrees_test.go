package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func mustToolEvent(t *testing.T, p domain.ToolCallEventPayload) domain.StreamEvent {
	t.Helper()
	p.Kind = domain.StreamEventKindToolCall
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal tool call: %v", err)
	}
	return domain.StreamEvent{
		Kind:        domain.StreamEventKindToolCall,
		PayloadJSON: raw,
	}
}

func TestExtractWorktreeToolSignalsOwnershipVsPassiveMentions(t *testing.T) {
	t.Parallel()

	const (
		wtOwned   = "/Users/dev/.agent-kit/tasks/feat~2Fowned/zavod-next"
		wtForeign = "/Users/dev/.agent-kit/tasks/feat~2Fforeign/zavod-next"
		repoMain  = "/Users/dev/repos/zavod-next"
	)
	ownedNeedles := worktreePathNeedles(repoMain, wtOwned)
	foreignNeedles := worktreePathNeedles(repoMain, wtForeign)

	t.Run("ignores passive reads, search, subagent prompts, read-only bash/git, and content quotes", func(t *testing.T) {
		events := []domain.StreamEvent{
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "read_file",
				Category:     domain.ToolCallCategoryRead,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"Path":"` + wtForeign + `/internal/a.go"}`,
				Output:       "mentions " + wtForeign,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "grep_search",
				Category:     domain.ToolCallCategorySearch,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"Path":"` + wtForeign + `"}`,
				Output:       wtForeign + `/a.go:1:foo`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "invoke_subagent",
				Category:     domain.ToolCallCategorySubagent,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"Prompt":"Compare with ` + wtForeign + `"}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "write_file",
				Category:     domain.ToolCallCategoryWrite,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"Path":"` + repoMain + `/report.md","Content":"Example path: ` + wtForeign + `/a.go"}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"git --no-optional-locks -C ` + wtForeign + ` log -n 5 --oneline"}`,
				Output:       wtForeign + "\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"rg -n foo ` + wtForeign + ` && cat ` + wtForeign + `/README.md"}`,
				Output:       wtForeign + `/README.md`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"agent-kit task status '{\"repo\":\"` + repoMain + `\"}'"}`,
				Output:       `{"worktree":"` + wtForeign + `"}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"agent-kit task ensure '{\"branch\":\"feat/x\",\"source_path\":\"` + wtForeign + `\"}'"}`,
				Output:       "Command exited with code 0.\n\nCommand output:\n{\"status\":\"branch_in_use\",\"worktree\":\"" + wtForeign + "\"}\n",
			}),
			// Running -> Failed pair for `git worktree add` (real driver event sequence):
			// neither the running start event nor the failed completion may attach wtForeign.
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusRunning,
				RawArguments: `{"CommandLine":"git worktree add ` + wtForeign + ` feat/foreign"}`,
				Output:       "Preparing worktree " + wtForeign + "\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusFailed,
				RawArguments: `{"CommandLine":"git worktree add ` + wtForeign + ` feat/foreign"}`,
				Output:       "fatal: '" + wtForeign + "' already exists",
			}),
			// Completed status with non-zero ExitCode must also be rejected.
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				ExitCode:     intPtr(1),
				RawArguments: `{"CommandLine":"git worktree add ` + wtForeign + ` feat/foreign"}`,
				Output:       wtForeign + "\n",
			}),
			// Running streaming delta of a mutating command or Pi ensure_task_repo must not populate outputs.
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusRunning,
				RawArguments: `{"CommandLine":"custom-script"}`,
				Output:       wtForeign + "\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:     "ensure_task_repo",
				Category: domain.ToolCallCategoryOther,
				Status:   domain.ToolCallStatusRunning,
				Output:   `{"status":"created","worktree":"` + wtForeign + `"}`,
			}),
			// Shell comments and `-o pipefail` before `-c` keep read-only commands read-only.
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"# inspect foreign worktree\nexport PATH=/opt/homebrew/bin:$PATH; bash -euo pipefail -c 'git -C ` + wtForeign + ` log -n 1'"}`,
				Output:       wtForeign + "\n",
			}),
			// Read-only git status via -C or after cd/pushd, bare cd, and short-circuited
			// cd after a failing guard must never attach a foreign worktree.
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"git -C ` + wtForeign + ` status"}`,
				Output:       wtForeign + "\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"cd ` + wtForeign + ` && git status"}`,
				Output:       wtForeign + "\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"pushd \"` + wtForeign + `\" && rg -n foo"}`,
				Output:       wtForeign + "/a.go:1:foo\n",
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"cd ` + wtForeign + `"}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusFailed,
				RawArguments: `{"CommandLine":"false && cd ` + wtForeign + `"}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				ExitCode:     intPtr(1),
				RawArguments: `{"CommandLine":"false && cd ` + wtForeign + ` && go test ./..."}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusFailed,
				RawArguments: `{"CommandLine":"test -d ` + wtForeign + ` && cd ` + wtForeign + ` && go test ./..."}`,
			}),
			mustToolEvent(t, domain.ToolCallEventPayload{
				Name:         "run_command",
				Category:     domain.ToolCallCategoryBash,
				Status:       domain.ToolCallStatusCompleted,
				RawArguments: `{"CommandLine":"bash -c 'cd \"` + wtForeign + `\" && git status'"}`,
				Output:       wtForeign + "\n",
			}),
		}

		sig := extractWorktreeToolSignals(events)
		if anyOwnedPathMatches(sig.ownedPaths, foreignNeedles) {
			t.Fatalf("expected passive mentions not to populate ownedPaths for foreign wt, got %+v", sig.ownedPaths)
		}
		if len(sig.freshOutputs) != 0 {
			t.Fatalf("expected read-only/listing/running/failed commands not to populate freshOutputs, got %+v", sig.freshOutputs)
		}
		for _, out := range sig.ensureOutputs {
			if wtPath := parseEnsureOutputWorktree(out); wtPath != "" {
				t.Fatalf("expected refused ensure output to resolve empty worktree, got %q", wtPath)
			}
		}
	})

	t.Run("matches explicit ownership signals across harnesses", func(t *testing.T) {
		cases := []struct {
			name  string
			event domain.StreamEvent
		}{
			{
				name: "codex fileChange target path",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "apply_patch",
					Category:     domain.ToolCallCategoryEdit,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"changes":[{"path":"` + wtOwned + `/internal/x.go","kind":"update","diff":"-a\n+b"}]}`,
				}),
			},
			{
				name: "bash cwd inside worktree",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:     "bash",
					Category: domain.ToolCallCategoryBash,
					Status:   domain.ToolCallStatusCompleted,
					Cwd:      wtOwned + "/web",
					Summary:  "npm test",
				}),
			},
			{
				name: "bash cd into worktree",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusFailed,
					RawArguments: `{"CommandLine":"cd \"` + wtOwned + `\" && go test ./..."}`,
				}),
			},
			{
				name: "bash env setup then cd into worktree on failure",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusFailed,
					RawArguments: `{"CommandLine":"export CGO_ENABLED=0 && cd \"` + wtOwned + `\" && go test ./..."}`,
				}),
			},
			{
				name: "bash cd after non-setup segment when command succeeds",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"mkdir -p tmp && cd \"` + wtOwned + `\" && go test ./..."}`,
				}),
			},
			{
				name: "bash env-prefixed mutating git -C push",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"ALL_PROXY= git -C ` + wtOwned + ` push origin feat/owned"}`,
				}),
			},
			{
				name: "bash agent-kit task commit stdin heredoc",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"agent-kit task commit - <<'JSON'\n{\n  \"repo\": \"` + wtOwned + `\",\n  \"paths\": [\"a.go\"],\n  \"message\": \"fix\"\n}\nJSON"}`,
				}),
			},
			{
				name: "bash agent-kit task ensure reused output with agy framing",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"export PATH=/opt/homebrew/bin:$PATH; zsh -lc \"agent-kit task ensure '{\\\"branch\\\":\\\"feat/owned\\\"}'\""}`,
					Output:       "Command exited with code 0.\n\nCommand output:\n{\"status\":\"reused\",\"worktree\":\"" + wtOwned + "\"}\n",
				}),
			},
			{
				name: "pi native ensure_task_repo with JSON content envelope",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:     "ensure_task_repo",
					Category: domain.ToolCallCategoryOther,
					Status:   domain.ToolCallStatusCompleted,
					Output:   `{"content":[{"type":"text","text":"{\"status\":\"reused\",\"worktree\":\"` + wtOwned + `\"}"}]}`,
				}),
			},
			{
				name: "pi native checkpoint_commit",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "checkpoint_commit",
					Category:     domain.ToolCallCategoryOther,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"repo":"` + wtOwned + `","paths":["a.go"]}`,
				}),
			},
			{
				name: "completed git -C foreign worktree add matches only target path",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"git -C ` + wtForeign + ` worktree add -b feat/owned ` + wtOwned + ` origin/main"}`,
				}),
			},
			{
				name: "bash -o pipefail -c cd into worktree",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "run_command",
					Category:     domain.ToolCallCategoryBash,
					Status:       domain.ToolCallStatusCompleted,
					RawArguments: `{"CommandLine":"bash -o pipefail -c 'cd \"` + wtOwned + `\" && go test ./...'"}`,
				}),
			},
			{
				name: "clipped large write_file JSON and agy File summary fallback",
				event: mustToolEvent(t, domain.ToolCallEventPayload{
					Name:         "write_file",
					Category:     domain.ToolCallCategoryWrite,
					Status:       domain.ToolCallStatusCompleted,
					Summary:      "File " + wtOwned + "/big.go",
					RawArguments: `{"Path":"` + wtOwned + `/big.go","Content":"` + strings.Repeat(`escaped \"quote\" `, 4096),
				}),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sig := extractWorktreeToolSignals([]domain.StreamEvent{tc.event})
				if anyOwnedPathMatches(sig.ownedPaths, foreignNeedles) {
					t.Fatalf("expected %s not to match foreign worktree, ownedPaths=%+v", tc.name, sig.ownedPaths)
				}
				matched := anyOwnedPathMatches(sig.ownedPaths, ownedNeedles)
				if !matched {
					for _, out := range sig.ensureOutputs {
						if wtPath := parseEnsureOutputWorktree(out); wtPath != "" && isOwnedPathMatch(wtPath, ownedNeedles) {
							matched = true
							break
						}
					}
				}
				if !matched {
					t.Fatalf("expected %s to match owned worktree, signals=%+v", tc.name, sig)
				}
			})
		}
	})
}

func intPtr(v int) *int { return &v }
