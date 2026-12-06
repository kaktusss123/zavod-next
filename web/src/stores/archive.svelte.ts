import type { SessionSummary } from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  getArchiveBlockReason,
  getArchiveWarningInfo,
  validateGuardedArchiveResponse,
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

export { UNDO_DURATION_MS, type UndoToastState };
export const ARCHIVE_PAGE_SIZE = 40;

export type ArchiveErrorKind =
  | "conflict"
  | "doubtful"
  | "uncertain"
  | "offline"
  | "epoch"
  | "error";

export interface ScopedArchiveError {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly message: string;
  readonly kind: ArchiveErrorKind;
  readonly requiresResync: boolean;
}

export type PendingArchiveConfirmation =
  | {
      readonly mode: "guarded_hide";
      readonly nodeId: string;
      readonly sessionId: string;
      readonly title: string;
      readonly expectedRevision: number;
      readonly nodeEpoch: string | undefined;
      readonly warningMessage: string;
      readonly warningSignature: string;
    }
  | {
      readonly mode: "legacy_restore";
      readonly nodeId: string;
      readonly sessionId: string;
      readonly title: string;
      readonly nodeEpoch: string | undefined;
    };

export interface ArchiveActionOutcome {
  readonly status:
    | "completed"
    | "confirm_required"
    | "blocked"
    | "reconciling"
    | "failed";
  readonly message?: string;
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
  reconcilingByKey = $state<
    Record<
      string,
      { readonly nodeId: string; readonly baselineSnapshotSeq: number }
    >
  >({});
  errorsByKey = $state<Record<string, ScopedArchiveError>>({});

  private readonly api: ZavodApi;
  private readonly shell: ShellStore;
  private readonly ws: WSStore;
  private readonly undo = new UndoTimerStore();
  private nextMutationSeq = 0;

