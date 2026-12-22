<script lang="ts">
  import { tick } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import type {
    UserInputDraftValue,
    UserInputQuestion,
  } from "../../lib/dialogs.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    dialog: Dialog;
    question: UserInputQuestion;
    draft: UserInputDraftValue;
    submitLabel: string;
    skipKind?: "cancel" | "next_step" | null;
    canWrite: boolean;
    isPhone: boolean;
    touchBtnClass: string;
    onUpdateDraft: (patch: Partial<UserInputDraftValue>) => void;
    onChooseSingleOption: (optionLabel: string, event: MouseEvent) => void;
    onSubmitCustomOther: (event?: MouseEvent) => void;
    onAdvanceOrSubmit: (event?: MouseEvent) => void;
    onSkip?: (event: MouseEvent) => void;
  }

  let {
    dialog,
    question,
    draft,
    submitLabel,
    skipKind = null,
    canWrite,
    isPhone,
    touchBtnClass,
    onUpdateDraft,
    onChooseSingleOption,
    onSubmitCustomOther,
    onAdvanceOrSubmit,
    onSkip,
  }: Props = $props();

  let isComposing = $state(false);

  let editor = $state<HTMLTextAreaElement>();
  const hasOptions = $derived(question.options.length > 0);
  const quick = $derived(hasOptions && !question.multiSelect);
  const showInput = $derived(!hasOptions || question.isOther);
  const fieldId = $derived(`q-${hasOptions ? "other" : "field"}-${dialog.requestId}-${question.id}`);

  function setText(otherText: string): void {
    onUpdateDraft(quick ? { otherText, useOther: otherText.length > 0 } : { otherText });
  }

  async function editOption(label: string): Promise<void> {
    if (!canWrite || draft.otherText) return;
    setText(label);
    await tick();
    editor?.focus();
    editor?.setSelectionRange(label.length, label.length);
  }

  function submit(event?: MouseEvent): void {
    if (quick) onSubmitCustomOther(event);
    else onAdvanceOrSubmit(event);
  }

  const secondaryPillClass = $derived(
    `rounded-full border border-border-default bg-bg-elevated px-3.5 py-1.5 text-[0.8125rem] font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer ${touchBtnClass}`,
  );
  const primaryPillClass = $derived(
    `rounded-full bg-primary-bg px-4 py-1.5 text-[0.8125rem] font-medium text-primary-fg transition-colors hover:bg-primary-bg-hover focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:bg-bg-elevated disabled:text-text-muted disabled:opacity-70 cursor-pointer ${touchBtnClass}`,
  );

  const selectedValues = $derived(draft.selectedValues ?? []);

  function handleTextareaKeydown(
    event: KeyboardEvent,
    onSubmit: () => void,
  ): void {
    if (event.key !== "Enter") return;
    if (event.isComposing || isComposing || event.keyCode === 229) return;
    if (event.repeat) {
      event.preventDefault();
      return;
    }
    if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) {
      return;
    }
    event.preventDefault();
    onSubmit();
  }

  function handleOptionKeydown(event: KeyboardEvent): void {
    if ((event.key === "Enter" || event.key === " ") && event.repeat) {
      event.preventDefault();
    }
  }

  function otherFieldAriaLabel(q: UserInputQuestion): string {
    const header = q.header?.trim();
    if (header && header !== q.question) {
      return `Свой ответ — ${header}: ${q.question}`;
    }
    return `Свой ответ: ${q.question}`;
  }

  function toggleMultiOption(optionLabel: string, checked: boolean): void {
    const current = draft.selectedValues ?? [];
    const next = checked
      ? (current.includes(optionLabel) ? current : [...current, optionLabel])
      : current.filter((label) => label !== optionLabel);
    const ordered = question.options
      .map((opt) => opt.label)
      .filter((label) => next.includes(label));
    onUpdateDraft({ selectedValues: ordered });
  }
</script>

