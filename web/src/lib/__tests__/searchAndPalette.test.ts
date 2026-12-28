import { describe, expect, it } from "vitest";
import type { NodeInfo, ProjectRef, SessionSummary, StreamEvent } from "../../gen/client.js";
import type { DiffFile } from "../diffFiles.js";
import {
  buildSearchPaletteResults,
  splitHighlightSegments,
} from "../searchPalette.js";
import {
  clearSearchHighlights,
  highlightLiteralMatchesInElement,
  reconcileActiveSearchMatch,
  searchSessionTurns,
} from "../sessionSearch.js";
import { projectStreamTurns, type XRayTurn } from "../xray.js";

function makeTurn(
  id: string,
  userText: string,
  assistantText: string,
  toolOutput?: string,
): XRayTurn {
  const events: StreamEvent[] = [
    {
      seq: 1,
      sessionId: "sess-1",
      streamId: "root",
      createdAt: "2026-01-01T00:00:00Z",
      payload: { kind: "message", role: "user", text: userText },
    },
    ...(toolOutput
      ? [
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "root",
            createdAt: "2026-01-01T00:00:01Z",
            payload: {
              kind: "tool_call" as const,
              toolCallId: `${id}-tc`,
              name: "bash",
              category: "bash" as const,
              status: "completed" as const,
              summary: "run checks",
              output: toolOutput,
            },
          },
        ]
      : []),
    {
      seq: 3,
      sessionId: "sess-1",
      streamId: "root",
      createdAt: "2026-01-01T00:00:02Z",
      payload: { kind: "message", role: "assistant", text: assistantText },
    },
  ];
  const turn = projectStreamTurns(events, "root")[0]!;
  return { ...turn, id };
}

function makeSummary(overrides: Partial<SessionSummary>): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Session 1",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

describe("searchSessionTurns and DOM literal highlighting", () => {
  it("searches literally (including regex chars & Unicode), separates tool outputs, and preserves match identity across prepended turns", () => {
    const t1 = makeTurn("t1", "Проверь [a+b] тут", "Ответ с [a+b] и ещё [a+b]", "tool output [a+b]");
    const t2 = makeTurn("t2", "Второй ход", "Здесь тоже [a+b]");

    const msgOnly = searchSessionTurns([t1, t2], "[a+b]", { includeTools: false });
    expect(msgOnly).toHaveLength(4);
    expect(msgOnly.every((m) => m.groupId === null)).toBe(true);

    const withTools = searchSessionTurns([t1, t2], "[a+b]", { includeTools: true });
    expect(withTools).toHaveLength(5);
    expect(withTools.some((m) => m.area === "tool_output" && m.groupId !== null)).toBe(true);

    // Pin the 4th match (in t2), then prepend an older turn with another match above.
    const pinned = msgOnly[3]!;
    const t0 = makeTurn("t0", "Старый ход [a+b]", "Текст");
    const afterPrepend = searchSessionTurns([t0, t1, t2], "[a+b]", { includeTools: false });
    const reconciled = reconcileActiveSearchMatch(afterPrepend, pinned.key, 3);
    expect(reconciled.index).toBe(4);
    expect(reconciled.match?.turnId).toBe("t2");
    expect(reconciled.match?.key).toBe(pinned.key);
  });

  it("highlights literal matches safely across inline Markdown tags and cleans up cleanly", () => {
    const el = document.createElement("div");
    el.innerHTML = '<p><strong>hel</strong>lo <a href="https://example.com">hello</a></p>';

    const active = highlightLiteralMatchesInElement(el, "hello", 1);
    expect(active).not.toBeNull();
    expect(active?.textContent).toBe("hello");
    expect(el.querySelector("a")?.getAttribute("href")).toBe("https://example.com");
    expect(el.querySelectorAll("mark[data-zavod-search-mark]").length).toBeGreaterThanOrEqual(2);

    clearSearchHighlights(el);
    expect(el.querySelectorAll("mark").length).toBe(0);
    expect(el.textContent).toBe("hello hello");
  });
});

