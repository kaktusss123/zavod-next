<script lang="ts">
  import type { Dialog } from "../../gen/client.js";
  import {
    canSubmitSingleClickOption,
    formatUserInputAnswerSummary,
    shouldGuardQuestionClick,
    type QuestionAdvanceGuard,
  } from "../../lib/dialogAnswers.js";
  import { makeDialogKey } from "../../lib/dialogReconciliation.js";
  import {
    buildDefaultRawDialogAnswer,
    buildUserInputAnswer,
    extractDialogPrompt,
    hasSecretUserInputQuestion,
    inspectUserInputDialog,
    isUserInputSecretBlocked,
    parseRawDialogAnswer,
    resolveUserInputQuestionValue,
    SECRET_INPUT_BLOCKED_MESSAGE,
    validateUserInputAnswers,
    type UserInputDraftValue,
    type UserInputQuestion,
  } from "../../lib/dialogs.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import QuestionFieldForm from "./QuestionFieldForm.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    readyQuestions: readonly Dialog[];
    dialogStore: DialogStore;
    canWrite: boolean;
    writeDisabledReason: string | null;
    isPhone?: boolean;
  }

  let {
    nodeId,
    sessionId,
    readyQuestions,
    dialogStore,
    canWrite,
    writeDisabledReason,
    isPhone = false,
  }: Props = $props();

  let formErrorByKey = $state<Record<string, string | null>>({});
  let lastAdvance: (QuestionAdvanceGuard & { readonly sessionKey: string }) | null =
    null;

  const deferred = $derived(dialogStore.isDeferred(nodeId, sessionId));
  const storedActiveId = $derived(dialogStore.getActiveQuestionId(nodeId, sessionId));

  const activeIndex = $derived.by(() => {
    if (readyQuestions.length === 0) return -1;
    if (storedActiveId) {
      const idx = readyQuestions.findIndex((d) => d.requestId === storedActiveId);
      if (idx >= 0) return idx;
    }
    return 0;
  });

  const activeDialog = $derived<Dialog | null>(
    activeIndex >= 0 ? (readyQuestions[activeIndex] ?? null) : null,
  );

  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] px-3"
      : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:px-3",
  );
  const arrowBtnClass = $derived(
    isPhone
      ? "h-11 w-11 min-h-[44px] min-w-[44px]"
      : "h-6 w-6 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]",
  );

  function dialogKey(requestId: string): string {
    return makeDialogKey(nodeId, sessionId, requestId);
  }

  function setFormError(requestId: string, error: string | null): void {
    const key = dialogKey(requestId);
    if ((formErrorByKey[key] ?? null) === error) return;
    formErrorByKey = { ...formErrorByKey, [key]: error };
  }

  function getQuestionDraft(
    requestId: string,
    questionId: string,
  ): UserInputDraftValue {
    return (
      dialogStore.getEdit(nodeId, sessionId, requestId).userInputDraft?.[
        questionId
      ] ?? {}
    );
  }

  function updateDraft(
    dialog: Dialog,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): void {
    if (isUserInputSecretBlocked(dialog) || hasSecretUserInputQuestion(questions)) {
      return;
    }
    dialogStore.setUserInputDraft(
      nodeId,
      sessionId,
      dialog.requestId,
      questions,
      questionId,
      patch,
    );
    setFormError(dialog.requestId, null);
  }

  function advanceToNextAfter(
    requestId: string,
    coords: { x: number | null; y: number | null },
  ): void {
    lastAdvance = {
      sessionKey: sessionAddressKey(nodeId, sessionId),
      at: Date.now(),
      fromRequestId: requestId,
      x: coords.x,
      y: coords.y,
    };
    const next = readyQuestions.find((d) => d.requestId !== requestId);
    dialogStore.selectQuestion(nodeId, sessionId, next ? next.requestId : null);
  }

  function submitSingleOption(
    dialog: Dialog,
    question: UserInputQuestion,
    optionLabel: string,
    event: MouseEvent,
  ): void {
    if (!canWrite || question.isSecret || isUserInputSecretBlocked(dialog)) return;
    const coords = {
      x: typeof event.clientX === "number" ? event.clientX : null,
      y: typeof event.clientY === "number" ? event.clientY : null,
    };
    const scopedAdvance =
      lastAdvance && lastAdvance.sessionKey === sessionAddressKey(nodeId, sessionId)
        ? lastAdvance
        : null;
    if (
      shouldGuardQuestionClick(
        scopedAdvance,
        dialog.requestId,
        coords,
        Date.now(),
        event.detail,
      )
    ) {
      return;
    }
    const answer = buildUserInputAnswer([question], {
      [question.id]: { selected: optionLabel, useOther: false },
    });
    setFormError(dialog.requestId, null);
    advanceToNextAfter(dialog.requestId, coords);
    void dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer as unknown as Record<string, unknown>,
      { streamId: dialog.streamId, summaryText: optionLabel, isSecret: false },
    );
  }

  function submitSingleCustom(
    dialog: Dialog,
    question: UserInputQuestion,
  ): void {
    if (!canWrite || question.isSecret || isUserInputSecretBlocked(dialog)) return;
    const qDraft = getQuestionDraft(dialog.requestId, question.id);
    const text = (qDraft.otherText ?? "").trim();
    if (!text) {
      setFormError(dialog.requestId, "Введите ответ перед отправкой.");
      return;
    }
    const answer = buildUserInputAnswer([question], {
      [question.id]: {
        selected: qDraft.selected,
        useOther: true,
        otherText: qDraft.otherText ?? "",
      },
    });
    setFormError(dialog.requestId, null);
    advanceToNextAfter(dialog.requestId, { x: null, y: null });
    void dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer as unknown as Record<string, unknown>,
      { streamId: dialog.streamId, summaryText: text, isSecret: false },
    );
  }

  function submitCompoundForm(
    dialog: Dialog,
    questions: readonly UserInputQuestion[],
  ): void {
    if (!canWrite) return;
    if (isUserInputSecretBlocked(dialog) || hasSecretUserInputQuestion(questions)) {
      setFormError(dialog.requestId, SECRET_INPUT_BLOCKED_MESSAGE);
      return;
    }
    const userInputDraft =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).userInputDraft ?? {};
    const validationError = validateUserInputAnswers(questions, userInputDraft);
    if (validationError) {
      const missing = questions.find(
        (q) => !resolveUserInputQuestionValue(q, userInputDraft[q.id]).trim(),
      );
      setFormError(
        dialog.requestId,
        missing
          ? `Заполните поле «${missing.header ?? missing.question}».`
          : "Заполните все обязательные поля перед отправкой.",
      );
      return;
    }
    const answer = buildUserInputAnswer(questions, userInputDraft);
    const answerRecord = answer as unknown as Record<string, unknown>;
    const summaryText = formatUserInputAnswerSummary(dialog, answerRecord);
    setFormError(dialog.requestId, null);
    advanceToNextAfter(dialog.requestId, { x: null, y: null });
    void dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answerRecord,
      { streamId: dialog.streamId, summaryText, isSecret: false },
    );
  }

  function submitRawFallback(dialog: Dialog): void {
    if (!canWrite || isUserInputSecretBlocked(dialog)) return;
    const raw =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).rawText ??
      formatJsonSafe(buildDefaultRawDialogAnswer(dialog));
    const parsed = parseRawDialogAnswer(raw);
    if (!parsed.ok) {
      setFormError(dialog.requestId, parsed.error);
      return;
    }
    setFormError(dialog.requestId, null);
    advanceToNextAfter(dialog.requestId, { x: null, y: null });
    void dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      parsed.value,
      { streamId: dialog.streamId, summaryText: raw, isSecret: false },
    );
  }

  function stepQuestion(delta: -1 | 1): void {
    if (readyQuestions.length <= 1 || activeIndex < 0) return;
    const nextIdx =
      (activeIndex + delta + readyQuestions.length) % readyQuestions.length;
    dialogStore.selectQuestion(
      nodeId,
      sessionId,
      readyQuestions[nextIdx].requestId,
    );
  }
