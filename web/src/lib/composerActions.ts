import type { InputMode } from "../stores/composer.svelte.js";

export type ComposerActionKind = "send" | "queue" | "steer" | "stop";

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
  readonly hasInput: boolean;
  readonly hasQueuedMessages?: boolean;
  readonly hasPendingDialogs?: boolean;
  readonly preferredMode: InputMode;
  readonly supportsSteer: boolean;
  readonly canSubmitDraft: boolean;
  readonly draftBusy: boolean;
  readonly draftDisabledReason?: string;
  readonly canSubmitSession: boolean;
  readonly sessionSubmitting: boolean;
  readonly sessionSubmitDisabledReason?: string;
  readonly canStop: boolean;
  readonly stopping: boolean;
  readonly stopDisabledReason?: string;
}

const STEER_UNSUPPORTED_REASON =
  "Эта среда не поддерживает Steer во время активного хода.";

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

function buildStopDetail(
  hasQueuedMessages: boolean,
  hasPendingDialogs: boolean,
): string | undefined {
  if (hasQueuedMessages && hasPendingDialogs) {
    return "Поставит очередь на паузу и может отменить открытые запросы.";
  }
  if (hasQueuedMessages) {
    return "Поставит очередь на паузу.";
  }
  if (hasPendingDialogs) {
    return "Может отменить открытые запросы.";
  }
  return undefined;
}

function createSendDescriptor(
  busy: boolean,
  disabled: boolean,
  disabledReason?: string,
): ComposerActionDescriptor {
  return {
    kind: "send",
    label: busy ? "Отправка сообщения…" : "Отправить сообщение",
    ariaLabel: busy ? "Sending message" : "Send message",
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
 * action), preserves English accessible names (`Send message`, `Queue message`,
 * `Steer active turn`, `Stop active run`), and never silently redirects an
 * unavailable Steer choice into Queue.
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

  const stopAction: ComposerActionDescriptor = {
    kind: "stop",
    label: input.stopping ? "Остановка хода…" : "Остановить ход",
    ariaLabel: input.stopping ? "Stopping active run" : "Stop active run",
    detail: buildStopDetail(
      Boolean(input.hasQueuedMessages),
      Boolean(input.hasPendingDialogs),
    ),
    disabled: !input.canStop || input.stopping,
    disabledReason: input.stopping
      ? "Stopping active run..."
      : input.stopDisabledReason,
    busy: input.stopping,
  };

  const queueAction: ComposerActionDescriptor = {
    kind: "queue",
    label: input.sessionSubmitting ? "Постановка в очередь…" : "Поставить в очередь",
    ariaLabel: input.sessionSubmitting ? "Queueing message" : "Queue message",
    disabled: !input.canSubmitSession,
    disabledReason: input.sessionSubmitDisabledReason,
    busy: input.sessionSubmitting,
  };

  const steerAction: ComposerActionDescriptor = {
    kind: "steer",
    label: input.sessionSubmitting ? "Уточнение хода…" : "Уточнить ход",
    ariaLabel: input.sessionSubmitting ? "Steering active turn" : "Steer active turn",
    disabled: !input.supportsSteer || !input.canSubmitSession,
    disabledReason: !input.supportsSteer
      ? STEER_UNSUPPORTED_REASON
      : input.sessionSubmitDisabledReason,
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
    return {
      primary: wantsSteer ? steerAction : queueAction,
      alternative: wantsSteer
        ? queueAction
        : input.supportsSteer
          ? steerAction
          : null,
      menuItems: wantsSteer
        ? [queueAction, stopAction]
        : [steerAction, stopAction],
      canOpenMenu: true,
    };
  }

  const prefersQueue = input.preferredMode === "queue";
  const menuItems = input.hasInput
    ? [prefersQueue ? sendAction : queueAction]
    : [];
  return {
    primary: prefersQueue ? queueAction : sendAction,
    alternative: null,
    menuItems,
    canOpenMenu: menuItems.length > 0,
  };
}
