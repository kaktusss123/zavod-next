<script lang="ts">
  import type { XRayMessage, XRayToolCall, XRayTurn } from "../../lib/xray.js";
  import {
    formatLocalPreferenceValue,
    type ActionGroupDefaultPreference,
    type FeedColumnWidthPreference,
    type ReadingFontPreference,
    type ReadingFontSizePreference,
  } from "../../stores/preferences.svelte.js";
  import TurnCard from "../feed/TurnCard.svelte";

  interface Props {
    readingFont: ReadingFontPreference;
    readingFontSize: ReadingFontSizePreference;
    feedColumnWidth: FeedColumnWidthPreference;
    actionGroupDefault: ActionGroupDefaultPreference;
  }

  let { readingFont, readingFontSize, feedColumnWidth, actionGroupDefault }: Props = $props();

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
        `readingFont: "${readingFont}",`,
        `readingFontSize: ${readingFontSize},`,
        `feedColumnWidth: "${feedColumnWidth}",`,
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
    readingFont === "mono"
      ? "var(--font-mono)"
      : readingFont === "sans"
        ? '"Avenir Next", "Inter", system-ui, -apple-system, sans-serif'
        : "var(--font-sans)",
  );
  const previewColWidthCss = $derived(
    feedColumnWidth === "narrow"
      ? "28rem"
      : feedColumnWidth === "wide"
        ? "40rem"
        : feedColumnWidth === "full"
          ? "100%"
          : "34rem",
  );
</script>

<section class="space-y-2.5">
  <div class="flex items-center justify-between gap-2">
    <h3 class="text-[0.8125rem] font-medium text-text-secondary">Предпросмотр ленты</h3>
    <span class="font-mono text-[0.6875rem] text-text-faint tabular-nums">
      {formatLocalPreferenceValue("readingFont", readingFont)} · {readingFontSize} px · {formatLocalPreferenceValue("feedColumnWidth", feedColumnWidth)}
    </span>
  </div>

  <div
    data-testid="pref-feed-preview"
    data-group-mode={actionGroupDefault}
    class="overflow-hidden rounded-lg border border-border-subtle bg-bg-canvas px-4 py-5"
    style:--zavod-reading-font={previewFontCss}
    style:--zavod-reading-font-size={`${readingFontSize}px`}
    style:--zavod-col-width={previewColWidthCss}
  >
    <div class="zavod-column-shell transition-[width] duration-150">
      {#key actionGroupDefault}
        <TurnCard
          turn={previewTurn}
          streams={[]}
          allEvents={[]}
          isFirstTurn={true}
          isActiveTurn={false}
          defaultActionGroupExpanded={actionGroupDefault === "expanded"}
          forceUnfold={true}
        />
      {/key}
    </div>
  </div>
</section>
