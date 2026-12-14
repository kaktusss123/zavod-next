<script lang="ts">
  import { Tooltip as BitsTooltip } from "bits-ui";
  import { tick, type Snippet } from "svelte";
  import {
    ensureTooltipWindowFocusGuard,
    isProgrammaticTooltipFocusSuppressed,
    isTooltipFocusSuppressed,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
    subscribeTooltipWindowBlur,
  } from "../../lib/focus.js";

  type Placement = "top" | "bottom" | "left" | "right";

  const ENABLED_CONTROL_SELECTOR =
    'button:not([disabled]), a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';
  const DISABLED_CONTROL_SELECTOR =
    "button[disabled], input[disabled], select[disabled], textarea[disabled]";

  interface Props {
    text: string;
    detail?: string;
    shortcut?: string;
    placement?: Placement;
    portalTarget?: HTMLElement;
    disabled?: boolean;
    tone?: "default" | "amber";
    class?: string;
    children: Snippet;
  }

  let {
    text,
    detail,
    shortcut,
    placement = "bottom",
    portalTarget,
    disabled = false,
    tone = "default",
    class: className = "",
    children,
  }: Props = $props();

  const uid = $props.id();
  const descriptionId = `${uid}-desc`;

  let open = $state(false);
  let wrapperEl = $state<HTMLSpanElement | null>(null);
  let needsWrapperTabindex = $state(false);
  let hasDisabledControl = $state(false);
  let pendingWrapperFocus = false;
  let suppressTouchFocus = false;
  let touchFocusTimer: ReturnType<typeof setTimeout> | null = null;
  let touchTap: {
    id: number;
    x: number;
    y: number;
    moved: boolean;
    wasOpen: boolean;
  } | null = null;

  function clearTouchFocusSuppression(): void {
    if (touchFocusTimer !== null) {
      clearTimeout(touchFocusTimer);
      touchFocusTimer = null;
    }
    suppressTouchFocus = false;
  }

  function scheduleTouchFocusSuppressionClear(delayMs: number): void {
    if (touchFocusTimer !== null) clearTimeout(touchFocusTimer);
    touchFocusTimer = setTimeout(() => {
      touchFocusTimer = null;
      suppressTouchFocus = false;
    }, delayMs);
  }

  $effect(() => {
    ensureTooltipWindowFocusGuard();
    return () => {
      clearTouchFocusSuppression();
    };
  });

  $effect(() => {
    if (!open) return;
    return subscribeTooltipWindowBlur(() => {
      open = false;
    });
  });
  let effectiveDisabled = $derived(disabled || !text.trim());
  let accessibleDescription = $derived(
    [
      text.trim().replace(/\.+$/, ""),
      detail?.trim().replace(/\.+$/, ""),
      shortcut ? `Сочетание: ${shortcut}` : "",
    ]
      .filter(Boolean)
      .join(". "),
  );

  function toggleDescribedBy(
    el: HTMLElement | null,
    id: string,
    add: boolean,
  ): void {
    if (!el) return;
    const tokens = (el.getAttribute("aria-describedby") ?? "")
      .split(/\s+/)
      .filter((t) => t && t !== id);
    if (add) tokens.push(id);
    if (tokens.length > 0) el.setAttribute("aria-describedby", tokens.join(" "));
    else el.removeAttribute("aria-describedby");
  }

  function focusWrapperIfStillDisabled(): void {
    if (!pendingWrapperFocus) return;
    const wrapper = wrapperEl;
    if (
      effectiveDisabled ||
      !needsWrapperTabindex ||
      !wrapper ||
      !wrapper.isConnected
    ) {
      return;
    }
    const active = document.activeElement;
    const activeIsDisabledChild =
      active instanceof HTMLElement &&
      wrapper.contains(active) &&
      active.matches(DISABLED_CONTROL_SELECTOR);
    if (isUsableFocusTarget(active) && !activeIsDisabledChild) {
      pendingWrapperFocus = false;
      return;
    }
    if (!wrapper.querySelector(ENABLED_CONTROL_SELECTOR)) {
      pendingWrapperFocus = false;
      restoreFocusWithoutTooltip(wrapper);
    }
  }

  $effect(() => {
    const wrapper = wrapperEl;
    if (!wrapper) {
      pendingWrapperFocus = false;
      needsWrapperTabindex = false;
      hasDisabledControl = false;
      touchTap = null;
      return;
    }
    if (effectiveDisabled) {
      open = false;
      touchTap = null;
      pendingWrapperFocus = false;
      hasDisabledControl = false;
      const enabled = wrapper.querySelector<HTMLElement>(
        ENABLED_CONTROL_SELECTOR,
      );
      if (enabled && document.activeElement === wrapper) {
        restoreFocusWithoutTooltip(enabled);
      }
      needsWrapperTabindex = false;
      return;
    }

    let describedEl: HTMLElement | null = null;
    const sync = () => {
      const enabled = wrapper.querySelector<HTMLElement>(
        ENABLED_CONTROL_SELECTOR,
      );
      const disabledControl = enabled
        ? null
        : wrapper.querySelector<HTMLElement>(DISABLED_CONTROL_SELECTOR);
      const nextTarget = enabled ?? disabledControl;
      if (describedEl !== nextTarget) {
        toggleDescribedBy(describedEl, descriptionId, false);
        toggleDescribedBy(nextTarget, descriptionId, true);
        describedEl = nextTarget;
      }
      hasDisabledControl = Boolean(disabledControl);
      needsWrapperTabindex = !enabled;
      if (enabled && document.activeElement === wrapper) {
        pendingWrapperFocus = false;
        restoreFocusWithoutTooltip(enabled);
      } else if (!enabled && pendingWrapperFocus) {
        void tick().then(focusWrapperIfStillDisabled);
      }
    };

    sync();
    if (typeof MutationObserver === "undefined") {
      return () => toggleDescribedBy(describedEl, descriptionId, false);
    }

    const observer = new MutationObserver(sync);
    observer.observe(wrapper, {
      subtree: true,
      childList: true,
      attributes: true,
      attributeFilter: ["disabled", "tabindex", "aria-disabled"],
    });
    return () => {
      observer.disconnect();
      toggleDescribedBy(describedEl, descriptionId, false);
    };
  });

  function handleOpenChange(next: boolean): void {
    const activeInsideWrapper =
      wrapperEl !== null &&
      document.activeElement instanceof Node &&
      wrapperEl.contains(document.activeElement);
    // Window-return suppression is enforced in forwardFocusIn so mouse hover
    // tooltips still work in unfocused side-by-side desktop windows.
    if (
      effectiveDisabled ||
      (next &&
        (suppressTouchFocus ||
          (activeInsideWrapper &&
            isProgrammaticTooltipFocusSuppressed(document.activeElement))))
    ) {
      open = false;
      return;
    }
    open = next;
  }

  function handlePointerDown(event: PointerEvent, handler: unknown): void {
    if (event.pointerType === "touch") {
      if (!effectiveDisabled && needsWrapperTabindex) {
        clearTouchFocusSuppression();
        touchTap = {
          id: event.pointerId,
          x: event.clientX,
          y: event.clientY,
          moved: false,
          wasOpen: open,
        };
      } else if (!effectiveDisabled && !needsWrapperTabindex) {
        // Mobile browsers dispatch synthetic focusin on enabled buttons AFTER
        // pointerup, when bits-ui has already cleared its pointer-down guard.
        suppressTouchFocus = true;
        scheduleTouchFocusSuppressionClear(600);
      }
    } else {
      clearTouchFocusSuppression();
    }
    if (typeof handler === "function") {
      (handler as (e: PointerEvent) => void)(event);
    }
  }

  function handlePointerMove(event: PointerEvent, handler: unknown): void {
    if (event.pointerType !== "touch") {
      clearTouchFocusSuppression();
    }
    if (touchTap && event.pointerId === touchTap.id) {
      if (Math.hypot(event.clientX - touchTap.x, event.clientY - touchTap.y) > 8) {
        touchTap.moved = true;
      }
    }
    if (typeof handler === "function") {
      (handler as (e: PointerEvent) => void)(event);
    }
  }

  function handlePointerUp(event: PointerEvent, handler: unknown): void {
    if (typeof handler === "function") {
      (handler as (e: PointerEvent) => void)(event);
    }
    if (
      event.pointerType === "touch" &&
      !effectiveDisabled &&
      !needsWrapperTabindex
    ) {
      // Re-arm on release so even slow presses (>= 600ms) suppress the
      // synthetic post-pointerup focusin emitted by mobile browsers.
      suppressTouchFocus = true;
      scheduleTouchFocusSuppressionClear(400);
    }
    if (!touchTap || event.pointerId !== touchTap.id) return;
    const tap = touchTap;
    touchTap = null;
    if (tap.moved || effectiveDisabled || !needsWrapperTabindex) return;
    if (tap.wasOpen) {
      open = false;
      return;
    }
    if (document.activeElement !== wrapperEl) {
      wrapperEl?.focus({ preventScroll: true });
    }
    if (!open) {
      open = true;
    }
  }

  function handlePointerCancel(event: PointerEvent): void {
    if (event.pointerType === "touch") {
      clearTouchFocusSuppression();
    }
    if (touchTap && event.pointerId === touchTap.id) {
      touchTap = null;
    }
  }

  function forwardFocusIn(event: FocusEvent, handler: unknown): void {
    if (
      effectiveDisabled ||
      suppressTouchFocus ||
      isTooltipFocusSuppressed(event.target) ||
      isTooltipFocusSuppressed(document.activeElement)
    ) {
      return;
    }
    if (typeof handler === "function") {
      (handler as (e: FocusEvent) => void)(event);
    }
  }

  function forwardFocusOut(event: FocusEvent, handler: unknown): void {
    const currentTarget = event.currentTarget as HTMLElement | null;
    const relatedTarget = event.relatedTarget as Node | null;
    if (currentTarget && relatedTarget && currentTarget.contains(relatedTarget)) {
      return;
    }
    clearTouchFocusSuppression();
    const target = event.target;
    if (
      relatedTarget === null &&
      target instanceof HTMLElement &&
      currentTarget?.contains(target) &&
      target.matches(DISABLED_CONTROL_SELECTOR)
    ) {
      pendingWrapperFocus = true;
      void tick().then(focusWrapperIfStillDisabled);
    }
    if (typeof handler === "function") {
      (handler as (e: FocusEvent) => void)(event);
    }
  }

  function mergeWrapperStyle(style: unknown): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return "z-index: var(--zavod-z-tooltip);";
    return base.endsWith(";")
      ? `${base} z-index: var(--zavod-z-tooltip);`
      : `${base}; z-index: var(--zavod-z-tooltip);`;
  }
