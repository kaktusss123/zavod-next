<script lang="ts">
  import type { Dialog } from "../../gen/client.js";
  import type {
    UserInputDraftValue,
    UserInputQuestion,
  } from "../../lib/dialogs.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    dialog: Dialog;
    questions: readonly UserInputQuestion[];
    isSingleQuickChoice: boolean;
    canWrite: boolean;
    isPhone: boolean;
    touchBtnClass: string;
    getQuestionDraft: (questionId: string) => UserInputDraftValue;
    onUpdateDraft: (
      questionId: string,
      patch: Partial<UserInputDraftValue>,
    ) => void;
    onSubmitSingleOption: (
      question: UserInputQuestion,
      optionLabel: string,
      event: MouseEvent,
    ) => void;
    onSubmitSingleCustom: (
      question: UserInputQuestion,
      event?: MouseEvent,
    ) => void;
    onSubmitCompound: () => void;
  }

  let {
    dialog,
    questions,
    isSingleQuickChoice,
    canWrite,
    isPhone,
    touchBtnClass,
    getQuestionDraft,
    onUpdateDraft,
    onSubmitSingleOption,
    onSubmitSingleCustom,
    onSubmitCompound,
  }: Props = $props();

  let isComposing = $state(false);

  const textareaBaseClass = $derived(
    `w-full resize-none rounded-[8px] border bg-[#1d1e1a] px-2.5 py-2 text-[14px] leading-snug text-[#ecebe6] placeholder:text-[#7e7f79] focus:border-[#8c7240] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#eabd78] focus-visible:outline-offset-1 disabled:opacity-50 ${
      isPhone ? "min-h-[44px]" : "min-h-[40px]"
    }`,
  );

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

  function otherFieldAriaLabel(question: UserInputQuestion): string {
    const header = question.header?.trim();
    if (header && header !== question.question) {
      return `Свой ответ — ${header}: ${question.question}`;
    }
    return `Свой ответ: ${question.question}`;
  }
</script>

