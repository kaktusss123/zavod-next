<script lang="ts">
  import { Dialog, Tooltip as BitsTooltip } from "bits-ui";
  import Delete from "lucide-svelte/icons/delete";
  import Search from "lucide-svelte/icons/search";
  import WifiOff from "lucide-svelte/icons/wifi-off";
  import X from "lucide-svelte/icons/x";
  import { tick } from "svelte";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import { isScheduleFailure, scheduleLabel } from "../../lib/schedulePresentation.js";
  import {
    splitHighlightSegments,
    type PaletteItem,
    type PaletteSnoozeInfo,
    type SearchPaletteResult,
  } from "../../lib/searchPalette.js";
  import type { SessionSearchArea } from "../../lib/sessionSearch.js";
  import {
    formatSnoozeRemaining,
    formatSnoozeUntil,
    type SnoozeStore,
  } from "../../stores/snooze.svelte.js";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";

  interface Props {
    open: boolean;
    query: string;
    selectedIndex: number;
    result: SearchPaletteResult;
    snooze?: SnoozeStore;
    isPhone?: boolean;
    selectQueryOnOpen?: boolean;
    onQueryChange: (next: string) => void;
    onSelectedIndexChange: (index: number) => void;
    onClearNodeFilter: () => void;
    onSelectItem: (item: PaletteItem) => void;
    onJumpToPhrase: (
      item: Extract<PaletteItem, { kind: "session" }>,
    ) => void;
    onScrollTopChange?: (scrollTop: number) => void;
    initialScrollTop?: number;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    query,
    selectedIndex,
    result,
    snooze,
    isPhone = false,
    selectQueryOnOpen = false,
    onQueryChange,
    onSelectedIndexChange,
    onClearNodeFilter,
    onSelectItem,
    onJumpToPhrase,
    onScrollTopChange,
    initialScrollTop = 0,
    onClose,
    onAfterClose,
  }: Props = $props();

  const uid = $props.id();
  const listboxId = `${uid}-palette-listbox`;
  const sessionsGroupHeadingId = `${uid}-palette-sessions-heading`;
  const filesGroupHeadingId = `${uid}-palette-files-heading`;
  const commandsGroupHeadingId = `${uid}-palette-commands-heading`;
  const settingsGroupHeadingId = `${uid}-palette-settings-heading`;

  let inputEl = $state<HTMLInputElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);
  let nowMs = $state(Date.now());
  let keyboardNav = $state(true);
  let lastPointer: { x: number; y: number } | null = null;

  $effect(() => {
    if (!open) return;
    keyboardNav = true;
    lastPointer = null;
    nowMs = Date.now();
    const timer = setInterval(() => {
      nowMs = Date.now();
    }, 30_000);
    return () => clearInterval(timer);
  });

  const clampedIndex = $derived(
    result.items.length === 0
      ? -1
      : Math.max(0, Math.min(selectedIndex, result.items.length - 1)),
  );

  const activeOptionId = $derived(
    clampedIndex >= 0 ? `${uid}-palette-opt-${clampedIndex}` : undefined,
  );

  interface IndexedPaletteEntry<T extends PaletteItem = PaletteItem> {
    readonly index: number;
    readonly item: T;
  }

  const groupedItems = $derived.by(() => {
    const sessions: IndexedPaletteEntry<Extract<PaletteItem, { kind: "session" }>>[] = [];
    const files: IndexedPaletteEntry<Extract<PaletteItem, { kind: "file" }>>[] = [];
    const commands: IndexedPaletteEntry<Extract<PaletteItem, { kind: "command" }>>[] = [];
    const settings: IndexedPaletteEntry<Extract<PaletteItem, { kind: "setting" }>>[] = [];

    result.items.forEach((item, index) => {
      if (item.kind === "session") {
        sessions.push({ index, item });
      } else if (item.kind === "file") {
        files.push({ index, item });
      } else if (item.kind === "command") {
        commands.push({ index, item });
      } else {
        settings.push({ index, item });
      }
    });

    return { sessions, files, commands, settings };
  });

  const showOfflineNotice = $derived(
    result.offlineNodes.length > 0 || Boolean(result.wsDisconnected),
  );

  function optionId(index: number): string {
    return `${uid}-palette-opt-${index}`;
  }

  function ariaDescription(node: HTMLElement, value: string | undefined) {
    const apply = (next: string | undefined) => {
      if (next) {
        node.setAttribute("aria-description", next);
      } else {
        node.removeAttribute("aria-description");
      }
    };
    apply(value);
    return {
      update: apply,
      destroy: () => {
        node.removeAttribute("aria-description");
      },
    };
  }

  function resolveSessionSnooze(
    item: Extract<PaletteItem, { kind: "session" }>,
  ): PaletteSnoozeInfo | null {
    if (item.archived) return null;
    if (snooze) {
      const entry = snooze.get(item.nodeId, item.sessionId, nowMs);
      if (!entry) return null;
      return entry.kind === "forever"
        ? { mode: "forever" }
        : { mode: "until", untilMs: entry.untilMs };
    }
    if (item.snooze) {
      if (item.snooze.mode === "until" && item.snooze.untilMs <= nowMs) {
        return null;
      }
      return item.snooze;
    }
    return null;
  }

  function sessionSignalColor(
    item: Extract<PaletteItem, { kind: "session" }>,
    itemSnooze: PaletteSnoozeInfo | null,
  ): string | null {
    if (item.offline || item.archived || itemSnooze !== null) {
      return null;
    }
    switch (item.tone) {
      case "running":
        return "var(--zavod-status-running)";
      case "result":
        return "var(--zavod-accent)";
      case "attention":
        return "var(--zavod-status-waiting)";
      case "error":
        return "var(--zavod-status-danger)";
      case "calm":
        return null;
    }
  }

  function sessionIconToneClass(
    item: Extract<PaletteItem, { kind: "session" }>,
    itemSnooze: PaletteSnoozeInfo | null,
  ): string {
    if (item.offline || item.archived || itemSnooze !== null || item.tone === "calm") {
      return "palIconMutedL";
    }
    return "";
  }

  function phraseAreaPrefix(area: SessionSearchArea): string {
    switch (area) {
      case "assistant":
        return "Агент";
      case "user":
        return "Вы";
      case "tool_output":
        return "Вывод";
      case "tool_summary":
        return "Команда";
      case "thinking":
        return "Мысли";
    }
  }

  function shouldShowInlineMatchReason(
    item: Extract<PaletteItem, { kind: "session" }>,
  ): boolean {
    if (!item.matchReason || item.phraseJump) return false;
    if (item.matchReason === "Название" || item.matchReason === "Недавняя") {
      return false;
    }
    if (item.matchReason.startsWith("Проект:") && item.projectLabel) {
      return false;
    }
    return true;
  }

  async function focusSearchInput(): Promise<void> {
    await tick();
    if (!open || !inputEl?.isConnected) return;
    restoreFocusWithoutTooltip(inputEl);
    if (selectQueryOnOpen && query.length > 0) {
      inputEl.select();
    }
    if (listEl && initialScrollTop > 0) {
      listEl.scrollTop = initialScrollTop;
    }
  }

  $effect(() => {
    const idx = clampedIndex;
    if (!open || !listEl || idx < 0 || !keyboardNav) return;
    const row = listEl.querySelector<HTMLElement>(`[data-palette-index="${idx}"]`);
    row?.scrollIntoView?.({ block: "nearest" });
  });

  function handleDialogPointerMove(event: PointerEvent): void {
    if (event.pointerType === "touch") return;
    if (lastPointer === null) {
      lastPointer = { x: event.clientX, y: event.clientY };
      return;
    }
    if (
      Math.abs(event.clientX - lastPointer.x) < 1 &&
      Math.abs(event.clientY - lastPointer.y) < 1
    ) {
      return;
    }
    lastPointer = { x: event.clientX, y: event.clientY };
    keyboardNav = false;

    if (!(event.target instanceof Element)) return;
    const option = event.target.closest<HTMLElement>('[role="option"]');
    const row = option?.closest<HTMLElement>("[data-palette-index]");
    if (!row || !listEl?.contains(row)) return;
    const idx = Number(row.dataset.paletteIndex);
    if (Number.isInteger(idx) && idx >= 0 && idx < result.items.length && idx !== clampedIndex) {
      onSelectedIndexChange(idx);
    }
  }

  function handleKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    const total = result.items.length;
    if (event.key === "ArrowDown") {
      event.preventDefault();
      if (total > 0) {
        keyboardNav = true;
        onSelectedIndexChange((clampedIndex + 1) % total);
      }
      return;
    }
    if (event.key === "ArrowUp") {
      event.preventDefault();
      if (total > 0) {
        keyboardNav = true;
        onSelectedIndexChange((clampedIndex - 1 + total) % total);
      }
      return;
    }
    if (event.key === "Enter") {
      if (clampedIndex >= 0 && clampedIndex < total) {
        event.preventDefault();
        onSelectItem(result.items[clampedIndex]!);
      }
    }
  }
