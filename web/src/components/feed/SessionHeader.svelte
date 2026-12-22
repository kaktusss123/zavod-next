<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type {
    NodeInfo,
    Schemas,
    Session,
    SessionSummary,
  } from "../../gen/client.js";
  import type { AtlassianApi } from "../../lib/api.js";
  import { getJiraConnected } from "../../lib/atlassianStatusCache.svelte.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    getArchiveBlockReason,
    isLegacyNodeSession,
  } from "../../lib/archivePolicy.js";
  import { isMacPlatform } from "../../lib/composerActions.js";
  import { classifySessionTone } from "../../lib/sessionList.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import {
    buildSnoozePresets,
    formatSnoozeUntil,
    parseCustomSnoozeDuration,
    type SnoozeStore,
  } from "../../stores/snooze.svelte.js";
  import ArchiveErrorAlert from "../sidebar/ArchiveErrorAlert.svelte";
  import AnimatedSessionTitle from "../ui/AnimatedSessionTitle.svelte";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SessionTaskMark from "../ui/SessionTaskMark.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import JiraIssuePicker from "./JiraIssuePicker.svelte";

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
    nodeBadgeLabel?: string | null;
    branchTaskRef?: string | null;
    atlassian?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    onSaveTask?: (task: Schemas["SessionTask"] | null) => Promise<void>;
    onOpenJiraSettings?: (nodeId: string, triggerEl: HTMLElement | null) => void;
    onOpenLocalSearch?: () => void;
    onRestartProcess?: () => void;
    restartingProcess?: boolean;
    restartDisabledReason?: string | null;
    onArchiveSession?: (item: SessionSummary) => void;
    onRestoreSession?: (item: SessionSummary) => void;
    snoozeMorningHour?: number;
    snoozeEveningHour?: number;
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
    nodeBadgeLabel = null,
    branchTaskRef = null,
    atlassian,
    onSaveTask,
    onOpenJiraSettings,
    onOpenLocalSearch,
    onRestartProcess,
    restartingProcess = false,
    restartDisabledReason = null,
    onArchiveSession,
    onRestoreSession,
    snoozeMorningHour,
    snoozeEveningHour,
  }: Props = $props();

  let menuOpen = $state(false);
  let editingTitle = $state(false);
  let choosingSnooze = $state(false);
  let choosingTask = $state(false);
  let jiraUnavailable = $state(false);
  let taskSaving = $state(false);
  let taskError = $state<string | null>(null);
  let customSnoozeOpen = $state(false);
  let customSnoozeDraft = $state("2ч");
  let titleDraft = $state("");
  let savingTitle = $state(false);
  let renameError = $state<string | null>(null);
  let titleFormEl = $state<HTMLFormElement | null>(null);
  let titleInputEl = $state<HTMLInputElement | null>(null);
  let titleTriggerEl = $state<HTMLButtonElement | null>(null);
  let snoozeMenuEl = $state<HTMLDivElement | null>(null);
  let customSnoozeInputEl = $state<HTMLInputElement | null>(null);
  let renameRequestId = 0;
  let taskRequestId = 0;
  let lastSessionKey: string | null = null;

  const uid = $props.id();
  const renameErrorId = `${uid}-rename-error`;

  function isFocusOutsideForm(): boolean {
    const active = document.activeElement;
    return isUsableFocusTarget(active) && !titleFormEl?.contains(active);
  }

  const activeNodeId = $derived(sessionStore.activeNodeId);
  const sessionKey = $derived(`${activeNodeId ?? ""}:${session.id}`);
  const titleGenerating = $derived(
    wsConnected &&
      (node ? node.state === "online" : true) &&
      sessionStore.isTitleGenerating(activeNodeId, session.id),
  );
  const manualRegenerating = $derived(
    sessionStore.isManualTitleRegenerating(activeNodeId, session.id),
  );
  const titleActionBusy = $derived(savingTitle || manualRegenerating);
  const canRegenerateTitle = $derived(
    writeEnabled && node?.autoRenameEnabled === true,
  );

  $effect(() => {
    const key = sessionKey;
    untrack(() => {
      if (lastSessionKey !== null && lastSessionKey !== key) {
        renameRequestId += 1;
        taskRequestId += 1;
        editingTitle = false;
        savingTitle = false;
        renameError = null;
        choosingTask = false;
        jiraUnavailable = false;
        taskSaving = false;
        taskError = null;
      }
      lastSessionKey = key;
    });
  });
  const mobileTask = $derived(isPhone ? (session.task ?? null) : null);
  const mobileTaskKey = $derived(mobileTask?.key ?? null);
  const mobileTaskHref = $derived(safeExternalHttpUrl(mobileTask?.url));
  const mobileTaskLabel = $derived(
    mobileTask
      ? `${mobileTask.source === "jira" ? "Jira" : "Задача"} ${mobileTask.key}`
      : "",
  );
  const showMobileTaskControls = $derived(isPhone && Boolean(onSaveTask));
  const cachedJiraConnected = $derived(getJiraConnected(atlassian, activeNodeId));
  const canUseJira = $derived(Boolean(atlassian && activeNodeId));
  const directTaskToSettings = $derived(
    !session.task &&
      cachedJiraConnected === false &&
      Boolean(activeNodeId && onOpenJiraSettings),
  );
  const showMobileJiraPicker = $derived(
    canUseJira && cachedJiraConnected !== false && !jiraUnavailable,
  );
  const stackNodeSubtitle = $derived(Boolean(nodeBadgeLabel || mobileTaskKey));

  $effect(() => {
    if ((!isPhone || !writeEnabled) && choosingTask) {
      choosingTask = false;
      taskError = null;
    }
  });

  function handleOpenJiraSettingsFromMenu(): void {
    choosingTask = false;
    taskError = null;
    suppressCloseAutoFocus = true;
    menuOpen = false;
    if (activeNodeId) {
      onOpenJiraSettings?.(activeNodeId, titleTriggerEl);
    }
  }

  function openTaskPickerSubview(): void {
    if (!writeEnabled || taskSaving) return;
    if (directTaskToSettings) {
      handleOpenJiraSettingsFromMenu();
      return;
    }
    choosingSnooze = false;
    customSnoozeOpen = false;
    editingTitle = false;
    taskError = null;
    jiraUnavailable = cachedJiraConnected === false;
    choosingTask = true;
  }

  async function commitMobileTask(
    next: Schemas["SessionTask"] | null,
    closeMenuOnSuccess: boolean,
  ): Promise<void> {
    if (!onSaveTask || !writeEnabled || taskSaving) return;
    const reqId = ++taskRequestId;
    taskSaving = true;
    taskError = null;
    try {
      await onSaveTask(next);
      if (reqId !== taskRequestId) return;
      choosingTask = false;
      if (closeMenuOnSuccess) {
        menuOpen = false;
      }
    } catch (err) {
      if (reqId !== taskRequestId) return;
      taskError =
        err instanceof Error && err.message.trim()
          ? err.message
          : next === null
            ? "Не удалось отвязать задачу."
            : "Не удалось сохранить задачу сессии.";
    } finally {
      if (reqId === taskRequestId) {
        taskSaving = false;
      }
    }
  }
  const isRunningSession = $derived(
    summary
      ? classifySessionTone(summary) === "running"
      : sessionStore.openDialogs.length === 0 &&
          sessionStore.pendingSubagentDialogStreams.length === 0 &&
          session.status !== "waiting_input" &&
          session.status !== "error" &&
          (session.status === "running" ||
            session.status === "stopping" ||
            sessionStore.subagentStreams.some((s) => s.status === "running")),
  );
  let snoozeNowMs = $state(Date.now());
  // Undo can restore a manual snooze, but cannot recreate the registration turn.
  const snoozeOptions = $derived({ silent: summary?.schedule?.waiting });
  const activeSnooze = $derived(
    snooze && activeNodeId ? snooze.get(activeNodeId, session.id) : null,
  );

  $effect(() => {
    if (isRunningSession && choosingSnooze) {
      choosingSnooze = false;
      customSnoozeOpen = false;
    }
  });
  const snoozePresets = $derived(
    buildSnoozePresets(snoozeNowMs, {
      morningHour: snoozeMorningHour,
      eveningHour: snoozeEveningHour,
    }),
  );
  const parsedCustomSnooze = $derived(
    parseCustomSnoozeDuration(customSnoozeDraft, snoozeNowMs, {
      morningHour: snoozeMorningHour,
    }),
  );
  const customSnoozePreview = $derived(
    parsedCustomSnooze !== null
      ? formatSnoozeUntil(parsedCustomSnooze, snoozeNowMs)
      : null,
  );

  function isEditableTarget(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    return (
      target instanceof HTMLInputElement ||
      target instanceof HTMLTextAreaElement ||
      target.isContentEditable
    );
  }

  function focusSnoozeMenuButton(index: number): void {
    if (!snoozeMenuEl) return;
    const buttons = Array.from(
      snoozeMenuEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
    );
    if (buttons.length === 0) return;
    const clamped = ((index % buttons.length) + buttons.length) % buttons.length;
    buttons[clamped]?.focus();
  }

  function handleSnoozeMenuKeydown(event: KeyboardEvent): void {
    if (!choosingSnooze || customSnoozeOpen || !snoozeMenuEl) return;
    if (isEditableTarget(event.target)) return;
    const buttons = Array.from(
      snoozeMenuEl.querySelectorAll<HTMLButtonElement>("button:not(:disabled)"),
    );
    if (buttons.length === 0) return;
    const currentIdx = buttons.findIndex(
      (btn) => btn === document.activeElement || btn === event.target,
    );
    switch (event.key) {
      case "ArrowDown":
        event.preventDefault();
        focusSnoozeMenuButton(currentIdx < 0 ? 0 : currentIdx + 1);
        break;
      case "ArrowUp":
        event.preventDefault();
        focusSnoozeMenuButton(currentIdx < 0 ? buttons.length - 1 : currentIdx - 1);
        break;
      case "Home":
        event.preventDefault();
        focusSnoozeMenuButton(0);
        break;
      case "End":
        event.preventDefault();
        focusSnoozeMenuButton(buttons.length - 1);
        break;
    }
  }

  $effect(() => {
    if (
      !menuOpen ||
      !choosingSnooze ||
      customSnoozeOpen ||
      isRunningSession ||
      !snooze ||
      !activeNodeId
    ) {
      return;
    }
    const handleDigitShortcut = (event: KeyboardEvent) => {
      if (
        event.defaultPrevented ||
        event.metaKey ||
        event.ctrlKey ||
        event.altKey ||
        isEditableTarget(event.target)
      ) {
        return;
      }
      if (event.key >= "1" && event.key <= "9") {
        const idx = Number.parseInt(event.key, 10) - 1;
        const preset = snoozePresets[idx];
        if (!preset) return;
        event.preventDefault();
        event.stopPropagation();
        snooze.snoozeTimed(activeNodeId, session.id, preset.resolveUntilMs(Date.now()), snoozeOptions);
        choosingSnooze = false;
        customSnoozeOpen = false;
        menuOpen = false;
      }
    };
    window.addEventListener("keydown", handleDigitShortcut);
    return () => window.removeEventListener("keydown", handleDigitShortcut);
  });

  async function openSnoozeSubmenu(): Promise<void> {
    if (isRunningSession) return;
    snoozeNowMs = Date.now();
    customSnoozeOpen = false;
    choosingSnooze = true;
    await tick();
    if (choosingSnooze && !customSnoozeOpen) {
      focusSnoozeMenuButton(0);
    }
  }

  async function openCustomSnooze(): Promise<void> {
    snoozeNowMs = Date.now();
    customSnoozeOpen = true;
    await tick();
    if (customSnoozeOpen) {
      customSnoozeInputEl?.focus();
      customSnoozeInputEl?.select();
    }
  }

  function submitCustomSnooze(): void {
    if (!snooze || !activeNodeId) return;
    const until = parseCustomSnoozeDuration(customSnoozeDraft, Date.now(), {
      morningHour: snoozeMorningHour,
    });
    if (until === null) return;
    snooze.snoozeTimed(activeNodeId, session.id, until, snoozeOptions);
    customSnoozeOpen = false;
    choosingSnooze = false;
    menuOpen = false;
  }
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

  const archiveShortcut = $derived(isMacPlatform() ? "⌘E" : "Ctrl+E");

  function handleArchiveToggle(): void {
    if (!summary || archiveActionDisabled) return;
    menuOpen = false;
    if (isArchived) {
      if (onRestoreSession) {
        onRestoreSession(summary);
      } else {
        void archive.requestRestore(summary);
      }
    } else if (onArchiveSession) {
      onArchiveSession(summary);
    } else {
      void archive.requestArchive(summary);
    }
  }

  async function startEditTitle(): Promise<void> {
    if (titleActionBusy) return;
    renameRequestId += 1;
    choosingSnooze = false;
    customSnoozeOpen = false;
    savingTitle = false;
    renameError = null;
    titleDraft = session.title;
    editingTitle = true;
    menuOpen = true;
    await tick();
    if (!editingTitle) return;
    titleInputEl?.focus();
    titleInputEl?.select();
  }

  function regenerateTitle(): void {
    if (!canRegenerateTitle || savingTitle || titleGenerating) return;
    suppressCloseAutoFocus = true;
    menuOpen = false;
    void tick().then(() => {
      restoreFocusWithoutTooltip(titleTriggerEl);
    });
    void sessionStore.regenerateTitle().catch(() => {
      // Title generation is non-critical; silent fallback clears the shimmer without surfacing an error.
    });
  }

  let suppressCloseAutoFocus = false;

  async function cancelEditTitle(): Promise<void> {
    const movedOutside = isFocusOutsideForm();
    renameRequestId += 1;
    editingTitle = false;
    savingTitle = false;
    renameError = null;
    suppressCloseAutoFocus = movedOutside;
    menuOpen = false;
    await tick();
    if (!movedOutside && !isUsableFocusTarget(document.activeElement)) {
      restoreFocusWithoutTooltip(titleTriggerEl);
    }
  }

  async function saveTitle(): Promise<void> {
    if (!writeEnabled || titleActionBusy) return;
    const trimmed = titleDraft.trim();
    if (!trimmed || trimmed === session.title) {
      editingTitle = false;
      await cancelEditTitle();
      return;
    }
    const reqId = ++renameRequestId;
    savingTitle = true;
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
        savingTitle = false;
      }
    }
  }

  function handleMenuOpenChange(next: boolean): void {
    menuOpen = next;
    if (!next) {
      renameRequestId += 1;
      taskRequestId += 1;
      editingTitle = false;
      savingTitle = false;
      choosingSnooze = false;
      choosingTask = false;
      jiraUnavailable = false;
      taskSaving = false;
      taskError = null;
      customSnoozeOpen = false;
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
          class="zavod-session-title-btn {stackNodeSubtitle ? 'is-stacked' : ''} {isPhone ? 'is-phone' : ''}"
        >
          {#if stackNodeSubtitle}
            <span class="flex w-full min-w-0 items-center {isPhone ? 'gap-1' : 'gap-1.5'}">
              <AnimatedSessionTitle
                testId="session-title"
                text={session.title || session.id}
                {sessionKey}
                generating={titleGenerating}
                inline={true}
                class="min-w-0"
              />
              <span class="zavod-session-title-chevron" aria-hidden="true">
                <Icon name="chevron-down" size={14} />
              </span>
            </span>
            <span class="zavod-session-meta-subtitle">
              {#if mobileTaskKey}
                <span
                  data-testid="header-mobile-task-key"
                  class="zavod-session-task-subtitle {nodeBadgeLabel ? 'has-node' : ''}"
                >
                  {mobileTaskKey}
                </span>
                {#if nodeBadgeLabel}
                  <span class="zavod-session-meta-sep" aria-hidden="true">·</span>
                {/if}
              {/if}
              {#if nodeBadgeLabel}
                <span
                  data-testid="header-node-badge"
                  class="zavod-session-node-subtitle"
                >
                  {nodeBadgeLabel}
                </span>
              {/if}
            </span>
          {:else}
            <AnimatedSessionTitle
              testId="session-title"
              text={session.title || session.id}
              {sessionKey}
              generating={titleGenerating}
              inline={true}
              class="min-w-0"
            />
            <span class="zavod-session-title-chevron" aria-hidden="true">
              <Icon name="chevron-down" size={14} />
            </span>
          {/if}
          {#if titleGenerating}
            <span class="sr-only">Генерируется название</span>
          {/if}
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
          if ((editingTitle && savingTitle) || taskSaving) {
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
        class="zavod-session-title-menu relative z-[var(--zavod-z-menu)] {choosingTask ? 'is-task-picker' : ''}"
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
              class="flex flex-col gap-[0.375rem]"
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
                class="h-[2.3125rem] w-full rounded-lg border {renameError
                  ? 'border-status-danger'
                  : 'border-border-strong'} bg-bg-canvas px-2.5 text-sm text-text-primary focus:border-focus-ring focus:outline-none"
              />
              {#if renameError}
                <span
                  id={renameErrorId}
                  role="alert"
                  class="text-xs leading-snug text-status-danger"
                >
                  {renameError}
                </span>
              {/if}
              <Button
                type="submit"
                variant="secondary"
                size="md"
                class="h-[2.1875rem] w-full justify-start px-3 !border-0 !bg-bg-elevated !text-sm !font-normal !text-text-primary hover:!bg-bg-elevated"
                disabled={!writeEnabled || titleActionBusy}
              >
                Сохранить
              </Button>
            </form>
          {:else if choosingSnooze && snooze && activeNodeId}
            {#if customSnoozeOpen}
              <form
                data-testid="session-header-snooze-custom-form"
                class="flex flex-col gap-2 p-1.5"
                onsubmit={(e) => {
                  e.preventDefault();
                  e.stopPropagation();
                  submitCustomSnooze();
                }}
              >
                <label class="text-xs text-text-secondary">
                  Когда вернуть
                  <input
                    bind:this={customSnoozeInputEl}
                    type="text"
                    data-testid="session-header-snooze-custom-input"
                    bind:value={customSnoozeDraft}
                    placeholder="45м, 2ч, 18:00, завтра, пн 10:00, 15.05"
                    aria-invalid={customSnoozeDraft.trim().length > 0 && parsedCustomSnooze === null
                      ? "true"
                      : undefined}
                    oninput={() => {
                      snoozeNowMs = Date.now();
                    }}
                    onkeydown={(e) => {
                      if (e.key === "Escape") {
                        e.preventDefault();
                        e.stopPropagation();
                        customSnoozeOpen = false;
                        void tick().then(() => focusSnoozeMenuButton(0));
                      }
                    }}
                    class="mt-1 w-full rounded-md border {customSnoozeDraft.trim().length > 0 && parsedCustomSnooze === null
                      ? 'border-status-danger'
                      : 'border-border-strong'} bg-bg-surface px-2 py-1 text-[0.8125rem] text-text-primary focus:border-focus-ring focus:outline-none"
                  />
                </label>
                {#if customSnoozePreview}
                  <div
                    data-testid="session-header-snooze-custom-preview"
                    class="text-xs text-status-running-text"
                  >
                    {customSnoozePreview}
                  </div>
                {:else if customSnoozeDraft.trim().length > 0}
                  <div
                    data-testid="session-header-snooze-custom-error"
                    class="text-xs text-text-secondary"
                  >
                    Например: 45м, 2ч, 18:00, завтра, пн 10:00, 15.05
                  </div>
                {/if}
                <div class="flex items-center justify-end gap-1.5">
                  <button
                    type="button"
                    onclick={(e) => {
                      e.stopPropagation();
                      customSnoozeOpen = false;
                      void tick().then(() => focusSnoozeMenuButton(0));
                    }}
                    class="rounded-md px-2 py-1 text-xs text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                  >
                    Назад
                  </button>
                  <button
                    type="submit"
                    data-testid="session-header-snooze-custom-submit"
                    disabled={parsedCustomSnooze === null}
                    class="rounded-md bg-primary-bg px-2.5 py-1 text-xs font-medium text-primary-fg hover:bg-primary-bg-hover disabled:opacity-45 disabled:cursor-default cursor-pointer"
                  >
                    Отложить
                  </button>
                </div>
              </form>
            {:else}
              <!-- svelte-ignore a11y_no_static_element_interactions -->
              <div
                bind:this={snoozeMenuEl}
                data-testid="session-header-snooze-menu"
                onkeydown={handleSnoozeMenuKeydown}
                class="zavod-session-menu-actions"
              >
                <button
                  type="button"
                  onclick={() => (choosingSnooze = false)}
                  class="zavod-session-menu-item text-text-secondary!"
                >
                  <span>← Назад</span>
                </button>
                <div class="my-1 border-t border-border-default"></div>
                {#if activeSnooze}
                  <button
                    type="button"
                    data-testid="session-header-unsnooze-btn"
                    onclick={() => {
                      snooze.unsnooze(activeNodeId, session.id, snoozeOptions);
                      choosingSnooze = false;
                      customSnoozeOpen = false;
                      menuOpen = false;
                    }}
                    class="zavod-session-menu-item"
                  >
                    <span>Вернуть в список</span>
                  </button>
                {/if}
                {#each snoozePresets as preset, idx (preset.id)}
                  <button
                    type="button"
                    data-snooze-preset={preset.id}
                    aria-keyshortcuts={String(idx + 1)}
                    onclick={() => {
                      snooze.snoozeTimed(activeNodeId, session.id, preset.resolveUntilMs(Date.now()), snoozeOptions);
                      choosingSnooze = false;
                      customSnoozeOpen = false;
                      menuOpen = false;
                    }}
                    class="zavod-session-menu-item justify-between"
                  >
                    <span>{preset.label}</span>
                    <span class="text-xs tabular-nums text-text-secondary">{preset.hint}</span>
                  </button>
                {/each}
                <div class="my-1 border-t border-border-default"></div>
                <button
                  type="button"
                  data-testid="session-header-snooze-forever-btn"
                  onclick={() => {
                    snooze.snoozeForever(activeNodeId, session.id, snoozeOptions);
                    choosingSnooze = false;
                    customSnoozeOpen = false;
                    menuOpen = false;
                  }}
                  class="zavod-session-menu-item"
                >
                  <span>Без срока</span>
                </button>
                <button
                  type="button"
                  data-testid="session-header-snooze-custom-btn"
                  onclick={() => void openCustomSnooze()}
                  class="zavod-session-menu-item"
                >
                  <span>Другой срок…</span>
                </button>
              </div>
            {/if}
          {:else if choosingTask && showMobileTaskControls}
            <div
              data-testid="session-header-task-picker"
              class="zavod-session-menu-actions"
            >
              <button
                type="button"
                disabled={taskSaving}
                onclick={() => {
                  choosingTask = false;
                  taskError = null;
                }}
                class="zavod-session-menu-item min-h-[44px] text-text-secondary!"
              >
                <span>← Назад</span>
              </button>
              <div class="my-1 border-t border-border-default"></div>

              {#if !session.task && branchTaskRef}
                <div class="zavod-session-task-detected">
                  Определена из ветки: <code class="font-mono">{branchTaskRef}</code>. Выберите задачу, чтобы закрепить за сессией.
                </div>
              {/if}

              {#if taskError}
                <div class="zavod-session-task-error" role="alert">
                  <Icon name="circle-alert" size={13} class="shrink-0" />
                  <span>{taskError}</span>
                </div>
              {/if}

              {#if showMobileJiraPicker}
                <div class="zavod-session-task-picker-wrap">
                  {#key activeNodeId}
                    <JiraIssuePicker
                      api={atlassian}
                      nodeId={activeNodeId}
                      mode="session-task"
                      hideFooter={true}
                      currentTaskKey={session.task?.key ?? null}
                      onSelectTask={(next) => void commitMobileTask(next, true)}
                      onNotConnected={() => {
                        if (!session.task && activeNodeId && onOpenJiraSettings) {
                          handleOpenJiraSettingsFromMenu();
                        } else {
                          jiraUnavailable = true;
                        }
                      }}
                      onSettings={onOpenJiraSettings && activeNodeId
                        ? handleOpenJiraSettingsFromMenu
                        : undefined}
                    />
                  {/key}
                </div>
                {#if onOpenJiraSettings && activeNodeId}
                  <div class="zavod-session-task-settings-bar">
                    <button
                      type="button"
                      class="zavod-session-task-settings-btn"
                      onclick={handleOpenJiraSettingsFromMenu}
                    >
                      <Icon name="settings" size={12} />
                      <span>Настройки Jira</span>
                    </button>
                  </div>
                {/if}
              {:else}
                <div class="zavod-session-task-disconnected">
                  <p class="m-0 text-xs leading-snug text-text-secondary">
                    {activeNodeId
                      ? "Jira не подключена на этом узле."
                      : "Выберите доступный узел для подключения Jira."}
                  </p>
                  {#if onOpenJiraSettings && activeNodeId}
                    <button
                      type="button"
                      data-testid="session-header-task-connect-jira"
                      class="zavod-session-task-connect-btn"
                      onclick={handleOpenJiraSettingsFromMenu}
                    >
                      Подключить Jira
                    </button>
                  {/if}
                </div>
              {/if}
            </div>
          {:else}
            <div class="zavod-session-menu-actions">
              <div
                data-testid="session-header-full-title"
                class="zavod-session-menu-full-title"
              >
                {session.title || session.id}
              </div>

              {#if showMobileTaskControls}
                {#if mobileTask}
                  <div
                    data-testid="session-header-task-card"
                    class="zavod-session-menu-task"
                  >
                    <div class="zavod-session-menu-task-head">
                      <div class="zavod-session-menu-task-id">
                        <SessionTaskMark task={mobileTask} />
                        {#if mobileTaskHref}
                          <a
                            href={mobileTaskHref}
                            target="_blank"
                            rel="noopener noreferrer"
                            data-testid="session-header-task-link"
                            aria-label={`Открыть ${mobileTaskLabel} в новой вкладке`}
                            class="zavod-session-menu-task-link"
                          >
                            <span class="min-w-0 truncate font-mono font-medium">{mobileTask.key}</span>
                            <Icon name="external-link" size={12} class="shrink-0" />
                          </a>
                        {:else}
                          <span
                            data-testid="session-header-task-link"
                            class="zavod-session-menu-task-key min-w-0 truncate font-mono font-medium"
                          >
                            {mobileTask.key}
                          </span>
                        {/if}
                      </div>
                      <Tooltip
                        text={!writeEnabled ? "Сессия сейчас недоступна для изменения" : ""}
                        disabled={writeEnabled}
                        placement="bottom"
                      >
                        <button
                          type="button"
                          data-testid="session-header-task-detach"
                          aria-label={`Отвязать ${mobileTask.key} от сессии`}
                          disabled={!writeEnabled || taskSaving}
                          onclick={() => void commitMobileTask(null, false)}
                          class="zavod-session-menu-task-detach"
                        >
                          Отвязать
                        </button>
                      </Tooltip>
                    </div>
                    {#if mobileTask.title}
                      <p
                        data-testid="session-header-task-title"
                        class="zavod-session-menu-task-title"
                      >
                        {mobileTask.title}
                      </p>
                    {/if}
                    {#if taskError}
                      <div class="zavod-session-task-error mt-1" role="alert">
                        <Icon name="circle-alert" size={13} class="shrink-0" />
                        <span>{taskError}</span>
                      </div>
                    {/if}
                  </div>
                  {#if writeEnabled}
                    <button
                      type="button"
                      data-testid="session-header-task-change"
                      disabled={taskSaving}
                      onclick={openTaskPickerSubview}
                      class="zavod-session-menu-item min-h-[44px]"
                    >
                      <AtlassianMark product="jira" size={14} class="shrink-0 text-accent" />
                      <span>Сменить задачу…</span>
                    </button>
                  {/if}
                {:else}
                  <Tooltip
                    text={!writeEnabled ? "Сессия сейчас недоступна для изменения" : ""}
                    disabled={writeEnabled}
                    placement="bottom"
                    class="w-full"
                  >
                    <button
                      type="button"
                      data-testid="session-header-task-attach"
                      disabled={!writeEnabled || taskSaving}
                      onclick={openTaskPickerSubview}
                      class="zavod-session-menu-item min-h-[44px] justify-between"
                    >
                      <span class="inline-flex min-w-0 items-center gap-2">
                        <AtlassianMark product="jira" size={14} class="shrink-0 text-accent" />
                        <span class="truncate">
                          {directTaskToSettings ? "Подключить Jira…" : "Прикрепить задачу…"}
                        </span>
                      </span>
                      {#if branchTaskRef && !directTaskToSettings}
                        <span class="shrink-0 font-mono text-xs text-text-muted">
                          {branchTaskRef}
                        </span>
                      {/if}
                    </button>
                  </Tooltip>
                {/if}
                <div class="my-1 border-t border-border-default"></div>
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
                  <div class="my-1 border-t border-border-default"></div>
                {/if}
                <button
                  type="button"
                  data-testid="session-header-rename-btn"
                  disabled={titleActionBusy}
                  onclick={() => void startEditTitle()}
                  class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>Переименовать…</span>
                </button>
                {#if canRegenerateTitle}
                  <button
                    type="button"
                    data-testid="session-header-regenerate-title-btn"
                    disabled={savingTitle || titleGenerating}
                    onclick={() => regenerateTitle()}
                    class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                  >
                    <span class="inline-flex items-center gap-2">
                      {#if titleGenerating}
                        <Icon name="loader-circle" size={14} class="shrink-0 animate-spin text-text-secondary" />
                      {/if}
                      <span>Перегенерировать название</span>
                    </span>
                  </button>
                {/if}
              {/if}

              {#if onRestartProcess}
                {@const restartDisabled =
                  !writeEnabled ||
                  restartingProcess ||
                  session.status === "stopping" ||
                  Boolean(restartDisabledReason)}
                <div class="my-1 border-t border-border-default"></div>
                <Tooltip
                  text={restartDisabledReason ??
                    (restartingProcess
                      ? "Перезапуск процесса уже выполняется"
                      : session.status === "stopping"
                        ? "Дождитесь остановки процесса"
                        : !writeEnabled
                          ? "Недоступно без связи с узлом"
                          : "")}
                  disabled={!restartDisabled}
                  placement="bottom"
                  class="w-full"
                >
                  <button
                    type="button"
                    data-testid="session-header-restart-btn"
                    disabled={restartDisabled}
                    onclick={() => {
                      menuOpen = false;
                      onRestartProcess();
                    }}
                    class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                  >
                    <span class="inline-flex items-center gap-2">
                      <Icon
                        name={restartingProcess ? "loader-circle" : "refresh-cw"}
                        size={14}
                        class="shrink-0 text-text-secondary {restartingProcess ? 'animate-spin' : ''}"
                      />
                      <span>{restartingProcess ? "Перезапуск…" : "Перезапустить процесс"}</span>
                    </span>
                  </button>
                </Tooltip>
              {/if}

              <div class="my-1 border-t border-border-default"></div>

              {#if !isArchived && snooze && activeNodeId}
                {#if !isRunningSession}
                  <button
                    type="button"
                    data-testid="session-header-snooze-btn"
                    onclick={() => void openSnoozeSubmenu()}
                    class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                  >
                    <span>{activeSnooze ? "Отложено…" : "Отложить…"}</span>
                  </button>
                {:else if activeSnooze}
                  <button
                    type="button"
                    data-testid="session-header-unsnooze-btn"
                    onclick={() => {
                      snooze.unsnooze(activeNodeId, session.id, snoozeOptions);
                      menuOpen = false;
                    }}
                    class="zavod-session-menu-item {isPhone ? 'min-h-[44px]' : ''}"
                  >
                    <span>Вернуть в список</span>
                  </button>
                {/if}
              {/if}

              <Tooltip text={archiveTooltipText} placement="bottom" class="w-full">
                <button
                  type="button"
                  data-testid="session-header-archive-btn"
                  disabled={archiveActionDisabled}
                  onclick={handleArchiveToggle}
                  class="zavod-session-menu-item justify-between {isPhone ? 'min-h-[44px]' : ''}"
                >
                  <span>
                    {isArchived ? "Восстановить из архива" : "В архив"}
                  </span>
                  {#if !isArchived && !isPhone}
                    <kbd class="shrink-0 font-sans text-xs text-text-muted">
                      {archiveShortcut}
                    </kbd>
                  {/if}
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
    font-family: var(--font-sans);
    font-size: 0.9375rem;
    font-weight: 600;
    line-height: 1.40625rem;
    color: var(--zavod-text-primary);
  }

  .zavod-session-title-btn {
    display: inline-flex;
    align-items: center;
    gap: 0.5625rem;
    min-width: 0;
    max-width: 100%;
    padding: 0.4375rem 0.5625rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: var(--zavod-text-primary);
    font-family: var(--font-sans);
    font-size: 0.9375rem;
    font-weight: 550;
    line-height: 1.3125rem;
    text-align: left;
    cursor: pointer;
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-title-btn:hover,
  .zavod-session-title-btn[aria-expanded="true"] {
    background: var(--zavod-bg-elevated);
  }

  .zavod-session-title-btn.is-stacked {
    flex-direction: column;
    align-items: flex-start;
    justify-content: center;
    gap: 0.0625rem;
    min-height: 2.75rem;
    padding: 0.25rem 0.5625rem;
    line-height: 1.25rem;
  }

  .zavod-session-title-btn.is-phone {
    padding-inline: 0.25rem;
  }

  .zavod-session-meta-subtitle {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    max-width: 100%;
    min-width: 0;
    line-height: 0.875rem;
  }

  .zavod-session-task-subtitle {
    flex: none;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--font-mono);
    font-size: 0.65625rem;
    font-weight: 500;
    line-height: 0.875rem;
    color: var(--zavod-accent-text);
  }

  .zavod-session-task-subtitle.has-node {
    max-width: 65%;
  }

  .zavod-session-meta-sep {
    flex: none;
    font-size: 0.6875rem;
    line-height: 0.875rem;
    color: var(--zavod-text-faint);
  }

  .zavod-session-node-subtitle {
    display: block;
    min-width: 0;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 0.6875rem;
    font-weight: 400;
    line-height: 0.875rem;
    color: var(--zavod-text-muted);
  }

  .zavod-session-title-chevron {
    display: inline-flex;
    flex: none;
    color: var(--zavod-text-muted);
  }

  :global(.zavod-session-title-menu) {
    width: min(259px, calc(100vw - 16px));
    max-height: calc(100dvh - 68px);
    overflow-y: auto;
    padding: 0.25rem;
    border: 1px solid var(--zavod-border-default);
    border-radius: var(--zavod-radius-lg);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
    box-shadow: var(--zavod-shadow-popover);
    font-family: var(--font-sans);
    font-size: 0.875rem;
    line-height: 1.5;
  }

  :global(.zavod-session-title-menu.is-task-picker) {
    width: min(372px, calc(100vw - 16px));
  }

  .zavod-session-menu-task {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.375rem 0.625rem 0.4375rem;
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-bg-surface);
  }

  .zavod-session-menu-task-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .zavod-session-menu-task-id {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    min-width: 0;
  }

  .zavod-session-menu-task-link {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    min-height: 2.75rem;
    min-width: 0;
    font-size: 0.8125rem;
    color: var(--zavod-accent-text);
    text-decoration: none;
  }

  .zavod-session-menu-task-link:hover {
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .zavod-session-menu-task-key {
    display: block;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    line-height: 2.75rem;
    font-size: 0.8125rem;
    color: var(--zavod-text-primary);
  }

  .zavod-session-menu-task-detach {
    flex: none;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    min-height: 2.75rem;
    padding: 0.25rem 0.625rem;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.75rem;
    cursor: pointer;
  }

  .zavod-session-menu-task-detach:hover:enabled {
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger-text);
  }

  .zavod-session-menu-task-detach:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .zavod-session-menu-task-title {
    margin: 0;
    font-size: 0.75rem;
    line-height: 1.35;
    color: var(--zavod-text-secondary);
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .zavod-session-task-detected {
    padding: 0.375rem 0.5rem;
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-bg-surface);
    font-size: 0.75rem;
    line-height: 1.4;
    color: var(--zavod-text-muted);
  }

  .zavod-session-task-error {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.4375rem 0.625rem;
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger);
    font-size: 0.75rem;
    line-height: 1.35;
    overflow-wrap: anywhere;
  }

  .zavod-session-task-picker-wrap {
    display: flex;
    flex-direction: column;
    min-height: 0;
    max-height: 20rem;
    padding: 0.25rem 0.125rem;
  }

  .zavod-session-task-settings-bar {
    display: flex;
    justify-content: flex-end;
    padding: 0.25rem 0.25rem 0.125rem;
    border-top: 1px solid var(--zavod-border-subtle);
  }

  .zavod-session-task-settings-btn {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    min-height: 2.75rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    padding: 0.25rem 0.625rem;
    background: transparent;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.75rem;
    cursor: pointer;
  }

  .zavod-session-task-settings-btn:hover {
    background: var(--zavod-bg-elevated);
    color: var(--zavod-text-primary);
  }

  .zavod-session-task-disconnected {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.5rem;
  }

  .zavod-session-task-connect-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    min-height: 2.75rem;
    padding: 0 0.75rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-primary-bg);
    color: var(--zavod-primary-fg);
    font: inherit;
    font-size: 0.8125rem;
    font-weight: 500;
    cursor: pointer;
  }

  .zavod-session-menu-body {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .zavod-session-menu-meta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
    padding: 0.3125rem 0.5rem 0.5625rem;
    margin-bottom: 2px;
  }

  .zavod-session-menu-actions {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .zavod-session-menu-full-title {
    padding: 0.375rem 0.625rem 0.5rem;
    margin-bottom: 2px;
    border-bottom: 1px solid var(--zavod-border-subtle);
    font-size: 0.8125rem;
    font-weight: 500;
    line-height: 1.4;
    color: var(--zavod-text-primary);
    overflow-wrap: anywhere;
  }

  .zavod-session-menu-item {
    display: flex;
    width: 100%;
    align-items: center;
    gap: 0.5rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    padding: 0.4375rem 0.625rem;
    color: var(--zavod-text-primary);
    font-family: inherit;
    font-size: 0.875rem;
    line-height: 1.45;
    text-align: left;
    cursor: pointer;
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .zavod-session-menu-item:hover:not(:disabled) {
    background: var(--zavod-bg-elevated);
  }

  .zavod-session-menu-item:disabled {
    color: var(--zavod-text-muted);
    opacity: 0.7;
    cursor: default;
  }

  .zavod-session-menu-item-danger {
    color: var(--zavod-status-danger);
  }

  .zavod-session-menu-item-danger:hover:not(:disabled) {
    background: var(--zavod-status-danger-soft);
  }

  .zavod-session-menu-confirm {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    border: 1px solid var(--zavod-status-danger-border);
    border-radius: var(--zavod-radius-sm);
    background: var(--zavod-status-danger-soft);
    padding: 0.4375rem 0.625rem;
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
