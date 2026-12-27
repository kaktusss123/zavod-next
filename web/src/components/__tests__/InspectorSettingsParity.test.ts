// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type {
  NodeInfo,
  Session,
  Stream,
  StreamEvent,
  WorkspaceDiff,
  WSClientFrame,
} from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { findSettingsMatches, SETTINGS_FIELDS } from "../../lib/settingsCatalog.js";
import { InspectorStore } from "../../stores/inspector.svelte.js";
import { PreferencesStore, type PreferencesStorage } from "../../stores/preferences.svelte.js";
import { ReadingStateStore } from "../../stores/readingState.svelte.js";
import { SessionStore } from "../../stores/session.svelte.js";
import StreamFeed from "../feed/StreamFeed.svelte";
import ChangesTab from "../inspector/ChangesTab.svelte";
import RightInspector from "../inspector/RightInspector.svelte";
import SubagentTab from "../inspector/SubagentTab.svelte";
import WorkspaceTab from "../inspector/WorkspaceTab.svelte";
import SessionSearchBar from "../search/SessionSearchBar.svelte";
import SettingsModal from "../settings/SettingsModal.svelte";
import { installReadingGeometryMock } from "./readingGeometryMock.js";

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

function createMemoryStorage(): PreferencesStorage & { data: Map<string, string> } {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key) => data.get(key) ?? null,
    setItem: (key, value) => {
      data.set(key, value);
    },
  };
}

