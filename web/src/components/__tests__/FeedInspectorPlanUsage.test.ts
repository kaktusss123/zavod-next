// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  QueuedMessage,
  Session,
  SessionSummary,
  Stream,
  StreamEvent,
  WSClientFrame,
} from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { projectStreamTurns } from "../../lib/xray.js";
import { InspectorStore } from "../../stores/inspector.svelte.js";
import { PreferencesStore } from "../../stores/preferences.svelte.js";
import { ReadingStateStore } from "../../stores/readingState.svelte.js";
import { SessionStore } from "../../stores/session.svelte.js";
import FeedQueueNotices from "../feed/FeedQueueNotices.svelte";
import FeedQueueRow from "../feed/FeedQueueRow.svelte";
import SessionSecretFilesPanel from "../feed/SessionSecretFilesPanel.svelte";
import StreamFeed from "../feed/StreamFeed.svelte";
import TurnCard from "../feed/TurnCard.svelte";
import RightInspector, { type InspectorTab } from "../inspector/RightInspector.svelte";
import SessionCard from "../sidebar/SessionCard.svelte";

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Test session",
    harness: "codex",
    workspaceDir: "/tmp/sess-1",
    status: "running",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-12-08T10:00:00.000Z",
    updatedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "root",
    harness: "codex",
    status: "running",
    startedAt: "2026-12-08T10:00:00.000Z",
    ...overrides,
  };
}

function makeEvent(
  seq: number,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: "turn-1",
    createdAt: "2026-12-08T10:00:00.000Z",
    payload,
    ...overrides,
  };
}

function createMockSessionStore(now: () => number = Date.now) {
  const sent: WSClientFrame[] = [];
  const transport = {
    status: "connected",
    send: vi.fn((frame: WSClientFrame) => {
      sent.push(frame);
      return true;
    }),
  };
  const api = {
    inspectWorkspace: vi.fn().mockResolvedValue({
      sessionDir: "/tmp/sess-1",
      projects: [],
      sandboxRestartRequired: false,
    }),
    getLocalDiff: vi.fn().mockResolvedValue({ files: [], truncated: false }),
    deleteSession: vi.fn().mockResolvedValue({ deleted: true }),
  } as unknown as ZavodApi;
  let subSeq = 0;
  const store = new SessionStore(
    transport,
    api,
    () => `sub-${++subSeq}`,
    undefined,
    undefined,
    now,
  );
  return { store, transport, api, sent };
}

