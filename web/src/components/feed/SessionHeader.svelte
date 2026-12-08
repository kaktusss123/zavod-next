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
  import ArchiveErrorAlert from "../sidebar/ArchiveErrorAlert.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import StatusBadge from "../ui/StatusBadge.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    session: Session;
    sessionStore: SessionStore;
    archive: ArchiveStore;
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
  let titleDraft = $state("");
  let busy = $state(false);
  let renameError = $state<string | null>(null);
  let confirmingDelete = $state(false);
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
    menuOpen = false;
    confirmingDelete = false;
    busy = false;
    renameError = null;
    titleDraft = session.title;
    editingTitle = true;
    await tick();
    if (!editingTitle) return;
    titleInputEl?.focus();
    titleInputEl?.select();
  }

  async function cancelEditTitle(): Promise<void> {
    const movedOutside = isFocusOutsideForm();
    renameRequestId += 1;
    editingTitle = false;
    busy = false;
    renameError = null;
    await tick();
    if (!movedOutside && !isUsableFocusTarget(document.activeElement)) {
      restoreFocusWithoutTooltip(titleTriggerEl);
    }
  }

  async function saveTitle(): Promise<void> {
    if (!writeEnabled || busy) return;
    const trimmed = titleDraft.trim();
    if (!trimmed || trimmed === session.title) {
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
      // Keep the form open if the user typed a newer title while saving.
      if (titleDraft.trim() !== trimmed) {
        return;
      }
      const movedOutside = isFocusOutsideForm();
      editingTitle = false;
      await tick();
      if (!movedOutside && !isUsableFocusTarget(document.activeElement)) {
        restoreFocusWithoutTooltip(titleTriggerEl);
      }
    } catch (err) {
      if (reqId !== renameRequestId || !editingTitle) {
        return;
      }
      renameError =
        err instanceof Error ? err.message : "Could not rename session";
      if (!isFocusOutsideForm() && !isUsableFocusTarget(document.activeElement)) {
        titleInputEl?.focus();
      }
    } finally {
      if (reqId === renameRequestId) {
        busy = false;
      }
    }
  }

  async function handleDelete(): Promise<void> {
    if (!writeEnabled || busy) return;
    busy = true;
    try {
      await sessionStore.deleteActiveSession();
      confirmingDelete = false;
      menuOpen = false;
    } finally {
      busy = false;
    }
  }

  function handleMenuOpenChange(next: boolean): void {
    menuOpen = next;
    if (!next) {
      confirmingDelete = false;
    }
  }
</script>