</script>

{#snippet highlighted(text: string)}
  {#each splitHighlightSegments(text, query) as segment, segIdx (segIdx)}
    {#if segment.match}
      <mark class="palMarkL">{segment.text}</mark>
    {:else}
      {segment.text}
    {/if}
  {/each}
{/snippet}

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="command-palette-backdrop"
      style="z-index: calc(var(--zavod-z-modal) + 9);"
      class="zavod-palette-backdrop"
    />
    <Dialog.Content
      aria-describedby={undefined}
      data-testid="command-palette"
      onpointermove={handleDialogPointerMove}
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusSearchInput();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: calc(var(--zavod-z-modal) + 10);"
      class="zavod-palette-dialog {isPhone ? 'is-phone' : ''}"
    >
      <Dialog.Title class="sr-only">Общий поиск и команды</Dialog.Title>

      <header class="palHeadL">
        <span class="palSearchIcoL" aria-hidden="true">
          <Search size={16} />
        </span>
        <input
          bind:this={inputEl}
          type="text"
          role="combobox"
          aria-expanded="true"
          aria-autocomplete="list"
          aria-controls={listboxId}
          aria-activedescendant={activeOptionId}
          data-testid="command-palette-input"
          aria-label="Поиск задач, сообщений, файлов и настроек"
          value={query}
          oninput={(event) => {
            keyboardNav = true;
            onQueryChange(event.currentTarget.value);
            onSelectedIndexChange(0);
          }}
          onkeydown={handleKeydown}
          placeholder="Найти сессию или настройку"
          class="palInputL"
        />
        {#if result.activeNodeFilterName}
          <button
            type="button"
            data-testid="command-palette-remove-node-filter"
            aria-label="Снять фильтр узла: {result.activeNodeFilterName}"
            onclick={onClearNodeFilter}
            class="scopeL"
          >
            <span class="scopeIcoL" aria-hidden="true">
              <Icon name="server" size={12} />
            </span>
            <span class="scopeNameL">{result.activeNodeFilterName}</span>
            <span class="scopeX" aria-hidden="true">
              <X size={11} />
            </span>
          </button>
        {/if}
        <div class="palHeadActionsL">
          {#if query}
            <button
              type="button"
              data-testid="command-palette-clear-btn"
              aria-label="Очистить запрос"
              onclick={() => {
                keyboardNav = true;
                onQueryChange("");
                onSelectedIndexChange(0);
                inputEl?.focus();
              }}
              class="zavod-palette-icon-btn"
            >
              <Delete size={15} />
            </button>
          {/if}
          <Dialog.Close
            aria-label="Закрыть палитру"
            class="zavod-palette-icon-btn"
          >
            <X size={15} />
          </Dialog.Close>
        </div>
      </header>

      {#if showOfflineNotice || result.serverSearchLoading}
        <div data-testid="command-palette-filters" class="palNoticesL">
          {#if result.wsDisconnected}
            <div data-testid="command-palette-offline-indicator" class="noticeL">
              <WifiOff size={14} />
              <span>Нет связи с сервером</span>
            </div>
          {:else if result.offlineNodes.length > 0}
            <div data-testid="command-palette-offline-indicator" class="noticeL">
              <WifiOff size={14} />
              <span>Недоступно узлов: {result.offlineNodes.length}</span>
            </div>
          {/if}
          {#if result.serverSearchLoading}
            <div data-testid="command-palette-server-loading" class="noticeL palSearchLoadingL">
              <Icon name="loader-circle" size={13} class="animate-spin" />
              <span>Поиск по сообщениям…</span>
            </div>
          {/if}
        </div>
      {/if}

      <BitsTooltip.Provider delayDuration={300}>
      <div
        bind:this={listEl}
        id={listboxId}
        data-testid="command-palette-list"
        role="listbox"
        aria-label="Результаты поиска"
        onscroll={() => {
          if (listEl) onScrollTopChange?.(listEl.scrollTop);
        }}
        class="resultsL {keyboardNav ? 'isKeyboardNav' : ''}"
      >
        {#if result.items.length === 0}
          <div data-testid="command-palette-empty" class="emptyL">
            {result.serverSearchLoading
              ? "Идёт поиск по сообщениям…"
              : "Ничего не найдено"}
          </div>
        {:else}
          {#if groupedItems.sessions.length > 0}
            <div
              role="group"
              aria-labelledby={result.isEmptyQuery
                ? sessionsGroupHeadingId
                : undefined}
              aria-label={result.isEmptyQuery ? undefined : "Сессии"}
            >
              {#if result.isEmptyQuery}
                <div
                  id={sessionsGroupHeadingId}
                  role="presentation"
                  class="secHeadL"
                >
                  Недавние
                </div>
              {/if}
              {#each groupedItems.sessions as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                {@const itemSnooze = resolveSessionSnooze(item)}
                {@const signal = sessionSignalColor(item, itemSnooze)}
                {@const hasRightMeta =
                  item.activityBars.kind === "active" ||
                  item.activityBars.kind === "error" ||
                  itemSnooze?.mode === "until" ||
                  item.archived ||
                  item.offline}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="session"
                  data-testid="command-palette-item"
                  data-old={item.offline || item.archived ? "true" : "false"}
                  data-snooze={itemSnooze?.mode ?? undefined}
                  data-st={signal ? item.tone : "idle"}
                  style:--signal={signal ?? undefined}
                  class="rowL sessionZ {active ? 'activeL' : ''} {item.archived
                    ? 'isArchL'
                    : ''} {item.phraseJump ? 'hasJumpL' : ''}"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    use:ariaDescription={itemSnooze?.mode === "forever"
                      ? item.waitLabel ?? "Отложено без срока"
                      : undefined}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    class="pickL"
                  >
                    <div class="palMainL">
                      <span class="palIconBoxL {sessionIconToneClass(item, itemSnooze)}">
                        <ExecutorIcon
                          harness={item.harness}
                          size={15}
                          variant="status"
                        />
                      </span>

                      <div class="palBodyL">
                        <div class="palTopL">
                          <span class="palTitleL">
                            {@render highlighted(item.title)}
                          </span>
                          {#if hasRightMeta}
                            <span class="palRightL">
                              {#if item.activityBars.kind === "active"}
                                <span
                                  data-testid="palette-activity-bars"
                                  aria-label={item.activityBars.label}
                                  class="barsZ"
                                >
                                  {#each Array.from({ length: item.activityBars.count }, (_, barIdx) => barIdx) as barIdx (barIdx)}
                                    <i></i>
                                  {/each}
                                </span>
                              {:else if item.activityBars.kind === "error"}
                                <span
                                  data-testid="palette-activity-bars"
                                  aria-label={item.activityBars.label}
                                  class="barsZ"
                                >
                                  <i class="barFaultZ"></i>
                                </span>
                              {/if}
                              {#if itemSnooze?.mode === "until"}
                                {@const snoozeRemaining = formatSnoozeRemaining(itemSnooze.untilMs, nowMs)}
                                {@const snoozeUntilText = formatSnoozeUntil(itemSnooze.untilMs, nowMs)}
                                <BitsTooltip.Root>
                                  <BitsTooltip.Trigger>
                                    {#snippet child({ props })}
                                      <span
                                        {...props}
                                        data-testid="palette-snooze-badge"
                                        data-snooze-until={snoozeUntilText}
                                        aria-label={snoozeUntilText}
                                        class="palSnoozeL"
                                      >
                                        <Icon name="alarm-clock" size={16} />
                                        <span>{snoozeRemaining}</span>
                                      </span>
                                    {/snippet}
                                  </BitsTooltip.Trigger>
                                  <BitsTooltip.Portal>
                                    <BitsTooltip.Content
                                      side="top"
                                      sideOffset={6}
                                      role="tooltip"
                                      style="z-index: calc(var(--zavod-z-modal) + 20);"
                                    >
                                      {#snippet child({ wrapperProps, props })}
                                        <div
                                          {...wrapperProps}
                                          style={mergeFloatingStyle(wrapperProps.style, "calc(var(--zavod-z-modal) + 20)")}
                                        >
                                          <div {...props} class="zavod-palette-snooze-tip">
                                            {snoozeUntilText}
                                          </div>
                                        </div>
                                      {/snippet}
                                    </BitsTooltip.Content>
                                  </BitsTooltip.Portal>
                                </BitsTooltip.Root>
                              {/if}
                              {#if item.archived}
                                <span class="palTagL">
                                  <Icon name="archive" size={11} />
                                  Архив
                                </span>
                              {/if}
                              {#if item.offline}
                                <span class="palTagL palTagWarnL">Офлайн</span>
                              {/if}
                            </span>
                          {/if}
                        </div>

                        <div class="palMetaL">
                          <span class="nodeZ" aria-hidden="true">
                            <NodeIcon
                              icon={item.nodeIcon ?? (item.isLocalNode ? "laptop" : "server")}
                              color={item.offline ? "" : (item.nodeColor ?? "")}
                              size={13}
                              dim={item.offline}
                            />
                          </span>
                          <span class="palIdL">
                            {@render highlighted(item.nodeLabel)}{#if item.projectLabel}&nbsp;· {@render highlighted(item.projectLabel)}{/if}{#if item.disambiguator && item.disambiguator !== item.projectLabel}&nbsp;· <span class="palDisambigL">{item.disambiguator}</span>{/if}
                          </span>
                        </div>
                        {#if item.scheduleAlert}
                          <div class="mt-1 text-xs {isScheduleFailure(item.scheduleAlert) ? 'text-status-danger-text' : 'text-status-warning-text'}">
                            {@render highlighted(scheduleLabel(item.scheduleAlert))}
                          </div>
                        {/if}
                      </div>
                    </div>

                    {#if shouldShowInlineMatchReason(item) && item.matchReason}
                      <div class="palHitL">
                        <span class="palQuoteL">
                          {@render highlighted(item.matchReason)}
                        </span>
                      </div>
                    {/if}
                  </button>

                  {#if item.phraseJump}
                    <div class="palHitRowL">
                      <div class="palHitL">
                        <span class="palQuoteL">
                          <span class="palKindL">
                            {phraseAreaPrefix(item.phraseJump.area)}&nbsp;·&nbsp;
                          </span>{@render highlighted(item.phraseJump.snippet)}
                        </span>
                      </div>
                      <button
                        type="button"
                        data-testid="command-palette-phrase-btn"
                        onclick={(event) => {
                          event.stopPropagation();
                          onJumpToPhrase(item);
                        }}
                        class="jumpL"
                      >
                        К фразе
                      </button>
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}

          {#if groupedItems.files.length > 0}
            <div role="group" aria-labelledby={filesGroupHeadingId}>
              <div
                id={filesGroupHeadingId}
                role="presentation"
                class="secHeadL {groupedItems.sessions.length > 0
                  ? 'settingsHeadL'
                  : ''}"
              >
                Файлы
              </div>
              {#each groupedItems.files as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="file"
                  data-testid="command-palette-item"
                  class="rowL optionL {active ? 'activeL' : ''}"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    class="pickL"
                  >
                    <span class="palOptIconL" aria-hidden="true">
                      <Icon name="file-code" size={15} />
                    </span>
                    <span class="palOptTextL">
                      <span class="palFilePathL">
                        {@render highlighted(item.relativePath)}
                      </span>
                      <span class="palOptSepL"> · </span>
                      <span class="palOptPreL">
                        {item.projectName}{#if item.oldPath && item.oldPath !== item.relativePath}&nbsp;← <span class="palFileOldL">{item.oldPath}</span>{/if}
                      </span>
                    </span>
                  </button>
                </div>
              {/each}
            </div>
          {/if}

          {#if groupedItems.commands.length > 0}
            <div role="group" aria-labelledby={commandsGroupHeadingId}>
              <div
                id={commandsGroupHeadingId}
                role="presentation"
                class="secHeadL {groupedItems.sessions.length > 0 ||
                groupedItems.files.length > 0
                  ? 'settingsHeadL'
                  : ''}"
              >
                Команды
              </div>
              {#each groupedItems.commands as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="command"
                  data-palette-command={item.commandId}
                  data-testid="command-palette-item"
                  class="rowL optionL {active ? 'activeL' : ''}"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    class="pickL"
                  >
                    <span class="palOptIconL" aria-hidden="true">
                      <Icon name={item.icon} size={15} />
                    </span>
                    <span class="palOptTextL">
                      <span class="palOptValL">
                        {@render highlighted(item.label)}
                      </span>
                    </span>
                  </button>
                </div>
              {/each}
            </div>
          {/if}

          {#if groupedItems.settings.length > 0}
            <div role="group" aria-labelledby={settingsGroupHeadingId}>
              <div
                id={settingsGroupHeadingId}
                role="presentation"
                class="secHeadL {groupedItems.sessions.length > 0 ||
                groupedItems.files.length > 0 ||
                groupedItems.commands.length > 0
                  ? 'settingsHeadL'
                  : ''}"
              >
                Настройки
              </div>
              {#each groupedItems.settings as entry (entry.item.id)}
                {@const item = entry.item}
                {@const idx = entry.index}
                {@const active = idx === clampedIndex}
                <div
                  role="presentation"
                  data-palette-index={idx}
                  data-palette-kind="setting"
                  data-testid="command-palette-item"
                  class="rowL optionL {active ? 'activeL' : ''}"
                >
                  <button
                    type="button"
                    role="option"
                    id={optionId(idx)}
                    aria-selected={active}
                    tabindex="-1"
                    onclick={() => onSelectItem(item)}
                    class="pickL"
                  >
                    <span class="palOptIconL" aria-hidden="true">
                      {#if item.nodeIcon}
                        <NodeIcon
                          icon={item.nodeIcon}
                          color={item.nodeOffline ? "" : (item.nodeColor ?? "")}
                          size={15}
                          dim={Boolean(item.nodeOffline)}
                        />
                      {:else}
                        <Icon name={item.icon} size={15} />
                      {/if}
                    </span>
                    <span class="palOptTextL">
                      <span class="palOptValL">
                        {@render highlighted(item.label)}
                      </span>
                    </span>
                  </button>
                </div>
              {/each}
            </div>
          {/if}
        {/if}
      </div>
      </BitsTooltip.Provider>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>

<style>
  :global(.zavod-palette-backdrop) {
    position: fixed;
    inset: 0;
    background: var(--zavod-bg-scrim);
    backdrop-filter: blur(3px);
    -webkit-backdrop-filter: blur(3px);
  }

  :global(.zavod-palette-dialog) {
    --pal-bg: var(--zavod-bg-surface);
    --pal-surface: var(--zavod-bg-elevated);
    --pal-hover: var(--zavod-bg-hover);
    --pal-active: var(--zavod-bg-active);
    --pal-ring: var(--zavod-border-default);
    --pal-hair: var(--zavod-border-subtle);
    --pal-text: var(--zavod-text-primary);
    --pal-text-2: var(--zavod-text-secondary);
    --pal-text-3: var(--zavod-text-muted);
    --pal-text-4: var(--zavod-text-faint);
    --pal-warn: var(--zavod-status-warning-text);
    --good: var(--zavod-status-running);
    position: fixed;
    top: min(11vh, 92px);
    left: 50%;
    transform: translateX(-50%);
    width: min(600px, calc(100vw - 32px));
    max-width: none;
    max-height: min(74dvh, 640px);
    padding: 0;
    display: flex;
    flex-direction: column;
    background: var(--pal-bg);
    color: var(--pal-text);
    border: 1px solid var(--pal-ring);
    border-radius: var(--zavod-radius-lg);
    box-shadow: var(--zavod-shadow-modal);
    font-family: var(--font-sans);
    font-size: 0.875rem;
    font-weight: 400;
    line-height: 1.35;
    -webkit-font-smoothing: antialiased;
    overflow: hidden;
    color-scheme: dark;
  }

  :global(.zavod-palette-dialog *) {
    box-sizing: border-box;
  }

  :global(.zavod-palette-dialog button),
  :global(.zavod-palette-dialog input) {
    font: inherit;
    color: inherit;
    border: 0;
    background: transparent;
  }

  :global(.zavod-palette-dialog button) {
    cursor: pointer;
    border-radius: var(--zavod-radius-md);
    transition:
      background-color 110ms ease,
      color 110ms ease,
      border-color 110ms ease,
      transform 100ms ease;
  }

  :global(.zavod-palette-dialog button:active) {
    transform: scale(0.985);
  }

  :global(.zavod-palette-dialog :focus-visible) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .palHeadL {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.375rem 0.5rem 0.375rem 0.875rem;
    min-height: 3.125rem;
    border-bottom: 1px solid var(--pal-hair);
    flex: none;
    transition: border-color 140ms ease;
  }

  .palHeadL:focus-within {
    border-bottom-color: color-mix(in srgb, var(--good) 40%, transparent);
  }

  .palSearchIcoL {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.125rem;
    height: 1.125rem;
    color: var(--pal-text-4);
    flex: none;
    transition: color 140ms ease;
  }

  .palHeadL:focus-within .palSearchIcoL {
    color: var(--pal-text-2);
  }

  .palSearchIcoL :global(svg) {
    width: 1rem;
    height: 1rem;
    display: block;
  }

  .palInputL {
    flex: 1;
    min-width: 0;
    height: 2.25rem;
    padding: 0;
    background: transparent;
    border: 0;
    font-family: var(--font-sans);
    font-size: 0.875rem;
    font-weight: 400;
    line-height: 1.25rem;
    color: var(--pal-text);
    caret-color: var(--good);
  }

  .palInputL::placeholder {
    color: var(--pal-text-4);
  }

  .palInputL:focus,
  .palInputL:focus-visible {
    outline: none;
  }

  .palInputL::-webkit-search-cancel-button {
    display: none;
  }

  .palHeadActionsL {
    display: flex;
    align-items: center;
    gap: 2px;
    flex: none;
  }

  :global(.zavod-palette-icon-btn) {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 2rem;
    height: 2rem;
    padding: 0;
    border-radius: var(--zavod-radius-sm);
    color: var(--pal-text-3);
    flex: none;
  }

  :global(.zavod-palette-icon-btn:hover) {
    background: var(--pal-hover);
    color: var(--pal-text);
  }

  :global(.zavod-palette-icon-btn svg) {
    width: 0.9375rem;
    height: 0.9375rem;
    display: block;
  }

  .scopeL {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    max-width: 11rem;
    height: 1.625rem;
    padding: 0 0.4375rem 0 0.5rem;
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-bg-hover);
    box-shadow: inset 0 0 0 1px var(--zavod-border-subtle);
    color: var(--pal-text-2);
    font-size: 0.75rem;
    line-height: 1;
    flex: none;
  }

  .scopeL:hover {
    background: var(--zavod-bg-active);
    color: var(--pal-text);
  }

  .scopeIcoL,
  .scopeX {
    display: inline-flex;
    align-items: center;
    flex: none;
    color: var(--pal-text-3);
  }

  .scopeNameL {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .palNoticesL {
    flex: none;
    padding: 0.375rem 0.375rem 0;
  }

  .noticeL {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin: 0 0.25rem 2px;
    padding: 0.5rem 0.625rem;
    border-radius: var(--zavod-radius-md);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1.0625rem;
    color: var(--pal-warn);
    background: var(--zavod-status-warning-soft);
    box-shadow: inset 0 0 0 1px var(--zavod-status-warning-border);
  }

  .noticeL :global(svg) {
    width: 0.875rem;
    height: 0.875rem;
    flex: none;
  }

  .palSearchLoadingL {
    color: var(--pal-text-3);
    background: var(--zavod-bg-hover);
    box-shadow: inset 0 0 0 1px var(--pal-hair);
  }

  .resultsL {
    overflow: auto;
    overscroll-behavior: contain;
    padding: 0.375rem 0.375rem 0.5rem;
    min-height: 0;
    flex: 1;
    scrollbar-width: thin;
    scrollbar-color: var(--zavod-border-strong) transparent;
  }

  .secHeadL {
    font-family: var(--font-sans);
    font-size: 0.6875rem;
    font-weight: 500;
    line-height: 1rem;
    letter-spacing: 0.01em;
    color: var(--pal-text-4);
    margin: 0;
    padding: 0.375rem 0.625rem 0.25rem;
    user-select: none;
  }

  .secHeadL.settingsHeadL {
    border-top: 1px solid var(--pal-hair);
    margin-top: 0.5rem;
    padding-top: 0.625rem;
  }

  .rowL {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    margin: 2px 0;
    padding: 0;
    border: 0;
    outline: none;
    border-radius: var(--zavod-radius-md);
    background: transparent;
    box-shadow: none;
    color: var(--pal-text);
    min-height: 0;
    transition: none;
  }

  .rowL:not(.activeL):hover {
    background: var(--pal-hover);
  }

  .resultsL.isKeyboardNav .rowL:not(.activeL):hover {
    background: transparent;
  }

  .rowL.activeL {
    background: var(--pal-surface);
    box-shadow: inset 0 0 0 1px var(--zavod-border-default);
  }

  .pickL {
    display: flex;
    flex-direction: column;
    gap: 0.375rem;
    width: 100%;
    min-width: 0;
    text-align: left;
    padding: 0.5rem 0.625rem;
    border-radius: var(--zavod-radius-md);
    background: transparent;
  }

  .pickL:hover {
    background: transparent;
  }

  .pickL:active {
    transform: none;
  }

  .rowL.hasJumpL .pickL {
    padding-bottom: 0.375rem;
  }

  .palMainL {
    display: flex;
    align-items: flex-start;
    gap: 0.625rem;
    min-width: 0;
    width: 100%;
  }

  .palIconBoxL {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.75rem;
    height: 1.75rem;
    border-radius: var(--zavod-radius-sm);
    margin-top: 2px;
    flex: none;
    background: var(--zavod-bg-hover);
    box-shadow: inset 0 0 0 1px var(--zavod-border-subtle);
  }

  .palIconMutedL {
    color: var(--zavod-text-muted);
  }

  .rowL.sessionZ[data-old="false"]:not([data-st="idle"]) .palIconBoxL {
    background: color-mix(in srgb, var(--signal, var(--zavod-text-muted)) 12%, transparent);
    box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--signal, var(--zavod-text-muted)) 22%, transparent);
    color: var(--signal, var(--zavod-text-muted));
  }

  .rowL.isArchL:not(.activeL):not(:hover) .palTitleL,
  .resultsL.isKeyboardNav .rowL.isArchL:not(.activeL) .palTitleL {
    color: var(--zavod-text-secondary);
  }

  .rowL.isArchL:not(.activeL):not(:hover) .palIconBoxL,
  .resultsL.isKeyboardNav .rowL.isArchL:not(.activeL) .palIconBoxL {
    opacity: 0.75;
  }

  .palBodyL {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .palTopL {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.5rem;
    min-width: 0;
  }

  .palTitleL {
    flex: 1;
    min-width: 0;
    font-family: var(--font-sans);
    font-size: 0.875rem;
    font-weight: 500;
    line-height: 1.1875rem;
    letter-spacing: -0.005em;
    color: var(--pal-text);
    overflow-wrap: anywhere;
  }

  .palRightL {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    flex: none;
    align-self: center;
  }

  .barsZ {
    display: inline-flex;
    align-items: center;
    gap: 2px;
    height: 0.875rem;
    flex: none;
  }

  .barsZ i {
    display: block;
    width: 2.5px;
    height: 0.625rem;
    border-radius: 1px;
    background: var(--zavod-status-running);
  }

  .barsZ i.barFaultZ {
    background: var(--zavod-status-danger);
  }

  .palTagL {
    display: inline-flex;
    align-items: center;
    gap: 3px;
    padding: 2px 0.375rem;
    border-radius: var(--zavod-radius-xs);
    font-family: var(--font-sans);
    font-size: 0.6875rem;
    font-weight: 500;
    line-height: 0.875rem;
    font-variant-numeric: tabular-nums;
    color: var(--pal-text-3);
    background: var(--zavod-bg-hover);
    white-space: nowrap;
  }

  .palTagL.palTagWarnL {
    color: var(--pal-warn);
    background: var(--zavod-status-warning-soft);
  }

  .palSnoozeL {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    color: var(--zavod-text-secondary);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1.0625rem;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }

  .palSnoozeL :global(svg) {
    width: 1rem;
    height: 1rem;
    flex: none;
  }

  :global(.zavod-palette-snooze-tip) {
    z-index: calc(var(--zavod-z-modal) + 20);
    padding: 0.3125rem 0.5rem;
    border-radius: var(--zavod-radius-sm);
    border: 1px solid var(--zavod-border-default);
    background: var(--zavod-bg-elevated);
    color: var(--zavod-text-primary);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1rem;
    box-shadow: var(--zavod-shadow-card);
    pointer-events: none;
  }

  .palMetaL {
    display: flex;
    align-items: center;
    gap: 0.3125rem;
    min-width: 0;
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1rem;
    font-variant-numeric: tabular-nums;
    color: var(--pal-text-3);
  }

  .nodeZ {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 0.8125rem;
    height: 0.8125rem;
    color: var(--pal-text-4);
    flex: none;
  }

  .palIdL {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .palDisambigL {
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    color: var(--pal-text-4);
  }

  .palHitL {
    display: flex;
    align-items: baseline;
    gap: 0.375rem;
    min-width: 0;
    padding: 2px 0 2px 0.5625rem;
    border-left: 2px solid var(--zavod-border-strong);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1.0625rem;
    color: var(--pal-text-2);
  }

  .pickL > .palHitL {
    margin-left: 2.375rem;
  }

  .palKindL {
    flex: none;
    color: var(--pal-text-3);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 400;
    line-height: 1.0625rem;
  }

  .palQuoteL {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .palHitRowL {
    display: flex;
    align-items: center;
    gap: 0.625rem;
    padding: 2px 0.625rem 0.5rem 3rem;
    min-width: 0;
  }

  .palHitRowL .palHitL {
    flex: 1;
    min-width: 0;
  }

  .jumpL {
    flex: none;
    padding: 0.3125rem 0.625rem;
    min-height: 1.75rem;
    border-radius: var(--zavod-radius-sm);
    font-family: var(--font-sans);
    font-size: 0.75rem;
    font-weight: 500;
    line-height: 1rem;
    color: var(--zavod-status-running-text);
    background: var(--zavod-status-running-soft);
    box-shadow: inset 0 0 0 1px var(--zavod-status-running-border);
    white-space: nowrap;
  }

  .resultsL:not(.isKeyboardNav) .jumpL:hover {
    background: color-mix(in srgb, var(--zavod-status-running) 16%, transparent);
    box-shadow: inset 0 0 0 1px color-mix(in srgb, var(--zavod-status-running) 34%, transparent);
    color: var(--zavod-text-primary);
  }

  .rowL.optionL {
    margin: 1px 0;
  }

  .rowL.optionL .pickL {
    flex-direction: row;
    align-items: center;
    gap: 0.625rem;
    padding: 0.375rem 0.625rem;
    min-height: 2.25rem;
  }

  .palOptIconL {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.75rem;
    height: 1.5rem;
    color: var(--pal-text-4);
    flex: none;
  }

  .resultsL:not(.isKeyboardNav) .rowL.optionL:hover .palOptIconL,
  .rowL.optionL.activeL .palOptIconL {
    color: var(--pal-text-2);
  }

  .palOptTextL {
    flex: 1;
    min-width: 0;
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    font-weight: 400;
    line-height: 1.125rem;
    overflow-wrap: anywhere;
  }

  .palOptPreL {
    color: var(--pal-text-3);
  }

  .palOptSepL {
    color: var(--pal-text-4);
  }

  .palOptValL {
    color: var(--zavod-text-primary);
  }

  .palFilePathL {
    font-family: var(--font-mono);
    font-size: 0.8125rem;
    color: var(--zavod-text-primary);
  }

  .palFileOldL {
    font-family: var(--font-mono);
    font-size: 0.75rem;
  }

  .palMarkL {
    background: var(--zavod-diff-add-bg);
    color: var(--zavod-diff-add-text);
    border-radius: var(--zavod-radius-xs);
    padding: 0 2px;
  }

  .emptyL {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 0.5rem;
    padding: 0.875rem 0.75rem;
    color: var(--pal-text-3);
    font-family: var(--font-sans);
    font-size: 0.8125rem;
    font-weight: 400;
    line-height: 1.125rem;
  }

  :global(.zavod-palette-dialog.is-phone) {
    top: 0.5rem;
    width: calc(100vw - 16px);
    max-height: calc(100dvh - 16px);
    border-radius: var(--zavod-radius-lg);
  }

  :global(.zavod-palette-dialog.is-phone) .palHeadL {
    flex-wrap: wrap;
    padding: 0.375rem 0.375rem 0.375rem 0.75rem;
    gap: 0.375rem;
    min-height: 3.375rem;
  }

  :global(.zavod-palette-dialog.is-phone) .palInputL {
    font-size: 1rem;
    height: 2.625rem;
  }

  :global(.zavod-palette-dialog.is-phone .zavod-palette-icon-btn) {
    width: 44px;
    height: 44px;
  }

  :global(.zavod-palette-dialog.is-phone) .scopeL {
    order: 4;
    max-width: 100%;
    min-height: 44px;
    padding: 0 0.625rem;
    margin: 0 0 0.25rem;
  }

  :global(.zavod-palette-dialog.is-phone) .pickL {
    padding: 0.625rem;
    min-height: 44px;
  }

  :global(.zavod-palette-dialog.is-phone) .rowL.optionL .pickL {
    min-height: 44px;
    padding: 0.5rem 0.625rem;
  }

  :global(.zavod-palette-dialog.is-phone) .palQuoteL {
    -webkit-line-clamp: 3;
    line-clamp: 3;
  }

  :global(.zavod-palette-dialog.is-phone) .palHitRowL {
    flex-direction: column;
    align-items: stretch;
    gap: 0.5rem;
    padding: 2px 0.625rem 0.625rem 3rem;
  }

  :global(.zavod-palette-dialog.is-phone) .jumpL {
    align-self: flex-start;
    min-height: 44px;
    padding: 0.5rem 0.875rem;
    font-size: 0.8125rem;
  }

  @media (max-width: 650px) {
    :global(.zavod-palette-dialog) {
      top: 0.5rem;
      width: calc(100vw - 16px);
      max-height: calc(100dvh - 16px);
      border-radius: var(--zavod-radius-lg);
    }

    .palHeadL {
      flex-wrap: wrap;
      padding: 0.375rem 0.375rem 0.375rem 0.75rem;
      gap: 0.375rem;
      min-height: 3.375rem;
    }

    .palInputL {
      font-size: 1rem;
      height: 2.625rem;
    }

    :global(.zavod-palette-icon-btn) {
      width: 2.5rem;
      height: 44px;
    }

    .scopeL {
      order: 4;
      max-width: 100%;
      min-height: 2.25rem;
      padding: 0 0.625rem;
      margin: 0 0 0.25rem;
    }

    .pickL {
      padding: 0.625rem;
    }

    .rowL.optionL .pickL {
      min-height: 44px;
      padding: 0.5rem 0.625rem;
    }

    .palQuoteL {
      -webkit-line-clamp: 3;
      line-clamp: 3;
    }

    .palHitRowL {
      flex-direction: column;
      align-items: stretch;
      gap: 0.5rem;
      padding: 2px 0.625rem 0.625rem 3rem;
    }

    .jumpL {
      align-self: flex-start;
      min-height: 2.5rem;
      padding: 0.5rem 0.875rem;
      font-size: 0.8125rem;
    }
  }

  @media (pointer: coarse) {
    :global(.zavod-palette-icon-btn) {
      width: 44px;
      height: 44px;
    }

    .scopeL,
    .pickL,
    .jumpL {
      min-height: 44px;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    :global(.zavod-palette-dialog button),
    .rowL,
    .palHeadL,
    .palSearchIcoL {
      transition: none;
    }

    :global(.zavod-palette-dialog button:active) {
      transform: none;
    }
  }
</style>
