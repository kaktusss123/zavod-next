<script lang="ts">
  import type { Dialog } from "../../gen/client.js";
  import type {
    UserInputDraftValue,
    UserInputQuestion,
  } from "../../lib/dialogs.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    dialog: Dialog;
    question: UserInputQuestion;
    draft: UserInputDraftValue;
    submitLabel: string;
    canWrite: boolean;
    isPhone: boolean;
    touchBtnClass: string;
    onUpdateDraft: (patch: Partial<UserInputDraftValue>) => void;
    onChooseSingleOption: (optionLabel: string, event: MouseEvent) => void;
    onSubmitCustomOther: (event?: MouseEvent) => void;
    onAdvanceOrSubmit: (event?: MouseEvent) => void;
  }

  let {
    dialog,
    question,
    draft,
    submitLabel,
    canWrite,
    isPhone,
    touchBtnClass,
    onUpdateDraft,
    onChooseSingleOption,
    onSubmitCustomOther,
    onAdvanceOrSubmit,
  }: Props = $props();

  let isComposing = $state(false);

  const textareaBaseClass = $derived(
    `w-full resize-none rounded-[8px] border bg-[#1d1e1a] px-2.5 py-2 text-[14px] leading-snug text-[#ecebe6] placeholder:text-[#7e7f79] focus:border-[#8c7240] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#eabd78] focus-visible:outline-offset-1 disabled:opacity-50 ${
      isPhone ? "min-h-[44px]" : "min-h-[40px]"
    }`,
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
  <div class="space-y-2">
    <div class="space-y-0.5">
      {#if question.header && question.header !== question.question}
        <p class="text-[12px] font-medium text-[#e4bf82]">{question.header}</p>
      {/if}
      <p class="text-[16px] font-semibold leading-snug text-[#ecebe6]">
        {question.question}
      </p>
    </div>

    <div class="space-y-1.5" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const selected = !draft.useOther && draft.selected === opt.label}
        <button
          type="button"
          data-question-option={opt.label}
          aria-pressed={selected}
          disabled={!canWrite}
          onkeydown={handleOptionKeydown}
          onclick={(e) => onChooseSingleOption(opt.label, e)}
          class="w-full rounded-[8px] border px-3 py-2 text-left transition-colors focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {selected
            ? 'border-[#8c7240] bg-[#282620] text-white'
            : 'border-[#3a3c36] bg-[#1d1e1a] hover:border-[#594b2f] hover:bg-[#282924] hover:text-white'} {isPhone
            ? 'min-h-[44px] py-2'
            : ''}"
        >
          <span class="block text-[14px] font-medium text-[#ecebe6]">
            {opt.label}
          </span>
          {#if opt.description}
            <span class="mt-0.5 block text-[13px] leading-snug text-[#c6c4ba]">
              {opt.description}
            </span>
          {/if}
        </button>
      {/each}
    </div>

    {#if question.isOther}
      <div class="space-y-1.5 border-t border-[#413f37]/70 pt-2">
        <label
          for={`q-other-${dialog.requestId}-${question.id}`}
          class="block text-[12px] font-medium text-[#c6c4ba]"
        >
          Свой ответ
        </label>
        <textarea
          autocomplete="off"
          id={`q-other-${dialog.requestId}-${question.id}`}
          rows="1"
          aria-label={otherFieldAriaLabel(question)}
          placeholder="Введите свой ответ…"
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
          class="{textareaBaseClass} {draft.useOther ? 'border-[#8c7240]' : 'border-[#3a3c36]'}"
        ></textarea>
        <div>
          <Button
            type="button"
            variant="secondary"
            size="sm"
            data-testid="question-submit-btn"
            class="!rounded-[8px] !border-[#3a3c36] !bg-[#222320] !px-3.5 !py-1.5 !font-normal !text-[#ecebe6] hover:!bg-[#2c2d29] hover:!text-white {touchBtnClass}"
            disabled={!canWrite || !(draft.otherText ?? "").trim()}
            onclick={(e) => onSubmitCustomOther(e)}
          >
            {submitLabel}
          </Button>
        </div>
      </div>
    {/if}
  </div>
{:else if question.multiSelect && question.options.length > 0}
  <div class="space-y-2">
    <div class="space-y-0.5">
      {#if question.header && question.header !== question.question}
        <p class="text-[12px] font-medium text-[#e4bf82]">{question.header}</p>
      {/if}
      <p class="text-[16px] font-semibold leading-snug text-[#ecebe6]">
        {question.question}
      </p>
    </div>

    <div class="space-y-1.5" role="group" aria-label={question.question}>
      {#each question.options as opt, idx (`${opt.value ?? opt.label}-${idx}`)}
        {@const checked = selectedValues.includes(opt.label)}
        {@const descId = opt.description
          ? `q-opt-desc-${dialog.requestId}-${question.id}-${idx}`
          : undefined}
        <label
          data-question-option={opt.label}
          class="flex w-full items-start gap-2.5 rounded-[8px] border px-3 py-2 text-left transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-[#eabd78] {checked
            ? 'border-[#8c7240] bg-[#282620]'
            : 'border-[#3a3c36] bg-[#1d1e1a] hover:bg-[#282924]'} {isPhone
            ? 'min-h-[44px] py-2'
            : ''} {!canWrite ? 'cursor-not-allowed opacity-50' : 'cursor-pointer'}"
        >
          <input
            type="checkbox"
            value={opt.label}
            {checked}
            disabled={!canWrite}
            aria-describedby={descId}
            onkeydown={handleOptionKeydown}
            onchange={(e) => toggleMultiOption(opt.label, e.currentTarget.checked)}
            class="mt-0.5 h-3.5 w-3.5 shrink-0 accent-[var(--color-focus-ring)] cursor-pointer disabled:cursor-not-allowed"
          />
          <span class="min-w-0 flex-1">
            <span class="block text-[14px] font-medium text-[#ecebe6]">
              {opt.label}
            </span>
            {#if opt.description}
              <span
                id={descId}
                class="mt-0.5 block text-[13px] leading-snug text-[#c6c4ba]"
              >
                {opt.description}
              </span>
            {/if}
          </span>
        </label>
      {/each}
    </div>

    {#if question.isOther}
      <div class="space-y-1.5 border-t border-[#413f37]/70 pt-2">
        <label
          for={`q-other-${dialog.requestId}-${question.id}`}
          class="block text-[12px] font-medium text-[#c6c4ba]"
        >
          Свой ответ
        </label>
        <textarea
          autocomplete="off"
          id={`q-other-${dialog.requestId}-${question.id}`}
          rows="1"
          aria-label={otherFieldAriaLabel(question)}
          placeholder="Введите свой ответ…"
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
          class="{textareaBaseClass} {(draft.otherText ?? '').trim() ? 'border-[#8c7240]' : 'border-[#3a3c36]'}"
        ></textarea>
      </div>
    {/if}
  </div>
{:else}
  <div class="space-y-1.5">
    {#if question.header && question.header !== question.question}
      <p class="text-[12px] font-medium text-[#e4bf82]">
        {question.header}
      </p>
    {/if}
    <label
      for={`q-field-${dialog.requestId}-${question.id}`}
      class="block text-[15px] font-normal leading-snug text-[#ecebe6]"
    >
      {question.question}
    </label>
    <textarea
      autocomplete="off"
      id={`q-field-${dialog.requestId}-${question.id}`}
      rows="1"
      placeholder="Введите ответ…"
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
      class="{textareaBaseClass} border-[#3a3c36]"
    ></textarea>
  </div>
{/if}