describe("Feed, inspector plan/usage/subagents, and SessionStore offline cache", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("surfaces tool error immediately alongside a sibling running tool and shows >=60s confirmed clock with server offset", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T10:01:05.000Z"));

    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-fail",
        name: "bash",
        category: "bash",
        status: "failed",
        summary: "API_TOKEN=secret123 pytest",
        error: "exit status 1",
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-run",
        name: "bash",
        category: "bash",
        status: "running",
        startedAt: "2026-12-08T10:00:00.000Z",
        summary: "npm test",
      }),
    ];
    const turns = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const comp = mount(TurnCard, {
      target,
      props: {
        turn: turns[0],
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: true,
        serverTimeOffsetMs: 0,
        defaultActionGroupExpanded: true,
      },
    });
    flushSync();

    // Both running spinner AND red error indicator are visible simultaneously!
    expect(target.querySelector('[data-testid="action-group-running-indicator"]')).not.toBeNull();
    expect(target.querySelector('[data-testid="action-group-error-indicator"]')).not.toBeNull();

    // Active series shows >=60s confirmed elapsed clock (1:05) and red failed bar.
    expect(target.querySelector('[data-testid="active-series-clock"]')?.textContent?.trim()).toBe("1:05");
    expect(target.querySelector('[data-series-bar-id="tc-fail"]')?.getAttribute("data-series-bar-status")).toBe("failed");

    // Secret in summary is redacted in rendered DOM (never leaks raw token).
    expect(target.textContent).not.toContain("secret123");
    expect(target.textContent).toContain("API_TOKEN=[REDACTED]");

    unmount(comp);
  });

  it("shows a direct child in its parent turn even when only the stream announced its launch", () => {
    const root = makeStream();
    const child = makeStream({
      id: "worker",
      title: "/root/worker",
      role: "subagent",
      parentStreamId: root.id,
      parentToolCallId: "spawn-1",
    });
    const nested = makeStream({
      id: "nested",
      role: "subagent",
      parentStreamId: child.id,
      parentToolCallId: "spawn-2",
    });
    const announce = (seq: number, stream: Stream) =>
      makeEvent(seq, { kind: "stream", stream }, { streamId: stream.id, turnId: undefined });
    const events = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Delegating" }),
      announce(3, child),
      announce(4, nested),
      makeEvent(5, { kind: "message", role: "assistant", text: "Waiting" }),
    ];
    const [turn] = projectStreamTurns(events, root.id);
    expect(turn.segments.map((seg) => seg.kind)).toEqual([
      "assistant_message", "action_group", "assistant_message",
    ]);
    const onInspectSubagent = vi.fn();
    const component = mount(TurnCard, {
      target,
      props: { turn, streams: [root, child, nested], allEvents: events, isActiveTurn: true, onInspectSubagent },
    });
    try {
      flushSync();
      const cards = target.querySelectorAll<HTMLButtonElement>('[data-testid="feed-subagent-card"]');
      expect(cards).toHaveLength(1);
      expect(cards[0].textContent).toContain(child.title);
      expect(cards[0].textContent).toContain("в работе");
      cards[0].click();
      expect(onInspectSubagent).toHaveBeenCalledWith(child.id);
    } finally {
      unmount(component);
    }

    // A later lifecycle update belongs to the original launch, even across turns.
    const replay = [
      ...events,
      makeEvent(6, { kind: "turn", status: "completed" }),
      makeEvent(7, { kind: "turn", status: "started" }, { turnId: "turn-2" }),
      announce(8, { ...child, status: "completed" }),
    ];
    const turns = projectStreamTurns(replay, root.id);
    expect(turns[0].actions).toMatchObject([{ seq: 3, childStreamId: child.id }]);
    expect(turns[1].actions).toHaveLength(0);

    const receipt = makeEvent(9, {
      kind: "tool_call", toolCallId: "spawn-1", category: "subagent",
      name: "spawnAgent", status: "completed", childStreamId: child.id, summary: "Real launch",
    });
    const actions = projectStreamTurns([...replay, receipt], root.id).flatMap((t) => t.actions);
    expect(actions).toMatchObject([{ id: "spawn-1", childStreamId: child.id, summary: "Real launch" }]);
  });

  it("renders thinking, tool, and subagent ticks in chronological order, shows thinking in active series caption, and stops wave when inactive", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "thinking", text: "Evaluating multi-project UX", finished: true }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-bash-1",
        name: "bash",
        category: "bash",
        status: "completed",
        summary: "git status",
      }),
      makeEvent(4, {
        kind: "tool_call",
        toolCallId: "tc-sub-1",
        name: "invoke_subagent",
        category: "subagent",
        childStreamId: "sess-1:sub-1",
        status: "completed",
        summary: "reviewer",
      }),
      makeEvent(5, {
        kind: "thinking",
        text: "**Inspecting** API_TOKEN=secret999 layout flow\nSecond line",
        finished: false,
      }),
    ];
    const turns = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });

    const activeComp = mount(TurnCard, {
      target,
      props: {
        turn: turns[0],
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: true,
      },
    });
    flushSync();

    const strip = target.querySelector('[data-testid="action-group-running-indicator"]');
    expect(strip?.getAttribute("data-active-wave")).toBe("true");
    const bars = Array.from(target.querySelectorAll<HTMLElement>("[data-tick-kind]"));
    expect(bars.map((el) => el.getAttribute("data-tick-kind"))).toEqual([
      "think",
      "act",
      "agent",
      "think",
    ]);
    expect(bars[0]?.style.height).toBe("8px");
    expect(bars[0]?.classList.contains("is-think")).toBe(true);
    expect(bars[2]?.classList.contains("is-agent")).toBe(true);
    expect(bars.every((el) => el.classList.contains("zavod-tick-active"))).toBe(true);

    // Active series caption displays the latest thinking step (redacting secrets) instead of sticking on completed bash.
    const seriesLabel = target.querySelector('[data-testid="active-series-label"]');
    expect(seriesLabel?.textContent).toContain("Думаю");
    expect(seriesLabel?.textContent).toContain("Inspecting API_TOKEN=[REDACTED] layout flow");
    expect(seriesLabel?.textContent).not.toContain("secret999");
    expect(seriesLabel?.textContent).not.toContain("**");

    unmount(activeComp);

    // When the turn stops being active, wave animation and active caption clear.
    const doneComp = mount(TurnCard, {
      target,
      props: {
        turn: turns[0],
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: false,
      },
    });
    flushSync();

    expect(target.querySelector('[data-testid="action-group-running-indicator"]')).toBeNull();
    expect(target.querySelector('[data-testid="active-tool-series"]')).toBeNull();
    const doneBars = Array.from(target.querySelectorAll<HTMLElement>("[data-tick-kind]"));
    expect(doneBars).toHaveLength(4);
    expect(doneBars.some((el) => el.classList.contains("zavod-tick-active"))).toBe(false);

    unmount(doneComp);

    // Failed (red) ticks participate in the active wave animation alongside grey ticks.
    const failedWaveEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-fail",
        name: "run_command",
        category: "bash",
        status: "failed",
        exitCode: 1,
        summary: "go test",
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-run",
        name: "read_file",
        category: "read",
        status: "running",
        summary: "main.go",
      }),
    ];
    const failedTurns = projectStreamTurns(failedWaveEvents, "sess-1:root", { sessionId: "sess-1" });
    const failedComp = mount(TurnCard, {
      target,
      props: {
        turn: failedTurns[0],
        streams: [makeStream()],
        allEvents: failedWaveEvents,
        isActiveTurn: true,
      },
    });
    flushSync();
    const failedBars = Array.from(target.querySelectorAll<HTMLElement>("[data-tick-kind]"));
    expect(failedBars.map((el) => el.getAttribute("data-tick-kind"))).toEqual(["fault", "act"]);
    expect(failedBars[0]?.classList.contains("is-failed")).toBe(true);
    expect(failedBars.every((el) => el.classList.contains("zavod-tick-active"))).toBe(true);

    // syncTickWave aligns zavod-tick-wave animations to startTime = 0 without touching unrelated animations.
    const waveAnim = { animationName: "zavod-tick-wave", startTime: 3700 };
    const otherAnim = { animationName: "other-anim", startTime: 1200 };
    const transitionAnim = { startTime: 900 };
    const origGetAnimations = HTMLElement.prototype.getAnimations;
    const origRAF = globalThis.requestAnimationFrame;
    HTMLElement.prototype.getAnimations = vi.fn(() => [
      waveAnim as unknown as Animation,
      otherAnim as unknown as Animation,
      transitionAnim as unknown as Animation,
    ]);
    globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    }) as typeof requestAnimationFrame;
    let alignedComp: ReturnType<typeof mount> | null = null;
    try {
      alignedComp = mount(TurnCard, {
        target,
        props: {
          turn: failedTurns[0],
          streams: [makeStream()],
          allEvents: failedWaveEvents,
          isActiveTurn: true,
        },
      });
      flushSync();
      expect(waveAnim.startTime).toBe(0);
      expect(otherAnim.startTime).toBe(1200);
      expect(transitionAnim.startTime).toBe(900);
    } finally {
      if (alignedComp) unmount(alignedComp);
      HTMLElement.prototype.getAnimations = origGetAnimations;
      globalThis.requestAnimationFrame = origRAF;
    }
    unmount(failedComp);

    // Thinking-only group with empty text still shows clean "Думаю" caption while active.
    const thinkOnlyEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "thinking", text: "   ", finished: false }),
    ];
    const thinkOnlyTurns = projectStreamTurns(thinkOnlyEvents, "sess-1:root", { sessionId: "sess-1" });
    const thinkOnlyComp = mount(TurnCard, {
      target,
      props: {
        turn: thinkOnlyTurns[0],
        streams: [makeStream()],
        allEvents: thinkOnlyEvents,
        isActiveTurn: true,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="active-series-label"]')?.textContent?.trim()).toBe("Думаю");
    unmount(thinkOnlyComp);

    // Overflow past 60 ticks caps rendered ticks at 60 and marks +N badge as failed if failure occurred after 60.
    const manyEvents: StreamEvent[] = [makeEvent(1, { kind: "turn", status: "started" })];
    for (let i = 0; i < 61; i += 1) {
      manyEvents.push(
        makeEvent(i + 2, {
          kind: "tool_call",
          toolCallId: `tc-many-${i}`,
          name: "bash",
          category: "bash",
          status: i === 60 ? "failed" : "completed",
          summary: `cmd ${i}`,
          ...(i === 60 ? { error: "exit 1" } : {}),
        }),
      );
    }
    const manyTurns = projectStreamTurns(manyEvents, "sess-1:root", { sessionId: "sess-1" });
    const manyComp = mount(TurnCard, {
      target,
      props: {
        turn: manyTurns[0],
        streams: [makeStream()],
        allEvents: manyEvents,
        isActiveTurn: false,
      },
    });
    flushSync();
    expect(target.querySelectorAll("[data-tick-kind]")).toHaveLength(60);
    const moreBadge = target.querySelector('[data-testid="action-group-error-indicator"]');
    expect(moreBadge?.textContent?.trim()).toBe("+1");
    expect(moreBadge?.classList.contains("is-failed")).toBe(true);
    unmount(manyComp);
  });

  it("renders unified plan in StreamFeed strip and RightInspector Work tab, enforces missing-target no-fallback in Agents, and renders Usage tab honestly", () => {
    const { store, api } = createMockSessionStore();
    const inspector = new InspectorStore(store, api);
    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const subActive = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "running",
    });
    const subDone = makeStream({
      id: "sess-1:sub-2",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "completed",
      finishedAt: "2026-12-08T10:02:00.000Z",
    });
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "plan",
        entries: [
          { text: "Step one", status: "completed", stepId: "p1" },
          { text: "Step two", status: "in_progress", stepId: "p2" },
          { text: "Dropped step", status: "cancelled", stepId: "p3" },
        ],
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-ghost",
        name: "subagent",
        status: "completed",
        childOutcomes: [
          {
            childStreamId: "sess-1:missing-child",
            status: "completed",
            message: "**FAIL — schema mismatch**\nDetailed owner report",
          },
        ],
      }),
      makeEvent(4, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 1200,
          outputTokens: 300,
          cacheReadTokens: 0,
          contextUsed: 901,
          contextLimit: 1000,
          usageScope: "session",
        },
      }),
      makeEvent(5, { kind: "message", role: "assistant", text: "**PASS — clean**", phase: "final_answer" }, { streamId: subDone.id, turnId: "ct-1" }),
      makeEvent(6, { kind: "turn", status: "completed", outcomeConfidence: "confirmed" }, { streamId: subDone.id, turnId: "ct-1" }),
    ];

    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 6,
      serverTime: "2026-12-08T10:02:00.000Z",
      state: {
        session: makeSession(),
        streams: [root, subActive, subDone],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    // 1. StreamFeed shows compact plan strip with closedCount = completed + cancelled = 2/3.
    const feedTarget = document.createElement("div");
    target.appendChild(feedTarget);
    const feedComp = mount(StreamFeed, {
      target: feedTarget,
      props: {
        nodeId: "node-1",
        sessionId: "sess-1",
        streamId: root.id,
        events: store.events,
        streams: store.streams,
        sessionStatus: "running",
      },
    });
    flushSync();
    expect(feedTarget.querySelector('[data-testid="feed-plan-counter"]')?.textContent?.trim()).toBe("2/3");
    expect(feedTarget.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Step two");

    // 2. RightInspector Work tab shows same 2/3 plan, ONLY confirmed-active subagent (1 of 2), and red 90.1% context bar.
    let activeTab: InspectorTab = "workspace";
    const inspTarget = document.createElement("div");
    target.appendChild(inspTarget);
    const inspComp = mount(RightInspector, {
      target: inspTarget,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab,
        hasActiveSession: true,
        onTabChange: (tab) => {
          activeTab = tab;
        },
        onClose: () => {},
      },
    });
    flushSync();

    expect(inspTarget.querySelector('[data-testid="work-plan-counter"]')?.textContent?.trim()).toBe("2/3");
    const runningRows = inspTarget.querySelectorAll('[data-testid="work-running-agent-row"]');
    expect(runningRows).toHaveLength(1);
    expect(runningRows[0].getAttribute("data-stream-id")).toBe("sess-1:sub-1");
    expect(inspTarget.querySelector('[data-testid="work-context-percent"]')?.getAttribute("data-context-band")).toBe("danger");
    expect(inspTarget.querySelector('[data-testid="work-context-percent"]')?.textContent?.trim()).toBe("90,1%");
    expect(inspTarget.querySelector('[data-testid="work-footer-cost"]')).toBeNull(); // Unknown cost omitted!

    // 3. Agents tab with missing explicit target NEVER falls back to sub-1; shows known owner outcome.
    store.selectSubagent("sess-1:missing-child");
    unmount(inspComp);
    const agentsComp = mount(RightInspector, {
      target: inspTarget,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab: "subagent",
        hasActiveSession: true,
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    flushSync();
    expect(inspTarget.querySelector('[data-testid="subagent-unavailable"]')?.getAttribute("data-requested-stream-id")).toBe("sess-1:missing-child");
    expect(inspTarget.querySelector('[data-testid="subagent-unavailable-badge"]')?.textContent?.trim()).toBe("FAIL");
    expect(inspTarget.querySelector('[data-testid="subagent-unavailable-report"]')?.textContent).toContain("Detailed owner report");

    // 4. Usage tab distinguishes confirmed 0 cacheReadTokens vs unknown costUsd.
    unmount(agentsComp);
    const usageComp = mount(RightInspector, {
      target: inspTarget,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab: "usage",
        hasActiveSession: true,
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    flushSync();
    expect(inspTarget.querySelector('[data-testid="usage-cache-read"]')?.textContent?.trim()).toBe("0");
    expect(inspTarget.querySelector('[data-testid="usage-cost"]')).toBeNull();
    expect(inspTarget.querySelector('[data-testid="usage-context-bar"]')?.getAttribute("data-context-band")).toBe("danger");

    unmount(usageComp);
    unmount(feedComp);
    inspector.destroy();
  });

  it("caps SessionCard visual bars at 6 while keeping exact runningSubagentCount in aria-label", () => {
    const item: SessionSummary = {
      id: "sess-bg",
      nodeId: "node-1",
      title: "Background session",
      harness: "codex",
      status: "idle",
      runningSubagentCount: 9,
      queuedCount: 0,
      queuePaused: false,
      pendingDialogsCount: 0,
      hasUncertain: false,
      createdAt: "2026-12-08T10:00:00.000Z",
      updatedAt: "2026-12-08T10:00:00.000Z",
    };
    const comp = mount(SessionCard, {
      target,
      props: {
        item,
        node: {
          nodeId: "node-1",
          name: "local",
          role: "local",
          state: "online",
          capabilities: [],
        },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });
    flushSync();

    const barsEl = target.querySelector('[data-testid="card-activity-bars"]');
    expect(barsEl).not.toBeNull();
    expect(barsEl!.querySelectorAll("span").length).toBe(6);
    expect(barsEl!.getAttribute("data-activity-total")).toBe("9");
    expect(barsEl!.getAttribute("aria-label")).toContain("9");

    unmount(comp);
  });

  it("synchronizes SessionCard subagent activity wave animations to startTime = 0 across bars and restarts", () => {
    const item: SessionSummary = {
      id: "sess-subagent-wave",
      nodeId: "node-1",
      title: "Multi-subagent session",
      harness: "codex",
      status: "running",
      runningSubagentCount: 3,
      queuedCount: 0,
      queuePaused: false,
      pendingDialogsCount: 0,
      hasUncertain: false,
      createdAt: "2026-12-08T10:00:00.000Z",
      updatedAt: "2026-12-08T10:00:00.000Z",
    };

    const bar0Anim = { animationName: "zavod-activity-wave", startTime: 1100 };
    const bar1Anim = { animationName: "zavod-activity-wave", startTime: 2950 };
    const bar2Anim = { animationName: "zavod-activity-wave", startTime: 4820 };
    const otherAnim = { animationName: "other-anim", startTime: 1700 };
    const origGetAnimations = HTMLElement.prototype.getAnimations;
    const origRAF = globalThis.requestAnimationFrame;
    HTMLElement.prototype.getAnimations = vi.fn(() => [
      bar0Anim as unknown as Animation,
      bar1Anim as unknown as Animation,
      bar2Anim as unknown as Animation,
      otherAnim as unknown as Animation,
    ]);
    globalThis.requestAnimationFrame = ((cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    }) as typeof requestAnimationFrame;

    let comp: ReturnType<typeof mount> | null = null;
    try {
      comp = mount(SessionCard, {
        target,
        props: {
          item,
          node: {
            nodeId: "node-1",
            name: "local",
            role: "local",
            state: "online",
            capabilities: [],
          },
          isLocalNode: true,
          active: false,
          wsConnected: true,
          summarySynced: true,
          isPhone: false,
          openSessionStreams: null,
          openSessionProjects: null,
          nowMs: Date.now(),
          inFlight: false,
          reconciling: false,
          onSelect: () => {},
          onArchive: () => {},
          onRestore: () => {},
          onDismissError: () => {},
        },
      });
      flushSync();

      const barsEl = target.querySelector<HTMLElement>('[data-testid="card-activity-bars"]')!;
      const bars = Array.from(barsEl.querySelectorAll<HTMLElement>("span"));
      expect(bars.map((el) => el.style.getPropertyValue("--bar-index").trim())).toEqual([
        "0",
        "1",
        "2",
      ]);
      expect(bars.every((el) => el.classList.contains("zavod-activity-bar-animated"))).toBe(true);
      expect(bar0Anim.startTime).toBe(0);
      expect(bar1Anim.startTime).toBe(0);
      expect(bar2Anim.startTime).toBe(0);
      expect(otherAnim.startTime).toBe(1700);

      // Simulate DOM reorder restarting one bar's CSS animation.
      bar2Anim.startTime = 7300;
      const restartEvent = new Event("animationstart", { bubbles: true });
      Object.defineProperty(restartEvent, "animationName", { value: "zavod-activity-wave" });
      bars[2]!.dispatchEvent(restartEvent);
      expect(bar2Anim.startTime).toBe(0);
      expect(otherAnim.startTime).toBe(1700);
    } finally {
      if (comp) unmount(comp);
      HTMLElement.prototype.getAnimations = origGetAnimations;
      globalThis.requestAnimationFrame = origRAF;
    }
  });

  it("renders SessionCard eyebrow meta above a full-width title, puts action reservation on the eyebrow row, and toggles 2-line title clamp when preview is absent", () => {
    const baseItem: SessionSummary = {
      id: "sess-card-layout",
      nodeId: "node-1",
      title: "A longer session title that wraps cleanly across two lines when no preview is rendered",
      harness: "codex",
      status: "running",
      projectCount: 2,
      firstProjectName: "zavod-next",
      runningSubagentCount: 1,
      queuedCount: 0,
      queuePaused: false,
      pendingDialogsCount: 0,
      hasUncertain: false,
      createdAt: "2026-12-08T10:00:00.000Z",
      updatedAt: "2026-12-08T10:00:00.000Z",
    };
    const fakeSnooze = {
      get: () => null,
      snoozeTimed: () => {},
      snoozeForever: () => {},
      unsnooze: () => {},
    } as unknown as import("../../stores/snooze.svelte.js").SnoozeStore;

    // Live idle card with snooze + archive -> eyebrow precedes title, action count 2 on eyebrow, no preview, 2-line title enabled
    const idleComp = mount(SessionCard, {
      target,
      props: {
        item: { ...baseItem, status: "idle", runningSubagentCount: 0 },
        node: { nodeId: "node-1", name: "local", role: "local", state: "online", capabilities: [] },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: false,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        snooze: fakeSnooze,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });
    flushSync();

    const idleMetaRow = target.querySelector(".zavod-card-meta-row")!;
    const idleTitleRow = target.querySelector(".zavod-card-title-row")!;
    expect(idleMetaRow).not.toBeNull();
    expect(idleTitleRow).not.toBeNull();
    expect(
      idleMetaRow.compareDocumentPosition(idleTitleRow) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(idleMetaRow.getAttribute("data-action-count")).toBe("2");
    expect(idleMetaRow.querySelector(".zavod-card-icon-wrap")).not.toBeNull();
    expect(idleTitleRow.getAttribute("data-action-count")).toBeNull();
    expect(target.querySelector(".zavod-card-title")?.getAttribute("data-multiline")).toBe("true");
    expect(target.querySelector(".zavod-card-preview")).toBeNull();
    unmount(idleComp);

    // Live running card -> eyebrow keeps executor icon + activity bars, omits quick actions (action count 0), no preview, 2-line title enabled
    const liveComp = mount(SessionCard, {
      target,
      props: {
        item: baseItem,
        node: { nodeId: "node-1", name: "local", role: "local", state: "online", capabilities: [] },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: true,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        snooze: fakeSnooze,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });
    flushSync();

    const liveMetaRow = target.querySelector(".zavod-card-meta-row")!;
    const liveTitleRow = target.querySelector(".zavod-card-title-row")!;
    expect(
      liveMetaRow.compareDocumentPosition(liveTitleRow) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    expect(liveMetaRow.getAttribute("data-action-count")).toBe("0");
    expect(liveMetaRow.querySelector(".zavod-card-icon-wrap")).not.toBeNull();
    expect(liveMetaRow.querySelector('[data-testid="card-activity-bars"]')).not.toBeNull();
    expect(target.querySelector(".zavod-card-action")).toBeNull();
    expect(liveTitleRow.getAttribute("data-action-count")).toBeNull();
    expect(target.querySelector(".zavod-card-title")?.getAttribute("data-multiline")).toBe("true");
    expect(target.querySelector(".zavod-card-preview")).toBeNull();
    unmount(liveComp);

    // Archived card with result preview -> action count 1 on eyebrow (restore only), 1-line title clamp, preview below title
    const previewComp = mount(SessionCard, {
      target,
      props: {
        item: {
          ...baseItem,
          status: "idle",
          runningSubagentCount: 0,
          archivedAt: "2026-12-08T11:00:00.000Z",
          result: { turnId: "turn-1", status: "completed", text: "Done implementing changes" },
        },
        node: { nodeId: "node-1", name: "local", role: "local", state: "online", capabilities: [] },
        isLocalNode: true,
        active: false,
        wsConnected: true,
        summarySynced: true,
        isPhone: true,
        openSessionStreams: null,
        openSessionProjects: null,
        nowMs: Date.now(),
        inFlight: false,
        reconciling: false,
        snooze: fakeSnooze,
        onSelect: () => {},
        onArchive: () => {},
        onRestore: () => {},
        onDismissError: () => {},
      },
    });
    flushSync();

    const previewMetaRow = target.querySelector(".zavod-card-meta-row")!;
    const previewTitleRow = target.querySelector(".zavod-card-title-row")!;
    const previewEl = target.querySelector(".zavod-card-preview")!;
    expect(previewMetaRow.getAttribute("data-action-count")).toBe("1");
    expect(previewTitleRow.getAttribute("data-action-count")).toBeNull();
    expect(target.querySelector(".zavod-card-title")?.getAttribute("data-multiline")).toBe("false");
    expect(previewEl).not.toBeNull();
    expect(
      previewTitleRow.compareDocumentPosition(previewEl) & Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    unmount(previewComp);
  });

  it("caches last 10 sessions in memory for offline read-only revisit and purges immediately on delete or epoch change", () => {
    let clock = 1_700_000_000_000;
    const { store } = createMockSessionStore(() => clock);

    // Visit 11 sessions to verify bounded LRU cap of 10.
    for (let i = 1; i <= 11; i += 1) {
      clock += 1000;
      const sid = `sess-${i}`;
      const subId = store.open("node-1", sid);
      store.handleFrame({
        type: "session.snapshot",
        subId,
        nodeId: "node-1",
        sessionId: sid,
        nodeEpoch: "ep-1",
        seq: 1,
        serverTime: new Date(clock + 5000).toISOString(),
        state: {
          session: makeSession({ id: sid, title: `Title ${i}` }),
          streams: [makeStream({ id: `${sid}:root`, sessionId: sid })],
          events: [makeEvent(1, { kind: "message", role: "user", text: `hi ${i}` }, { sessionId: sid, streamId: `${sid}:root` })],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
    }

    expect(store.serverTimeOffsetMs).toBe(5000);
    expect(store.hasOfflineSnapshot("node-1", "sess-1")).toBe(false); // Evicted!
    expect(store.hasOfflineSnapshot("node-1", "sess-2")).toBe(true);
    expect(store.hasOfflineSnapshot("node-1", "sess-11")).toBe(true);

    // Revisit sess-2 while node-1 is offline -> exposes read-only offlineSnapshot
    // while keeping live `session` null so write/file/live permissions stay blocked!
    const offlineSub = store.open("node-1", "sess-2");
    store.handleFrame({
      type: "session.subscription_error",
      subId: offlineSub,
      nodeId: "node-1",
      sessionId: "sess-2",
      code: "node_offline",
    });
    expect(store.session).toBeNull();
    expect(store.offlineSnapshot?.session.id).toBe("sess-2");
    expect(store.offlineSnapshot?.events).toHaveLength(1);
    expect(store.isOfflineSnapshot).toBe(true);
    expect(store.offlineSnapshotAt).not.toBeNull();
    expect(store.snapshotAddressKey).toBeNull();
    expect(store.subscriptionError).toBe("node_offline");

    // Epoch change purges all cached snapshots for old epoch immediately (including active offline view).
    store.handleFrame({
      type: "node.status",
      nodeId: "node-1",
      state: "online",
      nodeEpoch: "ep-2",
    });
    expect(store.hasOfflineSnapshot("node-1", "sess-2")).toBe(false);
    expect(store.hasOfflineSnapshot("node-1", "sess-11")).toBe(false);
    expect(store.offlineSnapshot).toBeNull();
    expect(store.isOfflineSnapshot).toBe(false);

    // Re-cache sess-9 and verify immediate purge on not_found (delete/revoke).
    const sub9 = store.open("node-1", "sess-9");
    store.handleFrame({
      type: "session.snapshot",
      subId: sub9,
      nodeId: "node-1",
      sessionId: "sess-9",
      nodeEpoch: "ep-2",
      seq: 1,
      state: {
        session: makeSession({ id: "sess-9" }),
        streams: [makeStream({ id: "sess-9:root", sessionId: "sess-9" })],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    expect(store.hasOfflineSnapshot("node-1", "sess-9")).toBe(true);
    store.handleFrame({
      type: "session.subscription_error",
      subId: sub9,
      nodeId: "node-1",
      sessionId: "sess-9",
      code: "not_found",
    });
    expect(store.hasOfflineSnapshot("node-1", "sess-9")).toBe(false);
  });

  it("shows clipboard copy error visibly on queue-promote-copy and queue-copy-btn", async () => {
    Object.defineProperty(globalThis.navigator, "clipboard", {
      value: { writeText: vi.fn().mockRejectedValue(new Error("denied")) },
      configurable: true,
    });

    const noticesTarget = document.createElement("div");
    target.appendChild(noticesTarget);
    const noticesComp = mount(FeedQueueNotices, {
      target: noticesTarget,
      props: {
        orphanedEdits: [],
        promotes: [
          {
            commandId: "cmd-p1",
            nodeId: "node-1",
            sessionId: "sess-1",
            expectedTurnId: "t1",
            msgId: "q1",
            version: 1,
            text: "promote me",
            status: "rejected",
            error: "rejected",
            deliveryAttemptId: null,
            restartRequired: false,
            attemptSeq: 1,
          },
        ],
        deleting: {},
        activeRootTurnId: "t1",
        canWrite: true,
        writeDisabledReason: null,
        resyncing: false,
        restartAvailability: { allowed: true },
        restarting: false,
        onReconcileSession: () => {},
        onDismissEdit: () => {},
        onReplayPromote: () => {},
        onDismissPromote: () => {},
        onDismissDeleteError: () => {},
      },
    });
    flushSync();

    noticesTarget.querySelector<HTMLButtonElement>('[data-testid="queue-promote-copy"]')!.click();
    await Promise.resolve();
    await Promise.resolve();
    flushSync();
    expect(noticesTarget.querySelector('[data-testid="queue-promote-copy"]')?.textContent).toContain("Ошибка копирования");

    const rowTarget = document.createElement("div");
    target.appendChild(rowTarget);
    const blockedMsg: QueuedMessage = {
      id: "q-blocked",
      sessionId: "sess-1",
      position: 1,
      intakeCommandId: "cmd-q-blocked",
      version: 1,
      text: "blocked text",
      state: "blocked",
      createdAt: "2026-12-08T10:00:00.000Z",
      updatedAt: "2026-12-08T10:00:00.000Z",
    };
    const rowComp = mount(FeedQueueRow, {
      target: rowTarget,
      props: {
        addressKey: "node-1\u0000sess-1",
        activeRootTurnId: null,
        message: blockedMsg,
        canWrite: true,
        writeDisabledReason: null,
        canPromote: false,
        onStartEdit: () => {},
        onChangeEditText: () => {},
        onSaveEdit: () => {},
        onCancelEdit: () => {},
        onRebaseEdit: () => {},
        onDelete: () => {},
        onPromote: () => {},
      },
    });
    flushSync();

    rowTarget.querySelector<HTMLButtonElement>('[data-testid="queue-copy-btn"]')!.click();
    await Promise.resolve();
    await Promise.resolve();
    flushSync();
    expect(rowTarget.querySelector('[data-testid="queue-copy-btn"]')?.textContent).toContain("Ошибка копирования");

    unmount(noticesComp);
    unmount(rowComp);
  });

  it("projects and renders safe secretFiles chips in user messages, queue rows, and captured tool calls", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "message",
        role: "user",
        text: "",
        deliveryAttemptId: "att-sec-1",
        deliveryState: "delivered",
        secretFiles: [{ id: "sec-user-1", name: "prod-api-token", sourceKind: "manual" }],
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-sec-cap",
        name: "bash",
        category: "bash",
        status: "completed",
        summary: "printenv",
        secretFile: { id: "sec-tool-1", name: "captured-env-output", sourceKind: "tool_output" },
      }),
      makeEvent(4, { kind: "turn", status: "completed" }),
    ];

    const turns = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    expect(turns).toHaveLength(1);
    expect(turns[0].userMessages[0].secretFiles).toEqual([
      { id: "sec-user-1", name: "prod-api-token", sourceKind: "manual" },
    ]);
    const toolAct = turns[0].actions[0];
    expect(toolAct.kind).toBe("tool_call");
    if (toolAct.kind === "tool_call") {
      expect(toolAct.secretFile).toEqual({
        id: "sec-tool-1",
        name: "captured-env-output",
        sourceKind: "tool_output",
      });
    }

    const turnComp = mount(TurnCard, {
      target,
      props: {
        turn: turns[0],
        streams: [makeStream()],
        allEvents: events,
        defaultActionGroupExpanded: true,
      },
    });
    flushSync();

    const userSecretChip = target.querySelector('[data-testid="user-message-secret-chip"]');
    expect(userSecretChip?.textContent?.trim()).toBe("prod-api-token");
    expect(userSecretChip?.getAttribute("data-secret-id")).toBe("sec-user-1");

    const toolSecretChip = target.querySelector('[data-testid="tool-secret-file-chip"]');
    expect(toolSecretChip?.textContent).toContain("captured-env-output");
    expect(toolSecretChip?.getAttribute("data-secret-id")).toBe("sec-tool-1");

    const queueTarget = document.createElement("div");
    target.appendChild(queueTarget);
    const secretOnlyQueued: QueuedMessage = {
      id: "q-sec-1",
      sessionId: "sess-1",
      position: 1,
      intakeCommandId: "cmd-q-sec",
      version: 1,
      text: "",
      secretFiles: [{ id: "sec-q-1", name: "deploy-key", sourceKind: "manual" }],
      state: "queued",
      createdAt: "2026-12-08T10:00:00.000Z",
      updatedAt: "2026-12-08T10:00:00.000Z",
    };
    const queueComp = mount(FeedQueueRow, {
      target: queueTarget,
      props: {
        addressKey: "node-1\u0000sess-1",
        activeRootTurnId: null,
        message: secretOnlyQueued,
        canWrite: true,
        writeDisabledReason: null,
        canPromote: false,
        onStartEdit: () => {},
        onChangeEditText: () => {},
        onSaveEdit: () => {},
        onCancelEdit: () => {},
        onRebaseEdit: () => {},
        onDelete: () => {},
        onPromote: () => {},
      },
    });
    flushSync();

    const queueChip = queueTarget.querySelector('[data-testid="queue-item-secret-chip"]');
    expect(queueChip?.textContent?.trim()).toBe("deploy-key");
    expect(queueChip?.getAttribute("data-secret-id")).toBe("sec-q-1");

    unmount(turnComp);
    unmount(queueComp);
  });

  it("preserves pending (secretId, commandId) across failed retries in SessionSecretFilesPanel until edited or cancelled", async () => {
    const attempts: Array<{ secretId: string; commandId: string; name: string }> = [];
    let shouldSucceed = false;
    const panelComp = mount(SessionSecretFilesPanel, {
      target,
      props: {
        open: true,
        items: [],
        selectedIds: [],
        loading: false,
        saving: false,
        busyId: null,
        error: null,
        canWrite: true,
        onClose: () => {},
        onRefresh: () => {},
        onCreate: async (params) => {
          attempts.push({
            secretId: params.secretId,
            commandId: params.commandId,
            name: params.name,
          });
          return shouldSucceed;
        },
        onToggleSelect: () => {},
        onToggleKeepUntilDeleted: () => {},
        onDelete: () => {},
      },
    });
    flushSync();

    // Open add form and fill credentials.
    const addBtn = Array.from(target.querySelectorAll<HTMLButtonElement>("button")).find((b) =>
      b.textContent?.includes("Добавить секрет"),
    )!;
    addBtn.click();
    flushSync();

    const nameInput = target.querySelector<HTMLInputElement>('[data-testid="secret-name-input"]')!;
    const valueInput = target.querySelector<HTMLInputElement>('[data-testid="secret-value-input"]')!;
    nameInput.value = "prod-token";
    nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    valueInput.value = "super-secret-value";
    valueInput.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();

    const form = target.querySelector<HTMLFormElement>('[data-testid="add-secret-file-form"]')!;
    // First submit fails (uncertain / network error).
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    flushSync();

    // Second submit retries idempotently with identical (secretId, commandId).
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    flushSync();

    expect(attempts).toHaveLength(2);
    expect(attempts[1].secretId).toBe(attempts[0].secretId);
    expect(attempts[1].commandId).toBe(attempts[0].commandId);

    // Editing input invalidates pending IDs so next submit allocates fresh ones.
    nameInput.value = "prod-token-v2";
    nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    flushSync();
    shouldSucceed = true;
    form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    await Promise.resolve();
    flushSync();

    expect(attempts).toHaveLength(3);
    expect(attempts[2].secretId).not.toBe(attempts[0].secretId);
    expect(attempts[2].commandId).not.toBe(attempts[0].commandId);

    unmount(panelComp);
  });

  it("preserves explicit TurnCard action-group expand/collapse choices when defaultActionGroupExpanded changes", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-1",
        name: "read",
        category: "read",
        status: "completed",
      }),
      makeEvent(3, { kind: "message", role: "assistant", text: "mid" }),
      makeEvent(4, {
        kind: "tool_call",
        toolCallId: "tc-2",
        name: "bash",
        category: "bash",
        status: "completed",
      }),
      makeEvent(5, { kind: "turn", status: "completed" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const readingState = new ReadingStateStore();
    const addr = { nodeId: "node-1", sessionId: "sess-1", streamId: "sess-1:root" };
    const prefs = new PreferencesStore({ storage: null });

    // Mount with default collapsed (false), explicitly expand group 0, leave group 1 at default.
    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
        readingState,
        streamAddress: addr,
        get defaultActionGroupExpanded() {
          return prefs.actionGroupDefault === "expanded";
        },
      },
    });
    flushSync();

    const toggles = () =>
      Array.from(target.querySelectorAll<HTMLButtonElement>('[data-action-group-toggle="true"]'));
    expect(toggles()).toHaveLength(2);
    expect(toggles()[0].getAttribute("aria-expanded")).toBe("false");
    expect(toggles()[1].getAttribute("aria-expanded")).toBe("false");

    // Explicitly open group 0.
    toggles()[0].click();
    flushSync();
    expect(toggles()[0].getAttribute("aria-expanded")).toBe("true");
    expect(toggles()[1].getAttribute("aria-expanded")).toBe("false");

    // Switch default to expanded -> group 0 MUST stay expanded (not inverted!), group 1 opens.
    prefs.setActionGroupDefault("expanded");
    flushSync();
    expect(toggles()[0].getAttribute("aria-expanded")).toBe("true");
    expect(toggles()[1].getAttribute("aria-expanded")).toBe("true");

    // Explicitly collapse group 0, then switch default back to collapsed -> group 0 MUST stay collapsed!
    toggles()[0].click();
    flushSync();
    expect(toggles()[0].getAttribute("aria-expanded")).toBe("false");

    prefs.setActionGroupDefault("collapsed");
    flushSync();
    expect(toggles()[0].getAttribute("aria-expanded")).toBe("false");
    expect(toggles()[1].getAttribute("aria-expanded")).toBe("false");

    unmount(comp);

    // Also verify standalone TurnCard (without ReadingStateStore) preserves explicit local overrides.
    const localTarget = document.createElement("div");
    target.appendChild(localTarget);
    const localComp = mount(TurnCard, {
      target: localTarget,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
        get defaultActionGroupExpanded() {
          return prefs.actionGroupDefault === "expanded";
        },
      },
    });
    flushSync();

    const localToggles = () =>
      Array.from(localTarget.querySelectorAll<HTMLButtonElement>('[data-action-group-toggle="true"]'));
    localToggles()[0].click();
    flushSync();
    expect(localToggles()[0].getAttribute("aria-expanded")).toBe("true");
    prefs.setActionGroupDefault("expanded");
    flushSync();
    expect(localToggles()[0].getAttribute("aria-expanded")).toBe("true");
    expect(localToggles()[1].getAttribute("aria-expanded")).toBe("true");

    unmount(localComp);
    prefs.destroy();
  });

  it("renders Russian inspector chrome, task badge in header, high-contrast blocked plan step without collapsing completed steps, and branch stats without diff mini-bar", async () => {
    const project = {
      bindingId: "bind-1",
      name: "zavod-next",
      canonicalPath: "/repos/zavod-next",
      kind: "worktree" as const,
      agentKitTaskRef: "ZVD-404",
      addedAt: "2026-12-08T10:00:00.000Z",
    };
    const { store, api } = createMockSessionStore();
    (api.inspectWorkspace as ReturnType<typeof vi.fn>).mockResolvedValue({
      sessionDir: "/tmp/sess-1",
      sandboxRestartRequired: false,
      projects: [
        {
          project,
          branch: "feat/ux-polish",
          headSha: "8c12de49999",
          dirty: true,
          stagedCount: 0,
          unstagedCount: 2,
          untrackedCount: 0,
          agentKitTaskRef: "ZVD-404",
        },
      ],
    });
    (api.getLocalDiff as ReturnType<typeof vi.fn>).mockResolvedValue({
      files: [
        {
          projectName: "zavod-next",
          path: "web/src/App.svelte",
          status: "modified",
          staged: false,
          additions: 14,
          deletions: 3,
          binary: false,
          truncated: false,
          patch: "@@ -1 +1 @@\n+x",
        },
      ],
      truncated: false,
    });
    const inspector = new InspectorStore(store, api);

    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const subActive = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "inspector",
      status: "running",
    });
    const subDone = makeStream({
      id: "sess-1:sub-2",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "completed",
      finishedAt: "2026-12-08T10:01:00.000Z",
    });
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "plan",
        entries: [
          { text: "Completed step stays visible", status: "completed", stepId: "s1" },
          {
            text: "Blocked step needs contrast",
            status: "blocked" as unknown as "pending",
            stepId: "s2",
          },
          { text: "Cancelled step stays muted", status: "cancelled", stepId: "s3" },
        ],
      }),
    ];

    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 2,
      state: {
        session: makeSession(),
        streams: [root, subActive, subDone],
        events,
        queue: [],
        dialogs: [],
        projects: [project],
        sandboxRestartRequired: false,
      },
    });
    await inspector.changes.refresh({
      nodeId: "node-1",
      sessionId: "sess-1",
      openGeneration: store.openGeneration,
      scopeKey: "node-1:sess-1",
      project: "",
      revision: store.workspaceRevision,
    });

    const comp = mount(RightInspector, {
      target,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab: "workspace",
        hasActiveSession: true,
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    flushSync();
    await vi.waitFor(() => {
      flushSync();
      expect(target.querySelector('[data-testid="work-workspace-card"]')?.textContent).toContain("feat/ux-polish");
    });

    // Header chrome & task badge next to close button, zero native title attrs.
    expect(target.querySelector("#zavod-details")?.getAttribute("aria-label")).toBe("Детали сессии");
    expect(target.querySelector(".zavod-details-heading")?.textContent?.trim()).toBe("Детали сессии");
    const closeBtn = target.querySelector<HTMLButtonElement>('[data-testid="details-close-btn"]')!;
    expect(closeBtn.getAttribute("aria-label")).toBe("Скрыть детали сессии");
    const taskBadge = target.querySelector<HTMLElement>('[data-testid="inspector-task-badge"]')!;
    expect(taskBadge).not.toBeNull();
    expect(taskBadge.textContent?.trim()).toBe("ZVD-404");
    expect(target.querySelectorAll("[title]").length).toBe(0);

    // Russian tabs & section headings.
    const tabLabels = Array.from(target.querySelectorAll('[role="tab"]')).map((el) =>
      el.textContent?.replace(/\s+/g, " ").trim(),
    );
    expect(tabLabels).toEqual(["В работе", "Агенты 2", "Ресурсы"]);
    const sectionTitles = Array.from(
      target.querySelectorAll('[data-testid="workspace-scroll-list"] .zavod-rl-sec-title'),
    ).map((el) => el.textContent?.trim());
    expect(sectionTitles).toEqual(["Проекты", "План", "Активные агенты"]);

    // Plan keeps completed steps uncollapsed and renders blocked steps with higher contrast than cancelled steps.
    const planSteps = target.querySelectorAll<HTMLLIElement>("[data-work-plan-step]");
    expect(planSteps).toHaveLength(3);
    expect(planSteps[0].textContent).toContain("Completed step stays visible");
    const blockedText = planSteps[1].querySelector("span.min-w-0, button.min-w-0")!;
    const cancelledText = planSteps[2].querySelector("span.min-w-0, button.min-w-0")!;
    expect(blockedText.className).toContain("text-[#f3b6ae]");
    expect(blockedText.className).toContain("font-medium");
    expect(cancelledText.className).toContain("line-through");
    expect(cancelledText.className).toContain("text-[#73716a]");

    // Branch metrics keep file count, +N -M, short SHA, and taskRef, with NO redundant 2-color diff mini-bar.
    const branchCard = target.querySelector<HTMLElement>('[data-testid="work-workspace-card"]')!;
    expect(branchCard.textContent).toContain("1 файл");
    expect(branchCard.textContent).toContain("+14");
    expect(branchCard.textContent).toContain("−3");
    expect(branchCard.textContent).toContain("8c12de4");
    expect(branchCard.querySelector(".h-\\[3px\\].w-7")).toBeNull();

    unmount(comp);

    // Subagent tab shows Russian section headings for active and finished runs.
    const subComp = mount(RightInspector, {
      target,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab: "subagent",
        hasActiveSession: true,
        onTabChange: () => {},
        onClose: () => {},
      },
    });
    flushSync();
    const agentTitles = Array.from(
      target.querySelectorAll('[data-testid="agents-list"] .zavod-rl-sec-title'),
    ).map((el) => el.textContent?.trim());
    expect(agentTitles).toEqual(["Активные агенты", "Завершённые агенты"]);

    unmount(subComp);
    inspector.destroy();
  });

  it("omits Codex wait calls from collapsed subagent cards, shows Russian wait caption, and preserves synthetic child launch cards", () => {
    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const repairChild = makeStream({
      id: "child-repair-77114d68",
      role: "subagent",
      parentStreamId: "sess-1:root",
      parentToolCallId: "call-spawn-repair",
      title: "/root/repair1",
      status: "running",
    });
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "message", role: "user", text: "Check tests" }),
      // Child reported via stream event without a direct spawnAgent tool call,
      // followed by a wait tool referencing it and a bare wait tool still running.
      makeEvent(3, { kind: "stream", stream: repairChild }, { streamId: repairChild.id, turnId: "" }),
      makeEvent(4, {
        kind: "tool_call",
        toolCallId: "call-wait-1",
        name: "wait",
        category: "subagent",
        status: "completed",
        summary: "wait",
        childStreamId: repairChild.id,
        rawArguments: JSON.stringify({ receiverThreadIds: [repairChild.id], tool: "wait" }),
      }),
      makeEvent(5, {
        kind: "tool_call",
        toolCallId: "call-wait-2",
        name: "wait",
        category: "subagent",
        status: "running",
        startedAt: "2026-12-08T10:00:05.000Z",
        summary: "wait",
        rawArguments: JSON.stringify({ receiverThreadIds: [], tool: "wait" }),
      }),
    ];

    const turns = projectStreamTurns(events, root.id, { sessionId: "sess-1" });
    expect(turns).toHaveLength(1);

    const comp = mount(TurnCard, {
      target,
      props: {
        turn: turns[0],
        streams: [root, repairChild],
        allEvents: events,
        isActiveTurn: true,
      },
    });
    flushSync();

    // Only the real subagent (/root/repair1) renders as a collapsed subagent card; wait calls do not.
    const subCards = Array.from(
      target.querySelectorAll<HTMLElement>('[data-testid="feed-subagent-card"]'),
    );
    expect(subCards).toHaveLength(1);
    expect(subCards[0].textContent).toContain("/root/repair1");
    expect(subCards[0].textContent).not.toContain("wait");

    // Live series caption for running wait reads "Жду субагентов" instead of "Запускаю wait".
    const activeLabel = target.querySelector('[data-testid="active-series-label"]')?.textContent ?? "";
    expect(activeLabel).toContain("Жду");
    expect(activeLabel).toContain("субагентов");
    expect(activeLabel).not.toContain("Запускаю");

    unmount(comp);
  });
});
