import { describe, expect, it, vi } from "vitest";
import type {
  Session,
  SessionSnapshotState,
  SessionSummary,
  Stream,
  StreamEvent,
  WSClientFrame,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { ComposerStore } from "../composer.svelte.js";
import { SessionStore } from "../session.svelte.js";
import { ShellStore } from "../shell.svelte.js";

function makeSessionSummary(
  nodeId: string,
  id: string,
  title: string,
): SessionSummary {
  return {
    id,
    nodeId,
    title,
    harness: "pi",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

function makeSession(id: string, title = "Task"): Session {
  return {
    id,
    title,
    harness: "pi",
    workspaceDir: `/tmp/${id}`,
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    sandboxRestartRequired: false,
    createdAt: "2026-01-01T00:00:00Z",
    updatedAt: "2026-01-01T00:00:00Z",
  };
}

function makeRootStream(sessionId: string): Stream {
  return {
    id: `stream-${sessionId}`,
    sessionId,
    role: "root",
    title: "Main",
    harness: "pi",
    status: "running",
    startedAt: "2026-01-01T00:00:00Z",
  };
}

function makeSnapshotState(
  sessionId: string,
  events: StreamEvent[] = [],
): SessionSnapshotState {
  return {
    session: makeSession(sessionId),
    streams: [makeRootStream(sessionId)],
    events,
    queue: [],
    dialogs: [],
    projects: [],
    sandboxRestartRequired: false,
  };
}

function createFakeTransport() {
  const sent: WSClientFrame[] = [];
  return {
    sent,
    send(frame: WSClientFrame): boolean {
      sent.push(frame);
      return true;
    },
  };
}

function createMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unimplemented = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unimplemented,
    createSession: unimplemented,
    patchSession: unimplemented,
    deleteSession: unimplemented,
    submitInput: unimplemented,
    updateQueuedMessage: unimplemented,
    deleteQueuedMessage: unimplemented,
    resumeQueue: unimplemented,
    stopSession: unimplemented,
    respondDialog: unimplemented,
    attachProject: unimplemented,
    detachProject: unimplemented,
    inspectWorkspace: unimplemented,
    getLocalDiff: unimplemented,
    readSessionFile: unimplemented,
    uploadSessionFile: unimplemented,
    ...overrides,
  };
}

describe("ShellStore & SessionStore cursor isolation and WS lifecycle", () => {
  it("shell.delta(seq=105) does NOT block session.events(seq=104) on the same node", () => {
    const transport = createFakeTransport();
    const shell = new ShellStore(transport);
    const session = new SessionStore(transport);

    // Initialize shell slice for work-mac at seq=100
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "work-mac",
      nodeEpoch: "epoch-1",
      seq: 100,
      items: [makeSessionSummary("work-mac", "sess-A", "Alpha")],
    });

    // Open session A and receive snapshot at seq=100
    const subId = session.open("work-mac", "sess-A");
    session.handleFrame({
      type: "session.snapshot",
      subId,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 100,
      state: makeSnapshotState("sess-A"),
    });

    // Shell advances to seq=105 on the SAME node
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "work-mac",
      nodeEpoch: "epoch-1",
      seq: 105,
      upserts: [makeSessionSummary("work-mac", "sess-B", "Beta")],
      removedIds: [],
    });

    expect(shell.shellCursor["work-mac"]).toEqual({
      nodeEpoch: "epoch-1",
      seq: 105,
    });
    expect(session.getCursor("work-mac", "sess-A")).toEqual({
      nodeEpoch: "epoch-1",
      seq: 100,
    });

    // Session event at seq=104 MUST still be applied!
    const ev104: StreamEvent = {
      seq: 104,
      sessionId: "sess-A",
      streamId: "stream-sess-A",
      createdAt: "2026-01-01T00:01:00Z",
      payload: {
        kind: "message",
        role: "assistant",
        text: "Applied despite shell seq 105",
      },
    };

    session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [ev104],
    });

    expect(session.events).toHaveLength(1);
    expect(session.events[0].seq).toBe(104);
    expect(session.getCursor("work-mac", "sess-A")).toEqual({
      nodeEpoch: "epoch-1",
      seq: 104,
    });
  });

  it("switching from session A to B changes activeSubId and drops late frames for A", () => {
    const transport = createFakeTransport();
    let seqId = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++seqId}`);

    const subA = session.open("work-mac", "sess-A");
    expect(subA).toBe("sub-1");
    session.handleFrame({
      type: "session.snapshot",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 10,
      state: makeSnapshotState("sess-A"),
    });
    expect(session.session?.id).toBe("sess-A");

    // Switch to session B
    const subB = session.open("work-mac", "sess-B");
    expect(subB).toBe("sub-2");
    expect(session.activeSubId).toBe(subB);
    expect(subB).not.toBe(subA);

    // Must have sent unsubscribe for subA and subscribe for subB
    expect(transport.sent).toContainEqual({
      type: "unsubscribe.session",
      subId: subA,
    });
    expect(transport.sent).toContainEqual({
      type: "subscribe.session",
      subId: subB,
      nodeId: "work-mac",
      sessionId: "sess-B",
    });

    // Receive snapshot for B
    session.handleFrame({
      type: "session.snapshot",
      subId: subB,
      nodeId: "work-mac",
      sessionId: "sess-B",
      nodeEpoch: "epoch-1",
      seq: 20,
      state: makeSnapshotState("sess-B"),
    });
    expect(session.session?.id).toBe("sess-B");
    expect(session.events).toHaveLength(0);

    // Late frames for session A (with subA or even mismatched sessionId) MUST be dropped
    session.handleFrame({
      type: "session.events",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 11,
          sessionId: "sess-A",
          streamId: "stream-sess-A",
          createdAt: "2026-01-01T00:02:00Z",
          payload: { kind: "message", role: "assistant", text: "Late frame A" },
        },
      ],
    });
    session.handleFrame({
      type: "session.snapshot",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      nodeEpoch: "epoch-1",
      seq: 12,
      state: makeSnapshotState("sess-A"),
    });
    session.handleFrame({
      type: "session.resync_required",
      subId: subA,
      nodeId: "work-mac",
      sessionId: "sess-A",
      reason: "seq_gap",
    });

    expect(session.session?.id).toBe("sess-B");
    expect(session.activeSubId).toBe(subB);
    expect(session.events).toHaveLength(0);
    expect(session.resyncing).toBe(false);
  });

  it("shell.snapshot(nodeId=mac) updates ONLY mac slice and leaves home-vm untouched", () => {
    const transport = createFakeTransport();
    const shell = new ShellStore(transport);

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "home-vm",
      nodeEpoch: "vm-epoch-1",
      seq: 42,
      items: [makeSessionSummary("home-vm", "vm-1", "VM Task 1")],
    });

    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-epoch-1",
      seq: 10,
      items: [makeSessionSummary("mac", "mac-1", "Mac Task 1")],
    });

    // Replace mac snapshot with new epoch and items
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "mac",
      nodeEpoch: "mac-epoch-2",
      seq: 3,
      items: [
        makeSessionSummary("mac", "mac-2", "Mac Task 2"),
        makeSessionSummary("mac", "mac-3", "Mac Task 3"),
      ],
    });

    // mac updated
    expect(shell.sessionsByNode["mac"].map((s) => s.id)).toEqual([
      "mac-2",
      "mac-3",
    ]);
    expect(shell.shellCursor["mac"]).toEqual({
      nodeEpoch: "mac-epoch-2",
      seq: 3,
    });

    // home-vm completely untouched
    expect(shell.sessionsByNode["home-vm"].map((s) => s.id)).toEqual(["vm-1"]);
    expect(shell.shellCursor["home-vm"]).toEqual({
      nodeEpoch: "vm-epoch-1",
      seq: 42,
    });
  });

  it("session.resync_required(reason='node_reconnected') resubscribes active session automatically without reload", () => {
    const transport = createFakeTransport();
    let seqId = 0;
    const session = new SessionStore(transport, undefined, () => `sub-${++seqId}`);

    const firstSubId = session.open("work-mac", "sess-office");
    session.handleFrame({
      type: "session.snapshot",
      subId: firstSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      nodeEpoch: "epoch-1",
      seq: 50,
      state: makeSnapshotState("sess-office"),
    });

    transport.sent.length = 0;

    // Hub notifies that remote node reconnected
    session.handleFrame({
      type: "session.resync_required",
      subId: firstSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      reason: "node_reconnected",
    });

    expect(session.resyncing).toBe(true);
    expect(session.lastResyncReason).toBe("node_reconnected");
    expect(session.activeSubId).not.toBe(firstSubId);
    const secondSubId = session.activeSubId!;

    // Must unsubscribe old subId and subscribe with new subId WITHOUT afterSeq/afterEpoch
    expect(transport.sent).toEqual([
      { type: "unsubscribe.session", subId: firstSubId },
      {
        type: "subscribe.session",
        subId: secondSubId,
        nodeId: "work-mac",
        sessionId: "sess-office",
      },
    ]);

    // Fresh snapshot from reconnected node clears resyncing and populates new turns
    session.handleFrame({
      type: "session.snapshot",
      subId: secondSubId,
      nodeId: "work-mac",
      sessionId: "sess-office",
      nodeEpoch: "epoch-2",
      seq: 65,
      state: makeSnapshotState("sess-office", [
        {
          seq: 65,
          sessionId: "sess-office",
          streamId: "stream-sess-office",
          createdAt: "2026-01-01T01:00:00Z",
          payload: {
            kind: "message",
            role: "assistant",
            text: "Offline office turn synced cleanly",
          },
        },
      ]),
    });

    expect(session.resyncing).toBe(false);
    expect(session.events).toHaveLength(1);
    expect(session.getCursor("work-mac", "sess-office")).toEqual({
      nodeEpoch: "epoch-2",
      seq: 65,
    });
  });
});

describe("ComposerStore idempotency & dialog addressing", () => {
  it("retries composer input after 502 peer_outcome_uncertain with the EXACT original intakeCommandId", async () => {
    const receivedKeys: string[] = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        receivedKeys.push(idempotencyKey);
        attempt += 1;
        if (attempt === 1) {
          throw new ApiError(
            502,
            "peer_outcome_uncertain",
            "Peer tunnel dropped after forwarding command",
          );
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
          seq: 12,
        };
      },
    );

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `01960000-0000-7000-8000-00000000000${++generatedCount}`,
    );

    composer.setDraftText("work-mac", "sess-1", "Deploy migration");
    const firstResult = await composer.submitInput("work-mac", "sess-1", "send");

    expect(firstResult).toBeNull();
    const failedDraft = composer.getDraft("work-mac", "sess-1");
    expect(failedDraft.outcomeUncertain).toBe(true);
    expect(failedDraft.errorCode).toBe("peer_outcome_uncertain");
    expect(failedDraft.pendingSubmission?.commandId).toBe(
      "01960000-0000-7000-8000-000000000001",
    );

    // Retry MUST reuse the exact original intakeCommandId
    const retryResult = await composer.retryInput("work-mac", "sess-1");
    expect(retryResult).not.toBeNull();
    expect(retryResult?.replayed).toBe(true);
    expect(receivedKeys).toEqual([
      "01960000-0000-7000-8000-000000000001",
      "01960000-0000-7000-8000-000000000001",
    ]);
    expect(generatedCount).toBe(1);

    // After confirmed acceptance, draft and pendingSubmission are cleared
    const clearedDraft = composer.getDraft("work-mac", "sess-1");
    expect(clearedDraft.text).toBe("");
    expect(clearedDraft.pendingSubmission).toBeNull();
    expect(clearedDraft.outcomeUncertain).toBe(false);
  });

  it("retryInput resends EXACT original commandId, mode, text, and attachments even after editing the draft", async () => {
    const sentCalls: Array<{
      commandId: string;
      mode: string;
      text: string;
      attachmentIds: string[];
    }> = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        sentCalls.push({
          commandId: idempotencyKey,
          mode: body.mode,
          text: body.text,
          attachmentIds: (body.attachments ?? []).map((a) => a.id),
        });
        attempt += 1;
        if (attempt === 1) {
          throw new ApiError(
            502,
            "peer_outcome_uncertain",
            "Peer tunnel dropped after forwarding command",
          );
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
          seq: 25,
        };
      },
    );

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `01960000-0000-7000-8000-00000000000${++generatedCount}`,
    );

    const attOriginal = {
      id: "att-1",
      name: "plan.md",
      relativePath: "uploads/plan.md",
      mimeType: "text/markdown",
      sizeBytes: 120,
      createdAt: "2026-01-01T00:00:00Z",
    };
    const attEdited = {
      id: "att-2",
      name: "other.txt",
      relativePath: "uploads/other.txt",
      mimeType: "text/plain",
      sizeBytes: 42,
      createdAt: "2026-01-01T00:00:01Z",
    };

    composer.setDraftText("work-mac", "sess-1", "Original prompt");
    composer.setDraftMode("work-mac", "sess-1", "send");
    composer.addAttachment("work-mac", "sess-1", attOriginal);

    const firstResult = await composer.submitInput("work-mac", "sess-1");
    expect(firstResult).toBeNull();

    // User edits text, changes mode (send -> queue), and swaps attachments before clicking Retry (same ID)
    composer.setDraftText("work-mac", "sess-1", "Edited follow-up prompt");
    composer.setDraftMode("work-mac", "sess-1", "queue");
    composer.removeAttachment("work-mac", "sess-1", "att-1");
    composer.addAttachment("work-mac", "sess-1", attEdited);

    const pendingBeforeRetry = composer.getDraft("work-mac", "sess-1").pendingSubmission;
    expect(pendingBeforeRetry).toEqual({
      commandId: "01960000-0000-7000-8000-000000000001",
      mode: "send",
      text: "Original prompt",
      attachments: [attOriginal],
    });

    const retryResult = await composer.retryInput("work-mac", "sess-1");
    expect(retryResult).not.toBeNull();
    expect(generatedCount).toBe(1);
    expect(sentCalls).toEqual([
      {
        commandId: "01960000-0000-7000-8000-000000000001",
        mode: "send",
        text: "Original prompt",
        attachmentIds: ["att-1"],
      },
      {
        commandId: "01960000-0000-7000-8000-000000000001",
        mode: "send",
        text: "Original prompt",
        attachmentIds: ["att-1"],
      },
    ]);

    // Pending submission cleared, while the user's edited draft remains ready to send
    const afterRetry = composer.getDraft("work-mac", "sess-1");
    expect(afterRetry.pendingSubmission).toBeNull();
    expect(afterRetry.outcomeUncertain).toBe(false);
    expect(afterRetry.text).toBe("Edited follow-up prompt");
    expect(afterRetry.mode).toBe("queue");
    expect(afterRetry.attachments.map((a) => a.id)).toEqual(["att-2"]);
  });

  it("discardPendingSubmission clears uncertain retry state and submitting a new draft never mixes commandIds", async () => {
    const calls: Array<{ commandId: string; text: string; mode: string }> = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        calls.push({ commandId: idempotencyKey, text: body.text, mode: body.mode });
        attempt += 1;
        if (attempt === 1) {
          throw new Error("socket hang up");
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: false,
          deliveryState: "delivered",
          seq: 30,
        };
      },
    );

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `cmd-${++generatedCount}`,
    );

    composer.setDraftText("work-mac", "sess-2", "First attempt");
    await composer.submitInput("work-mac", "sess-2", "send");

    expect(composer.getDraft("work-mac", "sess-2").outcomeUncertain).toBe(true);
    expect(composer.getDraft("work-mac", "sess-2").pendingSubmission?.commandId).toBe("cmd-1");

    // Submitting a different edited draft without retryInput MUST use a brand-new commandId
    // and preserve the un-dismissed uncertain pendingSubmission.
    composer.setDraftText("work-mac", "sess-2", "Separate second draft");
    composer.setDraftMode("work-mac", "sess-2", "queue");
    const secondRes = await composer.submitInput("work-mac", "sess-2");
    expect(secondRes?.commandId).toBe("cmd-2");
    expect(calls).toEqual([
      { commandId: "cmd-1", text: "First attempt", mode: "send" },
      { commandId: "cmd-2", text: "Separate second draft", mode: "queue" },
    ]);
    expect(composer.getDraft("work-mac", "sess-2").pendingSubmission?.commandId).toBe("cmd-1");
    expect(composer.getDraft("work-mac", "sess-2").outcomeUncertain).toBe(true);

    // Operator explicitly dismisses the pending submission
    composer.discardPendingSubmission("work-mac", "sess-2");
    const afterDismiss = composer.getDraft("work-mac", "sess-2");
    expect(afterDismiss.pendingSubmission).toBeNull();
    expect(afterDismiss.outcomeUncertain).toBe(false);
    expect(afterDismiss.error).toBeNull();
  });

  it("preserves uncertain pendingSubmission A when submitting edited draft B fails with 503 node_offline", async () => {
    const calls: Array<{ commandId: string; mode: string; text: string }> = [];
    let attempt = 0;

    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(
      async (_nodeId, _sessionId, idempotencyKey, body) => {
        calls.push({
          commandId: idempotencyKey,
          mode: body.mode,
          text: body.text,
        });
        attempt += 1;
        if (attempt === 1) {
          throw new ApiError(
            502,
            "peer_outcome_uncertain",
            "Peer tunnel dropped after forwarding command A",
          );
        }
        if (attempt === 2) {
          throw new ApiError(
            503,
            "node_offline",
            "Target node is offline",
          );
        }
        return {
          commandId: idempotencyKey,
          mode: body.mode,
          accepted: true,
          replayed: true,
          deliveryState: "delivered",
          seq: 42,
        };
      },
    );

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `cmd-${++generatedCount}`,
    );

    // 1. Command A fails with 502 peer_outcome_uncertain
    composer.setDraftText("work-mac", "sess-3", "Command A payload");
    composer.setDraftMode("work-mac", "sess-3", "send");
    const resA = await composer.submitInput("work-mac", "sess-3");
    expect(resA).toBeNull();

    const afterA = composer.getDraft("work-mac", "sess-3");
    expect(afterA.outcomeUncertain).toBe(true);
    expect(afterA.pendingSubmission).toEqual({
      commandId: "cmd-1",
      mode: "send",
      text: "Command A payload",
      attachments: [],
    });

    // 2. Operator edits draft to B and submits; B fails with 503 node_offline
    composer.setDraftText("work-mac", "sess-3", "Draft B payload");
    composer.setDraftMode("work-mac", "sess-3", "queue");
    const resB = await composer.submitInput("work-mac", "sess-3");
    expect(resB).toBeNull();

    // pendingSubmission MUST still hold A (original commandId and body) with outcomeUncertain === true
    const afterB = composer.getDraft("work-mac", "sess-3");
    expect(afterB.outcomeUncertain).toBe(true);
    expect(afterB.errorCode).toBe("node_offline");
    expect(afterB.pendingSubmission).toEqual({
      commandId: "cmd-1",
      mode: "send",
      text: "Command A payload",
      attachments: [],
    });
    expect(afterB.text).toBe("Draft B payload");

    // 3. Subsequent retryInput MUST send A with its original commandId and body
    const retryRes = await composer.retryInput("work-mac", "sess-3");
    expect(retryRes).not.toBeNull();
    expect(retryRes?.commandId).toBe("cmd-1");
    expect(calls).toEqual([
      { commandId: "cmd-1", mode: "send", text: "Command A payload" },
      { commandId: "cmd-2", mode: "queue", text: "Draft B payload" },
      { commandId: "cmd-1", mode: "send", text: "Command A payload" },
    ]);

    const afterRetry = composer.getDraft("work-mac", "sess-3");
    expect(afterRetry.pendingSubmission).toBeNull();
    expect(afterRetry.outcomeUncertain).toBe(false);
    expect(afterRetry.text).toBe("Draft B payload");
  });

  it("keeps uncertain pendingSubmission A pinned across arbitrary new-draft errors until retry or discard", async () => {
    let attempt = 0;
    const submitInputMock = vi.fn<ZavodApi["submitInput"]>(async () => {
      attempt += 1;
      if (attempt === 1) {
        throw new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped");
      }
      if (attempt === 2) {
        throw new ApiError(502, "peer_outcome_uncertain", "Second draft also uncertain");
      }
      throw new ApiError(400, "bad_request", "Invalid draft");
    });

    let generatedCount = 0;
    const composer = new ComposerStore(
      createMockApi({ submitInput: submitInputMock }),
      () => `cmd-${++generatedCount}`,
    );

    composer.setDraftText("work-mac", "sess-4", "Original A");
    await composer.submitInput("work-mac", "sess-4", "send");

    // New draft B fails with 502 peer_outcome_uncertain -> A must NOT be overwritten
    composer.setDraftText("work-mac", "sess-4", "Draft B");
    await composer.submitInput("work-mac", "sess-4", "queue");
    expect(composer.getDraft("work-mac", "sess-4").pendingSubmission).toEqual({
      commandId: "cmd-1",
      mode: "send",
      text: "Original A",
      attachments: [],
    });
    expect(composer.getDraft("work-mac", "sess-4").outcomeUncertain).toBe(true);

    // New draft C fails with 400 bad_request -> A still pinned
    composer.setDraftText("work-mac", "sess-4", "Draft C");
    await composer.submitInput("work-mac", "sess-4", "send");
    expect(composer.getDraft("work-mac", "sess-4").pendingSubmission?.commandId).toBe(
      "cmd-1",
    );
    expect(composer.getDraft("work-mac", "sess-4").outcomeUncertain).toBe(true);

    // Only explicit discard releases A
    composer.discardPendingSubmission("work-mac", "sess-4");
    expect(composer.getDraft("work-mac", "sess-4").pendingSubmission).toBeNull();
    expect(composer.getDraft("work-mac", "sess-4").outcomeUncertain).toBe(false);
  });

  it("answering dialog requestId-A does NOT touch simultaneously open requestId-B", async () => {
    const respondDialogMock = vi.fn<ZavodApi["respondDialog"]>(
      async (_nodeId, _sessionId, requestId, idempotencyKey) => {
        return {
          commandId: idempotencyKey,
          requestId,
          replayed: false,
          state: "answered",
          deliveryState: "delivered",
        };
      },
    );

    const composer = new ComposerStore(
      createMockApi({ respondDialog: respondDialogMock }),
    );

    // Populate drafts for two simultaneous dialogs on the same session
    composer.setDialogAnswer("work-mac", "sess-1", "requestId-A", {
      approved: true,
    });
    composer.setDialogAnswer("work-mac", "sess-1", "requestId-B", {
      value: "keep-my-draft-B",
    });

    // Submit only requestId-A
    const resA = await composer.submitDialogAnswer(
      "work-mac",
      "sess-1",
      "requestId-A",
    );

    expect(resA?.requestId).toBe("requestId-A");
    expect(resA?.state).toBe("answered");
    expect(respondDialogMock).toHaveBeenCalledTimes(1);
    expect(respondDialogMock.mock.calls[0][2]).toBe("requestId-A");

    // Draft A is resolved; Draft B is completely untouched
    const draftA = composer.getDialogDraft("work-mac", "sess-1", "requestId-A");
    const draftB = composer.getDialogDraft("work-mac", "sess-1", "requestId-B");
    expect(draftA.resolved).toBe(true);
    expect(draftB.resolved).toBe(false);
    expect(draftB.submitting).toBe(false);
    expect(draftB.answer).toEqual({ value: "keep-my-draft-B" });
  });
});
