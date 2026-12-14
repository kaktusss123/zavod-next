import { describe, expect, it } from "vitest";
import type { NodeInfo, Stream, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../api.js";
import { KnownProjectsCatalog } from "../knownProjectsCatalog.svelte.js";
import {
  deriveCloneFolderName,
  formatCloneProjectError,
  isLikelyGitCloneUrl,
} from "../cloneUrl.js";
import { deriveInitialSessionTitle } from "../firstSendState.js";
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

    const inProgress = formatCloneProjectError(
      new ApiError(409, "conflict", "conflict: clone already in progress for /Users/me/repos/demo"),
      "/Users/me/repos/demo",
    );
    expect(inProgress.conflictPath).toBeUndefined();
    expect(inProgress.message).toContain("уже выполняется");

    const notDir = formatCloneProjectError(
      new ApiError(409, "conflict", "conflict: path /Users/me/repos/file already exists and is not a directory"),
      "/Users/me/repos/file",
    );
    expect(notDir.conflictPath).toBeUndefined();
    expect(notDir.message).toContain("файл");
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

    // Preserves commands in backticks, A/B ratios, dunder identifiers, hyphenated words,
    // trailing punctuation on URLs, and skips standalone greeting/command lines.
    expect(
      deriveInitialSessionTitle("Проверь `go test ./internal/workspace/...`"),
    ).toBe("Проверь go test ./internal/workspace/...");
    expect(
      deriveInitialSessionTitle("Добавь `A/B` тест и `__init__.py`"),
    ).toBe("Добавь A/B тест и __init__.py");
    expect(deriveInitialSessionTitle("Hi-res icons look blurry")).toBe(
      "Hi-res icons look blurry",
    );
    expect(
      deriveInitialSessionTitle("Посмотри https://github.com/org/repo/pull/142."),
    ).toBe("Посмотри PR #142");
    expect(
      deriveInitialSessionTitle("Привет!\nПочини гонку в snooze"),
    ).toBe("Почини гонку в snooze");
    expect(
      deriveInitialSessionTitle("/plan\nУпрости парсер диффов"),
    ).toBe("Упрости парсер диффов");
    expect(deriveInitialSessionTitle("`git status` показывает лишние файлы")).toBe(
      "git status показывает лишние файлы",
    );

    // Keeps full single-sentence prompts up to 120 chars intact instead of cutting mid-phrase at 58 chars.
    expect(
      deriveInitialSessionTitle(
        "При добавлении файла у меня залипает подпись добавить материалы.",
      ),
    ).toBe("При добавлении файла у меня залипает подпись добавить материалы");

    // Preserves trailing and mid-prompt ellipses (`...` / `./...`) in 59-120 char prompts.
    expect(
      deriveInitialSessionTitle(
        "Проверь почему падает команда `go test ./internal/workspace/...`",
      ),
    ).toBe("Проверь почему падает команда go test ./internal/workspace/...");
    expect(
      deriveInitialSessionTitle(
        "При добавлении файла у меня залипает подпись добавить материалы...",
      ),
    ).toBe("При добавлении файла у меня залипает подпись добавить материалы...");
    expect(
      deriveInitialSessionTitle(
        "Почини залипающую подсказку... и проверь отображение заголовка на мобильном",
      ),
    ).toBe("Почини залипающую подсказку... и проверь отображение заголовка на мобильном");

    // Truncates very long single-sentence prompts (>120 chars) cleanly at a word boundary.
    const overLong =
      "Почини залипающую подсказку добавить материалы после выбора файла на мобильном браузере и проверь отображение очень длинного заголовка сессии в шапке";
    const derivedLong = deriveInitialSessionTitle(overLong);
    expect(Array.from(derivedLong).length).toBeLessThanOrEqual(120);
    expect(derivedLong.endsWith("…")).toBe(true);
    expect(derivedLong).toContain("мобильном браузере");
  });
});

