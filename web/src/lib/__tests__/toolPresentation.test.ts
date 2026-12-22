import { describe, expect, it } from "vitest";
import {
  classifySubagentControlTool,
  extractSkillRead,
  formatActionGroupSummary,
  formatActiveActionCaption,
  formatRussianFileCount,
  formatRussianSkillCount,
  formatToolStation,
  groupExpandedActions,
  isSubagentLaunchTool,
  parseCleanPath,
  parseDefineSubagentArgs,
  parseShellCommand,
  parseSkillPath,
  resolveToolDisplayCategory,
} from "../toolPresentation.js";
import type { XRayActionItem, XRayToolCall } from "../xray.js";

function makeTool(overrides: Partial<XRayToolCall> = {}): XRayToolCall {
  return {
    kind: "tool_call",
    id: overrides.id ?? "tc-1",
    seq: overrides.seq ?? 1,
    name: overrides.name ?? "bash",
    category: overrides.category ?? "bash",
    status: overrides.status ?? "completed",
    outputTruncated: false,
    createdAt: "2026-12-09T10:00:00Z",
    canonical: {
      kind: "tool_call",
      toolCallId: overrides.id ?? "tc-1",
      name: overrides.name ?? "bash",
      category: overrides.category ?? "bash",
      status: overrides.status ?? "completed",
    },
    ...overrides,
  };
}