  constructor(api: ZavodApi, shell: ShellStore, ws: WSStore) {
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

  isReconciling(nodeId: string, sessionId: string): boolean {
    const entry = this.reconcilingByKey[sessionAddressKey(nodeId, sessionId)];
    if (!entry) return false;
    const currentSnapshotSeq = this.shell.nodeSnapshotSeq[entry.nodeId] ?? 0;
    return currentSnapshotSeq <= entry.baselineSnapshotSeq;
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

  private setError(err: ScopedArchiveError): void {
    const key = sessionAddressKey(err.nodeId, err.sessionId);
    this.errorsByKey = { ...this.errorsByKey, [key]: err };
  }

  private markInFlight(nodeId: string, sessionId: string, busy: boolean): void {
    const key = sessionAddressKey(nodeId, sessionId);
    if (busy) {
      this.inFlightByKey = { ...this.inFlightByKey, [key]: true };
    } else if (key in this.inFlightByKey) {
      const next = { ...this.inFlightByKey };
      delete next[key];
      this.inFlightByKey = next;
    }
  }

  private requestReconciliation(nodeId: string, sessionId: string): boolean {
    const key = sessionAddressKey(nodeId, sessionId);
    const baselineSnapshotSeq = this.shell.nodeSnapshotSeq[nodeId] ?? 0;
    const sent = this.shell.subscribe();
    if (!sent) {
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

  getPendingConfirmInvalidation(): string | null {
    const pending = this.pendingConfirm;
    if (!pending) return null;

    const summary = this.shell.getSessionSummary(
      pending.nodeId,
      pending.sessionId,
    );
    if (!summary) {
      return "Задача больше не найдена в сводке узла.";
    }
    const currentEpoch = this.shell.getNodeEpoch(pending.nodeId);
    if (pending.nodeEpoch !== undefined && currentEpoch !== pending.nodeEpoch) {
      return "Эпоха узла изменилась. Закройте окно и проверьте актуальное состояние задачи.";
    }
    if (this.ws.status !== "connected") {
      return "Связь с сервером потеряна.";
    }
    if (!this.shell.isNodeOnline(pending.nodeId)) {
      return "Узел не в сети.";
    }
    if (!this.shell.isNodeSummarySynced(pending.nodeId)) {
      return "Ожидается сверка состояния с узлом.";
    }

    if (pending.mode === "guarded_hide") {
      if (summary.archivedAt) {
        return "Задача уже перенесена в архив.";
      }
      const block = getArchiveBlockReason(summary, {
        nodeOnline: true,
        wsConnected: true,
        summarySynced: true,
      });
      if (block) {
        return `Состояние задачи изменилось: ${block.message.toLowerCase()}.`;
      }
      if (
        !summary.archive ||
        summary.archive.revision !== pending.expectedRevision
      ) {
        return "Состояние задачи обновилось на узле. Проверьте актуальную версию перед скрытием.";
      }
      const currentWarning = getArchiveWarningInfo(summary);
      if (currentWarning.signature !== pending.warningSignature) {
        return "Условия предупреждения изменились. Проверьте актуальное состояние задачи.";
      }
    } else if (!summary.archivedAt) {
      return "Задача уже восстановлена из архива.";
    }

    return null;
  }

  async requestArchive(item: SessionSummary): Promise<ArchiveActionOutcome> {
    if (this.isInFlight(item.nodeId, item.id)) {
      return { status: "blocked", message: "Операция уже выполняется." };
    }
    if (this.isReconciling(item.nodeId, item.id)) {
      return {
        status: "reconciling",
        message: "Дождитесь завершения сверки состояния с узлом.",
      };
    }

    const block = getArchiveBlockReason(item, {
      nodeOnline: this.shell.isNodeOnline(item.nodeId),
      wsConnected: this.ws.status === "connected",
      summarySynced: this.shell.isNodeSummarySynced(item.nodeId),
    });
    if (block) {
      return {
        status: block.code === "reconciling" ? "reconciling" : "blocked",
        message: block.message,
      };
    }

    const policy = item.archive;
    if (!policy) {
      return {
        status: "blocked",
        message:
          "Узел не поддерживает безопасное архивирование с проверкой версии",
      };
    }

    const warning = getArchiveWarningInfo(item);
    const nodeEpoch = this.shell.getNodeEpoch(item.nodeId);

    if (warning.requiresConfirmation) {
      this.pendingConfirm = {
        mode: "guarded_hide",
        nodeId: item.nodeId,
        sessionId: item.id,
        title: item.title || item.id,
        expectedRevision: policy.revision,
        nodeEpoch,
        warningMessage: warning.message,
        warningSignature: warning.signature,
      };
      return { status: "confirm_required", message: warning.message };
    }

    return this.sendGuardedArchive({
      nodeId: item.nodeId,
      sessionId: item.id,
      title: item.title || item.id,
      action: "hide",
      expectedRevision: policy.revision,
      confirm: false,
      nodeEpoch,
      showUndo: true,
    });
  }

  async requestRestore(item: SessionSummary): Promise<ArchiveActionOutcome> {
    if (this.isInFlight(item.nodeId, item.id)) {
      return { status: "blocked", message: "Операция уже выполняется." };
    }
    if (this.isReconciling(item.nodeId, item.id)) {
      return {
        status: "reconciling",
        message: "Дождитесь завершения сверки состояния с узлом.",
      };
    }
    if (this.ws.status !== "connected") {
      return { status: "blocked", message: "Недоступно без связи с сервером" };
    }
    if (!this.shell.isNodeOnline(item.nodeId)) {
      return { status: "blocked", message: "Недоступно, пока узел не в сети" };
    }
    if (!this.shell.isNodeSummarySynced(item.nodeId)) {
      return {
        status: "reconciling",
        message: "Дождитесь завершения сверки состояния с узлом.",
      };
    }

    const nodeEpoch = this.shell.getNodeEpoch(item.nodeId);
    if (!item.archive) {
      this.pendingConfirm = {
        mode: "legacy_restore",
        nodeId: item.nodeId,
        sessionId: item.id,
        title: item.title || item.id,
        nodeEpoch,
      };
      return { status: "confirm_required" };
    }

    return this.sendGuardedArchive({
      nodeId: item.nodeId,
      sessionId: item.id,
      title: item.title || item.id,
      action: "restore",
      expectedRevision: item.archive.revision,
      confirm: false,
      nodeEpoch,
      showUndo: true,
    });
  }

  cancelPendingConfirm(): void {
    this.pendingConfirm = null;
  }

  async confirmPendingAction(): Promise<ArchiveActionOutcome> {
    const pending = this.pendingConfirm;
    if (!pending) {
      return { status: "blocked" };
    }

    const invalidation = this.getPendingConfirmInvalidation();
    if (invalidation) {
      this.requestReconciliation(pending.nodeId, pending.sessionId);
      this.setError({
        nodeId: pending.nodeId,
        sessionId: pending.sessionId,
        title: pending.title,
        message: invalidation,
        kind: "conflict",
        requiresResync: true,
      });
      this.pendingConfirm = null;
      return { status: "failed", message: invalidation };
    }

    this.pendingConfirm = null;

    if (pending.mode === "legacy_restore") {
      return this.sendLegacyRestore(
        pending.nodeId,
        pending.sessionId,
        pending.title,
      );
    }

    return this.sendGuardedArchive({
      nodeId: pending.nodeId,
      sessionId: pending.sessionId,
      title: pending.title,
      action: "hide",
      expectedRevision: pending.expectedRevision,
      confirm: true,
      nodeEpoch: pending.nodeEpoch,
      showUndo: true,
    });
  }

  private async sendLegacyRestore(
    nodeId: string,
    sessionId: string,
    title: string,
  ): Promise<ArchiveActionOutcome> {
    this.markInFlight(nodeId, sessionId, true);
    this.clearError(nodeId, sessionId);
    try {
      const response = await this.api.patchSession(nodeId, sessionId, {
        archived: false,
      });
      if (response.id !== sessionId || response.archivedAt) {
        const msg =
          response.id !== sessionId
            ? "Сервер вернул ответ для другой задачи. Запрошена сверка состояния."
            : "Сервер вернул ответ 200, но задача осталась в архиве. Запрошена сверка состояния.";
        const resynced = this.requestReconciliation(nodeId, sessionId);
        this.setError({
          nodeId,
          sessionId,
          title,
          message: msg,
          kind: "doubtful",
          requiresResync: resynced,
        });
        return { status: "failed", message: msg };
      }
      return { status: "completed" };
    } catch (err) {
      return this.handlePatchFailure(nodeId, sessionId, title, err, false);
    } finally {
      this.markInFlight(nodeId, sessionId, false);
    }
  }

  private async sendGuardedArchive(params: {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly title: string;
    readonly action: "hide" | "restore";
    readonly expectedRevision: number;
    readonly confirm: boolean;
    readonly nodeEpoch: string | undefined;
    readonly showUndo: boolean;
    readonly isUndo?: boolean;
  }): Promise<ArchiveActionOutcome> {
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
    } = params;

    const currentEpoch = this.shell.getNodeEpoch(nodeId);
    if (nodeEpoch !== undefined && currentEpoch !== nodeEpoch) {
      const msg = isUndo
        ? "Не удалось отменить: эпоха узла изменилась. Запрошена актуальная сводка."
        : "Эпоха узла изменилась до отправки команды. Запрошена актуальная сводка.";
      const resynced = this.requestReconciliation(nodeId, sessionId);
      this.setError({
        nodeId,
        sessionId,
        title,
        message: msg,
        kind: "epoch",
        requiresResync: resynced,
      });
      return { status: "failed", message: msg };
    }

    if (!this.shell.isNodeSummarySynced(nodeId)) {
      const msg = isUndo
        ? "Не удалось отменить: ожидается сверка состояния с узлом."
        : "Ожидается сверка состояния с узлом. Повторите после получения актуальной сводки.";
      this.setError({
        nodeId,
        sessionId,
        title,
        message: msg,
        kind: "offline",
        requiresResync: false,
      });
      return { status: "failed", message: msg };
    }

    const requestSeq = ++this.nextMutationSeq;
    this.markInFlight(nodeId, sessionId, true);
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
        const msg = `${validation.reason} Повтор без сверки отключён; запрошена свежая сводка.`;
        const resynced = this.requestReconciliation(nodeId, sessionId);
        this.setError({
          nodeId,
          sessionId,
          title,
          message: msg,
          kind: "doubtful",
          requiresResync: resynced,
        });
        return { status: "failed", message: msg };
      }

      if (showUndo) {
        const postEpoch = this.shell.getNodeEpoch(nodeId);
        const epochStillValid =
          nodeEpoch === undefined ? true : postEpoch === nodeEpoch;
        const stillReachable =
          this.ws.status === "connected" &&
          this.shell.isNodeOnline(nodeId) &&
          this.shell.isNodeSummarySynced(nodeId);

        if (epochStillValid && stillReachable) {
          this.undo.open({
            requestSeq,
            nodeId,
            sessionId,
            title,
            completedAction: action,
            undoAction: action === "hide" ? "restore" : "hide",
            expectedRevision: validation.archiveRevision,
            nodeEpoch,
          });
        } else if (!epochStillValid) {
          this.requestReconciliation(nodeId, sessionId);
        }
      }
      return { status: "completed" };
    } catch (err) {
      return this.handlePatchFailure(nodeId, sessionId, title, err, isUndo);
    } finally {
      this.markInFlight(nodeId, sessionId, false);
    }
  }

  private handlePatchFailure(
    nodeId: string,
    sessionId: string,
    title: string,
    err: unknown,
    isUndo: boolean,
  ): ArchiveActionOutcome {
    const apiErr = err instanceof ApiError ? err : null;
    if (apiErr?.isConflict) {
      const msg = isUndo
        ? "Не удалось отменить: в задаче появилась новая активность или изменилась версия. Запрошена свежая сводка."
        : "Конфликт версии: состояние задачи изменилось на узле. Сверяем актуальную сводку перед повторной попыткой.";
      const resynced = this.requestReconciliation(nodeId, sessionId);
      this.setError({
        nodeId,
        sessionId,
        title,
        message: msg,
        kind: "conflict",
        requiresResync: resynced,
      });
      return { status: "failed", message: msg };
    }
    if (apiErr?.isUncertain) {
      const msg =
        "Ответ от узла потерян — исход операции неизвестен. Запрошена свежая сводка без автоматического повтора.";
      const resynced = this.requestReconciliation(nodeId, sessionId);
      this.setError({
        nodeId,
        sessionId,
        title,
        message: msg,
        kind: "uncertain",
        requiresResync: resynced,
      });
      return { status: "failed", message: msg };
    }
    if (apiErr?.isNodeOffline) {
      const msg = "Узел не в сети. Повторите после восстановления связи.";
      this.setError({
        nodeId,
        sessionId,
        title,
        message: msg,
        kind: "offline",
        requiresResync: false,
      });
      return { status: "failed", message: msg };
    }
    const msg =
      err instanceof Error && err.message
        ? err.message
        : "Не удалось изменить состояние архива.";
    this.setError({
      nodeId,
      sessionId,
      title,
      message: msg,
      kind: "error",
      requiresResync: false,
    });
    return { status: "failed", message: msg };
  }

  setUndoHover(hovered: boolean): void {
    this.undo.setHover(hovered);
  }

  setUndoFocus(focused: boolean): void {
    this.undo.setFocus(focused);
  }

  dismissUndoToast(): void {
    this.undo.dismiss();
  }

  async executeUndo(): Promise<ArchiveActionOutcome> {
    const toast = this.undo.toast;
    if (!toast || toast.busy) {
      return { status: "blocked" };
    }
    if (this.ws.status !== "connected") {
      const msg = "Не удалось отменить: нет связи с сервером.";
      this.setError({
        nodeId: toast.nodeId,
        sessionId: toast.sessionId,
        title: toast.title,
        message: msg,
        kind: "offline",
        requiresResync: false,
      });
      this.undo.dismiss(toast.id);
      return { status: "failed", message: msg };
    }
    if (!this.shell.isNodeOnline(toast.nodeId)) {
      const msg = "Не удалось отменить: узел не в сети.";
      this.setError({
        nodeId: toast.nodeId,
        sessionId: toast.sessionId,
        title: toast.title,
        message: msg,
        kind: "offline",
        requiresResync: false,
      });
      this.undo.dismiss(toast.id);
      return { status: "failed", message: msg };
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
    this.undo.destroy();
  }
}
