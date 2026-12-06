import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  Schemas,
} from "../gen/client.js";
import type { ApiErrorCode } from "./api.js";
import type { FirstSendKeyConflict } from "./firstSendRecoveryStorage.js";

export type { FirstSendKeyConflict };

export interface TextSelection {
  readonly start: number;
  readonly end: number;
}

export type ConflictReason = "session_busy" | "idempotency_key_conflict";

export interface FirstSendIssue {
  readonly code: ApiErrorCode | "validation" | "storage" | "policy";
  readonly message: string;
  readonly notFoundOnReconcile?: boolean;
  readonly conflictReason?: ConflictReason;
}

export type FirstSendFileStatus =
  | "pending"
  | "needs_node_confirmation"
  | "uploading"
  | "accepted"
  | "failed"
  | "uncertain"
  | "legacy_uncertain"
  | "integrity_conflict"
  | "missing_after_reload"
  | "removed";

export interface FirstSendFile {
  readonly attachmentId: string;
  readonly file: File | null;
  readonly ref: AttachmentRef | null;
  readonly status: FirstSendFileStatus;
  readonly issue: FirstSendIssue | null;
  /**
   * True when `file` was re-selected by the user after reload for an uncertain
   * upload. GET metadata cannot prove the re-selected bytes match the node copy;
   * only PUT under the same attachmentId proves parity or surfaces a conflict.
   */
  readonly reattached?: boolean;
}

export interface FirstSendDraft {
  readonly text: string;
  readonly selection: TextSelection | null;
  readonly nodeId: string | null;
  readonly projectPaths: readonly string[];
  readonly harness: string | null;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly permissionMode: string | null;
  readonly title: string;
}

export interface FrozenPendingInput {
  readonly commandId: string;
  readonly request: Readonly<Schemas["SubmitInputRequest"]>;
}

export type FirstSendInputState =
  | { readonly kind: "idle" }
  | {
      readonly kind: "uncertain";
      readonly commandId: string;
      readonly pending: FrozenPendingInput | null;
      readonly conflict?: FirstSendKeyConflict;
    }
  | {
      readonly kind: "accepted";
      readonly commandId: string;
      readonly deliveryAttemptId: string | null;
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
      readonly sentText: string | null;
    }
  | { readonly kind: "rejected" };

export interface FirstSendAttempt {
  readonly nodeId: string;
  readonly supportsRecovery: boolean;
  readonly createCommandId: string;
  readonly createRequest: Readonly<Schemas["CreateSessionRequest"]> | null;
  readonly fromStorage: boolean;
  readonly sessionId: string | null;
  readonly createUncertain: boolean;
  readonly createConflict: FirstSendKeyConflict | null;
  readonly input: FirstSendInputState;
  readonly issue: FirstSendIssue | null;
}

export interface CompletedSessionNotice {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly deliveryState: Schemas["DeliveryState"] | null;
  readonly preservedLocalDraft?: boolean;
}

export type FirstSendActionResult =
  | {
      readonly kind: "completed";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly shouldNavigate: boolean;
      readonly deliveryState: Schemas["DeliveryState"] | null;
    }
  | {
      readonly kind: "accepted_not_delivered";
      readonly target: { readonly nodeId: string; readonly sessionId: string };
      readonly deliveryState: Exclude<Schemas["DeliveryState"], "delivered"> | null;
      readonly deliveryAttemptId: string | null;
    }
  | {
      readonly kind: "needs_action";
      readonly reason: string;
      readonly sessionId: string | null;
      readonly storageBlocked?: boolean;
    }
  | { readonly kind: "busy" }
  | { readonly kind: "aborted" }
  | { readonly kind: "invalid"; readonly reason: string };

export type FirstSendErrorContext =
  | "create"
  | "upload"
  | "upload_reconcile"
  | "input"
  | "reconcile"
  | "known_projects";

export interface ClassifiedFirstSendError {
  readonly issue: FirstSendIssue;
  readonly isUncertain: boolean;
  readonly isConflict: boolean;
  readonly conflictReason: ConflictReason | null;
  readonly isNotFound: boolean;
  readonly isIntegrityConflict: boolean;
}

const ELEVATED_PERMISSION_RE =
  /^(?:never)$|full|danger|bypass|unrestricted|yolo|allow[-_]?all|auto[-_]?approve/i;

export function isElevatedPermissionMode(mode: string): boolean {
  return ELEVATED_PERMISSION_RE.test(mode.trim());
}

export function requiresExplicitRemoval(item: FirstSendFile): boolean {
  return (
    item.status === "integrity_conflict" ||
    item.status === "legacy_uncertain" ||
    item.status === "uncertain"
  );
}

export function hasUnverifiedActiveFiles(
  files: readonly FirstSendFile[],
): boolean {
  return files.some(
    (f) => f.status !== "removed" && (f.status !== "accepted" || f.ref === null),
  );
}

