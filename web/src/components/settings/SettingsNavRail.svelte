<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NodeInfo } from "../../gen/client.js";
  import { resolveNodeIcon } from "../../lib/nodeIcons.js";
  import type { SettingCatalogField } from "../../lib/settingsCatalog.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import {
    nodeIsLocal,
    type NodeSubScreen,
    type SettingsRoute,
  } from "./types.js";

  interface Props {
    route: SettingsRoute;
    nodes: readonly NodeInfo[];
    activeNodeId: string | null;
    localNodeId?: string | null;
    preferences: PreferencesStore;
    isPhone?: boolean;
    searchQuery: string;
    searchMatches: readonly SettingCatalogField[];
    updatesAvailableCount?: number;
    searchInputEl?: HTMLInputElement | null;
    onSearchChange: (q: string) => void;
    onSearchSubmit: () => void;
    onSelectFieldMatch: (field: SettingCatalogField) => void;
    onNavigate: (next: SettingsRoute) => void;
    onClose?: () => void;
  }

  let {
    route,
    nodes,
    activeNodeId,
    localNodeId = null,
    preferences,
    isPhone = false,
    searchQuery,
    searchMatches,
    updatesAvailableCount = 0,
    searchInputEl = $bindable(null),
    onSearchChange,
    onSearchSubmit,
    onSelectFieldMatch,
    onNavigate,
    onClose,
  }: Props = $props();

  const NODE_SUBS: readonly { readonly id: NodeSubScreen; readonly label: string }[] = [
    { id: "access", label: "Доступ" },
    { id: "integrations", label: "Интеграции" },
    { id: "launch", label: "Запуск сред" },
    { id: "devices", label: "Устройства" },
  ];

  let pickerOpen = $state(false);
  let pickerSearch = $state("");

  const orderedNodes = $derived.by(() =>
    [...nodes].sort((a, b) => {
      const al = nodeIsLocal(a, localNodeId);
      const bl = nodeIsLocal(b, localNodeId);
      if (al !== bl) return al ? -1 : 1;
      const ao = a.state === "online";
      const bo = b.state === "online";
      if (ao !== bo) return ao ? -1 : 1;
      return preferences
        .getNodeDisplayName(a)
        .localeCompare(preferences.getNodeDisplayName(b), "ru");
    }),
  );

  const duplicateNames = $derived.by(() => {
    const counts: Record<string, number> = Object.create(null);
    for (const n of orderedNodes) {
      const key = preferences.getNodeDisplayName(n).trim().toLowerCase();
      counts[key] = (counts[key] ?? 0) + 1;
    }
    return counts;
  });

  const activeNode = $derived(
    orderedNodes.find((n) => n.nodeId === activeNodeId) ?? orderedNodes[0] ?? null,
  );
  const activeSub = $derived<NodeSubScreen>(
    route.kind === "node" ? route.sub : "access",
  );
  const useSwitcher = $derived(orderedNodes.length >= 7);

  const filteredPickerNodes = $derived.by(() => {
    const q = pickerSearch.trim().toLowerCase();
    if (!q) return orderedNodes;
    return orderedNodes.filter((n) => {
      const name = preferences.getNodeDisplayName(n).toLowerCase();
      return (
        name.includes(q) ||
        n.name.toLowerCase().includes(q) ||
        n.nodeId.toLowerCase().includes(q)
      );
    });
  });

  function nodeDisambig(node: NodeInfo): string | null {
    const label = preferences.getNodeDisplayName(node).trim().toLowerCase();
    if ((duplicateNames[label] ?? 0) <= 1) return null;
    return node.nodeId.slice(0, 6);
  }

  function isSubActive(nodeId: string, sub: NodeSubScreen): boolean {
    return route.kind === "node" && route.nodeId === nodeId && route.sub === sub;
  }

  const trimmedQuery = $derived(searchQuery.trim());
</script>

<nav
  data-testid="settings-nav-rail"
  aria-label="Разделы настроек"
  class="flex h-full flex-col bg-bg-panel {isPhone
    ? 'w-full'
    : 'w-[15.75rem] shrink-0 border-r border-border-subtle'}"
