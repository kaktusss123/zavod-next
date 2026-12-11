import { describe, expect, it } from "vitest";
import type { Stream, StreamEvent } from "../../gen/client.js";
import { ApiError } from "../api.js";
import {
  deriveCloneFolderName,
  formatCloneProjectError,
  isLikelyGitCloneUrl,
} from "../cloneUrl.js";
import { deriveInitialSessionTitle } from "../firstSendState.js";
import {
  estimateModelCostUsd,
  lookupModelPricing,
  normalizeModelIdForPricing,
} from "../modelPricing.js";
import { projectSessionUsage } from "../usageMetrics.js";

function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "root",
    harness: "agy",
    status: "running",
    startedAt: "2026-12-10T10:00:00.000Z",
    ...overrides,
  };
}

function makeTurnEvent(
  seq: number,
  payload: Extract<StreamEvent["payload"], { kind: "turn" }>,
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: `t-${seq}`,
    createdAt: "2026-12-10T10:00:00.000Z",
    payload,
    ...overrides,
  };
}

describe("Stage 5: cloneUrl helpers", () => {
  it("detects valid remote git URLs and derives destination folder names", () => {
    expect(isLikelyGitCloneUrl("https://github.com/org/zavod-next.git")).toBe(true);
    expect(isLikelyGitCloneUrl("git@gitlab.company.ru:group/sub/my-service.git")).toBe(true);
    expect(isLikelyGitCloneUrl("ssh://git@github.com:22/org/repo")).toBe(true);
    expect(isLikelyGitCloneUrl("zavod-next")).toBe(false);
    expect(isLikelyGitCloneUrl("--upload-pack=sh")).toBe(false);
    expect(isLikelyGitCloneUrl("file:///etc/passwd")).toBe(false);

    expect(deriveCloneFolderName("https://github.com/org/zavod-next.git")).toBe("zavod-next");
    expect(deriveCloneFolderName("https://gitlab.company.ru/team/sub/api/")).toBe("api");
    expect(deriveCloneFolderName("git@github.com:org/repo.git")).toBe("repo");
    expect(deriveCloneFolderName("file:///tmp/repo")).toBeNull();
    expect(deriveCloneFolderName("https://github.com/org/-bad.git")).toBeNull();
  });

  it("formats actionable Russian clone errors including 409 existing path extraction", () => {
    const conflict = formatCloneProjectError(
      new ApiError(409, "conflict", "conflict: directory /Users/me/repos/demo already exists"),
    );
    expect(conflict.conflictPath).toBe("/Users/me/repos/demo");
    expect(conflict.message).toContain("/Users/me/repos/demo");

    const sshErr = formatCloneProjectError(
      new ApiError(400, "bad_request", "git clone: SSH authentication failed (Permission denied / publickey)"),
    );
    expect(sshErr.message).toContain("SSH");
    expect(sshErr.hint).toBeTruthy();

    const httpsAuth = formatCloneProjectError(
      new ApiError(400, "bad_request", "git clone: authentication required or credentials rejected"),
    );
    expect(httpsAuth.message).toContain("авторизацию");
    expect(httpsAuth.hint).toContain("GitHub / GitLab");
  });
});

