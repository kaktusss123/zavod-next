import type { AttachmentRef, Capabilities, NodeInfo } from "../gen/client.js";
import { supportsFirstSendRecovery, type ZavodApi } from "../lib/api.js";
import type {
  FirstSendRecoveryRecord,
  KeyValueStorage,
} from "../lib/firstSendRecoveryStorage.js";
import {
  acknowledgeRecoveryStorage,
  buildDraftConflictMessage,
  canAcknowledgeRecoveryStorage,
  clearRecoveryRecord,
  createInitialStorageState,
  getRecoveryStorageMessage,
  getRecoveryStorageRetryLabel,
  hasIncompatibleLocalMaterials,
  inspectRecoveryStorage,
  isRecoveryStorageAcknowledged,
  persistRecoveryRecord,
  retryActiveRecoveryAttempt,
  STORAGE_UNAVAILABLE_WARNING,
  type LedgerInspectOutcome,
  type PersistOptions,
  type RecoveryStorageState,
} from "../lib/firstSendRecoveryLedger.js";
import {
  acceptedDeliveryIssue,
  buildRecoveryRecord,
  classifyFirstSendError,
  createConflictBlockedMessage,
  findContinuationBlocker,
  hydrateFromRecoveryRecord,
  INTEGRITY_CONFLICT_MESSAGE,
  REATTACHED_RECONCILE_MESSAGE,
  REATTACHED_RELOAD_MESSAGE,
  RECOVERY_DOWNGRADED_UPLOAD_REASON,
  shouldPreserveLocalDraftOnDelivery,
  summarizeReconcileUploads,
} from "../lib/firstSendRecovery.js";
import {
  createEmptyFirstSendDraft,
  createPendingFile,
  deduplicatePaths,
  findDraftCapabilityConflicts,
  freezePendingInput,
  getAllowedThinkingLevels,
  hasUnverifiedActiveFiles,
  populateMissingDraftCapabilities,
  reconcileDraftWithCapabilities,
  requiresExplicitRemoval,
  resolveThinkingLevelForModel,
  validateLaunchDraft,
  type CompletedSessionNotice,
  type FirstSendActionResult,
  type FirstSendAttempt,
  type FirstSendDraft,
  type FirstSendFile,
  type TextSelection,
} from "../lib/firstSendState.js";
import { KnownProjectsCatalog } from "../lib/knownProjectsCatalog.svelte.js";
import { getPermissionModeKind } from "../lib/permissionModes.js";
import {
  applyCreateFailure,
  applyInputFailure,
  applyUploadFailure,
  applyUploadReconcileFailure,
  assertCreateSessionResponse,
  assertCreationReceiptResponse,
  assertInputReceiptResponse,
  assertReconcileUploadResponse,
  assertSubmitInputResponse,
  assertUploadResponse,
  LEGACY_NODE_NOTICE,
  RECOVERY_DOWNGRADED_NOTICE,
  resolveLegacyNodeLimitationNotice,
} from "../lib/firstSendTransitions.js";
import { uuidv7 } from "../lib/uuidv7.js";

export interface FirstSendStoreOptions {
  readonly api: ZavodApi;
  readonly getNode: (nodeId: string) => NodeInfo | undefined;
  readonly isConnected?: () => boolean;
  readonly storage?: KeyValueStorage | null;
  readonly restoreOnly?: boolean;
  readonly generateId?: () => string;
}

const DISCONNECTED_REASON =
  "Нет связи с сервером. Текст остался в этой вкладке, повторите после восстановления связи.";

const REPLACEABLE_STATUSES = new Set<FirstSendFile["status"]>([
  "failed",
  "missing_after_reload",
  "needs_node_confirmation",
  "integrity_conflict",
  "legacy_uncertain",
  "uncertain",
]);

/**
 * Single in-memory owner of the home first-send draft, sequential
 * create -> upload -> send pipeline, and reload recovery via sessionStorage.
 * Independent of SessionStore lifecycle and ordinary ComposerStore drafts.
 */
export class FirstSendStore {
  draft = $state<FirstSendDraft>(createEmptyFirstSendDraft());
  files = $state<FirstSendFile[]>([]);
  attempt = $state<FirstSendAttempt | null>(null);
  activity = $state<"idle" | "submitting" | "reconciling">("idle");
  onHomeView = $state(true);
  lastCompletedSession = $state<CompletedSessionNotice | null>(null);
  storageState = $state<RecoveryStorageState>(createInitialStorageState());
  recoveryNotice = $state<string | null>(null);
  readonly knownProjects: KnownProjectsCatalog;

  private attemptNeedsRecovery = $state(false);
  private readonly api: ZavodApi;
  private readonly getNode: (nodeId: string) => NodeInfo | undefined;
  private readonly isConnected: () => boolean;
  private readonly storage: KeyValueStorage | null | undefined;
  private readonly restoreOnly: boolean;
  private readonly generateId: () => string;
  private attemptEpoch = 0;

