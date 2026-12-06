import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  Session,
  SessionSummary,
  WSClientFrame,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { ArchiveStore, UNDO_DURATION_MS } from "../archive.svelte.js";
import { SessionStore } from "../session.svelte.js";
import { ShellStore } from "../shell.svelte.js";
import { WSStore } from "../ws.svelte.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Refactor auth",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 10, requiresConfirmation: false },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Refactor auth",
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

function createHarness(patchSession: ZavodApi["patchSession"]) {
  const sent: WSClientFrame[] = [];
  const ws = new WSStore();
  ws.status = "connected";
  const transport = {
    send(frame: WSClientFrame): boolean {
      sent.push(frame);
      return true;
    },
  };
  const api = {
    patchSession,
  } as unknown as ZavodApi;
  const shell = new ShellStore(transport, api);
  shell.localNodeId = "node-a";
  shell.handleFrame({
    type: "shell.snapshot",
    nodeId: "node-a",
    nodeEpoch: "epoch-1",
    seq: 10,
    items: [makeSummary()],
  });
  const archive = new ArchiveStore(api, shell, ws);
  return { ws, shell, archive, sent };
}

describe("ArchiveStore guarded contract, conflicts, undo timer, and legacy nodes", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("sends guardedArchive hide/restore, validates archiveRevision, and runs 6.5s undo timer with hover/focus/visibility pause", async () => {
    vi.useFakeTimers();
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 11,
        }),
      )
      .mockResolvedValueOnce(
        makeSession({
          archiveRevision: 12,
        }),
      );

    const { shell, archive } = createHarness(patchSession);
    const summary = shell.getSessionSummary("node-a", "sess-1")!;

    try {
      const outcome = await archive.requestArchive(summary);
      expect(outcome.status).toBe("completed");
      expect(patchSession).toHaveBeenNthCalledWith(1, "node-a", "sess-1", {
        guardedArchive: { action: "hide", expectedRevision: 10 },
      });

      // HTTP response must NOT mutate authoritative ShellStore state
      expect(shell.getSessionSummary("node-a", "sess-1")?.archivedAt).toBeUndefined();

      // Undo toast is active with exact returned archiveRevision
      expect(archive.undoToast?.expectedRevision).toBe(11);
      expect(archive.undoToast?.undoAction).toBe("restore");

      // Advance 2s, then pause on hover for 5s -> timer does not expire
      vi.advanceTimersByTime(2000);
      expect(archive.undoToast?.remainingMs).toBeLessThanOrEqual(UNDO_DURATION_MS - 1900);

      archive.setUndoHover(true);
      const remainingOnHover = archive.undoToast!.remainingMs;
      vi.advanceTimersByTime(5000);
      expect(archive.undoToast?.remainingMs).toBe(remainingOnHover);
      archive.setUndoHover(false);

      // Pause on focus and page hidden
      archive.setUndoFocus(true);
      vi.advanceTimersByTime(4000);
      expect(archive.undoToast?.remainingMs).toBe(remainingOnHover);
      archive.setUndoFocus(false);

      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "hidden",
      });
      document.dispatchEvent(new Event("visibilitychange"));
      vi.advanceTimersByTime(5000);
      expect(archive.undoToast?.remainingMs).toBe(remainingOnHover);

      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        value: "visible",
      });
      document.dispatchEvent(new Event("visibilitychange"));

      // Execute undo -> sends conditional restore with archiveRevision 11
      const undoOutcome = await archive.executeUndo();
      expect(undoOutcome.status).toBe("completed");
      expect(patchSession).toHaveBeenNthCalledWith(2, "node-a", "sess-1", {
        guardedArchive: { action: "restore", expectedRevision: 11 },
      });
      expect(archive.undoToast).toBeNull();
    } finally {
      archive.destroy();
    }
  });

  it("rejects doubtful 200 without archiveRevision, handles 409 conflicts via ShellStore.subscribe(), and locks retries until reconciled", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ archivedAt: "2026-12-06T01:00:00Z" })) // missing archiveRevision
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Revision mismatch"));

    const { shell, archive, sent } = createHarness(patchSession);

    try {
      const summary = shell.getSessionSummary("node-a", "sess-1")!;
      const doubtful = await archive.requestArchive(summary);
      expect(doubtful.status).toBe("failed");
      expect(patchSession).toHaveBeenCalledTimes(1); // Never falls back to legacy archived: true
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
      expect(archive.isReconciling("node-a", "sess-1")).toBe(true);
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("doubtful");
      expect(shell.shellCursor["node-a"].seq).toBe(10); // Cursor untouched

      // Repeat attempt while reconciling is blocked
      const blockedRepeat = await archive.requestArchive(summary);
      expect(blockedRepeat.status).toBe("reconciling");
      expect(patchSession).toHaveBeenCalledTimes(1);

      // Fresh snapshot reconciles the node
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 12,
        items: [makeSummary({ archive: { revision: 12, requiresConfirmation: false } })],
      });
      expect(archive.isReconciling("node-a", "sess-1")).toBe(false);

      // 409 conflict also triggers ShellStore.subscribe() and sets conflict error
      sent.length = 0;
      const updatedSummary = shell.getSessionSummary("node-a", "sess-1")!;
      const conflict = await archive.requestArchive(updatedSummary);
      expect(conflict.status).toBe("failed");
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("conflict");
    } finally {
      archive.destroy();
    }
  });

  it("invalidates pending confirmation when warning or revision or epoch changes before confirm", async () => {
    const patchSession = vi.fn<ZavodApi["patchSession"]>();
    const { shell, archive, sent } = createHarness(patchSession);

    try {
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 15,
        items: [
          makeSummary({
            queuePaused: true,
            queuedCount: 1,
            archive: { revision: 15, requiresConfirmation: true },
          }),
        ],
      });

      const first = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-1")!,
      );
      expect(first.status).toBe("confirm_required");
      expect(archive.pendingConfirm?.mode).toBe("guarded_hide");

      // Snapshot changes warning / revision while modal is open
      shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 16,
        removedIds: [],
        upserts: [
          makeSummary({
            queuePaused: true,
            queuedCount: 2,
            hasUncertain: true,
            archive: { revision: 16, requiresConfirmation: true },
          }),
        ],
      });

      expect(archive.getPendingConfirmInvalidation()).not.toBeNull();
      const confirmed = await archive.confirmPendingAction();
      expect(confirmed.status).toBe("failed");
      expect(patchSession).not.toHaveBeenCalled();
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
    } finally {
      archive.destroy();
    }
  });

  it("blocks undo on epoch change and handles legacy node restore without undo toast", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({ archivedAt: "2026-12-06T01:00:00Z", archiveRevision: 11 }),
      )
      .mockResolvedValueOnce(makeSession({ id: "legacy-1" }));

    const { shell, archive, sent } = createHarness(patchSession);

    try {
      await archive.requestArchive(shell.getSessionSummary("node-a", "sess-1")!);
      expect(archive.undoToast).not.toBeNull();

      // Node epoch changes before undo is clicked
      shell.handleFrame({
        type: "node.status",
        nodeId: "node-a",
        state: "online",
        nodeEpoch: "epoch-2",
      });
      sent.length = 0;

      const undoRes = await archive.executeUndo();
      expect(undoRes.status).toBe("failed");
      expect(patchSession).toHaveBeenCalledTimes(1); // Undo PATCH was NOT sent
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("epoch");
      expect(archive.getError("node-a", "sess-1")?.requiresResync).toBe(true);
      expect(archive.getError("node-a", "sess-1")?.message).toContain("эпоха");

      // Legacy node without archive policy: hide blocked, restore uses archived: false without undo toast
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-2",
        seq: 1,
        items: [
          makeSummary({
            id: "legacy-1",
            archive: undefined,
            archivedAt: "2026-12-06T00:00:00Z",
          }),
        ],
      });
      const legacyItem = shell.getSessionSummary("node-a", "legacy-1")!;
      const restoreReq = await archive.requestRestore(legacyItem);
      expect(restoreReq.status).toBe("confirm_required");
      expect(archive.pendingConfirm?.mode).toBe("legacy_restore");

      const legacyDone = await archive.confirmPendingAction();
      expect(legacyDone.status).toBe("completed");
      expect(patchSession).toHaveBeenLastCalledWith("node-a", "legacy-1", {
        archived: false,
      });
      expect(archive.undoToast).toBeNull();
    } finally {
      archive.destroy();
    }
  });

  it("rejects late 200 undo on epoch change, offline node, ID mismatch, and stale out-of-order responses", async () => {
    let resolveSlow1!: (s: Session) => void;
    let resolveFast2!: (s: Session) => void;
    let resolveEpochShift!: (s: Session) => void;
    let resolveOffline!: (s: Session) => void;

    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveSlow1 = r; }),
      )
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveFast2 = r; }),
      )
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveEpochShift = r; }),
      )
      .mockImplementationOnce(
        () => new Promise<Session>((r) => { resolveOffline = r; }),
      )
      .mockResolvedValueOnce(
        makeSession({
          id: "wrong-id",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 20,
        }),
      );

    const { shell, archive, sent } = createHarness(patchSession);
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 11,
      items: [
        makeSummary({ id: "sess-1", title: "First" }),
        makeSummary({ id: "sess-2", title: "Second" }),
        makeSummary({ id: "sess-3", title: "Third" }),
        makeSummary({ id: "sess-4", title: "Fourth" }),
        makeSummary({ id: "sess-5", title: "Fifth" }),
      ],
    });

    try {
      // 1. Out-of-order late response must not replace a fresher undo toast
      const p1 = archive.requestArchive(shell.getSessionSummary("node-a", "sess-1")!);
      const p2 = archive.requestArchive(shell.getSessionSummary("node-a", "sess-2")!);

      resolveFast2(
        makeSession({
          id: "sess-2",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 12,
        }),
      );
      await p2;
      expect(archive.undoToast?.sessionId).toBe("sess-2");

      resolveSlow1(
        makeSession({
          id: "sess-1",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 11,
        }),
      );
      await p1;
      expect(archive.undoToast?.sessionId).toBe("sess-2");
      archive.dismissUndoToast();

      // 2. Epoch change while PATCH is in flight must NOT open undo toast on the new epoch
      //    and must request reconciliation even while summarySynced is false.
      const p3 = archive.requestArchive(shell.getSessionSummary("node-a", "sess-3")!);
      shell.handleFrame({
        type: "node.status",
        nodeId: "node-a",
        state: "online",
        nodeEpoch: "epoch-2",
      });
      sent.length = 0;
      resolveEpochShift(
        makeSession({
          id: "sess-3",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 13,
        }),
      );
      await p3;
      expect(archive.undoToast).toBeNull();
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);

      // 3. Node going offline while PATCH is in flight must NOT open undo toast
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-2",
        seq: 1,
        items: [
          makeSummary({ id: "sess-4", title: "Fourth" }),
          makeSummary({ id: "sess-5", title: "Fifth" }),
        ],
      });
      const p4 = archive.requestArchive(shell.getSessionSummary("node-a", "sess-4")!);
      shell.handleFrame({
        type: "node.status",
        nodeId: "node-a",
        state: "offline",
        nodeEpoch: "epoch-2",
      });
      resolveOffline(
        makeSession({
          id: "sess-4",
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 14,
        }),
      );
      await p4;
      expect(archive.undoToast).toBeNull();

      // 4. Response ID mismatch is rejected as doubtful and does not open undo toast
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-2",
        seq: 2,
        items: [makeSummary({ id: "sess-5", title: "Fifth" })],
      });
      const mismatch = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-5")!,
      );
      expect(mismatch.status).toBe("failed");
      expect(archive.getError("node-a", "sess-5")?.kind).toBe("doubtful");
      expect(archive.undoToast).toBeNull();
    } finally {
      archive.destroy();
    }
  });

  it("keeps reconciling across foreign deltas, avoids permanent lock on failed subscribe, and unlocks after node removal and reconnect", async () => {
    let allowSend = true;
    const sent: WSClientFrame[] = [];
    const ws = new WSStore();
    ws.status = "connected";
    const transport = {
      send(frame: WSClientFrame): boolean {
        sent.push(frame);
        return allowSend;
      },
    };
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockRejectedValue(new ApiError(409, "conflict", "Version mismatch"));
    const listNodes = vi
      .fn<ZavodApi["listNodes"]>()
      .mockResolvedValue({ localNodeId: "node-local", nodes: [] });
    const api = { patchSession, listNodes } as unknown as ZavodApi;

    const shell = new ShellStore(transport, api);
    shell.localNodeId = "node-local";
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 10,
      items: [
        makeSummary({ id: "sess-1" }),
        makeSummary({ id: "sess-other" }),
      ],
    });
    const archive = new ArchiveStore(api, shell, ws);

    try {
      // 409 enters reconciling
      await archive.requestArchive(shell.getSessionSummary("node-a", "sess-1")!);
      expect(archive.isReconciling("node-a", "sess-1")).toBe(true);

      // Foreign delta for another session on the same node MUST NOT unlock reconciling
      shell.handleFrame({
        type: "shell.delta",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 11,
        removedIds: [],
        upserts: [makeSummary({ id: "sess-other", title: "Other updated" })],
      });
      expect(archive.isReconciling("node-a", "sess-1")).toBe(true);

      // Even after node removal via loadNodes() + fresh reconnect snapshot, reconciling unlocks
      await shell.loadNodes();
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-2",
        seq: 1,
        items: [makeSummary({ id: "sess-1", archive: { revision: 12, requiresConfirmation: false } })],
      });
      expect(archive.isReconciling("node-a", "sess-1")).toBe(false);

      // Failed subscribe send must not permanently lock reconciling
      allowSend = false;
      await archive.requestArchive(shell.getSessionSummary("node-a", "sess-1")!);
      expect(archive.isReconciling("node-a", "sess-1")).toBe(false);
    } finally {
      archive.destroy();
    }
  });

  it("blocks archive, restore, pending confirm, and undo while a node awaits post-reconnect snapshot, then unlocks on snapshot", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(
        makeSession({ archivedAt: "2026-12-06T01:00:00Z", archiveRevision: 11 }),
      )
      .mockResolvedValueOnce(
        makeSession({ archivedAt: "2026-12-06T02:00:00Z", archiveRevision: 12 }),
      );

    const { shell, archive, sent } = createHarness(patchSession);
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: 11,
      items: [
        makeSummary({ id: "sess-1", archive: { revision: 10, requiresConfirmation: false } }),
        makeSummary({
          id: "sess-arch",
          archivedAt: "2026-12-05T10:00:00Z",
          archive: { revision: 4, requiresConfirmation: false },
        }),
        makeSummary({
          id: "sess-warn",
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 6, requiresConfirmation: true },
        }),
      ],
    });

    try {
      // Open undo toast and pending confirmation before reconnect
      const archived = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-1")!,
      );
      expect(archived.status).toBe("completed");
      expect(archive.undoToast).not.toBeNull();

      const confirmReq = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-warn")!,
      );
      expect(confirmReq.status).toBe("confirm_required");

      // Reconnect clears summary sync; node.status online alone does NOT reconcile it
      shell.handleConnectionOpen();
      shell.handleFrame({
        type: "node.status",
        nodeId: "node-a",
        state: "online",
        nodeEpoch: "epoch-1",
      });

      expect(archive.getPendingConfirmInvalidation()).toContain("сверка");
      const blockedHide = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-1")!,
      );
      expect(blockedHide.status).toBe("reconciling");

      const blockedRestore = await archive.requestRestore(
        shell.getSessionSummary("node-a", "sess-arch")!,
      );
      expect(blockedRestore.status).toBe("reconciling");

      sent.length = 0;
      const blockedUndo = await archive.executeUndo();
      expect(blockedUndo.status).toBe("failed");
      expect(patchSession).toHaveBeenCalledTimes(1);
      expect(blockedUndo.message).toContain("сверка");
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(false);
      const undoErr = archive.getError("node-a", "sess-1");
      expect(undoErr?.kind).toBe("offline");
      expect(undoErr?.message).toContain("сверка");
      expect(undoErr?.requiresResync).toBe(false);
      expect(archive.undoToast).toBeNull();

      // Fresh snapshot reconciles node-a -> guarded archive works again
      shell.handleFrame({
        type: "shell.snapshot",
        nodeId: "node-a",
        nodeEpoch: "epoch-1",
        seq: 12,
        items: [
          makeSummary({ id: "sess-1", archive: { revision: 11, requiresConfirmation: false } }),
        ],
      });
      const afterSync = await archive.requestArchive(
        shell.getSessionSummary("node-a", "sess-1")!,
      );
      expect(afterSync.status).toBe("completed");
      expect(patchSession).toHaveBeenCalledTimes(2);
    } finally {
      archive.destroy();
    }
  });
});