export function createEmptyFirstSendDraft(): FirstSendDraft {
  return {
    text: "",
    selection: null,
    nodeId: null,
    projectPaths: [],
    harness: null,
    modelId: null,
    thinkingLevel: null,
    permissionMode: null,
    title: "",
  };
}

export function createPendingFile(
  attachmentId: string,
  file: File,
): FirstSendFile {
  return { attachmentId, file, ref: null, status: "pending", issue: null };
}

export function deduplicatePaths(paths: readonly string[]): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const raw of paths) {
    if (!raw || seen.has(raw)) continue;
    seen.add(raw);
    result.push(raw);
  }
  return result;
}

export function freezePendingInput(
  commandId: string,
  text: string,
  attachments: readonly AttachmentRef[],
): FrozenPendingInput {
  const frozenAttachments = Object.freeze(
    attachments.map((att) => Object.freeze({ ...att })),
  );
  const request: Schemas["SubmitInputRequest"] = Object.freeze({
    mode: "send",
    text,
    ...(frozenAttachments.length > 0
      ? { attachments: frozenAttachments as AttachmentRef[] }
      : {}),
  });
  return Object.freeze({ commandId, request });
}

export function getAllowedThinkingLevels(
  cap: Capabilities | null | undefined,
  modelOrId: Capabilities["models"][number] | string | null | undefined,
): readonly string[] {
  if (!cap?.supportsThinking || !modelOrId) return [];
  const model =
    typeof modelOrId === "string"
      ? cap.models.find((entry) => entry.id === modelOrId)
      : modelOrId;
  return model?.thinkingLevels ?? [];
}

export function resolveThinkingLevelForModel(
  cap: Capabilities | null | undefined,
  model: Capabilities["models"][number] | null | undefined,
  currentLevel: string | null,
): string | null {
  const levels = getAllowedThinkingLevels(cap, model);
  return currentLevel && levels.includes(currentLevel) ? currentLevel : (levels[0] ?? null);
}

/**
 * Reconciles launch parameters against advertised node capabilities using
 * metadata only (no harness-name branching) and never defaults to elevated access.
 */
export function reconcileDraftWithCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): FirstSendDraft {
  if (capabilities.length === 0) {
    return {
      ...draft,
      harness: null,
      modelId: null,
      thinkingLevel: null,
      permissionMode: null,
    };
  }
  const cap =
    capabilities.find((entry) => entry.harness === draft.harness) ?? capabilities[0];
  const model =
    cap.models.find((entry) => entry.id === draft.modelId) ?? cap.models[0] ?? null;
  const thinkingLevel = resolveThinkingLevelForModel(cap, model, draft.thinkingLevel);
  const permissionMode =
    draft.permissionMode && cap.permissionModes.includes(draft.permissionMode)
      ? draft.permissionMode
      : (cap.permissionModes.find((mode) => !isElevatedPermissionMode(mode)) ?? null);
  return {
    ...draft,
    harness: cap.harness,
    modelId: model?.id ?? null,
    thinkingLevel,
    permissionMode,
  };
}

/**
 * Populates only unset (null) launch parameters from node capabilities.
 * Never silently replaces a user's existing selection if it disappears from
 * capabilities, and never auto-selects an elevated permission mode.
 */
export function populateMissingDraftCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): FirstSendDraft {
  if (capabilities.length === 0) return draft;
  const harness = draft.harness ?? capabilities[0].harness;
  const cap = capabilities.find((entry) => entry.harness === harness);
  if (!cap) return draft;

  const modelId =
    draft.modelId === null && cap.models.length > 0
      ? cap.models[0].id
      : draft.modelId;
  const selectedModel =
    modelId !== null ? (cap.models.find((entry) => entry.id === modelId) ?? null) : null;
  const levels = getAllowedThinkingLevels(cap, selectedModel);
  const thinkingLevel =
    draft.thinkingLevel === null && levels.length > 0 ? levels[0] : draft.thinkingLevel;
  const permissionMode =
    draft.permissionMode === null
      ? (cap.permissionModes.find((mode) => !isElevatedPermissionMode(mode)) ?? null)
      : draft.permissionMode;

  if (
    harness === draft.harness &&
    modelId === draft.modelId &&
    thinkingLevel === draft.thinkingLevel &&
    permissionMode === draft.permissionMode
  ) {
    return draft;
  }
  return { ...draft, harness, modelId, thinkingLevel, permissionMode };
}

/**
 * Lists human-readable Russian conflict explanations when previously chosen
 * draft parameters are no longer present in the target node's capabilities.
 */