  constructor(options: FirstSendStoreOptions) {
    this.api = options.api;
    this.getNode = options.getNode;
    this.isConnected = options.isConnected ?? (() => true);
    this.storage = options.storage;
    this.restoreOnly = options.restoreOnly ?? false;
    this.generateId = options.generateId ?? uuidv7;
    this.knownProjects = new KnownProjectsCatalog(this.api, this.getNode);

    this.inspectStorage();
  }

  storageAvailable = $derived(this.storageState.kind === "ok");
  storageReadFailed = $derived(this.storageState.kind === "read_failed");
  storageDeleteFailed = $derived(this.storageState.kind === "stale_cleanup");
  storageRiskAcknowledged = $derived(isRecoveryStorageAcknowledged(this.storageState));
  storageCanAcknowledge = $derived(canAcknowledgeRecoveryStorage(this.storageState));
  storageWarning = $derived(getRecoveryStorageMessage(this.storageState));
  storageRetryLabel = $derived(getRecoveryStorageRetryLabel(this.storageState));

  busy = $derived(this.activity !== "idle");
  reconciling = $derived(this.activity === "reconciling");
  isLaunchLocked = $derived(this.busy || this.attempt !== null);
  showRecoveryPanel = $derived(
    this.attempt !== null &&
      (this.attemptNeedsRecovery ||
        this.activity !== "submitting" ||
        this.attempt.fromStorage),
  );

  isInputFrozen = $derived.by<boolean>(() => {
    const cur = this.attempt;
    return Boolean(
      cur &&
        (cur.input.kind === "uncertain" ||
          (cur.input.kind === "accepted" && cur.input.deliveryState !== "not_sent")),
    );
  });

  isTextLocked = $derived.by<boolean>(() => {
    if (this.busy) return true;
    const cur = this.attempt;
    if (!cur) return false;
    if (cur.sessionId === null) return true;
    if (cur.input.kind === "uncertain") return cur.input.pending !== null;
    if (cur.input.kind === "accepted") return cur.input.deliveryState !== "not_sent";
    return false;
  });

  targetNodeSupportsRecovery = $derived.by<boolean>(() => {
    if (this.attempt) return this.canUseRecoveryNow(this.attempt);
    return this.draft.nodeId
      ? supportsFirstSendRecovery(this.getNode(this.draft.nodeId))
      : false;
  });

  legacyNodeLimitationNotice = $derived.by<string | null>(() => {
    const nodeId = this.attempt?.nodeId ?? this.draft.nodeId;
    const node = nodeId ? this.getNode(nodeId) : undefined;
    return resolveLegacyNodeLimitationNotice(this.attempt, node);
  });

  canReconcile = $derived(
    Boolean(
      this.attempt &&
        this.targetNodeSupportsRecovery &&
        !this.busy &&
        !(this.attempt.sessionId === null && this.attempt.createConflict !== null),
    ),
  );

  acceptedAttachments = $derived.by<AttachmentRef[]>(() =>
    this.files.flatMap((item) =>
      item.status === "accepted" && item.ref !== null ? [item.ref] : [],
    ),
  );

  capabilityConflicts = $derived.by<string[]>(() => {
    if (this.attempt !== null || !this.draft.nodeId) return [];
    const node = this.getNode(this.draft.nodeId);
    if (!node || node.state !== "online") return [];
    return findDraftCapabilityConflicts(this.draft, node.capabilities);
  });

  setOnHomeView(active: boolean): void {
    this.onHomeView = active;
  }

  dismissCompletedSession(): void {
    this.lastCompletedSession = null;
  }

  acknowledgeStorageUnavailable(): void {
    this.storageState = acknowledgeRecoveryStorage(this.storageState);
  }

  retryStorageCheck(): boolean {
    if (this.busy) return false;
    if (this.attempt === null) {
      return this.inspectStorage().kind !== "blocked";
    }
    const result = retryActiveRecoveryAttempt(
      this.storage,
      this.storageState,
      buildRecoveryRecord(this.attempt, this.files),
    );
    this.storageState = result.state;
    if (result.ok) this.clearStorageIssues();
    return result.ok;
  }

  restorePendingRecoveredAttempt(): boolean {
    if (this.busy || this.attempt !== null || this.storageState.kind !== "draft_conflict") {
      return false;
    }
    const record = this.storageState.record;
    this.storageState = { kind: "ok", persistedRecord: record };
    this.applyHydratedRecord(record);
    return true;
  }

  discardPendingRecoveredAttempt(): boolean {
    if (this.busy || this.attempt !== null || this.storageState.kind !== "draft_conflict") {
      return false;
    }
    const result = clearRecoveryRecord(
      this.storage,
      this.storageState,
      this.storageState.record.createCommandId,
      (record) => buildDraftConflictMessage(this.draft, this.files, record),
    );
    this.storageState = result.state;
    if (result.cleared) this.recoveryNotice = null;
    return result.cleared;
  }

