<script lang="ts">
  import { Popover } from "bits-ui";
  import type {
    HarnessQuota,
    NodeInfo,
    QuotaPool,
    QuotaWindow,
  } from "../../gen/client.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    QUOTA_RING_CIRCUMFERENCE,
    QUOTA_RING_CX,
    QUOTA_RING_CY,
    QUOTA_RING_RADIUS,
    QUOTA_RING_STROKE_WIDTH,
    buildQuotaRingModel,
    buildQuotaRingTooltip,
    clampQuotaPercent,
    formatHarnessDisplayName,
    formatPlanTypeBadge,
    formatQuotaPercent,
    formatQuotaResetCountdown,
    formatQuotaWindowLabel,
    getQuotaColor,
    getQuotaTextColor,
    getQuotaTrackColor,
    type QuotaRingModel,
  } from "../../lib/quotas.js";
  import type { QuotasStore } from "../../stores/quotas.svelte.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    quotas: QuotasStore;
    nodes: readonly NodeInfo[];
    nodesById: Readonly<Record<string, NodeInfo>>;
    contextNodeId: string | null;
    isPhone?: boolean;
  }

  let {
    quotas,
    nodes,
    nodesById,
    contextNodeId,
    isPhone = false,
  }: Props = $props();

  const uid = $props.id();
  const popoverId = `${uid}-quota-popover`;

  let popoverOpen = $state(false);
  let selectedNodeId = $state<string | null>(null);
  let ringsGroupEl = $state<HTMLDivElement | null>(null);
  let popoverEl = $state<HTMLDivElement | null>(null);
  let lastTriggerEl: HTMLButtonElement | null = null;
  let nowMs = $state(Date.now());

  const isMultiNode = $derived(nodes.length > 1);
  const contextNode = $derived(
    contextNodeId ? nodesById[contextNodeId] : undefined,
  );
  const contextSnapshot = $derived(
    contextNodeId ? quotas.byNode[contextNodeId] : undefined,
  );

  const rings = $derived.by<QuotaRingModel[]>(() => {
    const harnesses = contextSnapshot?.harnesses ?? [];
    const out: QuotaRingModel[] = [];
    for (const hq of harnesses) {
      const model = buildQuotaRingModel(hq);
      if (model) out.push(model);
    }
    return out;
  });

  const effectiveSelectedNodeId = $derived.by<string | null>(() => {
    if (selectedNodeId && nodesById[selectedNodeId]) {
      return selectedNodeId;
    }
    return contextNodeId;
  });

  const selectedNode = $derived(
    effectiveSelectedNodeId ? nodesById[effectiveSelectedNodeId] : undefined,
  );
  const selectedSnapshot = $derived(
    effectiveSelectedNodeId
      ? quotas.byNode[effectiveSelectedNodeId]
      : undefined,
  );
  const selectedLoading = $derived(
    effectiveSelectedNodeId
      ? Boolean(quotas.loadingByNode[effectiveSelectedNodeId])
      : false,
  );
  const selectedRefreshing = $derived(
    effectiveSelectedNodeId
      ? Boolean(quotas.refreshingByNode[effectiveSelectedNodeId])
      : false,
  );
  const selectedError = $derived(
    effectiveSelectedNodeId
      ? quotas.errorByNode[effectiveSelectedNodeId]
      : undefined,
  );

  // Keep relative countdowns accurate while the popover is open.
  $effect(() => {
    if (!popoverOpen) return;
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 30_000);
    return () => clearInterval(timer);
  });

  // Close if the selected node disappears completely and no nodes remain.
  $effect(() => {
    if (popoverOpen && !effectiveSelectedNodeId) {
      popoverOpen = false;
    }
  });

  function mergeFloatingStyle(
    style: unknown,
    zIndex = "var(--zavod-z-popover-top)",
  ): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return `z-index: ${zIndex};`;
    return base.endsWith(";")
      ? `${base} z-index: ${zIndex};`
      : `${base}; z-index: ${zIndex};`;
  }

  function triggerLiveRefresh(nodeId: string | null): void {
    if (!nodeId) return;
    const node = nodesById[nodeId];
    if (!node || node.state !== "online" || node.supportsQuotas !== true) {
      return;
    }
    void quotas.refresh(nodeId, true);
  }

  function focusPopoverContainer(): void {
    const target = popoverEl ?? document.getElementById(popoverId);
    if (target instanceof HTMLElement && target.isConnected) {
      restoreFocusWithoutTooltip(target);
    }
  }

  function restoreTriggerFocus(): void {
    const preferred = lastTriggerEl;
    const target = preferred?.isConnected
      ? preferred
      : (ringsGroupEl?.querySelector<HTMLButtonElement>("button") ?? null);
    if (target?.isConnected) {
      restoreFocusWithoutTooltip(target);
    }
  }

  function closePopover(): void {
    if (!popoverOpen) return;
    popoverOpen = false;
  }

  function handleRingClick(event: MouseEvent): void {
    const triggerEl = event.currentTarget as HTMLButtonElement | null;
    if (popoverOpen) {
      lastTriggerEl = triggerEl ?? lastTriggerEl;
      closePopover();
      return;
    }
    lastTriggerEl = triggerEl;
    const targetNodeId = contextNodeId;
    selectedNodeId = targetNodeId;
    nowMs = Date.now();
    popoverOpen = true;
    triggerLiveRefresh(targetNodeId);
  }

  function handleSelectNodeTab(nodeId: string): void {
    if (selectedNodeId === nodeId && effectiveSelectedNodeId === nodeId) {
      return;
    }
    selectedNodeId = nodeId;
    nowMs = Date.now();
    triggerLiveRefresh(nodeId);
  }

  function shouldShowPoolTitle(hq: HarnessQuota, pool: QuotaPool): boolean {
    if (hq.pools.length > 1) return true;
    const harnessName = formatHarnessDisplayName(hq.harness).toLowerCase();
    const poolName = pool.name.trim().toLowerCase();
    return Boolean(poolName && poolName !== harnessName);
  }

  function renderWindowFillWidth(w: QuotaWindow): string {
    if (w.disabled === true) return "0%";
    return `${clampQuotaPercent(w.remainingPercent)}%`;
  }