{#if isSingleQuickChoice}
  {@const q = questions[0]}
  {@const qDraft = getQuestionDraft(q.id)}
  <div class="space-y-2">
    <div class="space-y-0.5">
      {#if q.header && q.header !== q.question}
        <p class="text-[12px] font-medium text-[#e4bf82]">{q.header}</p>
      {/if}
      <p class="text-[16px] font-semibold leading-snug text-[#ecebe6]">
        {q.question}
      </p>
    </div>

    <div class="space-y-1.5" role="group" aria-label={q.question}>
      {#each q.options as opt (opt.label)}
        <button
          type="button"
          data-question-option={opt.label}
          disabled={!canWrite}
          onkeydown={handleOptionKeydown}
          onclick={(e) => onSubmitSingleOption(q, opt.label, e)}
          class="w-full rounded-[8px] border border-[#3a3c36] bg-[#1d1e1a] px-3 py-2 text-left transition-colors hover:border-[#594b2f] hover:bg-[#282924] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {isPhone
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

    {#if q.isOther}
      <div class="space-y-1.5 border-t border-[#413f37]/70 pt-2">
        <label
          for={`q-other-${dialog.requestId}-${q.id}`}
          class="block text-[12px] font-medium text-[#c6c4ba]"
        >
          Свой ответ
        </label>
        <textarea
          autocomplete="off"
          id={`q-other-${dialog.requestId}-${q.id}`}
          rows="1"
          aria-label={otherFieldAriaLabel(q)}
          placeholder="Введите свой ответ…"
          value={qDraft.otherText ?? ""}
          disabled={!canWrite}
          oncompositionstart={() => {
            isComposing = true;
          }}
          oncompositionend={() => {
            isComposing = false;
          }}
          oninput={(e) =>
            onUpdateDraft(q.id, {
              useOther: true,
              otherText: e.currentTarget.value,
            })}
          onkeydown={(e) =>
            handleTextareaKeydown(e, () => onSubmitSingleCustom(q))}
          class="{textareaBaseClass} border-[#3a3c36]"
        ></textarea>
        <div>
          <Button
            variant="secondary"
            size="sm"
            data-testid="question-submit-btn"
            class="!rounded-[8px] !border-[#3a3c36] !bg-[#222320] !px-3.5 !py-1.5 !font-normal !text-[#ecebe6] hover:!bg-[#2c2d29] hover:!text-white {touchBtnClass}"
            disabled={!canWrite || !(qDraft.otherText ?? "").trim()}
            onclick={(e) => onSubmitSingleCustom(q, e)}
          >
            Ответить
          </Button>
        </div>
      </div>
    {/if}
  </div>
{:else}
  <form
    autocomplete="off"
    id={`q-form-${dialog.requestId}`}
    onsubmit={(e) => {
      e.preventDefault();
      onSubmitCompound();
    }}
    class={isPhone ? "space-y-1.5" : "space-y-2"}
  >
    {#if questions.length > 1 && typeof dialog.payloadJson["prompt"] === "string" && dialog.payloadJson["prompt"].trim()}
      <p class="text-[15px] font-normal leading-snug text-[#ecebe6]">
        {dialog.payloadJson["prompt"]}
      </p>
    {/if}

    {#each questions as q (q.id)}
      {@const qDraft = getQuestionDraft(q.id)}
      {@const radioName = `q-radio-${dialog.requestId}-${q.id}`}
      <fieldset class="{isPhone ? 'space-y-1' : 'space-y-1.5'} border-0 p-0">
        {#if q.options.length > 0}
          <legend class="mb-1 block space-y-0.5 p-0">
            {#if q.header && q.header !== q.question}
              <span class="block text-[11px] font-medium text-text-secondary">
                {q.header}
              </span>
            {/if}
            <span class="block text-[13px] font-medium leading-snug text-text-primary">
              {q.question}
            </span>
          </legend>

          <div class="space-y-1">
            {#each q.options as opt, idx (opt.label)}
              {@const selected = !qDraft.useOther && qDraft.selected === opt.label}
              {@const descId = opt.description
                ? `q-opt-desc-${dialog.requestId}-${q.id}-${idx}`
                : undefined}
              <label
                data-question-option={opt.label}
                class="flex w-full items-start gap-2.5 rounded-[8px] border px-3 py-2 text-left transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-[#eabd78] {selected
                  ? 'border-[#8c7240] bg-[#282620]'
                  : 'border-[#3a3c36] bg-[#1d1e1a] hover:bg-[#282924]'} {isPhone
                  ? 'min-h-[44px] py-2'
                  : ''} {!canWrite ? 'cursor-not-allowed opacity-50' : 'cursor-pointer'}"
              >
                <input
                  type="radio"
                  name={radioName}
                  value={opt.label}
                  checked={selected}
                  disabled={!canWrite}
                  aria-describedby={descId}
                  onkeydown={handleOptionKeydown}
                  onchange={() =>
                    onUpdateDraft(q.id, {
                      selected: opt.label,
                      useOther: false,
                    })}
                  class="mt-0.5 h-3.5 w-3.5 shrink-0 accent-[var(--color-focus-ring)] cursor-pointer disabled:cursor-not-allowed"
                />
                <span class="min-w-0 flex-1">
                  <span class="block text-[13px] font-medium text-text-primary">
                    {opt.label}
                  </span>
                  {#if opt.description}
                    <span
                      id={descId}
                      class="mt-0.5 block text-[12px] leading-snug text-text-secondary"
                    >
                      {opt.description}
                    </span>
                  {/if}
                </span>
              </label>
            {/each}

            {#if q.isOther}
              <div class="space-y-1">
                <label
                  data-question-option-other="true"
                  class="flex w-full items-center gap-2.5 rounded-[8px] border px-3 py-2 text-left transition-colors has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-[#eabd78] {qDraft.useOther
                    ? 'border-[#8c7240] bg-[#282620]'
                    : 'border-[#3a3c36] bg-[#1d1e1a] hover:bg-[#282924]'} {isPhone
                    ? 'min-h-[44px] py-2'
                    : ''} {!canWrite ? 'cursor-not-allowed opacity-50' : 'cursor-pointer'}"
                >
                  <input
                    type="radio"
                    name={radioName}
                    value="__other__"
                    checked={Boolean(qDraft.useOther)}
                    disabled={!canWrite}
                    onkeydown={handleOptionKeydown}
                    onchange={() => onUpdateDraft(q.id, { useOther: true })}
                    class="h-3.5 w-3.5 shrink-0 accent-[var(--color-focus-ring)] cursor-pointer disabled:cursor-not-allowed"
                  />
                  <span class="text-[13px] font-medium text-text-primary">
                    Свой ответ
                  </span>
                </label>
                <textarea
                  autocomplete="off"
                  id={`q-field-${dialog.requestId}-${q.id}`}
                  rows="1"
                  aria-label={otherFieldAriaLabel(q)}
                  placeholder="Свой ответ…"
                  value={qDraft.otherText ?? ""}
                  disabled={!canWrite}
                  oncompositionstart={() => {
                    isComposing = true;
                  }}
                  oncompositionend={() => {
                    isComposing = false;
                  }}
                  oninput={(e) =>
                    onUpdateDraft(q.id, {
                      useOther: true,
                      otherText: e.currentTarget.value,
                    })}
                  onkeydown={(e) => handleTextareaKeydown(e, onSubmitCompound)}
                  class="{textareaBaseClass} {qDraft.useOther
                    ? 'border-[#8c7240]'
                    : 'border-[#3a3c36]'}"
                ></textarea>
              </div>
            {/if}
          </div>
        {:else}
          {#if q.header && q.header !== q.question}
            <legend class="text-[11px] font-medium text-text-secondary">
              {q.header}
            </legend>
          {/if}
          <label
            for={`q-field-${dialog.requestId}-${q.id}`}
            class="block text-[15px] font-normal leading-snug text-[#ecebe6]"
          >
            {q.question}
          </label>
          <textarea
            autocomplete="off"
            id={`q-field-${dialog.requestId}-${q.id}`}
            rows="1"
            placeholder="Введите ответ…"
            value={qDraft.otherText ?? qDraft.selected ?? ""}
            disabled={!canWrite}
            oncompositionstart={() => {
              isComposing = true;
            }}
            oncompositionend={() => {
              isComposing = false;
            }}
            oninput={(e) =>
              onUpdateDraft(q.id, {
                otherText: e.currentTarget.value,
              })}
            onkeydown={(e) => handleTextareaKeydown(e, onSubmitCompound)}
            class="{textareaBaseClass} border-[#3a3c36]"
          ></textarea>
        {/if}
      </fieldset>
    {/each}
  </form>
{/if}