describe("buildSearchPaletteResults", () => {
  const nodes: NodeInfo[] = [
    { nodeId: "node-mac", name: "Mac", role: "local", state: "online", capabilities: [] },
    { nodeId: "node-vm", name: "VM", role: "node", state: "offline", capabilities: [] },
  ];

  const sessionsByNode: Record<string, SessionSummary[]> = {
    "node-mac": [
      makeSummary({
        id: "sess-active",
        nodeId: "node-mac",
        title: "Refactor inspector",
        firstProjectName: "zavod-next",
        projectCount: 2,
        updatedAt: "2026-01-03T00:00:00Z",
      }),
      makeSummary({
        id: "sess-arch",
        nodeId: "node-mac",
        title: "Archived token cleanup",
        archivedAt: "2026-01-02T00:00:00Z",
        result: { turnId: "t-res", status: "completed", text: "Summary phrase alpha" },
        updatedAt: "2026-01-02T00:00:00Z",
      }),
    ],
    "node-vm": [
      makeSummary({
        id: "sess-vm",
        nodeId: "node-vm",
        title: "Deploy pipeline",
        updatedAt: "2026-01-01T00:00:00Z",
      }),
    ],
  };

  const attachedProjects: ProjectRef[] = [
    {
      name: "zavod-next",
      canonicalPath: "/work/zavod-next",
      kind: "repo",
      bindingId: "b-1",
      addedAt: "2026-01-01T00:00:00Z",
    },
  ];

  const diffFiles: DiffFile[] = [
    {
      projectName: "zavod-next",
      path: "web/src/App.svelte",
      status: "modified",
      staged: false,
      binary: false,
      additions: 4,
      deletions: 1,
      truncated: false,
    },
    {
      // Detached project file must never appear in palette results.
      projectName: "revoked-repo",
      path: "secret/key.txt",
      status: "modified",
      staged: false,
      binary: false,
      additions: 1,
      deletions: 0,
      truncated: false,
    },
  ];

  it("returns recents + settings on empty query and shows honest offline/scope indicators", () => {
    const res = buildSearchPaletteResults({
      query: "",
      nodeFilter: "all",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true, "node-vm": false },
      recentSessionKeys: ["node-vm\u0000sess-vm"],
      activeSession: null,
    });

    expect(res.isEmptyQuery).toBe(true);
    expect(res.offlineNodes.map((n) => n.nodeId)).toEqual(["node-vm"]);
    expect(res.scopeNotice).toContain("Недоступно узлов: 1");
    expect(res.items[0]).toMatchObject({ kind: "session", sessionId: "sess-vm" });
    expect(res.items.some((i) => i.kind === "setting")).toBe(true);
  });

  it("finds automation issues by their label and suppresses stale alerts", () => {
    const search = (query: string, synced = true) => buildSearchPaletteResults({
      query, nodes, nodeFilter: "all", recentSessionKeys: [],
      sessionsByNode: {
        "node-mac": [makeSummary({ nodeId: "node-mac", scheduleAlert: "work_uncertain" })],
        "node-vm": [makeSummary({ nodeId: "node-vm", scheduleAlert: "work_failed" })],
      },
      wsConnected: true, nodeSummarySynced: { "node-mac": synced, "node-vm": true },
    }).items.filter(item => item.kind === "session");
    expect(search("Автоматизации")).toMatchObject([{ nodeId: "node-mac", scheduleAlert: "work_uncertain" }]);
    expect(search("начал ли агент")).toHaveLength(1);
    expect(search("начал ли агент", false)).toHaveLength(0);
  });

  it("uses one session row per address and preserves the first server match alongside local metadata", () => {
    const hit = {
      nodeId: "node-mac",
      sessionId: "sess-active",
      title: "Server title",
      harness: "codex",
      status: "idle" as const,
      archived: false,
      seq: 41,
      role: "assistant",
      snippet: "Dependency graph",
      updatedAt: "2026-01-01T00:00:00Z",
    };
    const result = buildSearchPaletteResults({
      query: "graph",
      nodeFilter: "all",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      serverHits: [hit, { ...hit, seq: 42 }, { ...hit, nodeId: "node-vm", seq: 7 }],
    });

    expect(result.items.filter((item) => item.kind === "session")).toMatchObject([
      {
        nodeId: "node-mac",
        sessionId: "sess-active",
        title: "Refactor inspector",
        offline: false,
        phraseJump: { targetSeq: 41, query: "graph" },
      },
      {
        nodeId: "node-vm",
        sessionId: "sess-active",
        title: "Server title",
        offline: true,
        phraseJump: { targetSeq: 7, query: "graph" },
      },
    ]);
  });

  it.each([
    { query: "graph", area: "assistant", includeTools: false },
    { query: "plot", area: "tool_output", includeTools: true },
  ])("prefers a loaded $area match to a server hint for the same address", ({ query, area, includeTools }) => {
    const rootTurns = [makeTurn("t1", "Input", "Graph complete", "Plot graph")];
    const result = buildSearchPaletteResults({
      query,
      nodeFilter: "node-mac",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      activeSession: {
        nodeId: "node-mac",
        sessionId: "sess-active",
        rootStreamId: "root",
        rootTurns,
        projects: [],
        diffFiles: [],
      },
      serverHits: [{
        nodeId: "node-mac",
        sessionId: "sess-active",
        title: "Server title",
        harness: "codex",
        status: "idle",
        archived: false,
        turnId: "server-turn",
        seq: 23,
        role: "user",
        snippet: query,
        updatedAt: "2026-01-01T00:00:00Z",
      }],
    });

    const local = searchSessionTurns(rootTurns, query, { includeTools })[0]!;
    const rows = result.items.filter((item) => item.kind === "session");
    expect(rows.map((row) => row.phraseJump)).toEqual([
      { query, area, includeTools, matchKey: local.key, snippet: local.snippet },
    ]);
  });

  it("ranks title matches first, offers phraseJump only on verified open turns, excludes detached files, and lists settings below", () => {
    const activeTurns = [makeTurn("t1", "Find needle here", "Summary phrase alpha inside turn")];
    const res = buildSearchPaletteResults({
      query: "Summary phrase alpha",
      nodeFilter: "all",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true, "node-vm": true },
      recentSessionKeys: [],
      activeSession: {
        nodeId: "node-mac",
        sessionId: "sess-active",
        rootStreamId: "root",
        rootTurns: activeTurns,
        projects: attachedProjects,
        diffFiles,
      },
    });

    const activeHit = res.items.find(
      (i) => i.kind === "session" && i.sessionId === "sess-active",
    );
    expect(activeHit).toMatchObject({
      kind: "session",
      phraseJump: {
        query: "Summary phrase alpha",
        area: "assistant",
        includeTools: false,
        snippet: expect.stringContaining("Summary phrase alpha"),
      },
    });

    // Archived summary hit from result.text alone must NOT claim a verifiable phraseJump.
    const archHit = res.items.find(
      (i) => i.kind === "session" && i.sessionId === "sess-arch",
    );
    expect(archHit?.kind === "session" && archHit.archived).toBe(true);
    expect(archHit?.kind === "session" && archHit.phraseJump).toBeNull();

    // Attached file is searchable; detached/revoked project file is excluded.
    const fileSearch = buildSearchPaletteResults({
      query: "App.svelte",
      nodeFilter: "all",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      activeSession: {
        nodeId: "node-mac",
        sessionId: "sess-active",
        rootStreamId: "root",
        rootTurns: activeTurns,
        projects: attachedProjects,
        diffFiles,
      },
    });
    expect(fileSearch.items.some((i) => i.kind === "file" && i.relativePath === "web/src/App.svelte")).toBe(true);

    const revokedSearch = buildSearchPaletteResults({
      query: "secret/key.txt",
      nodeFilter: "all",
      nodes,
      sessionsByNode,
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      activeSession: {
        nodeId: "node-mac",
        sessionId: "sess-active",
        rootStreamId: "root",
        rootTurns: activeTurns,
        projects: attachedProjects,
        diffFiles,
      },
    });
    expect(revokedSearch.items.filter((i) => i.kind === "file")).toHaveLength(0);

    // Per-node connection setting entries and executor/activity metadata are surfaced cleanly.
    const nodeSettingSearch = buildSearchPaletteResults({
      query: "Подключение",
      nodeFilter: "all",
      nodes,
      sessionsByNode: {
        "node-mac": [
          makeSummary({
            id: "sess-run",
            nodeId: "node-mac",
            title: "Running task",
            harness: "agy",
            status: "running",
            runningSubagentCount: 2,
          }),
        ],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true, "node-vm": false },
      recentSessionKeys: [],
      activeSession: null,
    });
    expect(
      nodeSettingSearch.items.some(
        (i) => i.kind === "setting" && i.fieldId === "node:node-mac" && i.label === "Подключение · Mac",
      ),
    ).toBe(true);
    expect(
      nodeSettingSearch.items.some(
        (i) => i.kind === "setting" && i.fieldId === "node:node-vm" && i.label === "Подключение · VM",
      ),
    ).toBe(true);

    const runningSearch = buildSearchPaletteResults({
      query: "Running",
      nodeFilter: "all",
      nodes,
      sessionsByNode: {
        "node-mac": [
          makeSummary({
            id: "sess-run",
            nodeId: "node-mac",
            title: "Running task",
            harness: "agy",
            status: "running",
            runningSubagentCount: 2,
          }),
        ],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-mac": true },
      recentSessionKeys: [],
      activeSession: null,
    });
    const runItem = runningSearch.items.find((i) => i.kind === "session");
    expect(runItem?.kind === "session" && runItem.harness).toBe("agy");
    expect(runItem?.kind === "session" && runItem.activityBars.kind).toBe("active");
    if (runItem?.kind === "session" && runItem.activityBars.kind === "active") {
      expect(runItem.activityBars.count).toBe(2);
    }
  });

  it("splits literal case-insensitive highlight segments safely including Unicode and regex characters", () => {
    expect(splitHighlightSegments("Доставка во время работы", "ВО В")).toEqual([
      { text: "Доставка ", match: false },
      { text: "во в", match: true },
      { text: "ремя работы", match: false },
    ]);
    expect(splitHighlightSegments("Check [a+b] and [A+B]", "[a+b]")).toEqual([
      { text: "Check ", match: false },
      { text: "[a+b]", match: true },
      { text: " and ", match: false },
      { text: "[A+B]", match: true },
    ]);
    expect(splitHighlightSegments("No query", "   ")).toEqual([
      { text: "No query", match: false },
    ]);
  });

  it("distinguishes the actual localNodeId when multiple peers report role='local'", () => {
    const peerNodes: NodeInfo[] = [
      {
        nodeId: "mac-local",
        name: "sc-mac",
        role: "local",
        state: "online",
        capabilities: [],
      },
      {
        nodeId: "linux-peer",
        name: "agent-dev",
        role: "local",
        state: "online",
        capabilities: [],
      },
    ];
    const res = buildSearchPaletteResults({
      query: "",
      nodeFilter: "all",
      nodes: peerNodes,
      localNodeId: "mac-local",
      sessionsByNode: {
        "mac-local": [makeSummary({ id: "s1", nodeId: "mac-local", title: "Local work" })],
        "linux-peer": [makeSummary({ id: "s2", nodeId: "linux-peer", title: "Remote work" })],
      },
      wsConnected: true,
      nodeSummarySynced: { "mac-local": true, "linux-peer": true },
      recentSessionKeys: [],
      activeSession: null,
    });
    const localSession = res.items.find((i) => i.kind === "session" && i.sessionId === "s1");
    const remoteSession = res.items.find((i) => i.kind === "session" && i.sessionId === "s2");
    expect(localSession?.kind === "session" && localSession.isLocalNode).toBe(true);
    expect(localSession?.kind === "session" && localSession.nodeIcon).toBe("laptop");
    expect(remoteSession?.kind === "session" && remoteSession.isLocalNode).toBe(false);
    expect(remoteSession?.kind === "session" && remoteSession.nodeIcon).toBe("server");

    const nodeQuery = buildSearchPaletteResults({
      query: "Подключение",
      nodeFilter: "all",
      nodes: peerNodes,
      localNodeId: "mac-local",
      sessionsByNode: {},
      wsConnected: true,
      nodeSummarySynced: { "mac-local": true, "linux-peer": true },
      recentSessionKeys: [],
      activeSession: null,
    });
    const localSetting = nodeQuery.items.find(
      (i) => i.kind === "setting" && i.fieldId === "node:mac-local",
    );
    const remoteSetting = nodeQuery.items.find(
      (i) => i.kind === "setting" && i.fieldId === "node:linux-peer",
    );
    expect(localSetting?.kind === "setting" && localSetting.icon).toBe("laptop");
    expect(remoteSetting?.kind === "setting" && remoteSetting.icon).toBe("server");
  });

  it("threads normalized nodeColor and offline state onto session and node-setting palette items", () => {
    const coloredNodes: NodeInfo[] = [
      {
        nodeId: "node-online",
        name: "cyan-box",
        role: "local",
        state: "online",
        icon: "rocket",
        color: "cyan",
        capabilities: [],
      },
      {
        nodeId: "node-offline",
        name: "violet-box",
        role: "node",
        state: "offline",
        icon: "cpu",
        color: "violet",
        capabilities: [],
      },
    ];
    const recentRes = buildSearchPaletteResults({
      query: "",
      nodeFilter: "all",
      nodes: coloredNodes,
      localNodeId: "node-online",
      sessionsByNode: {
        "node-online": [makeSummary({ id: "s-on", nodeId: "node-online", title: "Alpha" })],
        "node-offline": [makeSummary({ id: "s-off", nodeId: "node-offline", title: "Beta" })],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-online": true, "node-offline": false },
      recentSessionKeys: [],
      activeSession: null,
    });
    const onSess = recentRes.items.find((i) => i.kind === "session" && i.sessionId === "s-on");
    const offSess = recentRes.items.find((i) => i.kind === "session" && i.sessionId === "s-off");
    expect(onSess).toMatchObject({ kind: "session", nodeColor: "cyan", offline: false });
    expect(offSess).toMatchObject({ kind: "session", nodeColor: "violet", offline: true });

    const searchRes = buildSearchPaletteResults({
      query: "gamma",
      nodeFilter: "all",
      nodes: coloredNodes,
      localNodeId: "node-online",
      sessionsByNode: {
        "node-online": [makeSummary({ id: "s-on", nodeId: "node-online", title: "Gamma local" })],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-online": true },
      recentSessionKeys: [],
      serverHits: [
        {
          nodeId: "node-offline",
          sessionId: "s-fts",
          title: "Gamma server",
          harness: "codex",
          status: "idle",
          archived: false,
          seq: 1,
          role: "title",
          snippet: "Gamma server",
          updatedAt: "2026-01-01T00:00:00Z",
        },
      ],
    });
    expect(
      searchRes.items.find((i) => i.kind === "session" && i.sessionId === "s-on"),
    ).toMatchObject({ nodeColor: "cyan" });
    expect(
      searchRes.items.find((i) => i.kind === "session" && i.sessionId === "s-fts"),
    ).toMatchObject({ nodeColor: "violet", offline: true });

    const settingRes = buildSearchPaletteResults({
      query: "Подключение",
      nodeFilter: "all",
      nodes: coloredNodes,
      localNodeId: "node-online",
      sessionsByNode: {},
      wsConnected: true,
      nodeSummarySynced: { "node-online": true },
      recentSessionKeys: [],
      activeSession: null,
    });
    expect(
      settingRes.items.find((i) => i.kind === "setting" && i.fieldId === "node:node-online"),
    ).toMatchObject({ nodeColor: "cyan", nodeOffline: false });
    expect(
      settingRes.items.find((i) => i.kind === "setting" && i.fieldId === "node:node-offline"),
    ).toMatchObject({ nodeColor: "violet", nodeOffline: true });
  });
});