<div class="[overflow-wrap:anywhere]">
  {#if quick}
    <div class="space-y-1" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const selected = !draft.useOther && draft.selected === opt.label}
        <div class="flex items-stretch gap-1">
          <button
            type="button"
            data-question-option={opt.label}
            aria-pressed={selected}
            aria-keyshortcuts={idx < 9 ? String(idx + 1) : undefined}
            disabled={!canWrite}
            onkeydown={handleOptionKeydown}
            onclick={(e) => onChooseSingleOption(opt.label, e)}
            class="flex min-w-0 flex-1 items-start gap-2.5 rounded-lg px-2.5 py-2 text-left transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {selected
              ? 'bg-status-warning-soft text-text-primary'
              : 'bg-transparent hover:bg-bg-hover hover:text-text-primary'} {isPhone
              ? 'min-h-[44px]'
              : ''}"
          >
            <span
              aria-hidden="true"
              data-question-keycap={idx + 1}
              class="mt-[1px] inline-flex h-[1.375rem] w-[1.375rem] shrink-0 items-center justify-center rounded-md border text-xs font-medium tabular-nums {selected
                ? 'border-status-warning-border bg-status-warning-soft text-status-warning-text'
                : 'border-border-default bg-bg-elevated text-text-muted'}"
            >
              {idx + 1}
            </span>
            <span class="min-w-0 flex-1">
              <span class="block text-sm font-medium leading-[1.375rem] text-text-primary">
                {opt.label}
              </span>
              {#if opt.description}
                <span class="mt-0.5 block text-[0.8125rem] leading-snug text-text-muted">
                  {opt.description}
                </span>
              {/if}
            </span>
          </button>
          {#if question.isOther}
            <button
              type="button"
              data-testid="question-edit-option"
              aria-label={`Подставить для правки: ${opt.label}`}
              class:invisible={!!draft.otherText}
              disabled={!canWrite || !!draft.otherText}
              onclick={() => editOption(opt.label)}
              class="inline-flex min-h-10 w-10 shrink-0 cursor-pointer items-center justify-center rounded-lg text-text-muted hover:bg-bg-active hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring disabled:opacity-50 {isPhone
                ? 'min-h-[44px] min-w-[44px]'
                : '[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]'}"
            >
              <Icon name="pencil" size={15} />
            </button>
          {/if}
        </div>
      {/each}
    </div>
  {:else if hasOptions}
    <div class="space-y-1" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const checked = selectedValues.includes(opt.label)}
        {@const descId = opt.description
          ? `q-opt-desc-${dialog.requestId}-${question.id}-${idx}`
          : undefined}
        <label
          data-question-option={opt.label}
          class="flex w-full items-start gap-2.5 rounded-lg px-2.5 py-2 text-left transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-focus-ring {checked
            ? 'bg-status-warning-soft'
            : 'bg-transparent hover:bg-bg-hover'} {isPhone
            ? 'min-h-[44px]'
            : ''} {!canWrite ? 'cursor-not-allowed opacity-50' : 'cursor-pointer'}"
        >
          <input
            type="checkbox"
            value={opt.label}
            {checked}
            disabled={!canWrite}
            aria-describedby={descId}
            aria-keyshortcuts={idx < 9 ? String(idx + 1) : undefined}
            onkeydown={handleOptionKeydown}
            onchange={(e) => toggleMultiOption(opt.label, e.currentTarget.checked)}
            class="mt-1 h-3.5 w-3.5 shrink-0 accent-[var(--color-focus-ring)] cursor-pointer disabled:cursor-not-allowed"
          />
          <span class="min-w-0 flex-1">
            <span class="block text-sm font-medium leading-[1.375rem] text-text-primary">
              {opt.label}
            </span>
            {#if opt.description}
              <span
                id={descId}
                class="mt-0.5 block text-[0.8125rem] leading-snug text-text-muted"
              >
                {opt.description}
              </span>
            {/if}
          </span>
        </label>
      {/each}
    </div>
  {/if}

  {#if showInput || !quick || skipKind}
    <div
      class="mt-2 flex flex-wrap items-end gap-2 border-t border-status-warning-border px-1 pt-2"
    >
      {#if showInput}
        <label for={fieldId} class="sr-only">{hasOptions ? "Свой ответ" : question.question}</label>
        <textarea
          bind:this={editor}
          autocomplete="off"
          id={fieldId}
          rows="1"
          aria-label={hasOptions ? otherFieldAriaLabel(question) : undefined}
          placeholder={hasOptions ? "Или напишите свой ответ…" : "Ваш ответ…"}
          value={draft.otherText ?? (hasOptions ? "" : draft.selected ?? "")}
          disabled={!canWrite}
          oncompositionstart={() => { isComposing = true; }}
          oncompositionend={() => { isComposing = false; }}
          oninput={(e) => setText(e.currentTarget.value)}
          onkeydown={(e) => handleTextareaKeydown(e, submit)}
          class="min-h-9 max-h-[28dvh] min-w-0 flex-1 basis-36 resize-none overflow-y-auto rounded-lg border-0 bg-transparent px-1.5 py-1.5 text-base leading-6 text-text-primary [field-sizing:content] placeholder:text-text-muted focus:outline-none disabled:opacity-50 {isPhone
            ? 'min-h-[44px] py-2.5'
            : ''}"
        ></textarea>
      {/if}
      <div class="ml-auto flex shrink-0 items-center gap-2">
        {#if skipKind}
          <button
            type="button"
            data-testid={skipKind === "cancel" ? "question-cancel-btn" : "question-skip-step-btn"}
            disabled={skipKind === "cancel" && !canWrite}
            onclick={(e) => onSkip?.(e)}
            class={secondaryPillClass}
          >
            Пропустить
          </button>
        {/if}
        {#if showInput || !quick}
          <button
            type="button"
            data-testid="question-submit-btn"
            disabled={!canWrite || (quick && !draft.otherText?.trim())}
            onclick={submit}
            class="inline-flex items-center justify-center gap-2 {primaryPillClass}"
          >
            <span class={isPhone && showInput ? "sr-only" : ""}>{submitLabel}</span>
            <Icon name={submitLabel === "Далее" ? "chevron-right" : "corner-down-left"} size={15} />
          </button>
        {/if}
      </div>
    </div>
  {/if}
</div>
