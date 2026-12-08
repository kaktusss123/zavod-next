<script lang="ts">
  import { Tooltip as BitsTooltip } from "bits-ui";
  import type {
    NodeInfo,
    ProjectRef,
    SessionSummary,
    Stream,
  } from "../../gen/client.js";
  import {
    getArchiveBlockReason,
    isLegacyNodeSession,
    isLegacyPinnedInMain,
  } from "../../lib/archivePolicy.js";
  import {
    classifySessionTone,
    computeActivityBars,
    describeSessionState,
    formatProjectSummary,
    formatSyncAge,
    formatTooltipProjects,
    getNodeSummaryFreshness,
    sessionAddressKey,
  } from "../../lib/sessionList.js";
  import type { ScopedArchiveError } from "../../stores/archive.svelte.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ArchiveErrorAlert from "./ArchiveErrorAlert.svelte";

  interface Props {
    item: SessionSummary;
    node?: NodeInfo;
    isLocalNode: boolean;
    active: boolean;
    wsConnected: boolean;
    summarySynced: boolean;
    isPhone: boolean;
    openSessionStreams: readonly Stream[] | null;
    openSessionProjects: readonly ProjectRef[] | null;
    lastSyncedAt?: number;
    nowMs: number;
    inFlight: boolean;
    reconciling: boolean;
    error?: ScopedArchiveError;
    onSelect: (nodeId: string, sessionId: string) => void;
    onArchive: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onRestore: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onDismissError: (nodeId: string, sessionId: string) => void;
  }

  let {
    item,
    node,
    isLocalNode,
    active,
    wsConnected,
    summarySynced,
    isPhone,
    openSessionStreams,
    openSessionProjects,
    lastSyncedAt,
    nowMs,
    inFlight,
    reconciling,
    error,
    onSelect,
    onArchive,
    onRestore,
    onDismissError,
  }: Props = $props();

  const nodeOnline = $derived(node?.state === "online");
  const freshness = $derived(
    getNodeSummaryFreshness({ wsConnected, nodeOnline, summarySynced }),
  );
  const stale = $derived(freshness !== "fresh");
  const tone = $derived(classifySessionTone(item));
  const stateLabel = $derived(describeSessionState(item, freshness));
  const project = $derived(formatProjectSummary(item));
  const tooltipProjects = $derived(
    formatTooltipProjects(item, openSessionProjects),
  );
  const lastSyncAge = $derived(
    stale ? formatSyncAge(lastSyncedAt, nowMs) : null,
  );
  const legacyNode = $derived(isLegacyNodeSession(item));
  const legacyPinned = $derived(isLegacyPinnedInMain(item));
  const legacyPinnedByQueue = $derived(
    legacyPinned && !item.queuePaused && item.queuedCount > 0,
  );
  const isArchived = $derived(Boolean(item.archivedAt));
  const addressKey = $derived(sessionAddressKey(item.nodeId, item.id));

  const activityBars = $derived(
    computeActivityBars(item, openSessionStreams, stale),
  );

  function sanitizeResultPreview(raw: string): string {
    return raw
      .replace(/!?\[([^\]]+)\]\((?:[^()\s]+|\([^()]*\))*\)/g, "$1")
      .replace(/\[([^\]]+)\]\[[^\]]*\]/g, "$1")
      .replace(/```[^\n]*\n?([\s\S]*?)```/g, "$1")
      .replace(/`([^`]+)`/g, "$1")
      .replace(/(\*\*|__|~~)(.*?)\1/g, "$2")
      .replace(/^\s*(?:#{1,6}\s+|>\s*|[-*+]\s+)/gm, "")
      .replace(/\s+/g, " ")
      .trim();
  }

  function sanitizeTooltipPreview(raw: string): string {
    return raw
      .replace(/!?\[([^\]]+)\]\((?:[^()\s]+|\([^()]*\))*\)/g, "$1")
      .replace(/\[([^\]]+)\]\[[^\]]*\]/g, "$1")
      .replace(/```[^\n]*\n?([\s\S]*?)```/g, "$1")
      .replace(/`([^`]+)`/g, "$1")
      .replace(/(\*\*|__|~~)(.*?)\1/g, "$2")
      .replace(/[ \t]+/g, " ")
      .trim();
  }

  const sanitizedPreview = $derived(
    item.result?.text ? sanitizeResultPreview(item.result.text) : "",
  );
  const sanitizedTooltipPreview = $derived(
    item.result?.text ? sanitizeTooltipPreview(item.result.text) : "",
  );

  const showPreview = $derived(
    tone !== "running" && sanitizedPreview.length > 0,
  );

  const archiveBlock = $derived(
    getArchiveBlockReason(item, { nodeOnline, wsConnected, summarySynced }),
  );

  const actionDisabled = $derived(
    inFlight || reconciling || archiveBlock !== null,
  );

  const actionLabel = $derived(
    isArchived ? "Восстановить из архива" : "Скрыть в архив",
  );

  const actionTooltipText = $derived.by(() => {
    if (reconciling) return "Ожидается сверка состояния с узлом";
    if (inFlight) return isArchived ? "Восстановление..." : "Архивирование...";
    if (archiveBlock) return archiveBlock.message;
    if (isArchived && legacyNode) {
      return "Восстановить со старого узла (без проверки версии)";
    }
    if (!isArchived && item.archive?.requiresConfirmation) {
      return "Скрыть в архив (потребуется подтверждение)";
    }
    return actionLabel;
  });

  const cardSurfaceClass = $derived.by(() => {
    if (stale) {
      return active
        ? "border-card-active-border bg-bg-active/65"
        : "border-transparent bg-transparent hover:border-border-subtle hover:bg-bg-hover/60";
    }
    switch (tone) {
      case "attention":
        return active
          ? "border-card-active-border bg-[#211b12]"
          : "border-status-waiting/25 bg-[#1d1810] hover:border-status-waiting/40 hover:bg-[#231d13]";
      case "error":
        return active
          ? "border-card-active-border bg-[#221515]"
          : "border-status-danger/25 bg-[#1e1313] hover:border-status-danger/40 hover:bg-[#241616]";
      case "running":
        return active
          ? "border-card-active-border bg-[#122019]"
          : "border-[#264636]/80 bg-[#122019] hover:border-[#2e5743] hover:bg-[#15261e]";
      case "result":
        return active
          ? "border-card-active-border bg-[#151a1f]"
          : "border-[#24323f]/85 bg-[#151a1f] hover:border-[#2e4050] hover:bg-[#181f26]";
      case "calm":
        return active
          ? "border-card-active-border bg-bg-active/65"
          : "border-transparent bg-transparent hover:border-border-subtle hover:bg-bg-hover/70";
    }
  });

  const executorToneClass = $derived.by(() => {
    if (stale) return "text-text-muted";
    switch (tone) {
      case "attention":
        return "text-status-waiting";
      case "error":
        return "text-status-danger";
      case "running":
        return "text-status-running";
      case "result":
        return "text-accent";
      case "calm":
        return "text-text-secondary";
    }
  });

  const barIndices = $derived(
    activityBars.kind === "active"
      ? Array.from({ length: activityBars.count }, (_, idx) => idx)
      : [],
  );

  function mergeFloatingStyle(style: unknown): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return "z-index: var(--zavod-z-tooltip);";
    return base.endsWith(";")
      ? `${base} z-index: var(--zavod-z-tooltip);`
      : `${base}; z-index: var(--zavod-z-tooltip);`;
  }
