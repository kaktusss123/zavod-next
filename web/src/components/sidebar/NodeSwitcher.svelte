<script lang="ts">
  import { tick } from "svelte";
  import type { NodeCursor, NodeInfo } from "../../gen/client.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    formatNodeOptionDetail,
    formatOfflineSummaryDetail,
  } from "../../lib/nodeDiagnostics.js";
  import {
    formatSyncAge,
    type SidebarSignalSummary,
  } from "../../lib/sessionList.js";
  import { normalizeNodeColorId, resolveNodeIcon } from "../../lib/nodeIcons.js";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    nodes: readonly NodeInfo[];
    localNodeId: string | null;
    selectedNodeFilter: string;
    open: boolean;
    signals: SidebarSignalSummary;
    isPhone?: boolean;
    shellCursor?: Readonly<Record<string, NodeCursor>>;
    nodeLastSyncedAt?: Readonly<Record<string, number>>;
    nodeSummarySynced?: Readonly<Record<string, boolean>>;
    nowMs?: number;
    onSelectNode: (nodeId: string) => void;
    onToggleOpen: (next?: boolean) => void;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
  }

  let {
    nodes,
    localNodeId,
    selectedNodeFilter,
    open,
    signals,
    isPhone = false,
    shellCursor = {},
    nodeLastSyncedAt = {},
    nodeSummarySynced = {},
    nowMs = Date.now(),
    onSelectNode,
    onToggleOpen,
    onOpenPeers,
  }: Props = $props();

  let toggleBtnEl = $state<HTMLButtonElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);

  const selectedNode = $derived(
    selectedNodeFilter === "all"
      ? null
      : (nodes.find((n) => n.nodeId === selectedNodeFilter) ?? null),
  );

  const selectedCounts = $derived(
    selectedNode
      ? (signals.byNode[selectedNode.nodeId] ?? {
          waiting: 0,
          running: 0,
          result: 0,
          error: 0,
          uncertain: 0,
          active: 0,
          archived: 0,
        })
      : signals,
  );

  const offlineNodes = $derived(nodes.filter((n) => n.state === "offline"));
  const offlineSummaryDetail = $derived(
    offlineNodes.length > 1
      ? formatOfflineSummaryDetail(offlineNodes, nodeLastSyncedAt, nowMs)
      : "",
  );

  function focusOptionByIndex(index: number): void {
    if (!listEl) return;
    const options = Array.from(
      listEl.querySelectorAll<HTMLButtonElement>('button[data-node-option="true"]'),
    );
    if (options.length === 0) return;
    const clamped = ((index % options.length) + options.length) % options.length;
    options[clamped].focus();
  }

  function handleKeydown(event: KeyboardEvent): void {
    if (!open) return;
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onToggleOpen(false);
      void tick().then(() => restoreFocusWithoutTooltip(toggleBtnEl));
      return;
    }

    if (event.key === "ArrowDown" && event.target === toggleBtnEl) {
      event.preventDefault();
      focusOptionByIndex(0);
      return;
    }

    const insideList =
      listEl !== null &&
      (listEl.contains(event.target as Node | null) ||
        listEl.contains(document.activeElement));
    if (!insideList || !listEl) return;

    const options = Array.from(
      listEl.querySelectorAll<HTMLButtonElement>('button[data-node-option="true"]'),
    );
    if (options.length === 0) return;

    const currentIdx = options.findIndex(
      (btn) => btn === document.activeElement || btn === event.target,
    );

    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        focusOptionByIndex(currentIdx < 0 ? 0 : currentIdx + 1);
        break;
      case "ArrowUp":
        event.preventDefault();
        focusOptionByIndex(currentIdx < 0 ? options.length - 1 : currentIdx - 1);
        break;
      case "Home":
        event.preventDefault();
        focusOptionByIndex(0);
        break;
      case "End":
        event.preventDefault();
        focusOptionByIndex(options.length - 1);
        break;
    }
  }

  function handleSelect(nodeId: string): void {
    const shouldReturnFocus =
      listEl !== null && listEl.contains(document.activeElement);
    onSelectNode(nodeId);
    onToggleOpen(false);
    if (shouldReturnFocus) {
      void tick().then(() => restoreFocusWithoutTooltip(toggleBtnEl));
    }
  }
</script>

