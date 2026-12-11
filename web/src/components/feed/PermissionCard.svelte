<script lang="ts">
  import { onDestroy } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import {
    formatOptionMeta,
    type PermissionActionOption,
    type PermissionDialogSpec,
  } from "../../lib/permissionDialogs.js";
  import { isUsableFocusTarget } from "../../lib/focus.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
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
      showRawProposal = false;
    }
    const nextProposalKey = `${nextDialogKey}:${spec.fingerprint ?? ""}`;
    if (nextProposalKey !== trackedProposalKey) {
      trackedProposalKey = nextProposalKey;
      rejectionText = "";
    }
  });

  const quickOptions = $derived(spec.options.filter((o) => !o.requiresConfirmation));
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
  const scopeNoteText = $derived.by<string | null>(() => {
    if (
      spec.mode !== "verified_confirm" ||
      spec.hasDiscrepancy ||
      !quickOptions.some((o) => o.kind === "allow_once")
    ) {
      return null;
    }
    if (confirmOptions.length === 0) {
      return spec.command
        ? "Решение действует только для этой команды."
        : "Решение действует только для этого действия.";
    }
    return spec.command
      ? "«Разрешить один раз» действует только для этой команды; расширенные варианты требуют отдельного подтверждения."
      : "«Разрешить один раз» действует только для этого действия; расширенные варианты требуют отдельного подтверждения.";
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
    if (scopeNoteText && spec.title.trim() === scopeNoteText) {
      if (spec.description) return spec.description;
      return spec.command ? "Разрешить выполнение команды?" : "Разрешить действие?";
    }
    return spec.title;
  });
  const displayReasonBelow = $derived.by<string | null>(() => {
    const candidate = swapSummaryToHeading
      ? spec.title
      : scopeNoteText && spec.title.trim() === scopeNoteText
        ? null
        : spec.description;
    if (!candidate) return null;
    const trimmed = candidate.trim();
    if (!trimmed || trimmed === displayTitle.trim()) return null;
    if (scopeNoteText && trimmed === scopeNoteText) return null;
    return candidate;
  });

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

{#snippet optionBtn(opt: PermissionActionOption, describedBy?: string)}
  <Button
    variant={opt.tone}
    size="md"
    data-testid={`permission-option-${opt.kind}`}
    data-permission-option={opt.key}
    aria-describedby={describedBy}
    class="!rounded-[8px] !border-[#40463d] !bg-[#21251f] !px-[10px] !py-[7px] !text-[13px] !font-normal !text-[#e1e5dd] hover:!bg-[#343c31] hover:!text-[#e1e5dd] {opt.exactAnswerJson === undefined
      ? touchBtnClass
      : `${touchBtnClass} h-auto! min-h-8 max-w-full py-1.5 text-left whitespace-pre-wrap [overflow-wrap:anywhere]`}"
    disabled={!canWrite}
    onclick={(e) => triggerOption(opt, e)}
  >
    {opt.label}
  </Button>
{/snippet}

<section
  bind:this={cardEl}
  tabindex="-1"
  aria-label="Запрос разрешения"
  data-testid="permission-dock"
  data-dialog-id={dialog.requestId}
  data-permission-mode={spec.mode}
  class="permission-card mb-[7px] rounded-[12px] border border-[#79603c] bg-transparent p-[14px] text-[14px] leading-[1.6] text-[#d8dbd4] transition-colors focus-within:border-[#9e7c4d] focus:outline-none"