describe("Stage 5: usage projection and project discovery", () => {
  it("keeps costUsd null when harness omits costUsd and preserves harness-reported costUsd", () => {
    const root = makeStream({ id: "sess-1:root", role: "root", harness: "agy", modelId: "gemini-4-neon" });
    const child = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      title: "Researcher",
      harness: "agy",
      modelId: "gemini-2.5-flash",
    });

    const eventsWithoutCost: StreamEvent[] = [
      makeTurnEvent(1, {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          observed: { harness: "agy", modelId: "gemini-4-neon" },
          scope: "response",
        },
        usage: {
          inputTokens: 100_000,
          outputTokens: 10_000,
          usageScope: "turn",
        },
      }),
      makeTurnEvent(
        2,
        {
          kind: "turn",
          status: "completed",
          usage: { inputTokens: 100_000, outputTokens: 10_000, usageScope: "turn" },
        },
        { streamId: child.id, turnId: "ct-1" },
      ),
    ];

    const noCostProj = projectSessionUsage(eventsWithoutCost, [root, child], root.id, {
      sessionId: "sess-1",
    });
    expect(noCostProj.root?.costUsd).toBeNull();
    expect(noCostProj.root?.costEstimated).toBe(false);
    expect(noCostProj.children[0]?.costUsd).toBeNull();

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
    });
    expect(exactProj.root?.costUsd).toBeCloseTo(0.42, 6);
    expect(exactProj.root?.costEstimated).toBe(false);
  });

  it("defers project discovery while node catalog is loading and upgrades legacy fallback once confirmed", async () => {
    let awaitingCatalog = true;
    let node: NodeInfo = {
      nodeId: "local",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [],
    };
    const listKnownProjects = async () => ({ paths: ["/Users/me/repos/a"] });
    const getProjectCatalog = async () => ({
      homeDir: "/Users/me",
      recent: [{ path: "/Users/me/repos/a", name: "a", kind: "repo" as const, exists: true }],
      discovered: [],
      roots: [{ path: "/Users/me/repos", label: "~/repos" }],
    });
    const listNodeDirectories = async () => ({
      currentPath: "/Users/me",
      currentKind: "dir" as const,
      entries: [],
      truncated: false,
    });
    const api = {
      listKnownProjects,
      getProjectCatalog,
      listNodeDirectories,
    } as unknown as ZavodApi;

    const catalog = new KnownProjectsCatalog(
      api,
      (id) => (id === "local" ? node : undefined),
      () => awaitingCatalog,
    );

    // While awaiting GET /api/nodes, ensureLoaded must NOT cache a premature legacy fallback.
    catalog.ensureLoaded("local");
    await Promise.resolve();
    expect(catalog.get("local").loaded).toBe(false);

    // Once GET /api/nodes confirms supportsProjectDiscovery: true, ensureLoaded fetches full catalog.
    awaitingCatalog = false;
    node = { ...node, supportsProjectDiscovery: true };
    catalog.ensureLoaded("local");
    await Promise.resolve();
    await Promise.resolve();
    expect(catalog.get("local").loaded).toBe(true);
    expect(catalog.get("local").supportsFsBrowse).toBe(true);
    expect(catalog.get("local").roots).toEqual([{ path: "/Users/me/repos", label: "~/repos" }]);
    catalog.destroy();
  });

  it("marks isPartial and costPartial when some completed turns have no usage data", () => {
    const stream = makeStream({ id: "root", harness: "pi" });
    const events: StreamEvent[] = [
      makeTurnEvent(1, { kind: "turn", status: "started" }, { streamId: "root", turnId: "t1" }),
      makeTurnEvent(
        2,
        {
          kind: "turn",
          status: "completed",
          usage: {
            inputTokens: 100_000,
            outputTokens: 10_000,
            costUsd: 0.42,
            usageScope: "turn",
          },
        },
        { streamId: "root", turnId: "t1" },
      ),
      makeTurnEvent(3, { kind: "turn", status: "started" }, { streamId: "root", turnId: "t2" }),
      makeTurnEvent(4, { kind: "turn", status: "completed" }, { streamId: "root", turnId: "t2" }),
    ];
    const proj = projectSessionUsage(events, [stream], stream.id, {
      sessionId: "sess-1",
    });
    expect(proj.root).not.toBeNull();
    expect(proj.root!.isPartial).toBe(true);
    expect(proj.root!.costPartial).toBe(true);
  });
});
