import type { BusySubmitPreference } from "../stores/preferences.svelte.js";
import type { SteerAvailability } from "./steerTarget.js";

export type ComposerActionKind = "send" | "queue" | "steer" | "stop" | "continue";

export interface ComposerActionDescriptor {
  readonly kind: ComposerActionKind;
  readonly label: string;
  readonly ariaLabel: string;
  readonly detail?: string;
  readonly disabled: boolean;
  readonly disabledReason?: string;
  readonly busy: boolean;
}

export interface ComposerActionsState {
  readonly primary: ComposerActionDescriptor;
  readonly alternative: ComposerActionDescriptor | null;
  readonly menuItems: readonly ComposerActionDescriptor[];
  readonly canOpenMenu: boolean;
}

export interface ResolveComposerActionsInput {
  readonly mode: "draft" | "session";
  readonly isBusySession: boolean;
  readonly hasPendingHandoff?: boolean;
  readonly hasRunningSubagents?: boolean;
  readonly hasInput: boolean;
  readonly hasQueuedMessages?: boolean;
  readonly hasPendingDialogs?: boolean;
  readonly queuePaused?: boolean;
  readonly canContinueAfterStop?: boolean;
  readonly preferredMode: BusySubmitPreference;
  readonly steerAvailability: SteerAvailability;
  readonly canSubmitDraft: boolean;
  readonly draftBusy: boolean;
  readonly draftDisabledReason?: string;
  readonly canSubmitSession: boolean;
  readonly canSubmitContinue?: boolean;
  readonly continueDisabledReason?: string;
  readonly sessionSubmitting: boolean;
  readonly sessionSubmitDisabledReason?: string;
  readonly canStop: boolean;
  readonly stopping: boolean;
  readonly stopUncertain?: boolean;
  readonly stopDisabledReason?: string;
}

export function isMacPlatform(): boolean {
  if (typeof navigator === "undefined") return true;
  const nav = navigator as Navigator & {
    userAgentData?: { platform?: string };
  };
  const platform = nav.userAgentData?.platform ?? nav.platform ?? "";
  const ua = nav.userAgent ?? "";
  const combined = `${platform} ${ua}`;
  if (/mac|iphone|ipad|ipod|darwin/i.test(combined)) return true;
  if (/win|linux|android|cros/i.test(combined)) return false;
  return true;
}

/**
 * Distinguishes a touch-primary phone from a narrow desktop window with a mouse.
 * Both Enter handlers (popup selection and textarea submit) and shortcut labels
 * share this check.
 */
export function isTouchPhoneInput(isPhoneLayout: boolean): boolean {
  if (!isPhoneLayout || typeof window === "undefined") return false;
  if (typeof window.matchMedia === "function") {
    const coarse = window.matchMedia("(pointer: coarse)").matches;
    const noHover = window.matchMedia("(hover: none)").matches;
    if (coarse && noHover) return true;
    if (window.matchMedia("(pointer: fine)").matches) return false;
    if (coarse) return true;
  }
  return typeof navigator !== "undefined" && navigator.maxTouchPoints > 0;
}

const STOP_ACTION_DETAIL =
  "Остановит работу на момент получения команды (даже если начнётся следующий ход), поставит очередь на паузу и может отменить открытые запросы.";

const STOP_PENDING_DETAIL =
  "Команда остановки в пути. Остановит работу на момент получения (даже если начнётся следующий ход), поставит очередь на паузу и может отменить открытые запросы.";

const STOP_UNCERTAIN_REASON =
  "Сначала сверьте состояние сессии или скройте предупреждение об остановке";

function createSendDescriptor(
  busy: boolean,
  disabled: boolean,
  disabledReason?: string,
): ComposerActionDescriptor {
  const label = busy ? "Отправка сообщения…" : "Отправить сообщение";
  return {
    kind: "send",
    label,
    ariaLabel: label,
    disabled,
    disabledReason,
    busy,
  };
}

/**
 * Single source of truth for the primary composer action, the one-shot
 * Cmd+Enter alternative, and the context/long-press/Shift+F10 one-shot menu.
 *
 * The menu contains only one-shot alternatives (never duplicating the primary
 * action), uses matching short Russian visible labels and accessible names, and
 * never silently redirects an unavailable Steer choice into Queue.
 */