export function findDraftCapabilityConflicts(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
): string[] {
  const conflicts: string[] = [];
  if (!draft.harness) return conflicts;

  const cap = capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    conflicts.push(
      capabilities.length === 0
        ? `Среда «${draft.harness}» недоступна: на этой машине нет доступных сред. Дождитесь обновления каталога или выберите другую машину.`
        : `Среда «${draft.harness}» больше недоступна на этой машине. Выберите доступную среду.`,
    );
    return conflicts;
  }

  if (draft.modelId !== null) {
    const model = cap.models.find((entry) => entry.id === draft.modelId);
    if (!model) {
      conflicts.push(
        cap.models.length === 0
          ? `Модель «${draft.modelId}» больше не предлагается узлом. Сбросьте выбор в меню модели.`
          : `Модель «${draft.modelId}» больше недоступна на этой машине. Выберите доступную модель.`,
      );
    } else if (
      draft.thinkingLevel !== null &&
      !getAllowedThinkingLevels(cap, model).includes(draft.thinkingLevel)
    ) {
      conflicts.push(
        `Глубина «${draft.thinkingLevel}» больше не поддерживается моделью «${model.displayName}».`,
      );
    }
  } else if (draft.thinkingLevel !== null) {
    conflicts.push(
      `Глубина «${draft.thinkingLevel}» недоступна без выбранной модели.`,
    );
  }

  if (
    draft.permissionMode !== null &&
    !cap.permissionModes.includes(draft.permissionMode)
  ) {
    const hasNonElevated = cap.permissionModes.some(
      (mode) => !isElevatedPermissionMode(mode),
    );
    conflicts.push(
      cap.permissionModes.length === 0
        ? `Режим доступа «${draft.permissionMode}» больше не предлагается узлом. Снимите выбор в меню доступа.`
        : !hasNonElevated
          ? `Режим доступа «${draft.permissionMode}» больше недоступен. Выберите доступный вариант или снимите выбор в меню доступа.`
          : `Режим доступа «${draft.permissionMode}» больше недоступен. Выберите другой вариант в меню доступа.`,
    );
  }
  return conflicts;
}

/**
 * Validates draft launch parameters against the live target node right before
 * starting a new first-send attempt. Never invents unsupported parameters.
 */
export function validateLaunchDraft(
  draft: FirstSendDraft,
  node: NodeInfo | undefined,
  files: readonly FirstSendFile[],
):
  | { readonly ok: true; readonly request: Readonly<Schemas["CreateSessionRequest"]> }
  | { readonly ok: false; readonly reason: string } {
  if (!draft.nodeId) return { ok: false, reason: "Выберите машину перед отправкой." };
  if (!node) return { ok: false, reason: "Выбранная машина недоступна." };
  if (node.state !== "online") {
    return { ok: false, reason: "Выбранная машина не в сети. Текст остался в этой вкладке." };
  }
  if (!draft.harness) return { ok: false, reason: "Выберите среду запуска перед отправкой." };
  const cap = node.capabilities.find((entry) => entry.harness === draft.harness);
  if (!cap) {
    return { ok: false, reason: "Выбранная среда запуска больше недоступна на этой машине." };
  }

  let selectedModel: Capabilities["models"][number] | null = null;
  if (draft.modelId !== null) {
    selectedModel = cap.models.find((m) => m.id === draft.modelId) ?? null;
    if (!selectedModel) {
      return { ok: false, reason: "Выбранная модель больше недоступна на этой машине." };
    }
  } else if (cap.models.length > 0) {
    return { ok: false, reason: "Выберите модель перед отправкой." };
  }

  if (
    draft.thinkingLevel !== null &&
    !getAllowedThinkingLevels(cap, selectedModel).includes(draft.thinkingLevel)
  ) {
    return { ok: false, reason: "Выбранный уровень рассуждения не поддерживается этой моделью." };
  }
  if (
    draft.permissionMode !== null &&
    !cap.permissionModes.includes(draft.permissionMode)
  ) {
    return { ok: false, reason: "Выбранный режим доступа больше недоступен на этой машине." };
  }

  const activeFiles = files.filter((f) => f.status !== "removed");
  if (activeFiles.some((f) => f.status === "needs_node_confirmation")) {
    return {
      ok: false,
      reason: "Подтвердите отправку выбранных файлов для новой машины или выберите их заново.",
    };
  }
  if (!draft.text.trim() && activeFiles.length === 0) {
    return { ok: false, reason: "Введите сообщение или прикрепите файл перед отправкой." };
  }

  const trimmedTitle = draft.title.trim();
  const projectPaths = deduplicatePaths(draft.projectPaths);
  const req: Schemas["CreateSessionRequest"] = {
    harness: cap.harness,
    ...(trimmedTitle ? { title: trimmedTitle } : {}),
    ...(selectedModel ? { modelId: selectedModel.id } : {}),
    ...(draft.thinkingLevel ? { thinkingLevel: draft.thinkingLevel } : {}),
    ...(draft.permissionMode ? { permissionMode: draft.permissionMode } : {}),
    ...(projectPaths.length > 0
      ? { projectPaths: Object.freeze(projectPaths) as string[] }
      : {}),
  };
  return { ok: true, request: Object.freeze(req) };
}
