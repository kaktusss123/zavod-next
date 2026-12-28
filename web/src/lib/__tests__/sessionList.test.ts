import { describe, expect, it, vi } from "vitest";
import type { NodeInfo, Session, SessionSummary, Stream } from "../../gen/client.js";
import { validateGuardedArchiveResponse } from "../archiveDecision.js";
import { groupArchiveByDay } from "../archiveList.js";
import {
  getArchiveBlockReason,
  getArchiveWarningInfo,
  isLegacyPinnedInMain,
} from "../archivePolicy.js";
import { getExecutorIconUrl } from "../executors.js";
import {
  classifySessionTone,
  computeActivityBars,
  computeSidebarSignals,
  describeSessionState,
  formatCompactAge,
  formatCompletedAgeLabel,
  formatProjectSummary,
  formatRunningAgeLabel,
  formatSyncAge,
  formatTooltipProjects,
  formatWaitingAgeLabel,
  getNodeSummaryFreshness,
  getSessionStatusChangedAt,
  matchesSessionFilter,
  sanitizeSessionPreview,
  sessionAddressKey,
  stripMarkdownLinks,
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
  it("counts visible schedule alerts separately from manual results and drops stale signals", () => {
    const node: NodeInfo = { nodeId: "node-a", name: "mac", role: "local", state: "online", capabilities: [] };
    const rows = { "node-a": [makeSummary({ scheduleSeq: 7, scheduleAlert: "missing" })] };
    const signals = (synced: boolean, snoozed = false) => computeSidebarSignals(
      [node], rows, "connected", { "node-a": synced }, () => snoozed,
    );
    expect(signals(true)).toMatchObject({ schedules: rows["node-a"], result: 0, error: 0 });
    expect(signals(false).schedules).toBeUndefined();
    expect(signals(true, true).schedules).toEqual(rows["node-a"]);
    for (const scheduleAlert of ["work_running", "work_failed", "work_uncertain", "work_interrupted"]) {
      rows["node-a"] = [makeSummary({ scheduleSeq: 8, scheduleAlert })];
      expect(signals(true)).toMatchObject({
        schedules: rows["node-a"], scheduleFailure: scheduleAlert === "work_failed",
        error: 0, uncertain: 0,
      });
      expect(Boolean(signals(true).scheduleIssue)).toBe(scheduleAlert !== "work_running");
    }
  });

  it("keeps blocked automatic runs visible after dismissal, only while the owner is fresh", () => {
    const node: NodeInfo = { nodeId: "node-a", name: "mac", role: "local", state: "online", capabilities: [] };
    const schedule = { kind: "timer", automatic: 1, count: 1, waiting: true };
    const blocked = [
      makeSummary({ id: "paused", schedule, queuePaused: true }),
      makeSummary({ id: "unknown", schedule, hasUncertain: true }),
      makeSummary({ id: "failed", schedule, status: "error" }),
      makeSummary({ id: "interrupted", schedule, status: "interrupted" }),
    ];
    const rows = { "node-a": [...blocked,
      makeSummary({ id: "free", schedule }),
      makeSummary({ id: "notify-only", schedule: { ...schedule, automatic: 0 }, queuePaused: true }),
      makeSummary({ id: "busy", schedule, status: "running" }),
    ] };
    const signals = (synced: boolean) => computeSidebarSignals([node], rows, "connected", { "node-a": synced });
    expect(signals(true)).toMatchObject({ schedules: blocked, scheduleFailure: true });
    expect(signals(false).schedules).toBeUndefined();
    expect(computeSidebarSignals([{ ...node, state: "offline" }], rows, "connected", { "node-a": true }).schedules).toBeUndefined();
  });

  it("never infers blue result from idle alone and enforces state priority", () => {
    expect(classifySessionTone(makeSummary({ status: "idle" }))).toBe("calm");

    const withResult = makeSummary({
      status: "idle",
      result: { turnId: "t-1", status: "completed", text: "Done" },
    });
    expect(classifySessionTone(withResult)).toBe("result");

    expect(classifySessionTone({ ...withResult, status: "running" })).toBe("running");

    // Idle parent with an active subagent stays running (not blue result),
    // while parent execution error and pending dialog still outrank running.
    expect(
      classifySessionTone({ ...withResult, status: "idle", runningSubagentCount: 1 }),
    ).toBe("running");
    expect(
      classifySessionTone({ ...withResult, status: "error", runningSubagentCount: 1 }),
    ).toBe("error");
    expect(
      classifySessionTone({
        ...withResult,
        status: "idle",
        runningSubagentCount: 1,
        pendingDialogsCount: 1,
      }),
    ).toBe("attention");
    expect(
      matchesSessionFilter(
        { ...withResult, status: "idle", runningSubagentCount: 1 },
        "Mac",
        "",
        "running",
      ),
    ).toBe(true);
    expect(
      matchesSessionFilter(
        { ...withResult, status: "stopping", runningSubagentCount: 1 },
        "Mac",
        "",
        "running",
      ),
    ).toBe(false);
    expect(
      matchesSessionFilter(
        {
          ...withResult,
          status: "idle",
          runningSubagentCount: 1,
          pendingDialogsCount: 1,
        },
        "Mac",
        "",
        "waiting_input",
      ),
    ).toBe(true);
    expect(
      matchesSessionFilter(
        {
          ...withResult,
          status: "idle",
          runningSubagentCount: 1,
          pendingDialogsCount: 1,
        },
        "Mac",
        "",
        "running",
      ),
    ).toBe(false);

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

    // Running session in background without known running subagents renders no chips
    // (main agent running state is shown on the executor icon, not as a separate chip)
    const running = makeSummary({ status: "running" });
    expect(computeActivityBars(running, null, false)).toEqual({ kind: "none" });
    expect(
      computeActivityBars(makeSummary({ status: "running", runningSubagentCount: 0 }), null, false),
    ).toEqual({ kind: "none" });

    // Running session in background with active subagents renders subagents only
    const runningBgWithChildren = computeActivityBars(
      makeSummary({ status: "running", runningSubagentCount: 2 }),
      null,
      false,
    );
    expect(runningBgWithChildren.kind).toBe("active");
    if (runningBgWithChildren.kind === "active") {
      expect(runningBgWithChildren.count).toBe(2);
      expect(runningBgWithChildren.total).toBe(2);
      expect(runningBgWithChildren.runningSubagents).toBe(2);
      expect(runningBgWithChildren.knownTotal).toBe(true);
      expect(runningBgWithChildren.animated).toBe(true);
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
    expect(describeSessionState(running, "offline")).toContain("Последнее состояние");
    expect(describeSessionState(running, "awaiting_sync")).toContain("Ожидание сверки");
    expect(describeSessionState(running, "awaiting_sync")).toContain("Последнее состояние");
    expect(describeSessionState(running, "awaiting_sync")).not.toContain("Нет связи");

    // Open running session with loaded streams: counts running subagents only (never the root stream)
    const streams: Stream[] = [
      makeStream({ id: "s-root", role: "root", status: "running" }),
      makeStream({ id: "s-c1", role: "subagent", status: "running" }),
      makeStream({ id: "s-c2", role: "subagent", status: "completed" }),
    ];
    const open = computeActivityBars(running, streams, false);
    expect(open.kind).toBe("active");
    if (open.kind === "active") {
      expect(open.count).toBe(1);
      expect(open.total).toBe(1);
      expect(open.runningSubagents).toBe(1);
      expect(open.knownTotal).toBe(true);
    }
    expect(computeActivityBars(running, defaultRootStream, false)).toEqual({ kind: "none" });

    // Error produces static red bar only when fresh
    const errored = computeActivityBars(
      makeSummary({ status: "error" }),
      null,
      false,
    );
    expect(errored.kind).toBe("error");
    expect(computeActivityBars(makeSummary({ status: "error" }), null, true)).toEqual({
      kind: "none",
    });
  });

  it("relies on archive.blockedBy for modern nodes, handles legacy pinning, and validates guarded response including session ID", () => {
    const online = { nodeOnline: true, wsConnected: true, summarySynced: true };

    expect(
      getArchiveBlockReason(makeSummary(), {
        nodeOnline: true,
        wsConnected: true,
        summarySynced: false,
      })?.code,
    ).toBe("reconciling");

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

    // Legacy archived active/waiting or non-paused-queue idle session stays pinned in main list
    expect(
      isLegacyPinnedInMain(
        makeSummary({
          archive: undefined,
          archivedAt: "2026-12-06T00:00:00Z",
          status: "waiting_input",
        }),
      ),
    ).toBe(true);
    const legacyQueuedIdle = makeSummary({
      archive: undefined,
      archivedAt: "2026-12-06T00:00:00Z",
      status: "idle",
      queuedCount: 3,
      queuePaused: false,
    });
    expect(isLegacyPinnedInMain(legacyQueuedIdle)).toBe(true);
    expect(describeSessionState(legacyQueuedIdle, "fresh")).toContain("В очереди (3)");
    expect(describeSessionState(legacyQueuedIdle, "fresh")).not.toContain("исполним");
    expect(
      isLegacyPinnedInMain(
        makeSummary({
          archive: undefined,
          archivedAt: "2026-12-06T00:00:00Z",
          status: "idle",
          queuedCount: 3,
          queuePaused: true,
        }),
      ),
    ).toBe(false);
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

  it("reuses archive date formats only within one grouping across a year boundary", () => {
    const now = new Date(2026, 0, 5, 12);
    const dates = [3, 2, 0, -1].map((day) => new Date(2026, 0, day, 12));
    const items = dates.map((date) => makeSummary({ archivedAt: date.toISOString() }));
    const expected = dates.map((date) => date.toLocaleDateString("ru-RU", {
      day: "numeric",
      month: "short",
      year: date.getFullYear() === 2026 ? undefined : "numeric",
    }));
    const formats = vi.spyOn(Intl, "DateTimeFormat");
    try {
      expect(groupArchiveByDay(items, now).map((g) => g.label)).toEqual(expected);
      expect(formats).toHaveBeenCalledTimes(2);
      expect(groupArchiveByDay(items, now).map((g) => g.label)).toEqual(expected);
      expect(formats).toHaveBeenCalledTimes(4);
    } finally {
      formats.mockRestore();
    }
  });

  it("falls back to local day keys without Intl and keeps invalid archive dates separate", () => {
    const formats = vi.spyOn(Intl, "DateTimeFormat").mockImplementation(() => {
      throw new RangeError("Locale unavailable");
    });
    try {
      const groups = groupArchiveByDay([
        makeSummary({ id: "a", archivedAt: "2025-12-31T12:00:00" }),
        makeSummary({ id: "b", archivedAt: "2025-12-30T12:00:00" }),
        makeSummary({ id: "c", archivedAt: "invalid" }),
      ], new Date(2026, 0, 1, 12));
      expect(groups.map((g) => g.label)).toEqual(["Вчера", "2025-12-30", "Без даты"]);
    } finally {
      formats.mockRestore();
    }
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

    const sessionsByNode: Record<string, SessionSummary[]> = {
      "node-a": [
        makeSummary({ id: "s1", nodeId: "node-a", status: "running" }),
        makeSummary({ id: "s2", nodeId: "node-a", status: "stopping" }),
        makeSummary({ id: "s3", nodeId: "node-a", status: "error", hasUncertain: true }),
        makeSummary({
          id: "s4",
          nodeId: "node-a",
          archivedAt: "2026-12-06T01:00:00Z",
        }),
      ],
      "node-b": [
        makeSummary({
          id: "s5",
          nodeId: "node-b",
          status: "waiting_input",
          pendingDialogsCount: 1,
        }),
        makeSummary({
          id: "s6",
          nodeId: "node-b",
          result: { turnId: "t1", status: "completed", text: "ok" },
        }),
        makeSummary({ id: "s7", nodeId: "node-b", status: "running", hasUncertain: true }),
        makeSummary({
          id: "s8",
          nodeId: "node-b",
          archivedAt: "2026-12-06T02:00:00Z",
        }),
      ],
    };
    const bothOnline: NodeInfo[] = [
      { nodeId: "node-a", name: "mac", role: "local", state: "online", capabilities: [] },
      { nodeId: "node-b", name: "vm", role: "node", state: "online", capabilities: [] },
    ];
    const vmOffline: NodeInfo[] = [
      bothOnline[0],
      { ...bothOnline[1], state: "offline" },
    ];

    const bothSynced = { "node-a": true, "node-b": true };

    expect(
      getNodeSummaryFreshness({ wsConnected: true, nodeOnline: true, summarySynced: true }),
    ).toBe("fresh");
    expect(
      getNodeSummaryFreshness({ wsConnected: true, nodeOnline: true, summarySynced: false }),
    ).toBe("awaiting_sync");
    expect(
      getNodeSummaryFreshness({ wsConnected: true, nodeOnline: false, summarySynced: true }),
    ).toBe("offline");
    expect(
      getNodeSummaryFreshness({ wsConnected: false, nodeOnline: true, summarySynced: true }),
    ).toBe("offline");

    // Both nodes online + synced + WS connected: aggregates live signals from both nodes
    const onlineSignals = computeSidebarSignals(
      bothOnline,
      sessionsByNode,
      "connected",
      bothSynced,
    );
    expect(onlineSignals.waiting).toBe(1);
    expect(onlineSignals.error).toBe(1);
    expect(onlineSignals.result).toBe(1);
    expect(onlineSignals.running).toBe(3);
    expect(onlineSignals.uncertain).toBe(2);
    expect(onlineSignals.active).toBe(6);
    expect(onlineSignals.archived).toBe(2);
    expect(onlineSignals.offlineNodeCount).toBe(0);
    expect(onlineSignals.awaitingSyncNodeCount).toBe(0);
    expect(onlineSignals.wsDisconnected).toBe(false);

    // VM online but awaiting snapshot: excludes VM's stale signals without counting it offline
    const awaitingVmSignals = computeSidebarSignals(
      bothOnline,
      sessionsByNode,
      "connected",
      { "node-a": true, "node-b": false },
    );
    expect(awaitingVmSignals.waiting).toBe(0);
    expect(awaitingVmSignals.error).toBe(1);
    expect(awaitingVmSignals.result).toBe(0);
    expect(awaitingVmSignals.running).toBe(2);
    expect(awaitingVmSignals.uncertain).toBe(1);
    expect(awaitingVmSignals.active).toBe(6);
    expect(awaitingVmSignals.archived).toBe(2);
    expect(awaitingVmSignals.offlineNodeCount).toBe(0);
    expect(awaitingVmSignals.awaitingSyncNodeCount).toBe(1);
    expect(awaitingVmSignals.wsDisconnected).toBe(false);
    expect(awaitingVmSignals.byNode["node-b"]).toEqual({
      waiting: 0,
      running: 0,
      result: 0,
      error: 0,
      uncertain: 0,
      active: 3,
      archived: 1,
    });

    // VM offline + WS connected: excludes offline node's colored signals, preserves list/archive sizes
    const offlineSignals = computeSidebarSignals(
      vmOffline,
      sessionsByNode,
      "connected",
      { "node-a": true, "node-b": false },
    );
    expect(offlineSignals.waiting).toBe(0);
    expect(offlineSignals.error).toBe(1);
    expect(offlineSignals.result).toBe(0);
    expect(offlineSignals.running).toBe(2);
    expect(offlineSignals.uncertain).toBe(1);
    expect(offlineSignals.active).toBe(6);
    expect(offlineSignals.archived).toBe(2);
    expect(offlineSignals.offlineNodeCount).toBe(1);
    expect(offlineSignals.awaitingSyncNodeCount).toBe(0);
    expect(offlineSignals.wsDisconnected).toBe(false);
    expect(offlineSignals.byNode["node-b"]).toEqual({
      waiting: 0,
      running: 0,
      result: 0,
      error: 0,
      uncertain: 0,
      active: 3,
      archived: 1,
    });

    // VM reconnects and receives snapshot -> live signals return
    const recoveredSignals = computeSidebarSignals(
      bothOnline,
      sessionsByNode,
      "connected",
      bothSynced,
    );
    expect(recoveredSignals.waiting).toBe(1);
    expect(recoveredSignals.result).toBe(1);
    expect(recoveredSignals.running).toBe(3);
    expect(recoveredSignals.offlineNodeCount).toBe(0);
    expect(recoveredSignals.awaitingSyncNodeCount).toBe(0);

    // WS disconnected / connecting / reconnecting suppresses all live signals while keeping counts
    for (const status of ["disconnected", "connecting", "reconnecting"] as const) {
      const wsDown = computeSidebarSignals(
        bothOnline,
        sessionsByNode,
        status,
        bothSynced,
      );
      expect(wsDown.waiting).toBe(0);
      expect(wsDown.error).toBe(0);
      expect(wsDown.result).toBe(0);
      expect(wsDown.running).toBe(0);
      expect(wsDown.uncertain).toBe(0);
      expect(wsDown.active).toBe(6);
      expect(wsDown.archived).toBe(2);
      expect(wsDown.wsDisconnected).toBe(true);
      expect(wsDown.byNode["node-a"].running).toBe(0);
      expect(wsDown.byNode["node-a"].active).toBe(3);
    }

    // Single node: live when online + synced + connected, suppressed when offline or WS disconnected
    const singleOnline = computeSidebarSignals(
      [bothOnline[0]],
      sessionsByNode,
      "connected",
      bothSynced,
    );
    expect(singleOnline.running).toBe(2);
    expect(singleOnline.error).toBe(1);
    const singleOffline = computeSidebarSignals(
      [{ ...bothOnline[0], state: "offline" }],
      sessionsByNode,
      "connected",
      bothSynced,
    );
    expect(singleOffline.running).toBe(0);
    expect(singleOffline.error).toBe(0);
    expect(singleOffline.active).toBe(3);
    expect(singleOffline.archived).toBe(1);
    expect(singleOffline.offlineNodeCount).toBe(1);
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

  it("strips closed and truncated markdown links in linear time without ReDoS", () => {
    expect(
      stripMarkdownLinks(
        "Updated [SessionCard.svelte](file:///repo/web/src/SessionCard.svelte) and ![badge](https://example.com/a_(1).png)",
      ),
    ).toBe("Updated SessionCard.svelte and badge");

    // Edge cases: empty labels, adjacent '!', and normal prose with spaces inside parens
    expect(stripMarkdownLinks("[]() ![]() foo![a](https://x) !![b](https://y)")).toBe(
      "[]() ![]() fooa !b",
    );
    expect(stripMarkdownLinks("See [note](see above for details) and [ok](https://a.b)")).toBe(
      "See [note](see above for details) and ok",
    );

    // Regression: truncated preview URL without closing ')' must not backtrack exponentially
    const truncated =
      "В [plan_usage_journal_test.go](file:///workspace/packages/project/internal/driver/agy/plan_usage_journal_test.go#L1-L999…";
    const start = performance.now();
    const result = sanitizeSessionPreview(truncated);
    expect(result).toBe("В plan_usage_journal_test.go");

    // Adversarial O(N) linear-time checks
    sanitizeSessionPreview("[a](".repeat(5000) + " ");
    sanitizeSessionPreview("[".repeat(5000));
    sanitizeSessionPreview(" \n".repeat(5000) + "x");
    sanitizeSessionPreview("```" + "x".repeat(5000));
    sanitizeSessionPreview("```x```".repeat(5000));
    expect(performance.now() - start).toBeLessThan(200);

    // Single-line fences followed by newlines do not cross the closing fence
    expect(sanitizeSessionPreview("```foo``` bar\n```baz```")).toBe("foo bar baz");
    expect(sanitizeSessionPreview("```ts\nconst x = 1;\n```")).toBe("const x = 1;");

    // Preserves newlines when requested for hover tooltip preview
    expect(
      sanitizeSessionPreview("**Done**\n- Fixed [a.ts](file:///a.ts)", {
        preserveNewlines: true,
      }),
    ).toBe("Done\n- Fixed a.ts");
  });

  it("excludes timed and indefinite snoozed sessions from sidebar signal counts and restores them when unsnoozed", () => {
    const nodes: NodeInfo[] = [
      { nodeId: "node-a", name: "Mac", role: "local", state: "online", capabilities: [] },
      { nodeId: "node-b", name: "VM", role: "node", state: "online", capabilities: [] },
    ];
    const synced = { "node-a": true, "node-b": true };
    const futureIso = new Date(Date.now() + 3_600_000).toISOString();
    const expiredIso = new Date(Date.now() - 60_000).toISOString();
    const sessionsByNode: Record<string, SessionSummary[]> = {
      "node-a": [
        makeSummary({ id: "run-1", nodeId: "node-a", status: "running" }),
        makeSummary({
          id: "res-forever",
          nodeId: "node-a",
          status: "idle",
          result: { turnId: "t1", status: "completed", text: "Done" },
          snoozeIndefinite: true,
        }),
        makeSummary({
          id: "res-timed",
          nodeId: "node-a",
          status: "idle",
          result: { turnId: "t2", status: "completed", text: "Done" },
          snoozedUntil: futureIso,
        }),
        makeSummary({
          id: "res-expired",
          nodeId: "node-a",
          status: "idle",
          result: { turnId: "t3", status: "completed", text: "Done" },
          snoozedUntil: expiredIso,
        }),
      ],
      "node-b": [
        makeSummary({
          id: "err-snoozed",
          nodeId: "node-b",
          status: "error",
          hasUncertain: true,
        }),
      ],
    };

    // Without custom predicate: server snooze fields exclude forever and unexpired timed snoozes
    const serverOnly = computeSidebarSignals(nodes, sessionsByNode, "connected", synced);
    expect(serverOnly.running).toBe(1);
    expect(serverOnly.result).toBe(1);
    expect(serverOnly.error).toBe(1);
    expect(serverOnly.uncertain).toBe(1);
    expect(serverOnly.active).toBe(3);
    expect(serverOnly.byNode["node-a"].result).toBe(1);
    expect(serverOnly.byNode["node-a"].active).toBe(2);

    // With explicit isSnoozed predicate (reflecting SnoozeStore): authoritative for all nodes
    const snoozedKeys = new Set(["node-a:res-forever", "node-a:res-timed", "node-b:err-snoozed"]);
    const withStore = computeSidebarSignals(
      nodes,
      sessionsByNode,
      "connected",
      synced,
      (nodeId, sessionId) => snoozedKeys.has(`${nodeId}:${sessionId}`),
    );
    expect(withStore.running).toBe(1);
    expect(withStore.result).toBe(1);
    expect(withStore.error).toBe(0);
    expect(withStore.uncertain).toBe(0);
    expect(withStore.active).toBe(2);
    expect(withStore.byNode["node-b"].error).toBe(0);
    expect(withStore.byNode["node-b"].active).toBe(0);

    // Returning a snoozed session restores its underlying result signal immediately
    snoozedKeys.delete("node-a:res-forever");
    const afterReturn = computeSidebarSignals(
      nodes,
      sessionsByNode,
      "connected",
      synced,
      (nodeId, sessionId) => snoozedKeys.has(`${nodeId}:${sessionId}`),
    );
    expect(afterReturn.result).toBe(2);
    expect(afterReturn.active).toBe(3);
  });

  it("formats compact and accessible status ages across time buckets and handles clock skew / invalid inputs", () => {
    const now = Date.parse("2026-12-17T12:00:00Z");
    const iso = (deltaMs: number) => new Date(now - deltaMs).toISOString();

    expect(formatCompactAge(undefined, now)).toBeNull();
    expect(formatCompactAge("not-a-date", now)).toBeNull();
    expect(formatCompactAge(iso(0), Number.NaN)).toBeNull();
    expect(formatCompletedAgeLabel(undefined, now)).toBeNull();
    expect(formatRunningAgeLabel(undefined, now)).toBeNull();
    expect(formatWaitingAgeLabel(undefined, now)).toBeNull();

    // Future timestamp (clock skew) clamps to <1m rather than negative values.
    expect(formatCompactAge(iso(-120_000), now)).toBe("<1m");
    expect(formatCompactAge(iso(0), now)).toBe("<1m");
    expect(formatCompactAge(iso(59_000), now)).toBe("<1m");
    expect(formatCompletedAgeLabel(iso(30_000), now)).toBe(
      "Завершена меньше минуты назад",
    );
    expect(formatRunningAgeLabel(iso(30_000), now)).toBe(
      "Выполняется меньше минуты",
    );
    expect(formatWaitingAgeLabel(iso(30_000), now)).toBe(
      "Ждёт ответа меньше минуты",
    );

    expect(formatCompactAge(iso(60_000), now)).toBe("1m");
    expect(formatCompactAge(iso(3 * 60_000), now)).toBe("3m");
    expect(formatCompactAge(iso(59 * 60_000), now)).toBe("59m");
    expect(formatCompletedAgeLabel(iso(3 * 60_000), now)).toBe(
      "Завершена 3 мин назад",
    );
    expect(formatRunningAgeLabel(iso(7 * 60_000), now)).toBe(
      "Выполняется 7 мин",
    );
    expect(formatWaitingAgeLabel(iso(15 * 60_000), now)).toBe(
      "Ждёт ответа 15 мин",
    );

    expect(formatCompactAge(iso(60 * 60_000), now)).toBe("1h");
    expect(formatCompactAge(iso(9 * 60 * 60_000), now)).toBe("9h");
    expect(formatCompactAge(iso(23 * 60 * 60_000), now)).toBe("23h");
    expect(formatCompletedAgeLabel(iso(9 * 60 * 60_000), now)).toBe(
      "Завершена 9 ч назад",
    );
    expect(formatRunningAgeLabel(iso(2 * 60 * 60_000), now)).toBe(
      "Выполняется 2 ч",
    );
    expect(formatWaitingAgeLabel(iso(11 * 60 * 60_000), now)).toBe(
      "Ждёт ответа 11 ч",
    );

    const day = 24 * 60 * 60_000;
    expect(formatCompactAge(iso(day), now)).toBe("1d");
    expect(formatCompactAge(iso(29 * day), now)).toBe("29d");
    expect(formatCompletedAgeLabel(iso(day), now)).toBe("Завершена 1 дн назад");
    expect(formatRunningAgeLabel(iso(day), now)).toBe("Выполняется 1 дн");
    expect(formatWaitingAgeLabel(iso(2 * day), now)).toBe("Ждёт ответа 2 дн");

    expect(formatCompactAge(iso(30 * day), now)).toBe("1mo");
    expect(formatCompactAge(iso(364 * day), now)).toBe("11mo");
    expect(formatCompletedAgeLabel(iso(60 * day), now)).toBe(
      "Завершена 2 мес назад",
    );
    expect(formatRunningAgeLabel(iso(60 * day), now)).toBe("Выполняется 2 мес");
    expect(formatWaitingAgeLabel(iso(60 * day), now)).toBe("Ждёт ответа 2 мес");

    expect(formatCompactAge(iso(365 * day), now)).toBe("1y");
    expect(formatCompactAge(iso(800 * day), now)).toBe("2y");
    expect(formatCompletedAgeLabel(iso(365 * day), now)).toBe(
      "Завершена 1 г назад",
    );
    expect(formatRunningAgeLabel(iso(365 * day), now)).toBe("Выполняется 1 г");
    expect(formatWaitingAgeLabel(iso(365 * day), now)).toBe("Ждёт ответа 1 г");
  });

  it("resolves statusChangedAt when present and falls back to updatedAt for older nodes", () => {
    const modern = makeSummary({
      updatedAt: "2026-12-17T12:00:00Z",
      statusChangedAt: "2026-12-17T03:00:00Z",
    });
    expect(getSessionStatusChangedAt(modern)).toBe("2026-12-17T03:00:00Z");

    const legacy = makeSummary({
      updatedAt: "2026-12-17T11:00:00Z",
      statusChangedAt: undefined,
    });
    expect(getSessionStatusChangedAt(legacy)).toBe("2026-12-17T11:00:00Z");
  });
});
