<script lang="ts">
  import { Dialog, Popover } from "bits-ui";
  import { tick } from "svelte";
  import { deduplicatePaths } from "../../lib/firstSendState.js";
  import {
    formatProjectBasenameDisplay,
    formatProjectsSummary,
    hasDuplicateProjectBasename,
  } from "../../lib/firstSendTarget.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    countTrailingWhitespace,
    matchesProjectQuery,
    reduceCoveredProjectPaths,
    validateManualProjectPath,
  } from "../../lib/projectPaths.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    open?: boolean;
    nodeId: string | null;
    nodeDisplayName: string;
    selectedPaths: readonly string[];
    knownProjects: readonly string[];
    loading: boolean;
    error: string | null;
    disabled: boolean;
    disabledReason?: string;
    isPhone?: boolean;
    onLoadKnownProjects: (nodeId: string) => void;
    onApply: (paths: readonly string[]) => void;
  }

  let {
    open = $bindable(false),
    nodeId,
    nodeDisplayName,
    selectedPaths,
    knownProjects,
    loading,
    error,
    disabled,
    disabledReason,
    isPhone = false,
    onLoadKnownProjects,
    onApply,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);
  let searchInputEl = $state<HTMLInputElement | null>(null);
  let manualInputEl = $state<HTMLInputElement | null>(null);
  let selectedDrawerEl = $state<HTMLDivElement | null>(null);
  let pendingSelected = $state<string[]>([]);
  let manualPaths = $state<string[]>([]);
  let searchQuery = $state("");
  let manualPathInput = $state("");
  let manualPathError = $state<string | null>(null);
  let expandedSelected = $state(false);
  let activeTab = $state<"projects" | "folders">("projects");
  let showManualAdd = $state(false);
  let lastNodeId = $state<string | null>(null);

  const projectsLabel = $derived(formatProjectsSummary(selectedPaths));

  // Close and reset transient picker state whenever the target node changes.
  $effect(() => {
    const currentNodeId = nodeId;
    if (currentNodeId !== lastNodeId) {
      lastNodeId = currentNodeId;
      open = false;
      pendingSelected = [];
      manualPaths = [];
      searchQuery = "";
      manualPathInput = "";
      manualPathError = null;
      expandedSelected = false;
      activeTab = "projects";
      showManualAdd = false;
    }
  });

  // Sync draft selection when opened programmatically (e.g. from hints/commands).
  let wasOpen = false;
  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      pendingSelected = [...selectedPaths];
      manualPaths = selectedPaths.filter((p) => !knownProjects.includes(p));
      searchQuery = "";
      manualPathInput = "";
      manualPathError = null;
      expandedSelected = false;
      activeTab = "projects";
      showManualAdd = false;
      if (nodeId && knownProjects.length === 0 && !loading) {
        onLoadKnownProjects(nodeId);
      }
      void tick().then(() => {
        searchInputEl?.focus();
      });
    }
    wasOpen = isOpen;
  });

  const allPaths = $derived(
    deduplicatePaths([...knownProjects, ...manualPaths, ...pendingSelected]),
  );
  const tabPaths = $derived(
    activeTab === "folders"
      ? deduplicatePaths([
          ...manualPaths,
          ...pendingSelected.filter((p) => !knownProjects.includes(p)),
        ])
      : allPaths,
  );
  const filteredPaths = $derived(
    tabPaths.filter((path) => matchesProjectQuery(path, searchQuery)),
  );
  const manualFormVisible = $derived(
    showManualAdd || activeTab === "folders" || manualPathError !== null,
  );
  const reduced = $derived(reduceCoveredProjectPaths(pendingSelected));
  const coveredMap = $derived(
    new Map(reduced.covered.map((entry) => [entry.path, entry.coveredBy])),
  );

  function handleOpenChange(next: boolean): void {
    if (next && disabled) return;
    open = next;
  }

  function closeAndCancel(): void {
    open = false;
  }

  function togglePath(path: string): void {
    if (pendingSelected.includes(path)) {
      pendingSelected = pendingSelected.filter((item) => item !== path);
    } else {
      pendingSelected = deduplicatePaths([...pendingSelected, path]);
    }
  }

  function removeSelectedPath(path: string): void {
    pendingSelected = pendingSelected.filter((item) => item !== path);
    if (pendingSelected.length === 0) {
      expandedSelected = false;
    }
  }

  function clearAllSelected(): void {
    pendingSelected = [];
    expandedSelected = false;
  }

  function toggleExpandedSelected(): void {
    expandedSelected = !expandedSelected;
    if (expandedSelected) {
      void tick().then(() => {
        selectedDrawerEl?.scrollIntoView?.({ block: "nearest" });
      });
    }
  }

  function tryAddManualPath(): boolean {
    if (manualPathInput.length === 0) {
      manualPathError = null;
      return true;
    }
    const validated = validateManualProjectPath(manualPathInput);
    if (!validated.ok) {
      manualPathError = validated.reason;
      return false;
    }
    manualPathError = null;
    manualPaths = deduplicatePaths([...manualPaths, validated.path]);
    pendingSelected = deduplicatePaths([...pendingSelected, validated.path]);
    manualPathInput = "";
    return true;
  }

  function handleApply(): void {
    if (manualPathInput.length > 0 && !tryAddManualPath()) {
      return;
    }
    const finalReduced = reduceCoveredProjectPaths(pendingSelected);
    onApply(finalReduced.effective);
    open = false;
  }

  function handleCloseAutoFocus(event: Event): void {
    event.preventDefault();
    restoreFocusWithoutTooltip(triggerEl);
  }

  function toggleManualAdd(): void {
    const next = !showManualAdd;
    showManualAdd = next;
    if (next) {
      void tick().then(() => {
        manualInputEl?.focus();
      });
    }
  }

  function selectTab(tab: "projects" | "folders"): void {
    activeTab = tab;
    if (tab === "folders") {
      void tick().then(() => {
        manualInputEl?.focus();
      });
    }
  }

  function handleOpenAutoFocus(event: Event): void {
    event.preventDefault();
    searchInputEl?.focus();
  }
