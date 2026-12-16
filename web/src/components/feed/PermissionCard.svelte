<script lang="ts">
  import { onDestroy, type Snippet } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import {
    formatOptionMeta,
    type PermissionActionOption,
    type PermissionDialogSpec,
  } from "../../lib/permissionDialogs.js";
  import { isUsableFocusTarget } from "../../lib/focus.js";
  import { parseCleanPath } from "../../lib/toolPresentation.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import PermissionConfirmStep, {
    type PendingPermissionConfirmation,
  } from "./PermissionConfirmStep.svelte";

  export interface ActivePermissionCardModel {
    readonly dialog: Dialog;
    readonly spec: PermissionDialogSpec;
    readonly dialogKey: string;
    readonly remainingCount: number;
    readonly pendingConfirmation: PendingPermissionConfirmation | null;
    readonly isJsonMode: boolean;
    readonly rawText: string;
    readonly inlineError: string | null;
  }

  export interface PermissionCardActions {
    readonly onCollapseToGate: () => void;
    readonly onToggleJsonMode: () => void;
    readonly onRawInput: (value: string) => void;
    readonly onReviewRawJson: (event: MouseEvent) => void;
    readonly onOptionClick: (option: PermissionActionOption, event: MouseEvent) => void;
    readonly onConfirmSubmit: (event: MouseEvent) => void;
    readonly onConfirmCancel: () => void;
  }

  interface Props {
    active: ActivePermissionCardModel;
    actions: PermissionCardActions;
    onCreateRule?: (event: MouseEvent) => void;
    sharedEditor?: Snippet;
    canWrite: boolean;
    writeDisabledReason: string | null;
    touchBtnClass: string;
    confirmStepEl?: HTMLElement | null;
    cardEl?: HTMLElement | null;
    onCloseFocus: () => void;
  }

  let {
    active,
    actions,
    onCreateRule,
    sharedEditor,
    canWrite,
    writeDisabledReason,
    touchBtnClass,
    confirmStepEl = $bindable<HTMLElement | null>(null),
    cardEl = $bindable<HTMLElement | null>(null),
    onCloseFocus,
  }: Props = $props();

  onDestroy(() => {
    if (typeof document === "undefined") return;
    const active = document.activeElement;
    if (cardEl?.contains(active) || !isUsableFocusTarget(active)) onCloseFocus();
  });

  let detailsOpen = $state(false);
  let showRawProposal = $state(false);
  let rejectionText = $state("");
  let trackedDialogKey: string | null = null;
  let trackedProposalKey: string | null = null;

  const dialog = $derived(active.dialog);
  const spec = $derived(active.spec);
  const remainingCount = $derived(active.remainingCount);
  const pendingConfirmation = $derived(active.pendingConfirmation);
  const isJsonMode = $derived(active.isJsonMode);
  const rawText = $derived(active.rawText);
  const inlineError = $derived(active.inlineError);

  $effect(() => {
    const nextDialogKey = active.dialogKey;
    if (nextDialogKey !== trackedDialogKey) {
      trackedDialogKey = nextDialogKey;
      detailsOpen = false;
      showRawProposal = false;
    }
    const nextProposalKey = `${nextDialogKey}:${spec.fingerprint ?? ""}`;
    if (nextProposalKey !== trackedProposalKey) {
      trackedProposalKey = nextProposalKey;
      rejectionText = "";
    }
  });

  const QUICK_OPTION_ORDER: Readonly<Record<string, number>> = {
    cancel: 0,
    deny_always: 1,
    deny_once: 2,
    allow_always: 3,
    allow_once: 4,
  };
  const quickOptions = $derived(
    spec.options
      .filter((o) => !o.requiresConfirmation)
      .sort(
        (a, b) =>
          (QUICK_OPTION_ORDER[a.kind] ?? 3) - (QUICK_OPTION_ORDER[b.kind] ?? 3),
      ),
  );
  const confirmOptions = $derived(spec.options.filter((o) => o.requiresConfirmation));
  const hasOptionMeta = $derived(spec.options.some((o) => formatOptionMeta(o.meta) !== null));
  const optionIdPrefix = $derived(
    `perm-opt-${dialog.requestId.replace(/[^a-zA-Z0-9_-]/g, "-")}`,
  );
  const hasActionDetails = $derived(
    Boolean(
      spec.description ||
        spec.command ||
        spec.cwd ||
        spec.permissionsPayload ||
        spec.actionDetails !== null,
    ),
  );
  const BOILERPLATE_SCOPE_NOTES = new Set([
    "Решение действует только для этой команды.",
    "Решение действует только для этого действия.",
  ]);
  const scopeNoteText = $derived.by<string | null>(() => {
    if (
      spec.mode !== "verified_confirm" ||
      spec.hasDiscrepancy ||
      !quickOptions.some((o) => o.kind === "allow_once")
    ) {
      return null;
    }
    if (confirmOptions.length === 0) {
      return null;
    }
    return spec.command
      ? "«Разрешить» действует только для этой команды; расширенные варианты требуют отдельного подтверждения."
      : "«Разрешить» действует только для этого действия; расширенные варианты требуют отдельного подтверждения.";
  });
  const ACTION_KIND_LABELS: Readonly<Record<string, string>> = {
    read: "Чтение файла",
    edit: "Редактирование файла",
    write: "Запись файла",
    delete: "Удаление файла",
    execute: "Выполнение команды",
    search: "Поиск",
    fetch: "Сетевой запрос",
    mcp: "Вызов инструмента MCP",
    other: "Разрешение",
  };

  const actionKindLabel = $derived(
    spec.actionKind ? (ACTION_KIND_LABELS[spec.actionKind] ?? "Разрешение") : "Разрешение",
  );
  const targetDisplay = $derived.by(() => {
    if (!spec.target || spec.command) return null;
    // Keep long MCP/other targets fully visible in the wrapping heading when
    // no separate summary is present.
    if ((spec.actionKind === "mcp" || spec.actionKind === "other") && spec.target === spec.title) {
      return null;
    }
    if (
      spec.actionKind === "read" ||
      spec.actionKind === "edit" ||
      spec.actionKind === "write" ||
      spec.actionKind === "delete"
    ) {
      return { full: spec.target, wrap: false, parts: parseCleanPath(spec.target).parts };
    }
    return {
      full: spec.target,
      wrap: spec.actionKind === "other",
      parts: [{ text: spec.target, tone: "bright" as const }],
    };
  });
  const showDisplayTitle = $derived.by(() => {
    if (!targetDisplay) return true;
    const trimmed = displayTitle.trim();
    if (!trimmed) return false;
    // Avoid repeating raw "File ../../path/to/foo.ts" when clean structured target is shown.
    if (/^File\s+/i.test(trimmed)) return false;
    if (trimmed === targetDisplay.full) return false;
    return true;
  });

  const metaSummary = $derived(spec.permissionMeta?.summary?.trim() || null);
  const swapSummaryToHeading = $derived(
    Boolean(
      metaSummary &&
        spec.description &&
        spec.description.trim() === metaSummary,
    ),
  );
  const displayTitle = $derived.by(() => {
    if (swapSummaryToHeading) return spec.description!;
    if (
      BOILERPLATE_SCOPE_NOTES.has(spec.title.trim()) ||
      (scopeNoteText && spec.title.trim() === scopeNoteText)
    ) {
      if (spec.description) return spec.description;
      return spec.command ? "Разрешить выполнение команды?" : "Разрешить действие?";
    }
    return spec.title;
  });
  const displayReasonBelow = $derived.by<string | null>(() => {
    const candidate = swapSummaryToHeading
      ? spec.title
      : BOILERPLATE_SCOPE_NOTES.has(spec.title.trim()) ||
          (scopeNoteText && spec.title.trim() === scopeNoteText)
        ? null
        : spec.description;
    if (!candidate) return null;
    const trimmed = candidate.trim();
    if (!trimmed || trimmed === displayTitle.trim()) return null;
    if (BOILERPLATE_SCOPE_NOTES.has(trimmed)) return null;
    if (scopeNoteText && trimmed === scopeNoteText) return null;
    return candidate;
  });

  function optionTooltip(opt: PermissionActionOption): string | undefined {
    const nativeName = opt.meta?.name?.trim();
    if (!nativeName || nativeName === opt.label) return undefined;
    return nativeName;
  }

  function triggerOption(opt: PermissionActionOption, event: MouseEvent): void {
    const resolved = opt.editableRejection
      ? {
          ...opt,
          answer: Object.freeze({
            decision: Object.freeze({
              denied: Object.freeze({ rejection: rejectionText }),
            }),
          }),
        }
      : opt;
    actions.onOptionClick(resolved, event);
  }
