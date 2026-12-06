import type { AttachmentRef, Capabilities, NodeInfo } from "../gen/client.js";
import { ApiError, supportsFirstSendRecovery, type ZavodApi } from "../lib/api.js";
import { isDeliveryState, isNonEmptyString } from "../lib/firstSendApi.js";
import {
  clearFirstSendRecoveryRecord,
  getDefaultSessionStorage,
  probeStorageAvailability,
  readFirstSendRecoveryRecord,
  writeFirstSendRecoveryRecord,
  type KeyValueStorage,
} from "../lib/firstSendRecoveryStorage.js";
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
  resolveUploadFailureStatus,
  shouldPreserveLocalDraftOnDelivery,
  summarizeReconcileUploads,
} from "../lib/firstSendRecovery.js";
import {
  createEmptyFirstSendDraft,
  createPendingFile,
  deduplicatePaths,
  findDraftCapabilityConflicts,
  freezePendingInput,
  hasUnverifiedActiveFiles,
  populateMissingDraftCapabilities,
  reconcileDraftWithCapabilities,
  requiresExplicitRemoval,
  validateLaunchDraft,
  type CompletedSessionNotice,
  type FirstSendActionResult,
  type FirstSendAttempt,
  type FirstSendDraft,
  type FirstSendFile,
  type FirstSendKeyConflict,
  type TextSelection,
} from "../lib/firstSendState.js";
import { uuidv7 } from "../lib/uuidv7.js";

export interface FirstSendStoreOptions {
  readonly api: ZavodApi;
  readonly getNode: (nodeId: string) => NodeInfo | undefined;
  readonly isConnected?: () => boolean;
  readonly storage?: KeyValueStorage | null;
  readonly generateId?: () => string;
}

const STORAGE_UNAVAILABLE_WARNING =
  "Не удалось сохранить состояние запуска в памяти вкладки. После перезагрузки восстановление будет недоступно.";
const CORRUPTED_STORAGE_NOTICE =
  "Повреждённая запись восстановления очищена. Проверьте существующие сессии перед новым запуском.";
const LEGACY_NODE_NOTICE =
  "Эта машина не поддерживает проверку статуса после обрыва. Загрузка файлов идёт без сверки.";
const LEGACY_ATTEMPT_UPGRADED_NOTICE =
  "Эта попытка начата до появления сверки на машине, поэтому проверка статуса для неё недоступна. Завершите её без сверки или начните заново.";