</script>

{#snippet triggerButton(triggerProps: Record<string, unknown>)}
  <button
    {...triggerProps}
    bind:this={triggerEl}
    type="button"
    {disabled}
    data-testid="draft-projects"
    aria-label={selectedPaths.length > 0
      ? `Проекты сессии: ${projectsLabel}`
      : "Выбрать проекты сессии"}
    class="inline-flex max-w-full items-center gap-[7px] rounded-[7px] px-[9px] py-[6px] text-[13px] leading-[18px] font-normal text-[#b8b8b8] transition-colors hover:bg-[#202020] hover:text-[#f2f2f2] data-[state=open]:bg-[#202020] data-[state=open]:text-[#f2f2f2] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
      ? 'min-h-[44px]'
      : 'min-h-[30px]'}"
  >
    <Icon name="folder" size={15} class="shrink-0" />
    <span class="max-w-[200px] truncate">{projectsLabel}</span>
    <Icon name="chevron-down" size={12} class="shrink-0 text-[#999999]" />
  </button>
{/snippet}

{#snippet pickerBody()}
  <div class="picker-main flex min-h-0 flex-auto flex-col">
    <!-- Header -->
    <div class="flex shrink-0 items-center justify-between gap-2 px-4 pt-3 pb-1">
      <div class="flex min-w-0 items-baseline gap-1.5">
        <span class="shrink-0 text-[14px] font-medium text-[#ededed]">
          Проекты
        </span>
        {#if nodeDisplayName}
          <span class="truncate text-[12px] text-[#aaaaaa]">
            {nodeDisplayName}
          </span>
        {/if}
      </div>
      <div class="flex shrink-0 items-center gap-0.5">
        {#if nodeId}
          <button
            type="button"
            disabled={loading}
            onclick={() => onLoadKnownProjects(nodeId)}
            aria-label="Обновить список проектов"
            class="inline-flex items-center justify-center rounded-[7px] text-[#aaaaaa] transition-colors hover:bg-[#303030] hover:text-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:opacity-40 cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon
              name="refresh-cw"
              size={13}
              class={loading ? "animate-spin" : ""}
            />
          </button>
        {/if}
        <button
          type="button"
          onclick={closeAndCancel}
          aria-label="Закрыть выбор проектов"
          class="inline-flex items-center justify-center rounded-[7px] text-[#aaaaaa] transition-colors hover:bg-[#303030] hover:text-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon name="x" size={15} />
        </button>
      </div>
    </div>

    <!-- Mode bar & search -->
    <div class="shrink-0 space-y-2 px-3 pt-1.5 pb-2">
      <div class="flex items-center justify-between gap-2">
        <div class="inline-flex items-center gap-[2px]" role="tablist" aria-label="Режим выбора проектов">
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "projects"}
            onclick={() => selectTab("projects")}
            class="rounded-[7px] px-[10px] text-[13px] transition-colors focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
              ? 'min-h-[44px] py-1.5'
              : 'py-[6px]'} {activeTab === 'projects'
              ? 'bg-[#262626] font-medium text-white'
              : 'bg-transparent text-[#dddddd] hover:bg-[#303030]'}"
          >
            Проекты
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "folders"}
            onclick={() => selectTab("folders")}
            class="rounded-[7px] px-[10px] text-[13px] transition-colors focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
              ? 'min-h-[44px] py-1.5'
              : 'py-[6px]'} {activeTab === 'folders'
              ? 'bg-[#262626] font-medium text-white'
              : 'bg-transparent text-[#dddddd] hover:bg-[#303030]'}"
          >
            Папки
          </button>
        </div>

        <button
          type="button"
          data-testid="projects-add-toggle"
          aria-expanded={manualFormVisible}
          onclick={toggleManualAdd}
          class="inline-flex items-center gap-1 rounded-[7px] px-[10px] text-[13px] transition-colors hover:bg-[#303030] hover:text-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
            ? 'min-h-[44px] py-1.5'
            : 'py-[6px]'} {manualFormVisible ? 'bg-[#262626] text-white' : 'text-[#dddddd]'}"
        >
          <span>Добавить</span>
          <Icon
            name={manualFormVisible ? "chevron-up" : "chevron-down"}
            size={12}
            class="opacity-75"
          />
        </button>
      </div>

      <div class="relative flex items-center">
        <input
          autocomplete="off"
          bind:this={searchInputEl}
          type="text"
          bind:value={searchQuery}
          placeholder="Найти по имени или пути"
          aria-label="Поиск проекта по имени или пути"
          class="w-full min-w-0 rounded-[8px] border border-[#393939] bg-[#1e1e1e] px-[10px] text-[13px] text-[#eeeeee] placeholder:text-[#999999] focus:border-[#555555] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#9ebce3] {isPhone
            ? 'min-h-[44px] py-2 pr-11'
            : 'py-[8px] pr-7'}"
        />
        {#if searchQuery}
          <button
            type="button"
            onclick={() => {
              searchQuery = "";
              searchInputEl?.focus();
            }}
            aria-label="Очистить поиск"
            class="absolute inline-flex items-center justify-center rounded text-[#aaaaaa] hover:text-white cursor-pointer {isPhone
              ? 'right-0 h-11 w-11'
              : 'right-1.5 h-6 w-6'}"
          >
            <Icon name="x" size={12} />
          </button>
        {/if}
      </div>

      {#if manualFormVisible}
        <form
          autocomplete="off"
          onsubmit={(e) => {
            e.preventDefault();
            tryAddManualPath();
          }}
          class="flex items-center gap-1.5"
        >
          <input
            autocomplete="off"
            bind:this={manualInputEl}
            type="text"
            bind:value={manualPathInput}
            oninput={() => {
              if (manualPathError) manualPathError = null;
            }}
            placeholder="/абсолютный/путь/к/папке"
            aria-label="Путь к каталогу проекта"
            aria-invalid={manualPathError ? "true" : undefined}
            class="min-w-0 flex-1 rounded-[8px] border {manualPathError
              ? 'border-status-danger'
              : 'border-[#393939]'} bg-[#1e1e1e] px-[10px] text-[13px] leading-[18px] text-[#eeeeee] placeholder:text-[#999999] focus:border-[#555555] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#9ebce3] {isPhone
              ? 'min-h-[44px] py-2'
              : 'py-[8px]'}"
          />
          <Button
            type="submit"
            variant="secondary"
            size="xs"
            class={isPhone ? "min-h-[44px] shrink-0 px-3" : "shrink-0"}
            disabled={manualPathInput.length === 0}
          >
            Добавить
          </Button>
        </form>
      {/if}

      {#if manualPathError}
        <div
          role="alert"
          data-testid="project-path-error"
          class="rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-[11px] leading-snug text-status-danger"
        >
          {manualPathError}
        </div>
      {/if}

      {#if error}
        <div
          role="alert"
          data-testid="projects-load-error"
          class="flex items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-[11px] leading-snug text-status-warning"
        >
          <span class="min-w-0 flex-1 break-words">{error}</span>
          {#if nodeId}
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] shrink-0 px-2.5" : "shrink-0"}
              disabled={loading}
              onclick={() => onLoadKnownProjects(nodeId)}
            >
              Повторить
            </Button>
          {/if}
        </div>
      {/if}
    </div>

    <!-- Scrollable list -->
    <div
      data-testid="projects-list"
      class="picker-list min-h-0 flex-1 overflow-y-auto overscroll-contain px-2 pb-1.5"
    >
      {#if loading && tabPaths.length === 0}
        <div class="px-2 py-3 text-xs text-text-muted">Загрузка проектов…</div>
      {:else if tabPaths.length === 0}
        <div class="px-2 py-2.5 text-xs leading-relaxed text-text-muted">
          {activeTab === "folders"
            ? "Введите абсолютный путь к обычной папке или репозиторию выше."
            : "По умолчанию сессия запускается без проекта. Нажмите «Добавить», чтобы указать путь к папке."}
        </div>
      {:else if filteredPaths.length === 0}
      <div class="px-2 py-3 text-xs text-text-muted">
        Ничего не найдено по запросу «{searchQuery.trim()}».
      </div>
    {:else}
      <div class="space-y-0.5">
        {#each filteredPaths as path (path)}
          {@const checked = pendingSelected.includes(path)}
          {@const coveredBy = coveredMap.get(path)}
          {@const showFull = hasDuplicateProjectBasename(path, allPaths)}
          {@const trailingSpaces = countTrailingWhitespace(path)}
          <button
            type="button"
            data-project-path={path}
            onclick={() => togglePath(path)}
            aria-pressed={checked}
            class="flex w-full items-start gap-2.5 rounded-[7px] px-[9px] py-[6px] text-left transition-colors hover:bg-[#303030] focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'min-h-[36px]'} {checked ? 'bg-[#262626] text-white' : 'bg-transparent text-[#dddddd]'}"
          >
            <span
              class="mt-0.5 inline-flex h-[15px] w-[15px] shrink-0 items-center justify-center rounded-[4px] border {checked
                ? 'border-[#e5e5e5] bg-[#e5e5e5] text-[#151515]'
                : 'border-[#555555] bg-[#1e1e1e]'}"
            >
              {#if checked}
                <Icon name="check" size={11} />
              {/if}
            </span>
            <span class="min-w-0 flex-1">
              <span class="flex min-w-0 flex-wrap items-center gap-1.5">
                <span class="truncate text-[13px] font-medium leading-[18px] text-[#ededed]">
                  {formatProjectBasenameDisplay(path)}
                </span>
                {#if trailingSpaces > 0}
                  <span class="shrink-0 rounded bg-[#232323] px-1 py-0.5 text-[10px] text-status-warning">
                    пробел в конце
                  </span>
                {/if}
                {#if coveredBy}
                  <span class="max-w-full shrink-0 truncate rounded bg-[#232323] px-1.5 py-0.5 text-[10px] text-[#cccccc]">
                    Входит в {formatProjectBasenameDisplay(coveredBy)}
                  </span>
                {/if}
              </span>
              <span
                class="block break-all whitespace-pre-wrap text-[12px] leading-[16px] {showFull
                  ? 'text-[#cccccc]'
                  : 'text-[#aaaaaa]'}"
              >
                {path}{#if trailingSpaces > 0}<span
                    aria-hidden="true"
                    class="select-none text-status-warning">{"␣".repeat(trailingSpaces)}</span
                  >{/if}
              </span>
            </span>
          </button>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Covered nested paths notice (shown before Apply) -->
  {#if reduced.covered.length > 0}
    <div
      data-testid="projects-covered-notice"
      class="shrink-0 border-t border-[#303030] bg-[#191919] px-3.5 py-1.5 text-[12px] leading-snug text-[#cccccc]"
    >
      В запрос пойдёт только родитель (исключено вложенных: {reduced.covered.length}). Для внешней символической ссылки выберите целевую папку отдельно.
    </div>
  {/if}

  <!-- Expandable selected summary -->
  {#if expandedSelected && reduced.effective.length > 0}
    <div
      bind:this={selectedDrawerEl}
      data-testid="projects-selected-drawer"
      class="picker-selected-drawer shrink-0 max-h-[min(120px,24dvh)] space-y-1 overflow-y-auto overscroll-contain border-t border-[#303030] bg-[#191919] px-3 py-2"
    >
      <div class="flex items-center justify-between gap-2 text-[12px] text-[#aaaaaa]">
        <span>В запрос ({reduced.effective.length})</span>
        <button
          type="button"
          onclick={clearAllSelected}
          class="text-[#cccccc] hover:text-white cursor-pointer {isPhone
            ? 'inline-flex min-h-[44px] items-center px-1.5 text-xs'
            : 'text-[12px]'}"
        >
          Без проекта
        </button>
      </div>
      {#each reduced.effective as path (path)}
        {@const trailingSpaces = countTrailingWhitespace(path)}
        <div class="flex items-center justify-between gap-2 rounded-[7px] bg-[#1e1e1e] px-2 py-1 text-xs">
          <div class="min-w-0 flex-1">
            <div class="truncate font-medium text-[#ededed]">
              {formatProjectBasenameDisplay(path)}
            </div>
            <div class="truncate whitespace-pre text-[12px] leading-[16px] text-[#aaaaaa]">
              {path}{#if trailingSpaces > 0}<span
                  aria-hidden="true"
                  class="select-none text-status-warning">{"␣".repeat(trailingSpaces)}</span
                >{/if}
            </div>
          </div>
          <button
            type="button"
            onclick={() => removeSelectedPath(path)}
            aria-label="Убрать проект {path}"
            class="inline-flex shrink-0 items-center justify-center rounded text-[#aaaaaa] hover:bg-[#303030] hover:text-status-danger cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-6 w-6'}"
          >
            <Icon name="x" size={12} />
          </button>
        </div>
      {/each}
    </div>
  {/if}
  </div>

  <!-- Footer -->
  <div class="picker-footer flex shrink-0 flex-wrap items-center justify-between gap-2 border-t border-[#303030] bg-[#171717] px-3 py-[9px]">
    <div class="min-w-0">
      {#if reduced.effective.length === 0}
        <span data-testid="projects-footer-summary" class="text-[12px] text-[#aaaaaa]">
          Без проекта
        </span>
      {:else}
        <button
          type="button"
          data-testid="projects-footer-summary"
          aria-expanded={expandedSelected}
          onclick={toggleExpandedSelected}
          class="inline-flex max-w-full items-center gap-1 rounded-[7px] px-2 py-1 text-[13px] text-[#dddddd] transition-colors hover:bg-[#303030] hover:text-white cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''}"
        >
          <span>
            Выбрано: {reduced.effective.length}
            {#if reduced.covered.length > 0}
              <span class="text-[#aaaaaa]"> (+{reduced.covered.length} влож.)</span>
            {/if}
          </span>
          <Icon
            name={expandedSelected ? "chevron-down" : "chevron-up"}
            size={12}
            class="shrink-0"
          />
        </button>
      {/if}
    </div>

    <div class="flex shrink-0 items-center gap-1.5">
      <button
        type="button"
        onclick={handleApply}
        class="inline-flex items-center justify-center rounded-[7px] bg-[#eeeeee] px-[14px] text-[13px] font-medium text-[#151515] transition-colors hover:bg-white focus-visible:outline-2 focus-visible:outline-[#9ebce3] cursor-pointer {isPhone
          ? 'min-h-[44px] px-4'
          : 'py-[7px]'}"
      >
        Применить
      </button>
    </div>
  </div>
{/snippet}

<Tooltip
  text="Проекты сессии"
  detail={disabledReason}
  disabled={open || !disabledReason}
  placement="bottom"
>
  {#if isPhone}
    <Dialog.Root {open} onOpenChange={handleOpenChange}>
      <Dialog.Trigger>
        {#snippet child({ props })}
          {@render triggerButton(props)}
        {/snippet}
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay
          style="z-index: var(--zavod-z-scrim);"
          class="fixed inset-0 z-[var(--zavod-z-scrim)] bg-[var(--zavod-bg-scrim)]"
        />
        <Dialog.Content
          aria-label="Проекты"
          data-testid="draft-projects-menu"
          onOpenAutoFocus={handleOpenAutoFocus}
          onCloseAutoFocus={handleCloseAutoFocus}
          style="z-index: var(--zavod-z-menu);"
          class="zavod-project-picker-sheet fixed inset-x-0 bottom-0 z-[var(--zavod-z-menu)] flex max-h-[min(86dvh,calc(100dvh-16px))] w-full flex-col overflow-hidden rounded-t-[13px] border-t border-[#383838] bg-[#151515] text-[#ededed] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
        >
          {@render pickerBody()}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  {:else}
    <Popover.Root {open} onOpenChange={handleOpenChange}>
      <Popover.Trigger {disabled}>
        {#snippet child({ props })}
          {@render triggerButton(props)}
        {/snippet}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side="bottom"
          align="start"
          sideOffset={-47}
          alignOffset={-7}
          collisionPadding={8}
          avoidCollisions={true}
          sticky="always"
          data-testid="draft-projects-menu"
          onOpenAutoFocus={handleOpenAutoFocus}
          onCloseAutoFocus={handleCloseAutoFocus}
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] flex w-[min(416px,calc(100vw-24px))] max-h-[min(432px,var(--bits-popover-content-available-height,calc(100dvh-16px)))] flex-col overflow-hidden rounded-[13px] border border-[#383838] bg-[#151515] text-[#ededed] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
        >
          {@render pickerBody()}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  {/if}
</Tooltip>

<style>
  @media (max-height: 520px) {
    :global(.zavod-project-picker-sheet) {
      max-height: calc(100dvh - 12px);
    }

    .picker-main {
      display: block;
      overflow-y: auto;
      overflow-x: hidden;
      overscroll-behavior: contain;
    }

    .picker-list {
      overflow-y: visible;
    }

    .picker-selected-drawer {
      max-height: none;
      overflow-y: visible;
    }

    .picker-footer {
      padding-block: 6px;
    }
  }
</style>