  setText(text: string): void {
    if (!this.isTextLocked) this.draft = { ...this.draft, text };
  }

  setSelection(selection: TextSelection | null): void {
    this.draft = { ...this.draft, selection };
  }

  setTitle(title: string): void {
    if (!this.isLaunchLocked) this.draft = { ...this.draft, title };
  }

  setNodeId(nodeId: string | null): void {
    if (this.isLaunchLocked || this.draft.nodeId === nodeId) return;
    this.knownProjects.cancel(this.draft.nodeId);
    const node = nodeId ? this.getNode(nodeId) : undefined;
    const base: FirstSendDraft = { ...this.draft, nodeId, projectPaths: [] };
    this.draft = node
      ? reconcileDraftWithCapabilities(base, node.capabilities)
      : {
          ...base,
          harness: null,
          modelId: null,
          thinkingLevel: null,
          permissionMode: null,
          permissionModeKind: null,
        };
    if (nodeId !== null && this.files.length > 0) {
      this.files = this.files.map((item) =>
        item.status === "removed"
          ? item
          : { ...item, status: "needs_node_confirmation", issue: null },
      );
    }
  }

  setProjectPaths(paths: readonly string[]): void {
    if (!this.isLaunchLocked) {
      this.draft = { ...this.draft, projectPaths: deduplicatePaths(paths) };
    }
  }

  setHarness(harness: string | null): void {
    if (this.isLaunchLocked) return;
    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    this.draft =
      node && harness
        ? reconcileDraftWithCapabilities({ ...this.draft, harness }, node.capabilities)
        : {
            ...this.draft,
            harness,
            modelId: null,
            thinkingLevel: null,
            permissionMode: null,
            permissionModeKind: null,
          };
  }

  setModelId(modelId: string | null): void {
    if (this.isLaunchLocked) return;
    if (modelId === null) {
      this.draft = { ...this.draft, modelId: null, thinkingLevel: null };
      return;
    }
    const cap = this.selectedCapability();
    const model = cap?.models.find((m) => m.id === modelId);
    if (!cap || !model) return;
    this.draft = {
      ...this.draft,
      modelId: model.id,
      thinkingLevel: resolveThinkingLevelForModel(cap, model, this.draft.thinkingLevel),
    };
  }

  setThinkingLevel(thinkingLevel: string | null): void {
    if (this.isLaunchLocked) return;
    if (
      thinkingLevel !== null &&
      !getAllowedThinkingLevels(this.selectedCapability(), this.draft.modelId).includes(
        thinkingLevel,
      )
    ) {
      return;
    }
    this.draft = { ...this.draft, thinkingLevel };
  }

  setPermissionMode(permissionMode: string | null): void {
    if (this.isLaunchLocked) return;
    if (permissionMode === null) {
      this.draft = {
        ...this.draft,
        permissionMode: null,
        permissionModeKind: null,
      };
      return;
    }
    const cap = this.selectedCapability();
    if (!cap || !cap.permissionModes.includes(permissionMode)) return;
    this.draft = {
      ...this.draft,
      permissionMode,
      permissionModeKind: getPermissionModeKind(cap.permissionModeKinds, permissionMode),
    };
  }

  syncCapabilities(nodeId: string, capabilities: readonly Capabilities[]): void {
    if (this.isLaunchLocked || this.draft.nodeId !== nodeId) return;
    const next = populateMissingDraftCapabilities(this.draft, capabilities);
    if (next !== this.draft) this.draft = next;
  }

  addFiles(newFiles: readonly File[]): void {
    if (this.busy || newFiles.length === 0 || this.isInputFrozen) return;
    this.files = [
      ...this.files,
      ...newFiles.map((file) => createPendingFile(this.generateId(), file)),
    ];
    if (this.attempt) this.persistAttempt();
  }

