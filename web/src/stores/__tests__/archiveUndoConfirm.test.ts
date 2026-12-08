import { afterEach, describe, expect, it, vi } from "vitest";
import type {
  Session,
  SessionSummary,
  WSClientFrame,
} from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { ArchiveStore, UNDO_DURATION_MS } from "../archive.svelte.js";
import { ShellStore } from "../shell.svelte.js";
import { WSStore } from "../ws.svelte.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Warned task",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archivedAt: "2026-12-06T00:30:00Z",
    archive: { revision: 10, requiresConfirmation: true },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Warned task",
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

function createHarness(
  patchSession: ZavodApi["patchSession"],
  initialItem: SessionSummary,
) {
  const sent: WSClientFrame[] = [];
  const ws = new WSStore();
  ws.status = "connected";
  const shell = new ShellStore(
    {
      send(frame: WSClientFrame): boolean {
        sent.push(frame);
        return true;
      },
    },
    { patchSession } as unknown as ZavodApi,
  );
  shell.localNodeId = "node-a";
  let seq = 10;

  const pushSnapshot = (item: SessionSummary) => {
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: ++seq,
      items: [item],
    });
  };
  const pushDelta = (item: SessionSummary) => {
    shell.handleFrame({
      type: "shell.delta",
      nodeId: "node-a",
      nodeEpoch: "epoch-1",
      seq: ++seq,
      removedIds: [],
      upserts: [item],
    });
  };

  pushSnapshot(initialItem);
  const archive = new ArchiveStore({ patchSession }, shell, ws);
  return { ws, shell, archive, sent, pushSnapshot, pushDelta };
}