</script>

{#if readyQuestions.length > 0}
  <div class="zavod-column-track pt-1.5">
    <div class="zavod-column-shell">
      {#if deferred}
        <div
          data-testid="question-deferred-bar"
          class="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-focus-ring/40 bg-bg-surface px-3 py-1.5 text-xs"
        >
          <div class="flex min-w-0 flex-1 items-center gap-2">
            <Icon name="circle-help" size={14} class="shrink-0 text-focus-ring" />
            <span class="font-medium text-text-primary">
              {readyQuestions.length > 1
                ? `Отложенные вопросы (${readyQuestions.length})`
                : "Отложенный вопрос"}
            </span>
            {#if activeDialog}
              <span class="min-w-0 truncate text-text-secondary max-[360px]:hidden">
                {extractDialogPrompt(activeDialog)}
              </span>
            {/if}
          </div>
          <Button
            variant="secondary"
            size="xs"
            data-testid="question-restore-btn"
            class="shrink-0 {touchBtnClass}"
            onclick={() => dialogStore.setDeferred(nodeId, sessionId, false)}
          >
            Вернуться к вопросу
          </Button>
        </div>
      {:else if activeDialog}
        {@const activeKey = dialogKey(activeDialog.requestId)}
        {@const op = dialogStore.getOperation(
          nodeId,
          sessionId,
          activeDialog.requestId,
        )}
        {@const spec = inspectUserInputDialog(activeDialog)}
        {@const questions = spec.questions}
        {@const isSingleQuickChoice = canSubmitSingleClickOption(questions)}
        {@const inlineError =
          formErrorByKey[activeKey] ??
          (op?.kind === "failed" ? op.message : null)}
        {@const rawDraft =
          dialogStore.getEdit(nodeId, sessionId, activeDialog.requestId).rawText}
        <section
          aria-label="Вопрос исполнителя"
          data-testid="question-dock"
          data-dialog-id={activeDialog.requestId}
          class="rounded-[16px] border border-focus-ring/45 bg-bg-surface shadow-sm"
        >
          <div
            class="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 border-b border-border-subtle/80 px-3 {isPhone
              ? 'py-0.5'
              : 'py-1.5'}"
          >
            <div class="flex min-w-0 items-center gap-1.5">
              {#if readyQuestions.length > 1}
                <span
                  data-testid="question-series-counter"
                  class="inline-flex shrink-0 items-center whitespace-nowrap rounded-md bg-status-waiting-soft px-2 py-0.5 text-[11px] font-medium tabular-nums text-focus-ring"
                >
                  <span class="mr-1 max-[360px]:hidden">Вопрос</span>
                  {activeIndex + 1} из {readyQuestions.length}
                </span>
                <div class="inline-flex shrink-0 items-center gap-0.5">
                  <button
                    type="button"
                    aria-label="Предыдущий вопрос"
                    onclick={() => stepQuestion(-1)}
                    class="inline-flex shrink-0 items-center justify-center rounded p-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-left" size={14} />
                  </button>
                  <button
                    type="button"
                    aria-label="Следующий вопрос"
                    onclick={() => stepQuestion(1)}
                    class="inline-flex shrink-0 items-center justify-center rounded p-1 text-text-secondary hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-right" size={14} />
                  </button>
                </div>
              {:else}
                <span class="text-[12px] font-medium text-focus-ring">
                  Вопрос
                </span>
              {/if}
            </div>

            <button
              type="button"
              data-testid="question-defer-btn"
              onclick={() => dialogStore.setDeferred(nodeId, sessionId, true)}
              class="shrink-0 rounded-lg px-2.5 py-1 text-xs font-medium text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {touchBtnClass}"
            >
              Позже
            </button>
          </div>

          <div
            data-testid="question-dock-body"
            class="px-3 {isPhone ? 'py-1.5' : 'py-2'}"
          >
            {#if spec.secretBlocked}
              <div
                role="alert"
                data-secret-blocked="true"
                class="space-y-1.5 rounded-xl border border-status-danger/40 bg-status-danger-soft p-2.5 text-xs text-status-danger"
              >
                <div class="flex items-start gap-2">
                  <Icon name="lock-keyhole" size={14} class="mt-0.5 shrink-0" />
                  <div class="space-y-0.5">
                    <p class="font-medium">
                      Секретные вопросы требуют защищённого поля ввода.
                    </p>
                    <p class="text-[11px] text-text-primary">
                      Отправка секретных ответов в открытом виде отключена.
                    </p>
                  </div>
                </div>
                {#if questions.length > 0}
                  <ul class="space-y-0.5 pl-5 text-[11px] text-text-secondary">
                    {#each questions as q (q.id)}
                      <li class="flex flex-wrap items-center gap-1.5">
                        <span class="font-medium text-text-primary">
                          {q.header ?? q.id}:
                        </span>
                        <span>{q.question}</span>
                        {#if q.isSecret}
                          <Badge tone="danger">секрет</Badge>
                        {/if}
                      </li>
                    {/each}
                  </ul>
                {/if}
              </div>
            {:else if questions.length === 0}
              {#key activeKey}
                <div class="space-y-2">
                  <p class="text-[13px] text-text-primary">
                    {extractDialogPrompt(activeDialog)}
                  </p>
                  <textarea
                    rows="2"
                    aria-label="JSON-ответ"
                    value={rawDraft ??
                      formatJsonSafe(buildDefaultRawDialogAnswer(activeDialog))}
                    oninput={(e) => {
                      dialogStore.setRawDraft(
                        nodeId,
                        sessionId,
                        activeDialog.requestId,
                        e.currentTarget.value,
                        spec.secretBlocked,
                      );
                      setFormError(activeDialog.requestId, null);
                    }}
                    disabled={!canWrite}
                    class="w-full rounded-lg border border-border-default bg-bg-code p-2 font-mono text-xs text-text-primary focus:border-focus-ring focus:outline-none focus-visible:outline-2 focus-visible:outline-focus-ring"
                  ></textarea>
                  <Button
                    variant="secondary"
                    size="sm"
                    data-testid="question-submit-btn"
                    class={touchBtnClass}
                    disabled={!canWrite}
                    onclick={() => submitRawFallback(activeDialog)}
                  >
                    Ответить
                  </Button>
                </div>
              {/key}
            {:else}
              {#key activeKey}
                <QuestionFieldForm
                  dialog={activeDialog}
                  {questions}
                  {isSingleQuickChoice}
                  {canWrite}
                  {isPhone}
                  {touchBtnClass}
                  getQuestionDraft={(qId) =>
                    getQuestionDraft(activeDialog.requestId, qId)}
                  onUpdateDraft={(qId, patch) =>
                    updateDraft(activeDialog, questions, qId, patch)}
                  onSubmitSingleOption={(q, label, e) =>
                    submitSingleOption(activeDialog, q, label, e)}
                  onSubmitSingleCustom={(q) => submitSingleCustom(activeDialog, q)}
                  onSubmitCompound={() => submitCompoundForm(activeDialog, questions)}
                />
              {/key}
            {/if}

            {#if inlineError}
              <div
                role="alert"
                data-testid="question-inline-error"
                class="mt-2 flex items-start gap-2 rounded-lg border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-xs text-status-danger"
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
                data-testid="question-write-disabled"
                class="mt-1.5 text-xs text-text-secondary"
              >
                {writeDisabledReason}
              </p>
            {/if}
          </div>

          {#if !spec.secretBlocked && questions.length > 0 && !isSingleQuickChoice}
            <div
              class="flex items-center justify-between gap-2 border-t border-border-subtle/80 px-3 {isPhone
                ? 'py-1'
                : 'py-1.5'}"
            >
              <Button
                type="submit"
                form={`q-form-${activeDialog.requestId}`}
                variant="secondary"
                size="sm"
                data-testid="question-submit-btn"
                class={touchBtnClass}
                disabled={!canWrite}
              >
                Ответить
              </Button>
            </div>
          {/if}
        </section>
      {/if}
    </div>
  </div>
{/if}
