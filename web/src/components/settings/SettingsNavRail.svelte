<script lang="ts">
  import type { SettingsPageId, SettingsSearchHit } from "../../lib/settingsCatalog.js";
  import Icon from "../ui/Icon.svelte";
  import SettingsNavItem from "./SettingsNavItem.svelte";
  import type { SettingsRoute } from "./types.js";

  interface Props {
    route: SettingsRoute;
    nodeCount: number;
    isPhone?: boolean;
    searchQuery: string;
    searchHits: readonly SettingsSearchHit[];
    elevatedHarnessCount?: number;
    updatesAvailableCount?: number;
    searchInputEl?: HTMLInputElement | null;
    onSearchChange: (q: string) => void;
    onSearchSubmit: () => void;
    onSelectSearchHit: (hit: SettingsSearchHit) => void;
    onSelectPage: (page: SettingsPageId) => void;
    onClose?: () => void;
  }

  let {
    route,
    nodeCount,
    isPhone = false,
    searchQuery,
    searchHits,
    elevatedHarnessCount = 0,
    updatesAvailableCount = 0,
    searchInputEl = $bindable(null),
    onSearchChange,
    onSearchSubmit,
    onSelectSearchHit,
    onSelectPage,
    onClose,
  }: Props = $props();

  const trimmedQuery = $derived(searchQuery.trim());
  const nodesNavLabel = $derived(nodeCount === 1 ? "Узел" : "Узлы");
  const nodeGroupLabel = $derived(nodeCount === 1 ? "Узел" : "Узлы");
  const agentsWarningTitle = $derived(
    elevatedHarnessCount > 0
      ? `Сред без подтверждений: ${elevatedHarnessCount}`
      : null,
  );
  const nodesUpdateTitle = $derived(
    updatesAvailableCount > 0
      ? `Доступно обновлений: ${updatesAvailableCount}`
      : null,
  );
</script>

<nav
  data-testid="settings-nav-rail"
  aria-label="Разделы настроек"
  class="flex h-full flex-col bg-bg-panel {isPhone
    ? 'w-full'
    : 'w-[14.5rem] shrink-0 border-r border-border-subtle'}"
>
  {#if isPhone}
    <div class="flex h-12 shrink-0 items-center justify-between border-b border-border-subtle px-4">
      <span class="text-sm font-semibold text-text-primary">Настройки</span>
      {#if onClose}
        <button
          type="button"
          aria-label="Закрыть настройки"
          onclick={onClose}
          class="inline-flex h-11 w-11 -mr-2 items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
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
        placeholder="Найти настройку…"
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
          Результаты ({searchHits.length})
        </div>
        {#if searchHits.length === 0}
          <div class="px-2 py-2 text-xs text-text-muted">
            Ничего не найдено. Попробуйте «прокси», «jira» или «шрифт».
          </div>
        {:else}
          {#each searchHits as hit (hit.key)}
            <button
              type="button"
              data-testid={hit.nodeId
                ? `settings-search-hit-${hit.field.id}-${hit.nodeId}`
                : `settings-search-hit-${hit.field.id}`}
              onclick={() => onSelectSearchHit(hit)}
              class="flex w-full flex-col gap-0.5 rounded-md px-2.5 py-2 text-left transition-colors hover:bg-bg-hover cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : ''}"
            >
              <span class="text-xs font-medium text-text-primary">{hit.displayLabel}</span>
              <span class="truncate text-[0.6875rem] text-text-muted">
                {hit.sectionLabel}
              </span>
            </button>
          {/each}
        {/if}
      </div>
    {:else}
      <div class="space-y-0.5">
        <div class="px-2.5 pb-1 text-[0.6875rem] font-medium tracking-[0.04em] text-text-faint uppercase">
          Этот браузер
        </div>
        <SettingsNavItem
          icon="type"
          label="Лента и чтение"
          active={route.page === "display"}
          {isPhone}
          testId="settings-section-tab-display"
          onclick={() => onSelectPage("display")}
        />
        <SettingsNavItem
          icon="corner-down-left"
          label="Ввод и вложения"
          active={route.page === "delivery"}
          {isPhone}
          testId="settings-section-tab-delivery"
          onclick={() => onSelectPage("delivery")}
        />
        <SettingsNavItem
          icon="bell"
          label="Уведомления и таймеры"
          active={route.page === "notifications"}
          {isPhone}
          testId="settings-section-tab-notifications"
          onclick={() => onSelectPage("notifications")}
        />
      </div>

      <div class="space-y-0.5">
        <div class="px-2.5 pb-1 text-[0.6875rem] font-medium tracking-[0.04em] text-text-faint uppercase">
          {nodeGroupLabel}
        </div>
        <SettingsNavItem
          icon="bot"
          label="Агенты"
          active={route.page === "agents"}
          {isPhone}
          testId="settings-section-tab-agents"
          warningDotTitle={agentsWarningTitle}
          onclick={() => onSelectPage("agents")}
        />
        <SettingsNavItem
          icon="folder"
          label="Проекты и Git"
          active={route.page === "workspace"}
          {isPhone}
          testId="settings-section-tab-workspace"
          onclick={() => onSelectPage("workspace")}
        />
        <SettingsNavItem
          icon="plug"
          label="Интеграции"
          active={route.page === "integrations"}
          {isPhone}
          testId="settings-section-tab-integrations"
          onclick={() => onSelectPage("integrations")}
        />
        <SettingsNavItem
          icon="server"
          label={nodesNavLabel}
          active={route.page === "nodes"}
          {isPhone}
          testId="settings-section-tab-nodes"
          accentDotTitle={nodesUpdateTitle}
          onclick={() => onSelectPage("nodes")}
        />
        <SettingsNavItem
          icon="smartphone"
          label="Вход с устройств"
          active={route.page === "devices"}
          {isPhone}
          testId="settings-section-tab-devices"
          onclick={() => onSelectPage("devices")}
        />
      </div>
    {/if}
  </div>
</nav>
