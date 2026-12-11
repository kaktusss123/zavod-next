<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick } from "svelte";
  import type {
    ComposerPopupItem,
    ProjectFileMatch,
  } from "../../lib/composerTriggers.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    listId: string;
    title: string;
    items: readonly ComposerPopupItem[];
    projectPaths?: readonly { readonly path: string; readonly name?: string }[];
    projectFileMatches?: readonly ProjectFileMatch[];
    projectFilesLoading?: boolean;
    wideMode?: boolean;
    preferredSide?: "top" | "bottom";
    activeIndex: number;
    anchorEl: HTMLElement | null;
    emptyText?: string;
    footerNote?: string;
    isPhone?: boolean;
    ignoreOutsideEl?: HTMLElement | null;
    textareaEl?: HTMLElement | null;
    onSelect: (item: ComposerPopupItem) => void;
    onInsertReference?: (value: string) => void;
    onProjectFileQueryChange?: (query: string | null) => void;
    onHoverIndex: (index: number) => void;
    onClose: () => void;
  }

  let {
    open,
    listId,
    title,
    items,
    projectPaths = [],
    projectFileMatches = [],
    projectFilesLoading = false,
    wideMode = false,
    preferredSide = "top",
    activeIndex,
    anchorEl,
    emptyText = "Ничего не найдено",
    footerNote,
    isPhone = false,
    ignoreOutsideEl = null,
    textareaEl = null,
    onSelect,
    onInsertReference,
    onProjectFileQueryChange,
    onHoverIndex,
    onClose,
  }: Props = $props();

  let subview = $state<null | "projects" | "jira" | "mr">(null);
  let refDraft = $state("");
  let projectFileQuery = $state("");
  let subviewActiveIndex = $state(0);
  let refInputEl = $state<HTMLInputElement | null>(null);
  let projectFileInputEl = $state<HTMLInputElement | null>(null);

  const subviewMultiProject = $derived.by(() => {
    const names: Record<string, true> = Object.create(null);
    let count = 0;
    for (const p of projectPaths) {
      const n = p.name?.trim() || p.path.split("/").filter(Boolean).pop() || p.path;
      if (n && !names[n]) {
        names[n] = true;
        count += 1;
      }
    }
    for (const f of projectFileMatches) {
      if (f.projectName && !names[f.projectName]) {
        names[f.projectName] = true;
        count += 1;
      }
    }
    return projectPaths.length > 1 || count > 1;
  });

  const subviewEntries = $derived.by<readonly ComposerPopupItem[]>(() => {
    const out: ComposerPopupItem[] = [];
    for (const file of projectFileMatches) {
      const slashIdx = file.path.lastIndexOf("/");
      const fileName = slashIdx >= 0 ? file.path.slice(slashIdx + 1) : file.path;
      const dirPart = slashIdx >= 0 ? file.path.slice(0, slashIdx) : "";
      const insertValue = subviewMultiProject
        ? `${file.projectName}/${file.path}`
        : file.path;
      out.push({
        id: `file:${file.fullPath || `${file.projectName}:${file.path}`}`,
        kind: "project-file",
        icon: "file-text",
        label: fileName,
        detail: dirPart,
        badge: subviewMultiProject ? file.projectName : undefined,
        value: insertValue,
      });
    }
    if (!projectFileQuery.trim()) {
      for (const proj of projectPaths) {
        const base =
          proj.name?.trim() ||
          proj.path.split("/").filter(Boolean).pop() ||
          proj.path;
        out.push({
          id: `project:${proj.path}`,
          kind: "project-path",
          icon: "folder",
          label: base,
          detail: proj.path,
          badge: "проект",
          value: proj.path,
        });
      }
    }
    return out;
  });

  function exitProjectsSubview(restoreTextareaFocus = false): void {
    subview = null;
    projectFileQuery = "";
    subviewActiveIndex = 0;
    onProjectFileQueryChange?.(null);
    if (restoreTextareaFocus) {
      void tick().then(() => {
        if (textareaEl instanceof HTMLElement) {
          textareaEl.focus();
        }
      });
    }
  }

  $effect(() => {
    if (!open) {
      if (subview === "projects") {
        onProjectFileQueryChange?.(null);
      }
      subview = null;
      refDraft = "";
      projectFileQuery = "";
      subviewActiveIndex = 0;
    }
  });

  $effect(() => {
    if (subviewActiveIndex >= subviewEntries.length) {
      subviewActiveIndex = 0;
    }
  });

  $effect(() => {
    if (!open || subview !== "projects" || subviewActiveIndex < 0 || subviewActiveIndex >= subviewEntries.length) {
      return;
    }
    const idx = subviewActiveIndex;
    void tick().then(() => {
      const optionEl = document.getElementById(`${listId}-subview-option-${idx}`);
      if (optionEl && typeof optionEl.scrollIntoView === "function") {
        optionEl.scrollIntoView({ block: "nearest" });
      }
    });
  });

  export function openSubview(next: "projects" | "jira" | "mr"): void {
    subview = next;
    refDraft = "";
    projectFileQuery = "";
    subviewActiveIndex = 0;
    if (next === "jira" || next === "mr") {
      onProjectFileQueryChange?.(null);
      void tick().then(() => refInputEl?.focus());
    } else if (next === "projects") {
      onProjectFileQueryChange?.("");
      void tick().then(() => projectFileInputEl?.focus());
    }
  }

  function submitReference(): void {
    const trimmed = refDraft.trim();
    if (!trimmed) return;
    onInsertReference?.(trimmed);
    subview = null;
    refDraft = "";
  }

  $effect(() => {
    if (!open || activeIndex < 0 || activeIndex >= items.length) return;
    const idx = activeIndex;
    void tick().then(() => {
      const optionEl = document.getElementById(`${listId}-option-${idx}`);
      if (optionEl && typeof optionEl.scrollIntoView === "function") {
        optionEl.scrollIntoView({ block: "nearest" });
      }
    });
  });

  function handleOpenChange(next: boolean): void {
    if (!next && open) {
      onClose();
    }
  }

  function handleInteractOutside(event: PointerEvent): void {
    const target = event.target;
    if (
      target instanceof Node &&
      (ignoreOutsideEl?.contains(target) || textareaEl?.contains(target))
    ) {
      event.preventDefault();
    }
  }
