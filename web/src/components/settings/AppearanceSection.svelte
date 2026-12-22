<script lang="ts">
  import {
    DEFAULT_ACTION_GROUP_PREFERENCE,
    DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
    DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE,
    DEFAULT_READING_FONT_PREFERENCE,
    DEFAULT_READING_FONT_SIZE_PREFERENCE,
    DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE,
    DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE,
    DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE,
    DEFAULT_VISUALIZATION_MODE_PREFERENCE,
    MAX_READING_FONT_SIZE,
    MIN_READING_FONT_SIZE,
    formatLocalPreferenceValue,
    parseReadingFontSize,
    type ActionGroupDefaultPreference,
    type FeedColumnWidthPreference,
    type MessageTimeFormatPreference,
    type PreferencesStore,
    type ReadingFontPreference,
    type ReadingFontSizePreference,
    type SinglePreferenceUndoSpec,
    type VisualizationModePreference,
  } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import Switch from "../ui/Switch.svelte";
  import AppearanceFeedPreview from "./AppearanceFeedPreview.svelte";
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

  const fontOptions: readonly SelectMenuOption<ReadingFontPreference>[] = [
    {
      value: "system",
      label: "Системный",
      description: "Системный шрифт устройства",
      fontFamily: "var(--font-sans)",
    },
    {
      value: "sans",
      label: "Avenir Next",
      description: "Спокойный геометрический гротеск",
      fontFamily: '"Avenir Next", "Inter", system-ui, -apple-system, sans-serif',
    },
    {
      value: "mono",
      label: "Моноширинный",
      description: "IBM Plex Mono для текста и кода",
      fontFamily: "var(--font-mono)",
    },
  ];

  const widthOptions: readonly SegmentedOption<FeedColumnWidthPreference>[] = [
    { value: "narrow", label: "Узкая", meta: "640", testId: "pref-width-narrow" },
    { value: "normal", label: "Обычная", meta: "740", testId: "pref-width-normal" },
    { value: "wide", label: "Широкая", meta: "928", testId: "pref-width-wide" },
    { value: "full", label: "Полная", meta: "100%", testId: "pref-width-full" },
  ];

  const actionGroupOptions: readonly SegmentedOption<ActionGroupDefaultPreference>[] = [
    { value: "collapsed", label: "Свёрнуты", testId: "pref-actions-collapsed" },
    { value: "expanded", label: "Развёрнуты", testId: "pref-actions-expanded" },
  ];

  const visualizationOptions: readonly SegmentedOption<VisualizationModePreference>[] = [
    { value: "auto", label: "Авто", testId: "pref-viz-auto" },
    { value: "collapsed", label: "Свёрнуты", testId: "pref-viz-collapsed" },
    { value: "expanded", label: "Развёрнуты", testId: "pref-viz-expanded" },
  ];

  const messageTimeOptions: readonly SegmentedOption<MessageTimeFormatPreference>[] = [
    { value: "relative", label: "Относительное", testId: "pref-time-relative" },
    { value: "exact", label: "Точное", testId: "pref-time-exact" },
    { value: "hidden", label: "Скрыто", testId: "pref-time-hidden" },
  ];

  const fontModified = $derived(preferences.readingFont !== DEFAULT_READING_FONT_PREFERENCE);
  const sizeModified = $derived(preferences.readingFontSize !== DEFAULT_READING_FONT_SIZE_PREFERENCE);
  const widthModified = $derived(
    preferences.feedColumnWidth !== DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
  );
  const typographyModified = $derived(fontModified || sizeModified || widthModified);

  const actionGroupModified = $derived(
    preferences.actionGroupDefault !== DEFAULT_ACTION_GROUP_PREFERENCE,
  );
  const vizModified = $derived(
    preferences.visualizationMode !== DEFAULT_VISUALIZATION_MODE_PREFERENCE,
  );
  const timeModified = $derived(
    preferences.messageTimeFormat !== DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE,
  );
  const feedModified = $derived(actionGroupModified || vizModified || timeModified);

  const quotaRingsModified = $derived(
    preferences.showQuotaRings !== DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE,
  );
  const cardPreviewModified = $derived(
    preferences.showCardPreview !== DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE,
  );
  const cardAgeModified = $derived(
    preferences.showCardStatusAge !== DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE,
  );
  const sidebarModified = $derived(
    quotaRingsModified || cardPreviewModified || cardAgeModified,
  );

  const showingReset = $derived(
    pendingReset?.target === "reading" ||
      pendingReset?.target === "feed" ||
      pendingReset?.target === "sidebar",
  );

  function handleFontChange(next: ReadingFontPreference): void {
    const prev = preferences.readingFont;
    if (prev === next) return;
    preferences.setReadingFont(next);
    onNotifySingleChange(
      "Сохранено",
      `Шрифт ответов: ${formatLocalPreferenceValue("readingFont", next)}`,
      { field: "readingFont", previousValue: prev, expectedValue: next },
    );
  }

  function handleFontSizeChange(target: number): void {
    const prev = preferences.readingFontSize;
    const clamped = Math.max(MIN_READING_FONT_SIZE, Math.min(MAX_READING_FONT_SIZE, target));
    const next: ReadingFontSizePreference = parseReadingFontSize(clamped);
    if (prev === next) return;
    preferences.setReadingFontSize(next);
    onNotifySingleChange("Сохранено", `Размер шрифта: ${next} px`, {
      field: "readingFontSize",
      previousValue: prev,
      expectedValue: next,
    });
  }

  function handleWidthChange(next: FeedColumnWidthPreference): void {
    const prev = preferences.feedColumnWidth;
    if (prev === next) return;
    preferences.setFeedColumnWidth(next);
    onNotifySingleChange(
      "Сохранено",
      `Ширина ленты: ${formatLocalPreferenceValue("feedColumnWidth", next)}`,
      { field: "feedColumnWidth", previousValue: prev, expectedValue: next },
    );
  }

  function handleActionGroupChange(next: ActionGroupDefaultPreference): void {
    const prev = preferences.actionGroupDefault;
    if (prev === next) return;
    preferences.setActionGroupDefault(next);
    onNotifySingleChange(
      "Сохранено",
      `Шаги агента: ${formatLocalPreferenceValue("actionGroupDefault", next)}`,
      { field: "actionGroupDefault", previousValue: prev, expectedValue: next },
    );
  }

  function handleVisualizationModeChange(next: VisualizationModePreference): void {
    const prev = preferences.visualizationMode;
    if (prev === next) return;
    preferences.setVisualizationMode(next);
    onNotifySingleChange(
      "Сохранено",
      `Визуализации: ${formatLocalPreferenceValue("visualizationMode", next)}`,
      { field: "visualizationMode", previousValue: prev, expectedValue: next },
    );
  }

  function handleMessageTimeFormatChange(next: MessageTimeFormatPreference): void {
    const prev = preferences.messageTimeFormat;
    if (prev === next) return;
    preferences.setMessageTimeFormat(next);
    onNotifySingleChange(
      "Сохранено",
      `Время сообщений: ${formatLocalPreferenceValue("messageTimeFormat", next)}`,
      { field: "messageTimeFormat", previousValue: prev, expectedValue: next },
    );
  }

  function handleShowQuotaRingsChange(next: boolean): void {
    const prev = preferences.showQuotaRings;
    if (prev === next) return;
    preferences.setShowQuotaRings(next);
    onNotifySingleChange(
      "Сохранено",
      `Индикатор квот: ${next ? "показывать" : "скрыть"}`,
      { field: "showQuotaRings", previousValue: prev, expectedValue: next },
    );
  }

  function handleShowCardPreviewChange(next: boolean): void {
    const prev = preferences.showCardPreview;
    if (prev === next) return;
    preferences.setShowCardPreview(next);
    onNotifySingleChange(
      "Сохранено",
      `Превью на карточках: ${next ? "показывать" : "скрыть"}`,
      { field: "showCardPreview", previousValue: prev, expectedValue: next },
    );
  }

  function handleShowCardStatusAgeChange(next: boolean): void {
    const prev = preferences.showCardStatusAge;
    if (prev === next) return;
    preferences.setShowCardStatusAge(next);
    onNotifySingleChange(
      "Сохранено",
      `Время статуса на карточках: ${next ? "показывать" : "скрыть"}`,
      { field: "showCardStatusAge", previousValue: prev, expectedValue: next },
    );
  }

  function openTypographyReset(): void {
    const changes = preferences.getModifiedFieldsForSection("display", [
      "readingFont",
      "readingFontSize",
      "feedColumnWidth",
    ]);
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "display",
      target: "reading",
      title: "Сбросить шрифт и ширину ленты?",
      changes,
    });
  }

  function openFeedReset(): void {
    const changes = preferences.getModifiedFieldsForSection("display", [
      "actionGroupDefault",
      "visualizationMode",
      "messageTimeFormat",
    ]);
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "display",
      target: "feed",
      title: "Сбросить настройки ленты?",
      changes,
    });
  }

  function openSidebarReset(): void {
    const changes = preferences.getModifiedFieldsForSection("display", [
      "showQuotaRings",
      "showCardPreview",
      "showCardStatusAge",
    ]);
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "display",
      target: "sidebar",
      title: "Сбросить настройки списка задач?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-display">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
      Лента и чтение
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
      Сохраняются только в этом браузере и не влияют на другие устройства.
    </p>
  </div>

  {#if showingReset && pendingReset}
    <SettingsResetPreview
      preview={pendingReset}
      onConfirm={onConfirmReset}
      onCancel={onCancelReset}
    />
  {/if}

  <SettingsSection title="Типографика и ширина">
    {#snippet action()}
      {#if typographyModified && pendingReset?.target !== "reading"}
        <Button
          variant="ghost"
          size="xs"
          data-testid="settings-reset-reading-btn"
          onclick={openTypographyReset}
        >
          <Icon name="rotate-ccw" size={12} />
          <span>Сбросить</span>
        </Button>
      {/if}
    {/snippet}

    <SettingsRow
      title="Шрифт"
      description="Гарнитура сообщений и ответов агента в ленте."
      fieldId="readingFont"
      highlighted={highlightedField === "readingFont"}
      modified={fontModified}
      resetLabel="Сбросить шрифт по умолчанию"
      resetTestId="pref-reading-font-reset"
      onReset={() => handleFontChange(DEFAULT_READING_FONT_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SelectMenu
          options={fontOptions}
          value={preferences.readingFont}
          ariaLabel="Шрифт ответов"
          testId="pref-reading-font"
          align="end"
          triggerClass="min-w-[10.5rem]"
          {isPhone}
          onChange={handleFontChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Размер текста"
      description="Сообщения и Markdown-ответы в ленте ({MIN_READING_FONT_SIZE}–{MAX_READING_FONT_SIZE} px)."
      fieldId="readingFontSize"
      highlighted={highlightedField === "readingFontSize"}
      modified={sizeModified}
      resetLabel="Сбросить размер текста по умолчанию"
      resetTestId="pref-reading-font-size-reset"
      onReset={() => handleFontSizeChange(DEFAULT_READING_FONT_SIZE_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <div
          role="group"
          aria-label="Размер шрифта ответов"
          data-testid="pref-reading-font-size"
          class="inline-flex items-center overflow-hidden rounded-md border border-border-default bg-bg-field {isPhone
            ? 'min-h-[44px]'
            : 'h-[2.125rem]'}"
        >
          <button
            type="button"
            data-testid="pref-reading-font-size-dec"
            aria-label="Уменьшить размер шрифта"
            disabled={preferences.readingFontSize <= MIN_READING_FONT_SIZE}
            onclick={() => handleFontSizeChange(preferences.readingFontSize - 1)}
            class="inline-flex h-full items-center justify-center px-2.5 text-text-secondary transition-colors hover:bg-bg-surface hover:text-text-primary focus-visible:-outline-offset-2 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {isPhone
              ? 'min-w-[44px]'
              : 'w-8'}"
          >
            <Icon name="minus" size={13} />
          </button>
          <span
            data-testid="pref-reading-font-size-value"
            class="min-w-[3.5rem] border-x border-border-subtle px-2 text-center font-mono text-[0.8125rem] tabular-nums text-text-primary select-none"
          >
            {preferences.readingFontSize} px
          </span>
          <button
            type="button"
            data-testid="pref-reading-font-size-inc"
            aria-label="Увеличить размер шрифта"
            disabled={preferences.readingFontSize >= MAX_READING_FONT_SIZE}
            onclick={() => handleFontSizeChange(preferences.readingFontSize + 1)}
            class="inline-flex h-full items-center justify-center px-2.5 text-text-secondary transition-colors hover:bg-bg-surface hover:text-text-primary focus-visible:-outline-offset-2 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {isPhone
              ? 'min-w-[44px]'
              : 'w-8'}"
          >
            <Icon name="plus" size={13} />
          </button>
        </div>
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Ширина ленты"
      description="Максимальная ширина центральной колонки на широком экране."
      fieldId="feedColumnWidth"
      highlighted={highlightedField === "feedColumnWidth"}
      modified={widthModified}
      resetLabel="Сбросить ширину ленты по умолчанию"
      resetTestId="pref-feed-column-width-reset"
      onReset={() => handleWidthChange(DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE)}
      stacked={true}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={widthOptions}
          value={preferences.feedColumnWidth}
          ariaLabel="Ширина колонки ленты"
          testId="pref-feed-column-width"
          layout="equal"
          maxColumns={isPhone ? 2 : 4}
          {isPhone}
          onChange={handleWidthChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <SettingsSection title="Лента">
    {#snippet action()}
      {#if feedModified && pendingReset?.target !== "feed"}
        <Button
          variant="ghost"
          size="xs"
          data-testid="settings-reset-display-btn"
          onclick={openFeedReset}
        >
          <Icon name="rotate-ccw" size={12} />
          <span>Сбросить</span>
        </Button>
      {/if}
    {/snippet}

    <SettingsRow
      title="Шаги агента"
      description="Чтение файлов и команды в ленте по умолчанию."
      fieldId="actionGroupDefault"
      highlighted={highlightedField === "actionGroupDefault"}
      modified={actionGroupModified}
      resetLabel="Сбросить раскрытие шагов по умолчанию"
      resetTestId="pref-action-group-reset"
      onReset={() => handleActionGroupChange(DEFAULT_ACTION_GROUP_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={actionGroupOptions}
          value={preferences.actionGroupDefault}
          ariaLabel="Группы действий по умолчанию"
          testId="pref-action-group-default"
          {isPhone}
          onChange={handleActionGroupChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Визуализации"
      description="Открывать встроенные виджеты автоматически, по клику или сразу во всю высоту."
      fieldId="visualizationMode"
      highlighted={highlightedField === "visualizationMode"}
      modified={vizModified}
      resetLabel="Сбросить режим визуализаций по умолчанию"
      resetTestId="pref-visualization-mode-reset"
      onReset={() => handleVisualizationModeChange(DEFAULT_VISUALIZATION_MODE_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={visualizationOptions}
          value={preferences.visualizationMode}
          ariaLabel="Режим визуализаций в ленте"
          testId="pref-visualization-mode"
          {isPhone}
          onChange={handleVisualizationModeChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Время сообщений"
      description="Подписи времени под сообщениями в ленте."
      fieldId="messageTimeFormat"
      highlighted={highlightedField === "messageTimeFormat"}
      modified={timeModified}
      resetLabel="Сбросить формат времени сообщений по умолчанию"
      resetTestId="pref-message-time-format-reset"
      onReset={() => handleMessageTimeFormatChange(DEFAULT_MESSAGE_TIME_FORMAT_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={messageTimeOptions}
          value={preferences.messageTimeFormat}
          ariaLabel="Формат времени сообщений"
          testId="pref-message-time-format"
          {isPhone}
          onChange={handleMessageTimeFormatChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <SettingsSection title="Список задач">
    {#snippet action()}
      {#if sidebarModified && pendingReset?.target !== "sidebar"}
        <Button
          variant="ghost"
          size="xs"
          data-testid="settings-reset-sidebar-btn"
          onclick={openSidebarReset}
        >
          <Icon name="rotate-ccw" size={12} />
          <span>Сбросить</span>
        </Button>
      {/if}
    {/snippet}

    <SettingsRow
      title="Индикатор квот"
      description="Кольца лимитов подписок внизу боковой панели."
      fieldId="showQuotaRings"
      highlighted={highlightedField === "showQuotaRings"}
      modified={quotaRingsModified}
      resetLabel="Сбросить показ квот по умолчанию"
      resetTestId="pref-show-quota-rings-reset"
      onReset={() => handleShowQuotaRingsChange(DEFAULT_SHOW_QUOTA_RINGS_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <Switch
          checked={preferences.showQuotaRings}
          ariaLabel="Показывать индикатор квот"
          testId="pref-show-quota-rings"
          {isPhone}
          onChange={handleShowQuotaRingsChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Превью последнего ответа"
      description="Краткий текст последнего результата или ошибки на карточке задачи."
      fieldId="showCardPreview"
      highlighted={highlightedField === "showCardPreview"}
      modified={cardPreviewModified}
      resetLabel="Сбросить показ превью по умолчанию"
      resetTestId="pref-show-card-preview-reset"
      onReset={() => handleShowCardPreviewChange(DEFAULT_SHOW_CARD_PREVIEW_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <Switch
          checked={preferences.showCardPreview}
          ariaLabel="Показывать превью на карточках задач"
          testId="pref-show-card-preview"
          {isPhone}
          onChange={handleShowCardPreviewChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Время статуса"
      description="Длительность текущего состояния на карточке (например, 4 м или 2 ч)."
      fieldId="showCardStatusAge"
      highlighted={highlightedField === "showCardStatusAge"}
      modified={cardAgeModified}
      resetLabel="Сбросить показ времени статуса по умолчанию"
      resetTestId="pref-show-card-status-age-reset"
      onReset={() => handleShowCardStatusAgeChange(DEFAULT_SHOW_CARD_STATUS_AGE_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <Switch
          checked={preferences.showCardStatusAge}
          ariaLabel="Показывать время статуса на карточках задач"
          testId="pref-show-card-status-age"
          {isPhone}
          onChange={handleShowCardStatusAgeChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <AppearanceFeedPreview
    readingFont={preferences.readingFont}
    readingFontSize={preferences.readingFontSize}
    feedColumnWidth={preferences.feedColumnWidth}
    actionGroupDefault={preferences.actionGroupDefault}
  />
</div>