<div class="flex min-w-0 flex-1 items-center gap-2">
  {#if editingTitle}
    <form
      autocomplete="off"
      bind:this={titleFormEl}
      onsubmit={(e) => {
        e.preventDefault();
        void saveTitle();
      }}
      class="relative flex min-w-0 flex-1 items-center gap-1"
    >
      <input
        autocomplete="off"
        bind:this={titleInputEl}
        type="text"
        bind:value={titleDraft}
        aria-label="Session title"
        aria-invalid={renameError ? "true" : undefined}
        aria-describedby={renameError ? renameErrorId : undefined}
        oninput={() => {
          if (renameError) renameError = null;
        }}
        onkeydown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault();
            void cancelEditTitle();
          }
        }}
        class="min-w-0 flex-1 rounded-[7px] border {renameError
          ? 'border-status-danger'
          : 'border-accent'} bg-bg-field px-2 py-1 text-[15px] font-medium leading-[21px] text-text-primary focus:outline-none"
      />
      {#if renameError}
        <span
          id={renameErrorId}
          role="alert"
          class="absolute top-full right-0 left-0 z-[var(--zavod-z-menu)] mt-1 rounded-md border border-status-danger/35 bg-bg-panel px-2.5 py-1.5 text-xs leading-snug break-words text-status-danger shadow-lg"
        >
          {renameError}
        </span>
      {/if}
      <Button
        type="submit"
        variant="primary"
        size="xs"
        class="h-7 w-7 shrink-0 px-0!"
        disabled={!writeEnabled || busy}
        aria-label="Save title"
      >
        <Icon name="check" size={14} />
      </Button>
      <Button
        variant="ghost"
        size="xs"
        class="h-7 w-7 shrink-0 px-0!"
        onclick={() => void cancelEditTitle()}
        aria-label="Cancel rename"
      >
        <Icon name="x" size={14} />
      </Button>
    </form>
  {:else}
    <Popover.Root open={menuOpen} onOpenChange={handleMenuOpenChange}>
      <Popover.Trigger>
        {#snippet child({ props })}
          <button
            {...props}
            bind:this={titleTriggerEl}
            type="button"
            data-testid="session-title-menu-trigger"
            class="-ml-[9px] inline-flex min-w-0 max-w-full items-center gap-1.5 rounded-[7px] px-[9px] py-[7px] text-left text-[15px] font-medium leading-[21px] text-text-primary transition-colors hover:bg-bg-hover cursor-pointer"
          >
            <span data-testid="session-title" class="truncate">
              {session.title || session.id}
            </span>
            <Icon name="chevron-down" size={14} class="text-text-secondary" />
          </button>
        {/snippet}
      </Popover.Trigger>

      <Popover.Portal>
        <Popover.Content
          align="start"
          side="bottom"
          sideOffset={6}
          collisionPadding={8}
          data-testid="session-title-menu"
          style="z-index: var(--zavod-z-menu);"
          class="relative z-[var(--zavod-z-menu)] w-[296px] max-w-[calc(100vw-16px)] max-h-[calc(100dvh-68px)] overflow-y-auto rounded-xl border border-border-default bg-bg-panel p-3 text-xs text-text-primary shadow-2xl"
        >
          <div class="space-y-3">
            <!-- Session metadata -->
            <div class="flex flex-wrap items-center gap-1.5 border-b border-border-subtle pb-2.5">
              <StatusBadge status={session.status} />
              {#if node}
                <Badge tone={node.state === "online" ? "online" : "danger"} mono>
                  {node.name}
                </Badge>
              {/if}
              <Badge tone="neutral" mono>{session.harness}</Badge>
            </div>

            <!-- Session actions -->
            <div class="space-y-1">
              {#if onOpenLocalSearch}
                <button
                  type="button"
                  data-testid="session-header-search-btn"
                  onclick={() => {
                    menuOpen = false;
                    onOpenLocalSearch();
                  }}
                  class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-text-primary transition-colors hover:bg-bg-hover cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''}"
                >
                  <Icon name="search" size={14} class="text-text-secondary" />
                  <span>Поиск в разговоре</span>
                </button>
              {/if}
              {#if writeEnabled}
                <button
                  type="button"
                  onclick={() => void startEditTitle()}
                  class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-text-primary transition-colors hover:bg-bg-hover cursor-pointer"
                >
                  <Icon name="pencil" size={14} class="text-text-secondary" />
                  Rename session
                </button>
              {/if}

              <Tooltip text={archiveTooltipText} placement="bottom" class="w-full">
                <button
                  type="button"
                  data-testid="session-header-archive-btn"
                  disabled={archiveActionDisabled}
                  onclick={handleArchiveToggle}
                  class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-text-primary transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''}"
                >
                  <Icon
                    name={isArchived ? "archive-restore" : "archive"}
                    size={14}
                    class="text-text-secondary"
                  />
                  <span>
                    {isArchived ? "Восстановить из архива" : "Скрыть в архив"}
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

              {#if writeEnabled}
                {#if confirmingDelete}
                  <div class="flex items-center justify-between gap-2 rounded-md border border-status-danger/35 bg-status-danger-soft px-2 py-1.5">
                    <span class="text-xs text-status-danger">Delete this session?</span>
                    <div class="flex items-center gap-1">
                      <Button
                        variant="danger"
                        size="xs"
                        onclick={handleDelete}
                        disabled={!writeEnabled || busy}
                      >
                        Delete
                      </Button>
                      <Button
                        variant="ghost"
                        size="xs"
                        onclick={() => (confirmingDelete = false)}
                      >
                        Cancel
                      </Button>
                    </div>
                  </div>
                {:else}
                  <button
                    type="button"
                    onclick={() => (confirmingDelete = true)}
                    class="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-status-danger transition-colors hover:bg-status-danger-soft cursor-pointer"
                  >
                    <Icon name="trash-2" size={14} />
                    Delete session
                  </button>
                {/if}
              {/if}
            </div>
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  {/if}
</div>