>
  <div class="flex flex-wrap items-start justify-between gap-2">
    <h2 class="min-w-0 flex-1 text-[14px] font-normal leading-[1.6] text-[#d8dbd4] whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
      {displayTitle}
    </h2>

    <div class="flex shrink-0 flex-wrap items-center gap-1">
      {#if remainingCount > 0}
        <button
          type="button"
          data-testid="permission-remaining-btn"
          onclick={actions.onCollapseToGate}
          class="inline-flex shrink-0 items-center gap-1 rounded-[7px] border border-[#594b2f] bg-[#1d1c18] px-2 py-0.5 text-xs font-medium tabular-nums text-[#e4bf82] hover:bg-[#2c2a22] cursor-pointer {touchBtnClass}"
        >
          Ещё {remainingCount}
        </button>
      {/if}
    </div>
  </div>

  <div class="mt-1.5 space-y-1.5">
    {#if spec.command}
      <pre
        data-testid="permission-command"
        class="m-0 max-h-40 overflow-y-auto bg-transparent p-0 font-sans text-[14px] leading-[1.6] text-[#d8dbd4] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
      >{spec.command}</pre>
    {/if}

    {#if spec.cwd}
      <p
        data-testid="permission-cwd"
        class="text-[14px] leading-[1.6] text-[#d8dbd4] break-words [overflow-wrap:anywhere]"
      >
        Каталог · <span class="whitespace-pre-wrap">{spec.cwd}</span>
      </p>
    {/if}

    {#if displayReasonBelow}
      <p
        data-testid="permission-description"
        class="text-[14px] leading-[1.6] text-[#d8dbd4] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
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
        class={confirmOptions.length === 0
          ? "text-[14px] leading-[1.6] text-[#d8dbd4]"
          : "text-xs leading-snug text-text-secondary"}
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
          class="w-full rounded-[8px] border border-[#716752] bg-[#181817] p-[7px] font-mono text-xs text-[#ecebe6] focus:border-[#e3bd7b] focus:outline-none"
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
        <div class="flex flex-wrap items-center gap-2 pt-1.5">
          {#each quickOptions as opt (opt.key)}
            {@const quickMeta = formatOptionMeta(opt.meta)}
            {@const quickDetailId = quickMeta ? `${optionIdPrefix}-${opt.key}-meta` : undefined}
            {@render optionBtn(opt, quickDetailId)}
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
                  class="w-full rounded-[8px] border border-[#716752] bg-[#181817] p-[7px] font-mono text-xs text-[#ecebe6] focus:border-[#e3bd7b] focus:outline-none"
                ></textarea>
              </div>
            {:else}
              <div
                data-testid="permission-extended-option"
                data-permission-option-kind={opt.kind}
                class="flex flex-wrap items-center gap-x-2 gap-y-1"
              >
                {@render optionBtn(opt, describedBy)}
                {#if inlineDetail}
                  <span
                    id={inlineDetailId}
                    data-testid="permission-option-meta"
                    class="min-w-0 font-mono text-xs text-text-secondary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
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
      <details
        data-testid="permission-technical-details"
        open={isJsonMode || showRawProposal}
        class="pt-1 text-xs text-[#999992]"
      >
        <summary class="inline-flex cursor-pointer select-none items-center gap-1.5 text-[12px] text-[#999992] hover:text-[#ecebe6]">
          Технические детали
        </summary>
        <div class="mt-1.5 space-y-1.5">
          <div class="flex flex-wrap items-center gap-2">
            {#if spec.canUseRawJson && spec.mode !== "raw_fallback"}
              <button
                type="button"
                data-testid="permission-mode-toggle-btn"
                aria-pressed={isJsonMode}
                onclick={actions.onToggleJsonMode}
                class="rounded-[7px] border border-[rgba(240,236,224,0.12)] px-2 py-0.5 font-mono text-xs text-[#bdbeb8] transition-colors hover:bg-[#222320] hover:text-[#ecebe6] cursor-pointer"
              >
                {isJsonMode ? "Форма" : "JSON"}
              </button>
            {:else if !spec.canUseRawJson}
              <button
                type="button"
                data-testid="permission-raw-view-btn"
                aria-expanded={showRawProposal}
                onclick={() => (showRawProposal = !showRawProposal)}
                class="rounded-[7px] border border-[rgba(240,236,224,0.12)] px-2 py-0.5 font-mono text-xs text-[#bdbeb8] transition-colors hover:bg-[#222320] hover:text-[#ecebe6] cursor-pointer"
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
              class="max-h-40 overflow-y-auto rounded-[8px] border border-[rgba(240,236,224,0.07)] bg-[#141413] p-[9px] font-mono text-xs leading-relaxed text-[#ecebe6] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
            >{formatJsonSafe(spec.actionDetails)}</pre>
          {/if}

          {#if spec.permissionsPayload}
            <pre
              data-testid="permission-requested-json"
              class="max-h-36 overflow-y-auto rounded-[8px] border border-[rgba(240,236,224,0.07)] bg-[#141413] p-[9px] font-mono text-xs leading-relaxed text-[#ecebe6] whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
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
      </details>
    {/if}
  </div>
</section>

<style>
  .permission-card :global(:focus-visible) {
    outline: 2px solid #eabd78;
    outline-offset: 1px;
  }

  @container zavod-permission-pane (max-height: 480px) {
    .permission-card {
      padding: 10px 12px;
    }
  }
</style>
