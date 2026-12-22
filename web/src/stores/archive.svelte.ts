import type { SessionSummary } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import {
  classifyArchivePatchError,
  evaluatePendingConfirmInvalidation,
  planArchiveUndo,
  prepareArchiveRequest,
  validateGuardedArchiveResponse,
  type ArchiveAction,
  type ArchiveConfirmationEnv,
  type ArchiveErrorKind,
  type ClassifiedArchiveError,
  type PendingArchiveConfirmation,
} from "../lib/archiveDecision.js";
import {
  getArchiveConnectionBlock,
  getArchiveWarningInfo,
} from "../lib/archivePolicy.js";
import {
  sessionAddressKey,
  type SessionStatusFilter,
} from "../lib/sessionList.js";
import type { ShellStore } from "./shell.svelte.js";
import {
  UNDO_DURATION_MS,
  UndoTimerStore,
  type UndoToastState,
} from "./undoTimer.svelte.js";
import type { WSStore } from "./ws.svelte.js";

export { UNDO_DURATION_MS };
export const ARCHIVE_PAGE_SIZE = 40;

export type ArchivePatchClient = Pick<ZavodApi, "patchSession">;
export type ArchiveShellReader = Pick<
  ShellStore,
  | "nodeSnapshotSeq"
  | "getNodeEpoch"
  | "getSessionSummary"
  | "isNodeOnline"
  | "isNodeSummarySynced"
  | "subscribe"
>;
export type ArchiveConnectionReader = Pick<WSStore, "status">;

export interface ScopedArchiveError {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly message: string;
  readonly kind: ArchiveErrorKind;
  readonly requiresResync: boolean;
}

export interface ArchiveActionOutcome {
  readonly status:
    | "completed"
    | "confirm_required"
    | "blocked"
    | "reconciling"
    | "failed";
  readonly message?: string;
}

interface GuardedArchiveRequest {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly action: ArchiveAction;
  readonly expectedRevision: number;
  readonly confirm: boolean;
  readonly nodeEpoch: string | undefined;
  readonly showUndo: boolean;
  readonly isUndo?: boolean;
  readonly undoRequiresConfirmation?: boolean;
}

/**
 * Owns persistent sidebar UI state (surviving SidePanel unmounts across mode
 * transitions) and the conditional archive/restore/undo state machine.
 * Never mutates ShellStore or SessionStore from HTTP PATCH responses; all
 * authoritative state updates arrive via ordered WS subscriptions.
 */
export class ArchiveStore {
  // Persistent sidebar list & archive view state
  selectedNodeFilter = $state<string>("all");
  nodeMenuOpen = $state(false);
  searchOpen = $state(false);
  searchQuery = $state("");
  statusFilter = $state<SessionStatusFilter>("all");

  archiveOpen = $state(false);
  archiveExpanded = $state(false);
  archiveQuery = $state("");
  archiveVisibleLimit = $state(ARCHIVE_PAGE_SIZE);
  archiveFilterVisibleLimit = $state(ARCHIVE_PAGE_SIZE);
  archiveScrollTop = $state(0);
  mainScrollTop = $state(0);

  // Guarded archive/restore state
  pendingConfirm = $state<PendingArchiveConfirmation | null>(null);
  inFlightByKey = $state<Record<string, boolean>>({});
  pendingActionByKey = $state<Record<string, ArchiveAction>>({});
  reconcilingByKey = $state<
    Record<
      string,
      { readonly nodeId: string; readonly baselineSnapshotSeq: number }
    >
  >({});
  errorsByKey = $state<Record<string, ScopedArchiveError>>({});

  private readonly api: ArchivePatchClient;
  private readonly shell: ArchiveShellReader;
  private readonly ws: ArchiveConnectionReader;
  private readonly undo = new UndoTimerStore();
  private readonly optimisticTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  private readonly pendingMetaByKey: Record<
    string,
    { readonly nodeId: string; readonly sessionId: string }
  > = Object.create(null);
  private nextMutationSeq = 0;

  constructor(
    api: ArchivePatchClient,
    shell: ArchiveShellReader,
    ws: ArchiveConnectionReader,
  ) {
    this.api = api;
    this.shell = shell;
    this.ws = ws;
  }