describe("Stage 5: deriveInitialSessionTitle meaningful auto-naming", () => {
  it("strips slash commands, skills, filler greetings, markdown clutter, and code fences", () => {
    expect(
      deriveInitialSessionTitle("/plan почини гонку в snooze после реконнекта"),
    ).toBe("Почини гонку в snooze после реконнекта");

    expect(
      deriveInitialSessionTitle("/skill:simple-design упрости парсер диффов"),
    ).toBe("Упрости парсер диффов");

    expect(
      deriveInitialSessionTitle("$simple-design refactor websocket reconnect"),
    ).toBe("Refactor websocket reconnect");

    // Bare command without task text stays intact.
    expect(deriveInitialSessionTitle("/review")).toBe("/review");

    // Conversational greetings are peeled only when substantive task text remains.
    expect(
      deriveInitialSessionTitle("Привет! Пожалуйста, помоги разобраться почему падает CI"),
    ).toBe("Разобраться почему падает CI");
    expect(deriveInitialSessionTitle("Привет")).toBe("Привет");

    // Fenced code block before prose is skipped in favor of actual question.
    expect(
      deriveInitialSessionTitle(
        "```go\npanic: nil pointer dereference\n```\nПочему падает этот тест?",
      ),
    ).toBe("Почему падает этот тест?");

    // Pure code block falls back to first code line instead of returning empty.
    expect(
      deriveInitialSessionTitle("```ts\nconst x = 42;\n```"),
    ).toBe("const x = 42;");

    // Compacts @file paths, markdown links, inline backticks, and PR/MR URLs.
    expect(
      deriveInitialSessionTitle(
        "Проверь @web/src/stores/snooze.svelte.ts и https://github.com/org/repo/pull/142",
      ),
    ).toBe("Проверь snooze.svelte.ts и PR #142");

    expect(
      deriveInitialSessionTitle(
        "Сделай ревью [SPEC.md](file:///Users/me/SPEC.md) и `internal/workspace/diff.go`",
      ),
    ).toBe("Сделай ревью SPEC.md и diff.go");

    // Preserves filenames/identifiers without corrupting casing.
    expect(
      deriveInitialSessionTitle("snooze.svelte.ts не сбрасывает таймер"),
    ).toBe("snooze.svelte.ts не сбрасывает таймер");

    // Prefers crisp first sentence when prompt is long.
    expect(
      deriveInitialSessionTitle(
        "Почини таймер snooze. Сейчас он не синхронизируется между маком и телефоном при перезагрузке страницы.",
      ),
    ).toBe("Почини таймер snooze");

    // Attachment fallback when text is empty.
    expect(deriveInitialSessionTitle("   ", ["screenshot.png"])).toBe("screenshot.png");
  });
});

