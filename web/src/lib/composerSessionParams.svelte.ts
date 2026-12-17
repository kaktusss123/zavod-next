import type { Capabilities, Session } from "../gen/client.js";
import type { SessionStore } from "../stores/session.svelte.js";
import { ApiError } from "./api.js";
import {
  formatServiceTierLabel,
  getAllowedServiceTierIds,
  getAllowedThinkingLevels,
  resolveServiceTierForModel,
  resolveThinkingLevelForModel,
} from "./firstSendState.js";
import { sessionAddressKey } from "./sessionList.js";
import type { SessionRoute } from "./sessionRoute.js";

export type ParamEditField = "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode";

export const PARAM_EDIT_FIELDS: readonly ParamEditField[] = [
  "permissionMode",
  "modelId",
  "thinkingLevel",
  "serviceTier",
];

export type SessionParamTarget = Readonly<SessionRoute>;
export type SessionParamValues = Pick<
  Session,
  "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode"
>;

export interface ParamPatchContext {
  readonly canWrite: boolean;
  readonly capabilities: Capabilities | undefined;
  readonly currentModelId: string | null;
  readonly currentThinkingLevel?: string | null;
  readonly currentServiceTier?: string | null;
}

export interface ParamEditIssue {
  readonly field: ParamEditField;
  readonly attemptedValue: string;
  readonly uncertain: boolean;
  readonly message: string;
}

export interface PendingParamEdit {
  readonly id: symbol;
  readonly value: string;
}

export interface SavedParamConfirmation {
  readonly value: string;
  readonly nodeEpoch: string | null;
  readonly observed: boolean;
}

export interface ParamFieldState {
  readonly pending: PendingParamEdit | null;
  readonly saved: SavedParamConfirmation | null;
  readonly issue: ParamEditIssue | null;
}

export type SessionParamEntry = Readonly<Record<ParamEditField, ParamFieldState>>;

export const EMPTY_PARAM_FIELD_STATE: ParamFieldState = Object.freeze({
  pending: null,
  saved: null,
  issue: null,
});

export const EMPTY_SESSION_PARAM_ENTRY: SessionParamEntry = Object.freeze({
  permissionMode: EMPTY_PARAM_FIELD_STATE,
  modelId: EMPTY_PARAM_FIELD_STATE,
  thinkingLevel: EMPTY_PARAM_FIELD_STATE,
  serviceTier: EMPTY_PARAM_FIELD_STATE,
});

function isFieldEmpty(state: ParamFieldState): boolean {
  return state.pending === null && state.saved === null && state.issue === null;
}