  get undoToast(): UndoToastState | null {
    return this.undo.toast;
  }

  get errorList(): ScopedArchiveError[] {
    return Object.values(this.errorsByKey);
  }

  isInFlight(nodeId: string, sessionId: string): boolean {
    return Boolean(this.inFlightByKey[sessionAddressKey(nodeId, sessionId)]);
  }

  getPendingAction(nodeId: string, sessionId: string): ArchiveAction | null {
    return this.pendingActionByKey[sessionAddressKey(nodeId, sessionId)] ?? null;
  }

  closeArchiveDrawer(): void {
    this.archiveOpen = false;
    this.archiveExpanded = false;
  }

  reconcileWithShell(): void {
    const entries = Object.entries(this.pendingActionByKey);
    if (entries.length === 0) return;
    for (const [key, action] of entries) {
      if (this.inFlightByKey[key]) continue;
      const meta = this.pendingMetaByKey[key];
      if (!meta) continue;
      const summary = this.shell.getSessionSummary(meta.nodeId, meta.sessionId);
      const confirmed =
        action === "hide"
          ? Boolean(summary?.archivedAt)
          : summary !== undefined && !summary.archivedAt;
      if (confirmed) {
        this.setPendingAction(key, null);
      }
    }
  }

  isReconciling(nodeId: string, sessionId: string): boolean {
    const entry = this.reconcilingByKey[sessionAddressKey(nodeId, sessionId)];
    if (!entry) return false;
    return (this.shell.nodeSnapshotSeq[entry.nodeId] ?? 0) <= entry.baselineSnapshotSeq;
  }

  getError(nodeId: string, sessionId: string): ScopedArchiveError | undefined {
    return this.errorsByKey[sessionAddressKey(nodeId, sessionId)];
  }

  clearError(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (!(key in this.errorsByKey)) return;
    const next = { ...this.errorsByKey };
    delete next[key];
    this.errorsByKey = next;
  }

  private readConfirmationEnv(
    nodeId: string,
    sessionId: string,
  ): ArchiveConfirmationEnv {
    return {
      summary: this.shell.getSessionSummary(nodeId, sessionId),
      currentEpoch: this.shell.getNodeEpoch(nodeId),
      wsConnected: this.ws.status === "connected",
      nodeOnline: this.shell.isNodeOnline(nodeId),
      summarySynced: this.shell.isNodeSummarySynced(nodeId),
    };
  }

  private recordFailure(
    nodeId: string,
    sessionId: string,
    title: string,
    failure: ClassifiedArchiveError,
  ): ArchiveActionOutcome {
    const requiresResync = failure.shouldReconcile
      ? this.requestReconciliation(nodeId, sessionId)
      : false;
    const key = sessionAddressKey(nodeId, sessionId);
    this.errorsByKey = {
      ...this.errorsByKey,
      [key]: {
        nodeId,
        sessionId,
        title,
        message: failure.message,
        kind: failure.kind,
        requiresResync,
      },
    };
    return { status: "failed", message: failure.message };
  }

  private setPendingAction(
    key: string,
    action: ArchiveAction | null,
    meta?: { readonly nodeId: string; readonly sessionId: string },
  ): void {
    const existingTimer = this.optimisticTimers[key];
    if (existingTimer !== undefined) {
      clearTimeout(existingTimer);
      delete this.optimisticTimers[key];
    }
    if (action) {
      if (meta) {
        this.pendingMetaByKey[key] = meta;
      }
      this.pendingActionByKey = { ...this.pendingActionByKey, [key]: action };
    } else {
      delete this.pendingMetaByKey[key];
      if (key in this.pendingActionByKey) {
        const next = { ...this.pendingActionByKey };
        delete next[key];
        this.pendingActionByKey = next;
      }
    }
  }