describe("Stage 5: modelPricing and honest estimated usage projection", () => {
  it("normalizes provider-prefixed model IDs and resolves reference rates accurately", () => {
    expect(normalizeModelIdForPricing("openrouter/anthropic/claude-sonnet-4:thinking")).toBe(
      "claude-sonnet-4",
    );
    expect(lookupModelPricing("anthropic/claude-opus-4-5")?.inputPerMillion).toBe(5);
    expect(lookupModelPricing("claude-opus-4")?.inputPerMillion).toBe(15);
    expect(lookupModelPricing("google/gemini-2.5-pro")?.outputPerMillion).toBe(10);
    expect(lookupModelPricing("gemini-2.5-flash")?.inputPerMillion).toBe(0.3);
    expect(lookupModelPricing("gpt-5.4")?.inputPerMillion).toBe(1.75);
    expect(lookupModelPricing("gpt-6.1-sol")?.inputPerMillion).toBe(2.5);
    expect(lookupModelPricing("opencode-go/deepseek-v4.1-flash")?.inputPerMillion).toBe(0.27);
    expect(lookupModelPricing("local/custom-unknown-llm")).toBeNull();
  });

  it("avoids double-counting cache tokens on Codex while keeping disjoint accounting on Agy/Pi", () => {
    // Codex: inputTokens=1_000_000 INCLUDES cacheReadTokens=800_000 (totalTokens = 1_100_000).
    // Expected for gpt-5.4 ($1.75 in, $0.175 cacheRead, $14 out):
    // 200k * 1.75 + 800k * 0.175 + 100k * 14 = 0.35 + 0.14 + 1.40 = $1.89
    const codexEst = estimateModelCostUsd(
      "gpt-5.4",
      {
        inputTokens: 1_000_000,
        cacheReadTokens: 800_000,
        outputTokens: 100_000,
        totalTokens: 1_100_000,
      },
      "codex",
    );
    expect(codexEst).not.toBeNull();
    expect(codexEst!.costUsd).toBeCloseTo(1.89, 6);

    // Agy/Anthropic: inputTokens=200_000 is DISJOINT from cacheReadTokens=800_000 (totalTokens = 1_100_000).
    // Expected for claude-sonnet-4 ($3 in, $0.30 cacheRead, $15 out):
    // 200k * 3 + 800k * 0.30 + 100k * 15 = 0.60 + 0.24 + 1.50 = $2.34
    const agyEst = estimateModelCostUsd(
      "anthropic/claude-sonnet-4",
      {
        inputTokens: 200_000,
        cacheReadTokens: 800_000,
        outputTokens: 100_000,
        totalTokens: 1_100_000,
      },
      "agy",
    );
    expect(agyEst).not.toBeNull();
    expect(agyEst!.costUsd).toBeCloseTo(2.34, 6);
  });

  it("projects per-turn model estimates, respects harness costUsd, and prices subagents honestly", () => {
    const root = makeStream({ id: "sess-1:root", role: "root", harness: "agy", modelId: "claude-sonnet-4" });
    const childFlash = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      title: "Researcher",
      harness: "agy",
      modelId: "gemini-2.5-flash",
    });
    const childUnknown = makeStream({
      id: "sess-1:sub-2",
      role: "subagent",
      title: "Custom",
      harness: "agy",
    });

    const events: StreamEvent[] = [
      // Turn 1: claude-sonnet-4 without harness costUsd -> estimated ($3/1M in, $15/1M out)
      // 100k in ($0.30) + 10k out ($0.15) = $0.45
      makeTurnEvent(1, {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          observed: { harness: "agy", modelId: "claude-sonnet-4" },
          scope: "response",
        },
        usage: {
          inputTokens: 100_000,
          outputTokens: 10_000,
          usageScope: "turn",
        },
      }),
      // Turn 2: switches to claude-opus-4-5 ($5/1M in, $25/1M out)
      // 100k in ($0.50) + 10k out ($0.25) = $0.75
      makeTurnEvent(2, {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          observed: { harness: "agy", modelId: "claude-opus-4-5" },
          scope: "response",
        },
        usage: {
          inputTokens: 100_000,
          outputTokens: 10_000,
          usageScope: "turn",
        },
      }),
      // Subagent 1: gemini-2.5-flash ($0.30/1M in, $2.50/1M out) -> 100k in ($0.03) + 10k out ($0.025) = $0.055
      makeTurnEvent(
        3,
        {
          kind: "turn",
          status: "completed",
          usage: { inputTokens: 100_000, outputTokens: 10_000, usageScope: "turn" },
        },
        { streamId: childFlash.id, turnId: "ct-1" },
      ),
      // Subagent 2: no modelId -> MUST stay null (never borrow root model!)
      makeTurnEvent(
        4,
        {
          kind: "turn",
          status: "completed",
          usage: { inputTokens: 100_000, outputTokens: 10_000, usageScope: "turn" },
        },
        { streamId: childUnknown.id, turnId: "ct-2" },
      ),
    ];

    const proj = projectSessionUsage(events, [root, childFlash, childUnknown], root.id, {
      sessionId: "sess-1",
      fallbackModelId: "claude-sonnet-4",
      fallbackHarness: "agy",
    });

    expect(proj.root?.costEstimated).toBe(true);
    expect(proj.root?.costUsd).toBeCloseTo(1.2, 6);
    expect(proj.root?.pricingModelLabel).toBe("тарифы моделей");

    const flashTotals = proj.children.find((c) => c.streamId === childFlash.id);
    expect(flashTotals?.costEstimated).toBe(true);
    expect(flashTotals?.costUsd).toBeCloseTo(0.055, 6);
    expect(flashTotals?.pricingModelLabel).toBe("Gemini Flash");

    const unknownTotals = proj.children.find((c) => c.streamId === childUnknown.id);
    expect(unknownTotals?.costUsd).toBeNull();
    expect(unknownTotals?.costEstimated).toBe(false);

    // Authoritative harness-reported costUsd ALWAYS wins without setting costEstimated.
    const exactEvents: StreamEvent[] = [
      makeTurnEvent(10, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 100_000,
          outputTokens: 10_000,
          costUsd: 0.42,
          usageScope: "turn",
        },
      }),
    ];
    const exactProj = projectSessionUsage(exactEvents, [root], root.id, {
      sessionId: "sess-1",
      fallbackModelId: "claude-sonnet-4",
      fallbackHarness: "agy",
    });
    expect(exactProj.root?.costUsd).toBeCloseTo(0.42, 6);
    expect(exactProj.root?.costEstimated).toBe(false);
  });
});