>
  {#if isPhone}
    <div class="flex h-12 shrink-0 items-center justify-between border-b border-border-subtle px-4">
      <span class="text-sm font-semibold text-text-primary">Настройки</span>
      {#if onClose}
        <button
          type="button"
          aria-label="Закрыть настройки"
          onclick={onClose}
          class="inline-flex h-10 w-10 -mr-2 items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          <Icon name="x" size={18} />
        </button>
      {/if}
    </div>
  {/if}
  <div class="p-3 pb-2">
    <div class="relative flex items-center">
      <Icon
        name="search"
        size={14}
        class="pointer-events-none absolute left-2.5 text-text-faint"
      />
      <input
        bind:this={searchInputEl}
        type="text"
        value={searchQuery}
        oninput={(e) => onSearchChange((e.currentTarget as HTMLInputElement).value)}
        onkeydown={(e) => {
          if (e.key === "Enter") {
            e.preventDefault();
            onSearchSubmit();
          } else if (e.key === "Escape" && searchQuery) {
            e.preventDefault();
            e.stopPropagation();
            onSearchChange("");
          }
        }}
        data-testid="settings-rail-search"
        aria-label="Поиск по настройкам"
        placeholder="Поиск настроек…"
        class="w-full rounded-md border border-border-default bg-bg-field py-1.5 pr-7 pl-8 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
          ? 'min-h-[44px] text-base'
          : 'h-8'}"
      />
      {#if searchQuery}
        <button
          type="button"
          aria-label="Очистить поиск"
          onclick={() => onSearchChange("")}
          class="absolute right-1.5 inline-flex h-5 w-5 items-center justify-center rounded text-text-muted hover:text-text-primary cursor-pointer"
        >
          <Icon name="x" size={12} />
        </button>
      {:else if !isPhone}
        <span
          aria-hidden="true"
          class="pointer-events-none absolute right-2 rounded border border-border-subtle px-1 font-mono text-[0.625rem] text-text-faint"
        >
          /
        </span>
      {/if}
    </div>
  </div>

  <div class="flex-1 space-y-5 overflow-y-auto px-2.5 py-2">
    {#if trimmedQuery}
      <div class="space-y-1">
        <div class="px-2 text-[0.6875rem] font-medium text-text-faint">
          Результаты ({searchMatches.length})
        </div>
        {#if searchMatches.length === 0}
          <div class="px-2 py-2 text-xs text-text-muted">Ничего не найдено.</div>
        {:else}
          {#each searchMatches as field (field.id)}
            <button
              type="button"
              data-testid="settings-search-hit-{field.id}"
              onclick={() => onSelectFieldMatch(field)}
              class="flex w-full flex-col gap-0.5 rounded-md px-2.5 py-2 text-left transition-colors hover:bg-bg-hover cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : ''}"
            >
              <span class="text-xs font-medium text-text-primary">{field.label}</span>
              <span class="truncate text-[0.6875rem] text-text-muted">
                {field.description}
              </span>
            </button>
          {/each}
        {/if}
      </div>
    {:else}
      <div class="space-y-0.5">
        <div class="px-2 pb-1 text-[0.6875rem] font-medium tracking-[0.04em] text-text-faint uppercase">
          Приложение
        </div>
        <button
          type="button"
          data-testid="settings-section-tab-delivery"
          aria-current={route.kind === "delivery" ? "page" : undefined}
          onclick={() => onNavigate({ kind: "delivery" })}
          class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''} {route.kind === 'delivery'
            ? 'bg-bg-active font-medium text-text-primary'
            : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
        >
          <Icon name="sliders-horizontal" size={14} class="shrink-0 text-text-muted" />
          <span class="truncate">Отправка и уведомления</span>
        </button>
        <button
          type="button"
          data-testid="settings-section-tab-display"
          aria-current={route.kind === "display" ? "page" : undefined}
          onclick={() => onNavigate({ kind: "display" })}
          class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''} {route.kind === 'display'
            ? 'bg-bg-active font-medium text-text-primary'
            : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
        >
          <Icon name="type" size={14} class="shrink-0 text-text-muted" />
          <span class="truncate">Оформление</span>
        </button>
      </div>

      <div class="space-y-1">
        <div class="flex items-center justify-between px-2 pb-1">
          <span class="text-[0.6875rem] font-medium tracking-[0.04em] text-text-faint uppercase">
            Узлы
          </span>
          {#if orderedNodes.length > 0}
            <span class="font-mono text-[0.6875rem] text-text-faint tabular-nums">
              {orderedNodes.length}
            </span>
          {/if}
        </div>

        {#if orderedNodes.length === 0}
          <button
            type="button"
            data-testid="settings-section-tab-nodes"
            onclick={() => onNavigate({ kind: "peers" })}
            class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-xs text-text-muted hover:bg-bg-hover"
          >
            <Icon name="server" size={14} />
            <span>Нет подключённых узлов</span>
          </button>
        {:else if orderedNodes.length === 1}
          {@const onlyNode = orderedNodes[0]!}
          <button
            type="button"
            data-testid="settings-node-tab-{onlyNode.nodeId}"
            onclick={() =>
              onNavigate({
                kind: "node",
                nodeId: onlyNode.nodeId,
                sub: route.kind === "node" ? route.sub : "access",
              })}
            class="mb-1 flex w-full items-center gap-1.5 rounded-md px-2.5 py-1 text-left text-xs text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <span
              aria-hidden="true"
              class="h-1.5 w-1.5 shrink-0 rounded-full {onlyNode.state === 'online'
                ? 'bg-status-online'
                : 'bg-text-faint'}"
            ></span>
            <NodeIcon
              icon={resolveNodeIcon(onlyNode, localNodeId)}
              size={13}
              dim={onlyNode.state !== "online"}
            />
            <span class="truncate font-medium text-text-secondary">
              {preferences.getNodeDisplayName(onlyNode)}
            </span>
          </button>
          {#each NODE_SUBS as sub (sub.id)}
            <button
              type="button"
              data-testid={sub.id === "access"
                ? "settings-section-tab-session"
                : `settings-node-sub-${onlyNode.nodeId}-${sub.id}`}
              aria-current={isSubActive(onlyNode.nodeId, sub.id) ? "page" : undefined}
              onclick={() =>
                onNavigate({ kind: "node", nodeId: onlyNode.nodeId, sub: sub.id })}
              class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : ''} {isSubActive(onlyNode.nodeId, sub.id)
                ? 'bg-bg-active font-medium text-text-primary'
                : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
            >
              <span class="truncate">{sub.label}</span>
            </button>
          {/each}
        {:else if useSwitcher && activeNode}
          <div class="px-0.5 pb-1">
            <Popover.Root bind:open={pickerOpen}>
              <Popover.Trigger>
                {#snippet child({ props })}
                  <button
                    {...props}
                    type="button"
                    data-testid="settings-node-switcher-btn"
                    class="flex w-full items-center justify-between gap-2 rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-left text-xs text-text-primary hover:bg-bg-surface cursor-pointer {isPhone
                      ? 'min-h-[44px]'
                      : ''}"
                  >
                    <span class="flex min-w-0 items-center gap-1.5">
                      <span
                        aria-hidden="true"
                        class="h-1.5 w-1.5 shrink-0 rounded-full {activeNode.state === 'online'
                          ? 'bg-status-online'
                          : 'bg-text-faint'}"
                      ></span>
                      <NodeIcon
                        icon={resolveNodeIcon(activeNode, localNodeId)}
                        size={13}
                        dim={activeNode.state !== "online"}
                      />
                      <span class="truncate font-medium">
                        {preferences.getNodeDisplayName(activeNode)}
                      </span>
                    </span>
                    <Icon name="chevrons-up-down" size={13} class="shrink-0 text-text-muted" />
                  </button>
                {/snippet}
              </Popover.Trigger>
              <Popover.Portal>
                <Popover.Content side="bottom" align="start" sideOffset={4}>
                  {#snippet child({ wrapperProps, props })}
                    <div
                      {...wrapperProps}
                      style={`${typeof wrapperProps.style === "string" ? wrapperProps.style : ""}; z-index: var(--zavod-z-popover-top, 65);`}
                    >
                      <div
                        {...props}
                        class="w-[15rem] rounded-lg border border-border-strong bg-bg-elevated p-1.5 shadow-[0_12px_32px_rgba(0,0,0,0.55)]"
                      >
                        <input
                          type="text"
                          bind:value={pickerSearch}
                          placeholder="Поиск узла…"
                          aria-label="Поиск узла"
                          class="mb-1.5 w-full rounded-md border border-border-default bg-bg-field px-2 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                        />
                        <div class="max-h-56 space-y-0.5 overflow-y-auto">
                          {#each filteredPickerNodes as node (node.nodeId)}
                            {@const sel = node.nodeId === activeNode.nodeId}
                            {@const dis = nodeDisambig(node)}
                            <button
                              type="button"
                              data-testid="settings-node-tab-{node.nodeId}"
                              onclick={() => {
                                pickerOpen = false;
                                pickerSearch = "";
                                onNavigate({
                                  kind: "node",
                                  nodeId: node.nodeId,
                                  sub: activeSub,
                                });
                              }}
                              class="flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors cursor-pointer {sel
                                ? 'bg-bg-active font-medium text-text-primary'
                                : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                            >
                              <span class="flex min-w-0 items-center gap-1.5">
                                <span
                                  aria-hidden="true"
                                  class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                                    ? 'bg-status-online'
                                    : 'bg-text-faint'}"
                                ></span>
                                <NodeIcon
                                  icon={resolveNodeIcon(node, localNodeId)}
                                  size={13}
                                  dim={node.state !== "online"}
                                />
                                <span class="truncate">
                                  {preferences.getNodeDisplayName(node)}
                                </span>
                                {#if dis}
                                  <span class="font-mono text-[0.625rem] text-text-faint">
                                    {dis}
                                  </span>
                                {/if}
                              </span>
                              {#if sel}
                                <Icon name="check" size={13} class="shrink-0" />
                              {/if}
                            </button>
                          {/each}
                        </div>
                      </div>
                    </div>
                  {/snippet}
                </Popover.Content>
              </Popover.Portal>
            </Popover.Root>
          </div>
          {#each NODE_SUBS as sub (sub.id)}
            <button
              type="button"
              data-testid={`settings-node-sub-${activeNode.nodeId}-${sub.id}`}
              aria-current={isSubActive(activeNode.nodeId, sub.id) ? "page" : undefined}
              onclick={() =>
                onNavigate({ kind: "node", nodeId: activeNode.nodeId, sub: sub.id })}
              class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : ''} {isSubActive(activeNode.nodeId, sub.id)
                ? 'bg-bg-active font-medium text-text-primary'
                : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
            >
              <span class="truncate">{sub.label}</span>
            </button>
          {/each}
        {:else}
          {#each orderedNodes as node (node.nodeId)}
            {@const expanded = activeNode?.nodeId === node.nodeId}
            {@const isLoc = nodeIsLocal(node, localNodeId)}
            {@const dis = nodeDisambig(node)}
            <div class="space-y-0.5">
              <button
                type="button"
                data-testid="settings-node-tab-{node.nodeId}"
                aria-expanded={expanded}
                onclick={() =>
                  onNavigate({
                    kind: "node",
                    nodeId: node.nodeId,
                    sub: route.kind === "node" ? route.sub : "access",
                  })}
                class="flex w-full items-center justify-between gap-1.5 rounded-md px-2 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
                  ? 'min-h-[44px]'
                  : ''} {expanded
                  ? 'font-medium text-text-primary'
                  : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
              >
                <span class="flex min-w-0 items-center gap-1.5">
                  <Icon
                    name={expanded ? "chevron-down" : "chevron-right"}
                    size={12}
                    class="shrink-0 text-text-faint"
                  />
                  <span
                    aria-hidden="true"
                    class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                      ? 'bg-status-online'
                      : 'bg-text-faint'}"
                  ></span>
                  <NodeIcon
                    icon={resolveNodeIcon(node, localNodeId)}
                    size={13}
                    dim={node.state !== "online"}
                    class="text-text-secondary"
                  />
                  <span class="truncate">
                    {preferences.getNodeDisplayName(node)}
                  </span>
                  {#if dis}
                    <span class="font-mono text-[0.625rem] text-text-faint">{dis}</span>
                  {/if}
                </span>
                {#if isLoc}
                  <span class="shrink-0 text-[0.625rem] text-text-faint">этот</span>
                {/if}
              </button>

              {#if expanded}
                <div class="ml-4 space-y-0.5 border-l border-border-subtle pl-2">
                  {#each NODE_SUBS as sub (sub.id)}
                    <button
                      type="button"
                      data-testid={`settings-node-sub-${node.nodeId}-${sub.id}`}
                      aria-current={isSubActive(node.nodeId, sub.id) ? "page" : undefined}
                      onclick={() =>
                        onNavigate({ kind: "node", nodeId: node.nodeId, sub: sub.id })}
                      class="flex w-full items-center rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
                        ? 'min-h-[44px]'
                        : ''} {isSubActive(node.nodeId, sub.id)
                        ? 'bg-bg-active font-medium text-text-primary'
                        : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
                    >
                      <span class="truncate">{sub.label}</span>
                    </button>
                  {/each}
                </div>
              {/if}
            </div>
          {/each}
        {/if}
      </div>

      <div class="space-y-0.5">
        <div class="px-2 pb-1 text-[0.6875rem] font-medium tracking-[0.04em] text-text-faint uppercase">
          Сеть
        </div>
        <button
          type="button"
          data-testid="settings-section-tab-updates"
          aria-current={route.kind === "updates" ? "page" : undefined}
          onclick={() => onNavigate({ kind: "updates" })}
          class="flex w-full items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''} {route.kind === 'updates'
            ? 'bg-bg-active font-medium text-text-primary'
            : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
        >
          <span class="flex min-w-0 items-center gap-2">
            <Icon name="download" size={14} class="shrink-0 text-text-muted" />
            <span class="truncate">Обновления</span>
          </span>
          {#if updatesAvailableCount > 0}
            <Badge tone="accent" mono>{updatesAvailableCount}</Badge>
          {/if}
        </button>
        <button
          type="button"
          data-testid="settings-section-tab-peers"
          aria-current={route.kind === "peers" ? "page" : undefined}
          onclick={() => onNavigate({ kind: "peers" })}
          class="flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-left text-[0.8125rem] transition-colors cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''} {route.kind === 'peers'
            ? 'bg-bg-active font-medium text-text-primary'
            : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'}"
        >
          <Icon name="network" size={14} class="shrink-0 text-text-muted" />
          <span class="truncate">Подключения</span>
        </button>
      </div>
    {/if}
  </div>
</nav>
