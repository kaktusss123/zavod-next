import { flushSync } from "svelte";
import { vi } from "vitest";
import type {
  Session,
  SessionSummary,
  Stream,
  StreamEvent,
} from "../../gen/client.js";
import type { AppStores } from "../../stores/app.svelte.js";
import {
  createTestStores,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

export {
  installReadingGeometryMock,
  type ReadingGeometryMock,
} from "./readingGeometryMock.js";

export function createConnectedTestStores(): AppStores {
  const stores = createTestStores();
  vi.spyOn(stores.ws, "send").mockReturnValue(true);
  return stores;
}

export function makeSessionSummary(
  overrides: Partial<SessionSummary> & {
    id: string;
    nodeId: string;
    title: string;
  },
): SessionSummary {
  return {
    harness: "codex",
    status: "idle",
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    queuePaused: false,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:01:00Z",
    ...overrides,
  };
}

export function deliverSnapshot(
  stores: AppStores,
  params: {
    nodeId: string;
    sessionId: string;
    title: string;
    nodeEpoch: string;
    events: StreamEvent[];
    archivedAt?: string;
    streams?: Stream[];
    seq?: number;
  },
): void {
  const subId = stores.session.activeSubId;
  if (!subId) throw new Error("Expected activeSubId");
  const session: Session = makeSession({
    id: params.sessionId,
    title: params.title,
    ...(params.archivedAt ? { archivedAt: params.archivedAt } : {}),
  });
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId: params.nodeId,
    sessionId: params.sessionId,
    nodeEpoch: params.nodeEpoch,
    seq: params.seq ?? Math.max(1, params.events.length),
    state: {
      session,
      streams: params.streams ?? [
        makeRootStream({ sessionId: params.sessionId }),
      ],
      events: params.events,
      queue: [],
      dialogs: [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
}

export async function settleFrames(count = 6): Promise<void> {
  for (let i = 0; i < count; i += 1) {
    await new Promise((resolve) => setTimeout(resolve, 0));
    flushSync();
  }
}

export function buildSixtyParagraphEvents(
  sessionId: string,
  opts?: { paragraph27Text?: string },
): StreamEvent[] {
  const paragraphs = Array.from({ length: 60 }, (_, idx) =>
    idx === 26 && opts?.paragraph27Text !== undefined
      ? opts.paragraph27Text
      : `Paragraph ${idx + 1} with steady content marker${idx + 1}.`,
  ).join("\n\n");
  return [
    {
      seq: 1,
      sessionId,
      streamId: "stream-root",
      turnId: "turn-1",
      createdAt: "2026-12-06T00:00:00Z",
      payload: {
        kind: "message",
        role: "user",
        text: "Write 60 paragraphs",
        delta: false,
      },
    },
    {
      seq: 2,
      sessionId,
      streamId: "stream-root",
      turnId: "turn-1",
      createdAt: "2026-12-06T00:00:01Z",
      payload: {
        kind: "message",
        role: "assistant",
        text: paragraphs,
        delta: false,
      },
    },
    {
      seq: 3,
      sessionId,
      streamId: "stream-root",
      turnId: "turn-1",
      createdAt: "2026-12-06T00:00:02Z",
      payload: {
        kind: "turn",
        status: "completed",
      },
    },
  ];
}

export function makeMultiTurnEvents(
  sessionId: string,
  streamId: string,
  turnCount: number,
  opts?: {
    anchorTurnNumber?: number;
    includeActionTurnNumber?: number;
    skipTurnNumber?: number;
  },
): StreamEvent[] {
  const events: StreamEvent[] = [];
  let seq = 1;
  for (let n = 1; n <= turnCount; n += 1) {
    if (opts?.skipTurnNumber === n) continue;
    const turnId = `turn-${n}`;
    events.push({
      seq: seq++,
      sessionId,
      streamId,
      turnId,
      createdAt: "2026-12-06T00:00:00Z",
      payload: {
        kind: "message",
        role: "user",
        text: `Question ${n}`,
        delta: false,
      },
    });
    if (opts?.includeActionTurnNumber === n) {
      events.push({
        seq: seq++,
        sessionId,
        streamId,
        turnId,
        createdAt: "2026-12-06T00:00:01Z",
        payload: {
          kind: "tool_call",
          toolCallId: `tool-${n}`,
          name: "read_file",
          category: "read",
          status: "completed",
          summary: "README.md",
          output: "Tool output payload",
          rawArguments: '{"path":"README.md"}',
        },
      });
    }
    const text =
      opts?.anchorTurnNumber === n
        ? [
            `Opening paragraph of turn ${n}.`,
            "",
            `Second paragraph with target token anchor38 inside markdown body.`,
            "",
            `Closing paragraph of turn ${n}.`,
          ].join("\n")
        : `Assistant reply for turn ${n}.`;
    events.push({
      seq: seq++,
      sessionId,
      streamId,
      turnId,
      createdAt: "2026-12-06T00:00:02Z",
      payload: {
        kind: "message",
        role: "assistant",
        text,
        delta: false,
      },
    });
    events.push({
      seq: seq++,
      sessionId,
      streamId,
      turnId,
      createdAt: "2026-12-06T00:00:03Z",
      payload: {
        kind: "turn",
        status: "completed",
      },
    });
  }
  return events;
}

export function getFeedScroll(host: ParentNode): HTMLElement {
  const el = host.querySelector<HTMLElement>(
    '[data-testid="stream-feed"] .overflow-y-auto',
  );
  if (!el) throw new Error("Expected feed scroll container");
  return el;
}

export function scrollElementToOffset(
  feedScroll: HTMLElement,
  element: HTMLElement,
  desiredOffsetPx: number,
): void {
  const currentOffset =
    element.getBoundingClientRect().top -
    feedScroll.getBoundingClientRect().top;
  feedScroll.scrollTop = Math.max(
    0,
    feedScroll.scrollTop + (currentOffset - desiredOffsetPx),
  );
  feedScroll.dispatchEvent(new Event("scroll"));
}

export function selectTextInElement(element: HTMLElement, token: string): void {
  const textNode = element.firstChild;
  if (!(textNode instanceof Text)) {
    throw new Error("Expected firstChild to be a Text node");
  }
  const start = textNode.data.indexOf(token);
  if (start < 0) {
    throw new Error(`Token "${token}" not found in "${textNode.data}"`);
  }
  const range = document.createRange();
  range.setStart(textNode, start);
  range.setEnd(textNode, start + token.length);
  const sel = window.getSelection();
  if (!sel) throw new Error("Expected window selection");
  sel.removeAllRanges();
  sel.addRange(range);
  document.dispatchEvent(new Event("selectionchange"));
}

export function clickSessionCard(
  root: ParentNode,
  nodeId: string,
  sessionId: string,
): HTMLButtonElement {
  const btn = root.querySelector<HTMLButtonElement>(
    `[data-testid="session-card-${nodeId}-${sessionId}"] button[data-session-select-btn="true"]`,
  );
  if (!btn) {
    throw new Error(`Expected session card button for ${nodeId}/${sessionId}`);
  }
  btn.click();
  return btn;
}