{#if nodes.length > 1 || offlineNodes.length > 0}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    data-testid="node-switcher-region"
    onkeydown={handleKeydown}
    class="zavod-node-switcher-region shrink-0 px-2 {open ||
    offlineNodes.length > 0
      ? 'border-b border-border-subtle'
      : ''} {isPhone
      ? 'py-1'
      : open || offlineNodes.length > 0
        ? 'pt-[1px] pb-[0.375rem]'
        : 'pt-[1px] pb-[2px]'}"
  >
    {#if nodes.length > 1}
      <button
        bind:this={toggleBtnEl}
        type="button"
        data-testid="node-switcher-toggle"
        aria-expanded={open}
        aria-controls="zavod-node-switcher-list"
        onclick={() => onToggleOpen()}
        class="flex w-full items-center justify-between gap-2 rounded-md px-1.5 text-left text-[0.8125rem] leading-[1.25rem] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'min-h-[44px] py-2'
          : 'py-[0.25rem]'}"
      >
        <span class="flex min-w-0 items-center gap-1.5">
          <Icon
            name={open ? "chevron-down" : "chevron-right"}
            size={13}
            class="text-text-muted"
          />
          <span class="truncate font-normal">
            {selectedNode ? selectedNode.name : "Все узлы"}
          </span>
          {#if selectedNode?.state === "offline"}
            <span class="shrink-0 text-[0.625rem] text-status-warning">нет связи</span>
          {:else if selectedNode && !signals.wsDisconnected && !nodeSummarySynced[selectedNode.nodeId]}
            <span
              data-testid="node-switcher-awaiting-sync"
              class="shrink-0 text-[0.625rem] text-text-muted"
            >
              сверка...
            </span>
          {/if}
        </span>

        <span
          data-testid="node-switcher-counters"
          class="flex shrink-0 items-center gap-2 text-xs leading-[1.125rem] tabular-nums text-text-muted"
        >
          {#if selectedCounts.waiting > 0}
            <Tooltip text="Ждут ответа: {selectedCounts.waiting}" placement="bottom">
              <span data-signal="waiting" class="inline-flex items-center gap-[3px]">
                <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-warning"></span>
                <span aria-hidden="true">{selectedCounts.waiting}</span>
              </span>
            </Tooltip>
          {/if}
          {#if selectedCounts.error > 0}
            <Tooltip text="Ошибки: {selectedCounts.error}" placement="bottom">
              <span data-signal="error" class="inline-flex items-center gap-[3px]">
                <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-danger"></span>
                <span aria-hidden="true">{selectedCounts.error}</span>
              </span>
            </Tooltip>
          {/if}
          {#if selectedCounts.result > 0}
            <Tooltip text="Есть результат: {selectedCounts.result}" placement="bottom">
              <span data-signal="result" class="inline-flex items-center gap-[3px]">
                <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-accent"></span>
                <span aria-hidden="true">{selectedCounts.result}</span>
              </span>
            </Tooltip>
          {/if}
          {#if selectedCounts.running > 0}
            <Tooltip text="В работе: {selectedCounts.running}" placement="bottom">
              <span data-signal="running" class="inline-flex items-center gap-[3px]">
                <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-running"></span>
                <span aria-hidden="true">{selectedCounts.running}</span>
              </span>
            </Tooltip>
          {/if}
        </span>
      </button>

      {#if open}
        <div
          bind:this={listEl}
          id="zavod-node-switcher-list"
          role="group"
          aria-label="Фильтр по узлам"
          data-testid="node-switcher-list"
          class="mt-0.5 max-h-[min(220px,34dvh)] space-y-0.5 overflow-y-auto overscroll-contain"
        >
          <button
            type="button"
            data-node-option="true"
            aria-pressed={selectedNodeFilter === "all"}
            data-testid="node-option-all"
            onclick={() => handleSelect("all")}
            class="flex w-full items-center justify-between gap-2 rounded-md px-2 text-left text-xs transition-colors hover:bg-bg-hover cursor-pointer {isPhone
              ? 'min-h-[44px] py-2'
              : 'py-1.5'} {selectedNodeFilter === 'all'
              ? 'bg-bg-active/70 text-text-primary'
              : 'text-text-secondary'}"
          >
            <span class="flex min-w-0 items-center gap-1.5">
              <span class="inline-flex w-3.5 shrink-0 justify-center">
                {#if selectedNodeFilter === "all"}
                  <Icon name="check" size={12} class="text-text-primary" />
                {/if}
              </span>
              <span class="truncate">Все узлы</span>
            </span>
            <span
              data-testid="node-option-all-counters"
              class="flex shrink-0 items-center gap-1.5 text-[0.6875rem] tabular-nums"
            >
              {#if signals.waiting > 0}
                <span
                  data-signal="waiting"
                  class="inline-flex items-center gap-[3px] text-text-muted"
                >
                  <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-warning"></span>
                  <span class="sr-only">Ждут ответа: {signals.waiting}</span>
                  <span aria-hidden="true">{signals.waiting}</span>
                </span>
              {/if}
              {#if signals.error > 0}
                <span
                  data-signal="error"
                  class="inline-flex items-center gap-[3px] text-text-muted"
                >
                  <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-danger"></span>
                  <span class="sr-only">Ошибки: {signals.error}</span>
                  <span aria-hidden="true">{signals.error}</span>
                </span>
              {/if}
              {#if signals.result > 0}
                <span
                  data-signal="result"
                  class="inline-flex items-center gap-[3px] text-text-muted"
                >
                  <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-accent"></span>
                  <span class="sr-only">Есть результат: {signals.result}</span>
                  <span aria-hidden="true">{signals.result}</span>
                </span>
              {/if}
              {#if signals.running > 0}
                <span
                  data-signal="running"
                  class="inline-flex items-center gap-[3px] text-text-muted"
                >
                  <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-running"></span>
                  <span class="sr-only">В работе: {signals.running}</span>
                  <span aria-hidden="true">{signals.running}</span>
                </span>
              {/if}
              {#if signals.waiting === 0 && signals.error === 0 && signals.result === 0 && signals.running === 0}
                <span class="text-text-muted">{signals.active}</span>
              {:else}
                <span class="sr-only">Всего активных: {signals.active}</span>
              {/if}
            </span>
          </button>

          {#each nodes as node (node.nodeId)}
            {@const counts = signals.byNode[node.nodeId]}
            {@const isSelected = selectedNodeFilter === node.nodeId}
            {@const nodeDiag = formatNodeOptionDetail(
              node,
              shellCursor[node.nodeId],
              localNodeId,
            )}
            <Tooltip
              text={node.name}
              detail={nodeDiag}
              placement="top"
              class="w-full"
            >
              <button
                type="button"
                data-node-option="true"
                aria-pressed={isSelected}
                data-testid="node-option-{node.nodeId}"
                onclick={() => handleSelect(node.nodeId)}
                class="flex w-full items-center justify-between gap-2 rounded-md px-2 text-left text-xs transition-colors hover:bg-bg-hover cursor-pointer {isPhone
                  ? 'min-h-[44px] py-2'
                  : 'py-1.5'} {isSelected
                  ? 'bg-bg-active/70 text-text-primary'
                  : 'text-text-secondary'}"
              >
                <span class="flex min-w-0 items-center gap-1.5">
                  <span class="inline-flex w-3.5 shrink-0 justify-center">
                    {#if isSelected}
                      <Icon name="check" size={12} class="text-text-primary" />
                    {/if}
                  </span>
                  <NodeIcon
                    icon={resolveNodeIcon(node, localNodeId)}
                    color={node.state === "offline" ? "" : normalizeNodeColorId(node.color)}
                    size={12}
                    class={node.state === "offline"
                      ? "text-status-warning"
                      : "text-text-muted"}
                  />
                  <span class="truncate">{node.name}</span>
                </span>

                <span class="flex shrink-0 items-center gap-1.5 text-[0.6875rem] tabular-nums">
                  {#if node.state === "offline"}
                    <span class="text-[0.625rem] text-status-warning">нет связи</span>
                  {:else if !signals.wsDisconnected && !nodeSummarySynced[node.nodeId]}
                    <span
                      data-testid="node-option-awaiting-sync-{node.nodeId}"
                      class="text-[0.625rem] text-text-muted"
                    >
                      сверка...
                    </span>
                  {:else if counts}
                    {#if counts.waiting > 0}
                      <span
                        data-signal="waiting"
                        class="inline-flex items-center gap-[3px] text-text-muted"
                      >
                        <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-warning"></span>
                        <span class="sr-only">Ждут ответа: {counts.waiting}</span>
                        <span aria-hidden="true">{counts.waiting}</span>
                      </span>
                    {/if}
                    {#if counts.error > 0}
                      <span
                        data-signal="error"
                        class="inline-flex items-center gap-[3px] text-text-muted"
                      >
                        <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-danger"></span>
                        <span class="sr-only">Ошибки: {counts.error}</span>
                        <span aria-hidden="true">{counts.error}</span>
                      </span>
                    {/if}
                    {#if counts.result > 0}
                      <span
                        data-signal="result"
                        class="inline-flex items-center gap-[3px] text-text-muted"
                      >
                        <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-accent"></span>
                        <span class="sr-only">Есть результат: {counts.result}</span>
                        <span aria-hidden="true">{counts.result}</span>
                      </span>
                    {/if}
                    {#if counts.running > 0}
                      <span
                        data-signal="running"
                        class="inline-flex items-center gap-[3px] text-text-muted"
                      >
                        <span aria-hidden="true" class="h-[0.3125rem] w-[0.3125rem] rounded-full bg-status-running"></span>
                        <span class="sr-only">В работе: {counts.running}</span>
                        <span aria-hidden="true">{counts.running}</span>
                      </span>
                    {/if}
                    {#if counts.waiting === 0 && counts.error === 0 && counts.result === 0 && counts.running === 0}
                      <span class="text-text-muted">{counts.active}</span>
                    {/if}
                  {/if}
                </span>
              </button>
            </Tooltip>
          {/each}
        </div>
      {/if}
    {/if}

    {#if offlineNodes.length === 1}
      {@const offlineNode = offlineNodes[0]}
      {@const syncAge = formatSyncAge(
        nodeLastSyncedAt[offlineNode.nodeId],
        nowMs,
      )}
      {#if onOpenPeers}
        <button
          type="button"
          data-testid="offline-node-banner-{offlineNode.nodeId}"
          onclick={(e) => onOpenPeers(e.currentTarget)}
          class="mt-1 flex w-full items-center justify-between gap-1 rounded-md px-1.5 text-left text-xs text-status-warning-text transition-colors hover:bg-bg-hover cursor-pointer {isPhone
            ? 'min-h-[44px] py-2'
            : 'py-1'}"
        >
          <span class="truncate">
            {offlineNode.name} · Нет связи{syncAge ? ` · сверка ${syncAge}` : ""}
          </span>
          <Icon name="chevron-right" size={12} class="shrink-0 text-status-warning/80" />
        </button>
      {:else}
        <div
          data-testid="offline-node-banner-{offlineNode.nodeId}"
          class="mt-1 truncate px-1.5 text-xs text-status-warning-text {isPhone
            ? 'py-2'
            : 'py-1'}"
        >
          {offlineNode.name} · Нет связи{syncAge ? ` · сверка ${syncAge}` : ""}
        </div>
      {/if}
    {:else if offlineNodes.length > 1}
      <Tooltip
        text="Отключённые узлы ({offlineNodes.length})"
        detail={offlineSummaryDetail}
        placement="top"
        class="mt-1 w-full"
      >
        {#if onOpenPeers}
          <button
            type="button"
            data-testid="offline-nodes-summary"
            onclick={(e) => onOpenPeers(e.currentTarget)}
            class="flex w-full items-center justify-between gap-1 rounded-md px-1.5 text-left text-[0.6875rem] text-status-warning transition-colors hover:bg-bg-hover cursor-pointer {isPhone
              ? 'min-h-[44px] py-2'
              : 'py-1'}"
          >
            <span class="truncate">
              Нет связи с узлами: {offlineNodes.length}
            </span>
            <Icon name="chevron-right" size={12} class="shrink-0 text-status-warning/80" />
          </button>
        {:else}
          <div
            data-testid="offline-nodes-summary"
            class="w-full truncate rounded-md px-1.5 text-[0.6875rem] text-status-warning {isPhone
              ? 'min-h-[44px] py-2'
              : 'py-1'}"
          >
            Нет связи с узлами: {offlineNodes.length}
          </div>
        {/if}
      </Tooltip>
    {/if}
  </div>
{/if}

<style>
  @media (max-height: 500px) {
    .zavod-node-switcher-region {
      padding-top: 0px;
      padding-bottom: 0px;
    }
  }
</style>
