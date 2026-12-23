<script lang="ts">
  import {
    DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE,
    DEFAULT_BUSY_SUBMIT_PREFERENCE,
    DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE,
    DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE,
    DEFAULT_SUBMIT_SHORTCUT_PREFERENCE,
    formatLocalPreferenceValue,
    type BusySubmitPreference,
    type ImageOptimizePresetPreference,
    type InboxAdvanceScopePreference,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
    type SubmitShortcutPreference,
  } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Switch from "../ui/Switch.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";
  import type { PendingResetPreview } from "./types.js";

  interface Props {
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlightedField?: string | null;
    pendingReset: PendingResetPreview | null;
    onRequestReset: (preview: PendingResetPreview) => void;
    onConfirmReset: () => void;
    onCancelReset: () => void;
    onNotifySingleChange: (title: string, detail: string, spec: SinglePreferenceUndoSpec) => void;
  }

  let {
    preferences,
    isPhone = false,
    highlightedField = null,
    pendingReset,
    onRequestReset,
    onConfirmReset,
    onCancelReset,
    onNotifySingleChange,
  }: Props = $props();

  const busyOptions: readonly SegmentedOption<BusySubmitPreference>[] = [
    { value: "steer", label: "Уточнить сейчас", testId: "pref-busy-steer" },
    { value: "queue", label: "Поставить в очередь", testId: "pref-busy-queue" },
  ];

  const shortcutOptions: readonly SegmentedOption<SubmitShortcutPreference>[] = [
    { value: "enter", label: "Enter — отправить", testId: "pref-shortcut-enter" },
    { value: "mod_enter", label: "⌘/Ctrl+Enter — отправить", testId: "pref-shortcut-mod-enter" },
  ];

  const inboxScopeOptions: readonly SegmentedOption<InboxAdvanceScopePreference>[] = [
    { value: "all", label: "Все из инбокса", testId: "pref-inbox-scope-all" },
    { value: "attention_only", label: "Только ошибки и вопросы", testId: "pref-inbox-scope-attention" },
  ];

  const imagePresetOptions: readonly SegmentedOption<ImageOptimizePresetPreference>[] = [
    { value: "balanced", label: "Сбалансированный", meta: "2048", testId: "pref-image-balanced" },
    { value: "compact", label: "Компактный", meta: "1280", testId: "pref-image-compact" },
    { value: "original", label: "Оригинал", meta: "100%", testId: "pref-image-original" },
  ];

  const modifiedBusy = $derived(
    preferences.busySubmitMode !== DEFAULT_BUSY_SUBMIT_PREFERENCE,
  );
  const modifiedShortcut = $derived(
    preferences.submitShortcut !== DEFAULT_SUBMIT_SHORTCUT_PREFERENCE,
  );
  const modifiedArchiveAdvance = $derived(
    preferences.archiveAutoAdvance !== DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE,
  );
  const modifiedInboxScope = $derived(
    preferences.inboxAdvanceScope !== DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE,
  );
  const modifiedImagePreset = $derived(
    preferences.imageOptimizePreset !== DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE,
  );

  const deliveryModified = $derived(
    preferences.getModifiedFieldsForSection("delivery"),
  );
  const showingDeliveryReset = $derived(pendingReset?.target === "delivery");

  const busyShortcutHint = $derived.by(() => {
    if (isPhone) {
      return preferences.busySubmitMode === "steer"
        ? "При активном ответе сообщение сразу уточнит текущий ход агента."
        : "При активном ответе сообщение встанет в очередь до завершения текущего хода.";
    }
    return preferences.busySubmitMode === "steer"
      ? "Во время работы агента отправка сразу уточняет текущий ход. Очередь доступна разово в меню кнопки отправки."
      : "Во время работы агента отправка ставит сообщение в очередь. Уточнение доступно разово в меню кнопки отправки.";
  });

  function handleBusyChange(next: BusySubmitPreference): void {
    const prev = preferences.busySubmitMode;
    if (prev === next) return;
    preferences.setBusySubmitMode(next);
    onNotifySingleChange(
      "Сохранено",
      `Отправка во время работы: ${formatLocalPreferenceValue("busySubmitMode", next)}`,
      { field: "busySubmitMode", previousValue: prev, expectedValue: next },
    );
  }

  function handleShortcutChange(next: SubmitShortcutPreference): void {
    const prev = preferences.submitShortcut;
    if (prev === next) return;
    preferences.setSubmitShortcut(next);
    onNotifySingleChange(
      "Сохранено",
      `Клавиша отправки: ${formatLocalPreferenceValue("submitShortcut", next)}`,
      { field: "submitShortcut", previousValue: prev, expectedValue: next },
    );
  }

  function handleArchiveAdvanceChange(next: boolean): void {
    const prev = preferences.archiveAutoAdvance;
    if (prev === next) return;
    preferences.setArchiveAutoAdvance(next);
    onNotifySingleChange(
      "Сохранено",
      `Автопереход после архивации или откладывания: ${next ? "включён" : "выключен"}`,
      { field: "archiveAutoAdvance", previousValue: prev, expectedValue: next },
    );
  }

  function handleInboxScopeChange(next: InboxAdvanceScopePreference): void {
    const prev = preferences.inboxAdvanceScope;
    if (prev === next) return;
    preferences.setInboxAdvanceScope(next);
    onNotifySingleChange(
      "Сохранено",
      `Переход по инбоксу: ${formatLocalPreferenceValue("inboxAdvanceScope", next)}`,
      { field: "inboxAdvanceScope", previousValue: prev, expectedValue: next },
    );
  }

  function handleImagePresetChange(next: ImageOptimizePresetPreference): void {
    const prev = preferences.imageOptimizePreset;
    if (prev === next) return;
    preferences.setImageOptimizePreset(next);
    onNotifySingleChange(
      "Сохранено",
      `Сжатие изображений: ${formatLocalPreferenceValue("imageOptimizePreset", next)}`,
      { field: "imageOptimizePreset", previousValue: prev, expectedValue: next },
    );
  }

  function openDeliveryResetPreview(): void {
    const changes = preferences.getModifiedFieldsForSection("delivery");
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "delivery",
      target: "delivery",
      title: "Сбросить «Ввод и вложения»?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-delivery">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
        Ввод и вложения
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
        Сохраняются только в этом браузере и не влияют на другие устройства.
      </p>
    </div>
    {#if deliveryModified.length > 0 && !showingDeliveryReset}
      <Button
        variant="ghost"
        size="sm"
        data-testid="settings-reset-section-btn"
        onclick={openDeliveryResetPreview}
      >
        <Icon name="rotate-ccw" size={13} />
        <span>Сбросить раздел</span>
      </Button>
    {/if}
  </div>

  {#if showingDeliveryReset && pendingReset}
    <SettingsResetPreview
      preview={pendingReset}
      onConfirm={onConfirmReset}
      onCancel={onCancelReset}
    />
  {/if}

  <SettingsSection title="Когда агент уже отвечает">
    <SettingsRow
      title="Отправка во время работы"
      description={busyShortcutHint}
      fieldId="busySubmitMode"
      highlighted={highlightedField === "busySubmitMode"}
      modified={modifiedBusy}
      resetLabel="Сбросить отправку по умолчанию"
      resetTestId="pref-busy-reset"
      onReset={() => handleBusyChange(DEFAULT_BUSY_SUBMIT_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={busyOptions}
          value={preferences.busySubmitMode}
          ariaLabel="Отправка во время работы"
          testId="pref-busy-submit-mode"
          {isPhone}
          onChange={handleBusyChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <SettingsSection title="Отправка и инбокс">
    <SettingsRow
      title="Клавиша отправки"
      description={preferences.submitShortcut === "mod_enter"
        ? "На компьютере ⌘/Ctrl+Enter отправляет сообщение, Enter добавляет перенос строки, Shift+⌘/Ctrl+Enter отправляет и переходит дальше."
        : "На компьютере Enter отправляет сообщение, Shift+Enter добавляет перенос строки, ⌘/Ctrl+Enter отправляет и переходит дальше."}
      fieldId="submitShortcut"
      highlighted={highlightedField === "submitShortcut"}
      modified={modifiedShortcut}
      resetLabel="Сбросить клавишу отправки по умолчанию"
      resetTestId="pref-submit-shortcut-reset"
      onReset={() => handleShortcutChange(DEFAULT_SUBMIT_SHORTCUT_PREFERENCE)}
      stacked={true}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={shortcutOptions}
          value={preferences.submitShortcut}
          ariaLabel="Клавиша отправки"
          testId="pref-submit-shortcut"
          layout="equal"
          maxColumns={2}
          {isPhone}
          onChange={handleShortcutChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Автопереход после архивации или откладывания"
      description="Когда вы архивируете или откладываете текущую задачу, открывать следующую из инбокса."
      fieldId="archiveAutoAdvance"
      highlighted={highlightedField === "archiveAutoAdvance"}
      modified={modifiedArchiveAdvance}
      resetLabel="Сбросить автопереход по умолчанию"
      resetTestId="pref-archive-auto-advance-reset"
      onReset={() => handleArchiveAdvanceChange(DEFAULT_ARCHIVE_AUTO_ADVANCE_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <Switch
          checked={preferences.archiveAutoAdvance}
          ariaLabel="Автопереход после архивации или откладывания"
          testId="pref-archive-auto-advance"
          {isPhone}
          onChange={handleArchiveAdvanceChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Переход по инбоксу"
      description="Какие задачи открывать при автопереходе после отправки или архивации."
      fieldId="inboxAdvanceScope"
      highlighted={highlightedField === "inboxAdvanceScope"}
      modified={modifiedInboxScope}
      resetLabel="Сбросить область перехода по умолчанию"
      resetTestId="pref-inbox-advance-scope-reset"
      onReset={() => handleInboxScopeChange(DEFAULT_INBOX_ADVANCE_SCOPE_PREFERENCE)}
      stacked={true}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={inboxScopeOptions}
          value={preferences.inboxAdvanceScope}
          ariaLabel="Какие задачи открывать при переходе по инбоксу"
          testId="pref-inbox-advance-scope"
          layout="equal"
          maxColumns={2}
          {isPhone}
          onChange={handleInboxScopeChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <SettingsSection title="Вложения">
    <SettingsRow
      title="Оптимизация изображений"
      description="Сбалансированный (до 2048 px, JPEG 88%), компактный (до 1280 px, JPEG 78%) или отправка исходного файла без сжатия."
      fieldId="imageOptimizePreset"
      highlighted={highlightedField === "imageOptimizePreset"}
      modified={modifiedImagePreset}
      resetLabel="Сбросить оптимизацию изображений по умолчанию"
      resetTestId="pref-image-optimize-reset"
      onReset={() => handleImagePresetChange(DEFAULT_IMAGE_OPTIMIZE_PRESET_PREFERENCE)}
      stacked={true}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={imagePresetOptions}
          value={preferences.imageOptimizePreset}
          ariaLabel="Пресет оптимизации изображений"
          testId="pref-image-optimize-preset"
          layout="equal"
          maxColumns={3}
          {isPhone}
          onChange={handleImagePresetChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>
</div>
