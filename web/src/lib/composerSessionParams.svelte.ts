import { ApiError } from "./api.js";
import type { SessionStore } from "../stores/session.svelte.js";
import type { ParamEditIssue } from "../components/feed/SessionSubmissionAlerts.svelte";

export interface SessionParamPatch {
  readonly modelId?: string;
  readonly thinkingLevel?: string;
  readonly permissionMode?: string;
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

  get modelIssue():
    | (ParamEditIssue & { readonly field: "modelId" | "thinkingLevel" })
    | null {
    const failed = this.failedEdit;
    if (!failed || failed.field === "permissionMode") return null;
    return { ...failed, field: failed.field };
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
    patch: SessionParamPatch,
  ): Promise<boolean> {
    if (!canWrite || this.saving) return false;
    const seq = ++this.requestSeq;
    const field: ParamEditIssue["field"] =
      patch.permissionMode !== undefined
        ? "permissionMode"
        : patch.thinkingLevel !== undefined
          ? "thinkingLevel"
          : "modelId";
    const attemptedValue =
      patch.permissionMode ?? patch.thinkingLevel ?? patch.modelId ?? "";
    this.saving = true;
    this.savedNote = null;
    try {
      const updated = await sessionStore.patchSession(patch);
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
      this.failedEdit = { field, attemptedValue, uncertain, message };
      return false;
    } finally {
      if (seq === this.requestSeq) {
        this.saving = false;
      }
    }
  }

  retryFailed(sessionStore: SessionStore, canWrite: boolean): void {
    const failed = this.failedEdit;
    if (!failed) return;
    if (failed.field === "permissionMode") {
      void this.patch(sessionStore, canWrite, { permissionMode: failed.attemptedValue });
    } else if (failed.field === "thinkingLevel") {
      void this.patch(sessionStore, canWrite, { thinkingLevel: failed.attemptedValue });
    } else {
      void this.patch(sessionStore, canWrite, { modelId: failed.attemptedValue });
    }
  }
}