describe("SessionStore restoredFromArchive handling for message, dialog, and queue events", () => {
  it("clears archivedAt on live restoredFromArchive events and keeps snapshot archivedAt as source of truth across history replay", () => {
    const store = new SessionStore({ send: () => true });
    const subId = store.open("node-a", "sess-1");

    // 1. Live events clear archivedAt only when restoredFromArchive === true
    for (const kind of ["message", "dialog", "queue"] as const) {
      store.handleFrame({
        type: "session.snapshot",
        subId,
        nodeId: "node-a",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session: makeSession({ archivedAt: "2026-12-06T00:00:00Z" }),
          streams: [],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      expect(store.session?.archivedAt).toBe("2026-12-06T00:00:00Z");

      // Non-restoring live event leaves archivedAt intact
      store.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-a",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:00:30Z",
            payload: { kind: "message", role: "assistant", text: "Background note" },
          },
        ],
      });
      expect(store.session?.archivedAt).toBe("2026-12-06T00:00:00Z");

      const payload =
        kind === "message"
          ? {
              kind: "message" as const,
              role: "user" as const,
              text: "Wake up",
              restoredFromArchive: true,
            }
          : kind === "dialog"
            ? {
                kind: "dialog" as const,
                dialog: {
                  requestId: "req-1",
                  sessionId: "sess-1",
                  streamId: "stream-root",
                  kind: "confirm",
                  schemaJson: {},
                  payloadJson: {},
                  state: "pending" as const,
                  createdAt: "2026-12-06T00:01:00Z",
                },
                restoredFromArchive: true,
              }
            : {
                kind: "queue" as const,
                action: "enqueued" as const,
                queuePaused: false,
                restoredFromArchive: true,
              };

      store.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-a",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-06T00:01:00Z",
            payload,
          },
        ],
      });

      expect(store.session?.archivedAt).toBeUndefined();
    }

    // 2. Paged session.history with older restoredFromArchive events and later re-archival
    //    keeps the authoritative snapshot header archivedAt intact.
    const rearchivedAt = "2026-12-06T05:00:00Z";
    const sub2 = store.open("node-a", "sess-2");
    store.handleFrame({
      type: "session.history",
      subId: sub2,
      nodeId: "node-a",
      sessionId: "sess-2",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 4,
      index: 0,
      done: false,
      session: makeSession({ id: "sess-2", archivedAt: rearchivedAt }),
      streams: [],
      queue: [],
      dialogs: [],
      projects: [],
      events: [
        {
          seq: 1,
          sessionId: "sess-2",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:01:00Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Earlier wake-up",
            restoredFromArchive: true,
          },
        },
      ],
    });
    store.handleFrame({
      type: "session.history",
      subId: sub2,
      nodeId: "node-a",
      sessionId: "sess-2",
      nodeEpoch: "epoch-1",
      baseSeq: 0,
      seq: 4,
      index: 1,
      done: true,
      events: [
        {
          seq: 2,
          sessionId: "sess-2",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:02:00Z",
          payload: {
            kind: "queue",
            action: "resumed",
            queuePaused: false,
            restoredFromArchive: true,
          },
        },
        {
          seq: 3,
          sessionId: "sess-2",
          streamId: "stream-root",
          createdAt: "2026-12-06T00:03:00Z",
          payload: {
            kind: "dialog",
            dialog: {
              requestId: "req-2",
              sessionId: "sess-2",
              streamId: "stream-root",
              kind: "confirm",
              schemaJson: {},
              payloadJson: {},
              state: "answered",
              createdAt: "2026-12-06T00:03:00Z",
            },
            restoredFromArchive: true,
          },
        },
      ],
    });

    expect(store.session?.archivedAt).toBe(rearchivedAt);

    // 3. Subsequent live restoredFromArchive event after history replay clears archivedAt
    store.handleFrame({
      type: "session.events",
      subId: sub2,
      nodeId: "node-a",
      sessionId: "sess-2",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 5,
          sessionId: "sess-2",
          streamId: "stream-root",
          createdAt: "2026-12-06T06:00:00Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Reopen again",
            restoredFromArchive: true,
          },
        },
      ],
    });
    expect(store.session?.archivedAt).toBeUndefined();
  });
});