const RECOVERY_DOWNGRADED_NOTICE =
  "Эта машина временно не поддерживает проверку статуса после обрыва. Повтор загрузки заблокирован до возврата поддержки.";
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
  storageAvailable = $state(true);
  storageRiskAcknowledged = $state(false);
  storageWarning = $state<string | null>(null);
  recoveryNotice = $state<string | null>(null);
  knownProjectsByNode = $state<Record<string, readonly string[]>>({});
  knownProjectsLoading = $state<Record<string, boolean>>({});
  knownProjectsError = $state<Record<string, string | null>>({});

  private attemptNeedsRecovery = $state(false);
  private readonly api: ZavodApi;
  private readonly getNode: (nodeId: string) => NodeInfo | undefined;
  private readonly isConnected: () => boolean;
  private readonly storage: KeyValueStorage | null;
  private readonly generateId: () => string;
  private attemptEpoch = 0;
  private readonly knownProjectsSeq: Record<string, number> = {};

  constructor(options: FirstSendStoreOptions) {
    this.api = options.api;
    this.getNode = options.getNode;
    this.isConnected = options.isConnected ?? (() => true);
    this.storage =
      options.storage === undefined ? getDefaultSessionStorage() : options.storage;
    this.generateId = options.generateId ?? uuidv7;

    this.storageAvailable = probeStorageAvailability(this.storage);
    if (!this.storageAvailable) {
      this.storageWarning = STORAGE_UNAVAILABLE_WARNING;
    } else {
      this.hydrateFromStorage();
    }
  }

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
    if (this.attempt && !this.attempt.supportsRecovery) {
      return node && supportsFirstSendRecovery(node)
        ? LEGACY_ATTEMPT_UPGRADED_NOTICE
        : LEGACY_NODE_NOTICE;
    }
    if (!node || supportsFirstSendRecovery(node)) return null;
    return this.attempt?.supportsRecovery ? RECOVERY_DOWNGRADED_NOTICE : LEGACY_NODE_NOTICE;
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
    this.storageRiskAcknowledged = true;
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
    const prevNodeId = this.draft.nodeId;
    if (prevNodeId) {
      this.knownProjectsSeq[prevNodeId] = (this.knownProjectsSeq[prevNodeId] ?? 0) + 1;
      if (this.knownProjectsLoading[prevNodeId]) {
        this.knownProjectsLoading = { ...this.knownProjectsLoading, [prevNodeId]: false };
      }
    }
    const node = nodeId ? this.getNode(nodeId) : undefined;
    const base: FirstSendDraft = { ...this.draft, nodeId, projectPaths: [] };
    this.draft = node
      ? reconcileDraftWithCapabilities(base, node.capabilities)
      : { ...base, harness: null, modelId: null, thinkingLevel: null, permissionMode: null };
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
        : { ...this.draft, harness, modelId: null, thinkingLevel: null, permissionMode: null };
  }

  setModelId(modelId: string | null): void {
    if (this.isLaunchLocked) return;
    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    this.draft =
      node && this.draft.harness
        ? reconcileDraftWithCapabilities({ ...this.draft, modelId }, node.capabilities)
        : { ...this.draft, modelId, thinkingLevel: null };
  }

  setThinkingLevel(thinkingLevel: string | null): void {
    if (this.isLaunchLocked) return;
    if (thinkingLevel !== null) {
      const cap = this.selectedCapability();
      const model = cap?.models.find((m) => m.id === this.draft.modelId);
      const levels = cap?.supportsThinking && model?.thinkingLevels ? model.thinkingLevels : [];
      if (!levels.includes(thinkingLevel)) return;
    }
    this.draft = { ...this.draft, thinkingLevel };
  }

  setPermissionMode(permissionMode: string | null): void {
    if (this.isLaunchLocked) return;
    if (permissionMode !== null) {
      const cap = this.selectedCapability();
      if (!cap || !cap.permissionModes.includes(permissionMode)) return;
    }
    this.draft = { ...this.draft, permissionMode };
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
    if (this.attempt) this.tryPersistAttempt();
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
      this.tryPersistAttempt();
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
    if (this.attempt) this.tryPersistAttempt();
    return true;
  }

  replaceFile(attachmentId: string, newFile: File): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || !REPLACEABLE_STATUSES.has(item.status)) return false;
    const replacement = createPendingFile(this.generateId(), newFile);
    this.files = this.files.map((f) => (f.attachmentId === attachmentId ? replacement : f));
    if (this.attempt) this.tryPersistAttempt();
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
    this.tryPersistAttempt();
    return true;
  }

  async loadKnownProjects(nodeId: string): Promise<readonly string[] | null> {
    const node = this.getNode(nodeId);
    if (!node || node.state !== "online" || !supportsFirstSendRecovery(node)) return null;
    const seq = (this.knownProjectsSeq[nodeId] ?? 0) + 1;
    this.knownProjectsSeq[nodeId] = seq;
    this.knownProjectsLoading = { ...this.knownProjectsLoading, [nodeId]: true };
    this.knownProjectsError = { ...this.knownProjectsError, [nodeId]: null };
    try {
      const res = await this.api.listKnownProjects(nodeId);
      if (this.knownProjectsSeq[nodeId] !== seq) return null;
      const paths = deduplicatePaths(res.paths);
      this.knownProjectsByNode = { ...this.knownProjectsByNode, [nodeId]: paths };
      return paths;
    } catch (err) {
      if (this.knownProjectsSeq[nodeId] !== seq) return null;
      const classified = classifyFirstSendError(err, "known_projects");
      this.knownProjectsError = { ...this.knownProjectsError, [nodeId]: classified.issue.message };
      return null;
    } finally {
      if (this.knownProjectsSeq[nodeId] === seq) {
        this.knownProjectsLoading = { ...this.knownProjectsLoading, [nodeId]: false };
      }
    }
  }

  async submit(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    if (this.attempt) return this.continueAttempt();
    if (!this.isConnected()) return { kind: "invalid", reason: DISCONNECTED_REASON };

    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    const checked = validateLaunchDraft(this.draft, node, this.files);
    if (!checked.ok) return { kind: "invalid", reason: checked.reason };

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

    const persisted = writeFirstSendRecoveryRecord(
      this.storage,
      buildRecoveryRecord(candidate, this.files),
    );
    if (!persisted) {
      this.storageAvailable = false;
      this.storageWarning = STORAGE_UNAVAILABLE_WARNING;
      if (!this.storageRiskAcknowledged) {
        return this.needsAction(STORAGE_UNAVAILABLE_WARNING, null, true);
      }
    } else {
      this.storageAvailable = true;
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
          if (!isNonEmptyString(receipt.sessionId)) {
            throw new ApiError(200, "invalid_response", "Invalid creation receipt");
          }
          this.attempt = {
            ...this.attempt!,
            sessionId: receipt.sessionId,
            createUncertain: false,
            issue: null,
          };
          this.tryPersistAttempt();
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
          if (
            receipt.sessionId !== activeSessionId ||
            !isNonEmptyString(receipt.deliveryAttemptId) ||
            !isDeliveryState(receipt.deliveryState)
          ) {
            throw new ApiError(200, "invalid_response", "Mismatched input receipt");
          }
          const outcome = this.applyAcceptedInputOutcome(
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
    for (const key of Object.keys(this.knownProjectsSeq)) {
      this.knownProjectsSeq[key] = (this.knownProjectsSeq[key] ?? 0) + 1;
    }
  }

  private hydrateFromStorage(): void {
    const read = readFirstSendRecoveryRecord(this.storage);
    if (read.kind === "empty") return;
    if (read.kind === "corrupted") {
      this.recoveryNotice = CORRUPTED_STORAGE_NOTICE;
      return;
    }
    const hydrated = hydrateFromRecoveryRecord(read.record);
    this.files = hydrated.files;
    this.attempt = hydrated.attempt;
    this.attemptNeedsRecovery = true;
    this.recoveryNotice = hydrated.notice;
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
    this.attempt = null;
    this.attemptNeedsRecovery = false;
    this.recoveryNotice = null;
    clearFirstSendRecoveryRecord(this.storage);
    if (clearDraft) {
      const nextNodeId =
        preservedNodeId !== undefined ? preservedNodeId : this.draft.nodeId;
      const base: FirstSendDraft = {
        ...createEmptyFirstSendDraft(),
        nodeId: nextNodeId,
      };
      const node = nextNodeId ? this.getNode(nextNodeId) : undefined;
      this.draft = node
        ? reconcileDraftWithCapabilities(base, node.capabilities)
        : base;
      this.files = [];
      return;
    }
    this.files = this.files.flatMap((item) =>
      item.status !== "removed" && item.file !== null
        ? [createPendingFile(this.generateId(), item.file)]
        : [],
    );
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

  private persistOrBlock(): boolean {
    if (!this.attempt) return false;
    if (writeFirstSendRecoveryRecord(this.storage, buildRecoveryRecord(this.attempt, this.files))) {
      this.storageAvailable = true;
      return true;
    }
    this.storageAvailable = false;
    this.storageWarning = STORAGE_UNAVAILABLE_WARNING;
    return this.storageRiskAcknowledged;
  }

  private tryPersistAttempt(): void {
    if (!this.attempt) return;
    if (!writeFirstSendRecoveryRecord(this.storage, buildRecoveryRecord(this.attempt, this.files))) {
      this.storageAvailable = false;
      this.storageWarning = STORAGE_UNAVAILABLE_WARNING;
    }
  }

  private async executeCreateStep(epoch: number): Promise<FirstSendActionResult | null> {
    const cur = this.attempt;
    if (!cur?.createRequest) return null;
    this.attempt = { ...cur, issue: null };
    if (!this.persistOrBlock()) {
      this.attempt = { ...this.attempt, issue: { code: "storage", message: STORAGE_UNAVAILABLE_WARNING } };
      return this.needsAction(STORAGE_UNAVAILABLE_WARNING, null, true);
    }
    try {
      const res = await this.api.createSession(cur.nodeId, cur.createCommandId, cur.createRequest);
      if (!this.isActive(epoch)) return { kind: "aborted" };
      if (res.commandId !== cur.createCommandId || !isNonEmptyString(res.session?.id)) {
        throw new ApiError(200, "invalid_response", "Mismatched createSession response");
      }
      this.attempt = {
        ...this.attempt!,
        sessionId: res.session.id,
        createUncertain: false,
        createConflict: null,
        issue: null,
      };
      this.tryPersistAttempt();
      return null;
    } catch (err) {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const classified = classifyFirstSendError(
        err,
        "create",
        cur.supportsRecovery,
        cur.createUncertain,
      );
      const nextCreateConflict: FirstSendKeyConflict | null =
        classified.conflictReason === "idempotency_key_conflict"
          ? "confirmed"
          : classified.isConflict
            ? cur.createConflict === "confirmed"
              ? "confirmed"
              : "opaque"
            : cur.createConflict;
      if (
        cur.createUncertain ||
        cur.createConflict !== null ||
        classified.isUncertain ||
        classified.isConflict
      ) {
        this.attempt = {
          ...this.attempt!,
          createUncertain: true,
          createConflict: nextCreateConflict,
          issue: classified.issue,
        };
        this.tryPersistAttempt();
      } else {
        this.attempt = null;
        this.attemptNeedsRecovery = false;
        clearFirstSendRecoveryRecord(this.storage);
        this.recoveryNotice = classified.issue.message;
      }
      return this.needsAction(classified.issue.message, null);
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
      if (!this.persistOrBlock()) {
        this.updateFile(item.attachmentId, {
          status: prevStatus,
          issue: { code: "storage", message: STORAGE_UNAVAILABLE_WARNING },
        });
        return this.needsAction(STORAGE_UNAVAILABLE_WARNING, sessionId, true);
      }
      try {
        const ref = usePut
          ? await this.api.putSessionUpload(cur.nodeId, sessionId, item.attachmentId, item.file)
          : await this.api.uploadSessionFile(cur.nodeId, sessionId, item.file);
        if (!this.isActive(epoch)) return { kind: "aborted" };
        if (!isNonEmptyString(ref?.id) || (usePut && ref.id !== item.attachmentId)) {
          throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
        }
        this.updateFile(item.attachmentId, {
          status: "accepted",
          ref,
          reattached: false,
          issue: null,
        });
        this.tryPersistAttempt();
      } catch (err) {
        if (!this.isActive(epoch)) return { kind: "aborted" };
        const classified = classifyFirstSendError(err, "upload", usePut);
        const nextStatus = resolveUploadFailureStatus(prevStatus, classified, usePut);
        this.updateFile(item.attachmentId, {
          status: nextStatus,
          ref: null,
          ...(nextStatus === "integrity_conflict" ? { reattached: false } : {}),
          issue: classified.issue,
        });
        this.tryPersistAttempt();
        return this.needsAction(classified.issue.message, sessionId);
      }
    }
    return null;
  }

  private async executeInputStep(
    epoch: number,
    reuseLostKey: boolean,
  ): Promise<FirstSendActionResult> {
    const cur = this.attempt;
    if (!cur?.sessionId) return { kind: "invalid", reason: "Сессия ещё не готова к отправке сообщения." };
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
            reuseLostKey && cur.input.kind === "uncertain" ? cur.input.commandId : this.generateId(),
            this.draft.text,
            this.acceptedAttachments,
          );
    if (!pending.request.text.trim() && (pending.request.attachments?.length ?? 0) === 0) {
      return { kind: "invalid", reason: "Введите сообщение или прикрепите файл перед отправкой." };
    }

    const prevInput = cur.input;
    this.attempt = {
      ...cur,
      input: { kind: "uncertain", commandId: pending.commandId, pending: reuseLostKey ? null : pending },
      issue: null,
    };
    if (!this.persistOrBlock()) {
      this.attempt = {
        ...this.attempt,
        input: prevInput,
        issue: { code: "storage", message: STORAGE_UNAVAILABLE_WARNING },
      };
      return this.needsAction(STORAGE_UNAVAILABLE_WARNING, sessionId, true);
    }

    try {
      const res = await this.api.submitInput(cur.nodeId, sessionId, pending.commandId, pending.request);
      if (!this.isActive(epoch)) return { kind: "aborted" };
      if (
        res.commandId !== pending.commandId ||
        res.mode !== "send" ||
        res.accepted !== true ||
        (res.deliveryState !== undefined && !isNonEmptyString(res.deliveryAttemptId))
      ) {
        throw new ApiError(200, "invalid_response", "Invalid submitInput response");
      }
      return this.applyAcceptedInputOutcome(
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
      const hadPriorUncertainty = prevInput.kind === "uncertain";
      const prevConflict = prevInput.kind === "uncertain" ? prevInput.conflict : undefined;
      const classified = classifyFirstSendError(
        err,
        "input",
        cur.supportsRecovery,
        hadPriorUncertainty,
      );
      const isReliableBusyRejection =
        !hadPriorUncertainty && classified.conflictReason === "session_busy";
      const keepUncertain =
        hadPriorUncertainty ||
        classified.isUncertain ||
        (classified.isConflict && !isReliableBusyRejection);
      const nextInputConflict: FirstSendKeyConflict | undefined =
        classified.conflictReason === "idempotency_key_conflict"
          ? "confirmed"
          : classified.isConflict && classified.conflictReason !== "session_busy"
            ? prevConflict === "confirmed"
              ? "confirmed"
              : "opaque"
            : prevConflict;
      const clearPending =
        reuseLostKey || nextInputConflict === "confirmed";
      this.attempt = {
        ...this.attempt!,
        input: keepUncertain
          ? {
              kind: "uncertain",
              commandId: pending.commandId,
              pending: clearPending ? null : pending,
              ...(nextInputConflict ? { conflict: nextInputConflict } : {}),
            }
          : { kind: "rejected" },
        issue: classified.issue,
      };
      this.tryPersistAttempt();
      return this.needsAction(classified.issue.message, sessionId);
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
        const ref = await this.api.getSessionUpload(nodeId, sessionId, item.attachmentId);
        if (!this.isActive(epoch)) return true;
        if (ref.id !== item.attachmentId || !isNonEmptyString(ref.name)) {
          throw new ApiError(200, "invalid_response", "Mismatched attachmentId");
        }
        this.updateFile(item.attachmentId, {
          status: "accepted",
          ref,
          reattached: false,
          issue: null,
        });
        this.tryPersistAttempt();
      } catch (err) {
        if (!this.isActive(epoch)) return true;
        const classified = classifyFirstSendError(err, "upload_reconcile", true);
        if (classified.isIntegrityConflict) {
          this.updateFile(item.attachmentId, {
            status: "integrity_conflict",
            ref: null,
            reattached: false,
            issue: classified.issue,
          });
          this.tryPersistAttempt();
        } else if (classified.isNotFound) {
          this.updateFile(item.attachmentId, {
            status: item.status === "missing_after_reload" ? "missing_after_reload" : "uncertain",
            ref: null,
            issue: classified.issue,
          });
          this.tryPersistAttempt();
        } else {
          this.updateFile(item.attachmentId, { issue: classified.issue });
        }
      }
    }
    return false;
  }

  private applyAcceptedInputOutcome(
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

      this.resetAttemptState(
        !preserveLocalDraft,
        preserveLocalDraft ? undefined : nodeId,
      );
      const shouldNavigate = !preserveLocalDraft && this.onHomeView;
      if (!shouldNavigate) {
        this.lastCompletedSession = {
          nodeId,
          sessionId,
          deliveryState,
          ...(preserveLocalDraft ? { preservedLocalDraft: true } : {}),
        };
      }
      return { kind: "completed", target: { nodeId, sessionId }, shouldNavigate, deliveryState };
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
      this.tryPersistAttempt();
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