export function resolveComposerActions(
  input: ResolveComposerActionsInput,
): ComposerActionsState {
  if (input.mode === "draft") {
    return {
      primary: createSendDescriptor(
        input.draftBusy,
        !input.canSubmitDraft,
        input.draftDisabledReason,
      ),
      alternative: null,
      menuItems: [],
      canOpenMenu: false,
    };
  }

  const stopLabel = input.stopping
    ? "Остановка процесса сессии…"
    : "Остановить процесс сессии";
  const stopAction: ComposerActionDescriptor = {
    kind: "stop",
    label: stopLabel,
    ariaLabel: stopLabel,
    detail: STOP_ACTION_DETAIL,
    disabled: !input.canStop || input.stopping || Boolean(input.stopUncertain),
    disabledReason: input.stopping
      ? STOP_PENDING_DETAIL
      : input.stopUncertain
        ? STOP_UNCERTAIN_REASON
        : input.stopDisabledReason,
    busy: input.stopping,
  };

  const queueLabel = input.sessionSubmitting
    ? "Постановка в очередь…"
    : "Поставить в очередь";
  const queueAction: ComposerActionDescriptor = {
    kind: "queue",
    label: queueLabel,
    ariaLabel: queueLabel,
    disabled: !input.canSubmitSession,
    disabledReason: input.sessionSubmitDisabledReason,
    busy: input.sessionSubmitting,
  };

  const steerReady = input.steerAvailability.ok;
  const steerLabel = input.sessionSubmitting
    ? "Уточнение хода…"
    : "Уточнить сейчас";
  const steerAction: ComposerActionDescriptor = {
    kind: "steer",
    label: steerLabel,
    ariaLabel: steerLabel,
    disabled: !steerReady || !input.canSubmitSession,
    disabledReason:
      !input.canSubmitSession && input.sessionSubmitDisabledReason
        ? input.sessionSubmitDisabledReason
        : !steerReady
          ? input.steerAvailability.reason
          : undefined,
    busy: input.sessionSubmitting,
  };

  const sendAction = createSendDescriptor(
    input.sessionSubmitting,
    !input.canSubmitSession,
    input.sessionSubmitDisabledReason,
  );

  if (input.isBusySession && !input.hasInput) {
    return {
      primary: stopAction,
      alternative: null,
      menuItems: [],
      canOpenMenu: false,
    };
  }

  if (input.isBusySession && input.hasInput) {
    const wantsSteer = input.preferredMode === "steer";
    if (input.hasPendingHandoff) {
      return {
        primary: wantsSteer ? steerAction : queueAction,
        alternative: null,
        menuItems: [stopAction],
        canOpenMenu: true,
      };
    }
    return {
      primary: wantsSteer ? steerAction : queueAction,
      alternative: wantsSteer
        ? queueAction
        : steerReady
          ? steerAction
          : null,
      menuItems: wantsSteer
        ? [queueAction, stopAction]
        : [steerAction, stopAction],
      canOpenMenu: true,
    };
  }

  if (!input.hasInput && input.hasRunningSubagents) {
    return {
      primary: stopAction,
      alternative: null,
      menuItems: [],
      canOpenMenu: false,
    };
  }

  if (!input.hasInput && input.canContinueAfterStop) {
    const canContinue = Boolean(input.canSubmitContinue);
    const continueLabel = input.sessionSubmitting
      ? "Продолжаю…"
      : "Продолжить";
    const continueAction: ComposerActionDescriptor = {
      kind: "continue",
      label: continueLabel,
      ariaLabel: continueLabel,
      disabled: !canContinue,
      disabledReason: input.continueDisabledReason,
      busy: input.sessionSubmitting,
    };
    return {
      primary: continueAction,
      alternative: null,
      menuItems: [],
      canOpenMenu: false,
    };
  }

  const menuItems = input.hasInput
    ? input.hasPendingHandoff
      ? input.hasRunningSubagents
        ? [stopAction]
        : []
      : input.hasRunningSubagents
        ? [queueAction, stopAction]
        : [queueAction]
    : [];
  return {
    primary: sendAction,
    alternative: null,
    menuItems,
    canOpenMenu: menuItems.length > 0,
  };
}
