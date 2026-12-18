<script lang="ts" module>
  function bindTriggerRef(
    node: HTMLButtonElement,
    setRef: (el: HTMLButtonElement | null) => void,
  ) {
    setRef(node);
    return {
      update(nextSetRef: (el: HTMLButtonElement | null) => void) {
        nextSetRef(node);
      },
      destroy() {
        setRef(null);
      },
    };
  }
</script>

<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import {
    formatNodeDisplayName,
    formatProjectsSummary,
    hasDuplicateNodeName,
    shouldShowNodePicker,
  } from "../../lib/firstSendTarget.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    formatCompactProjectPath,
    formatProjectChipLabel,
    isPathCoveredBy,
    reduceCoveredProjectPaths,
  } from "../../lib/projectPaths.js";
  import type { AtlassianApi } from "../../lib/api.js";
  import { getJiraConnected } from "../../lib/atlassianStatusCache.svelte.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ProjectCloneTriggerIndicator from "./ProjectCloneTriggerIndicator.svelte";
  import ProjectPickerPopover from "./ProjectPickerPopover.svelte";
  import SessionTaskPopover from "./SessionTaskPopover.svelte";
  import DraftGitOptions from "./DraftGitOptions.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    isPhone?: boolean;
    projectsMenuOpen?: boolean;
    taskMenuOpen?: boolean;
    atlassian?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
    onOpenJiraSettings?: (nodeId: string, triggerEl: HTMLElement | null) => void;
    onRetry: () => void;
  }

  let {
    firstSend,
    nodes,
    nodesLoaded = true,
    nodesLoading = false,
    nodesError = null,
    isPhone = false,
    projectsMenuOpen = $bindable(false),
    taskMenuOpen = $bindable(false),
    atlassian,
    onOpenPeers,
    onOpenJiraSettings,
    onRetry,
  }: Props = $props();

  let nodeMenuOpen = $state(false);
  let nodeTriggerEl = $state<HTMLButtonElement | null>(null);
  let nodeMenuEl = $state<HTMLElement | null>(null);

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

  const knownProjects = $derived(firstSend.knownProjects.get(effectiveNodeId));
  const draftProjectClones = $derived(firstSend.knownProjects.clones);
  const primaryCloneJob = $derived(
    draftProjectClones
      ? draftProjectClones.getPrimaryTriggerJob(effectiveNodeId)
      : null,
  );
  const primaryCloneStalled = $derived(
    primaryCloneJob && draftProjectClones
      ? draftProjectClones.isStalled(primaryCloneJob, draftProjectClones.nowMs)
      : false,
  );
  const primaryCloneNodeOffline = $derived(
    draftProjectClones ? draftProjectClones.isNodeOffline(effectiveNodeId) : false,
  );

  // Eagerly load the project catalog for the active online node so recent quick-picks render before opening the popover.
  // Also track supportsProjectDiscovery & nodesLoaded so discovery loads immediately once GET /api/nodes resolves.
  $effect(() => {
    const targetNodeId = effectiveNodeId;
    const isOnline = selectedNode?.state === "online";
    const supportsDiscovery = Boolean(selectedNode?.supportsProjectDiscovery);
    const catalogReady = nodesLoaded;
    void supportsDiscovery;
    void catalogReady;
    if (isOnline && targetNodeId) {
      untrack(() => {
        firstSend.knownProjects.ensureLoaded(targetNodeId);
      });
    }
  });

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

  const reducedSelected = $derived(
    reduceCoveredProjectPaths(firstSend.draft.projectPaths),
  );
  const selectedEffectivePaths = $derived(reducedSelected.effective);

  const kindByPath = $derived.by(() => {
    const map: Record<string, "repo" | "worktree" | "dir"> = Object.create(null);
    for (const item of knownProjects.recent) map[item.path] = item.kind;
    for (const item of knownProjects.discovered) {
      if (!(item.path in map)) map[item.path] = item.kind;
    }
    return map;
  });

  const recentSuggestionItems = $derived.by(() => {
    if (projectsDisabled || selectedEffectivePaths.length >= 3) return [];
    const selectedSet = new Set(selectedEffectivePaths);
    return knownProjects.recent
      .filter((item) => {
        if (!item.exists) return false;
        if (selectedSet.has(item.path)) return false;
        return !selectedEffectivePaths.some((parent) =>
          isPathCoveredBy(item.path, parent),
        );
      })
      .slice(0, 3);
  });

  const visibleChipPaths = $derived([
    ...selectedEffectivePaths,
    ...recentSuggestionItems.map((item) => item.path),
  ]);

  const canCreateSessionWorktree = $derived(
    selectedEffectivePaths.length > 0 &&
      selectedEffectivePaths.some((path) => {
        const kind = kindByPath[path];
        return kind === undefined || kind === "repo";
      }),
  );

  // If the user removes the last Git repository (leaving only plain dirs or
  // existing worktrees), clear any hidden worktreeBranch so submit never fails
  // with a trapped 400 Bad Request.
  $effect(() => {
    if (!canCreateSessionWorktree && !firstSend.isLaunchLocked) {
      untrack(() => {
        if (firstSend.draft.worktreeBranch.length > 0) {
          firstSend.setWorktreeBranch("");
        }
      });
    }
  });

  function handleToggleDraftPath(path: string, nextSelected: boolean): void {
    if (projectsDisabled) return;
    if (nextSelected) {
      firstSend.setProjectPaths([...firstSend.draft.projectPaths, path]);
    } else {
      firstSend.setProjectPaths(
        firstSend.draft.projectPaths.filter((item) => item !== path),
      );
    }
  }

  function handleRemoveDraftChip(path: string): void {
    if (projectsDisabled) return;
    firstSend.setProjectPaths(
      firstSend.draft.projectPaths.filter(
        (item) => item !== path && !isPathCoveredBy(item, path),
      ),
    );
  }

  function getEnabledNodeOptions(): HTMLButtonElement[] {
    if (!nodeMenuEl) return [];
    return Array.from(
      nodeMenuEl.querySelectorAll<HTMLButtonElement>(
        'button[data-node-option="true"]:not([disabled])',
      ),
    );
  }

  function focusInitialNodeOption(): void {
    const options = getEnabledNodeOptions();
    if (options.length === 0) {
      nodeMenuEl?.focus();
      return;
    }
    const current = options.find((el) => el.getAttribute("aria-current") === "true");
    (current ?? options[0]).focus();
  }

  $effect(() => {
    if (!nodeMenuOpen) return;
    void tick().then(() => {
      if (!nodeMenuOpen || !nodeMenuEl) return;
      if (!nodeMenuEl.contains(document.activeElement)) {
        focusInitialNodeOption();
      }
    });
  });

  function handleNodeTriggerKeydown(event: KeyboardEvent, upstream?: unknown): void {
    if (typeof upstream === "function") {
      (upstream as (e: KeyboardEvent) => void)(event);
    }
    if (event.defaultPrevented || firstSend.isLaunchLocked) return;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      nodeMenuOpen = true;
    }
  }

  function handleNodeMenuKeydown(event: KeyboardEvent): void {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      nodeMenuOpen = false;
      restoreFocusWithoutTooltip(nodeTriggerEl);
      return;
    }
    if (
      event.key !== "ArrowDown" &&
      event.key !== "ArrowUp" &&
      event.key !== "Home" &&
      event.key !== "End"
    ) {
      return;
    }
    const options = getEnabledNodeOptions();
    if (options.length === 0) return;
    event.preventDefault();
    const activeIndex = options.findIndex((el) => el === document.activeElement);
    let nextIndex: number;
    if (event.key === "Home") {
      nextIndex = 0;
    } else if (event.key === "End") {
      nextIndex = options.length - 1;
    } else if (event.key === "ArrowDown") {
      nextIndex = activeIndex < 0 ? 0 : (activeIndex + 1) % options.length;
    } else {
      nextIndex =
        activeIndex < 0
          ? options.length - 1
          : (activeIndex - 1 + options.length) % options.length;
    }
    options[nextIndex].focus();
  }

  function handleSelectNode(nextNodeId: string): void {
    nodeMenuOpen = false;
    projectsMenuOpen = false;
    taskMenuOpen = false;
    firstSend.setNodeId(nextNodeId);
  }

  const taskDisabled = $derived(firstSend.isLaunchLocked);
  const taskDisabledReason = $derived(
    firstSend.isLaunchLocked
      ? "Параметры запуска зафиксированы для текущей попытки"
      : undefined,
  );
  const draftTask = $derived(firstSend.draft.task);
  const taskNodeId = $derived(
    selectedNode?.state === "online" ? effectiveNodeId : null,
  );
  const jiraConnected = $derived(getJiraConnected(atlassian, taskNodeId));
  const jiraNeedsConnect = $derived(
    !draftTask &&
      jiraConnected === false &&
      Boolean(taskNodeId && onOpenJiraSettings),
  );
