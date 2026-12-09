<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick } from "svelte";
  import type {
    NodeInfo,
    Session,
    SessionSummary,
  } from "../../gen/client.js";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    getArchiveBlockReason,
    isLegacyNodeSession,
  } from "../../lib/archivePolicy.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import {
    buildSnoozePresets,
    type SnoozeStore,
  } from "../../stores/snooze.svelte.js";
  import ArchiveErrorAlert from "../sidebar/ArchiveErrorAlert.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    session: Session;
    sessionStore: SessionStore;
    archive: ArchiveStore;
    snooze?: SnoozeStore;
    summary?: SessionSummary;
    wsConnected: boolean;
    summarySynced: boolean;
    node?: NodeInfo;
    writeEnabled: boolean;
    isPhone?: boolean;
    onOpenLocalSearch?: () => void;
  }

  let {
    session,
    sessionStore,
    archive,
    snooze,
    summary,
    wsConnected,
    summarySynced,
    node,
    writeEnabled,
    isPhone = false,
    onOpenLocalSearch,
  }: Props = $props();

  let menuOpen = $state(false);
  let editingTitle = $state(false);
  let choosingSnooze = $state(false);
  let titleDraft = $state("");
  let busy = $state(false);
  let renameError = $state<string | null>(null);
  let titleFormEl = $state<HTMLFormElement | null>(null);
  let titleInputEl = $state<HTMLInputElement | null>(null);
  let titleTriggerEl = $state<HTMLButtonElement | null>(null);
  let renameRequestId = 0;

  const uid = $props.id();
  const renameErrorId = `${uid}-rename-error`;

  function isFocusOutsideForm(): boolean {
    const active = document.activeElement;
    return isUsableFocusTarget(active) && !titleFormEl?.contains(active);
  }

  const activeNodeId = $derived(sessionStore.activeNodeId);
  let snoozeNowMs = $state(Date.now());
  const activeSnooze = $derived(
    snooze && activeNodeId ? snooze.get(activeNodeId, session.id) : null,
  );
  const snoozePresets = $derived(buildSnoozePresets(snoozeNowMs));
  const isArchived = $derived(Boolean(summary?.archivedAt ?? session.archivedAt));
  const archiveInFlight = $derived(
    activeNodeId ? archive.isInFlight(activeNodeId, session.id) : false,
  );
  const archiveReconciling = $derived(
    activeNodeId ? archive.isReconciling(activeNodeId, session.id) : false,
  );
  const archiveError = $derived(
    activeNodeId ? archive.getError(activeNodeId, session.id) : undefined,
  );
  const archiveBlock = $derived.by(() => {
    if (!summary) {
      return {
        code: "offline" as const,
        message: "Сводка задачи ещё не загружена",
      };
    }
    return getArchiveBlockReason(summary, {
      nodeOnline: node?.state === "online",
      wsConnected,
      summarySynced,
    });
  });
  const archiveActionDisabled = $derived(
    !writeEnabled ||
      !summary ||
      archiveInFlight ||
      archiveReconciling ||
      archiveBlock !== null,
  );
  const archiveTooltipText = $derived.by(() => {
    if (archiveReconciling) return "Ожидается сверка состояния с узлом";
    if (archiveInFlight) return isArchived ? "Восстановление..." : "Архивирование...";
    if (!writeEnabled) return "Недоступно без связи с узлом";
    if (!summary) return "Сводка задачи ещё не загружена";
    if (archiveBlock) return archiveBlock.message;
    if (isArchived && isLegacyNodeSession(summary)) {
      return "Восстановить со старого узла без проверки версии";
    }
    return isArchived ? "Восстановить задачу из архива" : "Скрыть задачу в архив";
  });

  function handleArchiveToggle(): void {
    if (!summary || archiveActionDisabled) return;
    menuOpen = false;
    if (isArchived) {
      void archive.requestRestore(summary);
    } else {
      void archive.requestArchive(summary);
    }
  }

  async function startEditTitle(): Promise<void> {
    renameRequestId += 1;
    choosingSnooze = false;
    busy = false;
    renameError = null;
    titleDraft = session.title;
    editingTitle = true;
    menuOpen = true;
    await tick();
    if (!editingTitle) return;
    titleInputEl?.focus();
    titleInputEl?.select();
  }

  async function regenerateTitle(): Promise<void> {
    if (!writeEnabled || busy) return;
    const firstUserMsg = sessionStore.events.find((e) => {
      if (e.payload.kind !== "message") return false;
      return e.payload.role === "user" && typeof e.payload.text === "string" && e.payload.text.trim().length > 0;
    });
    const raw =
      firstUserMsg && firstUserMsg.payload.kind === "message"
        ? firstUserMsg.payload.text.replace(/\s+/g, " ").trim()
        : "";
    if (!raw) {
      menuOpen = false;
      return;
    }
    const nextTitle = raw.length > 64 ? `${raw.slice(0, 61).trimEnd()}…` : raw;
    menuOpen = false;
    if (nextTitle === session.title) return;
    const requestId = ++renameRequestId;
    busy = true;
    renameError = null;
    try {
      await sessionStore.patchSession({ title: nextTitle });
    } catch (err) {
      if (requestId !== renameRequestId) return;
      renameError = err instanceof Error ? err.message : "Не удалось переименовать задачу";
      menuOpen = true;
    } finally {
      if (requestId === renameRequestId) {
        busy = false;
      }
    }
  }

  let suppressCloseAutoFocus = false;

  async function cancelEditTitle(): Promise<void> {
    const movedOutside = isFocusOutsideForm();
    renameRequestId += 1;
    editingTitle = false;
    busy = false;
    renameError = null;
    suppressCloseAutoFocus = movedOutside;
    menuOpen = false;
    await tick();
    if (!movedOutside && !isUsableFocusTarget(document.activeElement)) {
      restoreFocusWithoutTooltip(titleTriggerEl);
    }
  }

  async function saveTitle(): Promise<void> {
    if (!writeEnabled || busy) return;
    const trimmed = titleDraft.trim();
    if (!trimmed || trimmed === session.title) {
      editingTitle = false;
      await cancelEditTitle();
      return;
    }
    const reqId = ++renameRequestId;
    busy = true;
    renameError = null;
    try {
      const updated = await sessionStore.patchSession({ title: trimmed });
      if (updated === null || reqId !== renameRequestId || !editingTitle) {
        return;
      }
      if (titleDraft.trim() !== trimmed) {
        return;
      }
      const movedOutside = isFocusOutsideForm();
      editingTitle = false;
      suppressCloseAutoFocus = movedOutside;
      menuOpen = false;
      await tick();
      if (!movedOutside && !isUsableFocusTarget(document.activeElement)) {
        restoreFocusWithoutTooltip(titleTriggerEl);
      }
    } catch (err) {
      if (reqId !== renameRequestId || !editingTitle) {
        return;
      }
      renameError =
        err instanceof Error ? err.message : "Не удалось переименовать сессию";
      if (!isFocusOutsideForm() && !isUsableFocusTarget(document.activeElement)) {
        titleInputEl?.focus();
      }
    } finally {
      if (reqId === renameRequestId) {
        busy = false;
      }
    }
  }

  function handleMenuOpenChange(next: boolean): void {
    menuOpen = next;
    if (!next) {
      renameRequestId += 1;
      editingTitle = false;
      busy = false;
      choosingSnooze = false;
      renameError = null;
    }
  }
