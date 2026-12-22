<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { Capabilities, NodeInfo, Schemas } from "../../gen/client.js";
  import {
    collectChildOutcomes,
    resolveChildRunSummary,
  } from "../../lib/childVerdict.js";
  import type { DiffMode } from "../../lib/diffFiles.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { KnownProjectsCatalog } from "../../lib/knownProjectsCatalog.svelte.js";
  import {
    formatCostUsd,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
  import {
    applyWorkspaceChangesOpen,
    prefetchWorkspaceChanges,
    type InspectorStore,
  } from "../../stores/inspector.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import SubagentTab from "./SubagentTab.svelte";
  import UsageTab from "./UsageTab.svelte";
  import WorkspaceTab from "./WorkspaceTab.svelte";

  type FloatingPopoverKind = "agents" | "usage" | null;
  type AgentsDockStatus = "active" | "error" | "idle";

  const RING_RADIUS = 18;
  const RING_CIRCUMFERENCE = 2 * Math.PI * RING_RADIUS;

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    projectCatalog?: KnownProjectsCatalog;
    capabilities?: readonly Capabilities[];
    getNode?: (nodeId: string) => NodeInfo | undefined;
    getNodeDisplayName?: (node: NodeInfo) => string;
    nodeDisplayName?: string;
    writeDisabledReason: string | null;
    sessionChangeRequests?: readonly Schemas["ChangeRequest"][];
    suppressEscape?: boolean;
    onInspectSubagent: (streamId: string, returnEl?: HTMLElement | null) => void;
    onOpenChanges: () => void;
    onJumpToPlanEntry?: (entryId: string, stepTitle: string) => void;
    onOpenForgeSettings?: (nodeId: string) => void;
  }

  let {
    session,
    inspector,
    projectCatalog,
    capabilities,
    getNode,
    getNodeDisplayName,
    nodeDisplayName = "",
    writeDisabledReason,
    sessionChangeRequests,
    suppressEscape = false,
    onInspectSubagent,
    onOpenChanges,
    onJumpToPlanEntry,
    onOpenForgeSettings,
  }: Props = $props();

  const uid = $props.id();
  const agentsPopoverId = `${uid}-floating-agents-popover`;
  const usagePopoverId = `${uid}-floating-usage-popover`;

  let openPopover = $state<FloatingPopoverKind>(null);
  let popoverEl = $state<HTMLDivElement | null>(null);
  let dockEl = $state<HTMLDivElement | null>(null);
  let agentsBtnEl = $state<HTMLButtonElement | null>(null);
  let usageBtnEl = $state<HTMLButtonElement | null>(null);
  let popoverTriggerEl: HTMLElement | null = null;

  const isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const subagentCount = $derived(session.subagentStreams.length);

  const agentsStatus = $derived.by<AgentsDockStatus>(() => {
    const streams = session.subagentStreams;
    if (streams.length === 0) return "idle";
    if (!isStale && streams.some((s) => s.status === "running")) {
      return "active";
    }
    const useCached = typeof session.resolveChildSummary === "function";
    const outcomes = useCached
      ? null
      : (session.childOutcomesMap ??
        collectChildOutcomes(
          session.childOutcomeEvents ?? session.events,
          session.activeSessionId ?? undefined,
        ));
    for (const stream of streams) {
      const summary = useCached
        ? session.resolveChildSummary(stream, isStale)
        : resolveChildRunSummary(stream, session.events, session.streams, {
            ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
            isStale,
            childOutcomes: outcomes ?? undefined,
          });
      if (
        summary.latestOutcome.verdict === "FAIL" ||
        summary.latestOutcome.state === "failed"
      ) {
        return "error";
      }
    }
    return "idle";
  });

  const activeSubagentCount = $derived(
    isStale
      ? 0
      : session.subagentStreams.filter((s) => s.status === "running").length,
  );

  const agentsAriaLabel = $derived(
    activeSubagentCount > 0
      ? `Агенты: ${subagentCount}, активных ${activeSubagentCount}`
      : `Агенты: ${subagentCount}`,
  );

  const usageSummary = $derived(
    projectSessionUsage(
      session.usageTurnEvents ?? session.events,
      session.streams,
      session.rootStream?.id ?? null,
      {
        ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
        isStale,
      },
    ),
  );

  const usageContext = $derived(usageSummary.context);
  const usageCostLabel = $derived(
    usageSummary.root ? formatCostUsd(usageSummary.root.costUsd) : null,
  );
  const usageStale = $derived(isStale || Boolean(usageContext?.isStale));

  function formatCompactTokens(n: number): string {
    if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
    if (n >= 1e4) return `${Math.round(n / 1e3)}k`;
    if (n >= 1e3) return `${(n / 1e3).toFixed(1)}k`;
    return String(Math.round(n));
  }

  function ringStrokeColor(band: ContextBand): string {
    switch (band) {
      case "normal":
        return "#b0aea6";
      case "warning":
        return "var(--zavod-status-warning)";
      case "danger":
        return "var(--zavod-status-danger)";
    }
  }

  const ringPercentText = $derived(
    usageContext
      ? `${usageContext.isEstimated ? "≈" : ""}${Math.round(usageContext.rawPercent)}%`
      : "—",
  );

  const ringDashOffset = $derived(
    usageContext
      ? RING_CIRCUMFERENCE * (1 - usageContext.barPercent / 100)
      : RING_CIRCUMFERENCE,
  );

  const usageTooltipText = $derived(
    usageContext
      ? `Контекст ${usageContext.isEstimated ? "≈" : ""}${usageContext.percentLabel.replace(".", ",")} · ${usageContext.isEstimated ? "≈" : ""}${formatCompactTokens(usageContext.used)} из ${formatCompactTokens(usageContext.limit)}`
      : "Ресурсы сессии",
  );

  const usageTooltipDetail = $derived.by(() => {
    const parts: string[] = [];
    if (usageCostLabel) parts.push(usageCostLabel);
    if (!usageContext) parts.push("Лимит контекста неизвестен");
    if (usageContext?.isCompacting) parts.push("сжимается контекст");
    if (usageContext?.isEstimated) parts.push("оценка после сжатия");
    if (usageStale) parts.push("данные могут быть устаревшими");
    return parts.length > 0 ? parts.join(" · ") : undefined;
  });

  const usageAriaLabel = $derived(
    usageCostLabel
      ? `${usageTooltipText}, ${usageCostLabel}`
      : usageTooltipText,
  );

  const showDock = $derived(subagentCount > 0 || usageSummary.hasAnyData);

  // Close transient popovers on session switch or when underlying data disappears.
  $effect(() => {
    void session.activeNodeId;
    void session.activeSessionId;
    void session.openGeneration;
    untrack(() => {
      openPopover = null;
      popoverTriggerEl = null;
    });
  });

  $effect(() => {
    if (openPopover === "agents" && subagentCount === 0) {
      openPopover = null;
    } else if (openPopover === "usage" && !usageSummary.hasAnyData) {
      openPopover = null;
    }
  });

  $effect(() => {
    if (suppressEscape && openPopover !== null) {
      openPopover = null;
      popoverTriggerEl = null;
    }
  });

  function resolveRestoreTarget(kind: Exclude<FloatingPopoverKind, null>): HTMLElement | null {
    if (popoverTriggerEl?.isConnected) return popoverTriggerEl;
    return kind === "agents" ? agentsBtnEl : usageBtnEl;
  }

  function closePopover(restoreFocus: boolean): void {
    const closing = openPopover;
    if (!closing) return;
    const target = restoreFocus ? resolveRestoreTarget(closing) : null;
    openPopover = null;
    popoverTriggerEl = null;
    if (restoreFocus && target) {
      void tick().then(() => {
        if (target.isConnected) {
          restoreFocusWithoutTooltip(target);
        }
      });
    }
  }

  export function closeTransientPopover(): void {
    closePopover(false);
  }

  function togglePopover(
    kind: Exclude<FloatingPopoverKind, null>,
    triggerEl?: HTMLElement | null,
  ): void {
    if (openPopover === kind) {
      closePopover(false);
      return;
    }
    popoverTriggerEl = triggerEl ?? (kind === "agents" ? agentsBtnEl : usageBtnEl);
    openPopover = kind;
    void tick().then(() => {
      if (openPopover === kind && popoverEl?.isConnected) {
        restoreFocusWithoutTooltip(popoverEl);
      }
    });
  }

  $effect(() => {
    if (openPopover === null || typeof window === "undefined") return;

    const handleKeydown = (event: KeyboardEvent): void => {
      if (suppressEscape) return;
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        closePopover(true);
      }
    };

    const handlePointerDown = (event: PointerEvent): void => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (popoverEl?.contains(target) || dockEl?.contains(target)) return;
      if (
        target instanceof Element &&
        (target.closest('[data-testid="work-all-agents-btn"]') ||
          target.closest("[data-bits-tooltip-content]"))
      ) {
        return;
      }
      const clickedInteractive =
        target instanceof Element &&
        target.closest(
          'button, a[href], input, textarea, select, [role="button"], [tabindex]:not([tabindex="-1"])',
        ) !== null;
      closePopover(!clickedInteractive);
    };

    window.addEventListener("keydown", handleKeydown, true);
    window.addEventListener("pointerdown", handlePointerDown, true);
    return () => {
      window.removeEventListener("keydown", handleKeydown, true);
      window.removeEventListener("pointerdown", handlePointerDown, true);
    };
  });

  function handlePrefetchChanges(projectName?: string, preferredMode?: DiffMode): void {
    prefetchWorkspaceChanges(session, inspector, projectName, preferredMode);
  }

  function handleOpenChanges(projectName?: string, preferredMode?: DiffMode): void {
    closePopover(false);
    applyWorkspaceChangesOpen(session, inspector, projectName, preferredMode);
    onOpenChanges();
  }

  function handleSelectSubagentFromPopover(streamId: string): void {
    const returnTarget = resolveRestoreTarget("agents");
    closePopover(false);
    onInspectSubagent(streamId, returnTarget);
  }