  private holdOptimisticActionBriefly(
    nodeId: string,
    sessionId: string,
    action: ArchiveAction,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const summary = this.shell.getSessionSummary(nodeId, sessionId);
    const alreadyConfirmed =
      action === "hide"
        ? Boolean(summary?.archivedAt)
        : summary !== undefined && !summary.archivedAt;
    if (alreadyConfirmed) {
      this.setPendingAction(key, null);
      return;
    }
    this.setPendingAction(key, action, { nodeId, sessionId });
    if (typeof setTimeout === "undefined") {
      this.setPendingAction(key, null);
      return;
    }
    this.optimisticTimers[key] = setTimeout(() => {
      delete this.optimisticTimers[key];
      if (!this.inFlightByKey[key] && this.pendingActionByKey[key] === action) {
        this.setPendingAction(key, null);
      }
    }, 3000);
  }

  private markInFlight(
    nodeId: string,
    sessionId: string,
    busy: boolean,
    action?: ArchiveAction,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (busy) {
      this.inFlightByKey = { ...this.inFlightByKey, [key]: true };
      if (action) {
        this.setPendingAction(key, action, { nodeId, sessionId });
      }
    } else if (key in this.inFlightByKey) {
      const next = { ...this.inFlightByKey };
      delete next[key];
      this.inFlightByKey = next;
    }
  }

  private requestReconciliation(nodeId: string, sessionId: string): boolean {
    const key = sessionAddressKey(nodeId, sessionId);
    const baselineSnapshotSeq = this.shell.nodeSnapshotSeq[nodeId] ?? 0;
    if (!this.shell.subscribe()) {
      if (key in this.reconcilingByKey) {
        const next = { ...this.reconcilingByKey };
        delete next[key];
        this.reconcilingByKey = next;
      }
      return false;
    }
    this.reconcilingByKey = {
      ...this.reconcilingByKey,
      [key]: { nodeId, baselineSnapshotSeq },
    };
    return true;
  }

  private checkBusyOrReconciling(
    nodeId: string,
    sessionId: string,
  ): ArchiveActionOutcome | null {
    if (this.isInFlight(nodeId, sessionId)) {
      return { status: "blocked", message: "Операция уже выполняется." };
    }
    if (this.isReconciling(nodeId, sessionId)) {
      return {
        status: "reconciling",
        message: "Дождитесь завершения сверки состояния с узлом.",
      };
    }
    return null;
  }

  private prepareDirectAction(
    action: ArchiveAction,
    item: SessionSummary,
  ):
    | { readonly ok: true; readonly live: SessionSummary; readonly nodeEpoch: string | undefined }
    | { readonly ok: false; readonly outcome: ArchiveActionOutcome } {
    const busy = this.checkBusyOrReconciling(item.nodeId, item.id);
    if (busy) return { ok: false, outcome: busy };

    const prepared = prepareArchiveRequest(
      action,
      item,
      this.readConfirmationEnv(item.nodeId, item.id),
    );
    if (prepared.kind === "blocked") {
      return {
        ok: false,
        outcome: { status: prepared.status, message: prepared.message },
      };
    }
    if (prepared.kind === "fail") {
      return {
        ok: false,
        outcome: this.recordFailure(
          item.nodeId,
          item.id,
          item.title || item.id,
          prepared.failure,
        ),
      };
    }
    return { ok: true, live: prepared.live, nodeEpoch: prepared.nodeEpoch };
  }

  getPendingConfirmInvalidation(): string | null {
    const pending = this.pendingConfirm;
    if (!pending) return null;
    return (
      evaluatePendingConfirmInvalidation(
        pending,
        this.readConfirmationEnv(pending.nodeId, pending.sessionId),
      )?.message ?? null
    );
  }

  async requestArchive(item: SessionSummary): Promise<ArchiveActionOutcome> {
    const prep = this.prepareDirectAction("hide", item);
    if (!prep.ok) return prep.outcome;

    const { live, nodeEpoch } = prep;
    const policy = live.archive;
    if (!policy) {
      return {
        status: "blocked",
        message: "Узел не поддерживает безопасное архивирование с проверкой версии",
      };
    }
    const warning = getArchiveWarningInfo(live);

    if (warning.requiresConfirmation) {
      this.pendingConfirm = {
        mode: "guarded_hide",
        nodeId: live.nodeId,
        sessionId: live.id,
        title: live.title || live.id,
        expectedRevision: policy.revision,
        nodeEpoch,
        warningMessage: warning.message,
        warningSignature: warning.signature,
      };
      return { status: "confirm_required", message: warning.message };
    }

    return this.sendGuardedArchive({
      nodeId: live.nodeId,
      sessionId: live.id,
      title: live.title || live.id,
      action: "hide",
      expectedRevision: policy.revision,
      confirm: false,
      nodeEpoch,
      showUndo: true,
    });
  }

