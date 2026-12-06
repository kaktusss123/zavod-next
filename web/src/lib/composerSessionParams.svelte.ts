import type { Capabilities } from "../gen/client.js";
import type { SessionStore } from "../stores/session.svelte.js";
import { ApiError } from "./api.js";
import { getAllowedThinkingLevels } from "./firstSendState.js";

export type ParamEditField = "modelId" | "thinkingLevel" | "permissionMode";

export interface ParamEditIssue {
  readonly field: ParamEditField;
  readonly attemptedValue: string;
  readonly uncertain: boolean;
  readonly message: string;
}

/**
 * Single validity check for active-session parameter PATCH actions and retries
 * against live node capabilities and the session's current model.
 */
export function getSessionParamUnavailableReason(
  field: ParamEditField,
  value: string,
  capabilities: Capabilities | undefined,
  currentModelId: string | null,
): string | null {
  if (!capabilities) {
    return "Возможности среды сейчас недоступны.";
  }
  if (field === "permissionMode") {
    if (!capabilities.permissionModes.includes(value)) {
      return capabilities.permissionModes.length === 0
        ? "Режимы доступа больше не предлагаются узлом."
        : `Режим доступа «${value}» больше не предлагается узлом.`;
    }
    return null;
  }
  if (field === "modelId") {
    if (!capabilities.models.some((m) => m.id === value)) {
      return capabilities.models.length === 0
        ? "Каталог моделей пуст."
        : `Модель «${value}» больше не предлагается узлом.`;
    }
    return null;
  }
  if (!capabilities.supportsThinking) {
    return "Глубина рассуждения больше не поддерживается этой средой.";
  }
  const model = currentModelId
    ? capabilities.models.find((m) => m.id === currentModelId)
    : undefined;
  if (!model) {
    return "Текущая модель недоступна в каталоге — выбрать глубину рассуждения нельзя.";
  }
  if (!getAllowedThinkingLevels(capabilities, model).includes(value)) {
    return `Глубина рассуждения «${value}» не поддерживается моделью «${model.displayName}».`;
  }
  return null;
}

export function getFailedEditRetryUnavailableReason(
  failed: ParamEditIssue | null,
  capabilities: Capabilities | undefined,
  currentModelId: string | null,
): string | null {
  return failed
    ? getSessionParamUnavailableReason(
        failed.field,
        failed.attemptedValue,
        capabilities,
        currentModelId,
      )
    : null;
}

/**
 * Stateful controller for patching session-level parameters (model, thinking
 * level, permission mode) from the composer while isolating stale responses
 * across session switches and preserving failed/uncertain edit alerts.
 */
export class SessionParamController {
  saving = $state(false);
  savedNote = $state<string | null>(null);
  failedEdit = $state<ParamEditIssue | null>(null);

  private requestSeq = 0;

  get accessIssue(): ParamEditIssue | null {
    return this.failedEdit?.field === "permissionMode" ? this.failedEdit : null;
  }

  get modelIssue(): ParamEditIssue | null {
    return this.failedEdit && this.failedEdit.field !== "permissionMode"
      ? this.failedEdit
      : null;
  }

  reset(): void {
    this.requestSeq += 1;
    this.saving = false;
    this.savedNote = null;
    this.failedEdit = null;
  }

  dismissFailedEdit(): void {
    this.failedEdit = null;
  }

  async patch(
    sessionStore: SessionStore,
    canWrite: boolean,
    field: ParamEditField,
    value: string,
    capabilities: Capabilities | undefined,
    currentModelId: string | null = sessionStore.session?.modelId ?? null,
  ): Promise<boolean> {
    if (!canWrite || this.saving) return false;
    if (
      getSessionParamUnavailableReason(field, value, capabilities, currentModelId) !== null
    ) {
      return false;
    }
    const seq = ++this.requestSeq;
    const patchBody: Partial<Record<ParamEditField, string>> = { [field]: value };
    this.saving = true;
    this.savedNote = null;
    try {
      const updated = await sessionStore.patchSession(patchBody);
      if (seq !== this.requestSeq) return false;
      if (updated) {
        this.failedEdit = null;
        this.savedNote = "Сохранено в настройках сессии.";
        return true;
      }
      return false;
    } catch (err) {
      if (seq !== this.requestSeq) return false;
      const uncertain =
        !(err instanceof ApiError) ||
        err.isUncertain ||
        err.isNodeOffline ||
        err.status === 0 ||
        err.status === 404 ||
        err.status === 408 ||
        err.status >= 500 ||
        err.code === "internal_error";
      const message = uncertain
        ? "Результат сохранения неизвестен — проверьте настройки сессии."
        : err instanceof ApiError && err.message.trim()
          ? err.message
          : "Узел отклонил изменение параметра.";
      this.failedEdit = { field, attemptedValue: value, uncertain, message };
      return false;
    } finally {
      if (seq === this.requestSeq) {
        this.saving = false;
      }
    }
  }

  retryFailed(
    sessionStore: SessionStore,
    canWrite: boolean,
    capabilities: Capabilities | undefined,
    currentModelId: string | null = sessionStore.session?.modelId ?? null,
  ): Promise<boolean> {
    const failed = this.failedEdit;
    if (!failed) return Promise.resolve(false);
    return this.patch(
      sessionStore,
      canWrite,
      failed.field,
      failed.attemptedValue,
      capabilities,
      currentModelId,
    );
  }
}