</script>

{#snippet structuredArgs(
  entries: Readonly<Record<string, unknown>>,
  testId: string,
  emptyLabel?: string,
)}
  {#key spec.fingerprint}
    <div
      data-testid={testId}
      class="max-h-48 space-y-1 overflow-y-auto rounded-lg bg-[#121210] px-3 py-2 font-mono text-[0.8125rem] [overflow-wrap:anywhere]"
    >
      {#each Object.entries(entries) as [key, value] (key)}
        {@const text = formatJsonSafe(value)}
        {#if text.length > 240 || text.split("\n", 5).length > 4}
          <details>
            <summary class="cursor-pointer whitespace-pre-wrap text-[#c6c4ba]">{key} · {text.length} символов JSON</summary>
            <pre class="m-0 whitespace-pre-wrap">{text}</pre>
          </details>
        {:else}
          <div class="whitespace-pre-wrap"><span class="text-[#9e9e97]">{key}</span> {text}</div>
        {/if}
      {:else}
        {#if emptyLabel}
          <span class="text-[#9e9e97]">{emptyLabel}</span>
        {/if}
      {/each}
    </div>
  {/key}
{/snippet}

{#snippet optionBtn(opt: PermissionActionOption, describedBy?: string)}
  {@const isPrimaryPill = opt.tone === "primary" && !opt.requiresConfirmation}
  {@const tipText = optionTooltip(opt)}
  {#snippet buttonEl()}
    <Button
      variant={opt.tone}
      size="md"
      data-testid={`permission-option-${opt.kind}`}
      data-permission-option={opt.key}
      aria-describedby={describedBy}
      class="{isPrimaryPill
        ? '!rounded-full !border-transparent !bg-[#e6e5da] !px-4 !py-1.5 !text-[0.8125rem] !font-medium !text-[#171715] hover:!bg-white'
        : '!rounded-full !border-[#3a3b36] !bg-[#21221f] !px-3.5 !py-1.5 !text-[0.8125rem] !font-medium !text-[#ecebe6] hover:!bg-[#2b2c28] hover:!text-white'} {opt.exactAnswerJson === undefined
        ? touchBtnClass
        : `${touchBtnClass} h-auto! min-h-8 max-w-full py-1.5 text-left whitespace-pre-wrap [overflow-wrap:anywhere]`}"
      disabled={!canWrite}
      onclick={(e) => triggerOption(opt, e)}
    >
      {onCreateRule && opt.kind === "allow_once" ? "Разрешить один раз" : opt.label}
    </Button>
  {/snippet}
  {#if tipText}
    <Tooltip text={tipText} placement="top">
      {@render buttonEl()}
    </Tooltip>
  {:else}
    {@render buttonEl()}
  {/if}
{/snippet}

<section
  bind:this={cardEl}
  tabindex="-1"
  aria-label="Запрос разрешения"
  data-testid="permission-dock"
  data-dialog-id={dialog.requestId}
  data-permission-mode={spec.mode}
  class="permission-card mb-[0.4375rem] rounded-[1.125rem] border border-[#e4bf82]/28 bg-[#181816] px-4 py-3.5 text-[0.875rem] leading-[1.55] text-[#ecebe6] shadow-[0_8px_28px_rgba(0,0,0,0.34)] transition-colors focus-within:border-[#e4bf82]/45 focus:outline-none"
>
  {#if sharedEditor}
    {@render sharedEditor()}
  {:else}
  <div class="flex flex-wrap items-center justify-between gap-2 pb-2 text-[0.8125rem] text-[#9e9e97]">
    <div class="flex min-w-0 items-center gap-2">
      <Icon name="shield" size={15} class="shrink-0 text-[#e4bf82]/80" />
      <span data-testid="permission-action-kind" class="font-medium text-[#b8b7b0]">{actionKindLabel}</span>
    </div>

    <div class="flex shrink-0 flex-wrap items-center gap-1.5">
      {#if remainingCount > 0}
        <button
          type="button"
          data-testid="permission-remaining-btn"
          onclick={actions.onCollapseToGate}
          class="inline-flex shrink-0 items-center gap-1 rounded-full border border-[#e4bf82]/30 bg-[#23211b] px-2.5 py-0.5 text-[0.75rem] font-medium tabular-nums text-[#e4bf82] hover:bg-[#2c2920] cursor-pointer {touchBtnClass}"
        >
          Ещё {remainingCount}
        </button>
      {/if}
      {#if !spec.secretBlocked}
        <button
          type="button"
          data-testid="permission-details-toggle-btn"
          aria-expanded={detailsOpen || isJsonMode || showRawProposal}
          onclick={() => (detailsOpen = !detailsOpen)}
          class="inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-[0.75rem] font-normal text-[#9e9e97] transition-colors hover:bg-[#242521] hover:text-[#ecebe6] cursor-pointer {touchBtnClass}"
        >
          Детали
        </button>
      {/if}
    </div>
  </div>

  <div class="space-y-2">
    {#if showDisplayTitle}
      <h2 class="min-w-0 text-[0.9375rem] font-semibold leading-snug text-[#f2f1ec] whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
        {displayTitle}
      </h2>
    {/if}

    {#if targetDisplay}
      {#if targetDisplay.wrap}
        <div
          data-testid="permission-target"
          class="min-w-0 rounded-[0.5rem] bg-[#121210] px-2.5 py-1.5 font-mono text-[0.8125rem] leading-snug font-medium text-[#f2f1ec] whitespace-pre-wrap [overflow-wrap:anywhere]"
        >
          {targetDisplay.full}
        </div>
      {:else}
        <Tooltip text={targetDisplay.full} placement="top" class="block min-w-0">
          <div
            data-testid="permission-target"
            class="flex min-w-0 items-baseline truncate rounded-[0.5rem] bg-[#121210] px-2.5 py-1.5 font-mono text-[0.8125rem] leading-snug"
          >
            {#each targetDisplay.parts as part, idx (idx)}
              <span class={part.tone === "dim" ? "shrink truncate text-[#8b8b85]" : "min-w-0 truncate font-medium text-[#f2f1ec]"}>
                {part.text}
              </span>
            {/each}
          </div>
        </Tooltip>
      {/if}
    {/if}

    {#if spec.mcpArguments}
      {@render structuredArgs(spec.mcpArguments, "permission-mcp-arguments", "Без аргументов")}
    {/if}

    {#if spec.workflowScript}
      <pre
        data-testid="permission-workflow-script"
        class="m-0 max-h-40 overflow-y-auto rounded-[0.625rem] bg-[#121210] px-3 py-2 font-mono text-[0.8125rem] leading-relaxed text-[#ecebe6] whitespace-pre-wrap [overflow-wrap:anywhere]"
      >{spec.workflowScript}</pre>
    {/if}

    {#if spec.workflowArgs}
      {@render structuredArgs(spec.workflowArgs, "permission-workflow-args")}
    {/if}

    {#if spec.command}
      <pre
        data-testid="permission-command"
        class="m-0 max-h-40 overflow-y-auto rounded-[0.625rem] bg-[#121210] px-3 py-2 font-mono text-[0.8125rem] leading-relaxed text-[#ecebe6] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
      >{spec.command}</pre>
    {/if}

    {#if spec.cwd}
      <p
        data-testid="permission-cwd"
        class="text-[0.8125rem] leading-snug text-[#9e9e97] break-words [overflow-wrap:anywhere]"
      >
        Каталог · <span class="whitespace-pre-wrap text-[#c6c4ba]">{spec.cwd}</span>
      </p>
    {/if}

    {#if displayReasonBelow}
      <p
        data-testid="permission-description"
        class="text-[0.84375rem] leading-snug text-[#c6c4ba] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
      >
        {displayReasonBelow}
      </p>
    {/if}

    {#if !spec.secretBlocked && !hasActionDetails}
      <p data-testid="permission-unknown-details" class="text-xs text-[#c6c4ba]">
        Сведения о действии не указаны.
      </p>
    {/if}

    {#if spec.discrepancyNote}
      <p
        data-testid="permission-discrepancy-note"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft px-2.5 py-1.5 text-xs text-text-primary break-words [overflow-wrap:anywhere]"
      >
        {spec.discrepancyNote}
      </p>
    {/if}

    {#if spec.actionNote}
      <p
        data-testid="permission-action-note"
        class="rounded-lg border border-status-warning/35 bg-status-warning-soft px-2.5 py-1.5 text-xs text-text-primary break-words [overflow-wrap:anywhere]"
      >
        {spec.actionNote}
      </p>
    {/if}

    {#if scopeNoteText}
      <p
        data-testid="permission-scope-note"
        class="text-xs leading-snug text-text-secondary"
      >
        {scopeNoteText}
      </p>
    {/if}

    {#if spec.secretBlocked}
      <div
        role="alert"
        data-secret-blocked="true"
        class="flex items-start gap-2 rounded-xl border border-status-danger/40 bg-status-danger-soft p-2.5 text-xs text-status-danger"
      >
        <Icon name="lock-keyhole" size={14} class="mt-0.5 shrink-0" />
        <p class="min-w-0 text-text-primary break-words [overflow-wrap:anywhere]">
          Запрос содержит скрытые поля, показ и отправка в открытом виде отключены
        </p>
      </div>
    {:else if pendingConfirmation}
      <PermissionConfirmStep
        bind:rootEl={confirmStepEl}
        pending={pendingConfirmation}
        {canWrite}
        {touchBtnClass}
        onConfirm={actions.onConfirmSubmit}
        onCancel={actions.onConfirmCancel}
      />
    {:else if isJsonMode}
      <div class="space-y-2 pt-1">
        <p class="text-xs text-text-secondary">
          Ручной JSON требует отдельного подтверждения перед отправкой
        </p>
        <textarea
          autocomplete="off"
          rows="3"
          aria-label="JSON-ответ на разрешение"
          data-testid="permission-raw-json-input"
          value={rawText}
          oninput={(e) => actions.onRawInput(e.currentTarget.value)}
          disabled={!canWrite}
          class="w-full rounded-[0.5rem] border border-[#716752] bg-[#181817] p-[0.4375rem] font-mono text-xs text-[#ecebe6] focus:border-[#e3bd7b] focus:outline-none"
        ></textarea>
        <Button
          variant="secondary"
          size="md"
          data-testid="permission-json-review-btn"
          class={touchBtnClass}
          disabled={!canWrite}
          onclick={actions.onReviewRawJson}
        >
          Проверить и подтвердить JSON
        </Button>
      </div>
    {:else}
      {#if spec.emptyDecisionList}
        <p data-testid="permission-empty-list" class="text-xs text-text-secondary">
          Список допустимых вариантов пуст, дополнительные варианты не подставляются
        </p>
      {/if}

      {#if quickOptions.length > 0}
        <div class="flex flex-wrap items-center justify-end gap-2 pt-1.5">
          {#if onCreateRule}
            <Button
              variant="ghost"
              size="md"
              class="mr-auto !rounded-full !text-[0.8125rem] {touchBtnClass}"
              data-testid="permission-create-rule"
              disabled={!canWrite}
              onclick={onCreateRule}
            >
              <Icon name="shield-check" size={15} />
              Создать правило…
            </Button>
          {/if}
          {#each quickOptions as opt (opt.key)}
            {@const quickMeta = formatOptionMeta(opt.meta)}
            {@const quickDetailId = quickMeta ? `${optionIdPrefix}-${opt.key}-meta` : undefined}
            {#if !onCreateRule || opt.kind !== "cancel"}
              {@render optionBtn(opt, quickDetailId)}
            {/if}
          {/each}
        </div>
      {/if}

      {#if confirmOptions.length > 0}
        <div class="flex flex-wrap items-center gap-2 pt-1">
          {#each confirmOptions as opt (opt.key)}
            {@const hasMeta = formatOptionMeta(opt.meta) !== null}
            {@const prefixText = opt.meta?.prefix ? JSON.stringify(opt.meta.prefix) : null}
            {@const unknownHint =
              opt.kind === "unknown" && !opt.editableRejection
                ? "неизвестная область · просмотр условий и подтверждение"
                : null}
            {@const inlineDetail =
              opt.kind === "allow_rule" || opt.kind === "unknown"
                ? [prefixText, unknownHint].filter(Boolean).join(" · ")
                : ""}
            {@const inlineDetailId = inlineDetail ? `${optionIdPrefix}-${opt.key}-hint` : undefined}
            {@const metaId = hasMeta ? `${optionIdPrefix}-${opt.key}-meta` : undefined}
            {@const describedBy = [inlineDetailId, metaId].filter(Boolean).join(" ") || undefined}
            {#if opt.editableRejection}
              {@const rejectionInputId = `${optionIdPrefix}-${opt.key}-rejection`}
              <div
                data-testid="permission-extended-option"
                data-permission-option-kind={opt.kind}
                class="w-full space-y-1.5 pt-0.5"
              >
                <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                  {@render optionBtn(opt, describedBy)}
                  <label
                    for={rejectionInputId}
                    class="text-xs text-text-secondary"
                  >
                    Причина отказа (необязательно)
                  </label>
                </div>
                <textarea
                  autocomplete="off"
                  id={rejectionInputId}
                  rows="2"
                  aria-label="Причина отказа"
                  placeholder="Причина отказа (необязательно)"
                  data-testid="permission-rejection-input"
                  bind:value={rejectionText}
                  disabled={!canWrite}
                  class="w-full rounded-[0.5rem] border border-[#716752] bg-[#181817] p-[0.4375rem] font-mono text-xs text-[#ecebe6] focus:border-[#e3bd7b] focus:outline-none"
                ></textarea>
              </div>
            {:else}
              <div
                data-testid="permission-extended-option"
                data-permission-option-kind={opt.kind}
                class="flex min-w-0 max-w-full flex-wrap items-center gap-x-2 gap-y-1"
              >
                {@render optionBtn(opt, describedBy)}
                {#if inlineDetail}
                  <span
                    id={inlineDetailId}
                    data-testid="permission-option-meta"
                    class="min-w-0 max-w-full font-mono text-xs text-text-secondary whitespace-pre-wrap [overflow-wrap:anywhere]"
                  >{inlineDetail}</span>
                {/if}
              </div>
            {/if}
          {/each}
        </div>
      {/if}

      {#if spec.unavailableOptions.length > 0}
        <ul class="space-y-1 pt-1" aria-label="Недоступные варианты">
          {#each spec.unavailableOptions as item, idx (item.optionId ?? `${item.name ?? ""}-${item.nativeKind ?? ""}-${idx}`)}
            {@const label = formatOptionMeta(item)}
            <li
              data-testid="permission-unavailable-option"
              class="rounded-lg border border-border-subtle bg-bg-surface/60 px-2.5 py-1.5 text-xs text-text-secondary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
            >
              {#if label}<span class="font-mono text-text-primary">{label}</span> —&nbsp;{/if}{item.reason}
            </li>
          {/each}
        </ul>
      {/if}
    {/if}

    {#if inlineError}
      <div
        role="alert"
        data-testid="permission-inline-error"
        class="flex items-start gap-2 rounded-lg border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-xs text-status-danger"
      >
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">
          {inlineError}
        </span>
      </div>
    {/if}

    {#if !canWrite && writeDisabledReason}
      <p
        role="status"
        data-testid="permission-write-disabled"
        class="text-xs text-text-secondary"
      >
        {writeDisabledReason}
      </p>
    {/if}

    {#if !spec.secretBlocked}
      <div
        data-testid="permission-technical-details"
        hidden={!detailsOpen && !isJsonMode && !showRawProposal}
        class="space-y-1.5 border-t border-[#2b2c28] pt-2.5 text-xs text-[#999992]"
      >
        <div class="flex flex-wrap items-center gap-2">
          {#if onCreateRule}
            {#each quickOptions.filter((opt) => opt.kind === "cancel") as opt (opt.key)}
              {@render optionBtn(opt)}
            {/each}
          {/if}
          {#if spec.canUseRawJson && spec.mode !== "raw_fallback"}
            <button
              type="button"
              data-testid="permission-mode-toggle-btn"
              aria-pressed={isJsonMode}
              onclick={actions.onToggleJsonMode}
              class="rounded-[0.4375rem] border border-[rgba(240,236,224,0.12)] px-2 py-0.5 font-mono text-xs text-[#bdbeb8] transition-colors hover:bg-[#222320] hover:text-[#ecebe6] cursor-pointer"
            >
              {isJsonMode ? "Форма" : "JSON"}
            </button>
          {:else if !spec.canUseRawJson}
            <button
              type="button"
              data-testid="permission-raw-view-btn"
              aria-expanded={showRawProposal}
              onclick={() => (showRawProposal = !showRawProposal)}
              class="rounded-[0.4375rem] border border-[rgba(240,236,224,0.12)] px-2 py-0.5 font-mono text-xs text-[#bdbeb8] transition-colors hover:bg-[#222320] hover:text-[#ecebe6] cursor-pointer"
            >
              JSON
            </button>
          {/if}
        </div>

        {#if hasOptionMeta}
          <div class="space-y-1">
            {#each spec.options as opt (opt.key)}
              {@const metaText = formatOptionMeta(opt.meta)}
              {#if metaText}
                <div
                  id={`${optionIdPrefix}-${opt.key}-meta`}
                  data-testid="permission-option-meta"
                  class="font-mono text-xs text-[#aaa9a2] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
                >{opt.label} · {metaText}</div>
              {/if}
            {/each}
          </div>
        {/if}

        {#if spec.actionDetails}
          <pre
            data-testid="permission-details"
            class="max-h-40 overflow-y-auto rounded-[0.5rem] border border-[rgba(240,236,224,0.07)] bg-[#141413] p-[0.5625rem] font-mono text-xs leading-relaxed text-[#ecebe6] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
          >{formatJsonSafe(spec.actionDetails)}</pre>
        {/if}

        {#if spec.permissionsPayload}
          <pre
            data-testid="permission-requested-json"
            class="max-h-36 overflow-y-auto rounded-[0.5rem] border border-[rgba(240,236,224,0.07)] bg-[#141413] p-[0.5625rem] font-mono text-xs leading-relaxed text-[#ecebe6] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
          >{formatJsonSafe(spec.permissionsPayload)}</pre>
        {/if}

        {#if showRawProposal && !isJsonMode}
          <pre
            data-testid="permission-raw-proposal"
            class="max-h-44 overflow-y-auto rounded-lg border border-border-subtle bg-bg-code p-2.5 font-mono text-xs leading-relaxed text-text-primary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
          >{formatJsonSafe({
              payloadJson: dialog.payloadJson,
              schemaJson: dialog.schemaJson,
            })}</pre>
        {/if}
      </div>
    {/if}
  </div>
  {/if}
</section>

<style>
  .permission-card :global(:focus-visible) {
    outline: 2px solid #eabd78;
    outline-offset: 1px;
  }

  @container zavod-permission-pane (max-height: 480px) {
    .permission-card {
      padding: 0.625rem 0.75rem;
    }
  }
</style>
