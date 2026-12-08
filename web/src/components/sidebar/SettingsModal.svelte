<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick } from "svelte";
  import type { NodeInfo, Session } from "../../gen/client.js";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    SETTINGS_SECTIONS,
    type SettingsSectionId,
  } from "../../lib/settingsCatalog.js";
  import {
    formatLocalPreferenceValue,
    parseActionGroupDefault,
    parseBusySubmitPreference,
    type ActionGroupDefaultPreference,
    type BusySubmitPreference,
    type PreferencesStore,
    type SectionResetBatch,
  } from "../../stores/preferences.svelte.js";
  import { VisibleUndoTimer } from "../../stores/undoTimer.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    initialSectionId?: SettingsSectionId;
    initialFieldId?: string | null;
    session?: Session | null;
    activeNode?: NodeInfo;
    nodes?: readonly NodeInfo[];
    canReturnToSearch?: boolean;
    onReturnToSearch?: () => void;
    onOpenPeers?: () => void;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    preferences,
    isPhone = false,
    initialSectionId = "delivery",
    initialFieldId = null,
    session = null,
    activeNode,
    nodes = [],
    canReturnToSearch = false,
    onReturnToSearch,
    onOpenPeers,
    onClose,
    onAfterClose,
  }: Props = $props();

  const uid = $props.id();
  const busyModeSelectId = `${uid}-busy-mode`;
  const busyModeDescId = `${uid}-busy-mode-desc`;
  const groupDefaultSelectId = `${uid}-group-default`;
  const groupDefaultDescId = `${uid}-group-default-desc`;
  const undoPauseOwner = Symbol("settings-reset-undo");

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let activeSection = $state<SettingsSectionId>("delivery");
  let highlightedFieldId = $state<string | null>(null);
  let confirmingResetSection = $state<"delivery" | "display" | null>(null);
  let pendingLeaveAction = $state<(() => void) | null>(null);
  let undoConflictNotice = $state<string | null>(null);

  const resetUndoTimer = new VisibleUndoTimer<SectionResetBatch>();

  onDestroy(() => {
    resetUndoTimer.destroy();
  });

  $effect(() => {
    if (!open) {
      confirmingResetSection = null;
      pendingLeaveAction = null;
      highlightedFieldId = null;
      return;
    }
    activeSection = initialSectionId;
    highlightedFieldId = initialFieldId;
  });

  $effect(() => {
    const fieldId = highlightedFieldId;
    if (!open || !fieldId || !dialogEl) return;
    void tick().then(() => {
      const target = dialogEl?.querySelector<HTMLElement>(
        `[data-setting-field="${fieldId}"]`,
      );
      target?.scrollIntoView?.({ block: "nearest" });
    });
  });

  const BUSY_OPTIONS: readonly {
    readonly value: BusySubmitPreference;
    readonly label: string;
    readonly desktopDescription: string;
    readonly touchDescription: string;
  }[] = [
    {
      value: "steer",
      label: "Уточнить сейчас",
      desktopDescription:
        "По умолчанию кнопка пытается отправить уточнение в текущий ход. ⌘ Enter — разово поставить в очередь.",
      touchDescription:
        "По умолчанию кнопка пытается отправить уточнение в текущий ход. Удержание кнопки откроет разовый выбор.",
    },
    {
      value: "queue",
      label: "Поставить в очередь",
      desktopDescription:
        "По умолчанию кнопка добавляет сообщение в очередь. ⌘ Enter — разово попытаться уточнить текущий ход.",
      touchDescription:
        "По умолчанию кнопка добавляет сообщение в очередь. Удержание кнопки откроет разовый выбор.",
    },
  ];

  const GROUP_DEFAULT_OPTIONS: readonly {
    readonly value: ActionGroupDefaultPreference;
    readonly label: string;
    readonly description: string;
  }[] = [
    {
      value: "collapsed",
      label: "Свёрнуты",
      description:
        "Группы шагов исполнителя показаны одной строкой до явного раскрытия.",
    },
    {
      value: "expanded",
      label: "Развёрнуты",
      description:
        "Группы шагов открыты по умолчанию. Явное сворачивание в разговоре сохраняется.",
    },
  ];

  const activeBusyOption = $derived(
    BUSY_OPTIONS.find((opt) => opt.value === preferences.busySubmitMode) ??
      BUSY_OPTIONS[0],
  );
  const activeGroupOption = $derived(
    GROUP_DEFAULT_OPTIONS.find(
      (opt) => opt.value === preferences.actionGroupDefault,
    ) ?? GROUP_DEFAULT_OPTIONS[0],
  );
  const useTouchHint = $derived(isPhone || isTouchPhoneInput(isPhone));
  const activeBusyDescription = $derived(
    useTouchHint
      ? activeBusyOption.touchDescription
      : activeBusyOption.desktopDescription,
  );

  const currentSectionMeta = $derived(
    SETTINGS_SECTIONS.find((s) => s.id === activeSection) ?? SETTINGS_SECTIONS[0],
  );

  const currentModifiedFields = $derived(
    activeSection === "delivery" || activeSection === "display"
      ? preferences.getModifiedFieldsForSection(activeSection)
      : [],
  );

  const duplicateNodeNames = $derived.by<Record<string, true>>(() => {
    const counts: Record<string, number> = Object.create(null);
    for (const n of nodes) {
      const k = n.name.trim().toLowerCase();
      counts[k] = (counts[k] ?? 0) + 1;
    }
    const dupes: Record<string, true> = Object.create(null);
    for (const [k, c] of Object.entries(counts)) {
      if (c > 1) dupes[k] = true;
    }
    return dupes;
  });

  const undoEntry = $derived(resetUndoTimer.entry);
  const undoProgressPercent = $derived(
    undoEntry
      ? Math.round(
          Math.max(0, Math.min(1, undoEntry.remainingMs / undoEntry.durationMs)) *
            100,
        )
      : 0,
  );

  function handleBusyModeChange(event: Event): void {
    const target = event.currentTarget as HTMLSelectElement;
    preferences.setBusySubmitMode(parseBusySubmitPreference(target.value));
    confirmingResetSection = null;
  }

  function handleGroupDefaultChange(event: Event): void {
    const target = event.currentTarget as HTMLSelectElement;
    preferences.setActionGroupDefault(parseActionGroupDefault(target.value));
    confirmingResetSection = null;
  }

  function requestLeaveOrRun(action: () => void): void {
    if (confirmingResetSection !== null) {
      pendingLeaveAction = action;
      return;
    }
    action();
  }

  function selectSection(next: SettingsSectionId): void {
    if (next === activeSection) return;
    requestLeaveOrRun(() => {
      activeSection = next;
      highlightedFieldId = null;
      confirmingResetSection = null;
      pendingLeaveAction = null;
    });
  }

  function startResetPreview(): void {
    if (
      (activeSection !== "delivery" && activeSection !== "display") ||
      currentModifiedFields.length === 0
    ) {
      return;
    }
    undoConflictNotice = null;
    confirmingResetSection = activeSection;
  }

  function confirmSectionReset(): void {
    if (!confirmingResetSection) return;
    const batch = preferences.resetSection(confirmingResetSection);
    confirmingResetSection = null;
    pendingLeaveAction = null;
    if (batch) {
      undoConflictNotice = null;
      resetUndoTimer.open(batch);
    }
  }

  function handleUndoSectionReset(): void {
    const current = resetUndoTimer.entry;
    if (!current) return;
    const outcome = preferences.undoSectionReset(current.payload);
    resetUndoTimer.dismiss(current.id);
    if (outcome.skippedConcurrent.length > 0) {
      undoConflictNotice =
        "Некоторые параметры были изменены параллельно (в этой или другой вкладке) и не были перезаписаны при отмене сброса.";
    } else {
      undoConflictNotice = null;
    }
  }

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (highlightedFieldId) {
      const control = dialogEl.querySelector<HTMLElement>(
        `[data-setting-field="${highlightedFieldId}"] select, [data-setting-field="${highlightedFieldId}"] button`,
      );
      if (control) {
        restoreFocusWithoutTooltip(control);
        return;
      }
    }
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) {
      if (confirmingResetSection !== null) {
        open = true;
        pendingLeaveAction = () => {
          confirmingResetSection = null;
          pendingLeaveAction = null;
          onClose();
        };
        return;
      }
      onClose();
    }
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-black/65 backdrop-blur-[1px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      data-testid="settings-modal"
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[88dvh] w-[min(600px,calc(100vw-16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel shadow-2xl"
    >
      <div class="flex items-center justify-between gap-2 border-b border-border-subtle px-4 py-3">
        <Dialog.Title class="flex min-w-0 items-center gap-1.5 text-[13px] font-medium text-text-primary">
          <span class="truncate">Настройки</span>
          <span class="text-text-faint">·</span>
          <span class="truncate text-text-muted">{currentSectionMeta.scopeLabel}</span>
        </Dialog.Title>

        <div class="flex shrink-0 items-center gap-1">
          {#if canReturnToSearch && onReturnToSearch}
            <Button
              variant="ghost"
              size="xs"
              data-testid="settings-return-search-btn"
              onclick={() => requestLeaveOrRun(onReturnToSearch)}
              class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
            >
              К поиску
            </Button>
          {/if}
          <Dialog.Close
            bind:ref={closeButtonEl}
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            aria-label="Закрыть настройки"
          >
            <Icon name="x" size={16} />
          </Dialog.Close>
        </div>
      </div>

      <!-- Section tabs -->
      <div
        role="tablist"
        aria-label="Разделы настроек"
        class="flex shrink-0 items-center gap-1 overflow-x-auto border-b border-border-subtle px-3 py-1.5"
      >
        {#each SETTINGS_SECTIONS as section (section.id)}
          {@const selected = activeSection === section.id}
          <button
            type="button"
            role="tab"
            aria-selected={selected}
            data-testid="settings-section-tab-{section.id}"
            onclick={() => selectSection(section.id)}
            class="inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs transition-colors cursor-pointer {selected
              ? 'bg-bg-active font-medium text-text-primary'
              : 'text-text-secondary hover:bg-bg-hover hover:text-text-primary'} {isPhone
              ? 'min-h-[44px]'
              : '[@media(pointer:coarse)]:min-h-[44px]'}"
          >
            <span>{section.title}</span>
          </button>
        {/each}
      </div>

      <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 py-4 space-y-4">
        {#if pendingLeaveAction}
          <div
            role="alert"
            data-testid="settings-unsaved-confirm"
            class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/40 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
          >
            <span>Незавершённое подтверждение сброса. Продолжить или отбросить?</span>
            <div class="flex items-center gap-1.5">
              <Button
                variant="ghost"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                onclick={() => (pendingLeaveAction = null)}
              >
                Продолжить
              </Button>
              <Button
                variant="warning"
                size="xs"
                class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                onclick={() => {
                  const fn = pendingLeaveAction;
                  confirmingResetSection = null;
                  pendingLeaveAction = null;
                  fn?.();
                }}
              >
                Отбросить
              </Button>
            </div>
          </div>
        {/if}

        {#if preferences.storageError}
          <div
            role="alert"
            data-testid="settings-storage-error"
            class="rounded-lg border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
          >
            {preferences.storageError}
          </div>
        {/if}

        {#if undoConflictNotice}
          <div
            role="alert"
            data-testid="settings-undo-conflict-alert"
            class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-danger/35 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
          >
            <span class="min-w-0 flex-1">{undoConflictNotice}</span>
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
              onclick={() => (undoConflictNotice = null)}
            >
              Понятно
            </Button>
          </div>
        {/if}

        {#if activeSection === "delivery"}
          <section class="space-y-3" aria-labelledby="settings-delivery-heading">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h3
                  id="settings-delivery-heading"
                  class="text-[13px] font-medium text-text-primary"
                >
                  Отправка
                </h3>
                <p class="mt-0.5 text-[11px] text-text-muted">
                  Область действия: только этот браузер. Разовый выбор в поле ввода не меняет настройку.
                </p>
              </div>
              {#if currentModifiedFields.length > 0 && confirmingResetSection !== "delivery"}
                <Button
                  variant="ghost"
                  size="xs"
                  data-testid="settings-reset-section-btn"
                  class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                  onclick={startResetPreview}
                >
                  Сбросить раздел
                </Button>
              {/if}
            </div>

            <div
              data-testid="pref-busy-mode-row"
              data-setting-field="busySubmitMode"
              class="flex flex-col gap-3 rounded-xl border bg-bg-surface/60 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between sm:gap-4 {highlightedFieldId ===
              'busySubmitMode'
                ? 'border-accent ring-1 ring-accent/40'
                : 'border-border-default'}"
            >
              <div class="min-w-0 flex-1 space-y-1">
                <label
                  for={busyModeSelectId}
                  class="block text-[13px] font-medium text-text-primary"
                >
                  Отправка во время работы
                </label>
                <Dialog.Description
                  id={busyModeDescId}
                  class="text-[12px] leading-[18px] text-text-secondary"
                >
                  {activeBusyDescription}
                </Dialog.Description>
              </div>

              <div class="relative w-full shrink-0 sm:w-auto sm:min-w-[196px]">
                <select
                  id={busyModeSelectId}
                  aria-describedby={busyModeDescId}
                  data-testid="pref-busy-mode-select"
                  value={preferences.busySubmitMode}
                  onchange={handleBusyModeChange}
                  class="w-full appearance-none rounded-lg border border-border-default bg-bg-panel pl-3 pr-9 text-[13px] font-medium text-text-primary transition-colors hover:border-border-strong focus:border-accent focus:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 cursor-pointer {isPhone
                    ? 'min-h-[44px] py-2'
                    : 'h-9 py-1.5'}"
                >
                  {#each BUSY_OPTIONS as option (option.value)}
                    <option value={option.value}>{option.label}</option>
                  {/each}
                </select>
                <Icon
                  name="chevron-down"
                  size={14}
                  class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-text-muted"
                />
              </div>
            </div>
          </section>
        {:else if activeSection === "display"}
          <section class="space-y-3" aria-labelledby="settings-display-heading">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h3
                  id="settings-display-heading"
                  class="text-[13px] font-medium text-text-primary"
                >
                  Отображение и лента
                </h3>
                <p class="mt-0.5 text-[11px] text-text-muted">
                  Область действия: только этот браузер. Явное переключение в конкретном разговоре имеет приоритет.
                </p>
              </div>
              {#if currentModifiedFields.length > 0 && confirmingResetSection !== "display"}
                <Button
                  variant="ghost"
                  size="xs"
                  data-testid="settings-reset-section-btn"
                  class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                  onclick={startResetPreview}
                >
                  Сбросить раздел
                </Button>
              {/if}
            </div>

            <div
              data-testid="pref-group-default-row"
              data-setting-field="actionGroupDefault"
              class="flex flex-col gap-3 rounded-xl border bg-bg-surface/60 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between sm:gap-4 {highlightedFieldId ===
              'actionGroupDefault'
                ? 'border-accent ring-1 ring-accent/40'
                : 'border-border-default'}"
            >
              <div class="min-w-0 flex-1 space-y-1">
                <label
                  for={groupDefaultSelectId}
                  class="block text-[13px] font-medium text-text-primary"
                >
                  Раскрытие групп действий по умолчанию
                </label>
                <p
                  id={groupDefaultDescId}
                  class="text-[12px] leading-[18px] text-text-secondary"
                >
                  {activeGroupOption.description}
                </p>
              </div>

              <div class="relative w-full shrink-0 sm:w-auto sm:min-w-[196px]">
                <select
                  id={groupDefaultSelectId}
                  aria-describedby={groupDefaultDescId}
                  data-testid="pref-group-default-select"
                  value={preferences.actionGroupDefault}
                  onchange={handleGroupDefaultChange}
                  class="w-full appearance-none rounded-lg border border-border-default bg-bg-panel pl-3 pr-9 text-[13px] font-medium text-text-primary transition-colors hover:border-border-strong focus:border-accent focus:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 cursor-pointer {isPhone
                    ? 'min-h-[44px] py-2'
                    : 'h-9 py-1.5'}"
                >
                  {#each GROUP_DEFAULT_OPTIONS as option (option.value)}
                    <option value={option.value}>{option.label}</option>
                  {/each}
                </select>
                <Icon
                  name="chevron-down"
                  size={14}
                  class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-text-muted"
                />
              </div>
            </div>
          </section>
        {:else if activeSection === "session"}
          <section class="space-y-3" aria-labelledby="settings-session-heading">
            <div>
              <h3
                id="settings-session-heading"
                class="text-[13px] font-medium text-text-primary"
              >
                Текущая сессия
              </h3>
              <p class="mt-0.5 text-[11px] text-text-muted">
                Область действия: только открытая задача на её узле.
              </p>
            </div>

            {#if session}
              <div class="space-y-2 rounded-xl border border-border-default bg-bg-surface/60 p-3.5 text-xs">
                <div class="flex items-center justify-between gap-2">
                  <span class="text-text-muted">Задача</span>
                  <span class="truncate font-medium text-text-primary">
                    {session.title || session.id}
                  </span>
                </div>
                {#if activeNode}
                  <div class="flex items-center justify-between gap-2">
                    <span class="text-text-muted">Узел</span>
                    <span class="font-mono text-text-primary">
                      {activeNode.name} ({activeNode.nodeId})
                    </span>
                  </div>
                {/if}
                <div class="flex items-center justify-between gap-2">
                  <span class="text-text-muted">Среда</span>
                  <Badge tone="neutral" mono>{session.harness}</Badge>
                </div>
                <div
                  data-setting-field="session.modelId"
                  class="flex items-center justify-between gap-2 rounded px-1 py-0.5 {highlightedFieldId ===
                  'session.modelId'
                    ? 'bg-accent-soft'
                    : ''}"
                >
                  <span class="text-text-muted">Модель</span>
                  <span class="font-mono text-text-primary">
                    {session.modelId || "По умолчанию среды"}
                  </span>
                </div>
                <div
                  data-setting-field="session.thinkingLevel"
                  class="flex items-center justify-between gap-2 rounded px-1 py-0.5 {highlightedFieldId ===
                  'session.thinkingLevel'
                    ? 'bg-accent-soft'
                    : ''}"
                >
                  <span class="text-text-muted">Глубина рассуждения</span>
                  <span class="font-mono text-text-primary">
                    {session.thinkingLevel || "По умолчанию"}
                  </span>
                </div>
                <div
                  data-setting-field="session.permissionMode"
                  class="flex items-center justify-between gap-2 rounded px-1 py-0.5 {highlightedFieldId ===
                  'session.permissionMode'
                    ? 'bg-accent-soft'
                    : ''}"
                >
                  <span class="text-text-muted">Режим доступа</span>
                  <span class="font-mono text-text-primary">
                    {session.permissionMode || "По умолчанию"}
                  </span>
                </div>
                <p class="border-t border-border-subtle pt-2 text-[11px] text-text-muted">
                  Изменение модели, глубины и режима доступа выполняется в панели ввода задачи и проверяется узлом-владельцем.
                </p>
              </div>
            {:else}
              <div class="rounded-xl border border-dashed border-border-default px-4 py-6 text-center text-xs text-text-muted">
                Откройте задачу, чтобы увидеть параметры конкретной сессии.
              </div>
            {/if}
          </section>
        {:else}
          <section class="space-y-3" aria-labelledby="settings-nodes-heading">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div>
                <h3
                  id="settings-nodes-heading"
                  class="text-[13px] font-medium text-text-primary"
                >
                  Машины и подключения
                </h3>
                <p class="mt-0.5 text-[11px] text-text-muted">
                  Редактирование глобальной конфигурации узлов в этом пилоте не поддерживается.
                </p>
              </div>
              {#if onOpenPeers}
                <Button
                  variant="secondary"
                  size="xs"
                  data-testid="settings-open-peers-btn"
                  class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                  onclick={() => {
                    onClose();
                    onOpenPeers();
                  }}
                >
                  Управление подключениями
                </Button>
              {/if}
            </div>

            {#if nodes.length === 0}
              <div class="rounded-xl border border-dashed border-border-default px-4 py-6 text-center text-xs text-text-muted">
                Узлы пока не загружены.
              </div>
            {:else}
              <div class="space-y-2" data-setting-field="nodes.connections">
                {#each nodes as node (node.nodeId)}
                  <div class="rounded-xl border border-border-default bg-bg-surface/60 px-3.5 py-2.5 text-xs">
                    <div class="flex flex-wrap items-center justify-between gap-2">
                      <div class="flex min-w-0 items-center gap-1.5">
                        <span class="truncate font-medium text-text-primary">
                          {node.name}
                        </span>
                        {#if duplicateNodeNames[node.name.trim().toLowerCase()]}
                          <span class="font-mono text-[10px] text-text-muted">
                            {node.nodeId}
                          </span>
                        {/if}
                      </div>
                      <div class="flex items-center gap-1.5">
                        <Badge tone={node.state === "online" ? "online" : "danger"}>
                          {node.state === "online" ? "В сети" : "Недоступен"}
                        </Badge>
                        <Badge tone="neutral" mono>{node.role}</Badge>
                      </div>
                    </div>
                    <div class="mt-1 flex flex-wrap items-center gap-2 font-mono text-[10px] text-text-muted">
                      <span>ID: {node.nodeId}</span>
                      {#if node.nodeEpoch}
                        <span>epoch: {node.nodeEpoch.slice(0, 8)}</span>
                      {/if}
                      <span>сред: {node.capabilities.length}</span>
                    </div>
                  </div>
                {/each}
              </div>
            {/if}
          </section>
        {/if}

        <!-- Inline section reset preview & confirmation -->
        {#if confirmingResetSection && currentModifiedFields.length > 0}
          <div
            data-testid="settings-reset-preview"
            class="space-y-2.5 rounded-xl border border-status-warning/40 bg-status-warning-soft/60 p-3.5 text-xs"
          >
            <div class="font-medium text-text-primary">
              Сбросить изменённые параметры раздела «{currentSectionMeta.title}»?
            </div>
            <ul class="space-y-1.5">
              {#each currentModifiedFields as change (change.field)}
                <li class="flex flex-wrap items-center gap-1.5 text-[12px]">
                  <span class="text-text-secondary">{change.label}:</span>
                  <span class="font-medium text-text-primary">
                    {formatLocalPreferenceValue(change.field, change.previousValue)}
                  </span>
                  <span aria-hidden="true" class="text-text-muted">→</span>
                  <span class="font-medium text-accent">
                    {formatLocalPreferenceValue(change.field, change.nextValue)}
                  </span>
                </li>
              {/each}
            </ul>
            <div class="flex items-center justify-end gap-2">
              <Button
                variant="ghost"
                size="xs"
                data-testid="settings-reset-cancel-btn"
                class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                onclick={() => (confirmingResetSection = null)}
              >
                Отмена
              </Button>
              <Button
                variant="warning"
                size="xs"
                data-testid="settings-reset-confirm-btn"
                class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                onclick={confirmSectionReset}
              >
                Сбросить
              </Button>
            </div>
          </div>
        {/if}
      </div>

      <!-- Visible-time Undo toast for local section reset -->
      {#if undoEntry}
        <div
          role="status"
          aria-live="polite"
          data-testid="settings-reset-undo-toast"
          data-paused={undoEntry.paused ? "true" : "false"}
          onpointerenter={() => resetUndoTimer.setHover(true, undoPauseOwner)}
          onpointerleave={() => resetUndoTimer.setHover(false, undoPauseOwner)}
          onfocusin={() => resetUndoTimer.setFocus(true, undoPauseOwner)}
          onfocusout={(event) => {
            const current = event.currentTarget as HTMLElement | null;
            const related = event.relatedTarget as Node | null;
            if (current && related && current.contains(related)) return;
            resetUndoTimer.setFocus(false, undoPauseOwner);
          }}
          class="shrink-0 border-t border-border-subtle bg-bg-elevated"
        >
          <div class="flex items-center justify-between gap-2 px-4 py-2 text-xs">
            <span class="text-text-primary">
              Раздел сброшен ({undoEntry.payload.changes.length})
            </span>
            <div class="flex items-center gap-1.5">
              <button
                type="button"
                data-testid="settings-reset-undo-btn"
                onclick={handleUndoSectionReset}
                class="rounded px-2 py-1 font-medium text-accent hover:bg-bg-hover cursor-pointer {isPhone
                  ? 'min-h-[44px] px-3'
                  : '[@media(pointer:coarse)]:min-h-[44px]'}"
              >
                Отменить
              </button>
              <button
                type="button"
                data-testid="settings-reset-undo-dismiss-btn"
                aria-label="Скрыть уведомление"
                onclick={() => resetUndoTimer.dismiss(undoEntry.id)}
                class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                  ? 'h-11 w-11'
                  : 'h-6 w-6 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
              >
                <Icon name="x" size={12} />
              </button>
            </div>
          </div>
          <div aria-hidden="true" class="h-[2px] w-full bg-border-subtle">
            <div
              data-testid="settings-reset-undo-progress"
              style="width: {undoProgressPercent}%;"
              class="h-full bg-accent/80 transition-[width] duration-75 linear"
            ></div>
          </div>
        </div>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
