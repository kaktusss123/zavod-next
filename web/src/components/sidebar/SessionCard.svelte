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
  data-archived={isArchived ? "true" : "false"}
  data-active={active ? "true" : "false"}
  data-phone={isPhone ? "true" : undefined}
  class="zavod-session-card"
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
            class="zavod-session-select-btn"
          >
            <!-- Line 1: executor icon + 2-line clamped title -->
            <div class="zavod-card-title-row">
              <span class="zavod-card-icon-wrap">
                <ExecutorIcon harness={item.harness} size={15} />
              </span>
              <span class="zavod-card-title">
                {item.title || item.id}
              </span>
              <span class="sr-only">{stateLabel}</span>
            </div>

            <!-- Line 2: up to 2 lines of confirmed result or error (never reserved while running) -->
            {#if showPreview}
              <p class="zavod-card-preview">
                {sanitizedPreview}
              </p>
            {/if}

            <!-- Line 3: machine, offline, project, queue/uncertain/dialogs, proven activity bars -->
            <div
              class="zavod-card-meta"
              data-has-preview={showPreview ? "true" : "false"}
            >
              <div class="flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden">
                <span
                  class="inline-flex shrink-0 {freshness === 'offline'
                    ? 'zavod-card-offline'
                    : 'zavod-card-node-icon'}"
                >
                  <Icon
                    name={isLocalNode ? "laptop" : "server"}
                    size={13}
                  />
                </span>

                {#if freshness === "offline"}
                  <span class="zavod-card-offline shrink-0">Нет связи</span>
                {:else if freshness === "awaiting_sync"}
                  <span
                    data-testid="card-awaiting-sync"
                    class="shrink-0 text-text-muted"
                  >
                    Сверка...
                  </span>
                {/if}

                {#if project.text}
                  <span class="zavod-card-project">
                    {project.text}
                  </span>
                {/if}

                {#if legacyPinned}
                  <span
                    data-testid="legacy-archived-pinned-badge"
                    class="zavod-card-legacy-badge shrink-0"
                  >
                    архив
                  </span>
                {/if}

                {#if item.hasUncertain}
                  <span
                    data-testid="card-uncertain-indicator"
                    class="inline-flex shrink-0 items-center gap-0.5 {stale || isArchived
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
                    class="inline-flex shrink-0 items-center gap-0.5 tabular-nums {stale || isArchived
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
                    class="inline-flex shrink-0 items-center gap-0.5 tabular-nums {stale || isArchived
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
                  class="zavod-card-pips"
                >
                  {#each barIndices as barIndex (barIndex)}
                    <span
                      style="--bar-index: {barIndex};"
                      class="zavod-card-pip {activityBars.animated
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
                  class="zavod-card-pips"
                >
                  <span class="zavod-card-pip zavod-card-pip-error"></span>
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
        >
          {#snippet child({ wrapperProps, props })}
            <div {...wrapperProps} style={mergeFloatingStyle(wrapperProps.style)}>
              <div
                {...props}
                data-testid="session-card-summary-tooltip"
                class="zavod-card-tooltip"
              >
                <div class="zavod-card-tooltip-title">
                  {item.title || item.id}
                </div>
                <div class="zavod-card-tooltip-node">
                  <span>{node?.name ?? item.nodeId}</span>
                  <span>·</span>
                  <span class="font-mono">{item.harness}</span>
                  <span>·</span>
                  <span>{stateLabel}</span>
                </div>
                {#if lastSyncAge}
                  <div
                    data-testid="session-card-sync-age"
                    class="zavod-card-tooltip-sync {freshness === 'offline'
                      ? 'zavod-card-offline'
                      : ''}"
                  >
                    Последняя сверка: {lastSyncAge}
                  </div>
                {/if}
                {#if activityBars.kind !== "none"}
                  <div class="zavod-card-tooltip-activity">
                    {activityBars.label}
                  </div>
                {/if}
                <div
                  data-testid="session-card-tooltip-projects"
                  class="zavod-card-tooltip-projects"
                >
                  {#if tooltipProjects.text}
                    {tooltipProjects.label}: {tooltipProjects.text}
                  {:else}
                    Сведения о проектах недоступны (старый узел)
                  {/if}
                </div>
                {#if sanitizedTooltipPreview}
                  <p class="zavod-card-tooltip-answer">
                    {sanitizedTooltipPreview}
                  </p>
                {/if}
                {#if legacyPinnedByQueue}
                  <div class="zavod-card-tooltip-legacy">
                    Задача в архиве на узле старой версии. В очереди есть сообщения. Неизвестно, готовы ли они к отправке.
                  </div>
                {:else if legacyPinned}
                  <div class="zavod-card-tooltip-legacy">
                    Задача в архиве на узле старой версии и остаётся в списке, пока требуется внимание.
                  </div>
                {:else if legacyNode}
                  <div class="zavod-card-tooltip-legacy">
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
    class="zavod-card-action {isPhone
      ? 'zavod-card-action-phone'
      : 'zavod-card-action-desktop'}"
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
        class="zavod-card-action-btn {isPhone ? 'h-11 w-11' : 'h-6 w-6'}"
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
  .zavod-session-card {
    --sig: var(--chalk-2, #bdbeb8);
    --sub: #b1b5b6;
    position: relative;
    border: 0;
    border-radius: 8px;
    background: transparent;
    box-shadow: none;
    color: var(--chalk, #ecebe6);
    transition:
      filter 150ms cubic-bezier(0.23, 1, 0.32, 1),
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-card[data-tone="running"] {
    --sig: var(--lamp-run, #4fd69c);
  }

  .zavod-session-card[data-tone="attention"] {
    --sig: var(--lamp-wait, #e3a33b);
  }

  .zavod-session-card[data-tone="error"] {
    --sig: var(--lamp-fault, #ef6b60);
  }

  .zavod-session-card[data-tone="result"] {
    --sig: var(--lamp-outcome, #94c7f2);
  }

  .zavod-session-card[data-tone="calm"] {
    --sig: var(--chalk-2, #bdbeb8);
  }

  /* Status-tinted non-idle active cards */
  .zavod-session-card[data-archived="false"][data-stale="false"]:is(
      [data-tone="running"],
      [data-tone="attention"],
      [data-tone="error"],
      [data-tone="result"]
    ) {
    background: color-mix(in srgb, var(--sig) 10%, var(--bench, #111110));
    box-shadow: none;
  }

  .zavod-session-card[data-archived="false"][data-stale="true"] {
    --sig: var(--chalk-3, #999992);
    background: transparent;
  }

  .zavod-session-card[data-archived="false"][data-tone="calm"]:hover,
  .zavod-session-card[data-archived="false"][data-stale="true"]:hover {
    background: var(--zavod-bg-hover, rgba(240, 236, 224, 0.035));
  }

  .zavod-session-card[data-archived="false"][data-active="true"][data-tone="calm"],
  .zavod-session-card[data-archived="false"][data-active="true"][data-stale="true"] {
    background: var(--zavod-bg-active, rgba(240, 236, 224, 0.05));
  }

  /* Archived cards */
  .zavod-session-card[data-archived="true"] {
    --sig: #abaead;
    background: #262626;
    color: #abaead;
  }

  .zavod-session-card:hover {
    filter: brightness(1.14);
  }

  .zavod-session-card[data-active="true"],
  .zavod-session-card:has([data-session-select-btn="true"][aria-current="true"]) {
    outline: 1px solid #b8bab6;
    outline-offset: -1px;
  }

  .zavod-session-select-btn {
    display: block;
    width: 100%;
    border: 0;
    border-radius: 8px;
    padding: 8px 10px;
    background: transparent;
    color: inherit;
    font-family: var(--sans, system-ui, sans-serif);
    text-align: left;
    cursor: pointer;
  }

  .zavod-session-card[data-phone="true"] .zavod-session-select-btn {
    min-height: 44px;
    padding-right: 50px;
  }

  .zavod-session-select-btn:focus-visible {
    outline: 2px solid var(--zavod-focus-ring, #4fd69c);
    outline-offset: -2px;
  }

  .zavod-card-title-row {
    display: flex;
    align-items: flex-start;
    gap: 8px;
  }

  .zavod-card-icon-wrap {
    display: inline-flex;
    flex: none;
    margin-top: 2px;
    color: var(--sig);
  }

  .zavod-card-title {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    min-width: 0;
    flex: 1;
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 14px;
    font-weight: 460;
    line-height: 18px;
    color: var(--chalk, #ecebe6);
    overflow-wrap: anywhere;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-title {
    color: #abaead;
  }

  .zavod-card-preview {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    margin: 3px 0 0;
    font-size: 13px;
    font-weight: 400;
    line-height: 17px;
    color: #c1c3c0;
    overflow-wrap: anywhere;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-preview {
    color: #abaead;
  }

  .zavod-card-meta {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    margin-top: 4px;
    font-size: 12px;
    font-weight: 400;
    line-height: 18px;
    color: var(--sub);
  }

  .zavod-card-meta[data-has-preview="true"] {
    margin-top: 5px;
  }

  .zavod-session-card[data-archived="true"] .zavod-card-meta {
    color: #abaead;
  }

  .zavod-card-node-icon {
    color: var(--chalk-4, #5a5852);
  }

  .zavod-card-offline {
    color: #e2b376;
  }

  .zavod-card-project {
    min-width: 0;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
    color: var(--sub);
  }

  .zavod-session-card[data-archived="true"] .zavod-card-project {
    color: #abaead;
  }

  .zavod-card-legacy-badge {
    border-radius: 4px;
    background: rgba(226, 179, 118, 0.16);
    padding: 2px 4px;
    font-size: 10px;
    line-height: 1;
    color: #e2b376;
  }

  .zavod-card-pips {
    display: inline-flex;
    flex: none;
    align-items: center;
    gap: 3px;
  }

  .zavod-card-pip {
    display: block;
    width: 4px;
    height: 10px;
    border-radius: 1px;
    background: #67c78b;
  }

  .zavod-card-pip-error {
    background: var(--lamp-fault, #ef6b60);
  }

  .zavod-card-action {
    position: absolute;
    transition: opacity 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-action-phone {
    top: 2px;
    right: 2px;
    opacity: 1;
    pointer-events: auto;
  }

  .zavod-card-action-desktop {
    top: 6px;
    right: 6px;
    opacity: 0;
    pointer-events: none;
  }

  .zavod-card-action-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border: 0;
    border-radius: 6px;
    background: rgba(17, 17, 16, 0.85);
    color: #c2c5c1;
    cursor: pointer;
    transition:
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-card-action-btn:hover:not(:disabled) {
    background: rgba(255, 255, 255, 0.12);
    color: #ffffff;
  }

  .zavod-card-action-btn:disabled {
    opacity: 0.4;
    cursor: default;
  }

  /* Summary hover tooltip */
  .zavod-card-tooltip {
    pointer-events: auto;
    position: relative;
    z-index: var(--zavod-z-tooltip);
    width: 300px;
    max-width: min(330px, 82vw);
    max-height: min(320px, calc(100dvh - 16px));
    overflow-y: auto;
    overscroll-behavior: contain;
    border: 1px solid #414444;
    border-radius: 11px;
    background: #232524;
    padding: 12px 14px;
    color: #eceeec;
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 13px;
    line-height: 1.45;
    box-shadow: 0 8px 30px rgba(0, 0, 0, 0.35);
    overflow-wrap: anywhere;
  }

  .zavod-card-tooltip-title {
    display: block;
    font-size: 14px;
    font-weight: 500;
    line-height: 1.4;
    color: #f3f4ef;
  }

  .zavod-card-tooltip-node {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 2px 6px;
    margin-top: 6px;
    font-size: 12px;
    color: #c2c6c0;
  }

  .zavod-card-tooltip-sync {
    margin-top: 4px;
    font-size: 12px;
    color: #b0b4ae;
  }

  .zavod-card-tooltip-activity {
    margin-top: 4px;
    font-size: 12px;
    color: #c2c6c0;
  }

  .zavod-card-tooltip-projects {
    margin-top: 4px;
    max-height: 6em;
    overflow: auto;
    font-size: 12px;
    color: #b0b4ae;
  }

  .zavod-card-tooltip-answer {
    display: -webkit-box;
    -webkit-box-orient: vertical;
    -webkit-line-clamp: 6;
    line-clamp: 6;
    overflow: hidden;
    margin: 10px 0 0;
    border-top: 1px solid #40423f;
    padding-top: 9px;
    white-space: pre-line;
    font-size: 12px;
    line-height: 1.45;
    color: #e1e3de;
  }

  .zavod-card-tooltip-legacy {
    margin-top: 8px;
    border-top: 1px solid #40423f;
    padding-top: 6px;
    font-size: 12px;
    color: #e2b376;
  }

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
    .zavod-session-card,
    .zavod-card-action,
    .zavod-card-action-btn {
      transition: none;
    }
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
    padding-right: 24px;
  }

  @media (hover: none) {
    .zavod-card-action {
      opacity: 1;
      pointer-events: auto;
    }
    .zavod-session-card:not([data-phone="true"]) .zavod-card-title-row {
      padding-right: 24px;
    }
  }
</style>