  confirmFileForCurrentNode(attachmentId: string): boolean {
    if (this.busy || this.attempt !== null) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || item.status !== "needs_node_confirmation") return false;
    this.updateFile(attachmentId, { status: "pending", issue: null });
    return true;
  }

  confirmAllFilesForCurrentNode(): void {
    if (this.busy || this.attempt !== null) return;
    this.files = this.files.map((item) =>
      item.status === "needs_node_confirmation"
        ? { ...item, status: "pending", issue: null }
        : item,
    );
  }

  removeFile(attachmentId: string): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || requiresExplicitRemoval(item)) return false;
    if (this.attempt) {
      this.updateFile(attachmentId, { status: "removed", file: null, ref: null, issue: null });
      this.persistAttempt();
      return true;
    }
    this.files = this.files.filter((f) => f.attachmentId !== attachmentId);
    return true;
  }

  acknowledgeAndRemoveFile(attachmentId: string): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || !requiresExplicitRemoval(item)) return false;
    this.updateFile(attachmentId, {
      status: "removed",
      file: null,
      ref: null,
      reattached: false,
      issue: null,
    });
    if (this.attempt) this.persistAttempt();
    return true;
  }

  replaceFile(attachmentId: string, newFile: File): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || !REPLACEABLE_STATUSES.has(item.status)) return false;
    const replacement = createPendingFile(this.generateId(), newFile);
    this.files = this.files.map((f) => (f.attachmentId === attachmentId ? replacement : f));
    if (this.attempt) this.persistAttempt();
    return true;
  }

  reattachFileForRetry(attachmentId: string, file: File): boolean {
    if (
      this.busy ||
      this.isInputFrozen ||
      !this.attempt ||
      !this.canUseRecoveryNow(this.attempt)
    ) {
      return false;
    }
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || item.status !== "uncertain" || item.file !== null) return false;
    this.updateFile(attachmentId, { file, ref: null, reattached: true, issue: null });
    this.persistAttempt();
    return true;
  }

  async submit(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    if (this.attempt) return this.continueAttempt();
    if (!this.isConnected()) return { kind: "invalid", reason: DISCONNECTED_REASON };

    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    const checked = validateLaunchDraft(this.draft, node, this.files);
    if (!checked.ok) return { kind: "invalid", reason: checked.reason };

    if (
      this.storageState.kind === "read_failed" ||
      this.storageState.kind === "stale_cleanup" ||
      this.storageState.kind === "draft_conflict" ||
      this.storageState.kind === "unavailable"
    ) {
      const outcome = this.inspectStorage();
      if (outcome.kind === "hydrate") {
        return this.needsAction(
          this.recoveryNotice ?? "Найдена незавершённая попытка.",
          outcome.record.sessionId,
        );
      }
      if (outcome.kind === "corrupted") {
        return this.needsAction(outcome.notice, null);
      }
      if (outcome.kind === "blocked" && !outcome.allowContinueWithoutStorage && !this.restoreOnly) {
        return this.needsAction(outcome.reason, null, true);
      }
    }

    const candidate: FirstSendAttempt = {
      nodeId: node!.nodeId,
      supportsRecovery: supportsFirstSendRecovery(node),
      createCommandId: this.generateId(),
      createRequest: checked.request,
      fromStorage: false,
      sessionId: null,
      createUncertain: false,
      createConflict: null,
      input: { kind: "idle" },
      issue: null,
    };

    if (!this.persistAttempt(candidate, { step: { kind: "create" } })) {
      return this.needsAction(
        this.storageWarning ?? STORAGE_UNAVAILABLE_WARNING,
        null,
        true,
      );
    }

    this.attempt = candidate;
    this.recoveryNotice = null;
    return this.continueAttempt();
  }

  async continueAttempt(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    const cur = this.attempt;
    if (!cur) return { kind: "invalid", reason: "Нет активной попытки запуска." };
    const targetError = this.checkTargetOnline(cur.nodeId);
    if (targetError) return this.needsAction(targetError, cur.sessionId);
    const blocker = findContinuationBlocker(cur, this.files, this.canUseRecoveryNow(cur));
    if (blocker) return this.needsAction(blocker, cur.sessionId);

    return this.runActivity("submitting", async (epoch) => {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      if (this.attempt!.sessionId === null) {
        const stop = await this.executeCreateStep(epoch);
        if (stop) return stop;
      }
      if (!this.isActive(epoch) || !this.attempt!.sessionId) return { kind: "aborted" };
      const uploadStop = await this.executeUploadSteps(epoch);
      if (uploadStop) return uploadStop;
      if (!this.isActive(epoch) || !this.attempt!.sessionId) return { kind: "aborted" };
      return this.executeInputStep(epoch, false);
    });
  }

  async replayLostInputWithSameKey(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    const cur = this.attempt;
    if (!cur?.sessionId || cur.input.kind !== "uncertain" || cur.input.pending !== null) {
      return { kind: "invalid", reason: "Нет потерянной после перезагрузки отправки для повтора." };
    }
    if (cur.input.conflict === "confirmed") {
      return this.needsAction(
        "Этот ключ отправки уже принят машиной с другим содержимым. Нажмите «Сверить», откройте сессию или нажмите «Начать заново».",
        cur.sessionId,
      );
    }
    const targetError = this.checkTargetOnline(cur.nodeId);
    if (targetError) return this.needsAction(targetError, cur.sessionId);
    if (hasUnverifiedActiveFiles(this.files)) {
      return this.needsAction(
        "Нельзя повторить отправку с неполным набором вложений. Сначала сверьте файлы или начните заново.",
        cur.sessionId,
      );
    }
    if (!this.draft.text.trim() && this.acceptedAttachments.length === 0) {
      return { kind: "invalid", reason: "Введите сообщение перед повтором отправки." };
    }
    return this.runActivity("submitting", (epoch) => this.executeInputStep(epoch, true));
  }

  async reconcile(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    const cur = this.attempt;
    if (!cur) return { kind: "invalid", reason: "Нет активной попытки для сверки." };
    if (cur.sessionId === null && cur.createConflict !== null) {
      return this.needsAction(
        createConflictBlockedMessage(cur.createConflict, cur.createRequest !== null),
        null,
      );
    }
    const targetError = this.checkTargetOnline(cur.nodeId);
    if (targetError) return this.needsAction(targetError, cur.sessionId);
    if (!this.canUseRecoveryNow(cur)) {
      return this.needsAction(
        cur.supportsRecovery ? RECOVERY_DOWNGRADED_NOTICE : LEGACY_NODE_NOTICE,
        cur.sessionId,
      );
    }

    return this.runActivity("reconciling", async (epoch) => {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      this.attempt = { ...this.attempt!, issue: null };

      if (this.attempt.sessionId === null) {
        try {
          const receipt = await this.api.getCreationReceipt(
            this.attempt.nodeId,
            this.attempt.createCommandId,
          );
          if (!this.isActive(epoch)) return { kind: "aborted" };
          const sessionId = assertCreationReceiptResponse(receipt);
          this.attempt = {
            ...this.attempt!,
            sessionId,
            createUncertain: false,
            issue: null,
          };
          this.persistAttempt();
        } catch (err) {
          if (!this.isActive(epoch)) return { kind: "aborted" };
          const classified = classifyFirstSendError(err, "reconcile", true);
          this.attempt = { ...this.attempt!, issue: classified.issue };
          return this.needsAction(classified.issue.message, null);
        }
      }

      const activeSessionId = this.attempt.sessionId;
      if (!activeSessionId) return { kind: "aborted" };

      // Check furthest reached step first so confirmed input never depends on upload copies.
      if (this.attempt.input.kind === "uncertain" || this.attempt.input.kind === "accepted") {
        const inputCommandId = this.attempt.input.commandId;
        try {
          const receipt = await this.api.getInputReceipt(
            this.attempt.nodeId,
            activeSessionId,
            inputCommandId,
          );
          if (!this.isActive(epoch)) return { kind: "aborted" };
          assertInputReceiptResponse(receipt, activeSessionId);
          const outcome = this.applyAcceptedInput(
            this.attempt!.nodeId,
            receipt.sessionId,
            inputCommandId,
            receipt.deliveryAttemptId,
            receipt.deliveryState,
            true,
            null,
          );
          if (receipt.deliveryState === "not_sent") {
            if (await this.reconcileUploads(epoch, this.attempt!.nodeId, activeSessionId)) {
              return { kind: "aborted" };
            }
          }
          return outcome;
        } catch (err) {
          if (!this.isActive(epoch)) return { kind: "aborted" };
          const classified = classifyFirstSendError(err, "reconcile", true);
          this.attempt = { ...this.attempt!, issue: classified.issue };
          if (classified.isNotFound) {
            if (await this.reconcileUploads(epoch, this.attempt!.nodeId, activeSessionId)) {
              return { kind: "aborted" };
            }
          }
          return this.needsAction(classified.issue.message, activeSessionId);
        }
      }

      if (await this.reconcileUploads(epoch, this.attempt.nodeId, activeSessionId)) {
        return { kind: "aborted" };
      }
      return this.needsAction(summarizeReconcileUploads(this.files), activeSessionId);
    });
  }

  abandonAttempt(options?: { readonly clearDraft?: boolean }): boolean {
    if (this.busy) return false;
    this.attemptEpoch++;
    this.resetAttemptState(Boolean(options?.clearDraft));
    return true;
  }

  /** Clears only completed-session notices when rows are hidden/removed from the shell list. */
  clearCompletedSessions(nodeId: string, removedIds: readonly string[]): void {
    if (
      removedIds.length > 0 &&
      this.lastCompletedSession?.nodeId === nodeId &&
      removedIds.includes(this.lastCompletedSession.sessionId)
    ) {
      this.lastCompletedSession = null;
    }
  }

  /** Clears both completed notice and active recovery attempt on confirmed session deletion. */
  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.clearCompletedSessions(nodeId, removedIds);
    if (
      this.attempt?.nodeId === nodeId &&
      this.attempt.sessionId !== null &&
      removedIds.includes(this.attempt.sessionId)
    ) {
      this.attemptEpoch++;
      this.activity = "idle";
      this.resetAttemptState(false);
      this.recoveryNotice = "Созданная сессия была удалена. Текст остался в этой вкладке.";
    }
  }

  destroy(): void {
    this.attemptEpoch++;
    this.activity = "idle";
    this.knownProjects.destroy();
  }

  private applyHydratedRecord(record: FirstSendRecoveryRecord): void {
    const hydrated = hydrateFromRecoveryRecord(record);
    this.files = hydrated.files;
    this.attempt = hydrated.attempt;
    this.attemptNeedsRecovery = true;
    this.recoveryNotice = hydrated.notice;
  }

  private inspectStorage(): LedgerInspectOutcome {
    const hasMaterials = hasIncompatibleLocalMaterials(this.draft, this.files);
    const result = inspectRecoveryStorage(
      this.storage,
      this.storageState,
      hasMaterials,
      (record) => buildDraftConflictMessage(this.draft, this.files, record),
    );
    this.storageState = result.state;
    if (result.outcome.kind === "hydrate") {
      this.applyHydratedRecord(result.outcome.record);
    } else if (result.outcome.kind === "corrupted") {
      this.recoveryNotice = result.outcome.notice;
    } else if (result.outcome.kind === "ok") {
      this.recoveryNotice = null;
    }
    return result.outcome;
  }

  private clearStorageIssues(): void {
    if (this.attempt?.issue?.code === "storage") {
      this.attempt = { ...this.attempt, issue: null };
    }
    if (this.files.some((f) => f.issue?.code === "storage")) {
      this.files = this.files.map((item) =>
        item.issue?.code === "storage" ? { ...item, issue: null } : item,
      );
    }
  }

  private clearPersistedRecord(expectedCreateCommandId: string | null): void {
    const result = clearRecoveryRecord(
      this.storage,
      this.storageState,
      expectedCreateCommandId,
      (record) => buildDraftConflictMessage(this.draft, this.files, record),
    );
    this.storageState = result.state;
  }

  private canUseRecoveryNow(attempt: FirstSendAttempt): boolean {
    return (
      attempt.supportsRecovery &&
      supportsFirstSendRecovery(this.getNode(attempt.nodeId))
    );
  }

  private selectedCapability(): Capabilities | undefined {
    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    return node?.capabilities.find((c) => c.harness === this.draft.harness);
  }

  private isActive(epoch: number): boolean {
    return epoch === this.attemptEpoch && this.attempt !== null;
  }

  private needsAction(
    reason: string,
    sessionId: string | null,
    storageBlocked?: boolean,
  ): FirstSendActionResult {
    return storageBlocked
      ? { kind: "needs_action", reason, sessionId, storageBlocked }
      : { kind: "needs_action", reason, sessionId };
  }

  private checkTargetOnline(nodeId: string): string | null {
    if (!this.isConnected()) return DISCONNECTED_REASON;
    const node = this.getNode(nodeId);
    if (!node) return "Исходная машина недоступна.";
    return node.state === "online"
      ? null
      : "Исходная машина не в сети. Текст остался в этой вкладке.";
  }

  private resetAttemptState(
    clearDraft: boolean,
    preservedNodeId?: string | null,
  ): void {
    const prevCreateId = this.attempt?.createCommandId ?? null;
    this.attempt = null;
    this.attemptNeedsRecovery = false;
    this.recoveryNotice = null;
    if (clearDraft) {
      const nextNodeId =
        preservedNodeId !== undefined ? preservedNodeId : this.draft.nodeId;
      const base: FirstSendDraft = { ...createEmptyFirstSendDraft(), nodeId: nextNodeId };
      const node = nextNodeId ? this.getNode(nextNodeId) : undefined;
      this.draft = node ? reconcileDraftWithCapabilities(base, node.capabilities) : base;
      this.files = [];
    } else {
      this.files = this.files.flatMap((item) =>
        item.status !== "removed" && item.file !== null
          ? [createPendingFile(this.generateId(), item.file)]
          : [],
      );
    }
    this.clearPersistedRecord(prevCreateId);
    if (this.storageState.kind === "draft_conflict") {
      this.inspectStorage();
    }
  }

  private async runActivity(
    mode: "submitting" | "reconciling",
    fn: (epoch: number) => Promise<FirstSendActionResult>,
  ): Promise<FirstSendActionResult> {
    const epoch = this.attemptEpoch;
    this.activity = mode;
    try {
      return await fn(epoch);
    } finally {
      if (epoch === this.attemptEpoch) {
        if (this.attempt !== null) this.attemptNeedsRecovery = true;
        this.activity = "idle";
      }
    }
  }

  private persistAttempt(
    attempt: FirstSendAttempt | null = this.attempt,
    options?: PersistOptions,
  ): boolean {
    if (!attempt) return false;
    if (this.restoreOnly) return true;
    const result = persistRecoveryRecord(
      this.storage,
      this.storageState,
      buildRecoveryRecord(attempt, this.files),
      options,
    );
    this.storageState = result.state;
    return result.ok;
  }

  private async executeCreateStep(epoch: number): Promise<FirstSendActionResult | null> {
    const cur = this.attempt;
    if (!cur?.createRequest) return null;
    this.attempt = { ...cur, issue: null };
    if (!this.persistAttempt(this.attempt, { step: { kind: "create" } })) {
      const warning = this.storageWarning ?? STORAGE_UNAVAILABLE_WARNING;
      this.attempt = {
        ...this.attempt,
        issue: { code: "storage", message: warning },
      };
      return this.needsAction(warning, null, true);
    }
    try {
      const res = await this.api.createSession(cur.nodeId, cur.createCommandId, cur.createRequest);
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const sessionId = assertCreateSessionResponse(res, cur.createCommandId);
      this.attempt = {
        ...this.attempt!,
        sessionId,
        createUncertain: false,
        createConflict: null,
        issue: null,
      };
      this.persistAttempt();
      return null;
    } catch (err) {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const outcome = applyCreateFailure(this.attempt!, err);
      if (outcome.nextAttempt) {
        this.attempt = outcome.nextAttempt;
        this.persistAttempt(this.attempt, {
          clearUnsafeConflictOnFailure: outcome.nextAttempt.createConflict !== null,
        });
      } else {
        const prevCreateId = this.attempt!.createCommandId;
        this.attempt = null;
        this.attemptNeedsRecovery = false;
        this.clearPersistedRecord(prevCreateId);
        this.recoveryNotice = outcome.reason;
      }
      return this.needsAction(outcome.reason, null);
    }
  }

  private async executeUploadSteps(epoch: number): Promise<FirstSendActionResult | null> {
    const cur = this.attempt;
    if (!cur?.sessionId) return null;
    const sessionId = cur.sessionId;

    for (const item of this.files) {
      if (item.status === "removed" || item.status === "accepted") continue;
      if (item.status === "integrity_conflict") {
        return this.needsAction(item.issue?.message ?? INTEGRITY_CONFLICT_MESSAGE, sessionId);
      }
      if (item.status === "legacy_uncertain") {
        return this.needsAction(
          "Статус загрузки файла неизвестен, машина не поддерживает сверку. Уберите вложение или загрузите файл заново.",
          sessionId,
        );
      }
      // Never downgrade an idempotent PUT attempt to POST, including mid-list capability changes.
      if (cur.supportsRecovery && !this.canUseRecoveryNow(cur)) {
        return this.needsAction(RECOVERY_DOWNGRADED_UPLOAD_REASON, sessionId);
      }
      const usePut = cur.supportsRecovery;
      if (!item.file) return this.needsAction("Отсутствует локальный файл для загрузки.", sessionId);
      const prevStatus = item.status;
      this.updateFile(item.attachmentId, { status: "uploading", issue: null });
      if (
        !this.persistAttempt(this.attempt, {
          step: { kind: "upload", attachmentId: item.attachmentId },
        })
      ) {
        const warning = this.storageWarning ?? STORAGE_UNAVAILABLE_WARNING;
        this.updateFile(item.attachmentId, {
          status: prevStatus,
          issue: { code: "storage", message: warning },
        });
        return this.needsAction(warning, sessionId, true);
      }
      try {
        const rawRef = usePut
          ? await this.api.putSessionUpload(cur.nodeId, sessionId, item.attachmentId, item.file)
          : await this.api.uploadSessionFile(cur.nodeId, sessionId, item.file);
        if (!this.isActive(epoch)) return { kind: "aborted" };
        const ref = assertUploadResponse(rawRef, item.attachmentId, usePut);
        this.updateFile(item.attachmentId, {
          status: "accepted",
          ref,
          reattached: false,
          issue: null,
        });
        this.persistAttempt();
      } catch (err) {
        if (!this.isActive(epoch)) return { kind: "aborted" };
        const failure = applyUploadFailure(prevStatus, err, usePut);
        this.updateFile(item.attachmentId, failure.patch);
        this.persistAttempt();
        return this.needsAction(failure.reason, sessionId);
      }
    }
    return null;
  }

  private async executeInputStep(
    epoch: number,
    reuseLostKey: boolean,
  ): Promise<FirstSendActionResult> {
    const cur = this.attempt;
    if (!cur?.sessionId) {
      return { kind: "invalid", reason: "Сессия ещё не готова к отправке сообщения." };
    }
    const sessionId = cur.sessionId;
    if (hasUnverifiedActiveFiles(this.files)) {
      return this.needsAction(
        "Не все вложения подтверждены. Сверьте файлы перед отправкой сообщения.",
        sessionId,
      );
    }

    const pending =
      cur.input.kind === "uncertain" && cur.input.pending !== null
        ? cur.input.pending
        : freezePendingInput(
            reuseLostKey && cur.input.kind === "uncertain"
              ? cur.input.commandId
              : this.generateId(),
            this.draft.text,
            this.acceptedAttachments,
          );
    if (!pending.request.text.trim() && (pending.request.attachments?.length ?? 0) === 0) {
      return { kind: "invalid", reason: "Введите сообщение или прикрепите файл перед отправкой." };
    }

    const prevInput = cur.input;
    this.attempt = {
      ...cur,
      input: {
        kind: "uncertain",
        commandId: pending.commandId,
        pending: reuseLostKey ? null : pending,
      },
      issue: null,
    };
    if (!this.persistAttempt(this.attempt, { step: { kind: "input" } })) {
      const warning = this.storageWarning ?? STORAGE_UNAVAILABLE_WARNING;
      this.attempt = {
        ...this.attempt,
        input: prevInput,
        issue: { code: "storage", message: warning },
      };
      return this.needsAction(warning, sessionId, true);
    }

    try {
      const res = await this.api.submitInput(
        cur.nodeId,
        sessionId,
        pending.commandId,
        pending.request,
      );
      if (!this.isActive(epoch)) return { kind: "aborted" };
      assertSubmitInputResponse(res, pending.commandId);
      return this.applyAcceptedInput(
        cur.nodeId,
        sessionId,
        pending.commandId,
        res.deliveryAttemptId ?? null,
        res.deliveryState ?? null,
        false,
        pending.request.text,
      );
    } catch (err) {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const failure = applyInputFailure(this.attempt!, prevInput, pending, reuseLostKey, err);
      this.attempt = failure.nextAttempt;
      this.persistAttempt();
      return this.needsAction(failure.reason, sessionId);
    }
  }

  private async reconcileUploads(
    epoch: number,
    nodeId: string,
    sessionId: string,
  ): Promise<boolean> {
    for (const item of this.files) {
      if (item.status === "removed" || item.status === "integrity_conflict") continue;
      if (item.reattached) {
        // GET metadata cannot prove re-selected bytes match the remote file, even after
        // reload when the local File handle is gone. Skip the useless GET and require PUT.
        this.updateFile(item.attachmentId, {
          status: "uncertain",
          ref: null,
          issue: {
            code: "policy",
            message:
              item.file !== null ? REATTACHED_RECONCILE_MESSAGE : REATTACHED_RELOAD_MESSAGE,
          },
        });
        continue;
      }
      try {
        const rawRef = await this.api.getSessionUpload(nodeId, sessionId, item.attachmentId);
        if (!this.isActive(epoch)) return true;
        const ref = assertReconcileUploadResponse(rawRef, item.attachmentId);
        this.updateFile(item.attachmentId, {
          status: "accepted",
          ref,
          reattached: false,
          issue: null,
        });
        this.persistAttempt();
      } catch (err) {
        if (!this.isActive(epoch)) return true;
        const failure = applyUploadReconcileFailure(item, err);
        this.updateFile(item.attachmentId, failure.patch);
        if (failure.shouldPersist) this.persistAttempt();
      }
    }
    return false;
  }

  private applyAcceptedInput(
    nodeId: string,
    sessionId: string,
    commandId: string,
    deliveryAttemptId: string | null,
    deliveryState: "dispatching" | "delivered" | "not_sent" | "uncertain" | null,
    fromReconcile: boolean,
    confirmedText: string | null,
  ): FirstSendActionResult {
    const cur = this.attempt;
    const knownSentText =
      confirmedText ??
      (cur?.input.kind === "uncertain"
        ? cur.input.conflict
          ? null
          : (cur.input.pending?.request.text ?? null)
        : cur?.input.kind === "accepted"
          ? cur.input.sentText
          : null);

    if (deliveryState === "delivered") {
      const preserveLocalDraft = shouldPreserveLocalDraftOnDelivery(
        knownSentText,
        this.draft,
        this.files,
        fromReconcile,
      );
      const shouldNavigate = !preserveLocalDraft && this.onHomeView;
      this.resetAttemptState(
        !preserveLocalDraft,
        preserveLocalDraft ? undefined : nodeId,
      );
      if (!shouldNavigate) {
        this.lastCompletedSession = {
          nodeId,
          sessionId,
          deliveryState,
          ...(preserveLocalDraft ? { preservedLocalDraft: true } : {}),
        };
      }
      return {
        kind: "completed",
        target: { nodeId, sessionId },
        shouldNavigate,
        deliveryState,
      };
    }

    if (cur) {
      this.attempt = {
        ...cur,
        input: {
          kind: "accepted",
          commandId,
          deliveryAttemptId,
          deliveryState,
          sentText: knownSentText,
        },
        issue: acceptedDeliveryIssue(deliveryState),
      };
      this.persistAttempt();
    }
    return {
      kind: "accepted_not_delivered",
      target: { nodeId, sessionId },
      deliveryState,
      deliveryAttemptId,
    };
  }

  private updateFile(attachmentId: string, patch: Partial<FirstSendFile>): void {
    this.files = this.files.map((item) =>
      item.attachmentId === attachmentId ? { ...item, ...patch } : item,
    );
  }
}