  async requestRestore(item: SessionSummary): Promise<ArchiveActionOutcome> {
    const prep = this.prepareDirectAction("restore", item);
    if (!prep.ok) return prep.outcome;

    const { live, nodeEpoch } = prep;
    if (!live.archive) {
      this.pendingConfirm = {
        mode: "legacy_restore",
        nodeId: live.nodeId,
        sessionId: live.id,
        title: live.title || live.id,
        nodeEpoch,
      };
      return { status: "confirm_required" };
    }

    return this.sendGuardedArchive({
      nodeId: live.nodeId,
      sessionId: live.id,
      title: live.title || live.id,
      action: "restore",
      expectedRevision: live.archive.revision,
      confirm: false,
      nodeEpoch,
      showUndo: true,
      undoRequiresConfirmation: live.archive.requiresConfirmation,
    });
  }

  cancelPendingConfirm(): void {
    this.pendingConfirm = null;
  }

  async confirmPendingAction(): Promise<ArchiveActionOutcome> {
    const pending = this.pendingConfirm;
    if (!pending) return { status: "blocked" };

    const busyOutcome = this.checkBusyOrReconciling(
      pending.nodeId,
      pending.sessionId,
    );
    if (busyOutcome) return busyOutcome;

    const invalidation = evaluatePendingConfirmInvalidation(
      pending,
      this.readConfirmationEnv(pending.nodeId, pending.sessionId),
    );
    if (invalidation) {
      this.pendingConfirm = null;
      return this.recordFailure(
        pending.nodeId,
        pending.sessionId,
        pending.title,
        invalidation,
      );
    }

    this.pendingConfirm = null;

    if (pending.mode === "legacy_restore") {
      return this.sendLegacyRestore(
        pending.nodeId,
        pending.sessionId,
        pending.title,
      );
    }

    const isUndo = Boolean(pending.isUndo);
    return this.sendGuardedArchive({
      nodeId: pending.nodeId,
      sessionId: pending.sessionId,
      title: pending.title,
      action: "hide",
      expectedRevision: pending.expectedRevision,
      confirm: true,
      nodeEpoch: pending.nodeEpoch,
      showUndo: !isUndo,
      isUndo,
    });
  }

  private async sendLegacyRestore(
    nodeId: string,
    sessionId: string,
    title: string,
  ): Promise<ArchiveActionOutcome> {
    const key = sessionAddressKey(nodeId, sessionId);
    let completed = false;
    this.markInFlight(nodeId, sessionId, true, "restore");
    this.clearError(nodeId, sessionId);
    try {
      const response = await this.api.patchSession(nodeId, sessionId, {
        archived: false,
      });
      if (response.id !== sessionId || response.archivedAt) {
        return this.recordFailure(nodeId, sessionId, title, {
          kind: "doubtful",
          message:
            response.id !== sessionId
              ? "Сервер вернул ответ для другой задачи. Запрошена сверка состояния."
              : "Сервер вернул ответ 200, но задача осталась в архиве. Запрошена сверка состояния.",
          shouldReconcile: true,
        });
      }
      completed = true;
      return { status: "completed" };
    } catch (err) {
      return this.recordFailure(
        nodeId,
        sessionId,
        title,
        classifyArchivePatchError(err, false),
      );
    } finally {
      this.markInFlight(nodeId, sessionId, false);
      if (completed) {
        this.holdOptimisticActionBriefly(nodeId, sessionId, "restore");
      } else {
        this.setPendingAction(key, null);
      }
    }
  }

