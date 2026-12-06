<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NodeInfo } from "../../gen/client.js";
  import {
    formatNodeDisplayName,
    hasDuplicateNodeName,
    shouldShowNodePicker,
  } from "../../lib/firstSendTarget.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ProjectPickerPopover from "./ProjectPickerPopover.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    isPhone?: boolean;
    projectsMenuOpen?: boolean;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
  }

  let {
    firstSend,
    nodes,
    nodesLoaded = true,
    nodesLoading = false,
    nodesError = null,
    isPhone = false,
    projectsMenuOpen = $bindable(false),
    onOpenPeers,
  }: Props = $props();

  let nodeMenuOpen = $state(false);
  let nodeTriggerEl = $state<HTMLButtonElement | null>(null);

  const effectiveNodeId = $derived(
    firstSend.attempt?.nodeId ?? firstSend.draft.nodeId,
  );
  const selectedNode = $derived(
    effectiveNodeId
      ? nodes.find((n) => n.nodeId === effectiveNodeId)
      : undefined,
  );
  const showNodePicker = $derived(
    shouldShowNodePicker(
      nodes,
      firstSend.draft.nodeId,
      firstSend.attempt?.nodeId ?? null,
      nodesLoaded,
    ),
  );
  const nodeLabel = $derived.by(() => {
    if (selectedNode) return formatNodeDisplayName(selectedNode, nodes);
    if (effectiveNodeId) return `Недоступна (${effectiveNodeId})`;
    if (!nodesLoaded && nodesLoading) return "Загрузка машин…";
    if (!nodesLoaded && nodesError) return "Машины не загружены";
    return nodes.length === 0 ? "Нет машин" : "Выбрать машину";
  });
  const nodeAriaLabel = $derived.by(() => {
    if (selectedNode) {
      const base = hasDuplicateNodeName(selectedNode, nodes)
        ? `${selectedNode.name}, ID ${selectedNode.nodeId}`
        : selectedNode.name;
      return selectedNode.state !== "online"
        ? `Машина запуска: ${base} (не в сети)`
        : `Машина запуска: ${base}`;
    }
    if (effectiveNodeId) return `Машина запуска: недоступна, ID ${effectiveNodeId}`;
    if (!nodesLoaded && nodesLoading) return "Загрузка списка машин";
    if (!nodesLoaded && nodesError) return "Ошибка загрузки списка машин";
    return "Выбрать машину запуска";
  });
  const nodeIsOffline = $derived(
    (Boolean(effectiveNodeId) && (!selectedNode || selectedNode.state !== "online")) ||
      (!effectiveNodeId && !nodesLoaded && Boolean(nodesError)),
  );

  const knownProjects = $derived(
    effectiveNodeId ? (firstSend.knownProjectsByNode[effectiveNodeId] ?? []) : [],
  );
  const knownProjectsLoading = $derived(
    effectiveNodeId ? Boolean(firstSend.knownProjectsLoading[effectiveNodeId]) : false,
  );
  const knownProjectsError = $derived(
    effectiveNodeId ? (firstSend.knownProjectsError[effectiveNodeId] ?? null) : null,
  );

  const projectsDisabled = $derived(
    firstSend.isLaunchLocked || !selectedNode || selectedNode.state !== "online",
  );
  const projectsDisabledReason = $derived.by<string | undefined>(() => {
    if (firstSend.isLaunchLocked) {
      return "Параметры запуска зафиксированы для текущей попытки";
    }
    if (!effectiveNodeId) {
      return !nodesLoaded && nodesLoading
        ? "Загрузка списка машин…"
        : "Сначала выберите машину";
    }
    if (!selectedNode) return "Выбранная машина недоступна";
    if (selectedNode.state !== "online") return "Выбранная машина не в сети";
    return undefined;
  });

  function handleSelectNode(nextNodeId: string): void {
    nodeMenuOpen = false;
    projectsMenuOpen = false;
    firstSend.setNodeId(nextNodeId);
  }
</script>

<div
  data-testid="draft-launch-bar"
  class="flex flex-wrap items-center gap-2 pl-1"
