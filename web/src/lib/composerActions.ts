import type { InputMode } from "../stores/composer.svelte.js";

export type ComposerActionKind = "send" | "queue" | "steer" | "stop";

export interface ComposerActionDescriptor {
  readonly kind: ComposerActionKind;
  readonly label: string;
  readonly ariaLabel: string;
  readonly detail?: string;
  readonly icon: "arrow-up" | "square" | "corner-down-right" | "list";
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
  "Эта среда не поддерживает Steer во время активного хода. Выберите «Поставить в очередь».";

/**
 * Distinguishes a touch-primary phone from a narrow desktop window with a mouse.
 * Both Enter handlers (popup selection and textarea submit) share this check.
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

function createSendDescriptor(
  busy: boolean,
  disabled: boolean,
  disabledReason?: string,
  detail?: string,
): ComposerActionDescriptor {
  return {
    kind: "send",
    label: busy ? "Отправка сообщения…" : "Отправить сообщение",
    ariaLabel: busy ? "Sending message" : "Send message",
    detail,
    icon: "arrow-up",
    disabled,
    disabledReason,
    busy,
  };
}

/**
 * Single source of truth for the primary composer action, the one-shot
 * Cmd+Enter alternative, and the context/long-press/Shift+F10 actions menu.
 *
 * Preserves existing English accessible names (`Send message`, `Queue message`,
 * `Steer active turn`, `Stop active run`) and never silently redirects an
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
    label: input.stopping ? "Остановка работы…" : "Остановить работу",
    ariaLabel: input.stopping ? "Stopping active run" : "Stop active run",
    detail: input.hasInput
      ? "Запросит остановку работы; текст в поле сохранится."
      : "Запросит остановку работы процесса.",
    icon: "square",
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
    detail: "Добавит сообщение в очередь сессии.",
    icon: "list",
    disabled: !input.canSubmitSession,
    disabledReason: input.sessionSubmitDisabledReason,
    busy: input.sessionSubmitting,
  };

  const steerAction: ComposerActionDescriptor = {
    kind: "steer",
    label: input.sessionSubmitting ? "Уточнение хода…" : "Уточнить текущий ход (Steer)",
    ariaLabel: input.sessionSubmitting ? "Steering active turn" : "Steer active turn",
    detail: "Запросит уточнение текущего хода.",
    icon: "corner-down-right",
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
    "Отправит сообщение в сессию.",
  );

  // Busy session with empty field -> Stop is the primary round button.
  if (input.isBusySession && !input.hasInput) {
    return {
      primary: stopAction,
      alternative: null,
      menuItems: [],
      canOpenMenu: false,
    };
  }

  // Busy session with input -> primary follows current session mode without
  // silently redirecting an explicit Steer choice when Steer is unsupported.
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
        ? [steerAction, queueAction, stopAction]
        : [queueAction, steerAction, stopAction],
      canOpenMenu: true,
    };
  }

  // Idle / interrupted / error session.
  const menuItems = input.hasInput ? [sendAction, queueAction] : [];
  return {
    primary: input.preferredMode === "queue" ? queueAction : sendAction,
    alternative: null,
    menuItems,
    canOpenMenu: menuItems.length > 0,
  };
}