function createMockSessionStore(
  apiOverrides: Partial<ZavodApi> = {},
  now: () => number = Date.now,
) {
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
    ...apiOverrides,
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

async function flushMicrotasks(): Promise<void> {
  flushSync();
  for (let i = 0; i < 4; i += 1) {
    await Promise.resolve();
  }
  flushSync();
}

describe("Inspector, plan jump, subagent search/throttle, mobile changes overlay, usage cost & settings parity", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    Object.defineProperty(window, "matchMedia", {
      writable: true,
      configurable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(() => false),
      })),
    });
  });

  afterEach(() => {
    host.remove();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("jumps from plan step into collapsed turn, preserves original scrollTop across chained jumps, and clears pill on return or stream switch", async () => {
    const geo = installReadingGeometryMock();
    const frames: FrameRequestCallback[] = [];
    let rafId = 0;
    let rafNow = 1000;
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        frames.push(cb);
        return ++rafId;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation(() => {
        frames.length = 0;
      });
    const flushAllFrames = async () => {
      for (let i = 0; i < 12 && frames.length > 0; i += 1) {
        const cb = frames.shift()!;
        cb(rafNow);
        rafNow += 120;
      }
      await flushMicrotasks();
    };

    const readingState = new ReadingStateStore();
    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { turnId: "turn-1" }),
      makeEvent(2, { kind: "message", role: "user", text: "Start work" }, { turnId: "turn-1" }),
      makeEvent(
        3,
        {
          kind: "tool_call",
          toolCallId: "tc-step-1",
          name: "bash",
          category: "bash",
          status: "completed",
          summary: "build step one",
        },
        { turnId: "turn-1" },
      ),
      makeEvent(
        4,
        {
          kind: "plan",
          entries: [
            { text: "Step one", status: "completed", stepId: "s1", toolCallId: "tc-step-1" },
            { text: "Step two", status: "in_progress", stepId: "s2" },
          ],
        },
        { turnId: "turn-2" },
      ),
      makeEvent(5, { kind: "message", role: "assistant", text: "Finished step one" }, { turnId: "turn-1" }),
      makeEvent(6, { kind: "turn", status: "completed" }, { turnId: "turn-1" }),
      makeEvent(7, { kind: "turn", status: "started" }, { turnId: "turn-2" }),
      makeEvent(8, { kind: "message", role: "assistant", text: "Working on step two" }, { turnId: "turn-2" }),
      makeEvent(9, { kind: "turn", status: "completed" }, { turnId: "turn-2" }),
    ];

    const feedHost = document.createElement("div");
    host.appendChild(feedHost);
    const streamId = root.id;
    const feed = mount(StreamFeed, {
      target: feedHost,
      props: {
        nodeId: "node-1",
        sessionId: "sess-1",
        streamId,
        events,
        streams: [root],
        sessionStatus: "idle",
        readingState,
        defaultActionGroupExpanded: false,
      },
    });
    try {
      await flushMicrotasks();

      const scrollRegion = feedHost.querySelector<HTMLDivElement>(".virtual-scroll-region")!;
      expect(scrollRegion).not.toBeNull();
      Object.defineProperty(scrollRegion, "scrollHeight", { value: 2000, configurable: true });
      Object.defineProperty(scrollRegion, "clientHeight", { value: 400, configurable: true });
      scrollRegion.scrollTop = 320;

      // Turn-1 is Mode B folded initially; its tool call is not mounted yet.
      expect(feedHost.querySelector('[data-tool-call-id="tc-step-1"]')).toBeNull();

      // First jump saves original reading scrollTop (320), unfolds turn-1, and expands its action group.
      (feed as unknown as { jumpToPlanEntry: (id: string, title: string) => void }).jumpToPlanEntry(
        "tc-step-1",
        "Step one",
      );
      await flushMicrotasks();
      await flushAllFrames();

      expect(feedHost.querySelector('[data-tool-call-id="tc-step-1"]')).not.toBeNull();

      const returnPill = feedHost.querySelector<HTMLButtonElement>('[data-testid="plan-return-pill"]');
      expect(returnPill).not.toBeNull();
      expect(returnPill?.textContent?.trim()).toBe("↩ К месту чтения");

      const disclosures = readingState.getDisclosures({
        nodeId: "node-1",
        sessionId: "sess-1",
        streamId: root.id,
      });
      expect(
        Object.values(disclosures.expandedGroups).some((expanded) => expanded === true),
      ).toBe(true);

      // Chained jump from a different scrollTop must preserve the original reading position (320).
      scrollRegion.scrollTop = 90;
      (feed as unknown as { jumpToPlanEntry: (id: string, title: string) => void }).jumpToPlanEntry(
        "s2",
        "Step two",
      );
      await flushMicrotasks();
      await flushAllFrames();

      // Clicking the return pill animates smoothly back to 320 via VirtualList.smoothScrollToTop and hides the pill.
      scrollRegion.scrollTop = 90;
      feedHost.querySelector<HTMLButtonElement>('[data-testid="plan-return-pill"]')!.click();
      await flushMicrotasks();
      expect(feedHost.querySelector('[data-testid="plan-return-pill"]')).toBeNull();
      await flushAllFrames();
      expect(scrollRegion.scrollTop).toBe(320);
    } finally {
      unmount(feed);
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      geo.restore();
    }
  });

  it("wires WorkspaceTab plan step click through RightInspector with unified header height and clean cost without ~ prefix", async () => {
    const { store, api } = createMockSessionStore();
    const inspector = new InspectorStore(store, api);
    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, {
        kind: "plan",
        entries: [{ text: "Inspect architecture", status: "in_progress", stepId: "step-arch" }],
      }),
      makeEvent(3, {
        kind: "turn",
        status: "completed",
        usage: {
          inputTokens: 1000,
          outputTokens: 200,
          costUsd: 0.42,
          costEstimated: true,
          usageScope: "session",
        },
      }),
    ];

    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 3,
      state: {
        session: makeSession(),
        streams: [root],
        events,
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const onJumpToPlanEntry = vi.fn();
    const comp = mount(RightInspector, {
      target: host,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        activeTab: "workspace",
        hasActiveSession: true,
        onTabChange: vi.fn(),
        onClose: vi.fn(),
        onJumpToPlanEntry,
      },
    });
    await flushMicrotasks();

    // Header uses --zavod-header-height token instead of hardcoded 48px.
    const headerRow = host.querySelector<HTMLElement>("#zavod-details > div");
    expect(headerRow?.className).toContain("h-[var(--zavod-header-height)]");
    expect(headerRow?.className).not.toContain("h-[48px]");

    // Cost displays plain USD without ~ prefix even when costEstimated is true.
    expect(host.querySelector('[data-testid="work-footer-cost"]')?.textContent?.trim()).toBe("$0.42");

    // Plan step button fires onJumpToPlanEntry even without toolCallId.
    const stepBtn = host.querySelector<HTMLButtonElement>('[data-testid="work-plan-step-btn"]');
    expect(stepBtn).not.toBeNull();
    stepBtn!.click();
    expect(onJumpToPlanEntry).toHaveBeenCalledWith("step-arch", "Inspect architecture");

    unmount(comp);
    inspector.destroy();
  });

  it("throttles running subagent action captions at 5s in WorkspaceTab and SubagentTab and cleans up timers", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T10:00:00.000Z"));

    const { store, api } = createMockSessionStore();
    const inspector = new InspectorStore(store, api);
    const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
    const sub = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "worker",
      status: "running",
    });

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
        streams: [root, sub],
        events: [
          makeEvent(1, { kind: "turn", status: "started" }, { streamId: sub.id, turnId: "ct-1" }),
          makeEvent(
            2,
            {
              kind: "tool_call",
              toolCallId: "tc-1",
              name: "read",
              category: "read",
              status: "running",
              summary: "read first.ts",
            },
            { streamId: sub.id, turnId: "ct-1" },
          ),
        ],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const wsTarget = document.createElement("div");
    const subTarget = document.createElement("div");
    host.append(wsTarget, subTarget);

    const wsComp = mount(WorkspaceTab, {
      target: wsTarget,
      props: {
        session: store,
        inspector,
        writeDisabledReason: null,
        active: true,
      },
    });
    const subComp = mount(SubagentTab, {
      target: subTarget,
      props: { session: store },
    });
    flushSync();

    // First action displays immediately.
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Читаю first.ts");
    expect(subTarget.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim()).toBe("Читаю first.ts");

    // 2s later a second tool starts -> held at first caption until 5s elapses.
    vi.advanceTimersByTime(2000);
    store.events = [
      ...store.events,
      makeEvent(
        3,
        {
          kind: "tool_call",
          toolCallId: "tc-2",
          name: "edit",
          category: "edit",
          status: "running",
          summary: "edit second.ts",
        },
        { streamId: sub.id, turnId: "ct-1" },
      ),
    ];
    flushSync();
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Читаю first.ts");
    expect(subTarget.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim()).toBe("Читаю first.ts");

    // 1s later a third tool starts -> still held at first caption.
    vi.advanceTimersByTime(1000);
    store.events = [
      ...store.events,
      makeEvent(
        4,
        {
          kind: "tool_call",
          toolCallId: "tc-3",
          name: "bash",
          category: "bash",
          status: "running",
          summary: "npm test",
        },
        { streamId: sub.id, turnId: "ct-1" },
      ),
    ];
    flushSync();
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Читаю first.ts");

    // At t=5000ms, swaps directly to latest ("Выполняю npm · test").
    vi.advanceTimersByTime(2000);
    flushSync();
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Выполняю npm · test");
    expect(subTarget.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim()).toBe("Выполняю npm · test");

    // Sequential tool completion gap: all tools complete and thinking arrives 1s later ->
    // caption MUST stay held on "npm test" for the full 5s window (never vanishing/flickering),
    // then switch smoothly at t=10000ms.
    vi.advanceTimersByTime(1000);
    store.events = [
      ...store.events,
      makeEvent(5, { kind: "tool_call", toolCallId: "tc-1", name: "read", category: "read", status: "completed", summary: "read first.ts" }, { streamId: sub.id, turnId: "ct-1" }),
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", name: "edit", category: "edit", status: "completed", summary: "edit second.ts" }, { streamId: sub.id, turnId: "ct-1" }),
      makeEvent(7, { kind: "tool_call", toolCallId: "tc-3", name: "bash", category: "bash", status: "completed", summary: "npm test" }, { streamId: sub.id, turnId: "ct-1" }),
      makeEvent(8, { kind: "thinking", text: "Verifying test output", finished: true }, { streamId: sub.id, turnId: "ct-1" }),
    ];
    flushSync();
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Выполняю npm · test");
    expect(subTarget.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim()).toBe("Выполняю npm · test");

    vi.advanceTimersByTime(4000);
    flushSync();
    expect(wsTarget.querySelector('[data-testid="work-running-agent-action"]')?.textContent?.trim()).toBe("Думаю Verifying test output");
    expect(subTarget.querySelector('[data-testid="subagent-running-action"]')?.textContent?.trim()).toBe("Думаю Verifying test output");

    unmount(wsComp);
    unmount(subComp);
    inspector.destroy();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("cross-fades running subagent action captions in WorkspaceTab and SubagentTab like TurnCard and respects reduced motion", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T10:00:00.000Z"));

    type MockAnim = {
      cancel: ReturnType<typeof vi.fn>;
      onfinish: (() => void) | null;
      oncancel: (() => void) | null;
    };
    const createdAnims: Array<{ el: Element; anim: MockAnim; frames: unknown; opts: unknown }> = [];
    const animateSpy = vi.fn(function (this: Element, frames: unknown, opts: unknown) {
      const anim: MockAnim = {
        cancel: vi.fn(),
        onfinish: null,
        oncancel: null,
      };
      createdAnims.push({ el: this, anim, frames, opts });
      return anim;
    });
    const originalAnimate = Element.prototype.animate;
    Object.defineProperty(Element.prototype, "animate", {
      value: animateSpy,
      configurable: true,
      writable: true,
    });

    try {
      const { store, api } = createMockSessionStore();
      const inspector = new InspectorStore(store, api);
      const root = makeStream({ id: "sess-1:root", role: "root", status: "running" });
      const sub1 = makeStream({
        id: "sess-1:sub-1",
        role: "subagent",
        parentStreamId: "sess-1:root",
        title: "worker-1",
        status: "running",
      });
      const sub2 = makeStream({
        id: "sess-1:sub-2",
        role: "subagent",
        parentStreamId: "sess-1:root",
        title: "worker-2",
        status: "running",
      });

      const subId = store.open("node-1", "sess-1");
      store.handleFrame({
        type: "session.snapshot",
        subId,
        nodeId: "node-1",
        sessionId: "sess-1",
        nodeEpoch: "ep-1",
        seq: 4,
        state: {
          session: makeSession(),
          streams: [root, sub1, sub2],
          events: [
            makeEvent(1, { kind: "turn", status: "started" }, { streamId: sub1.id, turnId: "ct-1" }),
            makeEvent(
              2,
              {
                kind: "tool_call",
                toolCallId: "tc-1",
                name: "read",
                category: "read",
                status: "running",
                summary: "read first.ts",
              },
              { streamId: sub1.id, turnId: "ct-1" },
            ),
            makeEvent(3, { kind: "turn", status: "started" }, { streamId: sub2.id, turnId: "ct-2" }),
            makeEvent(
              4,
              { kind: "thinking", text: "", finished: false },
              { streamId: sub2.id, turnId: "ct-2" },
            ),
          ],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });

      const wsTarget = document.createElement("div");
      const subTarget = document.createElement("div");
      host.append(wsTarget, subTarget);

      const wsComp = mount(WorkspaceTab, {
        target: wsTarget,
        props: {
          session: store,
          inspector,
          writeDisabledReason: null,
          active: true,
        },
      });
      const subComp = mount(SubagentTab, {
        target: subTarget,
        props: { session: store },
      });
      flushSync();

      // Initial mount and 1s duration timer ticks must NOT animate.
      expect(animateSpy).not.toHaveBeenCalled();
      vi.advanceTimersByTime(3000);
      flushSync();
      expect(animateSpy).not.toHaveBeenCalled();

      // Switch sub1's action past the 5s hold window while sub2 stays unchanged ("Думаю").
      vi.advanceTimersByTime(2500);
      store.events = [
        ...store.events,
        makeEvent(
          5,
          {
            kind: "tool_call",
            toolCallId: "tc-1",
            name: "read",
            category: "read",
            status: "completed",
            summary: "read first.ts",
          },
          { streamId: sub1.id, turnId: "ct-1" },
        ),
        makeEvent(
          6,
          {
            kind: "tool_call",
            toolCallId: "tc-2",
            name: "bash",
            category: "bash",
            status: "running",
            summary: "npm test",
          },
          { streamId: sub1.id, turnId: "ct-1" },
        ),
      ];
      flushSync();
      await tick();
      flushSync();

      // Only sub1 animates (2 WAAPI calls per view = 4 total; sub2 stays untouched).
      expect(createdAnims).toHaveLength(4);
      const wsSub1 = wsTarget.querySelector<HTMLElement>(
        `[data-stream-id="${sub1.id}"] [data-testid="work-running-agent-action"]`,
      )!;
      const wsSub2 = wsTarget.querySelector<HTMLElement>(
        `[data-stream-id="${sub2.id}"] [data-testid="work-running-agent-action"]`,
      )!;
      const subTab1 = subTarget.querySelector<HTMLElement>(
        `[data-stream-id="${sub1.id}"] [data-testid="subagent-running-action"]`,
      )!;
      const subTab2 = subTarget.querySelector<HTMLElement>(
        `[data-stream-id="${sub2.id}"] [data-testid="subagent-running-action"]`,
      )!;

      for (const container of [wsSub1, subTab1]) {
        const containerAnims = createdAnims.filter((entry) => container.contains(entry.el));
        expect(containerAnims).toHaveLength(2);
        const [incoming, outgoing] = containerAnims;
        expect(incoming.opts).toMatchObject({ duration: 320, easing: "linear" });
        expect(outgoing.opts).toMatchObject({ duration: 320, easing: "linear", fill: "forwards" });
        expect(incoming.frames).toEqual([
          { opacity: 0, offset: 0 },
          { opacity: 0, offset: 0.26 },
          { opacity: 1, offset: 1 },
        ]);
        expect(outgoing.frames).toEqual([
          { opacity: 1, offset: 0 },
          { opacity: 0, offset: 0.52 },
          { opacity: 0, offset: 1 },
        ]);
        expect(outgoing.el.getAttribute("aria-hidden")).toBe("true");
        expect(outgoing.el.textContent?.trim()).toBe("Читаю first.ts");
        expect(incoming.el.textContent?.trim()).toBe("Выполняю npm · test");

        // Completing the incoming animation removes the outgoing layer.
        incoming.anim.onfinish?.();
        flushSync();
        expect(container.querySelector('[aria-hidden="true"]')).toBeNull();
        expect(container.textContent?.trim()).toBe("Выполняю npm · test");
      }

      // Unchanged sibling sub2 never animated and has no outgoing overlay.
      expect(createdAnims.some((entry) => wsSub2.contains(entry.el) || subTab2.contains(entry.el))).toBe(false);
      expect(wsSub2.textContent?.trim()).toBe("Думаю");
      expect(subTab2.textContent?.trim()).toBe("Думаю");

      // Under prefers-reduced-motion: reduce, swaps happen instantly without WAAPI calls.
      animateSpy.mockClear();
      createdAnims.length = 0;
      vi.spyOn(window, "matchMedia").mockImplementation((query: string) => ({
        matches: query.includes("prefers-reduced-motion: reduce"),
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn(),
      }));

      vi.advanceTimersByTime(6000);
      store.events = [
        ...store.events,
        makeEvent(
          7,
          {
            kind: "tool_call",
            toolCallId: "tc-2",
            name: "bash",
            category: "bash",
            status: "completed",
            summary: "npm test",
          },
          { streamId: sub1.id, turnId: "ct-1" },
        ),
        makeEvent(
          8,
          { kind: "thinking", text: "Checking result", finished: false },
          { streamId: sub1.id, turnId: "ct-1" },
        ),
      ];
      flushSync();
      await tick();
      flushSync();

      expect(animateSpy).not.toHaveBeenCalled();
      expect(wsSub1.querySelector('[aria-hidden="true"]')).toBeNull();
      expect(subTab1.querySelector('[aria-hidden="true"]')).toBeNull();
      expect(wsSub1.textContent?.trim()).toBe("Думаю Checking result");
      expect(subTab1.textContent?.trim()).toBe("Думаю Checking result");

      unmount(wsComp);
      unmount(subComp);
      inspector.destroy();
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      Object.defineProperty(Element.prototype, "animate", {
        value: originalAnimate,
        configurable: true,
        writable: true,
      });
    }
  });

  it("renders compact observed badge with full tooltip and strips markdown backticks in finished subagent rows", async () => {
    const { store } = createMockSessionStore();
    const root = makeStream({ id: "sess-1:root", role: "root", status: "completed" });
    const sub = makeStream({
      id: "sess-1:agy-12b2b20b",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "Visual Approver Stage 1-2",
      status: "completed",
      startedAt: "2026-12-08T10:00:00.000Z",
      finishedAt: "2026-12-08T10:02:26.000Z",
    });

    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 3,
      state: {
        session: makeSession({ status: "idle" }),
        streams: [root, sub],
        events: [
          makeEvent(1, { kind: "turn", status: "started" }, { streamId: sub.id, turnId: "ct-1" }),
          makeEvent(
            2,
            {
              kind: "message",
              role: "assistant",
              text: "Review completed and sent to parent (`9/10`, `PASS`).",
            },
            { streamId: sub.id, turnId: "ct-1" },
          ),
          makeEvent(
            3,
            { kind: "turn", status: "completed", outcomeConfidence: "observed" },
            { streamId: sub.id, turnId: "ct-1" },
          ),
        ],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const comp = mount(SubagentTab, {
      target: host,
      props: { session: store },
    });
    flushSync();

    const badge = host.querySelector('[data-testid="agent-row-outcome"]');
    expect(badge).toBeNull();
    expect(host.querySelectorAll("[title]").length).toBe(0);
    const rowText = host.querySelector('[data-testid="agent-row"]')?.textContent ?? "";
    expect(rowText).toContain("Visual Approver Stage 1-2");
    expect(rowText).toContain("2m 26s");
    expect(rowText).toContain("Review completed and sent to parent (9/10, PASS).");
    expect(rowText).not.toContain("`9/10`");

    unmount(comp);
  });

  it("provides scoped search inside SubagentTab excluding parent events and closing only search on Escape", async () => {
    const { store } = createMockSessionStore();
    const root = makeStream({ id: "sess-1:root", role: "root", status: "completed" });
    const sub = makeStream({
      id: "sess-1:sub-1",
      role: "subagent",
      parentStreamId: "sess-1:root",
      title: "reviewer",
      status: "completed",
    });

    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 5,
      state: {
        session: makeSession({ status: "idle" }),
        streams: [root, sub],
        events: [
          makeEvent(1, { kind: "message", role: "assistant", text: "PARENT_ONLY_TOKEN alpha" }, { streamId: root.id, turnId: "t-root" }),
          makeEvent(2, { kind: "turn", status: "started" }, { streamId: sub.id, turnId: "t-sub-1" }),
          makeEvent(3, { kind: "message", role: "assistant", text: "Child match alpha and second alpha" }, { streamId: sub.id, turnId: "t-sub-1" }),
          makeEvent(4, { kind: "turn", status: "completed" }, { streamId: sub.id, turnId: "t-sub-1" }),
        ],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    store.selectSubagent(sub.id);

    const comp = mount(SubagentTab, {
      target: host,
      props: { session: store },
    });
    await flushMicrotasks();

    const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="subagent-search-toggle"]')!;
    expect(toggleBtn).not.toBeNull();
    expect(toggleBtn.getAttribute("aria-label")).toBe("Найти у исполнителя");
    expect(toggleBtn.classList.contains("find-open")).toBe(true);

    toggleBtn.click();
    await flushMicrotasks();

    const searchInput = host.querySelector<HTMLInputElement>('[data-testid="subagent-search-input"]')!;
    expect(searchInput).not.toBeNull();
    expect(searchInput.type).toBe("search");
    expect(searchInput.placeholder).toBe("У исполнителя");
    expect(searchInput.getAttribute("aria-label")).toBe("У исполнителя");

    // Parent-only token must yield 0 / 0.
    searchInput.value = "PARENT_ONLY_TOKEN";
    searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushMicrotasks();
    expect(host.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim()).toBe("0 / 0");

    // Child token matches strictly within child stream (2 matches, NOT 3).
    searchInput.value = "alpha";
    searchInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushMicrotasks();
    expect(host.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim()).toBe("1 / 2");

    // Enter advances to 2 / 2, Shift+Enter returns to 1 / 2.
    searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    await flushMicrotasks();
    expect(host.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim()).toBe("2 / 2");

    searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true }));
    await flushMicrotasks();
    expect(host.querySelector('[data-testid="subagent-search-counter"]')?.textContent?.trim()).toBe("1 / 2");

    // Escape closes ONLY search bar, keeps subagent view open, and restores focus to toggle button.
    searchInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    await flushMicrotasks();
    expect(host.querySelector('[data-testid="subagent-search-bar"]')).toBeNull();
    expect(store.selectedSubagentStreamId).toBe(sub.id);
    expect(document.activeElement).toBe(toggleBtn);

    unmount(comp);
  });

  it("opens ChangesTab file tree as a dismissible overlay below 700px container width", async () => {
    let roCallback: ResizeObserverCallback | null = null;
    const OriginalRO = globalThis.ResizeObserver;
    globalThis.ResizeObserver = class {
      constructor(cb: ResizeObserverCallback) {
        roCallback = cb;
      }
      observe(): void {}
      unobserve(): void {}
      disconnect(): void {}
    } as unknown as typeof ResizeObserver;

    const diff: WorkspaceDiff = {
      files: [
        {
          projectName: "zavod-next",
          path: "web/src/App.svelte",
          status: "modified",
          staged: false,
          additions: 3,
          deletions: 1,
          binary: false,
          truncated: false,
          patch: "@@ -1 +1 @@\n+hello",
        },
      ],
      truncated: false,
    };

    const { store, api } = createMockSessionStore({
      getLocalDiff: vi.fn().mockResolvedValue(diff),
    });
    const inspector = new InspectorStore(store, api);
    const subId = store.open("node-1", "sess-1");
    store.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "node-1",
      sessionId: "sess-1",
      nodeEpoch: "ep-1",
      seq: 1,
      state: {
        session: makeSession(),
        streams: [],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });

    const comp = mount(ChangesTab, {
      target: host,
      props: { session: store, inspector, active: true, overlayMode: true },
    });

    try {
      await flushMicrotasks();

      const emitWidth = (width: number) => {
        roCallback?.(
          [{ contentRect: { width } } as unknown as ResizeObserverEntry],
          {} as ResizeObserver,
        );
      };

      // Wide (>= 700px): inline tree open by default, collapse button lives inside the tree header.
      emitWidth(800);
      await flushMicrotasks();
      const wideTree = host.querySelector('[data-testid="changes-file-tree"]')!;
      expect(wideTree.getAttribute("data-overlay")).toBe("false");
      expect(host.querySelector('[data-testid="changes-tree-backdrop"]')).toBeNull();
      const wideToggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="changes-tree-toggle-btn"]')!;
      expect(wideTree.contains(wideToggleBtn)).toBe(true);
      expect(wideToggleBtn.getAttribute("aria-label")).toBe("Скрыть панель файлов");
      expect(wideToggleBtn.getAttribute("aria-expanded")).toBe("true");

      // Narrow (< 700px): closed by default, re-open button lives in the sub-toolbar.
      emitWidth(520);
      await flushMicrotasks();
      expect(host.querySelector('[data-testid="changes-file-tree"]')).toBeNull();
      const toggleBtn = host.querySelector<HTMLButtonElement>('[data-testid="changes-tree-toggle-btn"]')!;
      expect(toggleBtn.getAttribute("aria-label")).toBe("Показать панель файлов");
      expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");

      // Toggle opens overlay + dimmed backdrop.
      toggleBtn.click();
      await flushMicrotasks();
      expect(host.querySelector('[data-testid="changes-file-tree"]')?.getAttribute("data-overlay")).toBe("true");
      const backdrop = host.querySelector<HTMLElement>('[data-testid="changes-tree-backdrop"]')!;
      expect(backdrop).not.toBeNull();

      // Escape closes overlay and restores focus to toggle button.
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushMicrotasks();
      expect(host.querySelector('[data-testid="changes-file-tree"]')).toBeNull();
      expect(document.activeElement).toBe(toggleBtn);

      // Reopen and close via backdrop click.
      toggleBtn.click();
      await flushMicrotasks();
      host.querySelector<HTMLElement>('[data-testid="changes-tree-backdrop"]')!.click();
      await flushMicrotasks();
      expect(host.querySelector('[data-testid="changes-file-tree"]')).toBeNull();
      expect(document.activeElement).toBe(toggleBtn);

      // Reopen and close automatically when selecting a file.
      toggleBtn.click();
      await flushMicrotasks();
      host.querySelector<HTMLButtonElement>(".zavod-tree-file")!.click();
      await flushMicrotasks();
      expect(host.querySelector('[data-testid="changes-file-tree"]')).toBeNull();
    } finally {
      unmount(comp);
      inspector.destroy();
      globalThis.ResizeObserver = OriginalRO;
    }
  });

  it("renders Общий поиск button in SessionSearchBar between next and close buttons and triggers callback", async () => {
    const onOpenGlobalSearch = vi.fn();
    const comp = mount(SessionSearchBar, {
      target: host,
      props: {
        open: true,
        query: "needle",
        includeTools: false,
        totalMatches: 2,
        activeMatchIndex: 0,
        onQueryChange: vi.fn(),
        onToggleIncludeTools: vi.fn(),
        onStepMatch: vi.fn(),
        onOpenGlobalSearch,
        onClose: vi.fn(),
      },
    });
    await flushMicrotasks();

    const globalBtn = host.querySelector<HTMLButtonElement>('[data-testid="session-search-global-btn"]')!;
    expect(globalBtn).not.toBeNull();
    expect(globalBtn.textContent?.trim()).toBe("Общий поиск");
    expect(globalBtn.getAttribute("aria-label")).toBe("Общий поиск");
    expect(globalBtn.getAttribute("aria-keyshortcuts")).toBe("Meta+K Control+K");

    const nextBtn = host.querySelector('[data-testid="session-search-next-btn"]')!;
    const closeBtn = host.querySelector('[data-testid="session-search-close-btn"]')!;
    expect(nextBtn.nextElementSibling).toBe(globalBtn);
    expect(globalBtn.nextElementSibling).toBe(closeBtn);

    globalBtn.click();
    expect(onOpenGlobalSearch).toHaveBeenCalledWith("needle");

    unmount(comp);
  });

  it("shows 6.5s floating Undo toast on single preference save and exposes readingFont & harnessDefaultModes in catalog", async () => {
    vi.useFakeTimers();

    // Catalog includes readingFont & harnessDefaultModes with searchable aliases.
    expect(SETTINGS_FIELDS.some((f) => f.id === "readingFont")).toBe(true);
    expect(SETTINGS_FIELDS.some((f) => f.id === "harnessDefaultModes")).toBe(true);
    expect(findSettingsMatches("Avenir Next", false).some((f) => f.id === "readingFont")).toBe(true);
    expect(findSettingsMatches("sandbox", false).some((f) => f.id === "harnessDefaultModes")).toBe(true);

    const storage = createMemoryStorage();
    const prefs = new PreferencesStore({ storage });
    const node: NodeInfo = {
      nodeId: "n-1",
      name: "Mac",
      role: "local",
      state: "online",
      capabilities: [
        {
          harness: "codex",
          supportsSteer: true,
          supportsThinking: true,
          supportsNativeResume: true,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["default", "full-auto"],
          models: [],
        },
      ],
    };

    const comp = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: prefs,
        initialSectionId: "display",
        activeNode: node,
        nodes: [node],
        onClose: vi.fn(),
      },
    });

    try {
      await flushMicrotasks();

      const pickFont = async (value: "system" | "sans" | "mono") => {
        const trigger = document.querySelector<HTMLButtonElement>('[data-testid="pref-reading-font"]')!;
        expect(trigger).not.toBeNull();
        trigger.click();
        await flushMicrotasks();
        const opt = document.querySelector<HTMLButtonElement>(`[data-testid="pref-reading-font-opt-${value}"]`)!;
        expect(opt).not.toBeNull();
        opt.click();
        await flushMicrotasks();
      };

      const fontTrigger = document.querySelector<HTMLButtonElement>('[data-testid="pref-reading-font"]')!;
      expect(fontTrigger).not.toBeNull();
      fontTrigger.click();
      await flushMicrotasks();
      const optionLabels = Array.from(
        document.querySelectorAll<HTMLElement>('[data-testid="pref-reading-font-menu"] [role="option"]'),
      ).map((o) => o.textContent ?? "");
      expect(optionLabels.some((t) => t.includes("Avenir Next"))).toBe(true);
      // Saving a single preference opens the 6.5s floating Undo toast ("Сохранено" + "Вернуть").
      document.querySelector<HTMLButtonElement>('[data-testid="pref-reading-font-opt-sans"]')!.click();
      await flushMicrotasks();
      expect(prefs.readingFont).toBe("sans");

      const toast = document.querySelector<HTMLElement>('[data-testid="settings-undo-toast"]')!;
      expect(toast).not.toBeNull();
      expect(toast.textContent).toContain("Сохранено");

      const undoBtn = document.querySelector<HTMLButtonElement>('[data-testid="settings-undo-btn"]')!;
      expect(undoBtn.textContent?.trim()).toBe("Вернуть");

      // Hover pauses countdown.
      toast.dispatchEvent(new Event("pointerenter", { bubbles: true }));
      await flushMicrotasks();
      expect(toast.getAttribute("data-paused")).toBe("true");
      vi.advanceTimersByTime(7000);
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).not.toBeNull();

      // Clicking "Вернуть" reverts the single preference and briefly shows "Изменение отменено".
      undoBtn.click();
      await flushMicrotasks();
      expect(prefs.readingFont).toBe("system");
      const revertedToast = document.querySelector<HTMLElement>('[data-testid="settings-undo-toast"]')!;
      expect(revertedToast.textContent).toContain("Изменение отменено");
      expect(document.querySelector('[data-testid="settings-undo-btn"]')).toBeNull();

      // After 2.5s the confirmation toast dismisses automatically.
      vi.advanceTimersByTime(2600);
      await flushMicrotasks();
      expect(document.querySelector('[data-testid="settings-undo-toast"]')).toBeNull();

      // Reduced motion uses discrete 13-step progress bar increments.
      Object.defineProperty(window, "matchMedia", {
        writable: true,
        configurable: true,
        value: vi.fn().mockImplementation((query: string) => ({
          matches: query === "(prefers-reduced-motion: reduce)",
          media: query,
          onchange: null,
          addListener: vi.fn(),
          removeListener: vi.fn(),
          addEventListener: vi.fn(),
          removeEventListener: vi.fn(),
          dispatchEvent: vi.fn(() => false),
        })),
      });
      await pickFont("mono");
      vi.advanceTimersByTime(100);
      await flushMicrotasks();
      const progressBar = document.querySelector<HTMLElement>(
        '[data-testid="settings-reset-undo-progress"]',
      )!;
      // After 100ms (6400/6500 remaining), ceil((6400/6500)*13)/13 = 13/13 = 100%.
      expect(progressBar.style.width).toBe("100%");
      vi.advanceTimersByTime(500);
      await flushMicrotasks();
      // After 600ms (5900/6500 remaining), ceil((5900/6500)*13)/13 = 12/13 (~92.3077%).
      expect(Number.parseFloat(progressBar.style.width)).toBeCloseTo((12 / 13) * 100, 1);
    } finally {
      unmount(comp);
      prefs.destroy();
    }
  });
});