</script>

{#snippet taskTrigger(
  triggerProps: Record<string, unknown>,
  setRef: (el: HTMLButtonElement | null) => void,
)}
  {#if draftTask}
    <button
      {...triggerProps}
      use:bindTriggerRef={setRef}
      type="button"
      disabled={taskDisabled}
      data-testid="draft-task"
      aria-label={`Задача сессии: ${draftTask.key}`}
      class="inline-flex max-w-[12.5rem] shrink-0 items-center gap-1.5 rounded-l-[0.4375rem] bg-transparent pl-2 pr-1.5 text-[0.75rem] leading-[1.125rem] text-text-primary transition-colors hover:bg-bg-active data-[state=open]:bg-bg-active disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
        ? 'min-h-[2rem] pl-2.5'
        : 'min-h-[1.75rem]'}"
    >
      {#if draftTask.source === "jira"}
        <AtlassianMark product="jira" size={12} class="shrink-0 text-accent" />
      {:else}
        <Icon name="circle-dot" size={12} class="shrink-0 text-accent" />
      {/if}
      <span class="truncate font-mono text-[0.72rem]">{draftTask.key}</span>
    </button>
  {:else}
    <button
      {...triggerProps}
      use:bindTriggerRef={setRef}
      type="button"
      disabled={taskDisabled}
      data-testid="draft-task"
      aria-label={jiraNeedsConnect ? "Подключить Jira" : "Прикрепить задачу сессии"}
      class="inline-flex max-w-full shrink-0 items-center justify-center rounded-[0.4375rem] transition-colors hover:bg-bg-active hover:text-text-primary data-[state=open]:bg-bg-active data-[state=open]:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
        ? 'min-h-[44px] gap-1.5 px-2.5 text-[0.78125rem] leading-[1.125rem] text-text-secondary'
        : 'min-h-[1.75rem] gap-1.5 px-2 text-[0.78125rem] leading-[1.125rem] text-text-secondary'}"
    >
      <Icon name="circle-dot" size={13} class="shrink-0" />
      <span class="truncate">{jiraNeedsConnect ? "Подключить Jira" : "Задача"}</span>
      {#if !jiraNeedsConnect}
        <Icon name="chevron-down" size={11} class="shrink-0 text-text-muted" />
      {/if}
    </button>
  {/if}
{/snippet}

{#snippet projectsTrigger(
  triggerProps: Record<string, unknown>,
  setRef: (el: HTMLButtonElement | null) => void,
)}
  {@const hasSelected = selectedEffectivePaths.length > 0}
  <button
    {...triggerProps}
    use:bindTriggerRef={setRef}
    type="button"
    disabled={projectsDisabled}
    data-testid="draft-projects"
    aria-label={primaryCloneJob
      ? primaryCloneJob.state === "failed"
        ? `Ошибка клонирования ${primaryCloneJob.folderName}`
        : `Клонирование ${primaryCloneJob.folderName}`
      : hasSelected
        ? `Проекты сессии: ${formatProjectsSummary(selectedEffectivePaths)}`
        : "Выбрать проекты сессии"}
    class="relative inline-flex max-w-full shrink-0 items-center justify-center overflow-hidden rounded-[0.4375rem] transition-colors hover:bg-bg-active hover:text-text-primary data-[state=open]:bg-bg-active data-[state=open]:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {primaryCloneJob
      ? isPhone
        ? 'min-h-[44px] border px-2.5 text-text-primary ' +
          (primaryCloneJob.state === 'failed'
            ? 'border-status-danger/40 bg-status-danger-soft'
            : primaryCloneStalled || primaryCloneNodeOffline
              ? 'border-status-warning/40 bg-[#1e1b16]'
              : 'border-accent/35 bg-bg-surface')
        : 'min-h-[1.75rem] border px-2 text-text-primary ' +
          (primaryCloneJob.state === 'failed'
            ? 'border-status-danger/40 bg-status-danger-soft'
            : primaryCloneStalled || primaryCloneNodeOffline
              ? 'border-status-warning/40 bg-[#1e1b16]'
              : 'border-accent/35 bg-bg-surface')
      : hasSelected
        ? isPhone
          ? 'min-h-[44px] min-w-[44px] px-2.5 text-text-muted'
          : 'h-7 w-7 text-text-muted'
        : isPhone
          ? 'min-h-[44px] gap-1.5 px-2.5 text-[0.78125rem] leading-[1.125rem] text-text-secondary'
          : 'min-h-[1.75rem] gap-1.5 px-2 text-[0.78125rem] leading-[1.125rem] text-text-secondary'}"
  >
    {#if primaryCloneJob}
      <ProjectCloneTriggerIndicator
        job={primaryCloneJob}
        stalled={primaryCloneStalled}
        nodeOffline={primaryCloneNodeOffline}
      />
    {:else if hasSelected}
      <Icon name="plus" size={13} />
    {:else}
      <Icon name="folder" size={13} class="shrink-0" />
      <span class="truncate">Проекты</span>
      <Icon name="chevron-down" size={11} class="shrink-0 text-text-muted" />
    {/if}
  </button>
{/snippet}

{#snippet recentQuickButtons()}
  {#each recentSuggestionItems as item (item.path)}
    {@const label = formatProjectChipLabel(item.path, visibleChipPaths)}
    {@const fullCompact = formatCompactProjectPath(item.path, knownProjects.homeDir)}
    <Tooltip text={fullCompact} placement="bottom">
      <button
        type="button"
        disabled={projectsDisabled}
        data-testid="draft-project-recent-chip"
        data-project-path={item.path}
        aria-label="Добавить проект {label}"
        onclick={() => handleToggleDraftPath(item.path, true)}
        class="relative inline-flex max-w-[11.25rem] items-center gap-1 rounded-[0.375rem] bg-transparent px-2 text-[0.72rem] leading-[1.125rem] text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
          ? 'min-h-[2rem] before:absolute before:-inset-y-1.5 before:inset-x-0'
          : 'h-6'}"
      >
        <Icon name="plus" size={10} class="shrink-0" />
        <span class="truncate">{label}</span>
      </button>
    </Tooltip>
  {/each}
{/snippet}

<div
  data-testid="draft-launch-bar"
  class="flex flex-col gap-1 px-1 text-text-secondary"
>
  <div class="flex flex-wrap items-center gap-x-1.5 gap-y-1.5">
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
              {@const { onkeydown: triggerOnKeydown, ...triggerProps } = props}
              <button
                {...triggerProps}
                bind:this={nodeTriggerEl}
                type="button"
                disabled={firstSend.isLaunchLocked}
                data-testid="draft-node"
                aria-label={nodeAriaLabel}
                onkeydown={(e) => handleNodeTriggerKeydown(e, triggerOnKeydown)}
                class="inline-flex max-w-full items-center gap-1.5 rounded-[0.4375rem] px-2 text-[0.78125rem] leading-[1.125rem] font-normal transition-colors hover:bg-bg-active data-[state=open]:bg-bg-active disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {isPhone
                  ? 'min-h-[44px]'
                  : 'min-h-[1.75rem]'} {nodeIsOffline
                  ? 'text-status-warning'
                  : 'text-text-secondary hover:text-text-primary data-[state=open]:text-text-primary'}"
              >
                <span
                  aria-hidden="true"
                  class="h-1.5 w-1.5 shrink-0 rounded-full {nodeIsOffline
                    ? 'bg-status-warning'
                    : 'bg-status-online'}"
                ></span>
                <span class="truncate">{nodeLabel}</span>
                {#if nodeIsOffline}
                  <Icon name="wifi-off" size={12} class="shrink-0 text-status-warning" />
                {/if}
                <Icon name="chevron-down" size={11} class="shrink-0 text-text-muted" />
              </button>
            {/snippet}
          </Popover.Trigger>

          <Popover.Portal>
            <Popover.Content
              bind:ref={nodeMenuEl}
              side="bottom"
              align="start"
              sideOffset={6}
              collisionPadding={8}
              avoidCollisions={true}
              sticky="always"
              onOpenAutoFocus={(e) => {
                e.preventDefault();
                focusInitialNodeOption();
              }}
              onCloseAutoFocus={(e) => {
                e.preventDefault();
                restoreFocusWithoutTooltip(nodeTriggerEl);
              }}
              onkeydown={handleNodeMenuKeydown}
              data-testid="draft-node-menu"
              style="z-index: var(--zavod-z-menu);"
              class="z-[var(--zavod-z-menu)] w-[min(288px,calc(100vw-16px))] max-h-[min(320px,calc(100dvh-24px))] overflow-y-auto overscroll-contain rounded-[0.8125rem] border border-border-default bg-[#151513] p-[0.3125rem] text-text-primary shadow-[0_12px_36px_rgba(0,0,0,0.48),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
            >
              <div class="px-2.5 py-1.5 text-[0.75rem] font-normal text-text-muted">
                Машина запуска
              </div>
              {#if !nodesLoaded && nodesLoading}
                <div class="px-2.5 py-1.5 text-xs text-text-muted">
                  Загрузка списка машин…
                </div>
              {:else if !nodesLoaded && nodesError}
                <div class="px-2.5 py-1.5 text-xs text-status-warning">
                  Не удалось загрузить каталог машин.
                </div>
              {/if}
              {#if nodes.length === 0}
                {#if nodesLoaded}
                  <div class="px-2.5 py-2 text-xs text-text-muted">
                    Нет подключённых машин.
                  </div>
                {/if}
              {:else}
                <div class="space-y-0.5">
                  {#if effectiveNodeId && !selectedNode}
                    <div class="flex items-start gap-2 rounded-[0.5rem] bg-status-warning-soft px-2.5 py-1.5 text-xs text-status-warning">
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
                      data-node-option="true"
                      data-node-id={node.nodeId}
                      aria-current={active ? "true" : undefined}
                      aria-pressed={active}
                      onclick={() => handleSelectNode(node.nodeId)}
                      aria-label={duplicate
                        ? `${node.name}, ID ${node.nodeId}${offline ? " (не в сети)" : ""}`
                        : `${node.name}${offline ? " (не в сети)" : ""}`}
                      class="flex w-full items-start justify-between gap-2 rounded-[0.5rem] px-[0.6875rem] py-[0.5625rem] text-left text-[0.875rem] leading-[1.1875rem] transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
                        ? 'min-h-[44px]'
                        : ''} {active
                        ? 'bg-bg-elevated text-text-primary'
                        : 'text-text-secondary'}"
                    >
                      <span class="flex min-w-0 items-start gap-2.5">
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
                            <span class="block break-all font-mono text-[0.625rem] leading-snug text-text-muted">
                              {node.nodeId}
                            </span>
                          {/if}
                        </span>
                      </span>
                      <span class="mt-0.5 flex shrink-0 items-center gap-1.5">
                        {#if offline}
                          <span class="text-[0.6875rem] text-status-warning">не в сети</span>
                        {/if}
                        {#if active}
                          <Icon name="check" size={15} class="text-text-primary" />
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
                  class="flex w-full items-center gap-2 rounded-[0.5rem] px-[0.6875rem] py-[0.5rem] text-left text-[0.8125rem] text-text-secondary transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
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
      <span aria-hidden="true" class="mx-0.5 h-3.5 w-px shrink-0 bg-border-default"></span>
    {/if}

    <div
      class="inline-flex items-center {draftTask
        ? 'zavod-task-chip rounded-[0.4375rem] border border-border-default bg-bg-surface pr-1'
        : ''}"
      data-testid="draft-task-control"
    >
      <SessionTaskPopover
        bind:open={taskMenuOpen}
        task={draftTask}
        nodeId={selectedNode?.state === "online" ? effectiveNodeId : null}
        {atlassian}
        disabled={taskDisabled}
        disabledReason={taskDisabledReason}
        {isPhone}
        triggerSnippet={taskTrigger}
        onSaveTask={(next) => {
          firstSend.setTask(next);
        }}
        {onOpenJiraSettings}
      />
      {#if draftTask && !taskDisabled}
        <button
          type="button"
          data-testid="draft-task-remove"
          aria-label={`Отвязать задачу ${draftTask.key}`}
          onclick={() => firstSend.setTask(null)}
          class="relative inline-flex shrink-0 items-center justify-center rounded-[0.3125rem] text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
            ? 'h-6 w-6 before:absolute before:-inset-2'
            : 'h-5 w-5'}"
        >
          <Icon name="x" size={11} />
        </button>
      {/if}
    </div>
    <span aria-hidden="true" class="mx-0.5 h-3.5 w-px shrink-0 bg-border-default"></span>

    {#if selectedEffectivePaths.length > 0}
      <div
        data-testid="draft-selected-project-chips"
        class="flex flex-wrap items-center gap-1.5"
      >
        {#each selectedEffectivePaths as path (path)}
          {@const label = formatProjectChipLabel(path, visibleChipPaths)}
          {@const kind = kindByPath[path] ?? "dir"}
          {@const fullCompact = formatCompactProjectPath(path, knownProjects.homeDir)}
          <Tooltip text={fullCompact} placement="bottom">
            <span
              data-testid="draft-project-selected-chip"
              data-project-path={path}
              class="inline-flex max-w-[12.5rem] items-center gap-1.5 rounded-[0.4375rem] border border-border-default bg-bg-surface pl-2 pr-1 text-[0.75rem] leading-[1.125rem] text-text-primary {isPhone
                ? 'min-h-[2rem] pl-2.5'
                : 'min-h-[1.75rem]'}"
            >
              <Icon
                name={kind === "worktree" ? "git-branch" : "folder"}
                size={12}
                class="shrink-0 text-text-muted"
              />
              <span class="truncate">{label}</span>
              <button
                type="button"
                disabled={projectsDisabled}
                data-testid="draft-project-chip-remove"
                aria-label="Убрать проект {label}"
                onclick={() => handleRemoveDraftChip(path)}
                class="relative inline-flex shrink-0 items-center justify-center rounded-[0.3125rem] text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                  ? 'h-6 w-6 before:absolute before:-inset-2'
                  : 'h-5 w-5'}"
              >
                <Icon name="x" size={11} />
              </button>
            </span>
          </Tooltip>
        {/each}
      </div>
    {/if}

    <ProjectPickerPopover
      bind:open={projectsMenuOpen}
      mode="draft"
      nodeId={effectiveNodeId}
      nodeDisplayName={selectedNode ? formatNodeDisplayName(selectedNode, nodes) : ""}
      selectedPaths={firstSend.draft.projectPaths}
      catalog={knownProjects}
      projectClones={draftProjectClones}
      disabled={projectsDisabled}
      disabledReason={projectsDisabledReason}
      {isPhone}
      triggerSnippet={projectsTrigger}
      onLoadCatalog={(nId) => void firstSend.knownProjects.load(nId)}
      onListDirectories={(nId, path, includeHidden) =>
        firstSend.knownProjects.listDirectories(nId, path, includeHidden)}
      onCloneProject={(nId, req, signal) =>
        firstSend.knownProjects.cloneProject(nId, req, signal ? { signal } : undefined)}
      onTogglePath={handleToggleDraftPath}
      onClearAll={() => firstSend.setProjectPaths([])}
    />

    {#if selectedEffectivePaths.length === 0 && recentSuggestionItems.length > 0}
      <div
        data-testid="draft-recent-project-chips"
        class="flex flex-wrap items-center gap-0.5"
      >
        {@render recentQuickButtons()}
      </div>
    {/if}

    {#if canCreateSessionWorktree && effectiveNodeId}
      <span aria-hidden="true" class="mx-0.5 h-3.5 w-px shrink-0 bg-border-default"></span>
      <DraftGitOptions
        {firstSend}
        {isPhone}
        {onRetry}
        disabled={projectsDisabled}
        nodeId={effectiveNodeId}
        paths={selectedEffectivePaths}
        {kindByPath}
      />
    {/if}
  </div>

  {#if selectedEffectivePaths.length > 0 && recentSuggestionItems.length > 0}
    <div
      data-testid="draft-recent-project-chips"
      class="flex flex-wrap items-center gap-0.5 pl-0.5"
    >
      {@render recentQuickButtons()}
    </div>
  {/if}
</div>

<style>
  .zavod-task-chip:has(:global(button[data-testid="draft-task"]:focus-visible)) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 2px;
  }

  .zavod-task-chip :global(button[data-testid="draft-task"]:focus-visible) {
    outline: none;
  }
</style>