function isEntryEmpty(entry: SessionParamEntry): boolean {
  return PARAM_EDIT_FIELDS.every((field) => isFieldEmpty(entry[field]));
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
  if (field === "serviceTier") {
    if (value === "") return null;
    const model = currentModelId
      ? capabilities.models.find((m) => m.id === currentModelId)
      : undefined;
    if (!model) {
      return "Текущая модель недоступна в каталоге — выбрать скорость нельзя.";
    }
    const allowed = getAllowedServiceTierIds(capabilities, model);
    if (allowed.length === 0) {
      return `Выбор скорости не поддерживается моделью «${model.displayName}».`;
    }
    if (!allowed.includes(value)) {
      return `Скорость «${formatServiceTierLabel(value, model, capabilities)}» не поддерживается моделью «${model.displayName}».`;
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
 * Stateful controller for patching active-session parameters (model, thinking
 * level, permission mode) addressed strictly by (nodeId, sessionId, field).
 * Uses in-flight pending-edit identity instead of unbounded generation/seq maps
 * and never mutates authoritative session state directly.
 */
export class SessionParamController {
  entries = $state.raw<Record<string, SessionParamEntry>>({});

  getEntry(target: SessionParamTarget | null): SessionParamEntry {
    if (!target) return EMPTY_SESSION_PARAM_ENTRY;
    return (
      this.entries[sessionAddressKey(target.nodeId, target.sessionId)] ??
      EMPTY_SESSION_PARAM_ENTRY
    );
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    let changed = false;
    const next = { ...this.entries };
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      if (key in next) {
        delete next[key];
        changed = true;
      }
    }
    if (changed) {
      this.entries = next;
    }
  }

  clearSavedConfirmations(target: SessionParamTarget): void {
    const key = sessionAddressKey(target.nodeId, target.sessionId);
    const entry = this.entries[key];
    if (!entry) return;
    let changed = false;
    const nextEntry: Record<ParamEditField, ParamFieldState> = { ...entry };
    for (const field of PARAM_EDIT_FIELDS) {
      const state = entry[field];
      if (state.pending === null && state.saved !== null) {
        nextEntry[field] = { ...state, saved: null };
        changed = true;
      }
    }
    if (changed) {
      this.commitEntry(key, nextEntry);
    }
  }

  dismissFailedEdit(target: SessionParamTarget, field: ParamEditField): void {
    const key = sessionAddressKey(target.nodeId, target.sessionId);
    if (this.entries[key]?.[field].issue === null || !this.entries[key]) return;
    this.setField(key, field, { issue: null });
  }

  /**
   * Reconciles per-field issues and PATCH confirmations against an authoritative
   * ordered WS session update or snapshot without touching in-flight edits or
   * comparing sequence numbers across epochs or unrelated events.
   */
  reconcileWithSession(
    target: SessionParamTarget,
    session: SessionParamValues,
    nodeEpoch: string | null = null,
    opts?: { readonly fromSnapshot?: boolean },
  ): void {
    const key = sessionAddressKey(target.nodeId, target.sessionId);
    const entry = this.entries[key];
    if (!entry) return;

    const fromSnapshot = opts?.fromSnapshot ?? false;
    let changed = false;
    const nextEntry: Record<ParamEditField, ParamFieldState> = { ...entry };

    for (const field of PARAM_EDIT_FIELDS) {
      const state = entry[field];
      if (state.pending !== null) continue;
      const authoritativeValue = session[field] ?? null;
      const matchesAttempt = (expected: string) =>
        authoritativeValue === expected || (expected === "" && authoritativeValue === null);
      let nextState = state;

      if (state.issue !== null && matchesAttempt(state.issue.attemptedValue)) {
        nextState = { ...nextState, issue: null };
      }

      const saved = nextState.saved;
      if (saved !== null) {
        if (matchesAttempt(saved.value)) {
          if (!saved.observed || saved.nodeEpoch !== nodeEpoch) {
            nextState = {
              ...nextState,
              saved: { value: saved.value, nodeEpoch, observed: true },
            };
          }
        } else if (
          saved.observed ||
          fromSnapshot ||
          (saved.nodeEpoch !== null && nodeEpoch !== null && saved.nodeEpoch !== nodeEpoch)
        ) {
          nextState = { ...nextState, saved: null };
        }
      }

      if (nextState !== state) {
        nextEntry[field] = nextState;
        changed = true;
      }
    }

    if (changed) {
      this.commitEntry(key, nextEntry);
    }
  }

  async patch(
    sessionStore: SessionStore,
    target: SessionParamTarget,
    field: ParamEditField,
    value: string,
    ctx: ParamPatchContext,
  ): Promise<boolean> {
    if (!ctx.canWrite || this.getEntry(target)[field].pending !== null) {
      return false;
    }
    const key = sessionAddressKey(target.nodeId, target.sessionId);
    if (
      getSessionParamUnavailableReason(field, value, ctx.capabilities, ctx.currentModelId) !==
      null
    ) {
      return false;
    }

    const pending: PendingParamEdit = { id: Symbol(), value };
    this.setField(key, field, { pending, saved: null });

    const isCurrent = () => this.entries[key]?.[field].pending?.id === pending.id;

    try {
      const patchBody: Partial<Record<ParamEditField, string>> = {
        [field]: value,
      };
      if (field === "modelId" && ctx.capabilities) {
        const targetModel = ctx.capabilities.models.find((m) => m.id === value);
        if (targetModel) {
          if (ctx.currentThinkingLevel !== undefined) {
            const currentThinking = ctx.currentThinkingLevel || null;
            const nextThinking = resolveThinkingLevelForModel(
              ctx.capabilities,
              targetModel,
              currentThinking,
            );
            if (nextThinking !== currentThinking) {
              patchBody.thinkingLevel = nextThinking ?? "";
            }
          }
          if (ctx.currentServiceTier !== undefined) {
            const currentTier = ctx.currentServiceTier || null;
            const nextTier = resolveServiceTierForModel(
              ctx.capabilities,
              targetModel,
              currentTier,
            );
            if (nextTier !== currentTier) {
              patchBody.serviceTier = nextTier ?? "";
            }
          }
        }
      }
      const updated = await sessionStore.patchSessionFor(
        target.nodeId,
        target.sessionId,
        patchBody,
      );
      if (!isCurrent()) return false;
      if (!updated) {
        this.setField(key, field, { pending: null });
        return false;
      }
      const activeSession =
        sessionStore.activeNodeId === target.nodeId &&
        sessionStore.activeSessionId === target.sessionId
          ? sessionStore.session
          : null;
      const nodeEpoch =
        sessionStore.getCursor(target.nodeId, target.sessionId)?.nodeEpoch ?? null;
      const authoritativeValue = activeSession ? (activeSession[field] ?? null) : null;
      const observed =
        activeSession !== null &&
        (authoritativeValue === value || (value === "" && authoritativeValue === null));
      this.setField(key, field, {
        pending: null,
        issue: null,
        saved: value === "" ? null : { value, nodeEpoch, observed },
      });
      return true;
    } catch (err) {
      if (!isCurrent()) return false;
      const uncertain =
        !(err instanceof ApiError) ||
        (err.code !== "node_catalog_pending" &&
          err.code !== "node_intake_unsupported" &&
          (err.isUncertain ||
            err.isNodeOffline ||
            err.status === 0 ||
            err.status === 404 ||
            err.status === 408 ||
            err.status === 429 ||
            err.status >= 500 ||
            err.code === "internal_error"));
      const message = uncertain
        ? "Результат сохранения неизвестен — проверьте настройки сессии."
        : err instanceof ApiError && err.message.trim()
          ? err.message
          : "Узел отклонил изменение параметра.";
      const activeSession =
        sessionStore.activeNodeId === target.nodeId &&
        sessionStore.activeSessionId === target.sessionId
          ? sessionStore.session
          : null;
      const authoritativeValue = activeSession ? (activeSession[field] ?? null) : null;
      const alreadyConfirmed =
        activeSession !== null &&
        (authoritativeValue === value || (value === "" && authoritativeValue === null));
      this.setField(key, field, {
        pending: null,
        issue: alreadyConfirmed
          ? null
          : { field, attemptedValue: value, uncertain, message },
      });
      return false;
    } finally {
      if (isCurrent()) {
        this.setField(key, field, { pending: null });
      }
    }
  }

  retryFailed(
    sessionStore: SessionStore,
    target: SessionParamTarget,
    field: ParamEditField,
    ctx: ParamPatchContext,
  ): Promise<boolean> {
    const issue = this.getEntry(target)[field].issue;
    if (!issue) return Promise.resolve(false);
    return this.patch(sessionStore, target, field, issue.attemptedValue, ctx);
  }

  private setField(
    key: string,
    field: ParamEditField,
    patch: Partial<ParamFieldState>,
  ): void {
    const current = this.entries[key] ?? EMPTY_SESSION_PARAM_ENTRY;
    this.commitEntry(key, {
      ...current,
      [field]: {
        ...current[field],
        ...patch,
      },
    });
  }

  private commitEntry(key: string, entry: SessionParamEntry): void {
    if (isEntryEmpty(entry)) {
      if (!(key in this.entries)) return;
      const next = { ...this.entries };
      delete next[key];
      this.entries = next;
      return;
    }
    this.entries = { ...this.entries, [key]: entry };
  }
}
