import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  Schemas,
} from "../gen/client.js";
import type { ApiErrorCode } from "./api.js";
import {
  canCarryOverPermissionMode,
  getPermissionModeKind,
  hasPermissionModeMetadataConflict,
  pickDefaultPermissionMode,
  type PermissionModeKind,
} from "./permissionModes.js";
import { reduceCoveredProjectPaths } from "./projectPaths.js";

export type FirstSendKeyConflict = "opaque" | "confirmed";

export interface TextSelection {
  readonly start: number;
  readonly end: number;
}

export type ConflictReason =
  | "session_busy"
  | "idempotency_key_conflict"
  | "worktree_branch_busy";

export interface FirstSendIssue {
  readonly code: ApiErrorCode | "validation" | "policy";
  readonly message: string;
  readonly conflictReason?: ConflictReason;
}

export type FirstSendFileStatus =
  | "pending"
  | "needs_node_confirmation"
  | "uploading"
  | "accepted"
  | "failed"
  | "uncertain"
  | "integrity_conflict"
  | "removed";

export interface FirstSendFile {
  readonly attachmentId: string;
  readonly file: File | null;
  readonly ref: AttachmentRef | null;
  readonly status: FirstSendFileStatus;
  readonly issue: FirstSendIssue | null;
}

export interface FirstSendDraft {
  readonly text: string;
  readonly selection: TextSelection | null;
  readonly nodeId: string | null;
  readonly projectPaths: readonly string[];
  readonly worktreeBranch: string;
  readonly harness: string | null;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly permissionMode: string | null;
  readonly permissionModeKind: PermissionModeKind | null;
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
  readonly createCommandId: string;
  readonly createRequest: Readonly<Schemas["CreateSessionRequest"]>;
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
}

export interface FirstSendHandoff {
  readonly text: string;
  readonly attachments: readonly AttachmentRef[];
  readonly harness: string | null;
  readonly projectPaths: readonly string[];
  readonly uploadedCount: number;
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
    }
  | { readonly kind: "busy" }
  | { readonly kind: "aborted" }
  | { readonly kind: "invalid"; readonly reason: string };

export type FirstSendErrorContext =
  | "create"
  | "upload"
  | "upload_reconcile"
  | "input"
  | "known_projects";

export interface ClassifiedFirstSendError {
  readonly issue: FirstSendIssue;
  readonly isUncertain: boolean;
  readonly isConflict: boolean;
  readonly conflictReason: ConflictReason | null;
  readonly isNotFound: boolean;
  readonly isIntegrityConflict: boolean;
}

export function requiresExplicitRemoval(item: FirstSendFile): boolean {
  return item.status === "integrity_conflict" || item.status === "uncertain";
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
    worktreeBranch: "",
    harness: null,
    modelId: null,
    thinkingLevel: null,
    permissionMode: null,
    permissionModeKind: null,
    title: "",
  };
}

export function createPendingFile(
  attachmentId: string,
  file: File,
): FirstSendFile {
  return { attachmentId, file, ref: null, status: "pending", issue: null };
}

const MAX_AUTO_TITLE_CHARS = 64;

/**
 * Derives a readable one-line initial session title from the first user prompt
 * (or first attached filename when the prompt has no text).
 */