</script>

<aside
  id="zavod-details"
  data-testid="floating-details"
  aria-label="Детали сессии"
  class="zavod-floating-details pointer-events-none absolute inset-0 z-[var(--zavod-z-pinned)] overflow-hidden"
>
  <div
    data-testid="floating-cards-rail"
    class="zavod-floating-rail pointer-events-auto"
  >
    <WorkspaceTab
      {session}
      {inspector}
      {projectCatalog}
      {capabilities}
      {getNode}
      {getNodeDisplayName}
      {nodeDisplayName}
      {writeDisabledReason}
      floating={true}
      totalSubagentCount={subagentCount}
      active={true}
      {sessionChangeRequests}
      onInspectSubagent={(id) => {
        closePopover(false);
        onInspectSubagent(id);
      }}
      onOpenAllAgents={(triggerEl) => togglePopover("agents", triggerEl)}
      onOpenChanges={handleOpenChanges}
      onPrefetchChanges={handlePrefetchChanges}
      {onJumpToPlanEntry}
      {onOpenForgeSettings}
    />
  </div>

  {#if showDock}
    <div
      bind:this={dockEl}
      data-testid="floating-dock"
      class="zavod-floating-dock pointer-events-auto"
    >
      {#if subagentCount > 0}
        <button
          bind:this={agentsBtnEl}
          type="button"
          data-testid="floating-agents-btn"
          data-agents-status={agentsStatus}
          aria-label={agentsAriaLabel}
          aria-expanded={openPopover === "agents"}
          aria-controls={agentsPopoverId}
          onclick={() => togglePopover("agents", agentsBtnEl)}
          class="zavod-dock-pill {openPopover === 'agents' ? 'is-open' : ''}"
        >
          <span
            data-testid="floating-agents-dot"
            data-status={agentsStatus}
            aria-hidden="true"
            class="zavod-dock-dot"
          ></span>
          <span class="text-xs font-medium text-text-primary">Агенты</span>
          <span
            data-testid="floating-agents-count"
            class="text-xs tabular-nums text-text-secondary"
          >
            {subagentCount}
          </span>
        </button>
      {/if}

      {#if usageSummary.hasAnyData}
        <Tooltip
          text={usageTooltipText}
          detail={usageTooltipDetail}
          placement="left"
        >
          <button
            bind:this={usageBtnEl}
            type="button"
            data-testid="floating-usage-btn"
            data-context-known={usageContext ? "true" : "false"}
            data-context-band={usageContext?.band ?? undefined}
            data-context-stale={usageStale ? "true" : "false"}
            data-context-compacting={usageContext?.isCompacting ? "true" : undefined}
            data-context-estimated={usageContext?.isEstimated ? "true" : undefined}
            aria-label={usageAriaLabel}
            aria-expanded={openPopover === "usage"}
            aria-controls={usagePopoverId}
            onclick={() => togglePopover("usage", usageBtnEl)}
            class="zavod-dock-ring {openPopover === 'usage' ? 'is-open' : ''} {usageStale
              ? 'is-stale'
              : ''} {usageContext?.isCompacting ? 'is-compacting' : ''}"
          >
            <svg
              viewBox="0 0 44 44"
              width="44"
              height="44"
              aria-hidden="true"
              class="pointer-events-none absolute inset-0"
            >
              {#if usageContext}
                <circle
                  cx="22"
                  cy="22"
                  r={RING_RADIUS}
                  fill="none"
                  stroke="rgba(240, 236, 224, 0.11)"
                  stroke-width="2.75"
                />
                {#if usageContext.barPercent > 0}
                  <circle
                    data-testid="floating-usage-arc"
                    data-context-band={usageContext.band}
                    class="zavod-dock-ring-arc"
                    cx="22"
                    cy="22"
                    r={RING_RADIUS}
                    fill="none"
                    stroke={ringStrokeColor(usageContext.band)}
                    stroke-width="2.75"
                    stroke-linecap="round"
                    stroke-dasharray={RING_CIRCUMFERENCE}
                    stroke-dashoffset={ringDashOffset}
                    transform="rotate(-90 22 22)"
                  />
                {/if}
              {:else}
                <circle
                  data-testid="floating-usage-dashed-track"
                  cx="22"
                  cy="22"
                  r={RING_RADIUS}
                  fill="none"
                  stroke="rgba(240, 236, 224, 0.28)"
                  stroke-width="2.75"
                  stroke-dasharray="3 3"
                />
              {/if}
            </svg>
            <span
              data-testid="floating-usage-percent"
              class="relative z-[var(--zavod-z-pinned)] text-[0.625rem] leading-none font-semibold tabular-nums {usageContext?.band ===
              'danger'
                ? 'text-status-danger-text'
                : usageContext
                  ? 'text-text-primary'
                  : 'text-text-muted'}"
            >
              {ringPercentText}
            </span>
          </button>
        </Tooltip>
      {/if}
    </div>
  {/if}

  {#if openPopover === "agents"}
    <div
      bind:this={popoverEl}
      id={agentsPopoverId}
      data-testid="floating-agents-popover"
      role="dialog"
      tabindex="-1"
      aria-label="Все агенты"
      class="zavod-floating-popover pointer-events-auto"
    >
      <div class="zavod-floating-popover-head">
        <div class="flex items-center gap-2">
          <span class="text-[0.8125rem] leading-[1.21875rem] font-semibold text-text-primary">
            Все агенты
          </span>
          <span class="text-xs tabular-nums text-text-muted">{subagentCount}</span>
        </div>
        <button
          type="button"
          data-testid="floating-popover-close-btn"
          aria-label="Закрыть список агентов"
          onclick={() => closePopover(true)}
          class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary"
        >
          <Icon name="x" size={14} />
        </button>
      </div>
      <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <SubagentTab
          {session}
          {capabilities}
          {getNode}
          {getNodeDisplayName}
          active={openPopover === "agents"}
          listOnly={true}
          onSelectRun={handleSelectSubagentFromPopover}
        />
      </div>
    </div>
  {:else if openPopover === "usage"}
    <div
      bind:this={popoverEl}
      id={usagePopoverId}
      data-testid="floating-usage-popover"
      role="dialog"
      tabindex="-1"
      aria-label="Ресурсы"
      class="zavod-floating-popover pointer-events-auto"
    >
      <div class="zavod-floating-popover-head">
        <span class="text-[0.8125rem] leading-[1.21875rem] font-semibold text-text-primary">
          Ресурсы
        </span>
        <button
          type="button"
          data-testid="floating-popover-close-btn"
          aria-label="Закрыть ресурсы"
          onclick={() => closePopover(true)}
          class="inline-flex h-7 w-7 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary"
        >
          <Icon name="x" size={14} />
        </button>
      </div>
      <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain pt-2">
        <UsageTab {session} active={openPopover === "usage"} />
      </div>
    </div>
  {/if}
</aside>

<style>
  .zavod-floating-rail {
    position: absolute;
    top: calc(var(--zavod-header-height, 50px) + 8px);
    right: 4px;
    width: 300px;
    max-height: calc(100% - var(--zavod-header-height, 50px) - 84px);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .zavod-floating-dock {
    position: absolute;
    right: 12px;
    bottom: 12px;
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .zavod-dock-pill {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    min-height: 44px;
    padding: 0 14px;
    border-radius: 9999px;
    background: var(--zavod-bg-surface);
    border: 1px solid var(--zavod-border-default);
    box-shadow: var(--zavod-shadow-card);
    cursor: pointer;
    transition:
      background-color 140ms ease,
      border-color 140ms ease,
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-dock-pill:hover,
  .zavod-dock-pill.is-open {
    background: var(--zavod-bg-elevated);
    border-color: var(--zavod-border-strong);
  }

  .zavod-dock-pill:active {
    transform: scale(0.97);
  }

  .zavod-dock-dot {
    width: 7px;
    height: 7px;
    border-radius: 9999px;
    flex-shrink: 0;
    background: var(--zavod-text-muted);
  }

  .zavod-dock-dot[data-status="active"] {
    background: var(--zavod-status-running);
  }

  .zavod-dock-dot[data-status="error"] {
    background: var(--zavod-status-danger);
  }

  .zavod-dock-ring {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 44px;
    height: 44px;
    padding: 0;
    border-radius: 9999px;
    background: var(--zavod-bg-surface);
    border: 1px solid var(--zavod-border-default);
    box-shadow: var(--zavod-shadow-card);
    cursor: pointer;
    transition:
      background-color 140ms ease,
      border-color 140ms ease,
      opacity 140ms ease,
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-dock-ring:hover,
  .zavod-dock-ring.is-open {
    background: var(--zavod-bg-elevated);
    border-color: var(--zavod-border-strong);
  }

  .zavod-dock-ring:active {
    transform: scale(0.97);
  }

  .zavod-dock-ring.is-stale {
    opacity: 0.65;
  }

  .zavod-dock-ring-arc {
    transition:
      stroke-dashoffset 280ms cubic-bezier(0.23, 1, 0.32, 1),
      stroke 200ms ease;
  }

  .zavod-floating-popover {
    position: absolute;
    right: 12px;
    bottom: 64px;
    width: 300px;
    max-width: calc(100% - 24px);
    max-height: min(460px, calc(100dvh - 140px));
    display: flex;
    flex-direction: column;
    overflow: hidden;
    border-radius: var(--zavod-radius-lg);
    background: var(--zavod-bg-surface);
    border: 1px solid var(--zavod-border-default);
    box-shadow: var(--zavod-shadow-popover);
    transform-origin: bottom right;
  }

  .zavod-floating-popover:focus,
  .zavod-floating-popover:focus-visible {
    outline: none;
  }

  .zavod-floating-popover-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-shrink: 0;
    padding: 10px 10px 8px 14px;
    border-bottom: 1px solid var(--zavod-border-subtle);
  }

  @media (prefers-reduced-motion: no-preference) {
    .zavod-floating-rail,
    .zavod-floating-dock {
      animation: zavod-floating-enter 160ms ease-out both;
    }
    .zavod-floating-popover {
      animation: zavod-floating-pop-in 160ms cubic-bezier(0.23, 1, 0.32, 1) both;
    }
    .zavod-dock-ring.is-compacting .zavod-dock-ring-arc {
      animation: zavod-ring-compacting 1.4s ease-in-out infinite;
    }
  }

  @keyframes zavod-floating-enter {
    from {
      opacity: 0;
    }
    to {
      opacity: 1;
    }
  }

  @keyframes zavod-ring-compacting {
    0%,
    100% {
      opacity: 1;
    }
    50% {
      opacity: 0.38;
    }
  }

  @keyframes zavod-floating-pop-in {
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
    .zavod-dock-pill,
    .zavod-dock-ring,
    .zavod-dock-ring-arc {
      transition: none;
    }
    .zavod-dock-pill:active,
    .zavod-dock-ring:active {
      transform: none;
    }
  }
</style>