</script>

<div
  bind:this={ringsGroupEl}
  data-testid="quota-rings"
  data-context-node={contextNodeId ?? ""}
  class="flex items-center gap-1"
>
  {#each rings as ring (ring.harness)}
      {@const tooltip = buildQuotaRingTooltip(ring, {
        nodeName: contextNode?.name,
        showNodeName: isMultiNode,
        nowMs,
      })}
      <Tooltip
        text={tooltip.title}
        detail={tooltip.detail}
        placement="top"
        disabled={popoverOpen || isPhone}
      >
        <button
          type="button"
          data-testid="quota-ring-{ring.harness}"
          data-harness={ring.harness}
          data-ring-kind={ring.kind}
          aria-label={tooltip.ariaLabel}
          aria-expanded={popoverOpen}
          aria-controls={popoverId}
          onpointerenter={() => {
            nowMs = Date.now();
          }}
          onfocus={() => {
            nowMs = Date.now();
          }}
          onclick={handleRingClick}
          class="zavod-quota-ring-btn {popoverOpen ? 'is-open' : ''} {isPhone
            ? 'is-phone'
            : ''}"
        >
          <svg
            width="36"
            height="36"
            viewBox="0 0 36 36"
            aria-hidden="true"
            class="block shrink-0"
          >
            {#if ring.kind === "split"}
              <path
                d={ring.upper.trackPath}
                fill="none"
                stroke={ring.upper.trackColor}
                stroke-width={QUOTA_RING_STROKE_WIDTH}
                stroke-linecap="round"
                stroke-dasharray={ring.upper.disabled ? "2.5 3" : undefined}
                data-quota-arc="upper-track"
                data-disabled={ring.upper.disabled ? "true" : undefined}
              />
              {#if ring.upper.fillPath}
                <path
                  d={ring.upper.fillPath}
                  fill="none"
                  stroke={ring.upper.fillColor}
                  stroke-width={QUOTA_RING_STROKE_WIDTH}
                  stroke-linecap="round"
                  data-quota-arc="upper-fill"
                  data-quota-band={ring.upper.band}
                />
              {/if}

              <path
                d={ring.lower.trackPath}
                fill="none"
                stroke={ring.lower.trackColor}
                stroke-width={QUOTA_RING_STROKE_WIDTH}
                stroke-linecap="round"
                stroke-dasharray={ring.lower.disabled ? "2.5 3" : undefined}
                data-quota-arc="lower-track"
                data-disabled={ring.lower.disabled ? "true" : undefined}
              />
              {#if ring.lower.fillPath}
                <path
                  d={ring.lower.fillPath}
                  fill="none"
                  stroke={ring.lower.fillColor}
                  stroke-width={QUOTA_RING_STROKE_WIDTH}
                  stroke-linecap="round"
                  data-quota-arc="lower-fill"
                  data-quota-band={ring.lower.band}
                />
              {/if}
            {:else}
              <circle
                cx={QUOTA_RING_CX}
                cy={QUOTA_RING_CY}
                r={QUOTA_RING_RADIUS}
                fill="none"
                stroke={ring.trackColor}
                stroke-width={QUOTA_RING_STROKE_WIDTH}
                stroke-dasharray={ring.disabled ? "2.5 3" : undefined}
                data-quota-arc="single-track"
                data-disabled={ring.disabled ? "true" : undefined}
              />
              {#if !ring.disabled && ring.remainingFraction > 0}
                <circle
                  cx={QUOTA_RING_CX}
                  cy={QUOTA_RING_CY}
                  r={QUOTA_RING_RADIUS}
                  fill="none"
                  stroke={ring.fillColor}
                  stroke-width={QUOTA_RING_STROKE_WIDTH}
                  stroke-linecap="round"
                  stroke-dasharray={QUOTA_RING_CIRCUMFERENCE}
                  stroke-dashoffset={ring.dashOffset}
                  transform="rotate(-90 {QUOTA_RING_CX} {QUOTA_RING_CY})"
                  data-quota-arc="single-fill"
                  data-quota-band={ring.band}
                />
              {/if}
            {/if}
          </svg>

          <span
            data-quota-icon={ring.harness}
            style:color={ring.iconColor}
            class="pointer-events-none absolute inset-0 flex items-center justify-center"
          >
            <ExecutorIcon harness={ring.harness} size={14} variant="status" />
          </span>
        </button>
      </Tooltip>
    {/each}
</div>

<Popover.Root
  open={popoverOpen}
  onOpenChange={(next) => {
    if (!next) {
      closePopover();
    }
  }}
>
  <Popover.Portal>
    <Popover.Content
      id={popoverId}
      customAnchor={ringsGroupEl}
      side="top"
      align="end"
      sideOffset={8}
      collisionPadding={10}
      avoidCollisions={true}
      trapFocus={true}
      preventScroll={false}
      onOpenAutoFocus={(e) => {
        e.preventDefault();
        focusPopoverContainer();
      }}
      onCloseAutoFocus={(e) => {
        e.preventDefault();
        restoreTriggerFocus();
      }}
      onEscapeKeydown={(e) => {
        e.preventDefault();
        closePopover();
      }}
      onInteractOutside={(e) => {
        const target = e.target;
        if (target instanceof Node && ringsGroupEl?.contains(target)) {
          e.preventDefault();
          return;
        }
        closePopover();
      }}
      style="z-index: var(--zavod-z-popover-top);"
    >
      {#snippet child({ wrapperProps, props })}
        <div
          {...wrapperProps}
          style={mergeFloatingStyle(wrapperProps.style)}
        >
          <div
            {...props}
            bind:this={popoverEl}
            role="dialog"
            aria-label="Квоты подписок"
            data-testid="quota-popover"
            data-selected-node={effectiveSelectedNodeId ?? ""}
            class="zavod-quota-popover"
          >
            <div class="zavod-quota-popover-head">
              <div class="flex min-w-0 items-center gap-2">
                <span class="text-[0.8125rem] font-semibold text-[#ecebe6]">
                  Квоты
                </span>
                {#if !isMultiNode && selectedNode?.name}
                  <span class="truncate text-[0.6875rem] text-[#999992]">
                    {selectedNode.name}
                  </span>
                {/if}
              </div>

              <div class="flex shrink-0 items-center gap-1.5">
                <span
                  role="status"
                  aria-live="polite"
                  data-testid="quota-popover-refreshing"
                  data-refreshing={selectedRefreshing ? "true" : "false"}
                  class="text-[0.6875rem] text-[#999992] transition-opacity duration-150 {selectedRefreshing
                    ? 'opacity-100'
                    : 'pointer-events-none opacity-0'}"
                >
                  {selectedRefreshing ? "Обновление…" : ""}
                </span>

                <button
                  type="button"
                  data-testid="quota-popover-close-btn"
                  aria-label="Закрыть квоты"
                  onclick={() => closePopover()}
                  class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-[#999992] transition-colors hover:bg-[rgba(240,236,224,0.06)] hover:text-[#ecebe6] focus-visible:outline-2 focus-visible:outline-focus-ring"
                >
                  <Icon name="x" size={14} />
                </button>
              </div>
            </div>

            {#if isMultiNode}
              <div
                data-testid="quota-popover-nodes"
                data-horizontal-scroll
                class="zavod-quota-node-tabs"
              >
                {#each nodes as node (node.nodeId)}
                  {@const active = node.nodeId === effectiveSelectedNodeId}
                  <button
                    type="button"
                    data-testid="quota-node-tab-{node.nodeId}"
                    aria-pressed={active}
                    onclick={() => handleSelectNodeTab(node.nodeId)}
                    class="zavod-quota-node-pill {active ? 'is-active' : ''}"
                  >
                    <span
                      aria-hidden="true"
                      class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                        ? 'bg-[#4fd69c]'
                        : 'bg-[#5a5852]'}"
                    ></span>
                    <span class="truncate">{node.name}</span>
                  </button>
                {/each}
              </div>
            {/if}

            <div class="zavod-quota-popover-body">
              {#if !selectedNode}
                <p
                  data-testid="quota-popover-empty"
                  class="py-3 text-center text-xs text-[#999992]"
                >
                  Узел не выбран.
                </p>
              {:else if selectedNode.supportsQuotas !== true}
                <p
                  data-testid="quota-popover-unsupported"
                  class="py-3 text-xs leading-relaxed text-[#999992]"
                >
                  Узел «{selectedNode.name}» не поддерживает просмотр квот. Обновите ZAVOD на этом узле.
                </p>
              {:else if selectedNode.state !== "online" && !selectedSnapshot}
                <p
                  data-testid="quota-popover-offline"
                  class="py-3 text-xs leading-relaxed text-[#999992]"
                >
                  Узел «{selectedNode.name}» сейчас не в сети.
                </p>
              {:else if selectedLoading && !selectedSnapshot}
                <p
                  data-testid="quota-popover-loading"
                  class="py-3 text-xs text-[#999992]"
                >
                  Загрузка квот…
                </p>
              {:else if selectedError && !selectedSnapshot}
                <p
                  data-testid="quota-popover-error"
                  role="alert"
                  class="py-2 text-xs leading-relaxed text-[#ff766e]"
                >
                  {selectedError}
                </p>
              {:else if selectedSnapshot}
                {#if selectedNode.state !== "online"}
                  <div
                    data-testid="quota-popover-stale-offline"
                    class="mb-2.5 rounded-md border border-[rgba(240,236,224,0.08)] bg-[rgba(240,236,224,0.03)] px-2.5 py-1.5 text-[0.6875rem] text-[#999992]"
                  >
                    Узел не в сети — показаны последние сохранённые данные.
                  </div>
                {:else if selectedError}
                  <div
                    data-testid="quota-popover-refresh-error"
                    role="alert"
                    class="mb-2.5 rounded-md border border-[#ff766e]/25 bg-[#ff766e]/10 px-2.5 py-1.5 text-[0.6875rem] text-[#ff766e]"
                  >
                    Не удалось обновить: {selectedError}
                  </div>
                {/if}

                {#if selectedSnapshot.harnesses.length === 0}
                  <p
                    data-testid="quota-popover-empty"
                    class="py-3 text-xs text-[#999992]"
                  >
                    На этом узле нет исполнителей с подписочными квотами.
                  </p>
                {:else}
                  <div class="flex flex-col divide-y divide-[rgba(240,236,224,0.07)]">
                    {#each selectedSnapshot.harnesses as hq (hq.harness)}
                      {@const planBadge = formatPlanTypeBadge(hq.planType)}
                      <section
                        data-testid="quota-harness-{hq.harness}"
                        class="py-2.5 first:pt-0.5 last:pb-0.5"
                      >
                        <div class="flex items-center justify-between gap-2">
                          <div class="flex min-w-0 items-center gap-2">
                            <ExecutorIcon
                              harness={hq.harness}
                              size={14}
                              variant="color"
                            />
                            <span class="truncate text-[0.8125rem] font-semibold text-[#ecebe6]">
                              {formatHarnessDisplayName(hq.harness)}
                            </span>
                          </div>
                          {#if planBadge}
                            <span
                              data-testid="quota-plan-{hq.harness}"
                              class="shrink-0 rounded bg-[rgba(240,236,224,0.07)] px-1.5 py-0.5 text-[0.625rem] font-medium tracking-wide text-[#bdbeb8] uppercase"
                            >
                              {planBadge}
                            </span>
                          {/if}
                        </div>

                        {#if hq.status === "unavailable"}
                          <p class="mt-1.5 text-[0.75rem] text-[#999992]">
                            CLI не найден на узле
                          </p>
                        {:else if hq.status === "unauthenticated"}
                          <p class="mt-1.5 text-[0.75rem] text-[#999992]">
                            Требуется авторизация
                          </p>
                        {:else if hq.status === "error"}
                          <p class="mt-1.5 text-[0.75rem] text-[#ff766e]">
                            {hq.error || "Не удалось получить квоту"}
                          </p>
                        {:else if hq.pools.length === 0}
                          <p class="mt-1.5 text-[0.75rem] text-[#999992]">
                            Нет данных о лимитах подписки
                          </p>
                        {:else}
                          <div class="mt-2 flex flex-col gap-2.5">
                            {#each hq.pools as pool (pool.id)}
                              <div
                                data-testid="quota-pool-{hq.harness}-{pool.id}"
                                data-primary={pool.isPrimary ? "true" : "false"}
                                class="flex flex-col gap-1.5"
                              >
                                {#if shouldShowPoolTitle(hq, pool)}
                                  <div class="text-[0.71875rem] font-medium text-[#bdbeb8]">
                                    {pool.name}
                                  </div>
                                {/if}

                                {#each pool.windows as win, winIdx (`${pool.id}-${win.kind}-${winIdx}`)}
                                  {@const disabled = win.disabled === true}
                                  {@const countdown = disabled
                                    ? null
                                    : formatQuotaResetCountdown(win.resetAt, nowMs)}
                                  {@const trackColor = getQuotaTrackColor(win)}
                                  {@const barColor = getQuotaColor(win.usedPercent)}
                                  {@const textColor = getQuotaTextColor(win.usedPercent)}
                                  <div
                                    data-testid="quota-window-{hq.harness}-{pool.id}-{win.kind}"
                                    data-disabled={disabled ? "true" : "false"}
                                    class="flex flex-col gap-1"
                                  >
                                    <div class="flex items-baseline justify-between gap-2">
                                      <span class="text-[0.71875rem] text-[#999992]">
                                        {formatQuotaWindowLabel(win)}
                                      </span>
                                      <div class="flex items-baseline gap-2">
                                        {#if disabled}
                                          <span
                                            data-testid="quota-window-disabled-label"
                                            class="text-[0.6875rem] text-[#999992]"
                                          >
                                            не применяется
                                          </span>
                                        {:else}
                                          {#if countdown}
                                            <span class="text-[0.6875rem] tabular-nums text-[#999992]">
                                              {countdown}
                                            </span>
                                          {/if}
                                          <span
                                            style:color={textColor}
                                            class="text-[0.75rem] font-semibold tabular-nums"
                                          >
                                            {formatQuotaPercent(win.remainingPercent)}
                                          </span>
                                        {/if}
                                      </div>
                                    </div>

                                    <div
                                      aria-hidden="true"
                                      style:background-color={disabled
                                        ? "transparent"
                                        : trackColor}
                                      class="h-1 w-full overflow-hidden rounded-full {disabled
                                        ? 'border border-dashed border-[rgba(240,236,224,0.16)]'
                                        : ''}"
                                    >
                                      {#if !disabled && clampQuotaPercent(win.remainingPercent) > 0}
                                        <div
                                          style:width={renderWindowFillWidth(win)}
                                          style:background-color={barColor}
                                          class="h-full rounded-full transition-[width] duration-200 ease-out"
                                        ></div>
                                      {/if}
                                    </div>
                                  </div>
                                {/each}
                              </div>
                            {/each}
                          </div>
                        {/if}
                      </section>
                    {/each}
                  </div>
                {/if}
              {/if}
            </div>
          </div>
        </div>
      {/snippet}
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>

<style>
  .zavod-quota-ring-btn {
    position: relative;
    display: inline-flex;
    width: 38px;
    height: 38px;
    align-items: center;
    justify-content: center;
    border: 0;
    border-radius: 9999px;
    background: transparent;
    padding: 0;
    cursor: pointer;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-quota-ring-btn.is-phone {
    width: 44px;
    height: 44px;
    min-width: 44px;
    min-height: 44px;
  }

  .zavod-quota-ring-btn:hover,
  .zavod-quota-ring-btn.is-open {
    background: var(--zavod-bg-hover, rgba(240, 236, 224, 0.035));
  }

  .zavod-quota-ring-btn:active {
    transform: scale(0.96);
  }

  .zavod-quota-ring-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .zavod-quota-popover {
    width: min(312px, calc(100vw - 16px));
    max-height: min(460px, calc(100dvh - 84px));
    display: flex;
    flex-direction: column;
    overflow: hidden;
    border-radius: 12px;
    background: #181816;
    border: 1px solid rgba(240, 236, 224, 0.11);
    box-shadow: 0 12px 32px rgba(0, 0, 0, 0.5);
    color: var(--chalk, #ecebe6);
    font-family: var(--sans, system-ui, sans-serif);
    transform-origin: bottom right;
  }

  .zavod-quota-popover:focus,
  .zavod-quota-popover:focus-visible {
    outline: none;
  }

  .zavod-quota-popover-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-shrink: 0;
    padding: 10px 10px 8px 14px;
    border-bottom: 1px solid rgba(240, 236, 224, 0.07);
  }

  .zavod-quota-node-tabs {
    display: flex;
    align-items: center;
    gap: 4px;
    overflow-x: auto;
    overscroll-behavior-x: contain;
    flex-shrink: 0;
    padding: 8px 12px;
    border-bottom: 1px solid rgba(240, 236, 224, 0.07);
  }

  .zavod-quota-node-pill {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    max-width: 140px;
    min-height: 26px;
    padding: 0 9px;
    border: 1px solid transparent;
    border-radius: 9999px;
    background: transparent;
    color: #999992;
    font-size: 0.71875rem;
    font-weight: 500;
    cursor: pointer;
    flex-shrink: 0;
    transition:
      background-color 140ms ease,
      color 140ms ease,
      border-color 140ms ease;
  }

  .zavod-quota-node-pill:hover {
    background: rgba(240, 236, 224, 0.05);
    color: #ecebe6;
  }

  .zavod-quota-node-pill.is-active {
    background: rgba(240, 236, 224, 0.09);
    border-color: rgba(240, 236, 224, 0.13);
    color: #ecebe6;
  }

  .zavod-quota-node-pill:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -1px;
  }

  .zavod-quota-popover-body {
    min-height: 0;
    flex: 1;
    overflow-y: auto;
    overscroll-behavior: contain;
    padding: 10px 14px 12px;
  }

  @media (prefers-reduced-motion: no-preference) {
    .zavod-quota-popover {
      animation: zavod-quota-pop-in 160ms cubic-bezier(0.23, 1, 0.32, 1) both;
    }
  }

  @keyframes zavod-quota-pop-in {
    from {
      opacity: 0;
      transform: scale(0.95) translateY(4px);
    }
    to {
      opacity: 1;
      transform: scale(1) translateY(0);
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-quota-ring-btn,
    .zavod-quota-node-pill {
      transition: none;
    }
    .zavod-quota-ring-btn:active {
      transform: none;
    }
  }
</style>