>
  {#if showNodePicker}
    <Tooltip
      text="Целевая машина"
      detail={firstSend.isLaunchLocked
        ? "Машина зафиксирована для текущей попытки"
        : nodeIsOffline
          ? "Выбранная машина не в сети или недоступна"
          : undefined}
      disabled={nodeMenuOpen || (!firstSend.isLaunchLocked && !nodeIsOffline)}
      placement="bottom"
    >
      <Popover.Root bind:open={nodeMenuOpen}>
        <Popover.Trigger disabled={firstSend.isLaunchLocked}>
          {#snippet child({ props })}
            <button
              {...props}
              bind:this={nodeTriggerEl}
              type="button"
              disabled={firstSend.isLaunchLocked}
              data-testid="draft-node"
              aria-label={nodeAriaLabel}
              class="inline-flex max-w-full items-center gap-1.5 rounded-lg px-2 text-[14px] leading-[20.3px] transition-colors hover:bg-bg-hover disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {isPhone
                ? 'min-h-[44px] py-2'
                : 'h-8'} {nodeIsOffline
                ? 'text-status-warning'
                : 'text-text-secondary hover:text-text-primary'}"
            >
              <span class="truncate">{nodeLabel}</span>
              {#if nodeIsOffline}
                <Icon name="wifi-off" size={13} class="shrink-0 text-status-warning" />
              {/if}
              <Icon name="chevron-down" size={13} class="shrink-0 opacity-75" />
            </button>
          {/snippet}
        </Popover.Trigger>

        <Popover.Portal>
          <Popover.Content
            side="bottom"
            align="start"
            sideOffset={6}
            collisionPadding={8}
            avoidCollisions={true}
            sticky="always"
            onCloseAutoFocus={(e) => {
              e.preventDefault();
              restoreFocusWithoutTooltip(nodeTriggerEl);
            }}
            data-testid="draft-node-menu"
            style="z-index: var(--zavod-z-menu);"
            class="z-[var(--zavod-z-menu)] w-[min(320px,calc(100vw-16px))] max-h-[min(320px,calc(100dvh-24px))] overflow-y-auto overscroll-contain rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl focus:outline-none"
          >
            <div class="px-2 py-1 text-[11px] font-medium text-text-muted">
              Машина запуска
            </div>
            {#if !nodesLoaded && nodesLoading}
              <div class="px-2 py-1.5 text-xs text-text-secondary">
                Загрузка списка машин…
              </div>
            {:else if !nodesLoaded && nodesError}
              <div class="px-2 py-1.5 text-xs text-status-warning">
                Не удалось загрузить каталог машин.
              </div>
            {/if}
            {#if nodes.length === 0}
              {#if nodesLoaded}
                <div class="px-2 py-2 text-xs text-text-secondary">
                  Нет подключённых машин.
                </div>
              {/if}
            {:else}
              <div class="space-y-0.5">
                {#if effectiveNodeId && !selectedNode}
                  <div class="flex items-start gap-2 rounded-lg bg-status-warning-soft px-2 py-1.5 text-xs text-status-warning">
                    <Icon name="wifi-off" size={13} class="mt-0.5 shrink-0" />
                    <span class="min-w-0 break-all">Недоступна ({effectiveNodeId})</span>
                  </div>
                {/if}
                {#each nodes as node (node.nodeId)}
                  {@const active = node.nodeId === effectiveNodeId}
                  {@const offline = node.state !== "online"}
                  {@const duplicate = hasDuplicateNodeName(node, nodes)}
                  <button
                    type="button"
                    onclick={() => handleSelectNode(node.nodeId)}
                    aria-label={duplicate
                      ? `${node.name}, ID ${node.nodeId}${offline ? " (не в сети)" : ""}`
                      : `${node.name}${offline ? " (не в сети)" : ""}`}
                    class="flex w-full items-start justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[13px] transition-colors hover:bg-bg-hover cursor-pointer {isPhone
                      ? 'min-h-[44px] py-2'
                      : ''} {active
                      ? 'bg-bg-active text-text-primary font-medium'
                      : 'text-text-secondary hover:text-text-primary'}"
                  >
                    <span class="flex min-w-0 items-start gap-2">
                      <span
                        class="mt-1.5 h-1.5 w-1.5 shrink-0 rounded-full {offline
                          ? 'bg-status-warning'
                          : 'bg-status-online'}"
                      ></span>
                      <span class="min-w-0 flex-1">
                        <span class="block truncate">
                          {duplicate ? formatNodeDisplayName(node, nodes) : node.name}
                        </span>
                        {#if duplicate}
                          <span class="block break-all font-mono text-[10px] leading-snug text-text-muted">
                            {node.nodeId}
                          </span>
                        {/if}
                      </span>
                    </span>
                    <span class="mt-0.5 flex shrink-0 items-center gap-1.5">
                      {#if offline}
                        <span class="text-[11px] text-status-warning">не в сети</span>
                      {/if}
                      {#if active}
                        <Icon name="check" size={14} class="text-accent" />
                      {/if}
                    </span>
                  </button>
                {/each}
              </div>
            {/if}

            <div class="mt-1.5 border-t border-border-subtle pt-1.5">
              <button
                type="button"
                onclick={() => {
                  nodeMenuOpen = false;
                  onOpenPeers(nodeTriggerEl);
                }}
                class="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-xs text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px]'
                  : ''}"
              >
                <Icon name="network" size={13} class="shrink-0" />
                <span>Подключить машину…</span>
              </button>
            </div>
          </Popover.Content>
        </Popover.Portal>
      </Popover.Root>
    </Tooltip>
  {/if}

  <ProjectPickerPopover
    bind:open={projectsMenuOpen}
    nodeId={effectiveNodeId}
    nodeDisplayName={selectedNode ? formatNodeDisplayName(selectedNode, nodes) : ""}
    selectedPaths={firstSend.draft.projectPaths}
    {knownProjects}
    loading={knownProjectsLoading}
    error={knownProjectsError}
    disabled={projectsDisabled}
    disabledReason={projectsDisabledReason}
    {isPhone}
    onLoadKnownProjects={(nId) => void firstSend.loadKnownProjects(nId)}
    onApply={(paths) => firstSend.setProjectPaths(paths)}
  />
</div>
