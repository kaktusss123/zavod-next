<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import {
    formatNodeDisplayName,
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
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ProjectPickerPopover from "./ProjectPickerPopover.svelte";
  import DraftGitOptions from "./DraftGitOptions.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    isPhone?: boolean;
    projectsMenuOpen?: boolean;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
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
    onOpenPeers,
    onRetry,
  }: Props = $props();

  let nodeMenuOpen = $state(false);
  let nodeTriggerEl = $state<HTMLButtonElement | null>(null);
  let nodeMenuEl = $state<HTMLElement | null>(null);
  let worktreeBranchOpen = $state(false);
  let worktreeBranchInputEl = $state<HTMLInputElement | null>(null);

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

  // Eagerly load the project catalog for the active online node so recent chips render before opening the popover.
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
  const showWorktreeBranchInput = $derived(
    canCreateSessionWorktree &&
      (worktreeBranchOpen || firstSend.draft.worktreeBranch.length > 0),
  );

  // If the user removes the last Git repository (leaving only plain dirs or
  // existing worktrees), clear any hidden worktreeBranch so submit never fails
  // with a trapped 400 Bad Request.
  $effect(() => {
    if (!canCreateSessionWorktree && !firstSend.isLaunchLocked) {
      untrack(() => {
        worktreeBranchOpen = false;
        if (firstSend.draft.worktreeBranch.length > 0) {
          firstSend.setWorktreeBranch("");
        }
      });
    }
  });

  function openWorktreeBranchInput(): void {
    if (projectsDisabled) return;
    worktreeBranchOpen = true;
    void tick().then(() => worktreeBranchInputEl?.focus());
  }

  function clearWorktreeBranch(): void {
    worktreeBranchOpen = false;
    firstSend.setWorktreeBranch("");
  }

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
    firstSend.setNodeId(nextNodeId);
  }
</script>

