import { describe, expect, it } from "vitest";
import type { NodeInfo, Session, SessionSummary, Stream } from "../../gen/client.js";
import {
  getArchiveBlockReason,
  getArchiveWarningInfo,
  isLegacyPinnedInMain,
  validateGuardedArchiveResponse,
} from "../archivePolicy.js";
import { getExecutorIconUrl } from "../executors.js";
import {
  classifySessionTone,
  computeActivityBars,
  computeSidebarSignals,
  describeSessionState,
  formatProjectSummary,
  formatSyncAge,
  formatTooltipProjects,
  groupArchiveByDay,
  sessionAddressKey,
} from "../sessionList.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Task title",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 5, requiresConfirmation: false },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Task title",
    harness: "codex",
    workspaceDir: "/tmp/sess-1",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "s-root",
    sessionId: "sess-1",
    role: "root",
    title: "Main",
    harness: "codex",
    status: "running",
    startedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

describe("sessionList domain rules", () => {
  it("never infers blue result from idle alone and enforces state priority", () => {
    expect(classifySessionTone(makeSummary({ status: "idle" }))).toBe("calm");

    const withResult = makeSummary({
      status: "idle",
      result: { turnId: "t-1", status: "completed", text: "Done" },
    });
    expect(classifySessionTone(withResult)).toBe("result");

    expect(classifySessionTone({ ...withResult, status: "running" })).toBe("running");

    expect(
      classifySessionTone({
        ...withResult,
        status: "idle",
        result: { turnId: "t-2", status: "failed", text: "Crash" },
      }),
    ).toBe("error");
    expect(classifySessionTone({ ...withResult, status: "error" })).toBe("error");

    expect(
      classifySessionTone({
        ...withResult,
        status: "running",
        pendingDialogsCount: 1,
      }),
    ).toBe("attention");
    expect(classifySessionTone({ ...withResult, status: "waiting_input" })).toBe(
      "attention",
    );
  });

  it("distinguishes omitted projectCount on legacy nodes from confirmed 0", () => {
    expect(
      formatProjectSummary(
        makeSummary({ projectCount: undefined, firstProjectName: undefined }),
      ),
    ).toEqual({ text: null, known: false });

    expect(formatProjectSummary(makeSummary({ projectCount: 0 }))).toEqual({
      text: "Без проекта",
      known: true,
    });

    expect(
      formatProjectSummary(
        makeSummary({ projectCount: 1, firstProjectName: "zavod" }),
      ),
    ).toEqual({ text: "zavod", known: true });

    expect(
      formatProjectSummary(
        makeSummary({ projectCount: 4, firstProjectName: "zavod" }),
      ),
    ).toEqual({ text: "zavod +3", known: true });
  });

  it("derives root activity only from session status, ignores default running root stream on idle, and suppresses live activity when stale", () => {
    const defaultRootStream = [makeStream({ role: "root", status: "running" })];

    // Idle session with default root Stream.status="running" MUST NOT report activity
    expect(
      computeActivityBars(makeSummary({ status: "idle" }), defaultRootStream, false),
    ).toEqual({ kind: "none" });

    // Idle session with result + default root running stream keeps result tone and no activity
    const idleWithResult = makeSummary({
      status: "idle",
      result: { turnId: "t-1", status: "completed", text: "Summary" },
    });
    expect(classifySessionTone(idleWithResult)).toBe("result");
    expect(computeActivityBars(idleWithResult, defaultRootStream, false)).toEqual({
      kind: "none",
    });

    // Running session in background: proven main turn only, child count unknown
    const running = makeSummary({ status: "running" });
    const bg = computeActivityBars(running, null, false);
    expect(bg.kind).toBe("active");
    if (bg.kind === "active") {
      expect(bg.count).toBe(1);
      expect(bg.knownTotal).toBe(false);
      expect(bg.animated).toBe(true);
      expect(bg.label).toContain("недоступны в фоне");
    }

    // Disconnected / stale node MUST NOT claim current live activity
    expect(computeActivityBars(running, null, true)).toEqual({ kind: "none" });
    expect(
      computeActivityBars(
        running,
        [...defaultRootStream, makeStream({ id: "s-c1", role: "subagent", status: "running" })],
        true,
      ),
    ).toEqual({ kind: "none" });
    expect(describeSessionState(running, true)).toContain("Последнее состояние");

    // Open running session with loaded streams: exact proven count of root + running children
    const streams: Stream[] = [
      makeStream({ id: "s-root", role: "root", status: "running" }),
      makeStream({ id: "s-c1", role: "subagent", status: "running" }),
      makeStream({ id: "s-c2", role: "subagent", status: "completed" }),
    ];
    const open = computeActivityBars(running, streams, false);
    expect(open.kind).toBe("active");
    if (open.kind === "active") {
      expect(open.count).toBe(2);
      expect(open.knownTotal).toBe(true);
    }

    // Error produces static red bar
    const errored = computeActivityBars(
      makeSummary({ status: "error" }),
      null,
      false,
    );
    expect(errored.kind).toBe("error");
  });

  it("relies on archive.blockedBy for modern nodes, handles legacy pinning, and validates guarded response including session ID", () => {
    const online = { nodeOnline: true, wsConnected: true };

    expect(
      getArchiveBlockReason(
        makeSummary({
          archive: { revision: 3, requiresConfirmation: false, blockedBy: "running" },
        }),
        online,
      )?.code,
    ).toBe("running");

    expect(
      getArchiveBlockReason(
        makeSummary({
          archive: { revision: 3, requiresConfirmation: false, blockedBy: "queue" },
        }),
        online,
      )?.code,
    ).toBe("queue");

    // Modern node without blockedBy is not second-guessed from raw fields
    expect(
      getArchiveBlockReason(
        makeSummary({
          status: "running",
          archive: { revision: 3, requiresConfirmation: false },
        }),
        online,
      ),
    ).toBeNull();

    expect(
      getArchiveBlockReason(makeSummary({ archive: undefined }), online)?.code,
    ).toBe("legacy");

    // Restoring is not blocked by archive.blockedBy
    expect(
      getArchiveBlockReason(
        makeSummary({
          archivedAt: "2026-12-06T00:00:00Z",
          archive: { revision: 4, requiresConfirmation: false, blockedBy: "queue" },
        }),
        online,
      ),
    ).toBeNull();

    // Confirmation warning reflects paused queue and uncertainty honestly
    const warnPaused = getArchiveWarningInfo(
      makeSummary({
        queuePaused: true,
        queuedCount: 2,
        hasUncertain: true,
        archive: { revision: 6, requiresConfirmation: true },
      }),
    );
    expect(warnPaused.requiresConfirmation).toBe(true);
    expect(warnPaused.message).toContain("паузе");
    expect(warnPaused.message).toContain("неопределён");

    // Legacy archived active/waiting session stays pinned in main list
    expect(
      isLegacyPinnedInMain(
        makeSummary({
          archive: undefined,
          archivedAt: "2026-12-06T00:00:00Z",
          status: "waiting_input",
        }),
      ),
    ).toBe(true);
    expect(
      isLegacyPinnedInMain(
        makeSummary({
          archive: undefined,
          archivedAt: "2026-12-06T00:00:00Z",
          status: "idle",
        }),
      ),
    ).toBe(false);

    // Guarded response validation checks session ID, archiveRevision, and archivedAt
    expect(
      validateGuardedArchiveResponse(
        makeSession({
          id: "wrong-session",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 7,
        }),
        "hide",
        "sess-1",
      ).ok,
    ).toBe(false);
    expect(
      validateGuardedArchiveResponse(
        makeSession({ archivedAt: "2026-12-06T01:00:00Z" }),
        "hide",
        "sess-1",
      ).ok,
    ).toBe(false);
    expect(
      validateGuardedArchiveResponse(
        makeSession({ archiveRevision: 7 }),
        "hide",
        "sess-1",
      ).ok,
    ).toBe(false);
    expect(
      validateGuardedArchiveResponse(
        makeSession({ archivedAt: "2026-12-06T01:00:00Z", archiveRevision: 7 }),
        "hide",
        "sess-1",
      ),
    ).toEqual({ ok: true, archiveRevision: 7 });
    expect(
      validateGuardedArchiveResponse(
        makeSession({ archiveRevision: 8 }),
        "restore",
        "sess-1",
      ),
    ).toEqual({ ok: true, archiveRevision: 8 });
  });

  it("groups archive newest-first by local day, separates same-named sessions across nodes, and computes signals", () => {
    const now = new Date("2026-12-06T12:00:00");
    const items: SessionSummary[] = [
      makeSummary({
        id: "dup",
        nodeId: "node-a",
        title: "Same title",
        archivedAt: "2026-12-05T10:00:00",
      }),
      makeSummary({
        id: "dup",
        nodeId: "node-b",
        title: "Same title",
        archivedAt: "2026-12-06T09:00:00",
      }),
    ];

    expect(sessionAddressKey("node-a", "dup")).not.toBe(
      sessionAddressKey("node-b", "dup"),
    );

    const groups = groupArchiveByDay(items, now);
    expect(groups.map((g) => g.label)).toEqual(["Сегодня", "Вчера"]);
    expect(groups[0].items[0].nodeId).toBe("node-b");
    expect(groups[1].items[0].nodeId).toBe("node-a");

    const nodes: NodeInfo[] = [
      { nodeId: "node-a", name: "mac", role: "local", state: "online", capabilities: [] },
      { nodeId: "node-b", name: "vm", role: "node", state: "offline", capabilities: [] },
    ];
    const signals = computeSidebarSignals(
      nodes,
      {
        "node-a": [
          makeSummary({ id: "s1", nodeId: "node-a", pendingDialogsCount: 1 }),
          makeSummary({
            id: "s2",
            nodeId: "node-a",
            result: { turnId: "t1", status: "completed", text: "ok" },
          }),
        ],
        "node-b": [makeSummary({ id: "s3", nodeId: "node-b", status: "running" })],
      },
      "connected",
    );
    expect(signals.waiting).toBe(1);
    expect(signals.result).toBe(1);
    expect(signals.running).toBe(1);
    expect(signals.offlineNodeCount).toBe(1);
    expect(signals.wsDisconnected).toBe(false);
  });

  it("resolves static local executor icon URLs with null fallback and formats tooltip projects and honest sync age", () => {
    for (const harness of ["codex", "agy", "pi", "claude", " Codex "]) {
      const url = getExecutorIconUrl(harness);
      expect(typeof url).toBe("string");
      expect(url!.length).toBeGreaterThan(0);
    }
    expect(getExecutorIconUrl("custom-runner")).toBeNull();

    // Open-session tooltip uses all confirmed project names; background falls back to summary
    const multiSummary = makeSummary({ projectCount: 3, firstProjectName: "zavod" });
    expect(
      formatTooltipProjects(multiSummary, [
        { name: "zavod", canonicalPath: "/srv/zavod", kind: "repo", addedAt: "2026-12-06T00:00:00Z" },
        { name: "editor-demo", canonicalPath: "/srv/editor-demo", kind: "repo", addedAt: "2026-12-06T00:00:00Z" },
        { name: "docs", canonicalPath: "/srv/docs", kind: "dir", addedAt: "2026-12-06T00:00:00Z" },
      ]),
    ).toEqual({
      label: "Проекты",
      text: "zavod, editor-demo, docs",
      known: true,
      fromOpenSession: true,
    });
    expect(formatTooltipProjects(multiSummary, [])).toEqual({
      label: "Проект",
      text: "Без проекта",
      known: true,
      fromOpenSession: true,
    });
    expect(formatTooltipProjects(multiSummary, null)).toEqual({
      label: "Проекты",
      text: "zavod +2",
      known: true,
      fromOpenSession: false,
    });

    // Honest sync age never invents a timestamp when undefined
    const now = Date.UTC(2026, 11, 6, 12, 0, 0);
    expect(formatSyncAge(undefined, now)).toBeNull();
    expect(formatSyncAge(now - 5_000, now)).toBe("только что");
    expect(formatSyncAge(now - 45_000, now)).toBe("меньше минуты назад");
    expect(formatSyncAge(now - 7 * 60_000, now)).toBe("7 мин назад");
    expect(formatSyncAge(now - 3 * 3_600_000, now)).toBe("3 ч назад");
    expect(formatSyncAge(now - 48 * 3_600_000, now)).toBe("2 дн назад");
  });
});