</script>

<div class="flex min-w-0 flex-1 items-center gap-2">
  <Popover.Root open={menuOpen} onOpenChange={handleMenuOpenChange}>
    <Popover.Trigger>
      {#snippet child({ props })}
        <button
          {...props}
          bind:this={titleTriggerEl}
          type="button"
          data-testid="session-title-menu-trigger"
          class="zavod-session-title-btn"
        >
          <span data-testid="session-title" class="truncate">
            {session.title || session.id}
          </span>
          <span class="zavod-session-title-chevron" aria-hidden="true">
            <Icon name="chevron-down" size={14} />
          </span>
        </button>
      {/snippet}
    </Popover.Trigger>

    <Popover.Portal>
      <Popover.Content
        align="start"
        alignOffset={0}
        side="bottom"
        sideOffset={3}
        collisionPadding={8}
        trapFocus={false}
        data-testid="session-title-menu"
        onInteractOutside={(e) => {
          if (editingTitle && busy) {
            e.preventDefault();
          }
        }}
        onCloseAutoFocus={(e) => {
          if (suppressCloseAutoFocus) {
            e.preventDefault();
            suppressCloseAutoFocus = false;
            return;
          }
          const active = document.activeElement;
          if (active && active !== document.body && !titleFormEl?.contains(active)) {
            e.preventDefault();
          }
        }}
        style="z-index: var(--zavod-z-menu);"
        class="zavod-session-title-menu relative z-[var(--zavod-z-menu)]"
      >
        <div class="zavod-session-menu-body">
          {#if editingTitle}
            <form
              autocomplete="off"
              bind:this={titleFormEl}
              onsubmit={(e) => {
                e.preventDefault();
                void saveTitle();
              }}
              class="flex flex-col gap-[6px]"
            >
              <input
                autocomplete="off"
                bind:this={titleInputEl}
                type="text"
                bind:value={titleDraft}
                aria-label="Название сессии"
                aria-invalid={renameError ? "true" : undefined}
                aria-describedby={renameError ? renameErrorId : undefined}
                oninput={() => {
                  if (renameError) renameError = null;
                }}
                onkeydown={(e) => {
                  if (e.key === "Escape") {
                    e.preventDefault();
                    e.stopPropagation();
                    void cancelEditTitle();
                  }
                }}
                class="h-[37px] w-full rounded-[8px] border {renameError
                  ? 'border-status-danger'
                  : 'border-[#73716a]'} bg-[#0b0b0a] px-2.5 text-[14px] text-[#ecebe6] focus:border-[#76dcb0] focus:outline-none"
              />
              {#if renameError}
                <span
                  id={renameErrorId}
                  role="alert"
                  class="text-[12px] leading-snug text-status-danger"
                >
                  {renameError}
                </span>
              {/if}
              <Button
                type="submit"
                variant="secondary"
                size="md"
                class="h-[35px] w-full justify-start px-3 !border-0 !bg-[#383936] !text-[14px] !font-normal !text-[#eeeeee] hover:!bg-[#464744]"
                disabled={!writeEnabled || busy}
              >
                Сохранить
              </Button>
            </form>
          {:else if choosingSnooze && snooze && activeNodeId}
            <div class="zavod-session-menu-actions">
              <button
                type="button"
                onclick={() => (choosingSnooze = false)}
                class="zavod-session-menu-item text-[#aaa9a2]!"
              >
                <span>← Назад</span>
              </button>
              <div class="my-1 border-t border-[#3b3c39]"></div>
              {#if activeSnooze}
                <button
                  type="button"
                  onclick={() => {
                    snooze.unsnooze(activeNodeId, session.id);
                    menuOpen = false;
                  }}
                  class="zavod-session-menu-item"
                >
                  <span>Вернуть в список</span>
                </button>
              {/if}
              {#each snoozePresets as preset (preset.id)}
                <button
                  type="button"
                  onclick={() => {
                    snooze.snoozeTimed(activeNodeId, session.id, preset.resolveUntilMs(Date.now()));
                    menuOpen = false;
                  }}
                  class="zavod-session-menu-item justify-between"
                >
                  <span>{preset.label}</span>
                  <span class="text-[12px] tabular-nums text-[#aaa9a2]">{preset.hint}</span>
                </button>
              {/each}
              <div class="my-1 border-t border-[#3b3c39]"></div>
              <button
                type="button"
                onclick={() => {
                  snooze.snoozeForever(activeNodeId, session.id);
                  menuOpen = false;
                }}
                class="zavod-session-menu-item"
              >
                <span>Без срока</span>
              </button>
            </div>
          {:else}
            <div class="zavod-session-menu-actions">
              {#if renameError}
                <div
                  role="alert"
                  class="px-2.5 py-1.5 text-[12px] leading-snug text-status-danger"
                >
                  {renameError}
                </div>
              {/if}
              {#if onOpenLocalSearch}
                <button
                  type="button"
                  data-testid="session-header-search-btn"
                  onclick={() => {
                    menuOpen = false;
                    onOpenLocalSearch();
                  }}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>Найти в разговоре</span>
                </button>
              {/if}
              {#if writeEnabled}
                {#if onOpenLocalSearch}
                  <div class="my-1 border-t border-[#3b3c39]"></div>
                {/if}
                <button
                  type="button"
                  data-testid="session-header-rename-btn"
                  onclick={() => void startEditTitle()}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>Переименовать…</span>
                </button>
                <button
                  type="button"
                  data-testid="session-header-regenerate-title-btn"
                  disabled={busy}
                  onclick={() => void regenerateTitle()}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>Перегенерировать название</span>
                </button>
              {/if}

              <div class="my-1 border-t border-[#3b3c39]"></div>

              {#if !isArchived && snooze && activeNodeId}
                <button
                  type="button"
                  data-testid="session-header-snooze-btn"
                  onclick={() => {
                    snoozeNowMs = Date.now();
                    choosingSnooze = true;
                  }}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>{activeSnooze ? "Отложено…" : "Отложить…"}</span>
                </button>
              {/if}

              <Tooltip text={archiveTooltipText} placement="bottom" class="w-full">
                <button
                  type="button"
                  data-testid="session-header-archive-btn"
                  disabled={archiveActionDisabled}
                  onclick={handleArchiveToggle}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>
                    {isArchived ? "Восстановить из архива" : "В архив"}
                  </span>
                </button>
              </Tooltip>

              {#if archiveError && activeNodeId}
                <ArchiveErrorAlert
                  error={archiveError}
                  reconciling={archiveReconciling}
                  {isPhone}
                  testId="session-header-archive-error"
                  onDismiss={() => archive.clearError(activeNodeId, session.id)}
                />
              {/if}
            </div>
          {/if}
        </div>
      </Popover.Content>
    </Popover.Portal>
  </Popover.Root>
</div>

<style>
  .zavod-session-title-input {
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 15px;
    font-weight: 600;
    line-height: 22.5px;
    color: var(--chalk, #ecebe6);
  }

  .zavod-session-title-btn {
    display: inline-flex;
    align-items: center;
    gap: 9px;
    min-width: 0;
    max-width: 100%;
    padding: 7px 9px;
    border: 0;
    border-radius: 7px;
    background: transparent;
    color: var(--chalk, #ecebe6);
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 15px;
    font-weight: 550;
    line-height: 21px;
    text-align: left;
    cursor: pointer;
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-title-btn:hover,
  .zavod-session-title-btn[aria-expanded="true"] {
    background: #252624;
  }

  .zavod-session-title-chevron {
    display: inline-flex;
    flex: none;
    color: #aaaaaa;
  }

  :global(.zavod-session-title-menu) {
    width: min(259px, calc(100vw - 16px));
    max-height: calc(100dvh - 68px);
    overflow-y: auto;
    padding: 6px;
    border: 1px solid #42433f;
    border-radius: 10px;
    background: #232421;
    color: #eeeeee;
    box-shadow: 0 10px 30px rgba(0, 0, 0, 0.38);
    font-family: var(--sans, system-ui, sans-serif);
    font-size: 14px;
    line-height: 1.5;
  }

  .zavod-session-menu-body {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .zavod-session-menu-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    border-bottom: 1px solid #40413d;
    padding: 5px 8px 9px;
    margin-bottom: 2px;
  }

  .zavod-session-menu-actions {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .zavod-session-menu-item {
    display: flex;
    width: 100%;
    align-items: center;
    gap: 8px;
    border: 0;
    border-radius: 6px;
    background: transparent;
    padding: 7px 10px;
    color: #eeeeee;
    font-family: inherit;
    font-size: 14px;
    line-height: 1.45;
    text-align: left;
    cursor: pointer;
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-menu-item:hover:not(:disabled) {
    background: #383936;
  }

  .zavod-session-menu-item:disabled {
    color: #aaaaaa;
    opacity: 0.7;
    cursor: default;
  }

  .zavod-session-menu-item-danger {
    color: var(--lamp-fault, #ef6b60);
  }

  .zavod-session-menu-item-danger:hover:not(:disabled) {
    background: rgba(239, 107, 96, 0.14);
  }

  .zavod-session-menu-confirm {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    border: 1px solid rgba(239, 107, 96, 0.35);
    border-radius: 6px;
    background: rgba(239, 107, 96, 0.14);
    padding: 7px 10px;
  }

  @media (max-width: 600px), (pointer: coarse) {
    .zavod-session-menu-item {
      min-height: 44px;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-session-title-btn,
    .zavod-session-menu-item {
      transition: none;
    }
  }
</style>
