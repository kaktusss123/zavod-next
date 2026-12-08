<script lang="ts">
  import { Dialog } from "bits-ui";
  import { onDestroy, tick, untrack } from "svelte";
  import type { NodeInfo, Session } from "../../gen/client.js";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    SETTINGS_FIELDS,
    SETTINGS_SECTIONS,
    type SettingsSectionId,
  } from "../../lib/settingsCatalog.js";
  import {
    formatLocalPreferenceValue,
    parseActionGroupDefault,
    parseBusySubmitPreference,
    type ActionGroupDefaultPreference,
    type BusySubmitPreference,
    type LocalFieldChange,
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
  const railSearchInputId = `${uid}-rail-search`;
  const undoPauseOwner = Symbol("settings-reset-undo");

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);
  let railSearchEl = $state<HTMLInputElement | null>(null);
  let activeSection = $state<SettingsSectionId>("delivery");
  let selectedNodeId = $state<string | null>(null);
  let railQuery = $state("");
  let mobileShowingNav = $state(false);
  let highlightedFieldId = $state<string | null>(null);
  let confirmingResetSection = $state<"delivery" | "display" | null>(null);
  let pendingLeaveAction = $state<(() => void) | null>(null);
  let undoConflictNotice = $state<string | null>(null);

  const resetUndoTimer = new VisibleUndoTimer<SectionResetBatch>();
  let wasOpen = false;

  onDestroy(() => {
    resetUndoTimer.destroy();
  });

  $effect(() => {
    if (!open) {
      wasOpen = false;
      confirmingResetSection = null;
      pendingLeaveAction = null;
      highlightedFieldId = null;
      railQuery = "";
      mobileShowingNav = false;
      return;
    }
    if (wasOpen) return;
    wasOpen = true;
    untrack(() => {
      activeSection = initialSectionId;
      highlightedFieldId = initialFieldId;
      mobileShowingNav = false;
      if (initialSectionId === "nodes") {
        if (initialFieldId?.startsWith("node:")) {
          selectedNodeId = initialFieldId.slice("node:".length);
        } else {
          selectedNodeId = activeNode?.nodeId ?? nodes[0]?.nodeId ?? null;
        }
      } else if (!selectedNodeId && nodes.length > 0) {
        selectedNodeId = activeNode?.nodeId ?? nodes[0]?.nodeId ?? null;
      }
    });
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

  const BROWSER_SECTIONS = SETTINGS_SECTIONS.filter((s) => s.id !== "nodes");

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

  const deliveryModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("delivery"),
  );
  const displayModifiedFields = $derived(
    preferences.getModifiedFieldsForSection("display"),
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

  const selectedNode = $derived(
    nodes.find((n) => n.nodeId === selectedNodeId) ??
      activeNode ??
      nodes[0] ??
      null,
  );

  const railNeedle = $derived(railQuery.trim().toLowerCase());

  const filteredBrowserSections = $derived.by(() => {
    if (!railNeedle) return BROWSER_SECTIONS;
    return BROWSER_SECTIONS.filter((section) => {
      const sectionHaystack = [
        section.title,
        section.description,
        section.scopeLabel,
        section.id === "delivery" ? "отправка лента действия" : "",
        section.id === "display" ? "тема шрифт плотность лента" : "",
        section.id === "session" ? "доступ права модель глубина сессия" : "",
      ]
        .join(" ")
        .toLowerCase();
      if (sectionHaystack.includes(railNeedle)) return true;
      return SETTINGS_FIELDS.some(
        (field) =>
          field.sectionId === section.id &&
          [field.label, field.description, ...field.keywords]
            .join(" ")
            .toLowerCase()
            .includes(railNeedle),
      );
    });
  });

  const filteredNodes = $derived.by(() => {
    if (!railNeedle) return nodes;
    return nodes.filter((node) => {
      const haystack = [
        node.name,
        node.nodeId,
        node.role,
        node.role === "local" ? "локальный этот mac" : "удалённый",
        "узлы узел машины подключения peers",
      ]
        .join(" ")
        .toLowerCase();
      return haystack.includes(railNeedle);
    });
  });

  const breadcrumbCurrent = $derived.by(() => {
    if (activeSection === "nodes") {
      return selectedNode?.name ?? "Узлы";
    }
    return (
      SETTINGS_SECTIONS.find((s) => s.id === activeSection)?.title ?? "Общие"
    );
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

  function shortNodeId(id: string): string {
    return id.length > 8 ? id.slice(-8) : id;
  }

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
    requestLeaveOrRun(() => {
      activeSection = next;
      highlightedFieldId = null;
      confirmingResetSection = null;
      pendingLeaveAction = null;
      mobileShowingNav = false;
    });
  }

  function selectNode(nodeId: string): void {
    requestLeaveOrRun(() => {
      activeSection = "nodes";
      selectedNodeId = nodeId;
      highlightedFieldId = null;
      confirmingResetSection = null;
      pendingLeaveAction = null;
      mobileShowingNav = false;
    });
  }

  function startResetPreview(targetSection: "delivery" | "display"): void {
    const modified =
      targetSection === "delivery"
        ? deliveryModifiedFields
        : displayModifiedFields;
    if (modified.length === 0) return;
    undoConflictNotice = null;
    confirmingResetSection = targetSection;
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

  function handleDialogKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (
      event.key === "/" &&
      !event.metaKey &&
      !event.ctrlKey &&
      !event.altKey
    ) {
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName;
      if (
        tag === "INPUT" ||
        tag === "TEXTAREA" ||
        tag === "SELECT" ||
        target?.isContentEditable
      ) {
        return;
      }
      event.preventDefault();
      if (isPhone) {
        mobileShowingNav = true;
      }
      void tick().then(() => {
        railSearchEl?.focus();
        railSearchEl?.select();
      });
    }
  }

  function handleRailSearchKeydown(event: KeyboardEvent): void {
    if (event.isComposing || event.keyCode === 229) return;
    if (event.key === "Escape" && railQuery.length > 0) {
      event.preventDefault();
      event.stopPropagation();
      railQuery = "";
      return;
    }
    if (event.key === "Enter") {
      if (filteredBrowserSections.length > 0) {
        event.preventDefault();
        selectSection(filteredBrowserSections[0]!.id);
      } else if (filteredNodes.length > 0) {
        event.preventDefault();
        selectNode(filteredNodes[0]!.nodeId);
      }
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

{#snippet resetPreviewBox(
  sectionLabel: string,
  changes: readonly LocalFieldChange[],
)}
  <div
    data-testid="settings-reset-preview"
    class="space-y-2.5 rounded-xl border border-status-warning/40 bg-status-warning-soft/60 p-4 text-xs"
  >
    <div class="font-medium text-text-primary">
      Сбросить изменённые параметры раздела «{sectionLabel}»?
    </div>
    <ul class="space-y-1.5">
      {#each changes as change (change.field)}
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
{/snippet}

{#snippet feedActionsCard(resetTestId: string)}
  {@const highlighted = highlightedFieldId === "actionGroupDefault"}
  {@const expandedPreview = preferences.actionGroupDefault === "expanded"}
  <section class="space-y-3" aria-labelledby="settings-feed-heading">
    <div class="flex items-center justify-between gap-2">
      <h3
        id="settings-feed-heading"
        class="text-[15px] font-medium text-text-primary"
      >
        Лента
      </h3>
      {#if displayModifiedFields.length > 0 && confirmingResetSection !== "display"}
        <Button
          variant="ghost"
          size="xs"
          data-testid={resetTestId}
          class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
          onclick={() => startResetPreview("display")}
        >
          Сбросить раздел
        </Button>
      {/if}
    </div>

    <div
      data-testid="pref-group-default-row"
      data-setting-field="actionGroupDefault"
      class="relative overflow-hidden rounded-xl border transition-colors {highlighted
        ? 'border-[#5b8fd9]/60 bg-[#141a24]/60'
        : 'border-white/[0.08] bg-[#121211]'}"
    >
      {#if highlighted}
        <span
          aria-hidden="true"
          class="absolute inset-y-3 left-0 w-[3px] rounded-r bg-[#5b8fd9]"
        ></span>
      {/if}

      <div class="flex flex-col gap-3 px-5 py-4 sm:flex-row sm:items-center sm:justify-between sm:gap-6">
        <div class="min-w-0 flex-1 space-y-1">
          <label
            for={groupDefaultSelectId}
            class="block text-[14px] font-medium text-text-primary"
          >
            Действия в ленте
          </label>
          <p
            id={groupDefaultDescId}
            class="text-[13px] leading-[19px] text-text-secondary"
          >
            {activeGroupOption.description}
          </p>
        </div>

        <div class="relative w-full shrink-0 sm:w-auto sm:min-w-[200px]">
          <select
            id={groupDefaultSelectId}
            aria-describedby={groupDefaultDescId}
            data-testid="pref-group-default-select"
            value={preferences.actionGroupDefault}
            onchange={handleGroupDefaultChange}
            class="w-full appearance-none rounded-lg border bg-[#16181c]/90 pl-3.5 pr-9 text-[13px] font-medium text-text-primary transition-colors focus:border-[#5b8fd9] focus:outline-none focus-visible:ring-2 focus-visible:ring-[#5b8fd9]/40 cursor-pointer {highlighted
              ? 'border-[#5b8fd9]/80 ring-1 ring-[#5b8fd9]/35'
              : 'border-white/[0.12] hover:border-white/25'} {isPhone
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

      <!-- Visual feed actions preview matching prefs.png -->
      <div
        data-testid="pref-feed-preview"
        data-group-mode={preferences.actionGroupDefault}
        class="border-t border-white/[0.07] bg-[#0d0d0c]/85 px-5 py-4 text-[12px]"
      >
        <div class="mb-3 text-[11px] text-text-muted">Пример</div>

        <div class="space-y-4 pl-2">
          <!-- Previous turn -->
          <div class="space-y-1.5">
            <div class="text-[12px] text-text-muted">Предыдущий ход</div>
            <div class="flex items-center gap-2 text-[13px] text-text-secondary">
              <span aria-hidden="true" class="inline-flex items-center gap-[2px]">
                <span class="h-3 w-[2px] rounded-full bg-white/35"></span>
                <span class="h-3 w-[2px] rounded-full bg-white/20"></span>
              </span>
              <span class="font-medium text-text-primary">2 actions</span>
              <span class="text-text-muted">· bash, read</span>
              <Icon
                name={expandedPreview ? "chevron-down" : "chevron-right"}
                size={13}
                class="text-text-muted"
              />
            </div>

            {#if expandedPreview}
              <div class="space-y-1.5 pl-4 pt-1 font-mono text-[11px] text-text-secondary">
                <div class="flex items-center gap-2">
                  <span aria-hidden="true" class="h-1.5 w-1.5 rounded-full bg-white/35"></span>
                  <span class="uppercase tracking-wide text-text-muted">READ</span>
                  <span class="text-text-primary">stores/composer.ts</span>
                </div>
                <div class="flex items-center gap-2">
                  <span aria-hidden="true" class="h-1.5 w-1.5 rounded-full bg-white/35"></span>
                  <span class="uppercase tracking-wide text-text-muted">BASH</span>
                  <span class="text-text-primary">git · status</span>
                </div>
              </div>
            {/if}
          </div>

          <!-- Latest turn -->
          <div class="space-y-2">
            <div class="text-[12px] text-text-muted">Последний ход</div>
            <div class="flex items-center gap-2 text-[13px] text-text-secondary">
              <span aria-hidden="true" class="inline-flex items-center">
                <span class="h-3 w-[2px] rounded-full bg-white/35"></span>
              </span>
              <span>1 action</span>
              <span class="text-text-muted">· bash</span>
              <Icon name="chevron-down" size={13} class="text-text-muted" />
            </div>

            <div class="space-y-2 pt-1 font-mono text-[12px]">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-3">
                  <span aria-hidden="true" class="h-1.5 w-1.5 rounded-full bg-white/40"></span>
                  <span class="text-[11px] uppercase tracking-wide text-text-muted">BASH</span>
                  <span class="text-text-primary">npm · run test</span>
                </div>
                <div class="flex items-center gap-2 text-[11px] text-text-muted">
                  <span class="rounded border border-white/10 bg-white/[0.03] px-1.5 py-0.5 text-text-secondary">
                    exit 0
                  </span>
                  <span class="underline decoration-white/25 underline-offset-2">more</span>
                </div>
              </div>

              <div class="pl-8 text-[12px] text-text-secondary">
                <span class="text-text-faint">$ </span>
                <span class="text-text-primary">npm</span> run test -- composer-persistence --run
              </div>

              <div class="ml-8 rounded-lg border border-white/[0.08] bg-[#111110] px-3 py-2 text-[12px] text-text-secondary">
                12 runs per scenario
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    {#if confirmingResetSection === "display" && displayModifiedFields.length > 0}
      {@render resetPreviewBox("Лента", displayModifiedFields)}
    {/if}
  </section>
{/snippet}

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
      class="fixed inset-0 bg-black/65 backdrop-blur-[2px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      data-testid="settings-modal"
      onkeydown={handleDialogKeydown}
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
      class="fixed top-1/2 left-1/2 flex h-[min(84vh,700px)] max-h-[90dvh] w-[min(92vw,1020px)] -translate-x-1/2 -translate-y-1/2 overflow-hidden rounded-2xl border border-white/10 bg-[#0d0d0c] shadow-2xl"
    >
      <!-- Left navigation rail (uses <nav>, never <aside>) -->
      <nav
        aria-label="Разделы настроек"
        data-testid="settings-nav-rail"
        class="shrink-0 flex-col border-white/[0.07] bg-[#111110] p-3 md:flex md:w-[232px] md:border-r {isPhone
          ? mobileShowingNav
            ? 'flex w-full'
            : 'hidden'
          : mobileShowingNav
            ? 'flex w-full md:w-[232px]'
            : 'hidden md:flex'}"
      >
        <!-- Rail top search input with / keycap badge -->
        <div
          class="flex items-center gap-2 rounded-lg border border-white/[0.08] bg-[#161614] px-2.5 transition-colors focus-within:border-white/20 {isPhone
            ? 'min-h-[44px]'
            : 'h-9'}"
        >
          <Icon name="search" size={14} class="text-text-muted" />
          <input
            bind:this={railSearchEl}
            id={railSearchInputId}
            type="text"
            data-testid="settings-rail-search"
            aria-label="Поиск по настройкам"
            value={railQuery}
            oninput={(event) => {
              railQuery = event.currentTarget.value;
            }}
            onkeydown={handleRailSearchKeydown}
            placeholder="Поиск"
            class="min-w-0 flex-1 bg-transparent text-[13px] text-text-primary placeholder:text-text-muted focus:outline-none"
          />
          {#if railQuery}
            <button
              type="button"
              aria-label="Очистить поиск настроек"
              onclick={() => {
                railQuery = "";
                railSearchEl?.focus();
              }}
              class="inline-flex items-center justify-center rounded text-text-muted hover:text-text-primary cursor-pointer {isPhone
                ? 'h-9 w-9'
                : 'h-5 w-5'}"
            >
              <Icon name="x" size={13} />
            </button>
          {:else}
            <kbd
              aria-hidden="true"
              class="rounded-[5px] border border-white/10 bg-white/[0.04] px-1.5 py-0.5 font-mono text-[11px] leading-none text-text-muted"
            >
              /
            </kbd>
          {/if}
        </div>

        <div class="mt-2 min-h-0 flex-1 overflow-y-auto overscroll-contain">
          {#if filteredBrowserSections.length > 0}
            <div class="px-2.5 pt-2 pb-1 text-[11px] font-normal text-text-muted">
              Этот браузер
            </div>
            <div class="space-y-0.5">
              {#each filteredBrowserSections as section (section.id)}
                {@const selected = activeSection === section.id}
                <button
                  type="button"
                  aria-current={selected ? "page" : undefined}
                  data-testid="settings-section-tab-{section.id}"
                  onclick={() => selectSection(section.id)}
                  class="flex w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-[13px] transition-colors cursor-pointer {selected
                    ? 'bg-white/[0.07] font-medium text-text-primary'
                    : 'text-text-secondary hover:bg-white/[0.04] hover:text-text-primary'} {isPhone
                    ? 'min-h-[44px] py-2'
                    : 'py-2 [@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  <Icon
                    name={section.icon}
                    size={15}
                    class={selected ? "text-text-primary" : "text-text-muted"}
                  />
                  <span class="min-w-0 flex-1 truncate">{section.title}</span>
                </button>
              {/each}
            </div>
          {/if}

          {#if filteredNodes.length > 0 || (nodes.length === 0 && (!railNeedle || "узлы подключения машины".includes(railNeedle)))}
            <div class="px-2.5 pt-4 pb-1 text-[11px] font-normal text-text-muted">
              Узлы
            </div>
            <div class="space-y-0.5">
              {#if nodes.length === 0}
                <button
                  type="button"
                  aria-current={activeSection === "nodes" ? "page" : undefined}
                  data-testid="settings-section-tab-nodes"
                  onclick={() => selectSection("nodes")}
                  class="flex w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-[13px] transition-colors cursor-pointer {activeSection ===
                  'nodes'
                    ? 'bg-white/[0.07] font-medium text-text-primary'
                    : 'text-text-secondary hover:bg-white/[0.04] hover:text-text-primary'} {isPhone
                    ? 'min-h-[44px] py-2'
                    : 'py-2 [@media(pointer:coarse)]:min-h-[44px]'}"
                >
                  <Icon name="server" size={15} class="text-text-muted" />
                  <span class="min-w-0 flex-1 truncate">Подключения</span>
                </button>
              {:else}
                {#each filteredNodes as node (node.nodeId)}
                  {@const selected =
                    activeSection === "nodes" &&
                    selectedNode?.nodeId === node.nodeId}
                  <button
                    type="button"
                    aria-current={selected ? "page" : undefined}
                    data-testid="settings-node-tab-{node.nodeId}"
                    onclick={() => selectNode(node.nodeId)}
                    class="flex w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-[13px] transition-colors cursor-pointer {selected
                      ? 'bg-white/[0.07] font-medium text-text-primary'
                      : 'text-text-secondary hover:bg-white/[0.04] hover:text-text-primary'} {isPhone
                      ? 'min-h-[44px] py-2'
                      : 'py-2 [@media(pointer:coarse)]:min-h-[44px]'}"
                  >
                    <Icon
                      name={node.role === "local" ? "laptop" : "server"}
                      size={15}
                      class={selected ? "text-text-primary" : "text-text-muted"}
                    />
                    <span class="min-w-0 flex-1 truncate">
                      {node.name}
                      {#if node.role === "local"}
                        <span class="ml-1 text-[11px] font-normal text-text-muted">
                          локальный
                        </span>
                      {:else if duplicateNodeNames[node.name.trim().toLowerCase()]}
                        <span class="ml-1 font-mono text-[10px] font-normal text-text-muted">
                          {shortNodeId(node.nodeId)}
                        </span>
                      {/if}
                    </span>
                    <span
                      aria-label={node.state === "online" ? "В сети" : "Недоступен"}
                      class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                        ? 'bg-status-online/80'
                        : 'bg-status-warning'}"
                    ></span>
                  </button>
                {/each}
              {/if}
            </div>
          {/if}

          {#if railNeedle && filteredBrowserSections.length === 0 && filteredNodes.length === 0}
            <div class="px-2.5 py-6 text-center text-[12px] text-text-muted">
              Ничего не найдено
            </div>
          {/if}
        </div>
      </nav>

      <!-- Right content pane -->
      <div
        class="min-w-0 flex-1 flex-col bg-[#0b0b0a] md:flex {isPhone
          ? mobileShowingNav
            ? 'hidden'
            : 'flex'
          : mobileShowingNav
            ? 'hidden md:flex'
            : 'flex'}"
      >
        <!-- Top header bar with breadcrumb, К поиску, and close -->
        <div class="flex h-[50px] shrink-0 items-center justify-between gap-2 border-b border-white/[0.07] px-4 sm:px-6">
          <div class="flex min-w-0 items-center gap-1.5">
            <button
              type="button"
              data-testid="settings-mobile-nav-btn"
              aria-label="Разделы настроек"
              onclick={() => (mobileShowingNav = true)}
              class="inline-flex shrink-0 items-center justify-center rounded-lg text-text-secondary transition-colors hover:bg-white/[0.06] hover:text-text-primary cursor-pointer md:hidden {isPhone
                ? 'h-11 w-11 -ml-2'
                : 'h-8 w-8 -ml-1 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
            >
              <Icon name="chevron-left" size={16} />
            </button>

            <Dialog.Title class="flex min-w-0 items-center gap-1.5 text-[13px] font-normal">
              <span class="shrink-0 text-text-muted">Настройки</span>
              <span aria-hidden="true" class="text-text-faint">/</span>
              <span class="truncate font-medium text-text-primary">
                {breadcrumbCurrent}
              </span>
            </Dialog.Title>
          </div>

          <div class="flex shrink-0 items-center gap-1.5">
            {#if canReturnToSearch && onReturnToSearch}
              <Button
                variant="ghost"
                size="xs"
                data-testid="settings-return-search-btn"
                onclick={() => requestLeaveOrRun(onReturnToSearch)}
                class="gap-1.5 text-text-secondary hover:text-text-primary {isPhone
                  ? 'min-h-[44px] px-3'
                  : '[@media(pointer:coarse)]:min-h-[44px]'}"
              >
                <Icon name="search" size={14} />
                <span>К поиску</span>
              </Button>
            {/if}
            <Dialog.Close
              bind:ref={closeButtonEl}
              class="inline-flex shrink-0 items-center justify-center rounded-lg text-text-muted transition-colors hover:bg-white/[0.07] hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
              aria-label="Закрыть настройки"
            >
              <Icon name="x" size={16} />
            </Dialog.Close>
          </div>
        </div>

        <!-- Scrollable content body -->
        <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-5 py-6 sm:px-9">
          <div class="mx-auto max-w-[680px] space-y-7">
            {#if pendingLeaveAction}
              <div
                role="alert"
                data-testid="settings-unsaved-confirm"
                class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-warning/40 bg-status-warning-soft px-4 py-3 text-xs text-status-warning"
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
                class="rounded-xl border border-status-warning/35 bg-status-warning-soft px-4 py-3 text-xs text-status-warning"
              >
                {preferences.storageError}
              </div>
            {/if}

            {#if undoConflictNotice}
              <div
                role="alert"
                data-testid="settings-undo-conflict-alert"
                class="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-status-danger/35 bg-status-danger-soft px-4 py-3 text-xs text-status-danger"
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
              {@const busyHighlighted = highlightedFieldId === "busySubmitMode"}
              <!-- Общие: Отправка + Лента (matching prefs.png 1:1) -->
              <section class="space-y-3" aria-labelledby="settings-delivery-heading">
                <div class="flex items-center justify-between gap-2">
                  <h3
                    id="settings-delivery-heading"
                    class="text-[15px] font-medium text-text-primary"
                  >
                    Отправка
                  </h3>
                  {#if deliveryModifiedFields.length > 0 && confirmingResetSection !== "delivery"}
                    <Button
                      variant="ghost"
                      size="xs"
                      data-testid="settings-reset-section-btn"
                      class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                      onclick={() => startResetPreview("delivery")}
                    >
                      Сбросить раздел
                    </Button>
                  {/if}
                </div>

                <div
                  data-testid="pref-busy-mode-row"
                  data-setting-field="busySubmitMode"
                  class="relative flex flex-col gap-3 overflow-hidden rounded-xl border px-5 py-4 transition-colors sm:flex-row sm:items-center sm:justify-between sm:gap-6 {busyHighlighted
                    ? 'border-[#5b8fd9]/60 bg-[#141a24]/60'
                    : 'border-white/[0.08] bg-[#121211]'}"
                >
                  {#if busyHighlighted}
                    <span
                      aria-hidden="true"
                      class="absolute inset-y-3 left-0 w-[3px] rounded-r bg-[#5b8fd9]"
                    ></span>
                  {/if}

                  <div class="min-w-0 flex-1 space-y-1">
                    <label
                      for={busyModeSelectId}
                      class="block text-[14px] font-medium text-text-primary"
                    >
                      Отправка во время работы
                    </label>
                    <Dialog.Description
                      id={busyModeDescId}
                      class="text-[13px] leading-[19px] text-text-secondary"
                    >
                      {activeBusyDescription}
                    </Dialog.Description>
                  </div>

                  <div class="relative w-full shrink-0 sm:w-auto sm:min-w-[200px]">
                    <select
                      id={busyModeSelectId}
                      aria-describedby={busyModeDescId}
                      data-testid="pref-busy-mode-select"
                      value={preferences.busySubmitMode}
                      onchange={handleBusyModeChange}
                      class="w-full appearance-none rounded-lg border bg-[#16181c]/90 pl-3.5 pr-9 text-[13px] font-medium text-text-primary transition-colors focus:border-[#5b8fd9] focus:outline-none focus-visible:ring-2 focus-visible:ring-[#5b8fd9]/40 cursor-pointer {busyHighlighted
                        ? 'border-[#5b8fd9]/80 ring-1 ring-[#5b8fd9]/35'
                        : 'border-white/[0.12] hover:border-white/25'} {isPhone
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

                {#if confirmingResetSection === "delivery" && deliveryModifiedFields.length > 0}
                  {@render resetPreviewBox("Отправка", deliveryModifiedFields)}
                {/if}
              </section>

              {@render feedActionsCard("settings-reset-display-btn")}
            {:else if activeSection === "display"}
              <!-- Оформление -->
              <section class="space-y-3" aria-labelledby="settings-appearance-heading">
                <h3
                  id="settings-appearance-heading"
                  class="text-[15px] font-medium text-text-primary"
                >
                  Оформление
                </h3>

                <div class="divide-y divide-white/[0.07] rounded-xl border border-white/[0.08] bg-[#121211]">
                  <div class="flex items-center justify-between gap-4 px-5 py-4">
                    <div>
                      <div class="text-[14px] font-medium text-text-primary">Тема</div>
                      <div class="mt-0.5 text-[13px] text-text-secondary">
                        Тёмная палитра с пониженным контрастом для длительного чтения.
                      </div>
                    </div>
                    <Badge tone="neutral">Тёмная</Badge>
                  </div>
                  <div class="flex items-center justify-between gap-4 px-5 py-4">
                    <div>
                      <div class="text-[14px] font-medium text-text-primary">Типографика</div>
                      <div class="mt-0.5 text-[13px] text-text-secondary">
                        Системный шрифт интерфейса и моноширинный для кода и вывода.
                      </div>
                    </div>
                    <Badge tone="neutral">Системная</Badge>
                  </div>
                </div>
              </section>

              {@render feedActionsCard("settings-reset-section-btn")}

              {#if session}
                <section class="space-y-3" aria-labelledby="settings-display-session-heading">
                  <h3
                    id="settings-display-session-heading"
                    class="text-[15px] font-medium text-text-primary"
                  >
                    Активная сессия
                  </h3>
                  <div class="divide-y divide-white/[0.07] rounded-xl border border-white/[0.08] bg-[#121211] text-[13px]">
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Среда</span>
                      <Badge tone="neutral" mono>{session.harness}</Badge>
                    </div>
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Модель</span>
                      <span class="font-mono text-text-primary">
                        {session.modelId || "По умолчанию среды"}
                      </span>
                    </div>
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Глубина рассуждения</span>
                      <span class="font-mono text-text-primary">
                        {session.thinkingLevel || "По умолчанию"}
                      </span>
                    </div>
                  </div>
                </section>
              {/if}
            {:else if activeSection === "session"}
              <!-- Доступ и параметры сессии -->
              <section class="space-y-3" aria-labelledby="settings-session-heading">
                <h3
                  id="settings-session-heading"
                  class="text-[15px] font-medium text-text-primary"
                >
                  Доступ и параметры сессии
                </h3>

                {#if session}
                  <div class="space-y-3">
                    <div
                      data-setting-field="session.permissionMode"
                      class="relative flex items-center justify-between gap-4 overflow-hidden rounded-xl border px-5 py-4 transition-colors {highlightedFieldId ===
                      'session.permissionMode'
                        ? 'border-[#5b8fd9]/60 bg-[#141a24]/60'
                        : 'border-white/[0.08] bg-[#121211]'}"
                    >
                      {#if highlightedFieldId === "session.permissionMode"}
                        <span
                          aria-hidden="true"
                          class="absolute inset-y-3 left-0 w-[3px] rounded-r bg-[#5b8fd9]"
                        ></span>
                      {/if}
                      <div class="min-w-0 flex-1">
                        <div class="text-[14px] font-medium text-text-primary">
                          Режим доступа
                        </div>
                        <div class="mt-0.5 text-[13px] text-text-secondary">
                          Политика выполнения команд и правок для текущей задачи на узле-владельце.
                        </div>
                      </div>
                      <span class="shrink-0 rounded-lg border border-white/10 bg-[#161614] px-3 py-1.5 font-mono text-[12px] text-text-primary">
                        {session.permissionMode || "По умолчанию"}
                      </span>
                    </div>

                    <div class="divide-y divide-white/[0.07] rounded-xl border border-white/[0.08] bg-[#121211] text-[13px]">
                      <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                        <span class="text-text-secondary">Задача</span>
                        <span class="truncate font-medium text-text-primary">
                          {session.title || session.id}
                        </span>
                      </div>
                      {#if activeNode}
                        <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                          <span class="text-text-secondary">Узел</span>
                          <span class="font-mono text-text-primary">
                            {activeNode.name} ({activeNode.nodeId})
                          </span>
                        </div>
                      {/if}
                      <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                        <span class="text-text-secondary">Среда</span>
                        <Badge tone="neutral" mono>{session.harness}</Badge>
                      </div>
                      <div
                        data-setting-field="session.modelId"
                        class="flex items-center justify-between gap-4 px-5 py-3.5 {highlightedFieldId ===
                        'session.modelId'
                          ? 'bg-[#141a24]/60'
                          : ''}"
                      >
                        <span class="text-text-secondary">Модель</span>
                        <span class="font-mono text-text-primary">
                          {session.modelId || "По умолчанию среды"}
                        </span>
                      </div>
                      <div
                        data-setting-field="session.thinkingLevel"
                        class="flex items-center justify-between gap-4 px-5 py-3.5 {highlightedFieldId ===
                        'session.thinkingLevel'
                          ? 'bg-[#141a24]/60'
                          : ''}"
                      >
                        <span class="text-text-secondary">Глубина рассуждения</span>
                        <span class="font-mono text-text-primary">
                          {session.thinkingLevel || "По умолчанию"}
                        </span>
                      </div>
                    </div>

                    <p class="text-[12px] text-text-muted">
                      Изменение модели, глубины рассуждения и режима доступа выполняется в панели ввода задачи и проверяется узлом-владельцем.
                    </p>
                  </div>
                {:else}
                  <div class="rounded-xl border border-dashed border-white/10 bg-[#121211]/60 px-5 py-8 text-center text-[13px] text-text-muted">
                    Откройте задачу, чтобы увидеть параметры доступа и настройки конкретной сессии.
                  </div>
                {/if}
              </section>
            {:else}
              <!-- Узлы -->
              <section class="space-y-4" aria-labelledby="settings-nodes-heading">
                <div class="flex flex-wrap items-center justify-between gap-3">
                  <div>
                    <h3
                      id="settings-nodes-heading"
                      class="text-[15px] font-medium text-text-primary"
                    >
                      {selectedNode ? selectedNode.name : "Узлы и подключения"}
                    </h3>
                    <p class="mt-0.5 text-[12px] text-text-muted">
                      Подтверждённое состояние узла и управление подключениями.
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

                {#if selectedNode}
                  <div
                    data-setting-field="node:{selectedNode.nodeId}"
                    class="divide-y divide-white/[0.07] rounded-xl border border-white/[0.08] bg-[#121211] text-[13px]"
                  >
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Состояние</span>
                      <Badge tone={selectedNode.state === "online" ? "online" : "danger"}>
                        {selectedNode.state === "online" ? "В сети" : "Недоступен"}
                      </Badge>
                    </div>
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Роль</span>
                      <Badge tone="neutral" mono>{selectedNode.role}</Badge>
                    </div>
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Идентификатор</span>
                      <span class="font-mono text-text-primary">{selectedNode.nodeId}</span>
                    </div>
                    {#if selectedNode.nodeEpoch}
                      <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                        <span class="text-text-secondary">Эпоха узла</span>
                        <span class="font-mono text-text-primary">
                          {selectedNode.nodeEpoch.slice(0, 8)}
                        </span>
                      </div>
                    {/if}
                    <div class="flex items-center justify-between gap-4 px-5 py-3.5">
                      <span class="text-text-secondary">Доступные среды</span>
                      {#if selectedNode.capabilities.length > 0}
                        <div class="flex flex-wrap justify-end gap-1.5">
                          {#each selectedNode.capabilities as cap (cap.harness)}
                            <Badge tone="neutral" mono>{cap.harness}</Badge>
                          {/each}
                        </div>
                      {:else}
                        <span class="text-text-muted">Нет данных</span>
                      {/if}
                    </div>
                  </div>
                {:else}
                  <div
                    data-setting-field="nodes.connections"
                    class="rounded-xl border border-dashed border-white/10 bg-[#121211]/60 px-5 py-8 text-center text-[13px] text-text-muted"
                  >
                    Узлы пока не загружены.
                  </div>
                {/if}
              </section>
            {/if}
          </div>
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
            class="shrink-0 border-t border-white/[0.08] bg-[#161614]"
          >
            <div class="flex items-center justify-between gap-2 px-5 py-2.5 text-xs">
              <span class="text-text-primary">
                Раздел сброшен ({undoEntry.payload.changes.length})
              </span>
              <div class="flex items-center gap-1.5">
                <button
                  type="button"
                  data-testid="settings-reset-undo-btn"
                  onclick={handleUndoSectionReset}
                  class="rounded-md px-2.5 py-1 font-medium text-accent transition-colors hover:bg-white/[0.07] cursor-pointer {isPhone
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
                  class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-white/[0.07] hover:text-text-primary cursor-pointer {isPhone
                    ? 'h-11 w-11'
                    : 'h-6 w-6 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
                >
                  <Icon name="x" size={12} />
                </button>
              </div>
            </div>
            <div aria-hidden="true" class="h-[2px] w-full bg-white/[0.07]">
              <div
                data-testid="settings-reset-undo-progress"
                style="width: {undoProgressPercent}%;"
                class="h-full bg-accent/80 transition-[width] duration-75 linear"
              ></div>
            </div>
          </div>
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
