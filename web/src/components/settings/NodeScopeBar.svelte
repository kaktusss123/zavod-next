<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NodeInfo } from "../../gen/client.js";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import {
    normalizeNodeColorId,
    resolveNodeIcon,
  } from "../../lib/nodeIcons.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import { nodeTileStyle } from "./routes.js";

  interface Props {
    nodes: readonly NodeInfo[];
    selectedNodeId: string | null;
    activeSessionNodeId?: string | null;
    localNodeId?: string | null;
    preferences: PreferencesStore;
    isPhone?: boolean;
    /** Force visible even with 1 node when the selected node disappeared. */
    forceShowWhenMissing?: boolean;
    onSelectNode: (nodeId: string) => void;
  }

  let {
    nodes,
    selectedNodeId,
    activeSessionNodeId = null,
    localNodeId = null,
    preferences,
    isPhone = false,
    forceShowWhenMissing = false,
    onSelectNode,
  }: Props = $props();

  let pickerOpen = $state(false);
  let pickerSearch = $state("");

  const showBar = $derived(
    nodes.length >= 2 || (forceShowWhenMissing && nodes.length === 1),
  );
  const useSwitcher = $derived(nodes.length >= 7);

  const duplicateNames = $derived.by(() => {
    const counts: Record<string, number> = Object.create(null);
    for (const n of nodes) {
      const key = preferences.getNodeDisplayName(n).trim().toLowerCase();
      counts[key] = (counts[key] ?? 0) + 1;
    }
    return counts;
  });

  const selectedNode = $derived(
    nodes.find((n) => n.nodeId === selectedNodeId) ?? nodes[0] ?? null,
  );

  const filteredNodes = $derived.by(() => {
    const q = pickerSearch.trim().toLowerCase();
    if (!q) return nodes;
    return nodes.filter((n) => {
      const label = preferences.getNodeDisplayName(n).toLowerCase();
      return (
        label.includes(q) ||
        n.name.toLowerCase().includes(q) ||
        n.nodeId.toLowerCase().includes(q)
      );
    });
  });

  function disambig(node: NodeInfo): string | null {
    const key = preferences.getNodeDisplayName(node).trim().toLowerCase();
    return (duplicateNames[key] ?? 0) > 1 ? node.nodeId.slice(0, 6) : null;
  }
</script>

