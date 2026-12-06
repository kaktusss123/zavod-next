<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NodeInfo } from "../../gen/client.js";
  import { deduplicatePaths } from "../../lib/firstSendState.js";
  import {
    formatNodeDisplayName,
    formatProjectsSummary,
    hasDuplicateProjectBasename,
    projectBasename,
    shouldShowNodePicker,
  } from "../../lib/firstSendTarget.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    isPhone?: boolean;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
  }

  let { firstSend, nodes, isPhone = false, onOpenPeers }: Props = $props();

  let nodeMenuOpen = $state(false);
  let projectsMenuOpen = $state(false);
  let nodeTriggerEl = $state<HTMLButtonElement | null>(null);
  let pendingProjects = $state<string[]>([]);
  let manualPathInput = $state("");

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
    ),
  );
  const nodeLabel = $derived.by(() => {
    if (selectedNode) return formatNodeDisplayName(selectedNode, nodes);
    if (effectiveNodeId) return `Недоступна (${effectiveNodeId})`;
    return nodes.length === 0 ? "Нет машин" : "Выбрать машину";
  });
  const nodeIsOffline = $derived(
    Boolean(effectiveNodeId) && (!selectedNode || selectedNode.state !== "online"),
  );
  const projectsLabel = $derived(
    formatProjectsSummary(firstSend.draft.projectPaths),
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
  const allDisplayedPaths = $derived(
    deduplicatePaths([...knownProjects, ...pendingProjects]),
  );

  const projectsDisabled = $derived(
    firstSend.isLaunchLocked || !selectedNode || selectedNode.state !== "online",
  );
  const projectsDisabledReason = $derived.by<string | undefined>(() => {
    if (firstSend.isLaunchLocked) {
      return "Параметры запуска зафиксированы для текущей попытки";
    }
    if (!effectiveNodeId) return "Сначала выберите машину";
    if (!selectedNode) return "Выбранная машина недоступна";
    if (selectedNode.state !== "online") return "Выбранная машина не в сети";
    return undefined;
  });

  function handleProjectsOpenChange(next: boolean): void {
    projectsMenuOpen = next;
    if (next) {
      pendingProjects = [...firstSend.draft.projectPaths];
      manualPathInput = "";
      if (effectiveNodeId && knownProjects.length === 0 && !knownProjectsLoading) {
        void firstSend.loadKnownProjects(effectiveNodeId);
      }
    }
  }

  function togglePendingPath(path: string): void {
    if (pendingProjects.includes(path)) {
      pendingProjects = pendingProjects.filter((p) => p !== path);
    } else {
      pendingProjects = deduplicatePaths([...pendingProjects, path]);
    }
  }

  function addManualPath(): void {
    const trimmed = manualPathInput.trim();
    if (!trimmed) return;
    pendingProjects = deduplicatePaths([...pendingProjects, trimmed]);
    manualPathInput = "";
  }

  function applyProjects(): void {
    if (manualPathInput.trim()) {
      addManualPath();
    }
    firstSend.setProjectPaths(pendingProjects);
    projectsMenuOpen = false;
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
            data-testid="draft-node-menu"
            style="z-index: var(--zavod-z-menu);"
            class="z-[var(--zavod-z-menu)] w-[min(280px,calc(100vw-24px))] max-h-[min(320px,55dvh)] overflow-y-auto rounded-xl border border-border-default bg-bg-elevated p-1.5 shadow-xl focus:outline-none"
          >
          <div class="px-2 py-1 text-[11px] font-medium text-text-muted">
            Машина запуска
          </div>
          {#if nodes.length === 0}
            <div class="px-2 py-2 text-xs text-text-secondary">
              Нет подключённых машин.
            </div>
          {:else}
            <div class="space-y-0.5">
              {#if effectiveNodeId && !selectedNode}
                <div class="flex items-center gap-2 rounded-lg bg-status-warning-soft px-2 py-1.5 text-xs text-status-warning">
                  <Icon name="wifi-off" size={13} class="shrink-0" />
                  <span class="truncate">Недоступна ({effectiveNodeId})</span>
                </div>
              {/if}
              {#each nodes as node (node.nodeId)}
                {@const active = node.nodeId === effectiveNodeId}
                {@const offline = node.state !== "online"}
                <button
                  type="button"
                  onclick={() => {
                    firstSend.setNodeId(node.nodeId);
                    nodeMenuOpen = false;
                  }}
                  class="flex w-full items-center justify-between gap-2 rounded-lg px-2 py-1.5 text-left text-[13px] transition-colors hover:bg-bg-hover cursor-pointer {active
                    ? 'bg-bg-active text-text-primary font-medium'
                    : 'text-text-secondary hover:text-text-primary'}"
                >
                  <span class="flex min-w-0 items-center gap-2">
                    <span
                      class="h-1.5 w-1.5 shrink-0 rounded-full {offline
                        ? 'bg-status-warning'
                        : 'bg-status-online'}"
                    ></span>
                    <span class="truncate">{formatNodeDisplayName(node, nodes)}</span>
                  </span>
                  <span class="flex shrink-0 items-center gap-1.5">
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
              class="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-xs text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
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

  <Tooltip
    text="Проекты сессии"
    detail={projectsDisabledReason}
    disabled={projectsMenuOpen || !projectsDisabledReason}
    placement="bottom"
  >
    <Popover.Root open={projectsMenuOpen} onOpenChange={handleProjectsOpenChange}>
      <Popover.Trigger disabled={projectsDisabled}>
        {#snippet child({ props })}
          <button
            {...props}
            type="button"
            disabled={projectsDisabled}
            data-testid="draft-projects"
            class="inline-flex max-w-full items-center gap-1.5 rounded-lg px-2 text-[14px] leading-[20.3px] text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] py-2'
              : 'h-8'}"
          >
            <Icon name="folder" size={14} class="shrink-0 opacity-85" />
            <span class="max-w-[200px] truncate">{projectsLabel}</span>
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
          data-testid="draft-projects-menu"
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] w-[min(340px,calc(100vw-24px))] max-h-[min(380px,60dvh)] overflow-y-auto rounded-xl border border-border-default bg-bg-elevated p-2.5 shadow-xl focus:outline-none space-y-2.5"
        >
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs font-medium text-text-primary">
            Проекты на машине
          </span>
          {#if effectiveNodeId}
            <button
              type="button"
              disabled={knownProjectsLoading}
              onclick={() => void firstSend.loadKnownProjects(effectiveNodeId)}
              aria-label="Обновить список проектов"
              class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary disabled:opacity-40 cursor-pointer"
            >
              <Icon
                name="refresh-cw"
                size={12}
                class={knownProjectsLoading ? "animate-spin" : ""}
              />
            </button>
          {/if}
        </div>

        <form
          onsubmit={(e) => {
            e.preventDefault();
            addManualPath();
          }}
          class="flex items-center gap-1.5"
        >
          <input
            type="text"
            bind:value={manualPathInput}
            placeholder="/path/to/project"
            aria-label="Путь к каталогу проекта"
            class="min-w-0 flex-1 rounded-lg border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-border-strong focus:outline-none"
          />
          <Button
            type="submit"
            variant="secondary"
            size="xs"
            disabled={!manualPathInput.trim()}
          >
            Добавить
          </Button>
        </form>

        {#if knownProjectsError}
          <div class="rounded-md border border-status-warning/30 bg-status-warning-soft px-2 py-1.5 text-[11px] text-status-warning">
            {knownProjectsError}
          </div>
        {/if}

        {#if knownProjectsLoading && allDisplayedPaths.length === 0}
          <div class="py-2 text-xs text-text-muted">Загрузка проектов…</div>
        {:else if allDisplayedPaths.length === 0}
          <div class="py-1 text-xs text-text-muted">
            По умолчанию сессия запустится без привязки к проекту. Можно добавить путь вручную.
          </div>
        {:else}
          <div class="max-h-[180px] space-y-0.5 overflow-y-auto">
            {#each allDisplayedPaths as path (path)}
              {@const checked = pendingProjects.includes(path)}
              {@const showFull = hasDuplicateProjectBasename(path, allDisplayedPaths)}
              <button
                type="button"
                onclick={() => togglePendingPath(path)}
                aria-pressed={checked}
                class="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-bg-hover cursor-pointer {checked
                  ? 'bg-bg-active'
                  : ''}"
              >
                <span
                  class="mt-0.5 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded border {checked
                    ? 'border-accent bg-accent text-[#121212]'
                    : 'border-border-strong bg-bg-field'}"
                >
                  {#if checked}
                    <Icon name="check" size={11} />
                  {/if}
                </span>
                <span class="min-w-0 flex-1">
                  <span class="block truncate text-xs font-medium text-text-primary">
                    {projectBasename(path)}
                  </span>
                  <span
                    class="block truncate font-mono text-[11px] {showFull
                      ? 'text-text-secondary'
                      : 'text-text-muted'}"
                  >
                    {path}
                  </span>
                </span>
              </button>
            {/each}
          </div>
        {/if}

        <div class="flex items-center justify-between gap-2 border-t border-border-subtle pt-2">
          <Button
            variant="ghost"
            size="xs"
            disabled={pendingProjects.length === 0}
            onclick={() => (pendingProjects = [])}
          >
            Очистить
          </Button>
          <Button variant="primary" size="xs" onclick={applyProjects}>
            Применить
          </Button>
        </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  </Tooltip>
</div>
