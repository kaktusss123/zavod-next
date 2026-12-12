<script lang="ts">
  import { Popover } from "bits-ui";
  import { onDestroy, tick } from "svelte";
  import {
    isMacPlatform,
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
    editVersion?: number;
    menuOpen?: boolean;
    isPhone?: boolean;
    onExecute: (kind: ComposerActionKind) => void;
  }

  interface ActionSnapshot {
    readonly kind: ComposerActionKind;
    readonly targetKey: string;
  }

  interface PointerGesture {
    readonly pointerId: number;
    readonly x: number;
    readonly y: number;
    readonly snapshot: ActionSnapshot;
    phase: "down" | "up";
    cancelled: boolean;
  }

  interface KeyGesture {
    readonly key: "Enter" | " ";
    readonly snapshot: ActionSnapshot;
    used: boolean;
    cancelled: boolean;
  }

  let {
    actions,
    targetKey,
    editVersion = 0,
    menuOpen = $bindable(false),
    isPhone = false,
    onExecute,
  }: Props = $props();

  const LONG_PRESS_MS = 450;
  const MOVE_CANCEL_PX = 10;
  const ACTION_CHANGE_GUARD_MS = 400;

  let sendBtnEl = $state<HTMLButtonElement | null>(null);
  let menuEl = $state<HTMLDivElement | null>(null);
  let pointerMediaVersion = $state(0);

  let openedTargetKey = "";
  let lastTargetKey = "";
  let lastPrimaryKind: ComposerActionKind | null = null;
  let lastEditVersion = 0;
  let suppressMenuOpenClick = false;
  let longPressTimer: ReturnType<typeof setTimeout> | null = null;
  let cleanupPointerListeners: (() => void) | null = null;
  let pointerGesture: PointerGesture | null = null;
  let keyGesture: KeyGesture | null = null;
  let lastExecution: (ActionSnapshot & { at: number }) | null = null;

  function currentSnapshot(): ActionSnapshot {
    return { kind: actions.primary.kind, targetKey };
  }

  function matchesCurrent(snapshot: ActionSnapshot): boolean {
    return (
      snapshot.kind === actions.primary.kind && snapshot.targetKey === targetKey
    );
  }

  function clearLongPressTimer(): void {
    if (longPressTimer !== null) {
      clearTimeout(longPressTimer);
      longPressTimer = null;
    }
  }

  function clearPointerListeners(): void {
    clearLongPressTimer();
    const cleanup = cleanupPointerListeners;
    cleanupPointerListeners = null;
    cleanup?.();
  }

  function clearPointerGesture(): void {
    clearPointerListeners();
    pointerGesture = null;
  }

  onDestroy(clearPointerGesture);

  $effect(() => {
    const primaryKind = actions.primary.kind;
    const targetChanged = targetKey !== lastTargetKey;
    const actionChanged =
      lastPrimaryKind !== null && primaryKind !== lastPrimaryKind;
    if (!targetChanged && !actionChanged) return;

    const hadPrevious = lastTargetKey !== "" && lastPrimaryKind !== null;
    lastTargetKey = targetKey;
    lastPrimaryKind = primaryKind;
    if (targetChanged) {
      menuOpen = false;
      openedTargetKey = "";
    }
    if (!hadPrevious) return;

    clearLongPressTimer();
    if (pointerGesture) pointerGesture.cancelled = true;
    if (keyGesture) keyGesture.cancelled = true;
  });

  $effect(() => {
    if (editVersion !== lastEditVersion) {
      lastEditVersion = editVersion;
      lastExecution = null;
    }
  });

  $effect(() => {
    if (!actions.canOpenMenu && menuOpen) {
      menuOpen = false;
      openedTargetKey = "";
      clearLongPressTimer();
    }
  });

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

  function openMenu(): void {
    if (!actions.canOpenMenu) return;
    openedTargetKey = targetKey;
    menuOpen = true;
  }

  function handlePointerDown(event: PointerEvent): void {
    if (event.pointerType !== "touch" && event.button !== 0) return;
    suppressMenuOpenClick = false;
    keyGesture = null;
    clearPointerGesture();
    if (menuOpen) return;

    const pointerId = event.pointerId;
    const snapshot = currentSnapshot();
    const onEnd = (ev: PointerEvent): void => {
      if (pointerGesture?.pointerId !== ev.pointerId) return;
      clearPointerListeners();
      if (ev.type === "pointercancel") {
        pointerGesture = null;
      } else {
        pointerGesture.phase = "up";
      }
    };
    const onScroll = (): void => {
      clearLongPressTimer();
    };

    if (typeof window !== "undefined") {
      window.addEventListener("pointerup", onEnd, true);
      window.addEventListener("pointercancel", onEnd, true);
      window.addEventListener("scroll", onScroll, true);
      cleanupPointerListeners = () => {
        window.removeEventListener("pointerup", onEnd, true);
        window.removeEventListener("pointercancel", onEnd, true);
        window.removeEventListener("scroll", onScroll, true);
      };
    }

    if (actions.canOpenMenu) {
      longPressTimer = setTimeout(() => {
        if (pointerGesture?.pointerId !== pointerId || pointerGesture.cancelled) {
          return;
        }
        clearPointerGesture();
        suppressMenuOpenClick = true;
        openMenu();
      }, LONG_PRESS_MS);
    }

    pointerGesture = {
      pointerId,
      x: event.clientX,
      y: event.clientY,
      snapshot,
      phase: "down",
      cancelled: false,
    };
  }

  function handlePointerMove(event: PointerEvent): void {
    if (
      !pointerGesture ||
      pointerGesture.phase !== "down" ||
      event.pointerId !== pointerGesture.pointerId
    ) {
      return;
    }
    if (
      Math.hypot(
        event.clientX - pointerGesture.x,
        event.clientY - pointerGesture.y,
      ) > MOVE_CANCEL_PX
    ) {
      // Cancel long-press menu only; keep the pointer snapshot until click.
      clearLongPressTimer();
    }
  }

  function handlePointerLeave(event: PointerEvent): void {
    if (
      pointerGesture?.phase === "down" &&
      event.pointerId === pointerGesture.pointerId
    ) {
      clearLongPressTimer();
    }
  }

  function handleContextMenu(event: MouseEvent): void {
    if (!actions.canOpenMenu) return;
    event.preventDefault();
    if (pointerGesture?.phase === "down") {
      clearPointerGesture();
      suppressMenuOpenClick = true;
    }
    openMenu();
  }

  function handleButtonKeydown(event: KeyboardEvent): void {
    if (event.key === "Enter" || event.key === " ") {
      if (event.repeat) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }
      suppressMenuOpenClick = false;
      clearPointerGesture();
      keyGesture = {
        key: event.key,
        snapshot: currentSnapshot(),
        used: false,
        cancelled: false,
      };
      return;
    }
    if (
      actions.canOpenMenu &&
      ((event.shiftKey && event.key === "F10") || event.key === "ContextMenu")
    ) {
      event.preventDefault();
      if (!event.repeat) openMenu();
    }
  }

  function handleButtonKeyup(event: KeyboardEvent): void {
    if (!keyGesture || event.key !== keyGesture.key) return;
    const kg = keyGesture;
    keyGesture = null;
    if (
      kg.key === " " &&
      (kg.cancelled || kg.used || !matchesCurrent(kg.snapshot))
    ) {
      event.preventDefault();
    }
  }

  function handlePrimaryClick(event: MouseEvent): void {
    if (suppressMenuOpenClick) {
      suppressMenuOpenClick = false;
      clearPointerGesture();
      keyGesture = null;
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (menuOpen) {
      menuOpen = false;
      openedTargetKey = "";
      clearPointerGesture();
      keyGesture = null;
      return;
    }
    // Chromium can carry a touch click count across different controls.
    // Use this control's recent execution and captured gesture to detect a repeat.
    const recentExecution = lastExecution &&
      Date.now() - lastExecution.at < ACTION_CHANGE_GUARD_MS ? lastExecution : null;
    if (event.detail > 1 && (!pointerGesture || recentExecution)) {
      clearPointerGesture();
      keyGesture = null;
      event.preventDefault();
      return;
    }
    if (event.detail === 0) {
      if (pointerGesture?.phase === "up") {
        pointerGesture = null;
      }
      if (keyGesture) {
        if (
          keyGesture.cancelled ||
          keyGesture.used ||
          !matchesCurrent(keyGesture.snapshot)
        ) {
          event.preventDefault();
          return;
        }
        keyGesture.used = true;
      }
    } else {
      keyGesture = null;
      const ptr = pointerGesture;
      clearPointerGesture();
      if (ptr && (ptr.cancelled || !matchesCurrent(ptr.snapshot))) {
        event.preventDefault();
        return;
      }
    }
    if (recentExecution && !matchesCurrent(recentExecution)) {
      event.preventDefault();
      return;
    }
    if (actions.primary.disabled || actions.primary.busy) return;
    lastExecution = { ...currentSnapshot(), at: Date.now() };
    onExecute(actions.primary.kind);
  }

  function handleMenuItemClick(kind: ComposerActionKind): void {
    const capturedTarget = openedTargetKey;
    menuOpen = false;
    openedTargetKey = "";
    suppressMenuOpenClick = false;
    keyGesture = null;
    clearPointerGesture();

    if (capturedTarget !== targetKey) return;
    const live = actions.menuItems.find((item) => item.kind === kind);
    if (!live || live.disabled || live.busy) return;
    lastExecution = { kind: live.kind, targetKey, at: Date.now() };
    onExecute(live.kind);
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
    const enabled = Array.from(
      menuEl?.querySelectorAll<HTMLButtonElement>(
        'button[role="menuitem"]:not(:disabled)',
      ) ?? [],
    );
    if (enabled.length === 0) return;
    const idx = enabled.indexOf(document.activeElement as HTMLButtonElement);
    const targetIdx =
      event.key === "ArrowDown"
        ? (idx + 1 + enabled.length) % enabled.length
        : event.key === "ArrowUp"
          ? (idx - 1 + enabled.length) % enabled.length
          : event.key === "Home"
            ? 0
            : event.key === "End"
              ? enabled.length - 1
              : -1;
    if (targetIdx >= 0) {
      event.preventDefault();
      enabled[targetIdx].focus({ preventScroll: true });
    }
  }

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
  const macPlatform = $derived(isMacPlatform());
  const altShortcut = $derived(macPlatform || !enterSubmits ? "⌘↵" : "Ctrl+↵");
  const altMenuShortcut = $derived(macPlatform || !enterSubmits ? "⌘ ↵" : "Ctrl+↵");
  const stopShortcut = $derived(macPlatform ? "⌘." : "Ctrl+.");
  const hasAvailableAlternative = $derived(
    Boolean(
      actions.alternative &&
        !actions.alternative.disabled &&
        !actions.alternative.busy,
    ),
  );
  const hasAvailableStopInMenu = $derived(
    actions.menuItems.some(
      (item) => item.kind === "stop" && !item.disabled && !item.busy,
    ),
  );
  const primaryStopAvailable = $derived(
    actions.primary.kind === "stop" &&
      !actions.primary.disabled &&
      !actions.primary.busy,
  );
  const tooltipShortcut = $derived.by(() => {
    if (hasAvailableAlternative) return `${primaryShortcut} · ${altShortcut}`;
    if (primaryStopAvailable) return `${primaryShortcut} · ${stopShortcut}`;
    return primaryShortcut;
  });
  const tooltipDetail = $derived.by<string | undefined>(() => {
    if (actions.primary.disabled && actions.primary.disabledReason) {
      const parts = [actions.primary.disabledReason];
      if (hasAvailableStopInMenu) {
        parts.push(`${stopShortcut} — остановить ход`);
      }
      if (hasEnabledMenuItem) {
        parts.push("ПКМ, удержание или Shift+F10 — другие действия");
      }
      return parts.join(" · ");
    }
    if (actions.primary.detail) return actions.primary.detail;
    const parts: string[] = [];
    if (hasAvailableAlternative && actions.alternative) {
      parts.push(`${altShortcut} — ${actions.alternative.label}`);
    }
    if (hasAvailableStopInMenu) {
      parts.push(`${stopShortcut} — остановить ход`);
    }
    if (actions.canOpenMenu) {
      parts.push("ПКМ, удержание или Shift+F10 — другие действия");
    }
    return parts.length > 0 ? parts.join(" · ") : undefined;
  });
</script>

<Tooltip
  text={actions.primary.label}
  detail={tooltipDetail}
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
    onblur={() => {
      keyGesture = null;
    }}
    class="zavod-send-btn inline-flex shrink-0 items-center justify-center rounded-full cursor-pointer disabled:cursor-not-allowed {!actions.primary.disabled
      ? 'is-enabled bg-[#f3f3f2] text-[#121212]'
      : 'bg-[#303030] text-[#999999] opacity-100'} {isPhone
      ? 'h-11 w-11 border-4 border-[#101010]'
      : 'h-8 w-8'}"
  >
    {#if actions.primary.kind === "stop"}
      <Icon name="square" size={10} filled />
    {:else}
      <Icon name="arrow-up" size={15} />
    {/if}
  </button>
</Tooltip>

<Popover.Root
  open={menuOpen}
  onOpenChange={(next) => {
    menuOpen = next;
    if (!next) {
      openedTargetKey = "";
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
      onInteractOutside={(e) => {
        if (e.target instanceof Node && sendBtnEl?.contains(e.target)) {
          e.preventDefault();
        }
      }}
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
      class="z-[var(--zavod-z-menu)] flex w-[min(260px,calc(100vw-16px))] max-h-[min(55dvh,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-y-auto overscroll-contain rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.375rem] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
    >
      <div
        bind:this={menuEl}
        role="menu"
        aria-label="Разовое действие"
        tabindex="-1"
        onkeydown={handleMenuKeydown}
        class="flex flex-col gap-0.5 focus:outline-none"
      >
        {#each actions.menuItems as item (item.kind)}
          {@const showShortcut =
            enterSubmits &&
            actions.alternative?.kind === item.kind &&
            !item.disabled &&
            !item.busy}
          {@const descriptionText =
            item.disabled && item.disabledReason
              ? item.disabledReason
              : item.detail}
          {@const descriptionId = descriptionText
            ? `composer-action-desc-${item.kind}`
            : undefined}
          <button
            type="button"
            role="menuitem"
            data-testid="composer-action-item"
            data-action={item.kind}
            disabled={item.disabled}
            aria-label={item.ariaLabel}
            aria-describedby={descriptionId}
            onclick={() => handleMenuItemClick(item.kind)}
            class="flex w-full flex-col justify-center rounded-[0.5rem] px-3 py-2.5 text-left transition-colors hover:bg-[#303030] focus:bg-[#303030] focus:outline-none focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'min-h-[2.5rem]'}"
          >
            <span class="flex w-full items-center justify-between gap-3">
              <span class="text-[0.875rem] leading-[1.1875rem] text-[#eeeeee]">
                {item.label}
              </span>
              {#if showShortcut}
                <kbd class="shrink-0 font-sans text-[0.8125rem] text-[#aaaaaa]">
                  {altMenuShortcut}
                </kbd>
              {/if}
            </span>
            {#if item.disabled && item.disabledReason}
              <span
                id={descriptionId}
                class="mt-0.5 block text-[0.75rem] leading-[1rem] text-[#efb17e]"
              >
                {item.disabledReason}
              </span>
            {:else if item.detail}
              <span
                id={descriptionId}
                class="mt-0.5 block text-[0.75rem] leading-[1rem] text-text-secondary"
              >
                {item.detail}
              </span>
            {/if}
          </button>
        {/each}
      </div>
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>

<style>
  .zavod-send-btn {
    touch-action: manipulation;
    user-select: none;
    transition: transform 0.15s, background-color 0.15s;
  }

  .zavod-send-btn.is-enabled:hover {
    transform: scale(1.05);
  }

  .zavod-send-btn.is-enabled:active {
    transform: scale(0.97);
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-send-btn,
    .zavod-send-btn.is-enabled:hover,
    .zavod-send-btn.is-enabled:active {
      transform: none;
      transition: none;
    }
  }
</style>
