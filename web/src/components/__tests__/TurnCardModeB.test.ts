// @vitest-environment jsdom
import { Lexer } from "marked";
import { flushSync, mount, tick, unmount } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { StreamEvent } from "../../gen/client.js";
import { formatMessageTime } from "../../lib/deliveryPresentation.js";
import { renderMarkdown } from "../../lib/markdown.js";
import { selectActiveSeriesEntry } from "../../lib/toolPresentation.js";
import {
  projectStreamTurns,
  type XRayPlan,
  type XRayTurn,
} from "../../lib/xray.js";
import { ReadingStateStore } from "../../stores/readingState.svelte.js";
import { searchSessionTurns } from "../../lib/sessionSearch.js";
import FeedPlanStrip from "../feed/FeedPlanStrip.svelte";
import StreamFeed from "../feed/StreamFeed.svelte";
import TurnCard from "../feed/TurnCard.svelte";
import TurnSettingsDivider from "../feed/TurnSettingsDivider.svelte";
import { installReadingGeometryMock } from "./readingGeometryMock.js";
import { makeStream, makeEvent } from "../../__tests__/streamFixtures.js";

function makePlan(
  entries: Array<{ text: string; status: string }>,
  overrides: Partial<XRayPlan> = {},
): XRayPlan {
  const mapped = entries.map((e, index) => ({
    index,
    text: e.text,
    status: e.status as XRayPlan["entries"][number]["status"],
  }));
  const completedCount = mapped.filter((e) => e.status === "completed").length;
  const cancelledCount = mapped.filter((e) => e.status === "cancelled").length;
  const inProgressEntry =
    mapped.find((e) => e.status === "in_progress") ?? null;
  return {
    streamId: "sess-1:root",
    seq: 1,
    updatedAt: "2026-12-08T10:00:00.000Z",
    entries: mapped,
    totalCount: mapped.length,
    completedCount,
    cancelledCount,
    closedCount: completedCount + cancelledCount,
    inProgressEntry,
    isFromPreviousTurn: false,
    ...overrides,
  };
}

