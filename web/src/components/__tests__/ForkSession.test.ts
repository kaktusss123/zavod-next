import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Capabilities, Stream, StreamEvent } from "../../gen/client.js";
import { projectStreamTurns, type XRayMessage } from "../../lib/xray.js";
import ForkSessionModal from "../feed/ForkSessionModal.svelte";
import TurnCard from "../feed/TurnCard.svelte";
import UserMessageBubble from "../feed/UserMessageBubble.svelte";

function makeStream(): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "Main",
    harness: "pi",
    modelId: "anthropic/claude-sonnet",
    status: "running",
    startedAt: "2026-12-22T10:00:00.000Z",
  };
}

function makeEvent(
  seq: number,
  payload: StreamEvent["payload"],
  extra: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: "turn-1",
    payload,
    createdAt: "2026-12-22T10:15:00.000Z",
    ...extra,
  };
}

describe("Session fork UI triggers and modal", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
    vi.restoreAllMocks();
  });

  it("renders fork button on user bubbles and assistant replies and invokes callback with the anchor message", () => {
    const onFork = vi.fn();
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Hello agent" }),
      makeEvent(2, { kind: "message", role: "assistant", text: "Hello user" }),
      makeEvent(3, { kind: "turn", status: "completed" }),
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
        onForkMessage: onFork,
      },
    });
    flushSync();

    const userForkBtn = target.querySelector<HTMLButtonElement>(
      '[data-testid="user-fork-btn"]',
    );
    const asstForkBtn = target.querySelector<HTMLButtonElement>(
      '[data-testid="assistant-fork-btn"]',
    );
    expect(userForkBtn).not.toBeNull();
    expect(asstForkBtn).not.toBeNull();

    // Timestamp stays to the right of both copy and fork buttons in .msg-tools.
    const tools = target.querySelector<HTMLElement>(".msg-tools")!;
    const copyBtn = tools.querySelector<HTMLButtonElement>(
      '[data-testid="assistant-copy-btn"]',
    )!;
    const timeEl = tools.querySelector<HTMLTimeElement>("time.stampR")!;
    const children = Array.from(tools.children);
    expect(children.indexOf(copyBtn)).toBeLessThan(children.indexOf(asstForkBtn!));
    expect(children.indexOf(asstForkBtn!)).toBeLessThan(children.indexOf(timeEl));

    userForkBtn!.click();
    asstForkBtn!.click();
    expect(onFork).toHaveBeenCalledTimes(2);
    expect(onFork.mock.calls[0]![0]).toMatchObject({ role: "user", seq: 1, text: "Hello agent" });
    expect(onFork.mock.calls[1]![0]).toMatchObject({ role: "assistant", seq: 2, text: "Hello user" });

    unmount(comp);
  });

  it("hides user fork button when message has seq=0 or delivery failure", () => {
    const onFork = vi.fn();
    const pendingMsg: XRayMessage = {
      id: "pending-1",
      seq: 0,
      role: "user",
      text: "Not committed yet",
      createdAt: "2026-12-22T10:15:00.000Z",
      attachments: [],
      deliveryState: "dispatching",
      streaming: false,
    };
    const comp = mount(UserMessageBubble, {
      target,
      props: {
        segmentId: "seg-1",
        message: pendingMsg,
        onForkMessage: onFork,
      },
    });
    flushSync();
    expect(target.querySelector('[data-testid="user-fork-btn"]')).toBeNull();
    unmount(comp);
  });

  it("ForkSessionModal displays role-specific copy, honest agy hint, editable title, and submits chosen options", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    const caps: Capabilities[] = [
      {
        harness: "agy",
        availability: "ready",
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: [],
        models: [],
      },
      {
        harness: "pi",
        availability: "ready",
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "written_to_stdin",
        permissionModes: [],
        models: [],
      },
    ];
    const msg: XRayMessage = {
      id: "m-2",
      seq: 2,
      role: "assistant",
      text: "Detailed architectural proposal",
      createdAt: "2026-12-22T10:15:00.000Z",
      attachments: [],
      streaming: false,
    };

    const comp = mount(ForkSessionModal, {
      target,
      props: {
        target: { nodeId: "node-1", sessionId: "sess-1", message: msg, isTip: false },
        sourceTitle: "Refactor auth",
        sourceHarness: "agy",
        capabilities: caps,
        submitting: false,
        error: null,
        onConfirm,
        onCancel,
      },
    });
    flushSync();

    const modal = document.body.querySelector<HTMLElement>(
      '[data-testid="fork-session-modal"]',
    )!;
    expect(modal).not.toBeNull();
    expect(modal.textContent).toContain("От ответа агента");
    expect(
      modal.querySelector('[data-testid="fork-transfer-hint"]')?.textContent,
    ).toContain("сводку и транскрипт");

    const titleInput = modal.querySelector<HTMLInputElement>(
      '[data-testid="fork-title-input"]',
    )!;
    expect(titleInput.value).toBe("Refactor auth (ветка)");
    titleInput.value = "Alternative branch";
    titleInput.dispatchEvent(new Event("input", { bubbles: true }));

    const harnessSelect = modal.querySelector<HTMLSelectElement>(
      '[data-testid="fork-harness-select"]',
    )!;
    harnessSelect.value = "pi";
    harnessSelect.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();

    modal
      .querySelector<HTMLButtonElement>('[data-testid="fork-confirm-btn"]')!
      .click();
    flushSync();

    expect(onConfirm).toHaveBeenCalledWith({
      title: "Alternative branch",
      harness: "pi",
    });

    unmount(comp);
  });
});
