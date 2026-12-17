<script lang="ts">
  import type { XRayMessage, XRayToolCall, XRayTurn } from "../../lib/xray.js";
  import {
    DEFAULT_ACTION_GROUP_PREFERENCE,
    DEFAULT_FEED_COLUMN_WIDTH_PREFERENCE,
    DEFAULT_READING_FONT_PREFERENCE,
    DEFAULT_READING_FONT_SIZE_PREFERENCE,
    MAX_READING_FONT_SIZE,
    MIN_READING_FONT_SIZE,
    formatLocalPreferenceValue,
    parseReadingFontSize,
    type ActionGroupDefaultPreference,
    type FeedColumnWidthPreference,
    type PreferencesStore,
    type ReadingFontPreference,
    type ReadingFontSizePreference,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import TurnCard from "../feed/TurnCard.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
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

  const PREVIEW_TS = "2026-01-01T12:00:00Z";

  const previewUserMessage: XRayMessage = {
    id: "preview-user-1",
    seq: 1,
    role: "user",
    text: "Проверь, как сохраняются размер шрифта и ширина ленты в настройках узла.",
    createdAt: PREVIEW_TS,
    attachments: [],
    streaming: false,
  };

  const previewReadTool: XRayToolCall = {
    kind: "tool_call",
    id: "preview-tool-read",
    seq: 2,
    name: "read_file",
    category: "read",
    status: "completed",
    summary: "internal/domain/search_and_settings.go",
    rawArguments: JSON.stringify({ path: "internal/domain/search_and_settings.go" }),
    outputTruncated: false,
    createdAt: PREVIEW_TS,
    startedAt: PREVIEW_TS,
    canonical: {
      kind: "tool_call",
      toolCallId: "preview-tool-read",
      name: "read_file",
      category: "read",
      status: "completed",
      summary: "internal/domain/search_and_settings.go",
    },
  };

  const previewEditTool: XRayToolCall = {
    kind: "tool_call",
    id: "preview-tool-edit",
    seq: 3,
    name: "edit_file",
    category: "edit",
    status: "completed",
    summary: "web/src/stores/preferences.svelte.ts",
    rawArguments: JSON.stringify({ path: "web/src/stores/preferences.svelte.ts" }),
    outputTruncated: false,
    createdAt: PREVIEW_TS,
    startedAt: PREVIEW_TS,
    canonical: {
      kind: "tool_call",
      toolCallId: "preview-tool-edit",
      name: "edit_file",
      category: "edit",
      status: "completed",
      summary: "web/src/stores/preferences.svelte.ts",
    },
  };

  const previewTurn = $derived.by<XRayTurn>(() => {
    const assistantMsg: XRayMessage = {
      id: "preview-assistant-1",
      seq: 4,
      role: "assistant",
      text: [
        "Параметры чтения сохраняются в `NodeSettings` и сразу применяются к ленте диалога:",
        "",
        "```ts",
        `readingFont: "${preferences.readingFont}",`,
        `readingFontSize: ${preferences.readingFontSize},`,
        `feedColumnWidth: "${preferences.feedColumnWidth}",`,
        "```",
      ].join("\n"),
      createdAt: PREVIEW_TS,
      attachments: [],
      streaming: false,
    };
    const actions: XRayToolCall[] = [previewReadTool, previewEditTool];
    return {
      id: "preview-turn-1",
      turnId: "preview-turn-1",
      startedAt: PREVIEW_TS,
      status: "completed",
      segments: [
        { kind: "user_message", id: "preview-seg-user", message: previewUserMessage },
        {
          kind: "action_group",
          id: "preview-seg-actions",
          actions,
          toolCallCount: 2,
          thinkingCount: 0,
          categories: ["read", "edit"],
          actionSummary: "Выполнено 2 действия",
          hasRunningAction: false,
          hasFailedAction: false,
        },
        { kind: "assistant_message", id: "preview-seg-assistant", message: assistantMsg },
      ],
      userMessages: [previewUserMessage],
      actions,
      assistantMessages: [assistantMsg],
      toolCallCount: 2,
      thinkingCount: 0,
      categories: ["read", "edit"],
      actionSummary: "Выполнено 2 действия",
      hasRunningAction: false,
      hasFailedAction: false,
    };
  });

  const previewFontCss = $derived(
    preferences.readingFont === "mono"
      ? "var(--font-mono)"
      : preferences.readingFont === "sans"
        ? '"Avenir Next", "Inter", system-ui, -apple-system, sans-serif'
        : "var(--font-sans)",
  );

  const previewColWidthCss = $derived(
    preferences.feedColumnWidth === "narrow"
      ? "28rem"
      : preferences.feedColumnWidth === "wide"
        ? "40rem"
        : preferences.feedColumnWidth === "full"
          ? "100%"
          : "34rem",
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

  function stepFontSize(delta: number): void {
    const prev = preferences.readingFontSize;
    const clamped = Math.max(
      MIN_READING_FONT_SIZE,
      Math.min(MAX_READING_FONT_SIZE, prev + delta),
    );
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
    <SettingsResetPreview
      preview={pendingReset}
      onConfirm={onConfirmReset}
      onCancel={onCancelReset}
    />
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
            Применяется к сообщениям и Markdown-ответам в ленте ({MIN_READING_FONT_SIZE}–{MAX_READING_FONT_SIZE} px).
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
          <div
            role="group"
            aria-label="Размер шрифта ответов"
            data-testid="pref-reading-font-size"
            class="inline-flex items-center overflow-hidden rounded-[0.4375rem] border border-border-default bg-bg-field {isPhone
              ? 'min-h-[44px]'
              : 'h-[2.125rem]'}"
          >
            <button
              type="button"
              data-testid="pref-reading-font-size-dec"
              aria-label="Уменьшить размер шрифта"
              disabled={preferences.readingFontSize <= MIN_READING_FONT_SIZE}
              onclick={() => stepFontSize(-1)}
              class="inline-flex h-full items-center justify-center px-2.5 text-text-secondary transition-colors hover:bg-bg-surface hover:text-text-primary focus-visible:!-outline-offset-2 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {isPhone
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
              onclick={() => stepFontSize(1)}
              class="inline-flex h-full items-center justify-center px-2.5 text-text-secondary transition-colors hover:bg-bg-surface hover:text-text-primary focus-visible:!-outline-offset-2 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {isPhone
                ? 'min-w-[44px]'
                : 'w-8'}"
            >
              <Icon name="plus" size={13} />
            </button>
          </div>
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
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">Предпросмотр ленты</h3>
      <span class="font-mono text-[0.6875rem] text-text-faint tabular-nums">
        {formatLocalPreferenceValue("readingFont", preferences.readingFont)} · {preferences.readingFontSize} px · {formatLocalPreferenceValue("feedColumnWidth", preferences.feedColumnWidth)}
      </span>
    </div>

    <div
      data-testid="pref-feed-preview"
      data-group-mode={preferences.actionGroupDefault}
      class="overflow-hidden rounded-lg border border-border-subtle bg-bg-canvas px-4 py-5"
      style:--zavod-reading-font={previewFontCss}
      style:--zavod-reading-font-size={`${preferences.readingFontSize}px`}
      style:--zavod-col-width={previewColWidthCss}
    >
      <div class="zavod-column-shell transition-[width] duration-150">
        {#key preferences.actionGroupDefault}
          <TurnCard
            turn={previewTurn}
            streams={[]}
            allEvents={[]}
            isFirstTurn={true}
            isActiveTurn={false}
            defaultActionGroupExpanded={preferences.actionGroupDefault === "expanded"}
            forceUnfold={true}
          />
        {/key}
      </div>
    </div>
  </section>
</div>