  private async sendGuardedArchive(
    params: GuardedArchiveRequest,
  ): Promise<ArchiveActionOutcome> {
    const {
      nodeId,
      sessionId,
      title,
      action,
      expectedRevision,
      confirm,
      nodeEpoch,
      showUndo,
      isUndo = false,
      undoRequiresConfirmation,
    } = params;

    const key = sessionAddressKey(nodeId, sessionId);
    const requestSeq = ++this.nextMutationSeq;
    let completed = false;
    this.markInFlight(nodeId, sessionId, true, action);
    this.clearError(nodeId, sessionId);
    try {
      const response = await this.api.patchSession(nodeId, sessionId, {
        guardedArchive: {
          action,
          expectedRevision,
          ...(action === "hide" && confirm ? { confirm: true } : {}),
        },
      });

      const validation = validateGuardedArchiveResponse(
        response,
        action,
        sessionId,
      );
      if (!validation.ok) {
        return this.recordFailure(nodeId, sessionId, title, {
          kind: "doubtful",
          message: `${validation.reason} Повтор без сверки отключён; запрошена свежая сводка.`,
          shouldReconcile: true,
        });
      }

      if (showUndo) {
        const postEnv = this.readConfirmationEnv(nodeId, sessionId);
        const connectionBlock = getArchiveConnectionBlock(postEnv, nodeEpoch);
        const postArchive = postEnv.summary?.archive;
        const summaryStillFresh =
          postEnv.summary !== undefined &&
          (!postArchive ||
            postArchive.revision < validation.archiveRevision ||
            (postArchive.revision === validation.archiveRevision &&
              Boolean(postEnv.summary.archivedAt) === (action === "hide")));

        if (connectionBlock === null && summaryStillFresh) {
          const effectiveUndoRequiresConfirmation =
            action === "restore" &&
            postArchive?.revision === validation.archiveRevision
              ? postArchive.requiresConfirmation
              : undoRequiresConfirmation;
          this.undo.open({
            requestSeq,
            nodeId,
            sessionId,
            title,
            completedAction: action,
            undoAction: action === "hide" ? "restore" : "hide",
            expectedRevision: validation.archiveRevision,
            nodeEpoch,
            undoRequiresConfirmation: effectiveUndoRequiresConfirmation,
          });
        } else if (connectionBlock?.code === "epoch") {
          this.requestReconciliation(nodeId, sessionId);
        }
      }
      completed = true;
      return { status: "completed" };
    } catch (err) {
      return this.recordFailure(
        nodeId,
        sessionId,
        title,
        classifyArchivePatchError(err, isUndo),
      );
    } finally {
      this.markInFlight(nodeId, sessionId, false);
      if (completed) {
        this.holdOptimisticActionBriefly(nodeId, sessionId, action);
      } else {
        this.setPendingAction(key, null);
      }
    }
  }

  setUndoHover(hovered: boolean, owner?: symbol): void {
    this.undo.setHover(hovered, owner);
  }

  setUndoFocus(focused: boolean, owner?: symbol): void {
    this.undo.setFocus(focused, owner);
  }

  dismissUndoToast(): void {
    this.undo.dismiss();
  }

  async executeUndo(): Promise<ArchiveActionOutcome> {
    const toast = this.undo.toast;
    if (!toast || toast.busy) return { status: "blocked" };

    const busyOutcome = this.checkBusyOrReconciling(
      toast.nodeId,
      toast.sessionId,
    );
    if (busyOutcome) return busyOutcome;

    const plan = planArchiveUndo(
      toast,
      this.readConfirmationEnv(toast.nodeId, toast.sessionId),
    );
    if (plan.kind === "fail") {
      this.undo.dismiss(toast.id);
      return this.recordFailure(
        toast.nodeId,
        toast.sessionId,
        toast.title,
        plan.failure,
      );
    }
    if (plan.kind === "confirm") {
      this.undo.dismiss(toast.id);
      this.pendingConfirm = plan.pending;
      return { status: "confirm_required", message: plan.message };
    }

    this.undo.setBusy(toast.id, true);
    const outcome = await this.sendGuardedArchive({
      nodeId: toast.nodeId,
      sessionId: toast.sessionId,
      title: toast.title,
      action: toast.undoAction,
      expectedRevision: toast.expectedRevision,
      confirm: false,
      nodeEpoch: toast.nodeEpoch,
      showUndo: false,
      isUndo: true,
    });
    this.undo.dismiss(toast.id);
    return outcome;
  }

  destroy(): void {
    for (const timer of Object.values(this.optimisticTimers)) {
      clearTimeout(timer);
    }
    this.undo.destroy();
  }
}