describe("ArchiveStore undo-of-restore confirmation flow and race guarantees", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it.each([
    {
      label: "paused queue",
      fields: { queuePaused: true, queuedCount: 2, hasUncertain: false },
      expectedText: "Очередь на паузе",
    },
    {
      label: "historical uncertainty",
      fields: { queuePaused: false, queuedCount: 0, hasUncertain: true },
      expectedText: "неопределённый статус доставки",
    },
    {
      label: "non-paused queue entries",
      fields: { queuePaused: false, queuedCount: 1, hasUncertain: false },
      expectedText: "Очередь не на паузе.",
    },
  ])(
    "prompts confirmation before undo-hide for $label, preserves post-restore revision, and does not chain undo",
    async ({ fields, expectedText }) => {
      const patchSession = vi
        .fn<ZavodApi["patchSession"]>()
        .mockResolvedValueOnce(makeSession({ archiveRevision: 11 }))
        .mockResolvedValueOnce(
          makeSession({
            archivedAt: "2026-12-06T01:00:00Z",
            archiveRevision: 12,
          }),
        );

      const { shell, archive, pushDelta } = createHarness(
        patchSession,
        makeSummary(fields),
      );

      try {
        const restored = await archive.requestRestore(
          shell.getSessionSummary("node-a", "sess-1")!,
        );
        expect(restored.status).toBe("completed");
        expect(archive.undoToast?.expectedRevision).toBe(11);

        pushDelta(
          makeSummary({
            ...fields,
            archivedAt: undefined,
            archive: { revision: 11, requiresConfirmation: true },
          }),
        );

        const undoRes = await archive.executeUndo();
        expect(undoRes.status).toBe("confirm_required");
        expect(patchSession).toHaveBeenCalledTimes(1);
        expect(archive.undoToast).toBeNull();
        expect(archive.pendingConfirm).toMatchObject({
          mode: "guarded_hide",
          isUndo: true,
          expectedRevision: 11,
          nodeEpoch: "epoch-1",
        });
        if (archive.pendingConfirm?.mode === "guarded_hide") {
          expect(archive.pendingConfirm.warningMessage).toContain(expectedText);
        }
        expect(archive.getPendingConfirmInvalidation()).toBeNull();
        expect((await archive.executeUndo()).status).toBe("blocked");

        const confirmed = await archive.confirmPendingAction();
        expect(confirmed.status).toBe("completed");
        expect(patchSession).toHaveBeenNthCalledWith(2, "node-a", "sess-1", {
          guardedArchive: {
            action: "hide",
            expectedRevision: 11,
            confirm: true,
          },
        });
        expect(archive.undoToast).toBeNull();
        expect(archive.pendingConfirm).toBeNull();
      } finally {
        archive.destroy();
      }
    },
  );

  it("rejects stale address/revision, guards delayed post-restore deltas with changed conditions, and rejects stale undo-of-hide", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ archiveRevision: 11 }))
      .mockResolvedValueOnce(
        makeSession({ archivedAt: "2026-12-06T03:00:00Z", archiveRevision: 12 }),
      );

    const { shell, archive, sent, pushSnapshot, pushDelta } = createHarness(
      patchSession,
      makeSummary({ queuePaused: true, queuedCount: 1 }),
    );

    try {
      // Stale revision or unknown session rejected before sending
      const staleCopy = makeSummary({
        archive: { revision: 9, requiresConfirmation: true },
      });
      expect((await archive.requestRestore(staleCopy)).status).toBe("failed");
      expect(
        (await archive.requestArchive(makeSummary({ id: "sess-missing" }))).status,
      ).toBe("failed");
      expect(patchSession).not.toHaveBeenCalled();

      pushSnapshot(makeSummary({ queuePaused: true, queuedCount: 1 }));
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);

      // Undo clicked BEFORE WS delta for rev 11 arrives -> waits
      expect((await archive.executeUndo()).status).toBe("confirm_required");
      expect(archive.getPendingConfirmInvalidation()).toContain(
        "Ожидается обновление сводки",
      );

      // Delayed delta arrives with flipped warning condition (hasUncertain: true) -> invalidated
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          hasUncertain: true,
          archive: { revision: 11, requiresConfirmation: true },
        }),
      );
      expect(archive.getPendingConfirmInvalidation()).toContain(
        "Условия предупреждения изменились",
      );
      expect((await archive.confirmPendingAction()).status).toBe("failed");
      expect(patchSession).toHaveBeenCalledTimes(1);

      // Fresh snapshot at rev 11 -> hide confirmation succeeds
      pushSnapshot(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 11, requiresConfirmation: true },
        }),
      );
      expect(
        (await archive.requestArchive(shell.getSessionSummary("node-a", "sess-1")!))
          .status,
      ).toBe("confirm_required");
      expect((await archive.confirmPendingAction()).status).toBe("completed");
      expect(archive.undoToast?.expectedRevision).toBe(12);

      // Newer revision arrives before undo-of-hide -> rejected with reconciliation
      pushDelta(
        makeSummary({
          archivedAt: "2026-12-06T03:00:00Z",
          archive: { revision: 13, requiresConfirmation: false },
        }),
      );
      sent.length = 0;
      expect((await archive.executeUndo()).status).toBe("failed");
      expect(patchSession).toHaveBeenCalledTimes(2);
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
    } finally {
      archive.destroy();
    }
  });

  it("reconciles on second-client conflicts before undo and on 409/502 during confirmed undo-hide", async () => {
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ archiveRevision: 11 }))
      .mockResolvedValueOnce(makeSession({ archiveRevision: 21 }))
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Stale revision"))
      .mockResolvedValueOnce(makeSession({ archiveRevision: 31 }))
      .mockRejectedValueOnce(
        new ApiError(502, "peer_outcome_uncertain", "Lost response"),
      );

    const { shell, archive, sent, pushSnapshot, pushDelta } = createHarness(
      patchSession,
      makeSummary({ queuePaused: true, queuedCount: 1 }),
    );

    try {
      // 1. Rev advances to 12 before undo -> conflict immediately, no modal
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 12, requiresConfirmation: true },
        }),
      );
      sent.length = 0;
      expect((await archive.executeUndo()).status).toBe("failed");
      expect(archive.pendingConfirm).toBeNull();
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("conflict");
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);

      // 2. Server 409 on confirm -> reconciles without retry
      pushSnapshot(
        makeSummary({
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 20, requiresConfirmation: true },
        }),
      );
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 21, requiresConfirmation: true },
        }),
      );
      expect((await archive.executeUndo()).status).toBe("confirm_required");
      sent.length = 0;
      expect((await archive.confirmPendingAction()).status).toBe("failed");
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("conflict");
      expect(archive.isReconciling("node-a", "sess-1")).toBe(true);
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);

      // 3. Server 502 uncertain outcome -> reconciles without retry
      pushSnapshot(
        makeSummary({
          hasUncertain: true,
          archive: { revision: 30, requiresConfirmation: true },
        }),
      );
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          hasUncertain: true,
          archive: { revision: 31, requiresConfirmation: true },
        }),
      );
      expect((await archive.executeUndo()).status).toBe("confirm_required");
      sent.length = 0;
      expect((await archive.confirmPendingAction()).status).toBe("failed");
      expect(archive.getError("node-a", "sess-1")?.kind).toBe("uncertain");
      expect(archive.isReconciling("node-a", "sess-1")).toBe(true);
      expect(sent.some((f) => f.type === "subscribe.shell")).toBe(true);
    } finally {
      archive.destroy();
    }
  });

  it("handles modal cancel, toast expiration, offline disconnect, and double-click confirm safely", async () => {
    vi.useFakeTimers();
    let resolveConfirm!: (s: Session) => void;
    const patchSession = vi
      .fn<ZavodApi["patchSession"]>()
      .mockResolvedValueOnce(makeSession({ archiveRevision: 11 }))
      .mockResolvedValueOnce(makeSession({ archiveRevision: 12 }))
      .mockResolvedValueOnce(makeSession({ archiveRevision: 13 }))
      .mockImplementationOnce(
        () => new Promise<Session>((resolve) => { resolveConfirm = resolve; }),
      );

    const { ws, shell, archive, pushDelta } = createHarness(
      patchSession,
      makeSummary({ queuePaused: true, queuedCount: 1 }),
    );

    try {
      // 1. Cancel modal leaves session restored with no second PATCH
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 11, requiresConfirmation: true },
        }),
      );
      expect((await archive.executeUndo()).status).toBe("confirm_required");
      archive.cancelPendingConfirm();
      expect(archive.pendingConfirm).toBeNull();
      expect(patchSession).toHaveBeenCalledTimes(1);

      // 2. Toast expiration prevents undo (update live summary to archived rev 11 first)
      pushDelta(
        makeSummary({
          archivedAt: "2026-12-06T00:30:00Z",
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 11, requiresConfirmation: true },
        }),
      );
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      expect(archive.undoToast).not.toBeNull();
      vi.advanceTimersByTime(UNDO_DURATION_MS + 200);
      expect(archive.undoToast).toBeNull();
      expect((await archive.executeUndo()).status).toBe("blocked");

      // 3. Offline disconnect invalidates pending modal; reconnect restores it
      pushDelta(
        makeSummary({
          archivedAt: "2026-12-06T00:30:00Z",
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 12, requiresConfirmation: true },
        }),
      );
      await archive.requestRestore(shell.getSessionSummary("node-a", "sess-1")!);
      pushDelta(
        makeSummary({
          archivedAt: undefined,
          queuePaused: true,
          queuedCount: 1,
          archive: { revision: 13, requiresConfirmation: true },
        }),
      );
      expect((await archive.executeUndo()).status).toBe("confirm_required");

      ws.status = "disconnected";
      expect(archive.getPendingConfirmInvalidation()).toContain("Связь");
      ws.status = "connected";
      expect(archive.getPendingConfirmInvalidation()).toBeNull();

      // 4. Double-clicking confirm sends only one PATCH
      const p1 = archive.confirmPendingAction();
      const p2 = archive.confirmPendingAction();
      expect((await p2).status).toBe("blocked");
      expect(patchSession).toHaveBeenCalledTimes(4);

      resolveConfirm(
        makeSession({
          archivedAt: "2026-12-06T01:00:00Z",
          archiveRevision: 14,
        }),
      );
      expect((await p1).status).toBe("completed");
    } finally {
      archive.destroy();
    }
  });
});