</script>

<Popover.Root {open} onOpenChange={handleOpenChange}>
  <Popover.Portal>
    <Popover.Content
      customAnchor={anchorEl}
      side={preferredSide}
      align="start"
      sideOffset={4}
      collisionPadding={{ top: 56, bottom: 8, left: 8, right: 8 }}
      avoidCollisions={true}
      sticky="always"
      updatePositionStrategy="always"
      trapFocus={false}
      preventScroll={false}
      onOpenAutoFocus={(e) => e.preventDefault()}
      onCloseAutoFocus={(e) => e.preventDefault()}
      onEscapeKeydown={(e) => {
        e.preventDefault();
        if (subview === "projects") {
          exitProjectsSubview(false);
        }
        onClose();
      }}
      onInteractOutside={handleInteractOutside}
      data-testid="composer-suggestion-popup"
      style="z-index: var(--zavod-z-menu);"
      class="z-[var(--zavod-z-menu)] flex {subview !== null
        ? 'w-[min(480px,calc(100vw-16px))]'
        : wideMode
          ? 'w-[min(440px,calc(100vw-16px))]'
          : 'w-[min(300px,calc(100vw-16px))]'} max-h-[min(380px,var(--bits-popover-content-available-height,calc(100dvh-72px)))] flex-col overflow-hidden rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.3125rem] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
    >
      {#if subview === "projects"}
        <div class="flex min-h-0 flex-1 flex-col gap-1">
          <div class="flex items-center gap-1.5 border-b border-[#303030] pb-1.5">
            <button
              type="button"
              onclick={() => exitProjectsSubview(false)}
              class="inline-flex shrink-0 items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#aaa9a2] hover:bg-[#313131] hover:text-[#eeeeee] cursor-pointer"
            >
              <Icon name="arrow-left" size={14} class="shrink-0" />
              <span>Файлы</span>
            </button>
            {#if projectPaths.length > 0 && onProjectFileQueryChange}
              <input
                bind:this={projectFileInputEl}
                type="text"
                aria-label="Поиск файла в проекте"
                data-testid="composer-project-file-search"
                value={projectFileQuery}
                oninput={(e) => {
                  projectFileQuery = e.currentTarget.value;
                  subviewActiveIndex = 0;
                  onProjectFileQueryChange?.(projectFileQuery);
                }}
                onkeydown={(e) => {
                  if (e.key === "ArrowDown" && subviewEntries.length > 0) {
                    e.preventDefault();
                    subviewActiveIndex = (subviewActiveIndex + 1) % subviewEntries.length;
                  } else if (e.key === "ArrowUp" && subviewEntries.length > 0) {
                    e.preventDefault();
                    subviewActiveIndex =
                      (subviewActiveIndex - 1 + subviewEntries.length) % subviewEntries.length;
                  } else if (e.key === "Enter" && subviewEntries.length > 0) {
                    e.preventDefault();
                    const picked = subviewEntries[subviewActiveIndex] ?? subviewEntries[0];
                    if (picked) {
                      onSelect(picked);
                      exitProjectsSubview(true);
                    }
                  } else if (e.key === "Escape") {
                    e.preventDefault();
                    e.stopPropagation();
                    exitProjectsSubview(true);
                    onClose();
                  }
                }}
                placeholder="Поиск файла по имени или пути…"
                class="h-[1.875rem] min-w-0 flex-1 rounded-[0.4375rem] border border-[#3d3d3d] bg-[#1e1e1e] px-2.5 text-[0.78125rem] text-[#eeeeee] placeholder:text-[#8e8e8e] focus:border-[#6e6d68] focus:outline-none"
              />
            {/if}
          </div>
          {#if projectPaths.length === 0}
            <div class="px-2.5 py-2 text-[0.8125rem] text-[#aaaaaa]">
              Сначала выберите проект
            </div>
          {:else}
            <div
              role="listbox"
              aria-label="Файлы проекта"
              class="min-h-0 flex-1 space-y-0.5 overflow-y-auto overscroll-contain"
            >
              {#if subviewEntries.length > 0}
                {#each subviewEntries as entry, idx (entry.id)}
                  {@const isSelected = idx === subviewActiveIndex}
                  <button
                    id={`${listId}-subview-option-${idx}`}
                    type="button"
                    role="option"
                    aria-selected={isSelected}
                    data-testid={entry.kind === "project-file"
                      ? "composer-project-file-item"
                      : "composer-project-root-item"}
                    onpointerenter={() => {
                      subviewActiveIndex = idx;
                    }}
                    onclick={() => {
                      onSelect(entry);
                      exitProjectsSubview(true);
                    }}
                    class="flex w-full items-center gap-2.5 rounded-[0.5rem] px-[0.625rem] py-[0.375rem] text-left text-[#eeeeee] cursor-pointer {isSelected
                      ? 'bg-[#282828]'
                      : 'hover:bg-[#313131]'}"
                  >
                    <Icon
                      name={entry.icon}
                      size={15}
                      class="shrink-0 {entry.kind === 'project-file'
                        ? 'text-[#9cb8d8]'
                        : 'text-[#cccccc]'}"
                    />
                    <span class="min-w-0 flex-1">
                      <span
                        class="block truncate text-[0.8125rem] text-[#ededed] {entry.kind ===
                        'project-file'
                          ? 'font-mono'
                          : ''}"
                      >
                        {entry.label}
                      </span>
                      {#if entry.detail}
                        <span class="block truncate font-mono text-[0.71875rem] text-[#9c9b95]">
                          {entry.detail}
                        </span>
                      {/if}
                    </span>
                    {#if entry.badge}
                      <span class="shrink-0 rounded-[0.25rem] bg-[#242423] px-1.5 py-[1px] text-[0.65625rem] text-[#a5a49c]">
                        {entry.badge}
                      </span>
                    {/if}
                  </button>
                {/each}
              {:else if projectFilesLoading}
                <div class="px-2.5 py-2 text-[0.78125rem] text-[#9c9b95]">
                  Поиск файлов…
                </div>
              {:else}
                <div class="px-2.5 py-2 text-[0.78125rem] text-[#9c9b95]">
                  Файлы по запросу не найдены
                </div>
              {/if}
            </div>
            <div class="mt-0.5 shrink-0 border-t border-[#2c2c2c] px-2 pt-1 pb-0.5 text-[0.71875rem] text-[#8e8e88]">
              ↑↓ выбор · Enter вставить · Esc закрыть
            </div>
          {/if}
        </div>
      {:else if subview === "jira"}
        {@const jiraKey = refDraft.trim() || "PROJ-123"}
        <div class="flex flex-col gap-1.5 p-1">
          <div class="flex items-center justify-between gap-2 border-b border-[#303030] pb-1.5">
            <button
              type="button"
              onclick={() => (subview = null)}
              class="inline-flex items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#cccccc] hover:bg-[#313131] hover:text-[#eeeeee] cursor-pointer"
            >
              <Icon name="chevron-left" size={14} class="shrink-0" />
              <span>Задачи</span>
            </button>
            <input
              bind:this={refInputEl}
              type="text"
              bind:value={refDraft}
              placeholder="Ключ или ссылка (например, PROJ-123)"
              onkeydown={(e) => {
                if (e.key === "Escape") {
                  e.preventDefault();
                  e.stopPropagation();
                  subview = null;
                } else if (e.key === "Enter" && refDraft.trim()) {
                  e.preventDefault();
                  submitReference();
                }
              }}
              class="h-[1.875rem] min-w-0 flex-1 rounded-[0.4375rem] border border-[#3d3d3d] bg-[#1e1e1e] px-2.5 text-[0.78125rem] text-[#eeeeee] placeholder:text-[#8e8e8e] focus:border-[#9ebce3] focus:outline-none"
            />
          </div>
          <button
            type="button"
            onclick={() => {
              onSelect({
                id: `jira:${jiraKey}`,
                kind: "jira-link",
                icon: "circle-dot",
                label: jiraKey,
                detail: "Только ссылка",
                value: jiraKey,
              });
              subview = null;
            }}
            class="flex w-full items-center justify-between gap-3 rounded-[0.5rem] px-[0.625rem] py-[0.5rem] text-left text-[#eeeeee] hover:bg-[#313131] cursor-pointer"
          >
            <span class="min-w-0 flex-1">
              <span class="block truncate text-[0.84375rem] text-[#ededed]">{jiraKey}</span>
              <span class="block truncate text-[0.75rem] text-[#aaaaaa]">Вставить ключ или ссылку на задачу</span>
            </span>
            <span class="shrink-0 text-[0.71875rem] text-[#aaaaaa]">Только ссылка</span>
          </button>
          <button
            type="button"
            onclick={() => {
              onSelect({
                id: `jira-desc:${jiraKey}`,
                kind: "jira-link",
                icon: "circle-dot",
                label: `${jiraKey} с описанием`,
                detail: "Добавить снимок",
                value: `${jiraKey} (добавь контекст и описание задачи)`,
              });
              subview = null;
            }}
            class="flex w-full items-center justify-between gap-3 rounded-[0.5rem] px-[0.625rem] py-[0.5rem] text-left text-[#eeeeee] hover:bg-[#313131] cursor-pointer"
          >
            <span class="min-w-0 flex-1">
              <span class="block truncate text-[0.84375rem] text-[#ededed]">{jiraKey} с описанием</span>
              <span class="block truncate text-[0.75rem] text-[#aaaaaa]">Сохранить текст задачи с сообщением</span>
            </span>
            <span class="shrink-0 text-[0.71875rem] text-[#aaaaaa]">Добавить снимок</span>
          </button>
        </div>
      {:else if subview === "mr"}
        <div class="flex flex-col gap-1.5 p-1">
          <div class="flex items-center justify-between gap-2 border-b border-[#303030] pb-1.5">
            <button
              type="button"
              onclick={() => (subview = null)}
              class="inline-flex items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#cccccc] hover:bg-[#313131] hover:text-[#eeeeee] cursor-pointer"
            >
              <Icon name="chevron-left" size={14} class="shrink-0" />
              <span>MR и PR</span>
            </button>
          </div>
          <button
            type="button"
            onclick={() => {
              subview = null;
              onClose();
            }}
            class="flex w-full items-center justify-between gap-3 rounded-[0.5rem] px-[0.625rem] py-[0.5rem] text-left text-[#eeeeee] hover:bg-[#313131] cursor-pointer"
          >
            <span class="min-w-0 flex-1">
              <span class="block text-[0.84375rem] text-[#ededed]">Вставьте адрес в сообщение</span>
              <span class="block text-[0.75rem] leading-[1.0625rem] text-[#aaaaaa]">
                Содержимое запроса не загружается. Отдельный синтаксис пока не выбран.
              </span>
            </span>
            <span class="shrink-0 text-[0.71875rem] text-[#aaaaaa]">К тексту</span>
          </button>
        </div>
      {:else if items.length === 0}
        <div class="px-2.5 py-2 text-[0.8125rem] text-[#aaaaaa]">
          {emptyText}
        </div>
      {:else}
        <div
          id={listId}
          role="listbox"
          aria-label={title}
          class="min-h-0 flex-1 space-y-0.5 overflow-y-auto overscroll-contain"
        >
          {#each items as item, index (item.id)}
            {@const active = index === activeIndex}
            {@const reasonId =
              item.disabled && item.disabledReason
                ? `${listId}-option-${index}-reason`
                : undefined}
              <button
                id={`${listId}-option-${index}`}
                type="button"
                role="option"
                aria-selected={active}
                aria-disabled={item.disabled ? "true" : undefined}
                aria-describedby={reasonId}
                disabled={item.disabled}
                title={item.kind === "command" && !item.disabled ? item.detail : undefined}
                data-testid="composer-popup-item"
                data-item-kind={item.kind}
                data-command-id={item.commandId}
                onpointerenter={() => {
                  if (!item.disabled) onHoverIndex(index);
                }}
                onmousedown={(e) => {
                  // Keep textarea focus when clicking an option from @ or / trigger.
                  e.preventDefault();
                }}
                onclick={() => {
                  if (item.disabled) return;
                  if (item.kind === "project-submenu") {
                    openSubview("projects");
                    return;
                  }
                  if (item.kind === "jira-link") {
                    openSubview("jira");
                    return;
                  }
                  if (item.kind === "mr-link") {
                    openSubview("mr");
                    return;
                  }
                  onSelect(item);
                }}
                class="flex w-full items-center gap-2.5 rounded-[0.5rem] px-[0.625rem] {wideMode
                  ? item.kind === 'command' && !item.disabled
                    ? 'py-[0.3125rem]'
                    : 'py-[0.375rem]'
                  : 'py-[0.5rem]'} text-left transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {isPhone
                  ? 'min-h-[44px]'
                  : ''} {active ? 'bg-[#282828] text-[#eeeeee]' : 'text-[#eeeeee] hover:bg-[#313131]'}"
              >
                <Icon
                  name={item.icon}
                  size={wideMode ? 15 : 17}
                  class="shrink-0 text-[#cccccc]"
                />
                <span class="min-w-0 flex-1">
                  <span class="flex items-center justify-between gap-2">
                    <span
                      class="min-w-0 truncate text-[0.84375rem] leading-[1.15rem] font-[450] text-[#ededed] {item.kind ===
                        'project-file' || item.kind === 'harness-command'
                        ? 'font-mono text-[0.8125rem]'
                        : ''}"
                    >
                      {item.label}
                    </span>
                    {#if item.badge}
                      <span
                        data-testid="composer-popup-item-badge"
                        class="shrink-0 rounded-[0.25rem] bg-[#242423] px-1.5 py-[1px] text-[0.65625rem] leading-[0.95rem] text-[#a5a49c]"
                      >
                        {item.badge}
                      </span>
                    {/if}
                  </span>
                  {#if item.disabled && item.disabledReason}
                    <span
                      id={reasonId}
                      class="block truncate text-[0.71875rem] leading-[1rem] text-[#efb17e]"
                    >
                      {item.disabledReason}
                    </span>
                  {:else if item.detail && (item.kind !== "command" || !wideMode)}
                    <span
                      class="block {wideMode ? 'truncate' : 'break-words'} text-[0.71875rem] leading-[1rem] text-[#9c9b95]"
                    >
                      {item.detail}
                    </span>
                  {:else if item.detail}
                    <span class="sr-only"> {item.detail}</span>
                  {/if}
                </span>
              {#if (item.kind === "project-submenu" || item.kind === "jira-link" || item.kind === "mr-link") && !item.disabled}
                <span
                  aria-hidden="true"
                  class="shrink-0 self-center text-[1.125rem] leading-none text-[#aaaaaa]"
                >›</span>
              {/if}
            </button>
          {/each}
        </div>
      {/if}

      {#if footerNote}
        <div class="mt-1 shrink-0 border-t border-[#333333] px-2.5 pt-1.5 pb-1 text-[0.75rem] leading-snug text-[#bfbfbf]">
          {footerNote}
        </div>
      {/if}
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>