describe("toolPresentation", () => {
  it("strips driver File prefix and relative traversal noise from read paths", () => {
    const parsed = parseCleanPath("File ../../../.agents/skills/product-design/SKILL.md");
    expect(parsed.name).toBe("SKILL.md");
    expect(parsed.dir).toBe(".agents/skills/product-design/");
    expect(parsed.parts).toEqual([
      { text: ".agents/skills/product-design/", tone: "dim" },
      { text: "SKILL.md", tone: "bright" },
    ]);

    const repoFile = parseCleanPath(
      "File ../../../repos/zavod-next/web/src/components/feed/ProjectPickerPopover.svelte",
    );
    expect(repoFile.name).toBe("ProjectPickerPopover.svelte");
    expect(repoFile.dir).toBe("zavod-next/web/src/components/feed/");

    const deepFile = parseCleanPath(
      "File /Users/dev/repos/zavod-next/web/src/components/feed/nested/deep/VeryLongPathFile.svelte",
    );
    expect(deepFile.name).toBe("VeryLongPathFile.svelte");
    expect(deepFile.dir).toBe("…/nested/deep/");

    const traversedHome = parseCleanPath(
      "File ../../../../../Users/dev/repos/zavod-next/README.md",
    );
    expect(traversedHome.name).toBe("README.md");
    expect(traversedHome.dir).toBe("zavod-next/");
  });

  it("parses rg, git -C compound commands, and redacts secret env vars", () => {
    const rg = parseShellCommand("rg -n --files /Users/dev/repos/zavod-next | head -n 120");
    expect(rg.parsed).toBe(true);
    expect(rg.title).toBe("rg · --files ~/repos/zavod-next");
    expect(rg.firstProg).toBe("rg");

    const rgSearch = parseShellCommand(
      'rg -n "project|Project|folder" /Users/dev/repos/zavod-next/web/src',
    );
    expect(rgSearch.title).toBe("rg · project|Project|folder");

    const gitCompound = parseShellCommand(
      "git -C /Users/dev/repos/zavod-next status && git -C /Users/dev/repos/zavod-next log -n 5 --oneline",
    );
    expect(gitCompound.parsed).toBe(true);
    expect(gitCompound.title).toBe("git · 2 commands");
    expect(gitCompound.context).toContainEqual(
      expect.objectContaining({ text: "in ~/repos/zavod-next" }),
    );
    expect(gitCompound.scriptLines.map((l) => l.prog)).toEqual(["git", "git"]);
    // Shared `-C /path` is stripped from individual script lines
    expect(gitCompound.scriptLines[0].args.map((a) => a.text).join("")).not.toContain("-C");

    const secretCmd = parseShellCommand("API_TOKEN=secret123 pytest");
    expect(secretCmd.title).toBe("pytest · pytest");
    expect(secretCmd.context).toContainEqual(
      expect.objectContaining({ text: "API_TOKEN=[REDACTED]" }),
    );
    expect(JSON.stringify(secretCmd)).not.toContain("secret123");
  });

  it("detects test pass/fail chips and formats clean station views", () => {
    const station = formatToolStation(
      makeTool({
        category: "bash",
        summary: "cd /Users/dev/zavod-next && npm run test -- composer-persistence",
        output: "Test Files 1 passed (1)\nTests 14 passed (14)",
        exitCode: 0,
      }),
    );
    expect(station.verb).toBe("BASH");
    expect(station.subjectParts[0]?.text).toBe("npm · run test");
    expect(station.chips.map((c) => c.text)).toEqual([
      "in ~/zavod-next",
      "PASS 14",
      "exit 0",
    ]);

    // Falls back to rawArguments.command when driver omits summary or uses a generic placeholder (e.g. pi bash)
    const piBash = formatToolStation(
      makeTool({
        category: "bash",
        name: "bash",
        summary: undefined,
        rawArguments: JSON.stringify({ command: "echo hello-from-pi" }),
      }),
    );
    expect(piBash.subjectParts[0]?.text).toBe("echo · hello-from-pi");

    const genericBash = formatToolStation(
      makeTool({
        category: "bash",
        name: "bash",
        summary: "bash",
        rawArguments: JSON.stringify({ command: "echo hello-from-pi" }),
      }),
    );
    expect(genericBash.subjectParts[0]?.text).toBe("echo · hello-from-pi");

    const whitespaceSummary = formatToolStation(
      makeTool({
        category: "bash",
        name: "bash",
        summary: "   ",
      }),
    );
    expect(whitespaceSummary.subjectParts[0]?.text).toBe("bash script");

    const whitespaceRead = formatToolStation(
      makeTool({
        category: "read",
        name: "read_file",
        summary: "   ",
      }),
    );
    expect(whitespaceRead.subjectParts[0]?.text).toBe("read_file");
  });

  it("formats first-person Russian active captions", () => {
    expect(
      formatActiveActionCaption(
        makeTool({
          category: "read",
          name: "read",
          summary: "File ../../../repos/zavod-next/README.md",
        }),
      ),
    ).toEqual({ verb: "Читаю", detail: "README.md" });

    expect(
      formatActiveActionCaption(
        makeTool({
          category: "read",
          name: "read",
          summary: "File ../../../.agents/skills/product-design/SKILL.md",
        }),
      ),
    ).toEqual({ verb: "Читаю скилл", detail: "product-design" });

    expect(
      formatActiveActionCaption(
        makeTool({
          category: "bash",
          name: "bash",
          summary: 'rg -n "project-picker" web/src',
        }),
      ),
    ).toEqual({ verb: "Ищу", detail: "project-picker" });

    expect(
      formatActiveActionCaption(
        makeTool({
          category: "bash",
          name: "bash",
          summary: "git -C /Users/dev/zavod-next status",
        }),
      ),
    ).toEqual({ verb: "Выполняю", detail: "git · status" });

    // Skips directory flags (--prefix, -C) so long worktree paths do not eat the action caption
    expect(
      formatActiveActionCaption(
        makeTool({
          category: "bash",
          name: "bash",
          summary: "npm --prefix /Users/dev/.agent-kit/tasks/feat~2Fworktree_perm_plan_sticky/zavod-next/web run test",
        }),
      ),
    ).toEqual({ verb: "Выполняю", detail: "npm · run test" });

    expect(
      formatActiveActionCaption(
        makeTool({
          category: "bash",
          name: "bash",
          summary: "go -C /Users/dev/.agent-kit/tasks/feat/zavod-next test ./internal/engine/...",
        }),
      ),
    ).toEqual({ verb: "Выполняю", detail: "go · test ./internal/engine/..." });

    // Subagent station view replaces useless "Run invoke_subagent" with role + task and suppresses generic tooltips
    const subStation = formatToolStation(
      makeTool({
        category: "subagent",
        name: "invoke_subagent",
        summary: "Run invoke_subagent",
        rawArguments: JSON.stringify({
          Role: "Codebase Researcher",
          Prompt: "Inspect worktree layout\nMore details",
        }),
      }),
    );
    expect(subStation.subjectParts.map((p) => p.text).join("")).toBe(
      "Codebase Researcher · Inspect worktree layout",
    );
    expect(subStation.fullTooltip).toBe("Inspect worktree layout");

    const bareSubStation = formatToolStation(
      makeTool({
        category: "subagent",
        name: "invoke_subagent",
        summary: "Run invoke_subagent",
      }),
    );
    expect(bareSubStation.subjectParts.map((p) => p.text).join("")).toBe("Субагент");
    expect(bareSubStation.fullTooltip).toBe("");

    // define_subagent formats name, description, and capability chips cleanly instead of raw "TOOL Run define_subagent"
    const defStation = formatToolStation(
      makeTool({
        category: "other",
        name: "define_subagent",
        summary: "Run define_subagent",
        rawArguments: JSON.stringify({
          Name: "visual-approver",
          Description: "Boots an isolated zavod server and checks UI",
          EnableWriteTools: true,
          SystemPrompt: "You are an independent Visual & UX Approver.",
        }),
      }),
    );
    expect(defStation.verb).toBe("AGENT");
    expect(defStation.subjectParts.map((p) => p.text).join("")).toBe(
      "visual-approver · Boots an isolated zavod server and checks UI",
    );
    expect(defStation.chips.map((c) => c.text)).toContain("write");
    expect(
      formatActiveActionCaption(
        makeTool({
          category: "other",
          name: "define_subagent",
          summary: "Run define_subagent",
          rawArguments: JSON.stringify({ Name: "visual-approver" }),
        }),
      ),
    ).toEqual({ verb: "Настраиваю", detail: "visual-approver" });

    // Secret redaction applies to define_subagent description and systemPrompt
    const secretArgs = JSON.stringify({
      Name: "auditor",
      Description: "Use Bearer ghp_123456789012345678901234567890123456",
      SystemPrompt: "Authorization: Bearer sk-secret-value-1234567890",
    });
    const redactedDef = formatToolStation(
      makeTool({
        category: "other",
        name: "define_subagent",
        summary: "Run define_subagent",
        rawArguments: secretArgs,
      }),
    );
    expect(redactedDef.subjectParts.map((p) => p.text).join("")).not.toContain("ghp_1234567890");
    const parsedDef = parseDefineSubagentArgs(secretArgs);
    expect(parsedDef?.description).not.toContain("ghp_1234567890");
    expect(parsedDef?.systemPrompt).not.toContain("sk-secret-value-1234567890");
  });

  it("groups consecutive completed read calls while preserving failed, running, and non-read items", () => {
    const actions: XRayActionItem[] = [
      makeTool({ id: "r1", category: "read", name: "read", summary: "a.ts" }),
      makeTool({ id: "r2", category: "read", name: "read", summary: "b.ts" }),
      makeTool({ id: "r3", category: "read", name: "read", summary: "c.ts" }),
      makeTool({ id: "b1", category: "bash", name: "bash", summary: "git status" }),
      makeTool({ id: "r4", category: "read", name: "read", summary: "d.ts" }),
      makeTool({ id: "r5", category: "read", name: "read", status: "failed", summary: "e.ts" }),
    ];

    const grouped = groupExpandedActions(actions);
    expect(grouped).toHaveLength(4);
    expect(grouped[0]).toMatchObject({ kind: "read_batch" });
    if (grouped[0].kind === "read_batch") {
      expect(grouped[0].tools.map((t) => t.id)).toEqual(["r1", "r2", "r3"]);
    }
    expect(grouped[1]).toMatchObject({ kind: "action" });
    expect(grouped[2]).toMatchObject({ kind: "action" });
    expect(grouped[3]).toMatchObject({ kind: "action" });

    expect(formatRussianFileCount(1)).toBe("1 файл");
    expect(formatRussianFileCount(2)).toBe("2 файла");
    expect(formatRussianFileCount(5)).toBe("5 файлов");
    expect(formatRussianFileCount(21)).toBe("21 файл");
  });

  it("labels active schedules by duration and leaves unrelated or invalid calls alone", () => {
    const tool = makeTool({
      category: "other", name: "schedule", status: "running",
      rawArguments: JSON.stringify({ DurationSeconds: 20, Prompt: "Check CI" }),
    });
    expect(formatActiveActionCaption(tool)).toEqual({ verb: "Жду", detail: "20 сек" });
    for (const rawArguments of [undefined, "{", "null", "{}", '{"DurationSeconds":-1}', '{"DurationSeconds":"20"}']) {
      expect(formatToolStation({ ...tool, rawArguments }).verb).toBe("TOOL");
    }
    expect(formatToolStation({ ...tool, name: "reschedule" }).verb).toBe("TOOL");
    expect(formatToolStation({ ...tool, category: "bash" }).verb).toBe("BASH");
  });

  it("treats Codex wait and collab control calls as coordination actions rather than spawned subagents", () => {
    const waitAll = makeTool({
      category: "subagent",
      name: "wait",
      summary: "wait",
      rawArguments: JSON.stringify({ model: null, prompt: null, receiverThreadIds: [], tool: "wait" }),
    });
    expect(classifySubagentControlTool(waitAll)).toBe("wait");
    expect(isSubagentLaunchTool(waitAll)).toBe(false);
    expect(formatActiveActionCaption(waitAll)).toEqual({ verb: "Жду", detail: "субагентов" });
    const waitAllStation = formatToolStation(waitAll);
    expect(waitAllStation.verb).toBe("WAIT");
    expect(waitAllStation.subjectParts.map((p) => p.text).join("")).toBe("Ожидание субагентов");

    // Non-subagent custom/MCP tool named "wait" must not be mislabeled as subagent coordination.
    const genericWait = makeTool({
      category: "other",
      name: "wait",
      summary: "wait 5s",
    });
    expect(classifySubagentControlTool(genericWait)).toBeNull();
    expect(formatToolStation(genericWait).verb).toBe("TOOL");
    expect(formatActiveActionCaption(genericWait)).toEqual({ verb: "Выполняю", detail: "wait 5s" });

    const waitTwo = makeTool({
      category: "subagent",
      name: "waitAgent",
      summary: "waitAgent",
      rawArguments: JSON.stringify({ receiverThreadIds: ["c1", "c2"], tool: "waitAgent" }),
    });
    expect(formatActiveActionCaption(waitTwo)).toEqual({ verb: "Жду", detail: "2 субагентов" });

    const waitOne = makeTool({
      category: "subagent",
      name: "wait",
      summary: "wait",
      childStreamId: "c1",
      rawArguments: JSON.stringify({ receiverThreadIds: ["c1"], tool: "wait" }),
    });
    expect(isSubagentLaunchTool(waitOne)).toBe(false);
    expect(formatActiveActionCaption(waitOne)).toEqual({ verb: "Жду", detail: "субагента" });
    expect(formatToolStation(waitOne, "/root/repair1").subjectParts.map((p) => p.text).join("")).toBe(
      "Ожидание /root/repair1",
    );

    const closeCall = makeTool({
      category: "subagent",
      name: "closeAgent",
      summary: "closeAgent",
      childStreamId: "c1",
    });
    expect(isSubagentLaunchTool(closeCall)).toBe(false);
    expect(formatActiveActionCaption(closeCall)).toEqual({ verb: "Останавливаю", detail: "субагента" });

    const spawnCall = makeTool({
      category: "subagent",
      name: "spawnAgent",
      summary: "Inspect backend",
      childStreamId: "c1",
    });
    expect(isSubagentLaunchTool(spawnCall)).toBe(true);
    expect(formatActiveActionCaption(spawnCall)).toEqual({ verb: "Запускаю", detail: "Inspect backend" });
  });

  it("classifies collapsed bash tool categories identically to parseShellCommand without full script parsing", () => {
    const cases: Array<[string, string]> = [
      ["export FOO=1; cd /repo && rg -n pattern src/", "search"],
      ["set -euo pipefail\ncd /repo\ncat README.md", "read"],
      ["cd /repo && cd /repo && rg pattern src/", "search"],
      ["cd /a && cd /b && rg pattern src/", "bash"],
      ["python3 - <<'PY'\nprint('hello')\nPY", "bash"],
      ["rg pattern src/ && then", "bash"],
    ];
    for (const [cmd, want] of cases) {
      const tool = makeTool({
        category: "bash",
        name: "bash",
        summary: cmd,
        rawArguments: JSON.stringify({ command: cmd }),
      });
      expect(resolveToolDisplayCategory(tool)).toBe(want);
      // Repeated call hits memoized path with identical result.
      expect(resolveToolDisplayCategory(tool)).toBe(want);
    }
    // Non-command rawArguments ({}) falling back to distinct summary values must not collide in cache.
    const emptyArgsSearch = makeTool({
      category: "bash",
      name: "bash",
      summary: "rg needle src/",
      rawArguments: "{}",
    });
    const emptyArgsRead = makeTool({
      category: "bash",
      name: "bash",
      summary: "cat README.md",
      rawArguments: "{}",
    });
    expect(resolveToolDisplayCategory(emptyArgsSearch)).toBe("search");
    expect(resolveToolDisplayCategory(emptyArgsRead)).toBe("read");
    const waitTool = makeTool({
      category: "other",
      name: "schedule",
      rawArguments: JSON.stringify({ DurationSeconds: 30, Prompt: "check" }),
    });
    expect(resolveToolDisplayCategory(waitTool)).toBe("wait");
  });

  it("recognizes skill reads across AGY, Pi, and Codex while keeping references and repo SKILL.md as ordinary reads", () => {
    // Standard skill paths across harnesses (including builtin and nested skill directories).
    expect(parseSkillPath("File ../../../.agents/skills/product-design/SKILL.md")).toEqual({
      name: "product-design",
      rawPath: "../../../.agents/skills/product-design/SKILL.md",
      displayPath: ".agents/skills/product-design/SKILL.md",
    });
    expect(
      parseSkillPath("/Users/dev/.gemini/antigravity-cli/builtin/skills/antigravity_guide/SKILL.md"),
    ).toEqual({
      name: "antigravity_guide",
      rawPath: "/Users/dev/.gemini/antigravity-cli/builtin/skills/antigravity_guide/SKILL.md",
      displayPath: "~/.gemini/antigravity-cli/builtin/skills/antigravity_guide/SKILL.md",
    });
    expect(parseSkillPath("/Users/dev/.codex/skills/.system/skill-creator/SKILL.md")?.name).toBe(
      "skill-creator",
    );

    // Non-skill files: references inside skill directories, repo-local SKILL.md without a skills/ parent, or bare skills/SKILL.md.
    expect(parseSkillPath(".agents/skills/git-task/references/antigravity/workflow.md")).toBeNull();
    expect(parseSkillPath("internal/zavodmcp/SKILL.md")).toBeNull();
    expect(parseSkillPath(".agents/skills/SKILL.md")).toBeNull();
    expect(parseSkillPath(".agents/skills/../SKILL.md")).toBeNull();

    // AGY / Pi direct read_file tool call.
    const agySkill = makeTool({
      category: "read",
      name: "read_file",
      summary: "File ../../../.agents/skills/simple-design/SKILL.md",
      rawArguments: JSON.stringify({ Path: "/Users/dev/.agents/skills/simple-design/SKILL.md" }),
    });
    expect(resolveToolDisplayCategory(agySkill)).toBe("skill");
    const agyStation = formatToolStation(agySkill);
    expect(agyStation.verb).toBe("SKILL");
    expect(agyStation.subjectParts).toEqual([{ text: "simple-design", tone: "bright" }]);
    expect(agyStation.fullTooltip).toBe("~/.agents/skills/simple-design/SKILL.md");

    // Codex read action (category=read with actions[0].path).
    const codexReadSkill = makeTool({
      category: "read",
      name: "bash",
      cwd: "/Users/dev/repos/zavod-next",
      summary: "/bin/zsh -lc \"sed -n '1,120p' /Users/dev/.codex/skills/code-review/SKILL.md\"",
      rawArguments: JSON.stringify({
        command: "/bin/zsh -lc \"sed -n '1,120p' /Users/dev/.codex/skills/code-review/SKILL.md\"",
        cwd: "/Users/dev/repos/zavod-next",
        actions: [
          {
            type: "read",
            command: "sed -n '1,120p' /Users/dev/.codex/skills/code-review/SKILL.md",
            name: "SKILL.md",
            path: "/Users/dev/.codex/skills/code-review/SKILL.md",
          },
        ],
      }),
    });
    expect(extractSkillRead(codexReadSkill)?.name).toBe("code-review");
    expect(resolveToolDisplayCategory(codexReadSkill)).toBe("skill");
    expect(formatToolStation(codexReadSkill).verb).toBe("SKILL");
    expect(formatToolStation(codexReadSkill).subjectParts).toEqual([
      { text: "code-review", tone: "bright" },
    ]);
    expect(formatActiveActionCaption(codexReadSkill)).toEqual({
      verb: "Читаю скилл",
      detail: "code-review",
    });

    // Codex deferred read (rawArguments omitted during history replay) unwraps shell wrapper cleanly.
    const codexDeferredSkill = makeTool({
      category: "read",
      name: "bash",
      cwd: "/Users/dev/repos/zavod-next",
      detailsDeferred: true,
      summary: "/bin/zsh -lc \"sed -n '1,120p' /Users/dev/.codex/skills/code-review/SKILL.md\"",
    });
    expect(extractSkillRead(codexDeferredSkill)).toEqual({
      name: "code-review",
      rawPath: "/Users/dev/.codex/skills/code-review/SKILL.md",
      displayPath: "~/.codex/skills/code-review/SKILL.md",
    });
    const codexDeferredStation = formatToolStation(codexDeferredSkill);
    expect(codexDeferredStation.verb).toBe("SKILL");
    expect(codexDeferredStation.fullTooltip).toBe("~/.codex/skills/code-review/SKILL.md");

    // Codex listFiles on a SKILL.md path (with or without rawArguments) stays ordinary READ.
    const codexListFilesWithArgs = makeTool({
      category: "read",
      name: "bash",
      summary: "ls /Users/dev/.codex/skills/code-review/SKILL.md",
      rawArguments: JSON.stringify({
        command: "ls /Users/dev/.codex/skills/code-review/SKILL.md",
        actions: [
          {
            type: "listFiles",
            command: "ls /Users/dev/.codex/skills/code-review/SKILL.md",
            path: "/Users/dev/.codex/skills/code-review/SKILL.md",
          },
        ],
      }),
    });
    expect(extractSkillRead(codexListFilesWithArgs)).toBeNull();
    expect(resolveToolDisplayCategory(codexListFilesWithArgs)).toBe("read");

    const codexListFilesDeferred = makeTool({
      category: "read",
      name: "bash",
      detailsDeferred: true,
      summary: "ls /Users/dev/.codex/skills/code-review/SKILL.md",
    });
    expect(extractSkillRead(codexListFilesDeferred)).toBeNull();
    expect(resolveToolDisplayCategory(codexListFilesDeferred)).toBe("read");

    // Codex single-action bash with type="unknown" (e.g. piped `cat | head`) keeps live/deferred parity.
    const codexUnknownLive = makeTool({
      category: "bash",
      name: "bash",
      cwd: "/Users/dev/repos/zavod-next",
      summary: "/bin/zsh -lc \"cat ~/.agents/skills/simple-design/SKILL.md | head -n 120\"",
      rawArguments: JSON.stringify({
        command: "/bin/zsh -lc \"cat ~/.agents/skills/simple-design/SKILL.md | head -n 120\"",
        cwd: "/Users/dev/repos/zavod-next",
        actions: [
          {
            type: "unknown",
            command: "cat ~/.agents/skills/simple-design/SKILL.md | head -n 120",
          },
        ],
      }),
    });
    const codexUnknownDeferred = makeTool({
      category: "bash",
      name: "bash",
      cwd: "/Users/dev/repos/zavod-next",
      detailsDeferred: true,
      summary: "/bin/zsh -lc \"cat ~/.agents/skills/simple-design/SKILL.md | head -n 120\"",
    });
    expect(extractSkillRead(codexUnknownLive)?.name).toBe("simple-design");
    expect(extractSkillRead(codexUnknownDeferred)).toEqual(extractSkillRead(codexUnknownLive));
    expect(resolveToolDisplayCategory(codexUnknownLive)).toBe("skill");
    expect(resolveToolDisplayCategory(codexUnknownDeferred)).toBe("skill");

    // Codex single-action read with bare relative path="SKILL.md" resolves cd target from rec.command.
    const codexRelativeRead = makeTool({
      category: "read",
      name: "bash",
      cwd: "/Users/dev/repos/zavod-next",
      summary: "cd ~/.agents/skills/interface-design && cat SKILL.md",
      rawArguments: JSON.stringify({
        command: "cd ~/.agents/skills/interface-design && cat SKILL.md",
        cwd: "/Users/dev/repos/zavod-next",
        actions: [
          {
            type: "read",
            command: "cat SKILL.md",
            name: "SKILL.md",
            path: "SKILL.md",
          },
        ],
      }),
    });
    expect(extractSkillRead(codexRelativeRead)?.name).toBe("interface-design");
    expect(formatToolStation(codexRelativeRead).verb).toBe("SKILL");

    // Codex multi-action bash command starting with SKILL.md must NOT collapse into a single SKILL read.
    const codexMultiActionBash = makeTool({
      category: "bash",
      name: "bash",
      summary: "cat /Users/dev/.codex/skills/a/SKILL.md && rg foo src/",
      rawArguments: JSON.stringify({
        command: "cat /Users/dev/.codex/skills/a/SKILL.md && rg foo src/",
        actions: [
          {
            type: "read",
            command: "cat /Users/dev/.codex/skills/a/SKILL.md",
            path: "/Users/dev/.codex/skills/a/SKILL.md",
          },
          {
            type: "search",
            command: "rg foo src/",
            query: "foo",
          },
        ],
      }),
    });
    expect(extractSkillRead(codexMultiActionBash)).toBeNull();
    expect(resolveToolDisplayCategory(codexMultiActionBash)).not.toBe("skill");

    // Shell bash read of SKILL.md (including cd + relative SKILL.md and pipe into head).
    const bashSkill = makeTool({
      category: "bash",
      name: "bash",
      summary: "cd ~/.agents/skills/interface-design && cat SKILL.md | head -n 120",
      rawArguments: JSON.stringify({
        command: "cd ~/.agents/skills/interface-design && cat SKILL.md | head -n 120",
      }),
      exitCode: 0,
    });
    expect(extractSkillRead(bashSkill)?.name).toBe("interface-design");
    expect(resolveToolDisplayCategory(bashSkill)).toBe("skill");
    const bashStation = formatToolStation(bashSkill);
    expect(bashStation.verb).toBe("SKILL");
    expect(bashStation.subjectParts).toEqual([{ text: "interface-design", tone: "bright" }]);
    expect(bashStation.scriptLines).toHaveLength(1);

    // Must NOT treat mutating/multi-file/piped-search/edit/write commands as skill reads.
    const sedInPlace = makeTool({
      category: "bash",
      name: "bash",
      summary: "sed -i 's/a/b/' ~/.agents/skills/simple-design/SKILL.md",
    });
    expect(extractSkillRead(sedInPlace)).toBeNull();
    expect(resolveToolDisplayCategory(sedInPlace)).toBe("read");

    const catRedirect = makeTool({
      category: "bash",
      name: "bash",
      summary: "cat ~/.agents/skills/simple-design/SKILL.md > /tmp/copy.md",
    });
    expect(extractSkillRead(catRedirect)).toBeNull();

    const catPipeWc = makeTool({
      category: "bash",
      name: "bash",
      summary: "cat ~/.agents/skills/simple-design/SKILL.md | wc -l",
    });
    expect(extractSkillRead(catPipeWc)).toBeNull();

    const editSkill = makeTool({
      category: "edit",
      name: "edit_file",
      summary: "/Users/dev/.agents/skills/simple-design/SKILL.md",
    });
    expect(extractSkillRead(editSkill)).toBeNull();
    expect(resolveToolDisplayCategory(editSkill)).toBe("edit");
    expect(formatToolStation(editSkill).verb).toBe("EDIT");

    // Reference file inside a skill stays ordinary READ.
    const refRead = makeTool({
      category: "read",
      name: "read_file",
      summary: ".agents/skills/git-task/references/antigravity/workflow.md",
    });
    expect(extractSkillRead(refRead)).toBeNull();
    expect(resolveToolDisplayCategory(refRead)).toBe("read");
    expect(formatToolStation(refRead).verb).toBe("READ");
    expect(formatActiveActionCaption(refRead)).toEqual({ verb: "Читаю", detail: "workflow.md" });
  });

  it("batches consecutive skill reads separately from ordinary reads and formats inline action group summaries", () => {
    const actions: XRayActionItem[] = [
      makeTool({
        id: "s1",
        category: "read",
        name: "read_file",
        summary: ".agents/skills/system-understanding/SKILL.md",
      }),
      makeTool({
        id: "s2",
        category: "read",
        name: "read_file",
        summary: ".agents/skills/simple-design/SKILL.md",
      }),
      makeTool({
        id: "s3",
        category: "read",
        name: "read_file",
        summary: ".agents/skills/interface-design/SKILL.md",
      }),
      makeTool({
        id: "r1",
        category: "read",
        name: "read_file",
        summary: ".agents/skills/git-task/references/antigravity/workflow.md",
      }),
      makeTool({
        id: "r2",
        category: "read",
        name: "read_file",
        summary: "internal/zavodmcp/SKILL.md",
      }),
      makeTool({
        id: "b1",
        category: "bash",
        name: "bash",
        summary: "rg -n foo web/src",
      }),
    ];

    const grouped = groupExpandedActions(actions);
    expect(grouped).toHaveLength(3);
    expect(grouped[0]).toMatchObject({ kind: "skill_batch" });
    if (grouped[0].kind === "skill_batch") {
      expect(grouped[0].tools.map((t) => t.id)).toEqual(["s1", "s2", "s3"]);
    }
    expect(grouped[1]).toMatchObject({ kind: "read_batch" });
    if (grouped[1].kind === "read_batch") {
      expect(grouped[1].tools.map((t) => t.id)).toEqual(["r1", "r2"]);
    }
    expect(grouped[2]).toMatchObject({ kind: "action" });

    expect(formatActionGroupSummary(actions, "")).toBe(
      "6 шагов · skill (system-understanding, simple-design, interface-design), read, search",
    );

    // 4+ skills show first 3 inline plus +N remainder, deduplicating repeated reads of the same skill.
    const manySkills: XRayActionItem[] = [
      ...actions.slice(0, 3),
      makeTool({
        id: "s2-chunk2",
        category: "read",
        name: "read_file",
        summary: ".agents/skills/simple-design/SKILL.md",
      }),
      makeTool({
        id: "s4",
        category: "bash",
        name: "bash",
        summary: "cat ~/.agents/skills/code-review/SKILL.md",
      }),
    ];
    expect(formatActionGroupSummary(manySkills, "")).toBe(
      "5 шагов · skill (system-understanding, simple-design, interface-design +1)",
    );

    // A bash skill read appearing after bash + read + search must not be skipped by short-circuiting.
    const lateBashSkill: XRayActionItem[] = [
      makeTool({ id: "b1", category: "bash", name: "bash", summary: "git status" }),
      makeTool({ id: "b2", category: "bash", name: "bash", summary: "cat README.md" }),
      makeTool({ id: "b3", category: "bash", name: "bash", summary: "rg foo src/" }),
      makeTool({
        id: "b4",
        category: "bash",
        name: "bash",
        summary: "cat ~/.agents/skills/simple-design/SKILL.md",
      }),
    ];
    expect(formatActionGroupSummary(lateBashSkill, "")).toBe(
      "4 шага · bash, read, search, skill (simple-design)",
    );

    // Non-zero exitCode on a completed bash skill read must not collapse into a neutral skill_batch.
    const nonZeroSkillBatch: XRayActionItem[] = [
      makeTool({
        id: "ok-s1",
        category: "bash",
        name: "bash",
        summary: "cat ~/.agents/skills/simple-design/SKILL.md",
        exitCode: 0,
      }),
      makeTool({
        id: "bad-s2",
        category: "bash",
        name: "bash",
        summary: "cat ~/.agents/skills/code-review/SKILL.md",
        exitCode: 2,
      }),
    ];
    expect(groupExpandedActions(nonZeroSkillBatch)).toHaveLength(2);
    expect(groupExpandedActions(nonZeroSkillBatch).every((e) => e.kind === "action")).toBe(true);

    expect(formatRussianSkillCount(1)).toBe("1 скилл");
    expect(formatRussianSkillCount(2)).toBe("2 скилла");
    expect(formatRussianSkillCount(5)).toBe("5 скиллов");
    expect(formatRussianSkillCount(21)).toBe("21 скилл");
  });
});
