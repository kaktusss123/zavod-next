<script lang="ts">
  import { Popover } from "bits-ui";
  import { onDestroy, tick } from "svelte";
  import {
    isTouchPhoneInput,
    type ComposerActionKind,
    type ComposerActionsState,
  } from "../../lib/composerActions.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    actions: ComposerActionsState;
    targetKey: string;
    isPhone?: boolean;
    onExecute: (kind: ComposerActionKind) => void;
  }

  interface ActionSnapshot {
    readonly kind: ComposerActionKind;
    readonly targetKey: string;
  }

  type PressGesture =
    | {
        phase: "pressing";
        pointerId: number;
        x: number;
        y: number;
        snapshot: ActionSnapshot;
        timer: ReturnType<typeof setTimeout>;
      }
    | { phase: "long_pressed_holding" | "long_pressed_released"; pointerId: number };

  let { actions, targetKey, isPhone = false, onExecute }: Props = $props();

  const LONG_PRESS_MS = 450;
  const MOVE_CANCEL_PX = 10;
  const ACTION_CHANGE_GUARD_MS = 400;

  let menuOpen = $state(false);
  let sendBtnEl = $state<HTMLButtonElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);
  let openedTargetKey = "";
  let lastTargetKey = "";
  let gesture: PressGesture | null = null;
  let windowListenersAttached = false;
  let lastPointerPress: ActionSnapshot | null = null;
  let activeKeyPress: {
    key: string;
    kind: ComposerActionKind;
    targetKey: string;
    activated: boolean;
  } | null = null;
  let lastPrimaryExecution: {
    kind: ComposerActionKind;
    targetKey: string;
    at: number;
  } | null = null;

  function attachWindowGestureListeners(): void {
    if (windowListenersAttached || typeof window === "undefined") return;
    windowListenersAttached = true;
    window.addEventListener("pointerup", handleWindowPointerEnd, true);
    window.addEventListener("pointercancel", handleWindowPointerCancel, true);
    window.addEventListener("scroll", handleWindowScroll, true);
  }

  function detachWindowGestureListeners(): void {
    if (!windowListenersAttached || typeof window === "undefined") return;
    windowListenersAttached = false;
    window.removeEventListener("pointerup", handleWindowPointerEnd, true);
    window.removeEventListener("pointercancel", handleWindowPointerCancel, true);
    window.removeEventListener("scroll", handleWindowScroll, true);
  }

  function clearGesture(): void {
    if (gesture?.phase === "pressing") {
      clearTimeout(gesture.timer);
    }
    gesture = null;
    detachWindowGestureListeners();
  }

  function finishWindowGesture(event: PointerEvent, cancelled: boolean): void {
    if (!gesture || gesture.pointerId !== event.pointerId) return;
    if (gesture.phase === "pressing") {
      const snapshot = gesture.snapshot;
      clearGesture();
      lastPointerPress = cancelled ? null : snapshot;
      return;
    }
    if (gesture.phase === "long_pressed_holding") {
      gesture = { phase: "long_pressed_released", pointerId: gesture.pointerId };
      detachWindowGestureListeners();
    }
  }

  function handleWindowPointerEnd(event: PointerEvent): void {
    finishWindowGesture(event, false);
  }

  function handleWindowPointerCancel(event: PointerEvent): void {
    finishWindowGesture(event, true);
  }

  function handleWindowScroll(): void {
    if (gesture?.phase === "pressing") {
      clearGesture();
      lastPointerPress = null;
    }
  }

  onDestroy(() => {
    clearGesture();
  });

  $effect(() => {
    if (targetKey !== lastTargetKey) {
      lastTargetKey = targetKey;
      menuOpen = false;
      openedTargetKey = "";
      clearGesture();
      lastPointerPress = null;
      activeKeyPress = null;
    }
  });

  $effect(() => {
    if (!actions.canOpenMenu && menuOpen) {
      menuOpen = false;
      openedTargetKey = "";
      if (gesture?.phase === "pressing") {
        clearGesture();
      }
    }
  });

  function openMenu(): void {
    if (!actions.canOpenMenu) return;
    openedTargetKey = targetKey;
    menuOpen = true;
  }

  function handlePointerDown(event: PointerEvent): void {
    if (gesture?.phase === "long_pressed_released") {
      clearGesture();
    }
    lastPointerPress = null;
    if (event.pointerType !== "touch" && event.button !== 0) return;
    if (menuOpen) return;

    const snapshot: ActionSnapshot = {
      kind: actions.primary.kind,
      targetKey,
    };
    if (!actions.canOpenMenu) {
      lastPointerPress = snapshot;
      return;
    }

    clearGesture();
    const pointerId = event.pointerId;
    const timer = setTimeout(() => {
      if (gesture?.phase !== "pressing" || gesture.pointerId !== pointerId) return;
      gesture = { phase: "long_pressed_holding", pointerId };
      openMenu();
    }, LONG_PRESS_MS);
    gesture = {
      phase: "pressing",
      pointerId,
      x: event.clientX,
      y: event.clientY,
      snapshot,
      timer,
    };
    attachWindowGestureListeners();
  }

  function handlePointerMove(event: PointerEvent): void {
    if (gesture?.phase !== "pressing" || event.pointerId !== gesture.pointerId) return;
    if (Math.hypot(event.clientX - gesture.x, event.clientY - gesture.y) > MOVE_CANCEL_PX) {
      clearGesture();
      lastPointerPress = null;
    }
  }

  function handlePointerLeave(event: PointerEvent): void {
    if (gesture?.phase === "pressing" && event.pointerId === gesture.pointerId) {
      clearGesture();
      lastPointerPress = null;
    }
  }

  function handleContextMenu(event: MouseEvent): void {
    if (!actions.canOpenMenu) return;
    event.preventDefault();
    if (gesture?.phase === "long_pressed_holding") {
      if (!menuOpen) openMenu();
      return;
    }
    if (gesture?.phase === "pressing") {
      clearTimeout(gesture.timer);
      gesture = { phase: "long_pressed_holding", pointerId: gesture.pointerId };
      openMenu();
      return;
    }
    clearGesture();
    openMenu();
  }

  function handleButtonKeydown(event: KeyboardEvent): void {
    if (gesture?.phase === "long_pressed_released") {
      clearGesture();
    }
    if (event.key === "Enter" || event.key === " ") {
      if (event.repeat) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }
      activeKeyPress = {
        key: event.key,
        kind: actions.primary.kind,
        targetKey,
        activated: false,
      };
      return;
    }
    if (!actions.canOpenMenu) return;
    if ((event.shiftKey && event.key === "F10") || event.key === "ContextMenu") {
      event.preventDefault();
      if (!event.repeat) openMenu();
    }
  }

  function handleButtonKeyup(event: KeyboardEvent): void {
    if (activeKeyPress && event.key === activeKeyPress.key) {
      activeKeyPress = null;
    }
  }

  function handleButtonBlur(): void {
    activeKeyPress = null;
  }

  function handlePrimaryClick(event: MouseEvent): void {
    if (
      gesture?.phase === "long_pressed_holding" ||
      gesture?.phase === "long_pressed_released"
    ) {
      clearGesture();
      lastPointerPress = null;
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (gesture?.phase === "pressing") {
      const snapshot = gesture.snapshot;
      clearGesture();
      lastPointerPress = snapshot;
    }
    if (menuOpen) {
      menuOpen = false;
      openedTargetKey = "";
      lastPointerPress = null;
      return;
    }
    if (event.detail > 1) {
      lastPointerPress = null;
      event.preventDefault();
      return;
    }
    if (event.detail === 0 && activeKeyPress) {
      if (
        activeKeyPress.activated ||
        activeKeyPress.kind !== actions.primary.kind ||
        activeKeyPress.targetKey !== targetKey
      ) {
        event.preventDefault();
        return;
      }
      activeKeyPress.activated = true;
    }
    const press = lastPointerPress;
    lastPointerPress = null;
    if (
      press &&
      (press.kind !== actions.primary.kind || press.targetKey !== targetKey)
    ) {
      event.preventDefault();
      return;
    }
    if (
      lastPrimaryExecution &&
      (lastPrimaryExecution.kind !== actions.primary.kind ||
        lastPrimaryExecution.targetKey !== targetKey) &&
      Date.now() - lastPrimaryExecution.at < ACTION_CHANGE_GUARD_MS
    ) {
      event.preventDefault();
      return;
    }
    if (actions.primary.disabled || actions.primary.busy) return;
    lastPrimaryExecution = {
      kind: actions.primary.kind,
      targetKey,
      at: Date.now(),
    };
    onExecute(actions.primary.kind);
  }

  function handleMenuItemClick(kind: ComposerActionKind): void {
    const capturedTarget = openedTargetKey;
    menuOpen = false;
    openedTargetKey = "";
    clearGesture();
    lastPointerPress = null;

    // Re-verify target and live availability at execution time.
    if (capturedTarget !== targetKey) return;
    const live = actions.menuItems.find((item) => item.kind === kind);
    if (!live || live.disabled || live.busy) return;
    lastPrimaryExecution = {
      kind: live.kind,
      targetKey,
      at: Date.now(),
    };
    onExecute(live.kind);
  }

  function handleInteractOutside(event: PointerEvent): void {
    const target = event.target;
    if (target instanceof Node && sendBtnEl?.contains(target)) {
      event.preventDefault();
    }
  }

  function focusFirstEnabledMenuItem(): void {
    void tick().then(() => {
      const container = menuEl;
      if (!container) return;
      const first = container.querySelector<HTMLButtonElement>(
        'button[role="menuitem"]:not(:disabled)',
      );
      (first ?? container).focus({ preventScroll: true });
    });
  }

  function handleMenuKeydown(event: KeyboardEvent): void {
    if ((event.key === "Enter" || event.key === " ") && event.repeat) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    const container = menuEl;
    if (!container) return;
    const enabled = Array.from(
      container.querySelectorAll<HTMLButtonElement>(
        'button[role="menuitem"]:not(:disabled)',
      ),
    );
    if (enabled.length === 0) return;
    const currentIdx = enabled.indexOf(
      document.activeElement as HTMLButtonElement,
    );
    if (event.key === "ArrowDown") {
      event.preventDefault();
      const next = enabled[(currentIdx + 1 + enabled.length) % enabled.length];
      next.focus({ preventScroll: true });
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      const prev =
        enabled[(currentIdx - 1 + enabled.length) % enabled.length];
      prev.focus({ preventScroll: true });
    } else if (event.key === "Home") {
      event.preventDefault();
      enabled[0].focus({ preventScroll: true });
    } else if (event.key === "End") {
      event.preventDefault();
      enabled[enabled.length - 1].focus({ preventScroll: true });
    }
  }

  let pointerMediaVersion = $state(0);

  $effect(() => {
    if (
      !isPhone ||
      typeof window === "undefined" ||
      typeof window.matchMedia !== "function"
    ) {
      return;
    }
    const queries = [
      window.matchMedia("(pointer: coarse)"),
      window.matchMedia("(pointer: fine)"),
      window.matchMedia("(hover: none)"),
    ];
    const onChange = () => {
      pointerMediaVersion += 1;
    };
    for (const mq of queries) mq.addEventListener?.("change", onChange);
    return () => {
      for (const mq of queries) mq.removeEventListener?.("change", onChange);
    };
  });

  const hasEnabledMenuItem = $derived(
    actions.canOpenMenu && actions.menuItems.some((item) => !item.disabled),
  );
  const buttonNativelyDisabled = $derived(
    actions.primary.disabled && !hasEnabledMenuItem,
  );
  const enterSubmits = $derived.by(() => {
    void pointerMediaVersion;
    return !isTouchPhoneInput(isPhone);
  });
  const primaryShortcut = $derived(enterSubmits ? "Enter" : "Ctrl+Enter");
  const hasAvailableAlternative = $derived(
    Boolean(actions.alternative && !actions.alternative.disabled),
  );
  const tooltipShortcut = $derived(
    hasAvailableAlternative ? `${primaryShortcut} · ⌘↵` : primaryShortcut,
  );
</script>

<Tooltip
  text={actions.primary.label}
  detail={actions.primary.disabledReason ??
    (actions.canOpenMenu
      ? "ПКМ, удержание или Shift+F10 — выбрать разовое действие"
      : undefined)}
  shortcut={tooltipShortcut}
  disabled={menuOpen}
  placement="top"
>
  <button
    bind:this={sendBtnEl}
    type="button"
    data-testid="composer-send"
    data-action={actions.primary.kind}
    disabled={buttonNativelyDisabled}
    aria-disabled={actions.primary.disabled ? "true" : undefined}
    aria-label={actions.primary.ariaLabel}
    aria-haspopup={actions.canOpenMenu ? "menu" : undefined}
    aria-expanded={actions.canOpenMenu ? (menuOpen ? "true" : "false") : undefined}
    onclick={handlePrimaryClick}
    oncontextmenu={handleContextMenu}
    onpointerdown={handlePointerDown}
    onpointermove={handlePointerMove}
    onpointerleave={handlePointerLeave}
    onkeydown={handleButtonKeydown}
    onkeyup={handleButtonKeyup}
    onblur={handleButtonBlur}
    class="inline-flex shrink-0 items-center justify-center rounded-full transition-colors cursor-pointer disabled:cursor-not-allowed {!actions.primary.disabled
      ? 'bg-primary-bg text-primary-fg hover:opacity-90'
      : 'bg-bg-active text-text-muted'} {isPhone ? 'h-11 w-11' : 'h-8 w-8'}"
  >
    {#if actions.primary.busy}
      <Icon name="loader-circle" size={16} class="motion-safe:animate-spin" />
    {:else if actions.primary.kind === "stop"}
      <Icon name="square" size={12} filled />
    {:else}
      <Icon name="arrow-up" size={16} />
    {/if}
  </button>
</Tooltip>

<Popover.Root
  open={menuOpen}
  onOpenChange={(next) => {
    menuOpen = next;
    if (!next) {
      openedTargetKey = "";
      if (gesture?.phase === "long_pressed_released") clearGesture();
    }
  }}
>
  <Popover.Portal>
    <Popover.Content
      customAnchor={sendBtnEl}
      side="top"
      align="end"
      sideOffset={8}
      collisionPadding={8}
      avoidCollisions={true}
      sticky="always"
      updatePositionStrategy="always"
      trapFocus={true}
      preventScroll={false}
      onInteractOutside={handleInteractOutside}
      onOpenAutoFocus={(e) => {
        e.preventDefault();
        focusFirstEnabledMenuItem();
      }}
      onCloseAutoFocus={(e) => {
        e.preventDefault();
        restoreFocusWithoutTooltip(sendBtnEl);
      }}
      data-testid="composer-actions"
      style="z-index: var(--zavod-z-menu);"
      class="z-[var(--zavod-z-menu)] flex w-[min(288px,calc(100vw-16px))] max-h-[min(280px,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-y-auto overscroll-contain rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl focus:outline-none"
    >
      <div
        bind:this={menuEl}
        role="menu"
        aria-label="Разовое действие"
        tabindex="-1"
        onkeydown={handleMenuKeydown}
        class="space-y-0.5 focus:outline-none"
      >
        <div class="px-2 py-1 text-[11px] font-medium text-text-muted">
          Выполнить разово
        </div>
        {#each actions.menuItems as item (item.kind)}
          {@const isPrimary = item.kind === actions.primary.kind}
          <button
            type="button"
            role="menuitem"
            data-testid="composer-action-item"
            data-action={item.kind}
            disabled={item.disabled}
            aria-label={item.ariaLabel}
            onclick={() => handleMenuItemClick(item.kind)}
            class="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-bg-hover focus:bg-bg-active focus:outline-none disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] py-2'
              : ''} {isPrimary ? 'bg-bg-surface/70' : ''}"
          >
            <Icon
              name={item.icon}
              size={14}
              filled={item.kind === "stop"}
              class="mt-0.5 shrink-0 {item.kind === 'stop'
                ? 'text-status-danger'
                : 'text-text-secondary'}"
            />
            <span class="min-w-0 flex-1">
              <span class="flex items-center justify-between gap-2">
                <span class="text-[13px] leading-[18px] font-medium text-text-primary">
                  {item.label}
                </span>
                {#if isPrimary}
                  <span class="shrink-0 rounded bg-bg-surface px-1.5 py-0.5 text-[10px] text-text-muted">
                    основное
                  </span>
                {:else if actions.alternative?.kind === item.kind && enterSubmits}
                  <kbd class="shrink-0 rounded border border-border-subtle bg-bg-panel px-1 py-0.5 font-mono text-[10px] text-text-secondary">
                    ⌘↵
                  </kbd>
                {/if}
              </span>
              {#if item.disabled && item.disabledReason}
                <span class="block text-[11px] leading-[15px] text-status-warning">
                  {item.disabledReason}
                </span>
              {:else if item.detail}
                <span class="block text-[11px] leading-[15px] text-text-muted">
                  {item.detail}
                </span>
              {/if}
            </span>
          </button>
        {/each}
      </div>
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>