{#if showBar}
  <div
    class="shrink-0 border-b border-border-subtle bg-bg-canvas px-4 py-2 sm:px-7"
    data-testid="settings-node-scope-bar"
  >
    <div class="mx-auto flex max-w-[44rem] flex-wrap items-center gap-2">
      <span class="shrink-0 text-[0.6875rem] font-medium tracking-[0.03em] text-text-faint uppercase">
        Узел
      </span>
    {#if useSwitcher && selectedNode}
      <Popover.Root bind:open={pickerOpen}>
        <Popover.Trigger>
          {#snippet child({ props })}
            <button
              {...props}
              type="button"
              data-testid="settings-node-switcher-btn"
              aria-label="Выбрать узел"
              class="inline-flex max-w-full items-center gap-2 rounded-full border border-border-default bg-bg-surface py-1 pr-2.5 pl-1.5 text-xs text-text-primary transition-colors hover:border-border-strong hover:bg-bg-elevated cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : 'min-h-[30px]'}"
            >
              <span
                class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-bg-elevated"
                style={nodeTileStyle(normalizeNodeColorId(selectedNode.color))}
              >
                <NodeIcon
                  icon={resolveNodeIcon(selectedNode, localNodeId)}
                  color={normalizeNodeColorId(selectedNode.color)}
                  size={12}
                  dim={selectedNode.state !== "online"}
                />
              </span>
              <span class="truncate font-medium">
                {preferences.getNodeDisplayName(selectedNode)}
              </span>
              {#if selectedNode.nodeId === activeSessionNodeId}
                <span class="shrink-0 text-[0.6875rem] text-accent">сессия</span>
              {/if}
              <Icon name="chevrons-up-down" size={13} class="shrink-0 text-text-muted" />
            </button>
          {/snippet}
        </Popover.Trigger>
        <Popover.Portal>
          <Popover.Content side="bottom" align="start" sideOffset={6}>
            {#snippet child({ wrapperProps, props })}
              <div
                {...wrapperProps}
                style={mergeFloatingStyle(wrapperProps.style, "var(--zavod-z-popover-top, 65)")}
              >
                <div
                  {...props}
                  style={mergeFloatingStyle(props.style, "var(--zavod-z-popover-top, 65)")}
                  class="w-[16rem] rounded-xl border border-border-default bg-bg-surface p-1 shadow-popover"
                >
                  <input
                    type="text"
                    bind:value={pickerSearch}
                    placeholder="Поиск узла…"
                    aria-label="Поиск узла"
                    class="mb-1.5 w-full rounded-md border border-border-default bg-bg-field px-2 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                      ? 'min-h-[44px] text-base'
                      : ''}"
                  />
                  <div class="max-h-60 space-y-0.5 overflow-y-auto">
                    {#each filteredNodes as node (node.nodeId)}
                      {@const sel = node.nodeId === selectedNodeId}
                      {@const dis = disambig(node)}
                      <button
                        type="button"
                        data-testid="settings-node-scope-{node.nodeId}"
                        aria-pressed={sel}
                        onclick={() => {
                          pickerOpen = false;
                          pickerSearch = "";
                          onSelectNode(node.nodeId);
                        }}
                        class="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors cursor-pointer {isPhone
                          ? 'min-h-[44px]'
                          : ''} {sel
                          ? 'bg-bg-active font-medium text-text-primary'
                          : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                      >
                        <span class="flex min-w-0 items-center gap-1.5">
                          <NodeIcon
                            icon={resolveNodeIcon(node, localNodeId)}
                            color={normalizeNodeColorId(node.color)}
                            size={13}
                            dim={node.state !== "online"}
                          />
                          <span class="truncate">{preferences.getNodeDisplayName(node)}</span>
                          {#if dis}
                            <span class="font-mono text-[0.625rem] text-text-faint">{dis}</span>
                          {/if}
                          {#if node.nodeId === activeSessionNodeId}
                            <span class="shrink-0 text-[0.625rem] text-accent">сессия</span>
                          {/if}
                        </span>
                        {#if sel}
                          <Icon name="check" size={13} class="shrink-0" />
                        {/if}
                      </button>
                    {:else}
                      <div
                        data-testid="settings-node-switcher-empty"
                        class="px-2 py-3 text-center text-xs text-text-muted"
                      >
                        {pickerSearch.trim()
                          ? `По запросу «${pickerSearch.trim()}» узлы не найдены`
                          : "Нет доступных узлов"}
                      </div>
                    {/each}
                  </div>
                </div>
              </div>
            {/snippet}
          </Popover.Content>
        </Popover.Portal>
      </Popover.Root>
    {:else}
      <div
        role="group"
        aria-label="Выбор узла"
        class="flex flex-wrap items-center gap-1.5"
      >
        {#each nodes as node (node.nodeId)}
          {@const selected = node.nodeId === selectedNodeId}
          {@const color = normalizeNodeColorId(node.color)}
          {@const dis = disambig(node)}
          <button
            type="button"
            data-testid="settings-node-scope-{node.nodeId}"
            aria-pressed={selected}
            onclick={() => onSelectNode(node.nodeId)}
            class="inline-flex max-w-full items-center gap-1.5 rounded-full border py-1 pr-2.5 pl-1.5 text-xs transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring {isPhone
              ? 'min-h-[44px]'
              : 'min-h-[30px]'} {selected
              ? 'border-card-active-border/70 bg-bg-elevated font-medium text-text-primary'
              : 'border-border-subtle bg-bg-surface text-text-muted hover:border-border-default hover:text-text-primary'}"
          >
            <span
              class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-bg-field"
              style={nodeTileStyle(color)}
            >
              <NodeIcon
                icon={resolveNodeIcon(node, localNodeId)}
                {color}
                size={12}
                dim={node.state !== "online"}
              />
            </span>
            <span class="truncate">{preferences.getNodeDisplayName(node)}</span>
            {#if dis}
              <span class="font-mono text-[0.625rem] text-text-faint">{dis}</span>
            {/if}
            {#if node.nodeId === activeSessionNodeId}
              <span class="shrink-0 text-[0.6875rem] font-normal text-accent">сессия</span>
            {/if}
            {#if node.state !== "online"}
              <span
                aria-hidden="true"
                class="h-1.5 w-1.5 shrink-0 rounded-full bg-text-faint"
              ></span>
              <span class="sr-only">Не в сети</span>
            {/if}
          </button>
        {/each}
      </div>
    {/if}
    </div>
  </div>
{/if}
