<script lang="ts">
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

  const inlineTextareaClass = $derived(
    `min-w-0 flex-1 resize-none border-0 bg-transparent py-1 text-[0.875rem] leading-[1.375rem] text-[#ecebe6] placeholder:text-[#7e7f79] focus:outline-none disabled:opacity-50 ${
      isPhone ? "min-h-[44px] py-2.5" : "min-h-[1.875rem]"
    }`,
  );
  const secondaryPillClass = $derived(
    `rounded-full border border-[#3a3b36] bg-[#21221f] px-3.5 py-1.5 text-[0.8125rem] font-medium text-[#ecebe6] transition-colors hover:bg-[#2b2c28] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer ${touchBtnClass}`,
  );
  const primaryPillClass = $derived(
    `rounded-full bg-[#e6e5da] px-4 py-1.5 text-[0.8125rem] font-medium text-[#171715] transition-colors hover:bg-white focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:bg-[#52524d] disabled:text-[#1a1a18] disabled:opacity-70 cursor-pointer ${touchBtnClass}`,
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

{#if !question.multiSelect && question.options.length > 0}
  <div class="space-y-2.5">
    <div class="space-y-0.5">
      {#if question.header && question.header !== question.question}
        <p class="text-[0.75rem] font-medium text-[#e4bf82]/85">{question.header}</p>
      {/if}
      <p class="text-[0.9375rem] font-semibold leading-snug text-[#f2f1ec]">
        {question.question}
      </p>
    </div>

    <div class="space-y-1" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const selected = !draft.useOther && draft.selected === opt.label}
        <button
          type="button"
          data-question-option={opt.label}
          aria-pressed={selected}
          aria-keyshortcuts={idx < 9 ? String(idx + 1) : undefined}
          disabled={!canWrite}
          onkeydown={handleOptionKeydown}
          onclick={(e) => onChooseSingleOption(opt.label, e)}
          class="flex w-full items-start gap-2.5 rounded-[0.625rem] px-2.5 py-2 text-left transition-colors focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {selected
            ? 'bg-[#25241f] text-white'
            : 'bg-transparent hover:bg-[#242521] hover:text-white'} {isPhone
            ? 'min-h-[44px]'
            : ''}"
        >
          <span
            aria-hidden="true"
            data-question-keycap={idx + 1}
            class="mt-[1px] inline-flex h-[1.375rem] w-[1.375rem] shrink-0 items-center justify-center rounded-[0.375rem] border text-[0.75rem] font-medium tabular-nums {selected
              ? 'border-[#e4bf82]/45 bg-[#2a271f] text-[#e4bf82]'
              : 'border-[#3a3b36] bg-[#21221f] text-[#9e9e97]'}"
          >
            {idx + 1}
          </span>
          <span class="min-w-0 flex-1">
            <span class="block text-[0.875rem] font-medium leading-[1.375rem] text-[#ecebe6]">
              {opt.label}
            </span>
            {#if opt.description}
              <span class="mt-0.5 block text-[0.8125rem] leading-snug text-[#9e9e97]">
                {opt.description}
              </span>
            {/if}
          </span>
        </button>
      {/each}
    </div>

    {#if question.isOther || skipKind}
      <div class="flex flex-wrap items-center gap-2 pt-1">
        {#if question.isOther}
          <div class="flex min-w-0 flex-1 items-center gap-2.5 px-1.5">
            <Icon name="pencil" size={14} class="shrink-0 text-[#8a8a84]" />
            <label
              for={`q-other-${dialog.requestId}-${question.id}`}
              class="sr-only"
            >
              Свой ответ
            </label>
            <textarea
              autocomplete="off"
              id={`q-other-${dialog.requestId}-${question.id}`}
              rows="1"
              aria-label={otherFieldAriaLabel(question)}
              placeholder="Или напишите свой ответ"
              value={draft.otherText ?? ""}
              disabled={!canWrite}
              oncompositionstart={() => {
                isComposing = true;
              }}
              oncompositionend={() => {
                isComposing = false;
              }}
              oninput={(e) =>
                onUpdateDraft({
                  useOther: e.currentTarget.value.length > 0,
                  otherText: e.currentTarget.value,
                })}
              onkeydown={(e) => handleTextareaKeydown(e, () => onSubmitCustomOther())}
              class={inlineTextareaClass}
            ></textarea>
          </div>
        {/if}

        <div class="ml-auto flex shrink-0 items-center gap-2">
          {#if skipKind}
            <button
              type="button"
              data-testid={skipKind === "cancel"
                ? "question-cancel-btn"
                : "question-skip-step-btn"}
              disabled={skipKind === "cancel" && !canWrite}
              onclick={(e) => onSkip?.(e)}
              class={secondaryPillClass}
            >
              Пропустить
            </button>
          {/if}
          {#if question.isOther}
            <button
              type="button"
              data-testid="question-submit-btn"
              disabled={!canWrite || !(draft.otherText ?? "").trim()}
              onclick={(e) => onSubmitCustomOther(e)}
              class={primaryPillClass}
            >
              {submitLabel}
            </button>
          {/if}
        </div>
      </div>
    {/if}
  </div>
{:else if question.multiSelect && question.options.length > 0}
  <div class="space-y-2.5">
    <div class="space-y-0.5">
      {#if question.header && question.header !== question.question}
        <p class="text-[0.75rem] font-medium text-[#e4bf82]/85">{question.header}</p>
      {/if}
      <p class="text-[0.9375rem] font-semibold leading-snug text-[#f2f1ec]">
        {question.question}
      </p>
    </div>

    <div class="space-y-1" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const checked = selectedValues.includes(opt.label)}
        {@const descId = opt.description
          ? `q-opt-desc-${dialog.requestId}-${question.id}-${idx}`
          : undefined}
        <label
          data-question-option={opt.label}
          class="flex w-full items-start gap-2.5 rounded-[0.625rem] px-2.5 py-2 text-left transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-[#eabd78] {checked
            ? 'bg-[#25241f]'
            : 'bg-transparent hover:bg-[#242521]'} {isPhone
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
            <span class="block text-[0.875rem] font-medium leading-[1.375rem] text-[#ecebe6]">
              {opt.label}
            </span>
            {#if opt.description}
              <span
                id={descId}
                class="mt-0.5 block text-[0.8125rem] leading-snug text-[#9e9e97]"
              >
                {opt.description}
              </span>
            {/if}
          </span>
        </label>
      {/each}
    </div>

    <div class="flex flex-wrap items-center gap-2 pt-1">
      {#if question.isOther}
        <div class="flex min-w-0 flex-1 items-center gap-2.5 px-1.5">
          <Icon name="pencil" size={14} class="shrink-0 text-[#8a8a84]" />
          <label
            for={`q-other-${dialog.requestId}-${question.id}`}
            class="sr-only"
          >
            Свой ответ
          </label>
          <textarea
            autocomplete="off"
            id={`q-other-${dialog.requestId}-${question.id}`}
            rows="1"
            aria-label={otherFieldAriaLabel(question)}
            placeholder="Или напишите свой ответ"
            value={draft.otherText ?? ""}
            disabled={!canWrite}
            oncompositionstart={() => {
              isComposing = true;
            }}
            oncompositionend={() => {
              isComposing = false;
            }}
            oninput={(e) =>
              onUpdateDraft({
                otherText: e.currentTarget.value,
              })}
            onkeydown={(e) => handleTextareaKeydown(e, () => onAdvanceOrSubmit())}
            class={inlineTextareaClass}
          ></textarea>
        </div>
      {/if}

      <div class="ml-auto flex shrink-0 items-center gap-2">
        {#if skipKind}
          <button
            type="button"
            data-testid={skipKind === "cancel"
              ? "question-cancel-btn"
              : "question-skip-step-btn"}
            disabled={skipKind === "cancel" && !canWrite}
            onclick={(e) => onSkip?.(e)}
            class={secondaryPillClass}
          >
            Пропустить
          </button>
        {/if}
        <button
          type="button"
          data-testid="question-submit-btn"
          disabled={!canWrite}
          onclick={(e) => onAdvanceOrSubmit(e)}
          class={primaryPillClass}
        >
          {submitLabel}
        </button>
      </div>
    </div>
  </div>
{:else}
  <div class="space-y-2">
    {#if question.header && question.header !== question.question}
      <p class="text-[0.75rem] font-medium text-[#e4bf82]/85">
        {question.header}
      </p>
    {/if}
    <label
      for={`q-field-${dialog.requestId}-${question.id}`}
      class="block text-[0.9375rem] font-semibold leading-snug text-[#f2f1ec]"
    >
      {question.question}
    </label>
    <div class="flex flex-wrap items-center gap-2 pt-0.5">
      <div class="flex min-w-0 flex-1 items-center gap-2.5 px-1.5">
        <Icon name="pencil" size={14} class="shrink-0 text-[#8a8a84]" />
        <textarea
          autocomplete="off"
          id={`q-field-${dialog.requestId}-${question.id}`}
          rows="1"
          placeholder="Или напишите свой ответ"
          value={draft.otherText ?? draft.selected ?? ""}
          disabled={!canWrite}
          oncompositionstart={() => {
            isComposing = true;
          }}
          oncompositionend={() => {
            isComposing = false;
          }}
          oninput={(e) =>
            onUpdateDraft({
              otherText: e.currentTarget.value,
            })}
          onkeydown={(e) => handleTextareaKeydown(e, () => onAdvanceOrSubmit())}
          class={inlineTextareaClass}
        ></textarea>
      </div>

      <div class="ml-auto flex shrink-0 items-center gap-2">
        {#if skipKind}
          <button
            type="button"
            data-testid={skipKind === "cancel"
              ? "question-cancel-btn"
              : "question-skip-step-btn"}
            disabled={skipKind === "cancel" && !canWrite}
            onclick={(e) => onSkip?.(e)}
            class={secondaryPillClass}
          >
            Пропустить
          </button>
        {/if}
        <button
          type="button"
          data-testid="question-submit-btn"
          disabled={!canWrite}
          onclick={(e) => onAdvanceOrSubmit(e)}
          class={primaryPillClass}
        >
          {submitLabel}
        </button>
      </div>
    </div>
  </div>
{/if}
