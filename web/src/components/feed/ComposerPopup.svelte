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
    activeIndex: number;
    anchorEl: HTMLElement | null;
    emptyText?: string;
    footerNote?: string;
    isPhone?: boolean;
    ignoreOutsideEl?: HTMLElement | null;
    textareaEl?: HTMLElement | null;
    onSelect: (item: ComposerPopupItem) => void;
    onInsertReference?: (value: string) => void;
    onProjectFileQueryChange?: (query: string) => void;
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
  let refInputEl = $state<HTMLInputElement | null>(null);
  let projectFileInputEl = $state<HTMLInputElement | null>(null);

  $effect(() => {
    if (!open) {
      subview = null;
      refDraft = "";
      projectFileQuery = "";
    }
  });

  export function openSubview(next: "projects" | "jira" | "mr"): void {
    subview = next;
    refDraft = "";
    projectFileQuery = "";
    if (next === "jira" || next === "mr") {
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
      side="top"
      align="start"
      sideOffset={4}
      collisionPadding={8}
      avoidCollisions={true}
      sticky="always"
      updatePositionStrategy="always"
      trapFocus={false}
      preventScroll={false}
      onOpenAutoFocus={(e) => e.preventDefault()}
      onCloseAutoFocus={(e) => e.preventDefault()}
      onEscapeKeydown={(e) => {
        e.preventDefault();
        onClose();
      }}
      onInteractOutside={handleInteractOutside}
      data-testid="composer-suggestion-popup"
      style="z-index: var(--zavod-z-menu);"
      class="z-[var(--zavod-z-menu)] flex {subview !== null
        ? 'w-[min(480px,calc(100vw-16px))]'
        : wideMode
          ? 'w-[min(440px,calc(100vw-16px))]'
          : 'w-[min(300px,calc(100vw-16px))]'} max-h-[min(340px,var(--bits-popover-content-available-height,calc(100dvh-24px)))] flex-col overflow-hidden rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.3125rem] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
    >
      {#if subview === "projects"}
        {@const multiProject = projectPaths.length > 1}
        <div class="flex min-h-0 flex-1 flex-col gap-1">
          <div class="flex items-center gap-1.5 border-b border-[#303030] pb-1.5">
            <button
              type="button"
              onclick={() => (subview = null)}
              class="inline-flex shrink-0 items-center gap-1.5 rounded-[0.375rem] px-1.5 py-1 text-[0.8125rem] text-[#aaa9a2] hover:bg-[#313131] hover:text-[#eeeeee] cursor-pointer"
            >
              <Icon name="arrow-left" size={14} class="shrink-0" />
              <span>Файлы</span>
            </button>
            {#if projectPaths.length > 0 && onProjectFileQueryChange}
              <input
                bind:this={projectFileInputEl}
                type="text"
                data-testid="composer-project-file-search"
                value={projectFileQuery}
                oninput={(e) => {
                  projectFileQuery = e.currentTarget.value;
                  onProjectFileQueryChange?.(projectFileQuery);
                }}
                onkeydown={(e) => {
                  if (e.key === "Escape") {
                    e.preventDefault();
                    e.stopPropagation();
                    subview = null;
                  }
                }}
                placeholder="Поиск файла по имени или пути…"
                class="h-[1.875rem] min-w-0 flex-1 rounded-[0.4375rem] border border-[#3d3d3d] bg-[#1e1e1e] px-2.5 text-[0.78125rem] text-[#eeeeee] placeholder:text-[#8e8e8e] focus:border-[#9ebce3] focus:outline-none"
              />
            {/if}
          </div>
          {#if projectPaths.length === 0}
            <div class="px-2.5 py-2 text-[0.8125rem] text-[#aaaaaa]">
              Сначала выберите проект
            </div>
          {:else}
            <div class="min-h-0 flex-1 space-y-0.5 overflow-y-auto overscroll-contain">
              {#if projectFileMatches.length > 0}
                {#each projectFileMatches as file (`${file.projectName}:${file.path}`)}
                  {@const slashIdx = file.path.lastIndexOf("/")}
                  {@const fileName = slashIdx >= 0 ? file.path.slice(slashIdx + 1) : file.path}
                  {@const dirPart = slashIdx >= 0 ? file.path.slice(0, slashIdx) : ""}
                  {@const insertValue = multiProject ? `${file.projectName}/${file.path}` : file.path}
                  <button
                    type="button"
                    data-testid="composer-project-file-item"
                    onclick={() => {
                      onSelect({
                        id: `file:${file.projectName}:${file.path}`,
                        kind: "project-file",
                        icon: "file-text",
                        label: fileName,
                        detail: dirPart || file.projectName,
                        badge: multiProject ? file.projectName : undefined,
                        value: insertValue,
                      });
                      subview = null;
                    }}
                    class="flex w-full items-start gap-2.5 rounded-[0.5rem] px-[0.625rem] py-[0.4375rem] text-left text-[#eeeeee] hover:bg-[#313131] cursor-pointer"
                  >
                    <Icon name="file-text" size={15} class="mt-[2px] shrink-0 text-[#9cb8d8]" />
                    <span class="min-w-0 flex-1">
                      <span class="block truncate font-mono text-[0.8125rem] text-[#ededed]">{fileName}</span>
                      {#if dirPart || multiProject}
                        <span class="block truncate font-mono text-[0.71875rem] text-[#9c9b95]">
                          {multiProject ? `${file.projectName}${dirPart ? ` / ${dirPart}` : ""}` : dirPart}
                        </span>
                      {/if}
                    </span>
                  </button>
                {/each}
              {:else if projectFilesLoading}
                <div class="px-2.5 py-2 text-[0.78125rem] text-[#9c9b95]">
                  Поиск файлов…
                </div>
              {:else if projectFileQuery.trim()}
                <div class="px-2.5 py-2 text-[0.78125rem] text-[#9c9b95]">
                  Файлы по запросу не найдены
                </div>
              {/if}

              {#if !projectFileQuery.trim()}
                {#if projectFileMatches.length > 0}
                  <div class="my-1 border-t border-[#2b2b2b]"></div>
                {/if}
                {#each projectPaths as proj (proj.path)}
                  {@const base = proj.name?.trim() || proj.path.split("/").filter(Boolean).pop() || proj.path}
                  <button
                    type="button"
                    onclick={() => {
                      onSelect({
                        id: `project:${proj.path}`,
                        kind: "project-path",
                        icon: "folder",
                        label: base,
                        detail: proj.path,
                        value: proj.path,
                      });
                      subview = null;
                    }}
                    class="flex w-full items-start gap-2.5 rounded-[0.5rem] px-[0.625rem] py-[0.4375rem] text-left text-[#eeeeee] hover:bg-[#313131] cursor-pointer"
                  >
                    <Icon name="folder" size={16} class="mt-[2px] shrink-0 text-[#cccccc]" />
                    <span class="min-w-0 flex-1">
                      <span class="block truncate text-[0.84375rem] text-[#ededed]">{base}</span>
                      <span class="block truncate text-[0.71875rem] text-[#aaaaaa]">{proj.path}</span>
                    </span>
                  </button>
                {/each}
              {/if}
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
              class="flex w-full items-start gap-2.5 rounded-[0.5rem] px-[0.625rem] py-[0.5rem] text-left transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {isPhone
                ? 'min-h-[44px]'
                : ''} {active ? 'bg-[#282828] text-[#eeeeee]' : 'text-[#eeeeee] hover:bg-[#313131]'}"
            >
              <Icon
                name={item.icon}
                size={17}
                class="mt-[2px] shrink-0 text-[#cccccc]"
              />
              <span class="min-w-0 flex-1">
                <span class="flex items-center justify-between gap-2">
                  <span
                    class="min-w-0 truncate text-[0.84375rem] leading-[1.1875rem] font-[450] text-[#ededed] {item.kind ===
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
                    class="block text-[0.75rem] leading-[1rem] text-[#efb17e]"
                  >
                    {item.disabledReason}
                  </span>
                {:else if item.detail}
                  <span class="block break-words text-[0.75rem] leading-[1rem] text-[#aaaaaa]">
                    {item.detail}
                  </span>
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