</script>

<div
  data-testid="session-card-{item.nodeId}-{item.id}"
  data-session-card-key={addressKey}
  data-tone={tone}
  data-stale={stale ? "true" : "false"}
  data-freshness={freshness}
  data-phone={isPhone ? "true" : undefined}
  class="zavod-session-card relative rounded-xl border transition-colors {cardSurfaceClass}"
>
  <BitsTooltip.Provider delayDuration={450} disableHoverableContent={false}>
    <BitsTooltip.Root disabled={isPhone}>
      <BitsTooltip.Trigger>
        {#snippet child({ props })}
          <button
            {...props}
            type="button"
            data-session-select-btn="true"
            aria-current={active ? "true" : undefined}
            onclick={() => onSelect(item.nodeId, item.id)}
            class="block w-full rounded-[11px] py-[8px] pl-[10px] text-left cursor-pointer {isPhone
              ? 'pr-[50px]'
              : 'pr-[10px]'}"
          >
            <!-- Line 1: executor icon + single-line normal-weight title (reserve action space only when action is visible) -->
            <div class="zavod-card-title-row flex items-center gap-[6px]">
              <ExecutorIcon
                harness={item.harness}
                size={15}
                class={executorToneClass}
              />
              <span class="min-w-0 flex-1 truncate text-[14px] font-normal leading-[21px] text-text-primary">
                {item.title || item.id}
              </span>
              <span class="sr-only">{stateLabel}</span>
            </div>

            <!-- Line 2: up to 2 lines of confirmed result or error (never reserved while running) -->
            {#if showPreview}
              <p class="mt-[4px] line-clamp-2 text-[13px] leading-[17px] text-text-secondary">
                {sanitizedPreview}
              </p>
            {/if}

            <!-- Line 3: machine, offline, project, queue/uncertain/dialogs, proven activity bars -->
            <div
              class="{showPreview ? 'mt-[6px]' : 'mt-[4px]'} flex items-center justify-between gap-2 text-[12px] leading-[18px] text-text-muted"
            >
              <div class="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
                <Icon
                  name={isLocalNode ? "laptop" : "server"}
                  size={13}
                  class={freshness === "offline"
                    ? "text-status-warning"
                    : "text-text-faint"}
                />

                {#if freshness === "offline"}
                  <span class="shrink-0 text-status-warning">Нет связи</span>
                {:else if freshness === "awaiting_sync"}
                  <span
                    data-testid="card-awaiting-sync"
                    class="shrink-0 text-text-muted"
                  >
                    Сверка...
                  </span>
                {/if}

                {#if project.text}
                  <span class="min-w-0 truncate text-text-secondary">
                    {project.text}
                  </span>
                {/if}

                {#if legacyPinned}
                  <span
                    data-testid="legacy-archived-pinned-badge"
                    class="shrink-0 rounded bg-status-warning-soft px-1 py-0.5 text-[10px] leading-none text-status-warning"
                  >
                    архив
                  </span>
                {/if}

                {#if item.hasUncertain}
                  <span
                    data-testid="card-uncertain-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 {stale
                      ? 'text-text-muted'
                      : 'text-status-uncertain'}"
                  >
                    <Icon name="triangle-alert" size={11} />
                    <span class="sr-only">Неопределённая доставка</span>
                  </span>
                {/if}

                {#if item.pendingDialogsCount > 0}
                  <span
                    data-testid="card-dialogs-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 tabular-nums {stale
                      ? 'text-text-muted'
                      : 'text-status-waiting'}"
                  >
                    <Icon name="circle-alert" size={11} />
                    <span>{item.pendingDialogsCount}</span>
                  </span>
                {/if}

                {#if item.queuedCount > 0}
                  <span
                    data-testid="card-queue-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 tabular-nums {stale
                      ? 'text-text-muted'
                      : item.queuePaused
                        ? 'text-status-warning'
                        : 'text-text-muted'}"
                  >
                    <Icon name={item.queuePaused ? "pause" : "list"} size={11} />
                    <span>{item.queuedCount}</span>
                  </span>
                {/if}
              </div>

              {#if activityBars.kind === "active"}
                <span
                  data-testid="card-activity-bars"
                  data-activity-known-total={activityBars.knownTotal ? "true" : "false"}
                  data-activity-total={activityBars.total}
                  data-activity-subagents={activityBars.runningSubagents !== null
                    ? String(activityBars.runningSubagents)
                    : "unknown"}
                  data-activity-animated={activityBars.animated ? "true" : "false"}
                  aria-label={activityBars.label}
                  class="inline-flex shrink-0 items-center gap-[3px]"
                >
                  {#each barIndices as barIndex (barIndex)}
                    <span
                      style="--bar-index: {barIndex};"
                      class="h-[12px] w-[3px] rounded-full bg-status-running {activityBars.animated
                        ? 'zavod-activity-bar-animated'
                        : ''}"
                    ></span>
                  {/each}
                </span>
              {:else if activityBars.kind === "error"}
                <span
                  data-testid="card-activity-bars"
                  data-activity-error="true"
                  aria-label={activityBars.label}
                  class="inline-flex shrink-0 items-center"
                >
                  <span class="h-[12px] w-[3px] rounded-full bg-status-danger"></span>
                </span>
              {/if}
            </div>
          </button>
        {/snippet}
      </BitsTooltip.Trigger>

      <BitsTooltip.Portal>
        <BitsTooltip.Content
          side="right"
          align="start"
          sideOffset={6}
          collisionPadding={10}
          avoidCollisions={true}
          role="tooltip"
          style="z-index: var(--zavod-z-tooltip);"
          class="pointer-events-auto relative z-[var(--zavod-z-tooltip)] w-[300px] max-w-[calc(100vw-24px)] max-h-[min(320px,calc(100dvh-24px))] overflow-y-auto overscroll-contain rounded-lg border border-border-default bg-bg-elevated p-2.5 text-xs leading-snug text-text-primary shadow-xl"
        >
          {#snippet child({ wrapperProps, props })}
            <div {...wrapperProps} style={mergeFloatingStyle(wrapperProps.style)}>
              <div {...props} data-testid="session-card-summary-tooltip">
                <div class="font-medium text-text-primary [overflow-wrap:anywhere]">
                  {item.title || item.id}
                </div>
                <div class="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-text-secondary">
                  <span>{node?.name ?? item.nodeId}</span>
                  <span>·</span>
                  <span class="font-mono">{item.harness}</span>
                  <span>·</span>
                  <span>{stateLabel}</span>
                </div>
                {#if lastSyncAge}
                  <div
                    data-testid="session-card-sync-age"
                    class="mt-1 text-[11px] {freshness === 'offline'
                      ? 'text-status-warning'
                      : 'text-text-muted'}"
                  >
                    Последняя сверка: {lastSyncAge}
                  </div>
                {/if}
                {#if activityBars.kind !== "none"}
                  <div class="mt-1 text-[11px] text-text-secondary">
                    {activityBars.label}
                  </div>
                {/if}
                <div
                  data-testid="session-card-tooltip-projects"
                  class="mt-1 text-[11px] text-text-muted [overflow-wrap:anywhere]"
                >
                  {#if tooltipProjects.text}
                    {tooltipProjects.label}: {tooltipProjects.text}
                  {:else}
                    Сведения о проектах недоступны (старый узел)
                  {/if}
                </div>
                {#if sanitizedTooltipPreview}
                  <p class="mt-1.5 border-t border-border-subtle pt-1.5 text-[11px] whitespace-pre-wrap text-text-secondary [overflow-wrap:anywhere]">
                    {sanitizedTooltipPreview}
                  </p>
                {/if}
                {#if legacyPinnedByQueue}
                  <div class="mt-1.5 border-t border-border-subtle pt-1 text-[11px] text-status-warning">
                    Задача в архиве на узле старой версии. В очереди есть сообщения. Неизвестно, готовы ли они к отправке.
                  </div>
                {:else if legacyPinned}
                  <div class="mt-1.5 border-t border-border-subtle pt-1 text-[11px] text-status-warning">
                    Задача в архиве на узле старой версии и остаётся в списке, пока требуется внимание.
                  </div>
                {:else if legacyNode}
                  <div class="mt-1.5 border-t border-border-subtle pt-1 text-[11px] text-status-warning">
                    Узел старой версии без проверки политики архива.
                  </div>
                {/if}
              </div>
            </div>
          {/snippet}
        </BitsTooltip.Content>
      </BitsTooltip.Portal>
    </BitsTooltip.Root>
  </BitsTooltip.Provider>

  <!-- Single hover/focus/touch Archive or Restore action (no ellipsis menu) -->
  <div
    class="zavod-card-action absolute transition-opacity {isPhone
      ? 'top-[2px] right-[2px] opacity-100 pointer-events-auto'
      : 'top-[6px] right-[6px] opacity-0 pointer-events-none'}"
  >
    <Tooltip text={actionTooltipText} placement="top">
      <button
        type="button"
        data-testid={isArchived
          ? `session-restore-btn-${item.nodeId}-${item.id}`
          : `session-archive-btn-${item.nodeId}-${item.id}`}
        aria-label="{actionLabel}: {item.title || item.id}"
        disabled={actionDisabled}
        onclick={(e) => {
          e.stopPropagation();
          if (isArchived) {
            onRestore(item, e.currentTarget);
          } else {
            onArchive(item, e.currentTarget);
          }
        }}
        class="inline-flex items-center justify-center rounded-md bg-bg-panel/95 text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer {isPhone
          ? 'h-11 w-11'
          : 'h-6 w-6'}"
      >
        <Icon name={isArchived ? "archive-restore" : "archive"} size={13} />
      </button>
    </Tooltip>
  </div>

  {#if error}
    <ArchiveErrorAlert
      {error}
      {reconciling}
      {isPhone}
      testId="session-archive-error-{item.nodeId}-{item.id}"
      class="mx-2 mb-2"
      onDismiss={() => onDismissError(item.nodeId, item.id)}
    />
  {/if}
</div>

<style>
  @keyframes zavod-activity-wave {
    0% {
      opacity: 0.58;
    }
    5.5% {
      opacity: 1;
    }
    12%,
    100% {
      opacity: 0.58;
    }
  }

  .zavod-activity-bar-animated {
    animation: zavod-activity-wave 6.4s cubic-bezier(0.45, 0, 0.55, 1) infinite;
    animation-delay: calc(var(--bar-index, 0) * 80ms);
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-activity-bar-animated {
      animation: none !important;
      opacity: 0.85;
    }
  }

  .zavod-session-card:hover .zavod-card-action,
  .zavod-session-card:has(:focus-visible) .zavod-card-action,
  .zavod-card-action:focus-within {
    opacity: 1;
    pointer-events: auto;
  }

  .zavod-session-card:not([data-phone="true"]):hover .zavod-card-title-row,
  .zavod-session-card:not([data-phone="true"]):has(:focus-visible) .zavod-card-title-row,
  .zavod-session-card:not([data-phone="true"]):has(.zavod-card-action:focus-within) .zavod-card-title-row {
    padding-right: 22px;
  }

  @media (hover: none) {
    .zavod-card-action {
      opacity: 1;
      pointer-events: auto;
    }
    .zavod-session-card:not([data-phone="true"]) .zavod-card-title-row {
      padding-right: 22px;
    }
  }
</style>
