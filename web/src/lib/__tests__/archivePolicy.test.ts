import { describe, expect, it } from "vitest";
import type { SessionSummary } from "../../gen/client.js";
import { ApiError } from "../api.js";
import {
  classifyArchivePatchError,
  evaluatePendingConfirmInvalidation,
  prepareArchiveRequest,
  type ArchiveConfirmationEnv,
  type PendingArchiveConfirmation,
} from "../archiveDecision.js";
import {
  getArchiveBlockReason,
  getArchiveConnectionBlock,
  getArchiveItemBlockReason,
  getArchiveWarningInfo,
  isArchivedGroupItem,
  isLegacyPinnedInMain,
} from "../archivePolicy.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Refactor archive policy",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    archive: { revision: 10, requiresConfirmation: true },
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeEnv(
  summary: SessionSummary | undefined,
  overrides: Partial<ArchiveConfirmationEnv> = {},
): ArchiveConfirmationEnv {
  return {
    summary,
    currentEpoch: "epoch-1",
    wsConnected: true,
    nodeOnline: true,
    summarySynced: true,
    ...overrides,
  };
}

describe("archivePolicy and archiveDecision invariants", () => {
  it("distinguishes paused queue, non-paused queue, and delivery uncertainty with distinct signatures", () => {
    const pausedOnly = getArchiveWarningInfo(
      makeSummary({ queuePaused: true, queuedCount: 2 }),
    );
    expect(pausedOnly.requiresConfirmation).toBe(true);
    expect(pausedOnly.message).toContain("Очередь на паузе");
    expect(pausedOnly.message).toContain("не отправятся автоматически");
    expect(pausedOnly.message).not.toContain("неопределён");

    const nonPausedOnly = getArchiveWarningInfo(
      makeSummary({ queuePaused: false, queuedCount: 1 }),
    );
    expect(nonPausedOnly.requiresConfirmation).toBe(true);
    expect(nonPausedOnly.message).toContain("Очередь не на паузе.");
    expect(nonPausedOnly.message).toContain("станет доступно для отправки");
    expect(nonPausedOnly.message).toContain("автоматически");
    expect(nonPausedOnly.message).toContain("вернётся в список");
    expect(nonPausedOnly.message).not.toContain("Очередь на паузе");
    expect(nonPausedOnly.message).not.toContain("исправлен");
    expect(nonPausedOnly.message).not.toContain("слишком большие");
    expect(nonPausedOnly.message).not.toContain("неопределён");

    const nonPausedAndUncertain = getArchiveWarningInfo(
      makeSummary({ queuePaused: false, queuedCount: 1, hasUncertain: true }),
    );
    expect(nonPausedAndUncertain.message).toContain("Очередь не на паузе.");
    expect(nonPausedAndUncertain.message).toContain("неопределённый статус доставки");

    const uncertainOnly = getArchiveWarningInfo(
      makeSummary({ queuePaused: false, queuedCount: 0, hasUncertain: true }),
    );
    expect(uncertainOnly.message).toContain("неопределённый статус доставки");
    expect(uncertainOnly.message).not.toContain("Очередь");

    expect(pausedOnly.signature).not.toBe(
      getArchiveWarningInfo(makeSummary({ queuePaused: false, queuedCount: 2 }))
        .signature,
    );
    expect(nonPausedAndUncertain.signature).not.toBe(nonPausedOnly.signature);
  });

  it("validates live address, direction, revision, and forbids unexpected legacy downgrade in prepareArchiveRequest", () => {
    const active = makeSummary({ archive: { revision: 10, requiresConfirmation: false } });
    const archived = makeSummary({
      archivedAt: "2026-12-06T01:00:00Z",
      archive: { revision: 10, requiresConfirmation: false },
    });

    expect(
      prepareArchiveRequest("hide", active, makeEnv(active, { wsConnected: false })),
    ).toMatchObject({ kind: "blocked", status: "blocked" });
    expect(
      prepareArchiveRequest("restore", archived, makeEnv(archived, { summarySynced: false })),
    ).toMatchObject({ kind: "blocked", status: "reconciling" });
    expect(prepareArchiveRequest("hide", active, makeEnv(undefined))).toMatchObject({
      kind: "fail",
      failure: { kind: "conflict", shouldReconcile: true },
    });
    expect(prepareArchiveRequest("hide", active, makeEnv(archived))).toMatchObject({
      kind: "fail",
      failure: { kind: "conflict", shouldReconcile: true },
    });
    expect(prepareArchiveRequest("restore", archived, makeEnv(active))).toMatchObject({
      kind: "fail",
      failure: { kind: "conflict", shouldReconcile: true },
    });

    // Stale revision or sudden loss of archive policy on live summary must fail as conflict, never downgrade to legacy
    expect(
      prepareArchiveRequest(
        "restore",
        archived,
        makeEnv(makeSummary({ archivedAt: archived.archivedAt, archive: undefined })),
      ),
    ).toMatchObject({ kind: "fail", failure: { kind: "conflict", shouldReconcile: true } });

    expect(
      prepareArchiveRequest(
        "hide",
        makeSummary({ archive: undefined }),
        makeEnv(makeSummary({ archive: undefined })),
      ),
    ).toMatchObject({ kind: "blocked", status: "blocked" });

    expect(prepareArchiveRequest("hide", active, makeEnv(active))).toMatchObject({
      kind: "ready",
      live: active,
      nodeEpoch: "epoch-1",
    });
  });

  it("waits on early undo-hide before WS catch-up, clears on exact revision, and invalidates newer revisions, warning changes, or epoch switches", () => {
    const preRestore = makeSummary({
      archivedAt: "2026-12-06T01:00:00Z",
      queuePaused: true,
      queuedCount: 1,
      archive: { revision: 10, requiresConfirmation: true },
    });
    const warning = getArchiveWarningInfo(preRestore);
    const pending: PendingArchiveConfirmation = {
      mode: "guarded_hide",
      isUndo: true,
      nodeId: "node-a",
      sessionId: "sess-1",
      title: "Refactor archive policy",
      expectedRevision: 11,
      nodeEpoch: "epoch-1",
      warningMessage: warning.message,
      warningSignature: warning.signature,
    };

    const waiting = evaluatePendingConfirmInvalidation(pending, makeEnv(preRestore));
    expect(waiting).toMatchObject({ kind: "conflict", shouldReconcile: false });
    expect(waiting?.message).toContain("Ожидается обновление сводки");

    const restored = makeSummary({
      archivedAt: undefined,
      queuePaused: true,
      queuedCount: 1,
      archive: { revision: 11, requiresConfirmation: true },
    });
    expect(evaluatePendingConfirmInvalidation(pending, makeEnv(restored))).toBeNull();

    expect(
      evaluatePendingConfirmInvalidation(
        pending,
        makeEnv({ ...restored, archive: { revision: 12, requiresConfirmation: true } }),
      )?.message,
    ).toContain("обновилось");

    expect(
      evaluatePendingConfirmInvalidation(
        pending,
        makeEnv({ ...restored, hasUncertain: true }),
      )?.message,
    ).toContain("предупреждения");

    expect(
      evaluatePendingConfirmInvalidation(
        pending,
        makeEnv(restored, { currentEpoch: "epoch-2" }),
      )?.message,
    ).toContain("Эпоха");
  });

  it("classifies conflict, uncertain, offline, and generic patch failures consistently", () => {
    expect(
      classifyArchivePatchError(new ApiError(409, "conflict", "stale"), true),
    ).toMatchObject({ kind: "conflict", shouldReconcile: true });
    expect(
      classifyArchivePatchError(
        new ApiError(502, "peer_outcome_uncertain", "lost"),
        true,
      ),
    ).toMatchObject({ kind: "uncertain", shouldReconcile: true });
    expect(
      classifyArchivePatchError(new ApiError(503, "node_offline", "offline"), false),
    ).toMatchObject({ kind: "offline", shouldReconcile: false });
    expect(classifyArchivePatchError(new Error("boom"), false)).toEqual({
      kind: "error",
      message: "boom",
      shouldReconcile: false,
    });
  });

  it("prioritizes epoch mismatch over offline and unsynced states in getArchiveConnectionBlock and combines connection and item blocks", () => {
    expect(
      getArchiveConnectionBlock(
        { wsConnected: false, nodeOnline: false, summarySynced: false, currentEpoch: "epoch-2" },
        "epoch-1",
      ),
    ).toMatchObject({ code: "epoch" });
    expect(
      getArchiveConnectionBlock(
        { wsConnected: false, nodeOnline: true, summarySynced: true, currentEpoch: "epoch-1" },
        "epoch-1",
      ),
    ).toMatchObject({ code: "offline", message: expect.stringContaining("Связь") });
    expect(
      getArchiveConnectionBlock(
        { wsConnected: true, nodeOnline: false, summarySynced: false, currentEpoch: "epoch-1" },
        "epoch-1",
      ),
    ).toMatchObject({ code: "offline" });
    expect(
      getArchiveConnectionBlock(
        { wsConnected: true, nodeOnline: true, summarySynced: false, currentEpoch: "epoch-1" },
        "epoch-1",
      ),
    ).toMatchObject({ code: "reconciling", message: expect.stringContaining("сверка") });
    expect(
      getArchiveConnectionBlock(
        { wsConnected: true, nodeOnline: true, summarySynced: true, currentEpoch: "epoch-1" },
        "epoch-1",
      ),
    ).toBeNull();

    expect(
      getArchiveItemBlockReason(
        makeSummary({ archive: { revision: 10, requiresConfirmation: false, blockedBy: "running" } }),
      ),
    ).toMatchObject({ code: "running" });
    expect(
      getArchiveItemBlockReason(
        makeSummary({
          status: "idle",
          runningSubagentCount: 1,
          archive: { revision: 10, requiresConfirmation: false, blockedBy: "running" },
        }),
      ),
    ).toEqual({
      code: "running",
      message: "Нельзя скрыть в архив, пока выполняются дочерние агенты",
    });
    expect(getArchiveItemBlockReason(makeSummary({ archive: undefined }))).toMatchObject({
      code: "legacy",
    });
    expect(
      getArchiveItemBlockReason(
        makeSummary({ archivedAt: "2026-12-06T01:00:00Z", archive: undefined }),
      ),
    ).toBeNull();
    expect(
      getArchiveBlockReason(
        makeSummary({ archive: { revision: 10, requiresConfirmation: false, blockedBy: "running" } }),
        { wsConnected: true, nodeOnline: true, summarySynced: false },
      ),
    ).toMatchObject({ code: "reconciling" });
    expect(
      getArchiveBlockReason(
        makeSummary({ archive: { revision: 10, requiresConfirmation: false, blockedBy: "running" } }),
        { wsConnected: true, nodeOnline: true, summarySynced: true },
      ),
    ).toMatchObject({ code: "running" });
  });

  it("conservatively pins legacy archived idle sessions with non-paused queue in main list while keeping restore allowed and preserving modern/paused rules", () => {
    const legacyNonPausedQueue = makeSummary({
      archive: undefined,
      archivedAt: "2026-12-06T01:00:00Z",
      status: "idle",
      queuedCount: 2,
      queuePaused: false,
    });
    expect(isLegacyPinnedInMain(legacyNonPausedQueue)).toBe(true);
    expect(isArchivedGroupItem(legacyNonPausedQueue)).toBe(false);
    expect(getArchiveItemBlockReason(legacyNonPausedQueue)).toBeNull();
    expect(
      prepareArchiveRequest("restore", legacyNonPausedQueue, makeEnv(legacyNonPausedQueue)),
    ).toMatchObject({ kind: "ready", live: legacyNonPausedQueue });

    const legacyPausedQueue = makeSummary({
      archive: undefined,
      archivedAt: "2026-12-06T01:00:00Z",
      status: "idle",
      queuedCount: 2,
      queuePaused: true,
    });
    expect(isLegacyPinnedInMain(legacyPausedQueue)).toBe(false);
    expect(isArchivedGroupItem(legacyPausedQueue)).toBe(true);

    const modernNonPausedQueue = makeSummary({
      archive: { revision: 10, requiresConfirmation: true },
      archivedAt: "2026-12-06T01:00:00Z",
      status: "idle",
      queuedCount: 2,
      queuePaused: false,
    });
    expect(isLegacyPinnedInMain(modernNonPausedQueue)).toBe(false);
    expect(isArchivedGroupItem(modernNonPausedQueue)).toBe(true);
  });
});