</script>

<BitsTooltip.Provider delayDuration={120} disableHoverableContent={false}>
  <BitsTooltip.Root
    bind:open
    disabled={effectiveDisabled}
    disableCloseOnTriggerClick={needsWrapperTabindex}
    onOpenChange={handleOpenChange}
  >
    <BitsTooltip.Trigger>
      {#snippet child({ props })}
        {@const {
          type: _type,
          tabindex: _tabindex,
          "aria-describedby": _ariaDescribedBy,
          onfocus: triggerOnFocus,
          onblur: triggerOnBlur,
          onpointerdown: triggerOnPointerDown,
          onpointermove: triggerOnPointerMove,
          onpointerup: triggerOnPointerUp,
          ...triggerProps
        } = props}
        <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
        <span
          bind:this={wrapperEl}
          {...triggerProps}
          data-has-disabled-control={hasDisabledControl ? "true" : undefined}
          tabindex={needsWrapperTabindex ? 0 : undefined}
          aria-describedby={!effectiveDisabled && needsWrapperTabindex
            ? descriptionId
            : undefined}
          onpointerdown={(e) => handlePointerDown(e, triggerOnPointerDown)}
          onpointermove={(e) => handlePointerMove(e, triggerOnPointerMove)}
          onpointerup={(e) => handlePointerUp(e, triggerOnPointerUp)}
          onpointercancel={handlePointerCancel}
          onfocusin={(e) => forwardFocusIn(e, triggerOnFocus)}
          onfocusout={(e) => forwardFocusOut(e, triggerOnBlur)}
          class="zavod-tooltip-trigger inline-flex {className}"
        >
          {@render children()}
        </span>
      {/snippet}
    </BitsTooltip.Trigger>
    {#if !effectiveDisabled}
      <BitsTooltip.Portal to={portalTarget}>
        <BitsTooltip.Content
          side={placement}
          sideOffset={6}
          collisionPadding={8}
          avoidCollisions={true}
          role="tooltip"
          style="z-index: var(--zavod-z-tooltip);"
          class="relative z-[var(--zavod-z-tooltip)] max-h-[min(220px,calc(100dvh_-_16px))] max-w-[min(260px,calc(100vw_-_16px))] overflow-y-auto overscroll-contain rounded-md border border-border-default bg-bg-elevated px-2.5 py-1.5 text-xs leading-snug text-text-primary shadow-lg"
        >
          {#snippet child({ wrapperProps, props })}
            <div
              {...wrapperProps}
              style={mergeWrapperStyle(wrapperProps.style)}
            >
              <div {...props}>
                <div class="flex min-w-0 items-center gap-2">
                  <span
                    class="min-w-0 [overflow-wrap:anywhere] {tone === 'amber'
                      ? 'text-[#ffc658]'
                      : ''}"
                  >{text}</span>
                  {#if shortcut}
                    <kbd class="shrink-0 rounded border border-border-subtle bg-bg-panel px-1 py-0.5 font-mono text-[0.625rem] text-text-secondary">
                      {shortcut}
                    </kbd>
                  {/if}
                </div>
                {#if detail}
                  <p class="mt-0.5 min-w-0 whitespace-pre-line [overflow-wrap:anywhere] text-[0.6875rem] text-text-secondary">{detail}</p>
                {/if}
              </div>
            </div>
          {/snippet}
        </BitsTooltip.Content>
      </BitsTooltip.Portal>
    {/if}
  </BitsTooltip.Root>
</BitsTooltip.Provider>
{#if !effectiveDisabled}
  <span id={descriptionId} class="sr-only">{accessibleDescription}</span>
{/if}

<style>
  .zavod-tooltip-trigger[data-has-disabled-control="true"] {
    cursor: not-allowed;
  }
  .zavod-tooltip-trigger :global(:is(button, input, select, textarea):disabled) {
    pointer-events: none;
  }
</style>