export function deriveInitialSessionTitle(
  text: string,
  attachmentNames: readonly string[] = [],
): string {
  const firstLine = text
    .split(/\r?\n/)
    .map((line) => line.replace(/^\s*(?:#{1,6}\s+|[-*•]\s+|\d+[.)]\s+|>\s+)+/, "").trim())
    .find((line) => line.length > 0);
  const normalized = (firstLine ?? "").replace(/\s+/g, " ").trim();
  const base =
    normalized ||
    attachmentNames.map((n) => n.trim()).find((n) => n.length > 0) ||
    "";
  if (!base) return "";
  if (base.length <= MAX_AUTO_TITLE_CHARS) return base;
  const slice = base.slice(0, MAX_AUTO_TITLE_CHARS - 1);
  const lastSpace = slice.lastIndexOf(" ");
  const cut = lastSpace >= Math.floor(MAX_AUTO_TITLE_CHARS * 0.55) ? slice.slice(0, lastSpace) : slice;
  return `${cut.trimEnd()}…`;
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

function pickDefaultModel(
  cap: Capabilities,
): Capabilities["models"][number] | null {
  if (cap.defaultModelId) {
    const nativeDefault = cap.models.find(
      (entry) => entry.id === cap.defaultModelId,
    );
    if (nativeDefault) return nativeDefault;
  }
  return cap.models[0] ?? null;
}

export function resolveThinkingLevelForModel(
  cap: Capabilities | null | undefined,
  model: Capabilities["models"][number] | null | undefined,
  currentLevel: string | null,
): string | null {
  const levels = getAllowedThinkingLevels(cap, model);
  if (currentLevel && levels.includes(currentLevel)) return currentLevel;
  if (cap?.defaultThinkingLevel && levels.includes(cap.defaultThinkingLevel)) {
    return cap.defaultThinkingLevel;
  }
  return levels[0] ?? null;
}

function pickPreferredOrDefaultPermissionMode(
  cap: Capabilities,
  preferredPermissionModes?: Readonly<Record<string, string>>,
): { readonly mode: string; readonly kind: PermissionModeKind } | null {
  const preferred = preferredPermissionModes?.[cap.harness]?.trim();
  if (preferred && cap.permissionModes.includes(preferred)) {
    const kind = getPermissionModeKind(cap.permissionModeKinds, preferred);
    if (kind !== null) {
      return { mode: preferred, kind };
    }
  }
  const nativeDefault = cap.defaultPermissionMode;
  if (nativeDefault && cap.permissionModes.includes(nativeDefault)) {
    const kind = getPermissionModeKind(cap.permissionModeKinds, nativeDefault);
    if (kind !== null) {
      return { mode: nativeDefault, kind };
    }
  }
  return pickDefaultPermissionMode(cap);
}

/**
 * Reconciles launch parameters against advertised node capabilities using
 * metadata only (no harness-name branching) and never defaults to elevated or
 * unknown access unless explicitly saved as a per-harness preference.
 */
export function reconcileDraftWithCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
  preferredPermissionModes?: Readonly<Record<string, string>>,
): FirstSendDraft {
  if (capabilities.length === 0) {
    return {
      ...draft,
      harness: null,
      modelId: null,
      thinkingLevel: null,
      permissionMode: null,
      permissionModeKind: null,
    };
  }
  const cap =
    capabilities.find((entry) => entry.harness === draft.harness) ?? capabilities[0];
  const model =
    cap.models.find((entry) => entry.id === draft.modelId) ??
    pickDefaultModel(cap);
  const thinkingLevel = resolveThinkingLevelForModel(cap, model, draft.thinkingLevel);
  let permissionMode: string | null;
  let permissionModeKind: PermissionModeKind | null;
  if (canCarryOverPermissionMode(draft.permissionMode, draft.permissionModeKind, cap)) {
    permissionMode = draft.permissionMode;
    permissionModeKind = draft.permissionModeKind;
  } else {
    const picked = pickPreferredOrDefaultPermissionMode(cap, preferredPermissionModes);
    permissionMode = picked?.mode ?? null;
    permissionModeKind = picked?.kind ?? null;
  }
  return {
    ...draft,
    harness: cap.harness,
    modelId: model?.id ?? null,
    thinkingLevel,
    permissionMode,
    permissionModeKind,
  };
}

/**
 * Populates only unset (null) launch parameters from node capabilities.
 * Never silently replaces a user's existing selection if it disappears or its
 * metadata changes, and never auto-selects elevated or unknown permission modes
 * unless explicitly saved as a per-harness preference.
 */
export function populateMissingDraftCapabilities(
  draft: FirstSendDraft,
  capabilities: readonly Capabilities[],
  preferredPermissionModes?: Readonly<Record<string, string>>,
): FirstSendDraft {
  if (capabilities.length === 0) return draft;
  const harness = draft.harness ?? capabilities[0].harness;
  const cap = capabilities.find((entry) => entry.harness === harness);
  if (!cap) return draft;

  const modelId =
    draft.modelId === null && cap.models.length > 0
      ? (pickDefaultModel(cap)?.id ?? null)
      : draft.modelId;
  const selectedModel =
    modelId !== null ? (cap.models.find((entry) => entry.id === modelId) ?? null) : null;
  const thinkingLevel =
    draft.thinkingLevel === null
      ? resolveThinkingLevelForModel(cap, selectedModel, null)
      : draft.thinkingLevel;
  const defaultPermission =
    draft.permissionMode === null
      ? pickPreferredOrDefaultPermissionMode(cap, preferredPermissionModes)
      : null;
  const permissionMode =
    draft.permissionMode === null
      ? (defaultPermission?.mode ?? null)
      : draft.permissionMode;
  const permissionModeKind =
    draft.permissionMode === null
      ? (defaultPermission?.kind ?? null)
      : draft.permissionModeKind;

  if (
    harness === draft.harness &&
    modelId === draft.modelId &&
    thinkingLevel === draft.thinkingLevel &&
    permissionMode === draft.permissionMode &&
    permissionModeKind === draft.permissionModeKind
  ) {
    return draft;
  }
  return {
    ...draft,
    harness,
    modelId,
    thinkingLevel,
    permissionMode,
    permissionModeKind,
  };
}

function findPermissionModeConflict(
  draft: FirstSendDraft,
  cap: Capabilities,
): string | null {
  if (draft.permissionMode === null) return null;
  if (!cap.permissionModes.includes(draft.permissionMode)) {
    return cap.permissionModes.length === 0
      ? `Режим доступа «${draft.permissionMode}» больше не предлагается узлом. Снимите выбор в меню доступа.`
      : `Режим доступа «${draft.permissionMode}» больше недоступен. Выберите доступный вариант в меню доступа.`;
  }
  if (
    hasPermissionModeMetadataConflict(
      draft.permissionMode,
      draft.permissionModeKind,
      cap,
    )
  ) {
    return `Сведения о режиме доступа «${draft.permissionMode}» изменились. Подтвердите выбор в меню доступа.`;
  }
  return null;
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

  const permissionConflict = findPermissionModeConflict(draft, cap);
  if (permissionConflict) conflicts.push(permissionConflict);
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
  const permissionConflict = findPermissionModeConflict(draft, cap);
  if (permissionConflict) return { ok: false, reason: permissionConflict };
  if (draft.permissionMode === null && cap.permissionModes.length > 0) {
    return { ok: false, reason: "Выберите режим доступа перед отправкой." };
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

  const trimmedTitle =
    draft.title.trim() ||
    deriveInitialSessionTitle(
      draft.text,
      activeFiles.map((f) => f.ref?.name ?? f.file?.name ?? ""),
    );
  const projectPaths = reduceCoveredProjectPaths(draft.projectPaths).effective;
  const trimmedWorktreeBranch =
    projectPaths.length > 0 ? draft.worktreeBranch.trim() : "";
  const req: Schemas["CreateSessionRequest"] = {
    harness: cap.harness,
    ...(trimmedTitle ? { title: trimmedTitle } : {}),
    ...(selectedModel ? { modelId: selectedModel.id } : {}),
    ...(draft.thinkingLevel ? { thinkingLevel: draft.thinkingLevel } : {}),
    ...(draft.permissionMode ? { permissionMode: draft.permissionMode } : {}),
    ...(projectPaths.length > 0
      ? { projectPaths: Object.freeze(projectPaths) as string[] }
      : {}),
    ...(trimmedWorktreeBranch ? { worktreeBranch: trimmedWorktreeBranch } : {}),
  };
  return { ok: true, request: Object.freeze(req) };
}
