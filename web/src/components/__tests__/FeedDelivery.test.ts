import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Stream, StreamEvent } from "../../gen/client.js";
import {
  NO_AUTO_RETRY_NOTE,
  RESTART_PROCESS_HINT,
} from "../../lib/deliveryPresentation.js";
import { formatSessionHash } from "../../lib/sessionRoute.js";
import * as markdown from "../../lib/markdown.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { ReadingStateStore } from "../../stores/readingState.svelte.js";
import StreamFeed from "../feed/StreamFeed.svelte";
import {
  createConnectedTestStores,
  deliverSnapshot,
  installReadingGeometryMock,
  makeMultiTurnEvents,
  settleFrames,
  type ReadingGeometryMock,
} from "./readingFixtures.js";
import { flushAll, makeRootStream, makeSession } from "./shellFixtures.js";

function makeStream(id = "stream-root", sessionId = "sess-1"): Stream {
  return makeRootStream({ id, sessionId });
}

describe("Feed delivery rendering and steer placement", () => {
  let host: HTMLDivElement;
  let geometry: ReadingGeometryMock | null = null;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    geometry?.restore();
    geometry = null;
    vi.restoreAllMocks();
  });

  it("renders a clean right-aligned user bubble without technical noise and supports copying with feedback", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      configurable: true,
      value: { writeText },
    });

    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Check the latest build output",
          inputMode: "send",
          commandId: "cmd-clean-1",
          deliveryAttemptId: "att-clean-1",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:01Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-clean-1",
          deliveryEvidence: "acknowledged",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:05Z",
        payload: { kind: "message", role: "assistant", text: "Build is green." },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:06Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "idle",
        nested: true,
      },
    });

    try {
      flushSync();
      const userSeg = host.querySelector<HTMLElement>(
        '[data-segment-kind="user_message"]',
      )!;
      expect(userSeg).not.toBeNull();
      expect(userSeg.dataset.messageId).toBe("attempt-att-clean-1");
      expect(userSeg.dataset.commandId).toBe("cmd-clean-1");
      expect(userSeg.textContent).not.toContain("Operator");
      expect(userSeg.textContent).not.toContain("#1");
      expect(userSeg.querySelector('[data-delivery-notice="true"]')).toBeNull();
      expect(userSeg.querySelector("time")).not.toBeNull();

      const copyBtn = userSeg.querySelector<HTMLButtonElement>(
        '[data-copy-message="true"]',
      )!;
      expect(copyBtn).not.toBeNull();
      copyBtn.click();
      await flushAll();

      expect(writeText).toHaveBeenCalledWith("Check the latest build output");
      expect(userSeg.textContent).toContain("Скопировано");
    } finally {
      unmount(component);
    }
  });

  it("keeps a not_sent attempt readable with attachments, copy, safe reason, and no fake working spinner", () => {
    const longUnbroken = "https://example.test/" + "a".repeat(120);
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-fail",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: `Deploy ${longUnbroken}`,
          inputMode: "send",
          commandId: "cmd-fail-1",
          attachments: [
            {
              id: "att-file-1",
              name: "very-long-attachment-name-for-phone-layout-check.log",
              relativePath: "uploads/check.log",
              mimeType: "text/plain",
              sizeBytes: 128,
              createdAt: "2026-06-01T10:15:00Z",
            },
          ],
          deliveryAttemptId: "att-fail-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-fail",
        createdAt: "2026-06-01T10:15:01Z",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-fail-1",
          deliveryState: "not_sent",
          errorCode: "launch_superseded",
        },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "running",
        nested: true,
      },
    });

    try {
      flushSync();
      const userSeg = host.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-fail-1"]',
      )!;
      expect(userSeg).not.toBeNull();
      expect(userSeg.textContent).toContain(longUnbroken);
      expect(userSeg.textContent).toContain(
        "very-long-attachment-name-for-phone-layout-check.log",
      );
      expect(userSeg.querySelector('[data-copy-message="true"]')).not.toBeNull();

      const body = userSeg.querySelector<HTMLElement>('[data-message-body="true"]')!;
      expect(body.className).toContain("[overflow-wrap:anywhere]");

      const notice = userSeg.querySelector<HTMLElement>('[data-delivery-notice="true"]')!;
      expect(notice.getAttribute("role")).toBe("alert");
      expect(notice.textContent).toContain("Сообщение не принято");
      expect(notice.textContent).toContain("Запуск отменили новой командой.");
      expect(notice.textContent).not.toContain("launch_superseded");
      expect(notice.textContent).toContain(NO_AUTO_RETRY_NOTE);

      // Refusal before start must not render a fake running turn spinner.
      expect(host.textContent).not.toContain("Выполняется...");
    } finally {
      unmount(component);
    }
  });

  it("shows delivered + left_pending, rejected, and owner uncertain + late facts after turn completion", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Start task",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Left pending steer",
          inputMode: "steer",
          deliveryAttemptId: "att-lp",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-lp",
          deliveryEvidence: "left_pending",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-lp",
          deliveryState: "delivered",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:04Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Rejected steer",
          inputMode: "steer",
          deliveryAttemptId: "att-rej",
          deliveryState: "delivered",
        },
      },
      {
        seq: 6,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:05Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-rej",
          deliveryEvidence: "rejected",
          errorCode: "turn_ended",
        },
      },
      {
        seq: 7,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:06Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Owner uncertain steer",
          inputMode: "steer",
          deliveryAttemptId: "att-unc",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 8,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:07Z",
        payload: {
          kind: "turn",
          status: "uncertain",
          deliveryAttemptId: "att-unc",
          deliveryState: "uncertain",
          errorCode: "process_restarted",
        },
      },
      {
        seq: 9,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:08Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-unc",
          deliveryEvidence: "registered",
        },
      },
      {
        seq: 10,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:09Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "idle",
        nested: true,
      },
    });

    try {
      flushSync();

      const lpSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-lp"]')!;
      expect(lpSeg.textContent).toContain(
        "Уточнение осталось во внутренней очереди исполнителя",
      );
      expect(lpSeg.textContent).toContain(RESTART_PROCESS_HINT);
      expect(lpSeg.textContent).toContain(NO_AUTO_RETRY_NOTE);

      const rejSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-rej"]')!;
      expect(rejSeg.textContent).toContain("Исполнитель отклонил сообщение");
      expect(rejSeg.textContent).toContain("Ход уже завершился.");
      expect(rejSeg.textContent).not.toContain("turn_ended");
      expect(rejSeg.textContent).toContain(NO_AUTO_RETRY_NOTE);

      const uncSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-unc"]')!;
      expect(uncSeg.textContent).toContain("Позже исполнитель принял сообщение в ход");
      expect(uncSeg.textContent).toContain("Квитанция отправки была неопределённой.");
      expect(uncSeg.textContent).not.toContain("Неизвестно, дошло ли сообщение");
      expect(uncSeg.textContent).not.toContain(RESTART_PROCESS_HINT);
      expect(uncSeg.textContent).not.toContain("владельцем");
      expect(uncSeg.textContent?.toLowerCase()).not.toContain("журнал");
    } finally {
      unmount(component);
    }
  });

  it.each([true, false])("only reports an empty feed after loading finishes (loading: %s)", async (loading) => {
    const events: StreamEvent[] = [{
      seq: 10, sessionId: "sess-1", streamId: "stream-root", createdAt: "2026-06-01T10:15:00Z",
      payload: { kind: "queue", action: "resumed", queuePaused: false },
    }];
    const component = mount(StreamFeed, {
      target: host,
      props: { streamId: "stream-root", events, streams: [], loading },
    });
    try {
      flushSync();
      expect(host.textContent?.includes("В этом потоке пока нет событий.")).toBe(!loading);
    } finally {
      await unmount(component);
    }
  });

  it.each([true, false])("keeps a local draft before history commits (preview: %s)", async (withPreview) => {
    geometry = installReadingGeometryMock();
    const stores = createConnectedTestStores();
    const address = { nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1" };
    window.history.replaceState(null, "", formatSessionHash(address.nodeId, address.sessionId));
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const events = makeMultiTurnEvents(address.sessionId, "stream-root", 2);
      const page = {
        ...address, type: "session.history" as const, subId: stores.session.activeSubId!,
        baseSeq: 0, seq: events.length,
      };
      stores.session.handleFrame({
        ...page, index: 0, done: false,
        session: makeSession({ id: address.sessionId }),
        previewEvents: withPreview ? events.slice(-3) : undefined,
      });
      await settleFrames();
      const preview = host.querySelector('[data-testid="session-history-preview"]');
      if (withPreview) {
        expect(preview?.textContent).toContain("Assistant reply for turn 2.");
      } else {
        expect(preview).toBeNull();
      }
      expect(stores.session.session).toBeNull();
      expect(stores.session.getCursor(address.nodeId, address.sessionId)).toBeUndefined();
      const input = host.querySelector<HTMLTextAreaElement>(".composer-textarea")!;
      expect(input.readOnly).toBe(false);
      input.value = "Local draft";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(host.querySelector<HTMLButtonElement>(".zavod-send-btn")!.disabled).toBe(true);
      stores.session.handleFrame({
        ...page, index: 1, done: true, events,
        streams: [makeRootStream({ sessionId: address.sessionId })],
      });
      await settleFrames();
      expect(stores.session.historyPreview).toBeUndefined();
      expect(stores.session.events).toEqual(events);
      expect(host.querySelectorAll(".zavod-assistant-msg")).toHaveLength(2);
      expect(input.value).toBe("Local draft");
      expect(stores.composer.getDraft(address.nodeId, address.sessionId).text).toBe(input.value);
    } finally {
      unmount(component);
    }
  });

  it("only parses new Markdown when a live event rebuilds the feed", async () => {
    geometry = installReadingGeometryMock();
    const render = vi.spyOn(markdown, "renderMarkdown");
    const stores = createConnectedTestStores();
    const address = { nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1" };
    window.history.replaceState(null, "", formatSessionHash(address.nodeId, address.sessionId));
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const events = makeMultiTurnEvents(address.sessionId, "stream-root", 2);
      deliverSnapshot(stores, { ...address, title: "Live feed", events });
      await settleFrames();
      expect(render).toHaveBeenCalledWith("Assistant reply for turn 1.", false);
      render.mockClear();
      stores.session.handleFrame({
        ...address,
        type: "session.events",
        subId: stores.session.activeSubId!,
        events: [{
          ...events[0]!,
          seq: events.length + 1,
          turnId: "turn-3",
          payload: { kind: "message", role: "assistant", text: "**New reply**" },
        }],
      });
      await settleFrames();
      expect(host.querySelector(".markdown-body strong")?.textContent).toBe("New reply");
      expect(render.mock.calls).toEqual([["**New reply**", false]]);
    } finally {
      unmount(component);
    }
  });

  it("moves a live waiting steer to its registered position, removes dashed styling, preserves ID and expanded action group", async () => {
    geometry = installReadingGeometryMock();
    const stores = createConnectedTestStores();
    window.history.replaceState(
      null,
      "",
      formatSessionHash("node-local", "sess-1"),
    );

    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      deliverSnapshot(stores, {
        nodeId: "node-local",
        sessionId: "sess-1",
        title: "Steer live task",
        nodeEpoch: "epoch-1",
        seq: 4,
        events: [
          {
            seq: 1,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:01Z",
            payload: {
              kind: "message",
              role: "user",
              text: "Read files",
              inputMode: "send",
              deliveryAttemptId: "att-main",
              deliveryState: "delivered",
            },
          },
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:02Z",
            payload: {
              kind: "tool_call",
              toolCallId: "tc-1",
              name: "read_file",
              category: "read",
              status: "completed",
            },
          },
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:03Z",
            payload: {
              kind: "message",
              role: "user",
              text: "Also check tests",
              inputMode: "steer",
              deliveryAttemptId: "att-steer",
              deliveryState: "dispatching",
            },
          },
          {
            seq: 4,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:04Z",
            payload: {
              kind: "tool_call",
              toolCallId: "tc-2",
              name: "run_bash",
              category: "bash",
              status: "running",
            },
          },
        ],
      });
      await settleFrames();

      const turnEl = host.querySelector<HTMLElement>('[data-turn-id="t1"]')!;
      const getSegmentIds = () =>
        Array.from(turnEl.querySelectorAll<HTMLElement>("[data-segment-id]")).map(
          (el) => el.dataset.segmentId,
        );

      expect(getSegmentIds()).toEqual([
        "attempt-att-main",
        "grp-2",
        "attempt-att-steer",
      ]);

      const pendingSteerEl = turnEl.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-steer"]',
      )!;
      expect(pendingSteerEl.dataset.steerPending).toBe("true");
      expect(
        pendingSteerEl.querySelector<HTMLElement>('[data-user-bubble="true"]')!
          .className,
      ).toContain("border-dashed");
      expect(pendingSteerEl.querySelector(".zavod-msg-meta")).not.toBeNull();
      expect(pendingSteerEl.querySelector("time")).not.toBeNull();
      expect(pendingSteerEl.querySelector('[data-copy-message="true"]')).not.toBeNull();

      // Expand grp-2 before registration arrives.
      const grp2Toggle = turnEl.querySelector<HTMLButtonElement>(
        '[data-action-group-id="grp-2"] [data-action-group-toggle="true"]',
      )!;
      grp2Toggle.click();
      await flushAll();
      expect(grp2Toggle.getAttribute("aria-expanded")).toBe("true");

      // Deliver registered evidence (seq 5) and subsequent tool call (seq 6).
      stores.session.handleFrame({
        type: "session.events",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 5,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:05Z",
            payload: {
              kind: "turn",
              status: "started",
              deliveryAttemptId: "att-steer",
              deliveryEvidence: "registered",
            },
          },
          {
            seq: 6,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t1",
            createdAt: "2026-06-01T10:15:06Z",
            payload: {
              kind: "tool_call",
              toolCallId: "tc-3",
              name: "edit_file",
              category: "edit",
              status: "completed",
            },
          },
        ],
      });
      await settleFrames();

      expect(getSegmentIds()).toEqual([
        "attempt-att-main",
        "grp-2",
        "attempt-att-steer",
        "grp-6",
      ]);

      const registeredSteerEl = turnEl.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-steer"]',
      )!;
      expect(registeredSteerEl.dataset.steerPending).toBeUndefined();
      expect(
        registeredSteerEl.querySelector<HTMLElement>('[data-user-bubble="true"]')!
          .className,
      ).not.toContain("border-dashed");
      expect(
        registeredSteerEl.querySelector<HTMLElement>('[data-delivery-notice="true"]'),
      ).toBeNull();

      // grp-2 disclosure remains expanded after steer registration.
      const grp2ToggleAfter = turnEl.querySelector<HTMLButtonElement>(
        '[data-action-group-id="grp-2"] [data-action-group-toggle="true"]',
      )!;
      expect(grp2ToggleAfter.getAttribute("aria-expanded")).toBe("true");
    } finally {
      unmount(component);
    }
  });

  it("renders interrupted turn with written+delivered steer honestly and supports legacy messages without delivery IDs", () => {
    const readingState = new ReadingStateStore();
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-legacy",
        createdAt: "2026-06-01T10:10:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Legacy message without attempt ID",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-legacy",
        createdAt: "2026-06-01T10:10:05Z",
        payload: { kind: "turn", status: "completed" },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-stop",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Long work",
          inputMode: "send",
          deliveryAttemptId: "att-long",
          deliveryState: "delivered",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-stop",
        createdAt: "2026-06-01T10:15:02Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Written before stop",
          inputMode: "steer",
          deliveryAttemptId: "att-written",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-stop",
        createdAt: "2026-06-01T10:15:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-written",
          deliveryEvidence: "written",
        },
      },
      {
        seq: 6,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-stop",
        createdAt: "2026-06-01T10:15:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-written",
          deliveryState: "delivered",
        },
      },
      {
        seq: 7,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-stop",
        createdAt: "2026-06-01T10:15:05Z",
        payload: { kind: "turn", status: "interrupted" },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        readingState,
        events,
        streams: [makeStream()],
        sessionStatus: "interrupted",
        nested: true,
      },
    });

    try {
      flushSync();
      const legacyEl = host.querySelector<HTMLElement>('[data-message-id="msg-1"]')!;
      expect(legacyEl).not.toBeNull();
      expect(legacyEl.querySelector('[data-delivery-notice="true"]')).toBeNull();

      const writtenEl = host.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-written"]',
      )!;
      expect(writtenEl.dataset.steerPending).toBeUndefined();
      expect(
        writtenEl.querySelector<HTMLElement>('[data-user-bubble="true"]')!.className,
      ).not.toContain("border-dashed");
      expect(writtenEl.textContent).toContain(
        "Уточнение передано, но место в ходе неизвестно",
      );
      expect(host.textContent).toContain("Прервано");
    } finally {
      unmount(component);
    }
  });

  it("hides raw server codes, explains dialog-wait rejection, shows restart hint for uncertain restart code, and keeps completed turn clean", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Main request",
          inputMode: "send",
          deliveryAttemptId: "att-main",
          deliveryState: "delivered",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer with raw rpc error",
          inputMode: "steer",
          deliveryAttemptId: "att-rpc",
          deliveryState: "delivered",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-rpc",
          deliveryEvidence: "rejected",
          errorCode: "rpc_error_-32600",
          errorMessage: "raw jsonrpc stack trace",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:03Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer while dialog open",
          inputMode: "steer",
          deliveryAttemptId: "att-dialog",
          deliveryState: "delivered",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:04Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-dialog",
          deliveryEvidence: "rejected",
          errorCode: "agy_prompt_waiting_dialog",
        },
      },
      {
        seq: 6,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:05Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer uncertain restart",
          inputMode: "steer",
          deliveryAttemptId: "att-unc-restart",
          deliveryState: "delivered",
        },
      },
      {
        seq: 7,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:06Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-unc-restart",
          deliveryEvidence: "uncertain",
          errorCode: "steer_state_uncertain_restart_required",
        },
      },
      {
        seq: 8,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:07Z",
        payload: { kind: "message", role: "assistant", text: "Main task done." },
      },
      {
        seq: 9,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:08Z",
        payload: { kind: "turn", status: "completed" },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "idle",
        nested: true,
      },
    });

    try {
      flushSync();

      const rpcEl = host.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-rpc"]',
      )!;
      expect(rpcEl.textContent).toContain("Исполнитель отклонил сообщение");
      expect(rpcEl.textContent).toContain("Код отказа: rpc_error_-32600");
      expect(rpcEl.textContent).not.toContain("raw jsonrpc stack trace");

      const dialogEl = host.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-dialog"]',
      )!;
      expect(dialogEl.textContent).toContain(
        "Исполнитель ждёт ответа на вопрос или разрешения.",
      );
      expect(dialogEl.textContent).not.toContain("agy_prompt_waiting_dialog");

      const uncRestartEl = host.querySelector<HTMLElement>(
        '[data-message-id="attempt-att-unc-restart"]',
      )!;
      expect(uncRestartEl.textContent).toContain(RESTART_PROCESS_HINT);
      expect(uncRestartEl.textContent).not.toContain(
        "steer_state_uncertain_restart_required",
      );

      // Steer errors must not mark the completed main turn as failed.
      expect(host.textContent).not.toContain("Ошибка");
    } finally {
      unmount(component);
    }
  });

  it("renders merged text and visible uncertainty alert for legacy user delta frames without deliveryAttemptId", () => {
    for (const firstState of ["dispatching", "delivered"] as const) {
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "t-delta",
          createdAt: "2026-06-01T10:15:00Z",
          payload: {
            kind: "message",
            role: "user",
            text: "First chunk ",
            delta: true,
            inputMode: "send",
            deliveryState: firstState,
          },
        },
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "t-delta",
          createdAt: "2026-06-01T10:15:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "second chunk",
            delta: true,
            inputMode: "send",
            deliveryState: "uncertain",
          },
        },
      ];

      const component = mount(StreamFeed, {
        target: host,
        props: {
          nodeId: "node-local",
          sessionId: "sess-1",
          streamId: "stream-root",
          events,
          streams: [makeStream()],
          sessionStatus: "running",
          nested: true,
        },
      });

      try {
        flushSync();
        const userSeg = host.querySelector<HTMLElement>(
          '[data-segment-kind="user_message"]',
        )!;
        expect(userSeg).not.toBeNull();
        expect(userSeg.textContent).toContain("First chunk second chunk");

        const notice = userSeg.querySelector<HTMLElement>(
          '[data-delivery-notice="true"]',
        )!;
        expect(notice).not.toBeNull();
        expect(notice.getAttribute("role")).toBe("alert");
        expect(notice.textContent).toContain("Неизвестно, дошло ли сообщение");
        expect(notice.textContent).not.toContain("Отправляется...");
        expect(host.textContent).not.toContain("Выполняется...");
      } finally {
        unmount(component);
      }
    }
  });

  it("renders a single merged inline user message and one uncertainty alert when a steer registration receipt interleaves between deltas", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-interleave",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Steer note",
          inputMode: "steer",
          deliveryAttemptId: "att-steer-1",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-interleave",
        createdAt: "2026-06-01T10:15:01Z",
        payload: {
          kind: "message",
          role: "user",
          text: "part2",
          delta: true,
          inputMode: "send",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-interleave",
        createdAt: "2026-06-01T10:15:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-steer-1",
          deliveryEvidence: "registered",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-interleave",
        createdAt: "2026-06-01T10:15:03Z",
        payload: {
          kind: "message",
          role: "user",
          text: "part4",
          delta: true,
          inputMode: "send",
          deliveryState: "uncertain",
        },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "running",
        nested: true,
      },
    });

    try {
      flushSync();
      const userSegs = Array.from(
        host.querySelectorAll<HTMLElement>('[data-segment-kind="user_message"]'),
      );
      expect(userSegs.map((el) => el.dataset.messageId)).toEqual([
        "msg-2",
        "attempt-att-steer-1",
      ]);
      expect(userSegs[0].textContent).toContain("part2part4");
      expect(userSegs[1].textContent).toContain("Steer note");
      expect(
        userSegs[1].querySelector<HTMLElement>('[data-delivery-notice="true"]'),
      ).toBeNull();

      const alerts = host.querySelectorAll<HTMLElement>(
        '[data-delivery-notice="true"][role="alert"]',
      );
      expect(alerts).toHaveLength(1);
      expect(alerts[0].textContent).toContain("Неизвестно, дошло ли сообщение");
    } finally {
      unmount(component);
    }
  });

  it("renders a conflict alert instead of endless dispatching when a turnless attempt gets receipts for different turnIds in either order", () => {
    for (const firstTurnFirst of [true, false]) {
      const events: StreamEvent[] = [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          createdAt: "2026-06-01T10:15:00Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Ambiguous turnless send",
            inputMode: "send",
            deliveryAttemptId: "att-ambig",
            deliveryState: "dispatching",
          },
        },
        {
          seq: firstTurnFirst ? 2 : 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "t-1",
          createdAt: "2026-06-01T10:15:01Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-ambig",
            deliveryState: "delivered",
          },
        },
        {
          seq: firstTurnFirst ? 3 : 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "t-2",
          createdAt: "2026-06-01T10:15:02Z",
          payload: {
            kind: "turn",
            status: "started",
            deliveryAttemptId: "att-ambig",
            deliveryState: "delivered",
          },
        },
      ];

      const component = mount(StreamFeed, {
        target: host,
        props: {
          nodeId: "node-local",
          sessionId: "sess-1",
          streamId: "stream-root",
          events,
          streams: [makeStream()],
          sessionStatus: "running",
          nested: true,
        },
      });

      try {
        flushSync();
        const notice = host.querySelector<HTMLElement>(
          '[data-delivery-notice="true"]',
        )!;
        expect(notice).not.toBeNull();
        expect(notice.getAttribute("role")).toBe("alert");
        expect(notice.textContent).toContain(
          "Противоречивые сведения о доставке",
        );
        expect(notice.textContent).toContain(
          "Сведения о доставке противоречат друг другу.",
        );
        expect(notice.textContent).toContain(NO_AUTO_RETRY_NOTE);
        expect(notice.textContent).not.toContain("Отправляется...");
        expect(notice.textContent).not.toContain("Сообщение не отправлено");
        expect(notice.textContent).not.toContain("Сообщение не принято");
        expect(notice.textContent).not.toContain("Неизвестно, дошло ли сообщение");
        expect(host.textContent).not.toContain("Выполняется...");
      } finally {
        unmount(component);
      }
    }
  });

  it("renders executor rejection with safe rpc code and uncertain ack end-to-end while keeping original text copyable", () => {
    const mk = (seq: number, payload: StreamEvent["payload"], streamId = "stream-root"): StreamEvent => ({
      seq,
      sessionId: "sess-1",
      streamId,
      turnId: "t-rej",
      createdAt: "2026-06-01T10:15:00Z",
      payload,
    });
    const events: StreamEvent[] = [
      mk(1, { kind: "message", role: "user", text: "Send rejected by RPC", inputMode: "send", deliveryAttemptId: "att-send-rej", deliveryState: "dispatching" }),
      mk(2, { kind: "turn", status: "started", deliveryAttemptId: "att-send-rej", deliveryEvidence: "written" }),
      mk(3, { kind: "turn", status: "failed", deliveryAttemptId: "att-send-rej", deliveryEvidence: "rejected", errorCode: "rpc_error_-32600" }),
      mk(4, { kind: "turn", status: "failed", deliveryAttemptId: "att-send-rej", deliveryState: "not_sent" }, ""),
      mk(5, { kind: "message", role: "user", text: "Uncertain then acked", inputMode: "steer", deliveryAttemptId: "att-unc-ack", deliveryState: "dispatching" }),
      mk(6, { kind: "turn", status: "started", deliveryAttemptId: "att-unc-ack", deliveryEvidence: "acknowledged" }),
      mk(7, { kind: "turn", status: "uncertain", deliveryAttemptId: "att-unc-ack", deliveryState: "uncertain" }, ""),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: { nodeId: "node-local", sessionId: "sess-1", streamId: "stream-root", events, streams: [makeStream()], sessionStatus: "running", nested: true },
    });

    try {
      flushSync();
      const sendRejEl = host.querySelector<HTMLElement>('[data-message-id="attempt-att-send-rej"]')!;
      expect(sendRejEl.textContent).toContain("Send rejected by RPC");
      expect(sendRejEl.querySelector('[data-copy-message="true"]')).not.toBeNull();
      expect(sendRejEl.textContent).toContain("Исполнитель отклонил сообщение");
      expect(sendRejEl.textContent).toContain("Код отказа: rpc_error_-32600");
      expect(sendRejEl.textContent).toContain(NO_AUTO_RETRY_NOTE);
      expect(sendRejEl.textContent).not.toContain("противоречат");
      expect(host.textContent).not.toContain("Выполняется...");

      const uncAckEl = host.querySelector<HTMLElement>('[data-message-id="attempt-att-unc-ack"]')!;
      expect(uncAckEl.textContent).toContain("Исполнитель подтвердил получение сообщения");
      expect(uncAckEl.textContent).toContain("Применение сообщения этим не доказано.");
      expect(uncAckEl.textContent).toContain("Квитанция отправки была неопределённой.");
      expect(uncAckEl.textContent).not.toMatch(/Неизвестно, дошло ли|;/);
    } finally {
      unmount(component);
    }
  });

  it("clears dispatching notice on primary send when both written evidence and delivered receipt exist", () => {
    const mk = (seq: number, payload: StreamEvent["payload"], streamId = "stream-root"): StreamEvent => ({
      seq,
      sessionId: "sess-1",
      streamId,
      turnId: "t-agy",
      createdAt: "2026-06-01T10:15:00Z",
      payload,
    });
    const events: StreamEvent[] = [
      mk(1, {
        kind: "message",
        role: "user",
        text: "Run diagnostics",
        inputMode: "send",
        deliveryAttemptId: "att-agy-1",
        deliveryState: "dispatching",
      }),
      mk(2, {
        kind: "turn",
        status: "started",
        deliveryAttemptId: "att-agy-1",
        deliveryEvidence: "written",
      }),
      mk(3, {
        kind: "turn",
        status: "started",
        deliveryAttemptId: "att-agy-1",
        deliveryState: "delivered",
      }),
      mk(4, {
        kind: "tool_call",
        toolCallId: "tc-1",
        name: "read",
        category: "read",
        status: "completed",
        summary: "README.md",
      }),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "running",
        nested: true,
      },
    });

    try {
      flushSync();
      const msgEl = host.querySelector<HTMLElement>('[data-message-id="attempt-att-agy-1"]')!;
      expect(msgEl.querySelector('[data-delivery-notice="true"]')).toBeNull();
      expect(msgEl.textContent).not.toContain("Отправляется...");
    } finally {
      unmount(component);
    }
  });

  it("hides TurnCard waiting placeholder while StartupChecklist is active and avoids misleading 'Думаю' before agent activity", () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t1",
        createdAt: "2026-06-01T10:15:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Start session",
          inputMode: "send",
          deliveryState: "delivered",
        },
      },
    ];
    const startupSteps = [
      { id: "prepare-session", label: "Подготовка сессии", status: "done" as const },
      { id: "deliver-prompt", label: "Ожидание первого ответа", status: "active" as const },
    ];

    const withChecklist = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "running",
        startupSteps,
      },
    });
    try {
      flushSync();
      expect(host.querySelector('[data-testid="session-startup-checklist"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="turn-waiting-status"]')).toBeNull();
      expect(host.textContent).not.toContain("Думаю");
    } finally {
      unmount(withChecklist);
    }

    const withoutChecklist = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "running",
        nested: true,
      },
    });
    try {
      flushSync();
      const waiting = host.querySelector('[data-testid="turn-waiting-status"]');
      expect(waiting?.textContent?.trim()).toBe("Ожидание ответа…");
      expect(host.textContent).not.toContain("Думаю");
    } finally {
      unmount(withoutChecklist);
    }

    const dispatchingEvents: StreamEvent[] = [
      {
        ...events[0],
        payload: {
          kind: "message",
          role: "user",
          text: "Dispatching message",
          inputMode: "send",
          deliveryState: "dispatching",
        },
      },
    ];
    const dispatchingView = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events: dispatchingEvents,
        streams: [makeStream()],
        sessionStatus: "running",
        nested: true,
      },
    });
    try {
      flushSync();
      expect(host.querySelector('[data-testid="turn-waiting-status"]')?.textContent?.trim()).toBe(
        "Передача сообщения…",
      );
      expect(host.textContent).not.toContain("Думаю");
    } finally {
      unmount(dispatchingView);
    }
  });

  it("hides historical primary uncertain notice when the interrupted turn already has agent output, while keeping it on turns without output", () => {
    const events: StreamEvent[] = [
      // Turn 1: primary message got executed (tool call + assistant reply) then interrupted with historical uncertain evidence.
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "без тикета, full send",
          inputMode: "send",
          deliveryAttemptId: "att-with-output",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:01Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-with-output",
          deliveryState: "delivered",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-with-output",
          deliveryEvidence: "written",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:03Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-1",
          name: "run_command",
          category: "bash",
          status: "completed",
          summary: "go test ./...",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:04Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Запущены базовые прогоны тестов.",
        },
      },
      {
        seq: 6,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:05Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-with-output",
          deliveryEvidence: "uncertain",
          errorCode: "agy_prompt_cancelled",
        },
      },
      {
        seq: 7,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-with-output",
        createdAt: "2026-06-01T10:20:06Z",
        payload: { kind: "turn", status: "interrupted" },
      },
      // Turn 2: interrupted before any agent output arrived -> warning must stay visible with safe reason.
      {
        seq: 8,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-no-output",
        createdAt: "2026-06-01T10:21:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Cancelled before reply",
          inputMode: "send",
          deliveryAttemptId: "att-no-output",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 9,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-no-output",
        createdAt: "2026-06-01T10:21:01Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-no-output",
          deliveryState: "delivered",
        },
      },
      {
        seq: 10,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-no-output",
        createdAt: "2026-06-01T10:21:02Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-no-output",
          deliveryEvidence: "uncertain",
          errorCode: "agy_prompt_cancelled",
        },
      },
      {
        seq: 11,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-no-output",
        createdAt: "2026-06-01T10:21:03Z",
        payload: { kind: "turn", status: "interrupted" },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "interrupted",
        nested: true,
      },
    });
    try {
      flushSync();

      const withOutput = host.querySelector<HTMLElement>('[data-message-id="attempt-att-with-output"]')!;
      expect(withOutput).not.toBeNull();
      expect(withOutput.querySelector('[data-delivery-notice="true"]')).toBeNull();

      const withoutOutput = host.querySelector<HTMLElement>('[data-message-id="attempt-att-no-output"]')!;
      expect(withoutOutput).not.toBeNull();
      const notice = withoutOutput.querySelector('[data-delivery-notice="true"]');
      expect(notice).not.toBeNull();
      expect(notice?.textContent).toContain("Неизвестно, обработано ли сообщение");
      expect(notice?.textContent).toContain("Выполнение хода было прервано.");
      expect(notice?.textContent).toContain("Проверьте историю чата перед повторной отправкой.");
      expect(notice?.textContent?.toLowerCase()).not.toContain("журнал");
    } finally {
      unmount(component);
    }
  });

  it("applies the same activity guardrails to UpdateResumeDivider, compaction-only turns, and turnless messages", () => {
    const events: StreamEvent[] = [
      // Turn 1: update_resume with agent output -> historical uncertain notice suppressed.
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-resume-ok",
        createdAt: "2026-06-01T10:22:00Z",
        payload: {
          kind: "message",
          role: "user",
          origin: "update_resume",
          text: "ZAVOD server restarted to apply an update...",
          inputMode: "send",
          deliveryAttemptId: "att-resume-ok",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-resume-ok",
        createdAt: "2026-06-01T10:22:01Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-resume-ok",
          deliveryState: "delivered",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-resume-ok",
        createdAt: "2026-06-01T10:22:02Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Continuing after restart.",
        },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-resume-ok",
        createdAt: "2026-06-01T10:22:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-resume-ok",
          deliveryEvidence: "uncertain",
          errorCode: "agy_prompt_cancelled",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-resume-ok",
        createdAt: "2026-06-01T10:22:04Z",
        payload: { kind: "turn", status: "interrupted" },
      },
      // Turn 2: compaction-only turn (e.g. turnless auto-compaction attached to current turn) must NOT suppress uncertain notice.
      {
        seq: 6,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-compaction-only",
        createdAt: "2026-06-01T10:23:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Prompt followed only by compaction",
          inputMode: "send",
          deliveryAttemptId: "att-compaction-only",
          deliveryState: "dispatching",
        },
      },
      {
        seq: 7,
        sessionId: "sess-1",
        streamId: "",
        turnId: "t-compaction-only",
        createdAt: "2026-06-01T10:23:01Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-compaction-only",
          deliveryState: "delivered",
        },
      },
      {
        seq: 8,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-06-01T10:23:02Z",
        payload: {
          kind: "compaction",
          summary: "Auto-compacted",
        },
      },
      {
        seq: 9,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-compaction-only",
        createdAt: "2026-06-01T10:23:03Z",
        payload: {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-compaction-only",
          deliveryEvidence: "uncertain",
          errorCode: "transport_closed",
        },
      },
      {
        seq: 10,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-compaction-only",
        createdAt: "2026-06-01T10:23:04Z",
        payload: { kind: "turn", status: "interrupted" },
      },
      // Turn 3: turnless message + assistant text must NOT suppress uncertain notice.
      {
        seq: 11,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-06-01T10:24:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Turnless uncertain prompt",
          inputMode: "send",
          deliveryAttemptId: "att-turnless",
          deliveryState: "uncertain",
        },
      },
      {
        seq: 12,
        sessionId: "sess-1",
        streamId: "stream-root",
        createdAt: "2026-06-01T10:24:01Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Turnless reply",
        },
      },
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        nodeId: "node-local",
        sessionId: "sess-1",
        streamId: "stream-root",
        events,
        streams: [makeStream()],
        sessionStatus: "interrupted",
        nested: true,
      },
    });
    try {
      flushSync();

      const resumeSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-resume-ok"]')!;
      expect(resumeSeg).not.toBeNull();
      expect(resumeSeg.querySelector('[data-delivery-notice="true"]')).toBeNull();

      const compactionSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-compaction-only"]')!;
      expect(compactionSeg).not.toBeNull();
      const compactionNotice = compactionSeg.querySelector('[data-delivery-notice="true"]');
      expect(compactionNotice).not.toBeNull();
      expect(compactionNotice?.textContent).toContain("Соединение с процессом исполнителя закрылось.");

      const turnlessSeg = host.querySelector<HTMLElement>('[data-message-id="attempt-att-turnless"]')!;
      expect(turnlessSeg).not.toBeNull();
      expect(turnlessSeg.querySelector('[data-delivery-notice="true"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });
});