<div
  data-testid="draft-launch-bar"
  class="flex flex-wrap items-center gap-x-1.5 gap-y-1.5 pl-[0.1875rem] text-[#acacac]"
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
            {@const { onkeydown: triggerOnKeydown, ...triggerProps } = props}
            <button
              {...triggerProps}
              bind:this={nodeTriggerEl}
              type="button"
              disabled={firstSend.isLaunchLocked}
              data-testid="draft-node"
              aria-label={nodeAriaLabel}
              onkeydown={(e) => handleNodeTriggerKeydown(e, triggerOnKeydown)}
              class="inline-flex max-w-full items-center gap-[0.4375rem] rounded-[0.4375rem] px-[0.5625rem] py-[0.375rem] text-[0.8125rem] leading-[1.125rem] font-normal transition-colors hover:bg-[#202020] data-[state=open]:bg-[#202020] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : 'min-h-[1.875rem]'} {nodeIsOffline
                ? 'text-status-warning'
                : 'text-[#b8b8b8] hover:text-[#f2f2f2] data-[state=open]:text-[#f2f2f2]'}"
            >
              <span class="truncate">{nodeLabel}</span>
              {#if nodeIsOffline}
                <Icon name="wifi-off" size={13} class="shrink-0 text-status-warning" />
              {/if}
              <Icon name="chevron-down" size={12} class="shrink-0 text-[#888888]" />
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
            class="z-[var(--zavod-z-menu)] w-[min(288px,calc(100vw-16px))] max-h-[min(320px,calc(100dvh-24px))] overflow-y-auto overscroll-contain rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.3125rem] text-[#ededed] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
          >
            <div class="px-2.5 py-1.5 text-[0.75rem] font-normal text-[#b7b7b7]">
              Машина запуска
            </div>
            {#if !nodesLoaded && nodesLoading}
              <div class="px-2.5 py-1.5 text-xs text-[#aaaaaa]">
                Загрузка списка машин…
              </div>
            {:else if !nodesLoaded && nodesError}
              <div class="px-2.5 py-1.5 text-xs text-status-warning">
                Не удалось загрузить каталог машин.
              </div>
            {/if}
            {#if nodes.length === 0}
              {#if nodesLoaded}
                <div class="px-2.5 py-2 text-xs text-[#aaaaaa]">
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
                    class="flex w-full items-start justify-between gap-2 rounded-[0.5rem] px-[0.6875rem] py-[0.5625rem] text-left text-[0.875rem] leading-[1.1875rem] transition-colors hover:bg-[#303030] hover:text-white focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
                      ? 'min-h-[44px]'
                      : ''} {active
                      ? 'bg-[#232323] text-white'
                      : 'text-[#ededed]'}"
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
                          <span class="block break-all font-mono text-[0.625rem] leading-snug text-[#aaaaaa]">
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
                        <Icon name="check" size={15} class="text-[#eaeaea]" />
                      {/if}
                    </span>
                  </button>
                {/each}
              </div>
            {/if}

            <div class="mt-1.5 border-t border-[#303030] pt-1.5">
              <button
                type="button"
                onclick={() => {
                  nodeMenuOpen = false;
                  onOpenPeers(nodeTriggerEl);
                }}
                class="flex w-full items-center gap-2 rounded-[0.5rem] px-[0.6875rem] py-[0.5rem] text-left text-[0.8125rem] text-[#dddddd] transition-colors hover:bg-[#303030] hover:text-white focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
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
    mode="draft"
    nodeId={effectiveNodeId}
    nodeDisplayName={selectedNode ? formatNodeDisplayName(selectedNode, nodes) : ""}
    selectedPaths={firstSend.draft.projectPaths}
    catalog={knownProjects}
    disabled={projectsDisabled}
    disabledReason={projectsDisabledReason}
    {isPhone}
    onLoadCatalog={(nId) => void firstSend.knownProjects.load(nId)}
    onListDirectories={(nId, path, includeHidden) =>
      firstSend.knownProjects.listDirectories(nId, path, includeHidden)}
    onCloneProject={(nId, req, signal) =>
      firstSend.knownProjects.cloneProject(nId, req, signal ? { signal } : undefined)}
    onTogglePath={handleToggleDraftPath}
    onClearAll={() => firstSend.setProjectPaths([])}
  />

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
            class="inline-flex max-w-[12.5rem] items-center gap-1 pl-2 pr-1 text-[0.75rem] leading-[1.125rem] {isPhone
              ? 'min-h-[2rem] rounded-[0.5rem] border border-[#343532] bg-[#20211f] pl-2.5 text-[#ecebe6]'
              : 'min-h-[1.75rem] rounded-[0.4375rem] border border-[#3f3f3f] bg-[#262626] text-[#ededed]'}"
          >
            <Icon
              name={kind === "repo" || kind === "worktree" ? "git-branch" : "folder"}
              size={12}
              class="shrink-0 text-[#a8a9a3]"
            />
            <span class="truncate">{label}</span>
            <button
              type="button"
              disabled={projectsDisabled}
              data-testid="draft-project-chip-remove"
              aria-label="Убрать проект {label}"
              onclick={() => handleRemoveDraftChip(path)}
              class="relative inline-flex shrink-0 items-center justify-center rounded-[0.3125rem] text-[#9a9b95] transition-colors hover:bg-[#323330] hover:text-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-6 w-6 before:absolute before:-inset-2'
                : 'h-5 w-5'}"
            >
              <Icon name="x" size={11} />
            </button>
          </span>
        </Tooltip>
      {/each}

      {#if showWorktreeBranchInput}
        <span
          data-testid="draft-worktree-branch-control"
          class="inline-flex items-center gap-1 pl-2 pr-1 text-[0.75rem] leading-[1.125rem] text-[#ededed] focus-within:border-[#7c9fc9] {isPhone
            ? 'min-h-[2rem] rounded-[0.5rem] border border-[#343532] bg-[#20211f] pl-2.5'
            : 'min-h-[1.75rem] rounded-[0.4375rem] border border-[#4a4a4a] bg-[#1e1e1e]'}"
        >
          <Icon name="git-branch" size={12} class="shrink-0 text-[#9ebce3]" />
          <input
            bind:this={worktreeBranchInputEl}
            type="text"
            data-testid="draft-worktree-branch-input"
            aria-label="Ветка задачи для worktree"
            placeholder="feat/my-branch"
            disabled={projectsDisabled}
            value={firstSend.draft.worktreeBranch}
            oninput={(e) => firstSend.setWorktreeBranch(e.currentTarget.value)}
            onkeydown={(e) => {
              if (e.key === "Escape") {
                e.preventDefault();
                clearWorktreeBranch();
              }
            }}
            onblur={() => {
              if (firstSend.draft.worktreeBranch.trim() === "") {
                worktreeBranchOpen = false;
              }
            }}
            class="w-[9.5rem] bg-transparent font-mono text-[0.75rem] text-[#ededed] placeholder-[#787878] focus:outline-none disabled:cursor-not-allowed disabled:opacity-50"
          />
          <button
            type="button"
            disabled={projectsDisabled}
            data-testid="draft-worktree-branch-clear"
            aria-label="Отменить создание worktree"
            onclick={clearWorktreeBranch}
            class="relative inline-flex shrink-0 items-center justify-center rounded-[0.3125rem] text-[#aaaaaa] transition-colors hover:bg-[#383838] hover:text-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'h-6 w-6 before:absolute before:-inset-y-1.5 before:-right-1.5 before:left-0'
              : 'h-5 w-5'}"
          >
            <Icon name="x" size={11} />
          </button>
        </span>
      {:else if canCreateSessionWorktree}
        <Tooltip
          text="Создать отдельный worktree на новой или существующей ветке для каждого выбранного Git-репозитория"
          placement="bottom"
        >
          <button
            type="button"
            disabled={projectsDisabled}
            data-testid="draft-worktree-branch-toggle"
            onclick={openWorktreeBranchInput}
            class="relative inline-flex items-center gap-1 rounded-[0.5rem] px-2.5 text-[0.75rem] leading-[1.125rem] transition-colors focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[2rem] border border-transparent bg-white/[0.04] text-[#9b9c96] hover:border-[#343532] hover:bg-[#20211f] hover:text-[#ecebe6] before:absolute before:-inset-y-1.5 before:inset-x-0'
              : 'min-h-[1.75rem] rounded-[0.4375rem] border border-dashed border-[#383838] bg-transparent px-2 text-[#9a9a9a] hover:border-[#555555] hover:bg-[#1e1e1e] hover:text-[#ededed]'}"
          >
            <Icon name="git-branch" size={11} class="shrink-0" />
            <span>Создать worktree</span>
          </button>
        </Tooltip>
      {/if}
    </div>
  {/if}

  {#if canCreateSessionWorktree && effectiveNodeId}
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

  {#if recentSuggestionItems.length > 0}
    <div
      data-testid="draft-recent-project-chips"
      class="flex flex-wrap items-center gap-1.5"
    >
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
            class="relative inline-flex max-w-[11.25rem] items-center gap-1 rounded-[0.5rem] px-2.5 text-[0.75rem] leading-[1.125rem] transition-colors focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[2rem] border border-transparent bg-white/[0.04] text-[#9b9c96] hover:border-[#343532] hover:bg-[#20211f] hover:text-[#ecebe6] before:absolute before:-inset-y-1.5 before:inset-x-0'
              : 'min-h-[1.75rem] border border-dashed border-[#303030] bg-transparent text-[#888888] hover:border-[#4a4a4a] hover:bg-[#1e1e1e] hover:text-[#dddddd]'}"
          >
            <Icon name="plus" size={11} class="shrink-0" />
            <span class="truncate">{label}</span>
          </button>
        </Tooltip>
      {/each}
    </div>
  {/if}
</div>