describe("TurnCard assistant tools, dimming, Mode B fold, parallel series, TurnSettingsDivider tooltips, and FeedPlanStrip", () => {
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

  it("keeps the node's elapsed seconds on a steady cadence through tool output updates", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-27T14:42:51.159Z"));
    const tool = {
      kind: "tool_call", toolCallId: "test", name: "bash", category: "bash",
      status: "running", startedAt: "2026-12-27T14:37:39.159Z", summary: "sh test",
    } as const;
    const events = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, tool),
    ];
    const project = () => projectStreamTurns(events, "sess-1:root")[0];
    const state = new SvelteMap([["turn", project()]]);
    const comp = mount(TurnCard, {
      target,
      props: {
        get turn() { return state.get("turn")!; },
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: true,
        serverTimeOffsetMs: -246_000,
        defaultActionGroupExpanded: true,
      },
    });
    const expectClocks = (expected: string | undefined) => {
      flushSync();
      for (const id of ["active-series-clock", "tool-elapsed-clock"]) {
        expect(target.querySelector(`[data-testid="${id}"]`)?.textContent?.trim()).toBe(expected);
      }
    };
    expectClocks("1:06");
    for (let second = 7; second <= 9; second++) {
      vi.advanceTimersByTime(999);
      events.push(makeEvent(events.length + 1, { ...tool, output: String(second) }));
      state.set("turn", project());
      expectClocks(`1:0${second - 1}`);
      vi.advanceTimersByTime(1);
      expectClocks(`1:0${second}`);
    }
    events.push(makeEvent(events.length + 1, { ...tool, status: "completed" }));
    state.set("turn", project());
    expectClocks(undefined);
    await unmount(comp);
  });

  it.each(["completed", "interrupted"] as const)("caches only the final Markdown when a turn is %s", async (status) => {
    const prefix = `**partial ${status}** <img src="https://example.com/image">`;
    const events = [
      makeEvent(1, { kind: "message", role: "assistant", delta: true, text: prefix }),
    ];
    const state = new SvelteMap([["turn", projectStreamTurns(events, "sess-1:root")[0]]]);
    const comp = mount(TurnCard, {
      target,
      props: {
        get turn() { return state.get("turn")!; },
        streams: [makeStream()],
        allEvents: events,
      },
    });
    flushSync();
    expect(target.querySelector(".markdown-body strong")?.textContent).toBe(`partial ${status}`);
    expect(target.querySelector("img")).toBeNull();

    events.push(makeEvent(2, { kind: "message", role: "assistant", delta: true, text: " tail" }));
    state.set("turn", projectStreamTurns(events, "sess-1:root")[0]);
    flushSync();
    expect(target.querySelector(".markdown-body")?.textContent).toContain("tail");
    events.push(makeEvent(3, { kind: "turn", status }));
    state.set("turn", projectStreamTurns(events, "sess-1:root")[0]);
    flushSync();
    await unmount(comp);

    // Reopening the finished answer hits the cache, but its old prefix must be parsed.
    const parse = vi.spyOn(Lexer.prototype, "lex");
    expect(renderMarkdown(prefix + " tail")).toContain("tail");
    expect(parse).not.toHaveBeenCalled();
    expect(renderMarkdown(prefix)).not.toContain("<img");
    expect(parse).toHaveBeenCalled();
  });

  it("renders assistant copy button with HH:MM timestamp to its right, handles copy success/error, and omits invalid timestamps", async () => {
    const writeText = vi
      .fn<(text: string) => Promise<void>>()
      .mockResolvedValueOnce(undefined)
      .mockRejectedValueOnce(new Error("clipboard denied"));
    Object.defineProperty(globalThis.navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const ts = "2026-12-08T10:15:00.000Z";
    const expectedHm = formatMessageTime(ts)!;
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Hi" }, { createdAt: ts }),
      makeEvent(
        2,
        { kind: "message", role: "assistant", text: "Answer body" },
        { createdAt: ts },
      ),
      makeEvent(3, { kind: "turn", status: "completed" }, { createdAt: ts }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", {
      sessionId: "sess-1",
    });

    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
      },
    });
    flushSync();

    const tools = target.querySelector<HTMLElement>(".msg-tools")!;
    expect(tools).not.toBeNull();
    const copyBtn = tools.querySelector<HTMLButtonElement>(
      'button[aria-label="Копировать ответ"]',
    )!;
    const timeEl = tools.querySelector<HTMLTimeElement>("time.stampR")!;
    expect(copyBtn).not.toBeNull();
    expect(copyBtn.getAttribute("title")).toBeNull();
    expect(timeEl).not.toBeNull();
    expect(timeEl.getAttribute("datetime")).toBe(ts);
    expect(timeEl.getAttribute("aria-label")).toBe(`Время сообщения ${expectedHm}`);
    expect(timeEl.textContent?.trim()).toBe(expectedHm);

    // Timestamp MUST be strictly to the right (after in DOM order) of the copy button.
    const children = Array.from(tools.children);
    expect(children.indexOf(copyBtn)).toBeLessThan(children.indexOf(timeEl));

    // Success feedback
    copyBtn.click();
    await Promise.resolve();
    await Promise.resolve();
    flushSync();
    expect(writeText).toHaveBeenCalledWith("Answer body");
    expect(copyBtn.textContent).toContain("Скопировано");

    // Error feedback
    copyBtn.click();
    await Promise.resolve();
    await Promise.resolve();
    flushSync();
    expect(copyBtn.textContent).toContain("Не удалось скопировать");

    unmount(comp);

    // Invalid / missing createdAt omits <time> completely
    const invalidEvents: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "assistant", text: "No timestamp" }, { createdAt: "not-a-date" }),
      makeEvent(2, { kind: "turn", status: "completed" }, { createdAt: "" }),
    ];
    const [invalidTurn] = projectStreamTurns(invalidEvents, "sess-1:root", {
      sessionId: "sess-1",
    });
    const invalidComp = mount(TurnCard, {
      target,
      props: {
        turn: invalidTurn,
        streams: [makeStream()],
        allEvents: invalidEvents,
      },
    });
    flushSync();
    expect(target.querySelector('button[aria-label="Копировать ответ"]')).not.toBeNull();
    expect(target.querySelector("time.stampR")).toBeNull();
    unmount(invalidComp);
  });

  it("shows the scheduled instruction and a readable Pi failure without the internal code", async () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", origin: "schedule",
        text: "Session task: Review the change\nThis is the scheduled delivery of your user's instruction." }),
      makeEvent(2, { kind: "turn", status: "failed", errorCode: "pi_turn_failed", errorMessage: "Pi reported a failed turn" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const component = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    try {
      flushSync();
      expect(target.textContent).toContain("Не удалось получить ответ модели");
      expect(target.textContent).not.toContain("pi_turn_failed");
      expect(target.querySelector("summary")?.textContent).toContain("Review the change");
      expect(target.textContent).toContain("Поручение в этом разговоре");
    } finally {
      await unmount(component);
    }
  });

  it("renders all assistant messages in full primary contrast without dimming earlier messages", () => {
    const consecutiveEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "First note", messageId: "m1" }),
      makeEvent(3, { kind: "message", role: "assistant", text: "Final reply", messageId: "m2" }),
    ];
    const [turn1] = projectStreamTurns(consecutiveEvents, "sess-1:root", {
      sessionId: "sess-1",
    });
    const comp1 = mount(TurnCard, {
      target,
      props: {
        turn: turn1,
        streams: [makeStream()],
        allEvents: consecutiveEvents,
        isActiveTurn: true,
      },
    });
    flushSync();

    const msgEls = Array.from(
      target.querySelectorAll<HTMLElement>('[data-segment-kind="assistant_message"]'),
    );
    expect(msgEls).toHaveLength(2);
    for (const el of msgEls) {
      expect(el.dataset.assistantEarlier).toBeUndefined();
      const bodyClass = el.querySelector(".markdown-body")?.className ?? "";
      expect(bodyClass).toContain("text-text-primary");
      expect(bodyClass).not.toContain("text-[#b9bab4]");
      expect(bodyClass).not.toContain("earlier");
    }
    unmount(comp1);

    const trailingGroupEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Checking now", messageId: "m1" }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-1",
        name: "bash",
        category: "bash",
        status: "running",
        summary: "git status",
      }),
    ];
    const [turn2] = projectStreamTurns(trailingGroupEvents, "sess-1:root", {
      sessionId: "sess-1",
    });
    const comp2 = mount(TurnCard, {
      target,
      props: {
        turn: turn2,
        streams: [makeStream()],
        allEvents: trailingGroupEvents,
        isActiveTurn: true,
      },
    });
    flushSync();

    const singleMsg = target.querySelector<HTMLElement>(
      '[data-segment-kind="assistant_message"]',
    )!;
    expect(singleMsg.dataset.assistantEarlier).toBeUndefined();
    expect(singleMsg.querySelector(".markdown-body")?.className).toContain("text-text-primary");
    unmount(comp2);
  });

  it("shows the agy schedule delay and reveals the redacted prompt before technical details", () => {
    const events = [
      makeEvent(1, {
        kind: "tool_call", toolCallId: "timer", name: "schedule", category: "other",
        status: "completed", summary: "Run schedule",
        rawArguments: JSON.stringify({ DurationSeconds: 20, Prompt: "Check CI\nTOKEN=hidden" }),
      }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const comp = mount(TurnCard, {
      target,
      props: { turn, streams: [makeStream({ harness: "agy" })], allEvents: events },
    });
    flushSync();
    const group = target.querySelector<HTMLButtonElement>("[data-action-group-toggle]")!;
    expect(group.textContent).toContain("1 шаг · wait");
    group.click();
    flushSync();
    const row = target.querySelector<HTMLElement>('[data-tool-call-id="timer"]')!;
    expect(row.textContent).toContain("WAIT");
    expect(row.textContent).toContain("20 сек");
    expect(row.textContent).not.toContain("Check CI");
    row.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:timer"]')!.click();
    flushSync();
    expect(row.textContent).toContain("Check CI\nTOKEN=[REDACTED]");
    expect(row.textContent).not.toContain("hidden");
    row.querySelector<HTMLButtonElement>('[data-focus-id="tool-tech:timer"]')!.click();
    flushSync();
    expect(row.textContent).toContain('"DurationSeconds": 20');
    expect(row.textContent).toContain('"category": "other"');
    unmount(comp);
  });

  it("keeps each sticky control at its visible position when collapsing scrolled work", () => {
    const events = [
      makeEvent(1, { kind: "tool_call", toolCallId: "tc", name: "read", status: "completed" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Done" }),
      makeEvent(3, { kind: "turn", status: "completed" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    target.classList.add("virtual-scroll-region");
    const comp = mount(TurnCard, {
      target,
      props: { turn, streams: [makeStream()], allEvents: events, defaultActionGroupExpanded: true },
    });
    flushSync();
    const fold = target.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!;
    const group = target.querySelector<HTMLButtonElement>("[data-action-group-toggle]")!;
    const at = (el: HTMLElement, top: number) =>
      vi.spyOn(el, "getBoundingClientRect").mockReturnValue(new DOMRect(0, top, 400, 40));
    at(target, 50);
    at(fold, 50);
    at(group, 90);
    at(group.parentElement!, -110);
    target.scrollTop = 600;
    group.click();
    flushSync();
    expect(target.scrollTop).toBe(400);
    expect(group.getAttribute("aria-expanded")).toBe("false");
    expect(fold.getAttribute("aria-expanded")).toBe("true");

    at(fold.parentElement!, -250);
    fold.click();
    flushSync();
    expect(target.scrollTop).toBe(100);
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    expect(target.textContent).toContain("Done");
    unmount(comp);
  });

  it("collapses prior work segments on cleanly completed turns with accurate duration labels and manual toggle", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Fix bug" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(
        3,
        { kind: "tool_call", toolCallId: "tc-1", name: "read", category: "read", status: "completed", summary: "a.ts" },
        { createdAt: "2026-12-08T10:00:10.000Z" },
      ),
      makeEvent(
        4,
        { kind: "message", role: "assistant", text: "Intermediate commentary", messageId: "m-mid" },
        { createdAt: "2026-12-08T10:00:45.000Z" },
      ),
      makeEvent(
        5,
        { kind: "tool_call", toolCallId: "tc-2", name: "edit", category: "edit", status: "completed", summary: "a.ts" },
        { createdAt: "2026-12-08T10:01:10.000Z" },
      ),
      makeEvent(
        6,
        { kind: "message", role: "assistant", text: "Final summary answer", messageId: "m-final" },
        { createdAt: "2026-12-08T10:01:35.000Z" },
      ),
      makeEvent(7, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:01:35.000Z" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });

    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
      },
    });
    flushSync();

    const foldBtn = target.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!;
    expect(foldBtn).not.toBeNull();
    expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
    expect(foldBtn.textContent?.trim()).toBe("Работа заняла 1 мин 35 с");

    // User bubble and final answer stay visible; intermediate work is collapsed.
    expect(target.querySelectorAll('[data-segment-kind="user_message"]')).toHaveLength(1);
    expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(0);
    expect(target.querySelectorAll('[data-segment-kind="assistant_message"]')).toHaveLength(1);
    expect(target.querySelectorAll('[data-fold-work-segment="true"]')).toHaveLength(0);
    const collapsedDivider = target.querySelector<HTMLElement>('[data-testid="turn-fold-divider"]')!;
    expect(collapsedDivider).not.toBeNull();
    const finalMsgEl = target.querySelector<HTMLElement>('[data-segment-kind="assistant_message"]')!;
    expect(Boolean(foldBtn.compareDocumentPosition(collapsedDivider) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(Boolean(collapsedDivider.compareDocumentPosition(finalMsgEl) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(target.textContent).toContain("Final summary answer");
    expect(target.textContent).not.toContain("Intermediate commentary");

    // Manual click expands prior work inside the left-rail fold segments; divider stays before final answer.
    foldBtn.click();
    flushSync();
    expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
    expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(2);
    const expandedWorkSegs = Array.from(
      target.querySelectorAll<HTMLElement>('[data-fold-work-segment="true"]'),
    );
    expect(expandedWorkSegs).toHaveLength(3);
    expect(expandedWorkSegs.every((el) => el.classList.contains("fold-work-seg"))).toBe(true);
    const expandedDivider = target.querySelector<HTMLElement>('[data-testid="turn-fold-divider"]')!;
    expect(expandedDivider).not.toBeNull();
    expect(
      Boolean(
        expandedWorkSegs[expandedWorkSegs.length - 1].compareDocumentPosition(expandedDivider) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ),
    ).toBe(true);
    expect(Boolean(expandedDivider.compareDocumentPosition(finalMsgEl) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(finalMsgEl.closest('[data-fold-work-segment="true"]')).toBeNull();
    expect(target.textContent).toContain("Intermediate commentary");

    foldBtn.click();
    flushSync();
    expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
    expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(0);
    expect(target.querySelectorAll('[data-fold-work-segment="true"]')).toHaveLength(0);
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).not.toBeNull();
    unmount(comp);

    // Sub-second duration -> "Работа заняла меньше секунды"
    const fastEvents: StreamEvent[] = [
      makeEvent(1, { kind: "tool_call", toolCallId: "tc-f", name: "read", category: "read", status: "completed" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Done" }, { createdAt: "2026-12-08T10:00:00.400Z" }),
      makeEvent(3, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:00:00.400Z" }),
    ];
    const [fastTurn] = projectStreamTurns(fastEvents, "sess-1:root", { sessionId: "sess-1" });
    const fastComp = mount(TurnCard, {
      target,
      props: { turn: fastTurn, streams: [makeStream()], allEvents: fastEvents },
    });
    flushSync();
    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.textContent?.trim()).toBe(
      "Работа заняла меньше секунды",
    );
    unmount(fastComp);

    // Unavailable timestamps -> fallback "Подробности работы"
    const noTsEvents: StreamEvent[] = [
      makeEvent(1, { kind: "tool_call", toolCallId: "tc-n", name: "read", category: "read", status: "completed" }, { createdAt: "" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Done" }, { createdAt: "" }),
      makeEvent(3, { kind: "turn", status: "completed" }, { createdAt: "" }),
    ];
    const [noTsTurn] = projectStreamTurns(noTsEvents, "sess-1:root", { sessionId: "sess-1" });
    const noTsComp = mount(TurnCard, {
      target,
      props: { turn: noTsTurn, streams: [makeStream()], allEvents: noTsEvents },
    });
    flushSync();
    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.textContent?.trim()).toBe(
      "Подробности работы",
    );
    unmount(noTsComp);
  });

  it("never collapses failed, interrupted, uncertain, running, or open-dialog turns, and respects defaultActionGroupExpanded", () => {
    for (const status of ["failed", "interrupted", "uncertain", "started"] as const) {
      const events: StreamEvent[] = [
        makeEvent(1, { kind: "tool_call", toolCallId: "tc-1", name: "bash", category: "bash", status: "completed" }),
        makeEvent(2, { kind: "message", role: "assistant", text: "Partial" }),
        makeEvent(3, { kind: "turn", status }),
      ];
      const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
      const comp = mount(TurnCard, {
        target,
        props: {
          turn,
          streams: [makeStream()],
          allEvents: events,
          isActiveTurn: status === "started",
        },
      });
      flushSync();
      expect(target.querySelector('[data-testid="turn-summary-fold"]')).toBeNull();
      expect(target.querySelector('[data-testid="turn-fold-divider"]')).toBeNull();
      expect(target.querySelectorAll('[data-fold-work-segment="true"]')).toHaveLength(0);
      expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(1);
      unmount(comp);
    }

    // Completed turn with an open pending dialog must never collapse.
    const dialogEvents: StreamEvent[] = [
      makeEvent(1, { kind: "tool_call", toolCallId: "tc-1", name: "bash", category: "bash", status: "completed" }),
      makeEvent(2, {
        kind: "dialog",
        dialog: {
          requestId: "dlg-1",
          sessionId: "sess-1",
          streamId: "sess-1:root",
          kind: "user_input",
          state: "pending",
          createdAt: "2026-12-08T10:00:01.000Z",
          schemaJson: {},
          payloadJson: { question: "Proceed?" },
        },
      }),
      makeEvent(3, { kind: "message", role: "assistant", text: "Waiting" }),
      makeEvent(4, { kind: "turn", status: "completed" }),
    ];
    const [dialogTurn] = projectStreamTurns(dialogEvents, "sess-1:root", { sessionId: "sess-1" });
    const dlgComp = mount(TurnCard, {
      target,
      props: { turn: dialogTurn, streams: [makeStream()], allEvents: dialogEvents },
    });
    flushSync();
    expect(target.querySelector('[data-testid="turn-summary-fold"]')).toBeNull();
    unmount(dlgComp);

    // defaultActionGroupExpanded={true} keeps completed turn expanded by default.
    const doneEvents: StreamEvent[] = [
      makeEvent(1, { kind: "tool_call", toolCallId: "tc-1", name: "read", category: "read", status: "completed" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Done" }),
      makeEvent(3, { kind: "turn", status: "completed" }),
    ];
    const [doneTurn] = projectStreamTurns(doneEvents, "sess-1:root", { sessionId: "sess-1" });
    const expComp = mount(TurnCard, {
      target,
      props: {
        turn: doneTurn,
        streams: [makeStream()],
        allEvents: doneEvents,
        defaultActionGroupExpanded: true,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(1);
    unmount(expComp);
  });

  it("blocks auto-collapse when an action group is expanded or when focus/selection is inside prior work upon turn completion", () => {
    const runningEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(
        2,
        { kind: "tool_call", toolCallId: "tc-1", name: "read", category: "read", status: "completed", summary: "a.ts" },
        { createdAt: "2026-12-08T10:00:01.000Z" },
      ),
      makeEvent(
        3,
        { kind: "message", role: "assistant", text: "Intermediate reading text", messageId: "m-mid" },
        { createdAt: "2026-12-08T10:00:02.000Z" },
      ),
    ];
    const completedEvents: StreamEvent[] = [
      ...runningEvents,
      makeEvent(
        4,
        { kind: "message", role: "assistant", text: "Final answer", messageId: "m-final" },
        { createdAt: "2026-12-08T10:00:05.000Z" },
      ),
      makeEvent(5, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:00:05.000Z" }),
    ];

    // Guard A: focus inside prior work segment prevents auto-collapse & keeps activeElement intact.
    const focusProps = new SvelteMap<string, unknown>([
      ["turn", projectStreamTurns(runningEvents, "sess-1:root", { sessionId: "sess-1" })[0]],
      ["events", runningEvents],
      ["active", true],
    ]);
    const focusComp = mount(TurnCard, {
      target,
      props: {
        get turn() {
          return focusProps.get("turn") as XRayTurn;
        },
        streams: [makeStream()],
        get allEvents() {
          return focusProps.get("events") as StreamEvent[];
        },
        get isActiveTurn() {
          return focusProps.get("active") as boolean;
        },
      },
    });
    flushSync();

    const groupBtn = target.querySelector<HTMLButtonElement>('[data-action-group-toggle="true"]')!;
    groupBtn.focus();
    expect(document.activeElement).toBe(groupBtn);

    // Transition turn to completed while focus is inside the action group.
    focusProps.set("turn", projectStreamTurns(completedEvents, "sess-1:root", { sessionId: "sess-1" })[0]);
    focusProps.set("events", completedEvents);
    focusProps.set("active", false);
    flushSync();

    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(target.querySelector('[data-action-group-toggle="true"]')).toBe(groupBtn);
    expect(document.activeElement).toBe(groupBtn);
    unmount(focusComp);

    // Guard B: non-collapsed text selection inside intermediate commentary prevents auto-collapse.
    const selProps = new SvelteMap<string, unknown>([
      ["turn", projectStreamTurns(runningEvents, "sess-1:root", { sessionId: "sess-1" })[0]],
      ["events", runningEvents],
      ["active", true],
    ]);
    const selComp = mount(TurnCard, {
      target,
      props: {
        get turn() {
          return selProps.get("turn") as XRayTurn;
        },
        streams: [makeStream()],
        get allEvents() {
          return selProps.get("events") as StreamEvent[];
        },
        get isActiveTurn() {
          return selProps.get("active") as boolean;
        },
      },
    });
    flushSync();

    const pEl = target.querySelector<HTMLElement>('[data-segment-kind="assistant_message"] p')!;
    const textNode = pEl.firstChild!;
    const range = document.createRange();
    range.setStart(textNode, 0);
    range.setEnd(textNode, 12);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    selProps.set("turn", projectStreamTurns(completedEvents, "sess-1:root", { sessionId: "sess-1" })[0]);
    selProps.set("events", completedEvents);
    selProps.set("active", false);
    flushSync();

    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(target.textContent).toContain("Intermediate reading text");
    sel.removeAllRanges();
    unmount(selComp);

    // Guard C: explicitly expanded action group in ReadingStateStore prevents auto-collapse.
    const readingState = new ReadingStateStore();
    const addr = { nodeId: "node-1", sessionId: "sess-1", streamId: "sess-1:root" };
    const completedTurn = projectStreamTurns(completedEvents, "sess-1:root", { sessionId: "sess-1" })[0];
    const firstGroupId = completedTurn.segments.find((s) => s.kind === "action_group")!.id;
    readingState.setGroupExpanded(addr, firstGroupId, true);

    const rsComp = mount(TurnCard, {
      target,
      props: {
        turn: completedTurn,
        streams: [makeStream()],
        allEvents: completedEvents,
        readingState,
        streamAddress: addr,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="turn-summary-fold"]')?.getAttribute("aria-expanded")).toBe("true");
    expect(target.querySelectorAll('[data-segment-kind="action_group"]')).toHaveLength(1);
    unmount(rsComp);
  });

  it("selects earliest parallel running tool with 'ещё N' and triggers 320ms WAAPI cross-fade only on real caption changes", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T10:01:00.000Z"));

    const animateSpy = vi.fn().mockImplementation(() => ({
      cancel: vi.fn(),
      onfinish: null as (() => void) | null,
      oncancel: null as (() => void) | null,
    }));
    const originalAnimate = Element.prototype.animate;
    Object.defineProperty(Element.prototype, "animate", {
      value: animateSpy,
      configurable: true,
      writable: true,
    });

    try {
      const parallelEvents: StreamEvent[] = [
        makeEvent(1, { kind: "turn", status: "started" }),
        makeEvent(2, {
          kind: "tool_call",
          toolCallId: "tc-later",
          name: "edit",
          category: "edit",
          status: "running",
          startedAt: "2026-12-08T10:00:05.000Z",
          summary: "second.ts",
        }),
        makeEvent(3, {
          kind: "tool_call",
          toolCallId: "tc-earliest",
          name: "read",
          category: "read",
          status: "running",
          startedAt: "2026-12-08T10:00:01.000Z",
          summary: "first.ts",
        }),
        makeEvent(4, {
          kind: "tool_call",
          toolCallId: "tc-third",
          name: "bash",
          category: "bash",
          status: "running",
          startedAt: "2026-12-08T10:00:09.000Z",
          summary: "npm test",
        }),
      ];
      const seriesProps = new SvelteMap<string, XRayTurn>([
        ["turn", projectStreamTurns(parallelEvents, "sess-1:root", { sessionId: "sess-1" })[0]],
      ]);
      const grp = seriesProps.get("turn")!.segments.find((s) => s.kind === "action_group")!;
      expect(selectActiveSeriesEntry(grp.actions)).toMatchObject({
        id: "tc-earliest",
        label: "Читаю|first.ts",
        extraRunningCount: 2,
      });

      const comp = mount(TurnCard, {
        target,
        props: {
          get turn() {
            return seriesProps.get("turn")!;
          },
          streams: [makeStream()],
          allEvents: parallelEvents,
          isActiveTurn: true,
        },
      });
      flushSync();

      const labelEl = target.querySelector<HTMLElement>('[data-testid="active-series-label"]')!;
      expect(labelEl.getAttribute("data-tool-id")).toBe("tc-earliest");
      expect(labelEl.textContent).toContain("Читаю");
      expect(labelEl.textContent).toContain("first.ts");
      expect(target.querySelector('[data-testid="active-series-more"]')?.textContent?.trim()).toBe("ещё 2");

      // Initial mount must NOT animate; 1s elapsed timer ticks must NOT animate.
      expect(animateSpy).not.toHaveBeenCalled();
      vi.advanceTimersByTime(3000);
      flushSync();
      expect(animateSpy).not.toHaveBeenCalled();

      // Advance past 5s hold window and complete tc-earliest -> caption changes to tc-later -> 320ms cross-fade fires.
      vi.advanceTimersByTime(3000);
      const nextEvents: StreamEvent[] = [
        ...parallelEvents,
        makeEvent(5, {
          kind: "tool_call",
          toolCallId: "tc-earliest",
          name: "read",
          category: "read",
          status: "completed",
          summary: "first.ts",
        }),
      ];
      seriesProps.set("turn", projectStreamTurns(nextEvents, "sess-1:root", { sessionId: "sess-1" })[0]);
      flushSync();
      await tick();
      flushSync();

      expect(target.querySelector('[data-testid="active-series-label"]')?.getAttribute("data-tool-id")).toBe("tc-later");
      expect(target.querySelector('[data-testid="active-series-more"]')?.textContent?.trim()).toBe("ещё 1");
      expect(animateSpy).toHaveBeenCalledTimes(2);
      const [incomingFrames, incomingOpts] = animateSpy.mock.calls[0];
      const [outgoingFrames, outgoingOpts] = animateSpy.mock.calls[1];
      expect(incomingOpts).toMatchObject({ duration: 320, easing: "linear" });
      expect(outgoingOpts).toMatchObject({ duration: 320, easing: "linear", fill: "forwards" });
      expect(incomingFrames).toEqual([
        { opacity: 0, offset: 0 },
        { opacity: 0, offset: 0.26 },
        { opacity: 1, offset: 1 },
      ]);
      expect(outgoingFrames).toEqual([
        { opacity: 1, offset: 0 },
        { opacity: 0, offset: 0.52 },
        { opacity: 0, offset: 1 },
      ]);

      // Under prefers-reduced-motion: reduce, caption changes swap instantly without WAAPI calls.
      animateSpy.mockClear();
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
      const thirdEvents: StreamEvent[] = [
        ...nextEvents,
        makeEvent(6, {
          kind: "tool_call",
          toolCallId: "tc-later",
          name: "edit",
          category: "edit",
          status: "completed",
          summary: "second.ts",
        }),
      ];
      seriesProps.set("turn", projectStreamTurns(thirdEvents, "sess-1:root", { sessionId: "sess-1" })[0]);
      flushSync();
      await tick();
      flushSync();
      expect(target.querySelector('[data-testid="active-series-label"]')?.getAttribute("data-tool-id")).toBe("tc-third");
      expect(target.querySelector('[data-testid="active-series-more"]')).toBeNull();
      expect(animateSpy).not.toHaveBeenCalled();

      unmount(comp);
    } finally {
      Object.defineProperty(Element.prototype, "animate", {
        value: originalAnimate,
        configurable: true,
        writable: true,
      });
    }
  });

  it("wraps TurnSettingsDivider executor icons with Tooltip showing human-readable names and no native title attributes", () => {
    const comp = mount(TurnSettingsDivider, {
      target,
      props: {
        transition: {
          from: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
          to: { harness: "claude", modelId: "opus-4", thinkingLevel: "xhigh" },
        },
      },
    });
    flushSync();

    const divider = target.querySelector<HTMLElement>('[data-testid="turn-settings-divider"]')!;
    expect(divider).not.toBeNull();
    expect(divider.querySelector("[title]")).toBeNull();

    const triggers = divider.querySelectorAll<HTMLElement>(".zavod-tooltip-trigger");
    expect(triggers).toHaveLength(2);
    const fromDescId = triggers[0].getAttribute("aria-describedby")!;
    const toDescId = triggers[1].getAttribute("aria-describedby")!;
    expect(document.getElementById(fromDescId)?.textContent?.trim()).toBe("Codex");
    expect(document.getElementById(toDescId)?.textContent?.trim()).toBe("Claude");

    unmount(comp);
  });

  it("renders FeedPlanStrip labels and tones accurately across in_progress, pending, blocked, closed, and offline states", () => {
    // 1. in_progress -> "Сейчас" (green, run)
    const runComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([
          { text: "Done", status: "completed" },
          { text: "Working", status: "in_progress" },
          { text: "Next", status: "pending" },
        ]),
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')?.getAttribute("data-tone")).toBe("run");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("Сейчас");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.className).toContain("text-status-running-text");
    expect(target.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Working");
    unmount(runComp);

    // 2. pending fallback -> "Далее" (neutral, idle)
    const pendingComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([
          { text: "Done", status: "completed" },
          { text: "Upcoming step", status: "pending" },
        ]),
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')?.getAttribute("data-tone")).toBe("idle");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("Далее");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.className).toContain("text-text-secondary");
    expect(target.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Upcoming step");
    unmount(pendingComp);

    // 3. blocked fallback -> "Заблокировано" (amber, wait)
    const blockedComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([
          { text: "Done", status: "completed" },
          { text: "Waiting on approval", status: "blocked" },
        ]),
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')?.getAttribute("data-tone")).toBe("wait");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("Заблокировано");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.className).toContain("text-status-warning-text");
    expect(target.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Waiting on approval");
    unmount(blockedComp);

    // 4. All entries completed/cancelled -> strip hidden (both online and offline)
    const closedComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([
          { text: "Step 1", status: "completed" },
          { text: "Step 2", status: "cancelled" },
        ]),
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();
    unmount(closedComp);

    const closedOfflineComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([
          { text: "Step 1", status: "completed" },
          { text: "Step 2", status: "cancelled" },
        ]),
        isOffline: true,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();
    unmount(closedOfflineComp);

    // 5. Offline -> "До обрыва связи" (amber, wait)
    const offlineComp = mount(FeedPlanStrip, {
      target,
      props: {
        plan: makePlan([{ text: "Active step", status: "in_progress" }]),
        isOffline: true,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="feed-plan-strip"]')?.getAttribute("data-tone")).toBe("wait");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.textContent?.trim()).toBe("До обрыва связи");
    expect(target.querySelector('[data-testid="feed-plan-label"]')?.className).toContain("text-status-warning-text");
    expect(target.querySelector('[data-testid="feed-plan-current"]')?.textContent?.trim()).toBe("Active step");
    unmount(offlineComp);
  });

  it("unfolds Mode B folded turns on active search match and on plan jump even after manual fold", async () => {
    const geo = installReadingGeometryMock();
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { turnId: "turn-1", createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Investigate issue" }, { turnId: "turn-1", createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(
        3,
        {
          kind: "tool_call",
          toolCallId: "tc-hidden-step",
          name: "read",
          category: "read",
          status: "completed",
          summary: "inspect core.ts",
        },
        { turnId: "turn-1", createdAt: "2026-12-08T10:00:05.000Z" },
      ),
      makeEvent(
        4,
        {
          kind: "message",
          role: "assistant",
          text: "Intermediate FINDME_SECRET finding inside folded work",
          messageId: "m-mid",
        },
        { turnId: "turn-1", createdAt: "2026-12-08T10:00:10.000Z" },
      ),
      makeEvent(
        5,
        {
          kind: "plan",
          entries: [
            { text: "Inspect core", status: "completed", stepId: "step-core", toolCallId: "tc-hidden-step" },
          ],
        },
        { turnId: "turn-1", createdAt: "2026-12-08T10:00:12.000Z" },
      ),
      makeEvent(
        6,
        { kind: "message", role: "assistant", text: "Final summary answer", messageId: "m-final" },
        { turnId: "turn-1", createdAt: "2026-12-08T10:00:15.000Z" },
      ),
      makeEvent(7, { kind: "turn", status: "completed" }, { turnId: "turn-1", createdAt: "2026-12-08T10:00:15.000Z" }),
    ];
    const turns = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const matches = searchSessionTurns(turns, "FINDME_SECRET", { includeTools: false });
    expect(matches).toHaveLength(1);

    const readingState = new ReadingStateStore();
    const feedState = new SvelteMap<string, unknown>([
      ["query", ""],
      ["match", null],
      ["seq", 0],
    ]);

    const feed = mount(StreamFeed, {
      target,
      props: {
        nodeId: "node-1",
        sessionId: "sess-1",
        streamId: "sess-1:root",
        events,
        streams: [makeStream({ status: "completed" })],
        sessionStatus: "idle",
        readingState,
        defaultActionGroupExpanded: false,
        get searchQuery() {
          return feedState.get("query") as string;
        },
        get activeSearchMatch() {
          return feedState.get("match") as (typeof matches)[number] | null;
        },
        get searchJumpSeq() {
          return feedState.get("seq") as number;
        },
      },
    });
    try {
      flushSync();

      // Initially folded: intermediate assistant text & tool call are hidden.
      const foldBtn = target.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!;
      expect(foldBtn).not.toBeNull();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
      expect(target.textContent).not.toContain("FINDME_SECRET");

      // 1. Active search match inside folded intermediate assistant message unfolds and highlights it.
      feedState.set("query", "FINDME_SECRET");
      feedState.set("match", matches[0]);
      feedState.set("seq", 1);
      flushSync();
      await tick();
      flushSync();

      expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
      const activeMark = target.querySelector<HTMLElement>(
        'mark[data-zavod-search-active="true"]',
      );
      expect(activeMark).not.toBeNull();
      expect(activeMark?.textContent).toBe("FINDME_SECRET");

      // Search still owns this disclosure. A click must not lose the active match.
      const scroll = target.querySelector<HTMLElement>(".virtual-scroll-region")!;
      scroll.scrollTop = 320;
      const track = vi.spyOn(foldBtn.parentElement!, "getBoundingClientRect")
        .mockReturnValue(new DOMRect(0, -120, 400, 600));
      foldBtn.click();
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
      expect(scroll.scrollTop).toBe(320);
      track.mockRestore();

      // Clear search -> returns to folded state; expand and manually fold to set foldUserOverride = false.
      feedState.set("query", "");
      feedState.set("match", null);
      flushSync();
      await tick();
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
      foldBtn.click();
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
      foldBtn.click();
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
      expect(target.querySelector('[data-tool-call-id="tc-hidden-step"]')).toBeNull();

      // 2. Plan jump to tool call inside manually folded turn unfolds it and reveals the tool call.
      (feed as unknown as { jumpToPlanEntry: (id: string, title: string) => void }).jumpToPlanEntry(
        "tc-hidden-step",
        "Inspect core",
      );
      flushSync();
      await tick();
      flushSync();

      expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
      expect(target.querySelector('[data-tool-call-id="tc-hidden-step"]')).not.toBeNull();

      // Manual fold click after plan jump clears planJumpTurnId and folds cleanly again.
      foldBtn.click();
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("false");
      expect(target.querySelector('[data-tool-call-id="tc-hidden-step"]')).toBeNull();

      // External readingState expansion of a prior action group clears foldUserOverride = false.
      const addr = { nodeId: "node-1", sessionId: "sess-1", streamId: "sess-1:root" };
      const firstGroupId = turns[0]!.segments.find((s) => s.kind === "action_group")!.id;
      readingState.setGroupExpanded(addr, firstGroupId, false);
      flushSync();
      readingState.setGroupExpanded(addr, firstGroupId, true);
      flushSync();
      expect(foldBtn.getAttribute("aria-expanded")).toBe("true");
    } finally {
      unmount(feed);
      geo.restore();
    }
  });

  it("renders Russian pluralized step counts matching strip ticks and overflow across mixed and thinking-only groups", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "tool_call", toolCallId: "tc-1", name: "read", category: "read", status: "completed", summary: "a.ts" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-2", name: "edit", category: "edit", status: "completed", summary: "a.ts" }),
      makeEvent(4, { kind: "tool_call", toolCallId: "tc-3", name: "bash", category: "bash", status: "completed", summary: "npm test" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const comp = mount(TurnCard, {
      target,
      props: { turn, streams: [makeStream()], allEvents: events, isActiveTurn: true },
    });
    flushSync();

    expect(target.querySelector(".zavod-strip-label")?.textContent?.trim()).toBe(
      "3 шага · read, edit, bash",
    );
    expect(target.querySelectorAll("[data-tick-kind][title]").length).toBe(0);
    unmount(comp);

    // Mixed thinking + tool calls in compact mode: visible ticks (10) + overflow (+17) equals total step count (27).
    const mixedEvents: StreamEvent[] = [makeEvent(1, { kind: "turn", status: "started" })];
    let seq = 2;
    for (let i = 0; i < 13; i += 1) {
      mixedEvents.push(makeEvent(seq++, { kind: "thinking", text: `Step ${i}`, finished: true }));
      mixedEvents.push(
        makeEvent(seq++, {
          kind: "tool_call",
          toolCallId: `tc-mix-${i}`,
          name: i % 2 === 0 ? "bash" : "search",
          category: i % 2 === 0 ? "bash" : "search",
          status: "completed",
          summary: `op ${i}`,
        }),
      );
    }
    mixedEvents.push(makeEvent(seq++, { kind: "thinking", text: "Wrap up", finished: true }));
    const [mixedTurn] = projectStreamTurns(mixedEvents, "sess-1:root", { sessionId: "sess-1" });
    const mixedComp = mount(TurnCard, {
      target,
      props: {
        turn: mixedTurn,
        streams: [makeStream()],
        allEvents: mixedEvents,
        isActiveTurn: false,
        compact: true,
      },
    });
    flushSync();

    expect(target.querySelectorAll("[data-tick-kind]")).toHaveLength(10);
    expect(target.querySelector(".zavod-ticks-more")?.textContent?.trim()).toBe("+17");
    expect(target.querySelector(".zavod-strip-label")?.textContent?.trim()).toBe(
      "27 шагов · bash, search",
    );
    unmount(mixedComp);

    // Thinking-only groups keep Russian thinking count matching rendered ticks.
    const thinkingOnlyEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "thinking", text: "First thought", finished: true }),
      makeEvent(3, { kind: "thinking", text: "Second thought", finished: true }),
    ];
    const [thinkingTurn] = projectStreamTurns(thinkingOnlyEvents, "sess-1:root", { sessionId: "sess-1" });
    const thinkingComp = mount(TurnCard, {
      target,
      props: { turn: thinkingTurn, streams: [makeStream()], allEvents: thinkingOnlyEvents, isActiveTurn: false },
    });
    flushSync();

    expect(target.querySelectorAll("[data-tick-kind]")).toHaveLength(2);
    expect(target.querySelector(".zavod-strip-label")?.textContent?.trim()).toBe("2 размышления");
    unmount(thinkingComp);
  });

  it("shows one live compaction divider and replaces its shimmer with exact token counts", () => {
    const events = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "compaction", phase: "started", compactionId: "c", tokensBefore: 262001 }),
    ];
    const render = () => {
      const [turn] = projectStreamTurns(events, "sess-1:root");
      const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
      flushSync();
      const dividers = target.querySelectorAll('[data-testid="compaction-divider"]');
      expect(dividers).toHaveLength(1);
      return { card, divider: dividers[0] };
    };
    const live = render();
    expect(live.divider.querySelector('[data-icon="minimize-2"]')).not.toBeNull();
    expect(live.divider.querySelector(".shimmer")?.textContent).toBe("Сжимаю контекст");
    expect(live.divider.textContent).not.toMatch(/\d/);
    const id = live.divider.getAttribute("data-segment-id");
    void unmount(live.card);

    events.push(makeEvent(3, { kind: "message", role: "assistant", text: "Working" }));
    events.push(makeEvent(4, { kind: "compaction", phase: "completed", compactionId: "c" }));
    events.push(makeEvent(5, { kind: "compaction", phase: "completed", compactionId: "c", tokensAfter: 10003 }));
    const done = render();
    expect(done.divider.getAttribute("data-segment-id")).toBe(id);
    expect(done.divider.querySelector(".shimmer")).toBeNull();
    expect(done.divider.querySelector('[data-icon="arrow-right"]')).not.toBeNull();
    expect(done.divider.textContent?.replace(/\s+/g, " ").trim()).toBe("Контекст сжат 262 001 → 10 003");
    void unmount(done.card);
  });

  it("keeps the completed divider visible for a compact command without an assistant reply or token counts", () => {
    const events = [
      makeEvent(1, { kind: "message", role: "user", text: "/compact " }),
      makeEvent(2, { kind: "turn", status: "started" }),
      makeEvent(3, { kind: "compaction", phase: "completed" }),
      makeEvent(4, { kind: "turn", status: "completed" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root");
    const card = mount(TurnCard, {
      target, props: { turn, streams: [makeStream({ harness: "agy" })], allEvents: events },
    });
    flushSync();
    const dividers = target.querySelectorAll('[data-testid="compaction-divider"]');
    expect(dividers).toHaveLength(1);
    expect(dividers[0].textContent?.trim()).toBe("Контекст сжат");
    void unmount(card);
  });

  it("marks harness estimates and prefers a reported count, including zero", () => {
    const events = [
      makeEvent(1, { kind: "compaction", phase: "completed", tokensBefore: 95000, estimatedTokensAfter: 24000 }),
      makeEvent(2, { kind: "compaction", phase: "completed", tokensBefore: 95000, estimatedTokensAfter: 24000, tokensAfter: 0 }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root");
    const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    flushSync();
    const labels = Array.from(target.querySelectorAll('[data-testid="compaction-divider"]'),
      (div) => div.textContent?.replace(/\s+/g, " ").trim());
    expect(labels).toEqual(["Контекст сжат 95 000 → ≈24 000", "Контекст сжат 95 000 → 0"]);
    void unmount(card);
  });

  it("discards cancelled and interrupted compactions without losing completed ones", () => {
    const [turn] = projectStreamTurns([
      makeEvent(1, { kind: "compaction", phase: "started" }),
      makeEvent(2, { kind: "compaction", phase: "completed", tokensAfter: 0 }),
      makeEvent(3, { kind: "compaction", phase: "started" }),
      makeEvent(4, { kind: "compaction", phase: "cancelled" }),
      makeEvent(5, { kind: "compaction", phase: "started" }),
      makeEvent(6, { kind: "turn", status: "interrupted" }),
    ], "sess-1:root");
    expect(turn.segments).toMatchObject([{ kind: "compaction", seq: 1, running: false, tokensAfter: 0 }]);
  });

  it.each(["before", "after"])("keeps a rejected follow-up visible when compaction arrives %s the answer", (order) => {
    const compact = (seq: number) => makeEvent(seq, { kind: "compaction", phase: "completed", tokensAfter: 32000 });
    const follow = (seq: number) => makeEvent(seq, {
      kind: "message", role: "user", text: "Follow-up", inputMode: "steer", deliveryAttemptId: "extra", deliveryState: "dispatching",
    });
    const answer = (seq: number) => makeEvent(seq, { kind: "message", role: "assistant", text: "Answer" });
    const events = [
      makeEvent(1, { kind: "message", role: "user", text: "Question", inputMode: "send", deliveryAttemptId: "initial", deliveryState: "delivered" }),
      ...(order === "before" ? [compact(2), follow(3), answer(4)] : [
        makeEvent(2, { kind: "tool_call", toolCallId: "read", category: "read", name: "read", status: "completed" }),
        answer(3), follow(4),
      ]),
      makeEvent(5, { kind: "turn", status: "completed" }),
      makeEvent(6, { kind: "turn", status: "started", deliveryAttemptId: "extra", deliveryEvidence: "rejected", errorCode: "turn_ended" }),
    ];
    if (order === "after") events.push(compact(7));
    const [turn] = projectStreamTurns(events, "sess-1:root");
    const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    flushSync();
    const followUp = target.querySelector('[data-delivery-attempt-id="extra"]');
    expect(followUp?.textContent).toContain("Follow-up");
    expect(followUp?.textContent).toContain("Исполнитель отклонил сообщение");
    expect(target.querySelector('[data-testid="compaction-divider"]')).toBeNull();
    target.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!.click();
    flushSync();
    expect(target.querySelector('[data-fold-work-segment] [data-testid="compaction-divider"]')).not.toBeNull();
    expect(followUp?.closest("[data-fold-work-segment]")).toBeNull();
    unmount(card);
  });

  it.each([
    { order: "between actions", steps: ["read", "compact", "edit", "answer"], work: ["action_group", "compaction", "action_group"] },
    { order: "right before the answer", steps: ["read", "compact", "answer"], work: ["action_group", "compaction"] },
    { order: "as the only work", steps: ["compact", "answer"], work: ["compaction"] },
    { order: "reported after the answer", steps: ["answer", "compact"], work: ["compaction"] },
  ])("keeps compaction $order inside the work fold", ({ steps, work }) => {
    const events = steps.map((step, index) => {
      const seq = index + 1;
      if (step === "compact") return makeEvent(seq, { kind: "compaction", tokensBefore: 140000, tokensAfter: 32000 });
      if (step === "answer") return makeEvent(seq, { kind: "message", role: "assistant", text: "Final answer", messageId: "m-final" });
      return makeEvent(seq, { kind: "tool_call", toolCallId: step, category: step === "edit" ? "edit" : "read", name: step, status: "completed" });
    });
    events.push(makeEvent(events.length + 1, { kind: "turn", status: "completed" }));
    const [turn] = projectStreamTurns(events, "sess-1:root");
    const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    flushSync();
    const fold = target.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!;
    const compact = () => target.querySelector('[data-testid="compaction-divider"]');
    const separator = () => target.querySelector('[data-testid="turn-fold-divider"]');
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    expect(compact()).toBeNull();
    expect(separator()).not.toBeNull();
    expect(target.textContent).toContain("Final answer");

    fold.click();
    flushSync();
    expect(compact()?.closest('[data-fold-work-segment="true"]')).toBeTruthy();
    expect(separator() !== null).toBe(work.at(-1) !== "compaction");
    const segments = Array.from(target.querySelectorAll("[data-segment-kind]"), el => el.getAttribute("data-segment-kind"));
    expect(segments).toEqual([...work, "assistant_message"]);

    fold.click();
    flushSync();
    expect(compact()).toBeNull();
    expect(target.textContent).toContain("Final answer");
    unmount(card);
  });

  it("keeps a registered mid-turn steer visible when completed turn work is folded", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Initial task", inputMode: "send", deliveryAttemptId: "att-main", deliveryState: "delivered" }),
      makeEvent(2, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read", status: "completed" }),
      makeEvent(3, { kind: "message", role: "user", text: "Also remind me about ask", inputMode: "steer", deliveryAttemptId: "att-steer", deliveryState: "dispatching" }),
      makeEvent(4, { kind: "turn", status: "started", deliveryAttemptId: "att-steer", deliveryEvidence: "acknowledged" }),
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-steer", deliveryState: "delivered" }),
      makeEvent(6, { kind: "turn", status: "started", deliveryAttemptId: "att-steer", deliveryEvidence: "registered" }),
      makeEvent(7, { kind: "tool_call", toolCallId: "tc-2", category: "edit", name: "edit", status: "completed" }),
      makeEvent(8, { kind: "message", role: "assistant", text: "All done, and about ask...", messageId: "m-final" }),
      makeEvent(9, { kind: "turn", status: "completed" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root");
    const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    flushSync();
    const folds = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(folds).toHaveLength(2);
    expect(folds.every((btn) => btn.getAttribute("aria-expanded") === "false")).toBe(true);
    const steerBubble = target.querySelector('[data-delivery-attempt-id="att-steer"]')!;
    expect(steerBubble).not.toBeNull();
    expect(steerBubble.textContent).toContain("Also remind me about ask");
    expect(steerBubble.closest("[data-fold-work-segment]")).toBeNull();
    expect(Boolean(folds[0].compareDocumentPosition(steerBubble) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(Boolean(steerBubble.compareDocumentPosition(folds[1]) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    expect(target.textContent).toContain("All done, and about ask...");
    unmount(card);
  });

  it("folds work phases independently around multiple registered steers with registration-bounded durations and clean expanded grid tracks", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Start full send", inputMode: "send", deliveryAttemptId: "att-main", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "bash", name: "run_command", status: "completed", summary: "tests" }, { createdAt: "2026-12-08T10:01:00.000Z" }),
      makeEvent(4, { kind: "message", role: "assistant", text: "Waiting on test run", messageId: "m-1" }, { createdAt: "2026-12-08T10:05:00.000Z" }),
      // Steer 1 sent at 10:06, registered at 10:10 -> phase 1 must report 10 min (not 6 min).
      makeEvent(5, { kind: "message", role: "user", text: "Is it stuck?", inputMode: "steer", deliveryAttemptId: "att-s1", deliveryState: "dispatching" }, { createdAt: "2026-12-08T10:06:00.000Z" }),
      makeEvent(6, { kind: "turn", status: "started", deliveryAttemptId: "att-s1", deliveryEvidence: "registered" }, { createdAt: "2026-12-08T10:10:00.000Z" }),
      makeEvent(7, { kind: "tool_call", toolCallId: "tc-2", category: "bash", name: "manage_task", status: "completed", summary: "kill hung test" }, { createdAt: "2026-12-08T10:10:15.000Z" }),
      makeEvent(8, { kind: "message", role: "assistant", text: "Yes, T37 hung on stdin", messageId: "m-2" }, { createdAt: "2026-12-08T10:11:00.000Z" }),
      // Steer 2 sent at 10:13, registered at 10:15 -> phase 2 must report 5 min.
      makeEvent(9, { kind: "message", role: "user", text: "Then run update", inputMode: "steer", deliveryAttemptId: "att-s2", deliveryState: "dispatching" }, { createdAt: "2026-12-08T10:13:00.000Z" }),
      makeEvent(10, { kind: "turn", status: "started", deliveryAttemptId: "att-s2", deliveryEvidence: "registered" }, { createdAt: "2026-12-08T10:15:00.000Z" }),
      makeEvent(11, { kind: "tool_call", toolCallId: "tc-3", category: "bash", name: "run_command", status: "completed", summary: "update" }, { createdAt: "2026-12-08T10:15:30.000Z" }),
      makeEvent(12, { kind: "message", role: "assistant", text: "All done and updated", messageId: "m-final" }, { createdAt: "2026-12-08T10:16:10.000Z" }),
      makeEvent(13, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:16:10.000Z" }),
    ];
    const [turn] = projectStreamTurns(events, "sess-1:root", { sessionId: "sess-1" });
    const card = mount(TurnCard, { target, props: { turn, streams: [makeStream()], allEvents: events } });
    flushSync();

    const folds = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(folds.map((btn) => btn.textContent?.trim())).toEqual([
      "Работа заняла 10 мин",
      "Работа заняла 5 мин",
      "Работа заняла 1 мин 10 с",
    ]);

    const mainMsg = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-main"]')!;
    const steer1 = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-s1"]')!;
    const steer2 = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-s2"]')!;
    const divider = target.querySelector<HTMLElement>('[data-testid="turn-fold-divider"]')!;
    const finalMsg = target.querySelector<HTMLElement>('[data-segment-kind="assistant_message"]')!;
    const orderedNodes = [mainMsg, folds[0], steer1, folds[1], steer2, folds[2], divider, finalMsg];
    for (let i = 0; i < orderedNodes.length - 1; i += 1) {
      expect(
        Boolean(orderedNodes[i].compareDocumentPosition(orderedNodes[i + 1]) & Node.DOCUMENT_POSITION_FOLLOWING),
      ).toBe(true);
    }

    // Intermediate commentary and actions are hidden while collapsed.
    expect(target.textContent).not.toContain("Waiting on test run");
    expect(target.textContent).not.toContain("Yes, T37 hung on stdin");
    expect(target.querySelectorAll('[data-fold-work-segment="true"]')).toHaveLength(0);

    // Expanding only the middle span reveals phase 2 without expanding phases 1 or 3.
    folds[1].click();
    flushSync();
    expect(folds.map((btn) => btn.getAttribute("aria-expanded"))).toEqual(["false", "true", "false"]);
    expect(target.textContent).toContain("Yes, T37 hung on stdin");
    expect(target.textContent).not.toContain("Waiting on test run");
    expect(target.querySelectorAll('[data-fold-work-segment="true"]')).toHaveLength(2);

    const tracks = Array.from(target.querySelectorAll<HTMLElement>(".fold-track"));
    expect(tracks.map((tr) => tr.classList.contains("is-expanded"))).toEqual([false, true, false]);
    // Rows before span 2: User0 (1), collapsed fold 0 (2), Steer1 (3) -> span 2 starts at row 4, length 2.
    expect(tracks[1].style.gridRow).toBe("4 / span 2");
    expect(tracks[0].style.gridRow).toBe("");
    expect(tracks[2].style.gridRow).toBe("");

    // Expanding span 3 as well computes its grid row past span 2's 2 work rows + Steer2.
    folds[2].click();
    flushSync();
    expect(tracks.map((tr) => tr.classList.contains("is-expanded"))).toEqual([false, true, true]);
    // Row 4..5 = span 2 work, row 6 = Steer2 -> span 3 starts at row 7, length 1.
    expect(tracks[2].style.gridRow).toBe("7 / span 1");

    unmount(card);
  });

  it("handles consecutive steers, trailing steers before final answer, and unregistered steer boundaries honestly", () => {
    // 1. Consecutive steers with no work between them + steer directly before answer -> no empty fold, no orphan divider.
    const events1: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Task", inputMode: "send", deliveryAttemptId: "att-m", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read", status: "completed" }, { createdAt: "2026-12-08T10:00:10.000Z" }),
      makeEvent(3, { kind: "message", role: "user", text: "Note 1", inputMode: "steer", deliveryAttemptId: "att-1", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:00:20.000Z" }),
      makeEvent(4, { kind: "turn", status: "started", deliveryAttemptId: "att-1", deliveryEvidence: "registered" }, { createdAt: "2026-12-08T10:00:30.000Z" }),
      makeEvent(5, { kind: "message", role: "user", text: "Note 2", inputMode: "steer", deliveryAttemptId: "att-2", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:00:35.000Z" }),
      makeEvent(6, { kind: "turn", status: "started", deliveryAttemptId: "att-2", deliveryEvidence: "registered" }, { createdAt: "2026-12-08T10:00:40.000Z" }),
      makeEvent(7, { kind: "message", role: "assistant", text: "Done", messageId: "m-final" }, { createdAt: "2026-12-08T10:00:50.000Z" }),
      makeEvent(8, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:00:50.000Z" }),
    ];
    const [turn1] = projectStreamTurns(events1, "sess-1:root", { sessionId: "sess-1" });
    const card1 = mount(TurnCard, { target, props: { turn: turn1, streams: [makeStream()], allEvents: events1 } });
    flushSync();
    const folds1 = target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]');
    expect(folds1).toHaveLength(1);
    expect(folds1[0].textContent?.trim()).toBe("Работа заняла 30 с");
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).toBeNull();
    unmount(card1);

    // 2. Unregistered steer boundary -> adjacent spans omit unverified duration and show fallback label.
    const events2: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Task", inputMode: "send", deliveryAttemptId: "att-m", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:00:00.000Z" }),
      makeEvent(2, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read", status: "completed" }, { createdAt: "2026-12-08T10:00:10.000Z" }),
      makeEvent(3, { kind: "message", role: "assistant", text: "Mid", messageId: "m-1" }, { createdAt: "2026-12-08T10:01:00.000Z" }),
      makeEvent(4, { kind: "message", role: "user", text: "Unregistered steer", inputMode: "steer", deliveryAttemptId: "att-u", deliveryState: "delivered" }, { createdAt: "2026-12-08T10:02:00.000Z" }),
      makeEvent(5, { kind: "tool_call", toolCallId: "tc-2", category: "edit", name: "edit", status: "completed" }, { createdAt: "2026-12-08T10:03:00.000Z" }),
      makeEvent(6, { kind: "message", role: "assistant", text: "Done", messageId: "m-final" }, { createdAt: "2026-12-08T10:04:00.000Z" }),
      makeEvent(7, { kind: "turn", status: "completed" }, { createdAt: "2026-12-08T10:04:00.000Z" }),
    ];
    const [turn2] = projectStreamTurns(events2, "sess-1:root", { sessionId: "sess-1" });
    const card2 = mount(TurnCard, { target, props: { turn: turn2, streams: [makeStream()], allEvents: events2 } });
    flushSync();
    const folds2 = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(folds2.map((btn) => btn.textContent?.trim())).toEqual([
      "Подробности работы",
      "Подробности работы",
    ]);
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).not.toBeNull();
    unmount(card2);
  });

  it("stops live active-series highlight at a registered steer while keeping it for pending steers", () => {
    const baseEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }),
      makeEvent(2, { kind: "message", role: "user", text: "Start", inputMode: "send", deliveryAttemptId: "att-m", deliveryState: "delivered" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read_file", status: "completed", summary: "a.ts" }),
      makeEvent(4, { kind: "message", role: "user", text: "Check b.ts too", inputMode: "steer", deliveryAttemptId: "att-s", deliveryState: "delivered" }),
    ];

    // Pending (unregistered) steer sits at bottom: earlier action group stays active.
    const [pendingTurn] = projectStreamTurns(baseEvents, "sess-1:root", { sessionId: "sess-1" });
    const pendingCard = mount(TurnCard, {
      target,
      props: { turn: pendingTurn, streams: [makeStream()], allEvents: baseEvents, isActiveTurn: true },
    });
    flushSync();
    expect(target.querySelector('[data-testid="active-tool-series"]')).not.toBeNull();
    unmount(pendingCard);

    // Once registered, completed pre-steer group no longer shows stale active-series caption above the steer.
    const regEvents: StreamEvent[] = [
      ...baseEvents,
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-s", deliveryEvidence: "registered" }),
    ];
    const [regTurn] = projectStreamTurns(regEvents, "sess-1:root", { sessionId: "sess-1" });
    const regCard = mount(TurnCard, {
      target,
      props: { turn: regTurn, streams: [makeStream()], allEvents: regEvents, isActiveTurn: true },
    });
    flushSync();
    expect(target.querySelector('[data-testid="active-tool-series"]')).toBeNull();
    unmount(regCard);

    // New post-steer tool call immediately becomes the active series below the steer.
    const postEvents: StreamEvent[] = [
      ...regEvents,
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", category: "read", name: "read_file", status: "running", summary: "b.ts" }),
    ];
    const [postTurn] = projectStreamTurns(postEvents, "sess-1:root", { sessionId: "sess-1" });
    const postCard = mount(TurnCard, {
      target,
      props: { turn: postTurn, streams: [makeStream()], allEvents: postEvents, isActiveTurn: true },
    });
    flushSync();
    const activeSeries = target.querySelector<HTMLElement>('[data-testid="active-tool-series"]')!;
    const steerBubble = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-s"]')!;
    expect(activeSeries).not.toBeNull();
    expect(Boolean(steerBubble.compareDocumentPosition(activeSeries) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    unmount(postCard);
  });

  it("folds mid-turn subagent_wake steers inside a single work spoiler while keeping standalone wake headers and delivery issues visible", () => {
    // 1. Multiple mid-turn subagent wakes inside one user turn collapse into a single fold with total duration.
    const multiWakeEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-21T17:36:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Run $arena with neon and opus", inputMode: "send", deliveryAttemptId: "att-main", deliveryState: "delivered" }, { createdAt: "2026-12-21T17:36:00.000Z" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "subagent", name: "zavod_create_session", status: "completed", summary: "launch neon & opus" }, { createdAt: "2026-12-21T17:36:30.000Z" }),
      makeEvent(4, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] neon\n\nNeon details", inputMode: "steer", deliveryAttemptId: "att-w1", deliveryState: "delivered" }, { createdAt: "2026-12-21T17:37:34.000Z" }),
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-w1", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T17:37:34.000Z" }),
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", category: "read", name: "read_file", status: "completed", summary: "neon.md" }, { createdAt: "2026-12-21T17:38:00.000Z" }),
      makeEvent(7, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] opus\n\nOpus details", inputMode: "steer", deliveryAttemptId: "att-w2", deliveryState: "delivered" }, { createdAt: "2026-12-21T17:38:40.000Z" }),
      makeEvent(8, { kind: "turn", status: "started", deliveryAttemptId: "att-w2", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T17:38:40.000Z" }),
      makeEvent(9, { kind: "tool_call", toolCallId: "tc-3", category: "read", name: "read_file", status: "completed", summary: "opus.md" }, { createdAt: "2026-12-21T17:40:00.000Z" }),
      makeEvent(10, { kind: "message", role: "assistant", text: "I would pick option B from Neon.", messageId: "m-final" }, { createdAt: "2026-12-21T17:45:08.000Z" }),
      makeEvent(11, { kind: "turn", status: "completed" }, { createdAt: "2026-12-21T17:45:08.000Z" }),
    ];
    const [multiWakeTurn] = projectStreamTurns(multiWakeEvents, "sess-1:root", { sessionId: "sess-1" });
    const card = mount(TurnCard, { target, props: { turn: multiWakeTurn, streams: [makeStream()], allEvents: multiWakeEvents } });
    flushSync();

    const folds = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(folds).toHaveLength(1);
    expect(folds[0].textContent?.trim()).toBe("Работа заняла 9 мин 8 с");
    expect(folds[0].getAttribute("aria-expanded")).toBe("false");
    expect(target.querySelectorAll('[data-testid="subagent-wake-divider"]')).toHaveLength(0);
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).not.toBeNull();
    expect(target.textContent).toContain("I would pick option B from Neon.");

    // Expanding the single work spoiler reveals both wakes in order and keeps them collapsible inside.
    folds[0].click();
    flushSync();
    expect(folds[0].getAttribute("aria-expanded")).toBe("true");
    const wakes = Array.from(target.querySelectorAll<HTMLElement>('[data-message-origin="subagent_wake"]'));
    expect(wakes).toHaveLength(2);
    expect(wakes.every((el) => el.closest('[data-fold-work-segment="true"]') !== null)).toBe(true);
    const workSegments = target.querySelectorAll('[data-fold-work-segment="true"]');
    expect(workSegments).toHaveLength(5);
    const track = target.querySelector<HTMLElement>(".fold-track.is-expanded")!;
    // Row 1 = user message; rows 2..6 = 5 folded work segments (3 action groups + 2 wakes).
    expect(track.style.gridRow).toBe("2 / span 5");
    const wakeToggles = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="subagent-wake-toggle"]'));
    wakeToggles[0].click();
    flushSync();
    expect(target.querySelector('[data-testid="subagent-wake-body"]')?.textContent).toContain("Neon details");
    unmount(card);

    // 2. Real user steer still splits work phases while mid-turn wakes stay folded inside their phase;
    //    when a folded wake is the final work item before the answer, expanding hides the duplicate divider.
    const mixedEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-21T10:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Start task", inputMode: "send", deliveryAttemptId: "att-m", deliveryState: "delivered" }, { createdAt: "2026-12-21T10:00:00.000Z" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T10:00:20.000Z" }),
      makeEvent(4, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] first", inputMode: "steer", deliveryAttemptId: "att-w1", deliveryState: "delivered" }, { createdAt: "2026-12-21T10:01:00.000Z" }),
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-w1", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T10:01:00.000Z" }),
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T10:01:30.000Z" }),
      makeEvent(7, { kind: "message", role: "user", text: "Also compare costs", inputMode: "steer", deliveryAttemptId: "att-user-steer", deliveryState: "delivered" }, { createdAt: "2026-12-21T10:02:00.000Z" }),
      makeEvent(8, { kind: "turn", status: "started", deliveryAttemptId: "att-user-steer", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T10:02:00.000Z" }),
      makeEvent(9, { kind: "tool_call", toolCallId: "tc-3", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T10:02:30.000Z" }),
      makeEvent(10, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] second", inputMode: "steer", deliveryAttemptId: "att-w2", deliveryState: "delivered" }, { createdAt: "2026-12-21T10:03:00.000Z" }),
      makeEvent(11, { kind: "turn", status: "started", deliveryAttemptId: "att-w2", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T10:03:00.000Z" }),
      makeEvent(12, { kind: "message", role: "assistant", text: "Compared both.", messageId: "m-final" }, { createdAt: "2026-12-21T10:03:30.000Z" }),
      makeEvent(13, { kind: "turn", status: "completed" }, { createdAt: "2026-12-21T10:03:30.000Z" }),
    ];
    const [mixedTurn] = projectStreamTurns(mixedEvents, "sess-1:root", { sessionId: "sess-1" });
    const mixedCard = mount(TurnCard, { target, props: { turn: mixedTurn, streams: [makeStream()], allEvents: mixedEvents } });
    flushSync();

    const mixedFolds = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(mixedFolds.map((btn) => btn.textContent?.trim())).toEqual([
      "Работа заняла 2 мин",
      "Работа заняла 1 мин 30 с",
    ]);
    const userSteer = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-user-steer"]')!;
    expect(userSteer).not.toBeNull();
    expect(userSteer.closest("[data-fold-work-segment]")).toBeNull();
    expect(target.querySelectorAll('[data-testid="subagent-wake-divider"]')).toHaveLength(0);
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).not.toBeNull();

    mixedFolds[1].click();
    flushSync();
    expect(target.querySelectorAll('[data-testid="subagent-wake-divider"]')).toHaveLength(1);
    expect(target.querySelector('[data-testid="turn-fold-divider"]')).toBeNull();
    unmount(mixedCard);

    // 3. Standalone subagent_wake turn keeps its leading divider outside the fold, while folding any subsequent mid-turn wake.
    const standaloneWakeEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-21T11:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] primary", inputMode: "send", deliveryAttemptId: "att-root-wake", deliveryState: "delivered" }, { createdAt: "2026-12-21T11:00:00.000Z" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T11:00:10.000Z" }),
      makeEvent(4, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] secondary", inputMode: "steer", deliveryAttemptId: "att-mid-wake", deliveryState: "delivered" }, { createdAt: "2026-12-21T11:00:25.000Z" }),
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-mid-wake", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T11:00:25.000Z" }),
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T11:00:40.000Z" }),
      makeEvent(7, { kind: "message", role: "assistant", text: "Standalone wake summary.", messageId: "m-final" }, { createdAt: "2026-12-21T11:01:00.000Z" }),
      makeEvent(8, { kind: "turn", status: "completed" }, { createdAt: "2026-12-21T11:01:00.000Z" }),
    ];
    const [standaloneWakeTurn] = projectStreamTurns(standaloneWakeEvents, "sess-1:root", { sessionId: "sess-1" });
    const standaloneCard = mount(TurnCard, { target, props: { turn: standaloneWakeTurn, streams: [makeStream()], allEvents: standaloneWakeEvents } });
    flushSync();

    const standaloneFolds = Array.from(target.querySelectorAll<HTMLButtonElement>('[data-testid="turn-summary-fold"]'));
    expect(standaloneFolds).toHaveLength(1);
    expect(standaloneFolds[0].textContent?.trim()).toBe("Работа заняла 1 мин");
    const visibleWakes = Array.from(target.querySelectorAll<HTMLElement>('[data-message-origin="subagent_wake"]'));
    expect(visibleWakes).toHaveLength(1);
    expect(visibleWakes[0].dataset.deliveryAttemptId).toBe("att-root-wake");
    expect(visibleWakes[0].closest("[data-fold-work-segment]")).toBeNull();
    expect(Boolean(visibleWakes[0].compareDocumentPosition(standaloneFolds[0]) & Node.DOCUMENT_POSITION_FOLLOWING)).toBe(true);
    unmount(standaloneCard);

    // 4. Mid-turn subagent_wake with a delivery problem stays visible outside the fold so errors are never hidden.
    const failedWakeEvents: StreamEvent[] = [
      makeEvent(1, { kind: "turn", status: "started" }, { createdAt: "2026-12-21T12:00:00.000Z" }),
      makeEvent(2, { kind: "message", role: "user", text: "Start task", inputMode: "send", deliveryAttemptId: "att-m", deliveryState: "delivered" }, { createdAt: "2026-12-21T12:00:00.000Z" }),
      makeEvent(3, { kind: "tool_call", toolCallId: "tc-1", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T12:00:10.000Z" }),
      makeEvent(4, { kind: "message", role: "user", origin: "subagent_wake", text: "[Subagent completed] lost", inputMode: "steer", deliveryAttemptId: "att-w-err", deliveryState: "uncertain" }, { createdAt: "2026-12-21T12:00:20.000Z" }),
      makeEvent(5, { kind: "turn", status: "started", deliveryAttemptId: "att-w-err", deliveryEvidence: "registered" }, { createdAt: "2026-12-21T12:00:20.000Z" }),
      makeEvent(6, { kind: "tool_call", toolCallId: "tc-2", category: "read", name: "read_file", status: "completed" }, { createdAt: "2026-12-21T12:00:30.000Z" }),
      makeEvent(7, { kind: "message", role: "assistant", text: "Done anyway.", messageId: "m-final" }, { createdAt: "2026-12-21T12:00:40.000Z" }),
      makeEvent(8, { kind: "turn", status: "completed" }, { createdAt: "2026-12-21T12:00:40.000Z" }),
    ];
    const [failedWakeTurn] = projectStreamTurns(failedWakeEvents, "sess-1:root", { sessionId: "sess-1" });
    const failedCard = mount(TurnCard, { target, props: { turn: failedWakeTurn, streams: [makeStream()], allEvents: failedWakeEvents } });
    flushSync();

    const failedWakeEl = target.querySelector<HTMLElement>('[data-delivery-attempt-id="att-w-err"]')!;
    expect(failedWakeEl).not.toBeNull();
    expect(failedWakeEl.closest("[data-fold-work-segment]")).toBeNull();
    expect(target.querySelector('[data-testid="subagent-wake-delivery-note"]')).not.toBeNull();
    expect(target.querySelectorAll('[data-testid="turn-summary-fold"]')).toHaveLength(2);
    unmount(failedCard);
  });
});
