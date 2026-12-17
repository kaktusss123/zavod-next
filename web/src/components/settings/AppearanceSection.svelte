<script lang="ts">
  import {
    DEFAULT_ACTION_GROUP_PREFERENCE,
    DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
    DEFAULT_READING_FONT_PREFERENCE,
    DEFAULT_READING_FONT_SIZE_PREFERENCE,
    READING_FONT_SIZE_OPTIONS,
    formatLocalPreferenceValue,
    parseReadingFontSize,
    type ActionGroupDefaultPreference,
    type FeedColumnWidthPreference,
    type PreferencesStore,
    type ReadingFontPreference,
    type ReadingFontSizePreference,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import type { PendingResetPreview } from "./types.js";

  interface Props {
    preferences: PreferencesStore;
    isPhone?: boolean;
    pendingReset: PendingResetPreview | null;
    onRequestReset: (preview: PendingResetPreview) => void;
    onConfirmReset: () => void;
    onCancelReset: () => void;
    onNotifySingleChange: (title: string, detail: string, spec: SinglePreferenceUndoSpec) => void;
  }

  let {
    preferences,
    isPhone = false,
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

  const fontSizeOptions: readonly SelectMenuOption<string>[] =
    READING_FONT_SIZE_OPTIONS.map((sz) => ({
      value: String(sz),
      label: `${sz} px`,
      meta: sz === DEFAULT_READING_FONT_SIZE_PREFERENCE ? "по умолчанию" : undefined,
    }));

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

  let previewManualExpanded = $state<boolean | null>(null);
  const previewExpanded = $derived(
    previewManualExpanded ?? preferences.actionGroupDefault === "expanded",
  );

  $effect(() => {
    void preferences.actionGroupDefault;
    previewManualExpanded = null;
  });

  const previewFontCss = $derived(
    preferences.readingFont === "mono"
      ? "var(--font-mono)"
      : preferences.readingFont === "sans"
        ? '"Avenir Next", "Inter", system-ui, -apple-system, sans-serif'
        : "var(--font-sans)",
  );

  const previewMaxWidthCss = $derived(
    preferences.feedColumnWidth === "narrow"
      ? "30rem"
      : preferences.feedColumnWidth === "wide"
        ? "44rem"
        : preferences.feedColumnWidth === "full"
          ? "100%"
          : "36rem",
  );

  const typographyModified = $derived(
    preferences.readingFont !== DEFAULT_READING_FONT_PREFERENCE ||
      preferences.readingFontSize !== DEFAULT_READING_FONT_SIZE_PREFERENCE ||
      preferences.feedColumnWidth !== DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
  );
  const feedModified = $derived(
    preferences.actionGroupDefault !== DEFAULT_ACTION_GROUP_PREFERENCE,
  );
  const showingReset = $derived(
    pendingReset?.target === "reading" || pendingReset?.target === "feed",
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

  function handleFontSizeChange(raw: string): void {
    const next: ReadingFontSizePreference = parseReadingFontSize(raw);
    const prev = preferences.readingFontSize;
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
      `Группы действий: ${formatLocalPreferenceValue("actionGroupDefault", next)}`,
      { field: "actionGroupDefault", previousValue: prev, expectedValue: next },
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
    ]);
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "display",
      target: "feed",
      title: "Сбросить отображение групп действий?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-display">
  <div>
    <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
      Оформление
    </h2>
    <p class="mt-1 text-[0.8125rem] text-text-muted">
      Шрифт, размер текста, ширина колонки и раскрытие шагов в ленте диалога.
    </p>
  </div>

  {#if showingReset && pendingReset}
    <div
      data-testid="settings-reset-preview"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/50 p-3.5 text-xs"
    >
      <div class="font-medium text-text-primary">{pendingReset.title}</div>
      <ul class="mt-2 space-y-1 text-text-secondary">
        {#each pendingReset.changes as change (change.field)}
          <li>
            {change.label}:
            <span class="text-text-muted">
              {formatLocalPreferenceValue(change.field, change.previousValue)}
            </span>
            →
            <span class="font-medium text-text-primary">
              {formatLocalPreferenceValue(change.field, change.nextValue)}
            </span>
          </li>
        {/each}
      </ul>
      <div class="mt-3 flex flex-wrap gap-2">
        <Button
          variant="warning"
          size="sm"
          data-testid="settings-reset-confirm-btn"
          onclick={onConfirmReset}
        >
          Сбросить по умолчанию
        </Button>
        <Button
          variant="secondary"
          size="sm"
          data-testid="settings-reset-cancel-btn"
          onclick={onCancelReset}
        >
          Отмена
        </Button>
      </div>
    </div>
  {/if}

  <section class="space-y-2.5">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">
        Типографика и ширина
      </h3>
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
    </div>

    <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface">
      <div class="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">
            Шрифт и размер текста
          </div>
          <p class="mt-0.5 text-xs text-text-muted">
            Применяется к сообщениям и Markdown-ответам в ленте.
          </p>
        </div>
        <div class="flex flex-wrap items-center gap-2">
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
          <SelectMenu
            options={fontSizeOptions}
            value={String(preferences.readingFontSize)}
            ariaLabel="Размер шрифта ответов"
            testId="pref-reading-font-size"
            align="end"
            triggerClass="min-w-[5.25rem] font-mono tabular-nums"
            menuClass="min-w-[10rem]"
            {isPhone}
            onChange={handleFontSizeChange}
          />
        </div>
      </div>

      <div class="flex flex-col gap-3 px-4 py-3.5">
        <div class="flex flex-wrap items-baseline justify-between gap-2">
          <div>
            <div class="text-[0.8125rem] font-medium text-text-primary">
              Ширина колонки ленты
            </div>
            <p class="mt-0.5 text-xs text-text-muted">
              Максимальная ширина центральной ленты на широком экране.
            </p>
          </div>
        </div>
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
      </div>
    </div>
  </section>

  <section class="space-y-2.5">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">Лента</h3>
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
    </div>

    <div class="rounded-lg border border-border-subtle bg-bg-surface">
      <div class="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">
            Группы действий по умолчанию
          </div>
          <p class="mt-0.5 text-xs text-text-muted">
            Показывать шаги чтения файлов и запуска команд свёрнутыми или развёрнутыми.
          </p>
        </div>
        <div class="shrink-0">
          <SegmentedControl
            options={actionGroupOptions}
            value={preferences.actionGroupDefault}
            ariaLabel="Группы действий по умолчанию"
            testId="pref-action-group-default"
            {isPhone}
            onChange={handleActionGroupChange}
          />
        </div>
      </div>
    </div>
  </section>

  <section class="space-y-2.5">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">Предпросмотр</h3>
      <span class="font-mono text-[0.6875rem] text-text-faint tabular-nums">
        {formatLocalPreferenceValue("readingFont", preferences.readingFont)} · {preferences.readingFontSize} px · {formatLocalPreferenceValue("feedColumnWidth", preferences.feedColumnWidth)}
      </span>
    </div>

    <div
      data-testid="pref-feed-preview"
      data-group-mode={preferences.actionGroupDefault}
      class="rounded-lg border border-border-subtle bg-bg-code p-4"
    >
      <div
        class="mx-auto space-y-3 transition-[max-width] duration-150"
        style:max-width={previewMaxWidthCss}
      >
        <div class="rounded-md border border-border-subtle bg-bg-panel/80">
          <button
            type="button"
            aria-expanded={previewExpanded}
            onclick={() => (previewManualExpanded = !previewExpanded)}
            class="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs text-text-secondary transition-colors hover:bg-bg-hover cursor-pointer"
          >
            <span class="flex min-w-0 items-center gap-2">
              <Icon
                name={previewExpanded ? "chevron-down" : "chevron-right"}
                size={13}
                class="shrink-0 text-text-muted"
              />
              <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-text-faint"></span>
              <span class="truncate font-medium text-text-primary">
                Выполнено 2 шага
              </span>
            </span>
            <span class="shrink-0 font-mono text-[0.6875rem] text-text-muted">
              0.4 с
            </span>
          </button>
          {#if previewExpanded}
            <div class="space-y-1 border-t border-border-subtle px-3 py-2 font-mono text-[0.75rem] text-text-muted">
              <div class="truncate">Read internal/domain/search_and_settings.go</div>
              <div class="truncate">Edit web/src/stores/preferences.svelte.ts</div>
            </div>
          {/if}
        </div>

        <div
          class="space-y-2 leading-[1.6] text-text-primary"
          style:font-family={previewFontCss}
          style:font-size={`${preferences.readingFontSize}px`}
        >
          <p>
            Имя и иконка узла сохраняются в <code class="rounded bg-bg-surface px-1 py-0.5 font-mono text-[0.875em] text-text-secondary">NodeSettings</code> и синхронизируются между подключёнными браузерами.
          </p>
        </div>

        <div class="overflow-x-auto rounded-md border border-border-subtle bg-bg-panel px-3 py-2 font-mono text-[0.75rem] leading-relaxed">
          <div class="text-diff-del-text">- readingFont: "system"</div>
          <div class="text-diff-add-text">+ readingFont: "{preferences.readingFont}", readingFontSize: {preferences.readingFontSize}</div>
        </div>
      </div>
    </div>
  </section>
</div>
