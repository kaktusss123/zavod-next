<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import { formatUserInputAnswerSummary } from "../../lib/dialogAnswers.js";
  import { makeDialogKey } from "../../lib/dialogReconciliation.js";
  import {
    buildDefaultRawDialogAnswer,
    buildUserInputAnswer,
    extractDialogPrompt,
    getOwnRecordValue,
    hasSecretUserInputQuestion,
    inspectUserInputDialog,
    isUserInputSecretBlocked,
    parseRawDialogAnswer,
    resolveUserInputQuestionValue,
    SECRET_INPUT_BLOCKED_MESSAGE,
    validateUserInputAnswers,
    type UserInputDialogSpec,
    type UserInputDraftValue,
    type UserInputQuestion,
  } from "../../lib/dialogs.js";
  import {
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    QuestionGestureGuard,
    type ClickCoords,
  } from "../../lib/questionGestureGuard.js";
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
    noticeCount?: number;
    onJumpToNotices?: () => void;
  }

  let {
    nodeId,
    sessionId,
    readyQuestions,
    dialogStore,
    canWrite,
    writeDisabledReason,
    isPhone = false,
    noticeCount = 0,
    onJumpToNotices,
  }: Props = $props();

  let formErrorByKey = $state<Record<string, string | null>>({});
  let dockEl = $state<HTMLElement | null>(null);
  let activeStep = $state(0);
  const gestureGuard = new QuestionGestureGuard();
  let lastDialogKey: string | null = null;
  let lastAddressKey: string | null = null;
  let pendingTransition: "scroll" | "dock" | null = null;

  $effect(() => {
    const el = dockEl;
    if (!el) return;
    const onPointerDown = (e: PointerEvent) => gestureGuard.onPointerDown(e);
    const onKeyDown = (e: KeyboardEvent) => gestureGuard.onKeyDown(e);
    el.addEventListener("pointerdown", onPointerDown, true);
    el.addEventListener("keydown", onKeyDown, true);
    return () => {
      el.removeEventListener("pointerdown", onPointerDown, true);
      el.removeEventListener("keydown", onKeyDown, true);
    };
  });

  onDestroy(() => {
    gestureGuard.dispose();
  });

  const deferred = $derived(dialogStore.isDeferred(nodeId, sessionId));
  const storedActiveId = $derived(dialogStore.getActiveQuestionId(nodeId, sessionId));
  const sessionKey = $derived(sessionAddressKey(nodeId, sessionId));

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
  const activeDialogKey = $derived(
    activeDialog ? makeDialogKey(nodeId, sessionId, activeDialog.requestId) : null,
  );
  const activeSpec = $derived(
    activeDialog ? inspectUserInputDialog(activeDialog) : null,
  );
  const activeEdit = $derived(
    activeDialog
      ? dialogStore.getEdit(nodeId, sessionId, activeDialog.requestId)
      : undefined,
  );
  const activeIsJsonMode = $derived(
    Boolean(
      activeDialog &&
        activeSpec &&
        !activeSpec.secretBlocked &&
        (activeSpec.questions.length === 0 || activeEdit?.rawMode),
    ),
  );
  const effectiveStep = $derived(
    activeSpec && activeSpec.questions.length > 0
      ? Math.min(activeStep, activeSpec.questions.length - 1)
      : 0,
  );
  const activeQuestion = $derived<UserInputQuestion | null>(
    activeSpec && activeSpec.questions.length > 0
      ? (activeSpec.questions[effectiveStep] ?? null)
      : null,
  );
  const activeIsSingleChoice = $derived(
    Boolean(
      activeQuestion &&
        !activeQuestion.multiSelect &&
        activeQuestion.options.length > 0,
    ),
  );
  const nextStepLabel = $derived.by(() => {
    if (!activeSpec || activeSpec.questions.length <= 1) return "Ответить";
    const draft = activeEdit?.userInputDraft ?? {};
    return findNextUnansweredStep(activeSpec.questions, draft, effectiveStep) >= 0
      ? "Далее"
      : "Ответить";
  });
  const activeAddressKey = $derived(
    activeDialog && !deferred
      ? `${makeDialogKey(nodeId, sessionId, activeDialog.requestId)}:${activeIsJsonMode ? "json" : `form:${effectiveStep}`}`
      : null,
  );

  $effect.pre(() => {
    const nextDialogKey = activeDialogKey;
    if (nextDialogKey !== null && nextDialogKey !== lastDialogKey) {
      lastDialogKey = nextDialogKey;
      activeStep = 0;
    }
  });

  $effect.pre(() => {
    const nextAddress = activeAddressKey;
    if (nextAddress === lastAddressKey) return;

    const hadPrevious = lastAddressKey !== null;
    lastAddressKey = nextAddress;
    if (!hadPrevious || nextAddress === null) {
      pendingTransition = null;
      return;
    }

    const currentDock = untrack(() => dockEl);
    const active = typeof document !== "undefined" ? document.activeElement : null;
    pendingTransition =
      currentDock && active && currentDock.contains(active) ? "dock" : "scroll";
  });

  $effect(() => {
    const nextAddress = activeAddressKey;
    gestureGuard.syncAddress(nextAddress);

    const transition = pendingTransition;
    pendingTransition = null;
    if (!transition || nextAddress === null) return;

    const currentDock = untrack(() => dockEl);
    if (!currentDock || !currentDock.isConnected) return;
    const region = currentDock.closest<HTMLElement>("[data-dialogs-scroll-region]");
    const active = typeof document !== "undefined" ? document.activeElement : null;
    if (region && active && region.contains(active) && !currentDock.contains(active)) {
      return;
    }
    if (region && region.scrollTop !== 0) {
      region.scrollTop = 0;
    }
    if (
      transition === "dock" &&
      !currentDock.contains(active) &&
      !isUsableFocusTarget(active)
    ) {
      restoreFocusWithoutTooltip(currentDock);
    }
  });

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
  const payloadSummaryClass = $derived(
    isPhone
      ? "min-h-[44px] py-3 leading-5"
      : "min-h-[24px] py-1 leading-4 [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:py-3 [@media(pointer:coarse)]:leading-5",
  );

  function dialogKey(requestId: string): string {
    return makeDialogKey(nodeId, sessionId, requestId);
  }

  function addressFor(requestId: string, jsonMode: boolean, step = 0): string {
    return `${dialogKey(requestId)}:${jsonMode ? "json" : `form:${step}`}`;
  }

  function guardStepId(requestId: string, jsonMode: boolean, step = 0): string {
    return `${requestId}:${jsonMode ? "json" : step}`;
  }

  function isQuestionAnswered(
    question: UserInputQuestion,
    draft: UserInputDraftValue | undefined,
  ): boolean {
    return resolveUserInputQuestionValue(question, draft).trim().length > 0;
  }

  function findNextUnansweredStep(
    questions: readonly UserInputQuestion[],
    draft: Record<string, UserInputDraftValue | undefined>,
    currentStep: number,
  ): number {
    for (let offset = 1; offset < questions.length; offset += 1) {
      const idx = (currentStep + offset) % questions.length;
      if (
        !isQuestionAnswered(questions[idx], getOwnRecordValue(draft, questions[idx].id))
      ) {
        return idx;
      }
    }
    return -1;
  }

  function setFormError(requestId: string, error: string | null): void {
    const key = dialogKey(requestId);
    if ((formErrorByKey[key] ?? null) === error) return;
    formErrorByKey = { ...formErrorByKey, [key]: error };
  }

  function getQuestionDraft(requestId: string, questionId: string): UserInputDraftValue {
    return (
      getOwnRecordValue(
        dialogStore.getEdit(nodeId, sessionId, requestId).userInputDraft,
        questionId,
      ) ?? {}
    );
  }

  function buildInitialRawJson(dialog: Dialog, spec: UserInputDialogSpec): string {
    if (spec.questions.length > 0) {
      const draft =
        dialogStore.getEdit(nodeId, sessionId, dialog.requestId).userInputDraft ?? {};
      return formatJsonSafe(
        buildUserInputAnswer(spec.questions, draft, spec.answerFormat ?? "user_input"),
      );
    }
    return formatJsonSafe(buildDefaultRawDialogAnswer(dialog));
  }

  function updateDraft(
    dialog: Dialog,
    questions: readonly UserInputQuestion[],
    questionId: string,
    patch: Partial<UserInputDraftValue>,
  ): void {
    if (isUserInputSecretBlocked(dialog) || hasSecretUserInputQuestion(questions)) return;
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

  function toggleJsonMode(dialog: Dialog, secretBlocked: boolean): void {
    if (secretBlocked || isUserInputSecretBlocked(dialog)) return;
    const current = Boolean(
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).rawMode,
    );
    dialogStore.setRawMode(nodeId, sessionId, dialog.requestId, !current, false);
    setFormError(dialog.requestId, null);
  }

  function commitAnswer(
    dialog: Dialog,
    answer: Record<string, unknown>,
    summaryText: string,
    coords: ClickCoords,
    fromGuardId: string,
  ): void {
    setFormError(dialog.requestId, null);
    gestureGuard.recordAdvance(sessionKey, fromGuardId, coords);
    gestureGuard.invalidateActiveGestures();
    const next = readyQuestions.find((d) => d.requestId !== dialog.requestId);
    dialogStore.selectQuestion(nodeId, sessionId, next ? next.requestId : null);
    void dialogStore.submitDialogAnswer(nodeId, sessionId, dialog.requestId, answer, {
      streamId: dialog.streamId,
      summaryText,
      isSecret: false,
    });
  }

  function advanceToStep(
    dialog: Dialog,
    fromGuardId: string,
    coords: ClickCoords,
    nextStep: number,
  ): void {
    setFormError(dialog.requestId, null);
    gestureGuard.recordAdvance(sessionKey, fromGuardId, coords);
    gestureGuard.invalidateActiveGestures();
    activeStep = nextStep;
  }

  function chooseSingleOption(
    dialog: Dialog,
    spec: UserInputDialogSpec,
    step: number,
    question: UserInputQuestion,
    optionLabel: string,
    event: MouseEvent,
  ): void {
    if (!canWrite || question.isSecret || isUserInputSecretBlocked(dialog)) return;
    const fromGuardId = guardStepId(dialog.requestId, false, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, false, step),
      fromGuardId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;

    const currentDraft =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).userInputDraft ?? {};
    const prevQDraft = getOwnRecordValue(currentDraft, question.id);
    const nextDraft: Record<string, UserInputDraftValue | undefined> = {
      ...currentDraft,
      [question.id]: {
        ...(prevQDraft ?? {}),
        selected: optionLabel,
        useOther: false,
      },
    };
    updateDraft(dialog, spec.questions, question.id, {
      selected: optionLabel,
      useOther: false,
    });
    const nextStep = findNextUnansweredStep(spec.questions, nextDraft, step);
    if (nextStep >= 0) {
      advanceToStep(dialog, fromGuardId, guard.coords, nextStep);
      return;
    }

    const answer = buildUserInputAnswer(
      spec.questions,
      nextDraft,
      spec.answerFormat ?? "user_input",
    );
    const summaryText =
      spec.questions.length === 1
        ? optionLabel
        : formatUserInputAnswerSummary(dialog, answer);
    commitAnswer(dialog, answer, summaryText, guard.coords, fromGuardId);
  }

  function submitCustomOther(
    dialog: Dialog,
    spec: UserInputDialogSpec,
    step: number,
    question: UserInputQuestion,
    event?: MouseEvent,
  ): void {
    if (!canWrite || question.isSecret || isUserInputSecretBlocked(dialog)) return;
    const fromGuardId = guardStepId(dialog.requestId, false, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, false, step),
      fromGuardId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;

    const currentDraft =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).userInputDraft ?? {};
    const qDraft = getOwnRecordValue(currentDraft, question.id) ?? {};
    const rawText = qDraft.otherText ?? "";
    if (rawText.trim().length === 0) {
      setFormError(dialog.requestId, "Введите ответ перед отправкой.");
      return;
    }

    const nextDraft: Record<string, UserInputDraftValue | undefined> = {
      ...currentDraft,
      [question.id]: {
        ...qDraft,
        useOther: true,
        otherText: rawText,
      },
    };
    updateDraft(dialog, spec.questions, question.id, {
      useOther: true,
      otherText: rawText,
    });
    const nextStep = findNextUnansweredStep(spec.questions, nextDraft, step);
    if (nextStep >= 0) {
      advanceToStep(dialog, fromGuardId, guard.coords, nextStep);
      return;
    }

    const answer = buildUserInputAnswer(
      spec.questions,
      nextDraft,
      spec.answerFormat ?? "user_input",
    );
    const summaryText =
      spec.questions.length === 1
        ? rawText
        : formatUserInputAnswerSummary(dialog, answer);
    commitAnswer(dialog, answer, summaryText, guard.coords, fromGuardId);
  }

  function advanceOrSubmitStep(
    dialog: Dialog,
    spec: UserInputDialogSpec,
    step: number,
    event?: MouseEvent,
  ): void {
    if (!canWrite) return;
    const fromGuardId = guardStepId(dialog.requestId, false, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, false, step),
      fromGuardId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;
    if (isUserInputSecretBlocked(dialog) || hasSecretUserInputQuestion(spec.questions)) {
      setFormError(dialog.requestId, SECRET_INPUT_BLOCKED_MESSAGE);
      return;
    }

    const userInputDraft =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).userInputDraft ?? {};
    const currentQ = spec.questions[step];
    if (
      currentQ &&
      !isQuestionAnswered(currentQ, getOwnRecordValue(userInputDraft, currentQ.id))
    ) {
      setFormError(
        dialog.requestId,
        `Заполните поле «${currentQ.header ?? currentQ.question}».`,
      );
      return;
    }

    const nextStep = findNextUnansweredStep(spec.questions, userInputDraft, step);
    if (nextStep >= 0) {
      advanceToStep(dialog, fromGuardId, guard.coords, nextStep);
      return;
    }

    const validationError = validateUserInputAnswers(spec.questions, userInputDraft);
    if (validationError) {
      const missing = spec.questions.find(
        (q) => !isQuestionAnswered(q, getOwnRecordValue(userInputDraft, q.id)),
      );
      setFormError(
        dialog.requestId,
        missing
          ? `Заполните поле «${missing.header ?? missing.question}».`
          : "Заполните все обязательные поля перед отправкой.",
      );
      return;
    }
    const answer = buildUserInputAnswer(
      spec.questions,
      userInputDraft,
      spec.answerFormat ?? "user_input",
    );
    const summaryText = formatUserInputAnswerSummary(dialog, answer);
    commitAnswer(dialog, answer, summaryText, guard.coords, fromGuardId);
  }

  function submitRawAnswer(
    dialog: Dialog,
    spec: UserInputDialogSpec,
    event: MouseEvent,
  ): void {
    if (!canWrite || isUserInputSecretBlocked(dialog)) return;
    const fromGuardId = guardStepId(dialog.requestId, true);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, true),
      fromGuardId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;
    const raw =
      dialogStore.getEdit(nodeId, sessionId, dialog.requestId).rawText ??
      buildInitialRawJson(dialog, spec);
    const parsed = parseRawDialogAnswer(raw);
    if (!parsed.ok) {
      setFormError(dialog.requestId, parsed.error);
      return;
    }
    commitAnswer(dialog, parsed.value, raw, guard.coords, fromGuardId);
  }

  function submitElicitationCancel(
    dialog: Dialog,
    isJsonMode: boolean,
    step: number,
    event: MouseEvent,
  ): void {
    if (!canWrite) return;
    const fromGuardId = guardStepId(dialog.requestId, isJsonMode, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, isJsonMode, step),
      fromGuardId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;
    commitAnswer(dialog, { action: "cancel" }, "Отменено", guard.coords, fromGuardId);
  }

  function stepWithinDialog(delta: -1 | 1, count: number): void {
    if (count <= 1) return;
    gestureGuard.invalidateActiveGestures();
    activeStep = (effectiveStep + delta + count) % count;
  }

  function stepDialog(delta: -1 | 1): void {
    if (readyQuestions.length <= 1 || activeIndex < 0) return;
    gestureGuard.invalidateActiveGestures();
    const nextIdx = (activeIndex + delta + readyQuestions.length) % readyQuestions.length;
    dialogStore.selectQuestion(nodeId, sessionId, readyQuestions[nextIdx].requestId);
  }
</script>

<svelte:window
  onkeyup={(e) => gestureGuard.onKeyUp(e)}
  onblur={() => gestureGuard.onWindowBlur()}
/>

{#if readyQuestions.length > 0}
  <div class="zavod-column-track pt-1.5">
    <div class="zavod-column-shell">
      {#if deferred}
        <div
          data-testid="question-deferred-bar"
          class="mb-[7px] flex flex-wrap items-center justify-between gap-2 rounded-[14px] border border-[#594b2f] bg-[#10100f] px-4 py-2.5 text-[13px]"
        >
          <div class="flex min-w-0 flex-1 items-center gap-2">
            <Icon name="circle-help" size={14} class="shrink-0 text-[#e4bf82]" />
            <span class="font-medium text-[#e4bf82]">
              {readyQuestions.length > 1
                ? `Отложенные вопросы (${readyQuestions.length})`
                : "Отложенный вопрос"}
            </span>
            {#if activeDialog}
              <span class="min-w-0 truncate text-[#c6c4ba] max-[360px]:hidden">
                {extractDialogPrompt(activeDialog)}
              </span>
            {/if}
          </div>
          <Button
            variant="secondary"
            size="xs"
            data-testid="question-restore-btn"
            class="shrink-0 !rounded-[8px] !border-[#3a3c36] !bg-[#222320] !text-[#ecebe6] hover:!bg-[#2c2d29] hover:!text-white {touchBtnClass}"
            onclick={() => dialogStore.setDeferred(nodeId, sessionId, false)}
          >
            Вернуться к вопросу
          </Button>
        </div>
      {:else if activeDialog && activeSpec}
        {@const activeKey = dialogKey(activeDialog.requestId)}
        {@const op = dialogStore.getOperation(nodeId, sessionId, activeDialog.requestId)}
        {@const spec = activeSpec}
        {@const questions = spec.questions}
        {@const showStepNav = !activeIsJsonMode && !spec.secretBlocked && questions.length > 1}
        {@const showDialogNav = readyQuestions.length > 1}
        {@const inlineError =
          formErrorByKey[activeKey] ?? (op?.kind === "failed" ? op.message : null)}
        {@const hasPayload =
          !spec.secretBlocked &&
          typeof activeDialog.payloadJson === "object" &&
          activeDialog.payloadJson !== null &&
          Object.keys(activeDialog.payloadJson).length > 0}
        <section
          bind:this={dockEl}
          tabindex="-1"
          aria-label="Вопрос исполнителя"
          data-testid="question-dock"
          data-dialog-id={activeDialog.requestId}
          class="zavod-request-card mb-[7px] rounded-[14px] border border-[#594b2f] bg-[#10100f] p-4 text-[#ecebe6] transition-colors focus-within:border-[#8c7240] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#eabd78] focus-visible:outline-offset-1"
        >
          <div
            class="flex flex-wrap items-center justify-between gap-x-2 gap-y-1 pb-1.5 text-[12px] text-[#999992]"
          >
            <div class="flex min-w-0 flex-wrap items-center gap-1.5">
              {#if showStepNav}
                <span
                  data-testid="question-series-counter"
                  class="inline-flex shrink-0 items-center whitespace-nowrap rounded-[7px] border border-[#594b2f] bg-[#1d1c18] px-2 py-0.5 text-[12px] font-medium tabular-nums text-[#e4bf82]"
                >
                  <span class="mr-1 max-[360px]:hidden">Вопрос</span>
                  {effectiveStep + 1} из {questions.length}
                </span>
                <div class="inline-flex shrink-0 items-center gap-0.5">
                  <button
                    type="button"
                    data-testid="question-step-prev"
                    aria-label={showDialogNav ? "Предыдущий шаг" : "Предыдущий вопрос"}
                    onclick={() => stepWithinDialog(-1, questions.length)}
                    class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-left" size={14} />
                  </button>
                  <button
                    type="button"
                    data-testid="question-step-next"
                    aria-label={showDialogNav ? "Следующий шаг" : "Следующий вопрос"}
                    onclick={() => stepWithinDialog(1, questions.length)}
                    class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-right" size={14} />
                  </button>
                </div>
                {#if showDialogNav}
                  <div class="inline-flex shrink-0 items-center gap-0.5 border-l border-[#3a3c36] pl-1.5">
                    <span
                      data-testid="question-dialog-counter"
                      class="whitespace-nowrap text-[11px] tabular-nums text-[#999992]"
                    >
                      Запрос {activeIndex + 1}/{readyQuestions.length}
                    </span>
                    <button
                      type="button"
                      aria-label="Предыдущий вопрос"
                      onclick={() => stepDialog(-1)}
                      class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-left" size={14} />
                    </button>
                    <button
                      type="button"
                      aria-label="Следующий вопрос"
                      onclick={() => stepDialog(1)}
                      class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-right" size={14} />
                    </button>
                  </div>
                {/if}
              {:else if showDialogNav}
                <span
                  data-testid="question-series-counter"
                  class="inline-flex shrink-0 items-center whitespace-nowrap rounded-[7px] border border-[#594b2f] bg-[#1d1c18] px-2 py-0.5 text-[12px] font-medium tabular-nums text-[#e4bf82]"
                >
                  <span class="mr-1 max-[360px]:hidden">Вопрос</span>
                  {activeIndex + 1} из {readyQuestions.length}
                </span>
                <div class="inline-flex shrink-0 items-center gap-0.5">
                  <button
                    type="button"
                    aria-label="Предыдущий вопрос"
                    onclick={() => stepDialog(-1)}
                    class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-left" size={14} />
                  </button>
                  <button
                    type="button"
                    aria-label="Следующий вопрос"
                    onclick={() => stepDialog(1)}
                    class="inline-flex shrink-0 items-center justify-center rounded-[7px] p-1 text-[#c6c4ba] hover:bg-[#222320] hover:text-white focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {arrowBtnClass}"
                  >
                    <Icon name="chevron-right" size={14} />
                  </button>
                </div>
              {:else}
                <span class="text-[12px] font-medium text-[#e4bf82]">
                  Вопрос агента
                </span>
              {/if}
            </div>

            <div class="flex flex-wrap items-center gap-1">
              {#if noticeCount > 0 && onJumpToNotices}
                <button
                  type="button"
                  data-testid="question-notices-jump-btn"
                  aria-label={`Перейти к уведомлениям (${noticeCount})`}
                  onclick={onJumpToNotices}
                  class="inline-flex shrink-0 items-center gap-1 rounded-[7px] border border-status-uncertain/45 bg-status-uncertain-soft px-2 py-0.5 text-[12px] font-medium text-status-uncertain transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {touchBtnClass}"
                >
                  <Icon name="triangle-alert" size={12} class="shrink-0" />
                  <span>Уведомления</span>
                  <span class="tabular-nums">({noticeCount})</span>
                </button>
              {/if}
              {#if !spec.secretBlocked && questions.length > 0}
                <button
                  type="button"
                  data-testid="question-mode-toggle-btn"
                  aria-pressed={activeIsJsonMode}
                  aria-label={activeIsJsonMode
                    ? "Вернуться к форме ответа"
                    : "Переключиться на ответ в JSON"}
                  onclick={() => toggleJsonMode(activeDialog, spec.secretBlocked)}
                  class="shrink-0 rounded-[7px] px-1.5 py-0.5 font-mono text-[11px] text-text-muted transition-colors hover:bg-[#222320] hover:text-[#ecebe6] focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {touchBtnClass}"
                >
                  {activeIsJsonMode ? "Форма" : "Ввод JSON"}
                </button>
              {/if}
              {#if !spec.secretBlocked && spec.answerFormat === "mcp_elicitation"}
                <button
                  type="button"
                  data-testid="question-cancel-btn"
                  disabled={!canWrite}
                  onclick={(e) =>
                    submitElicitationCancel(activeDialog, activeIsJsonMode, effectiveStep, e)}
                  class="shrink-0 rounded-[7px] px-2 py-0.5 text-[12px] font-normal text-text-muted transition-colors hover:bg-[#222320] hover:text-[#ecebe6] focus-visible:outline-2 focus-visible:outline-[#eabd78] disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {touchBtnClass}"
                >
                  Отмена
                </button>
              {/if}
              <button
                type="button"
                data-testid="question-defer-btn"
                onclick={() => dialogStore.setDeferred(nodeId, sessionId, true)}
                class="shrink-0 rounded-[7px] px-2 py-0.5 text-[12px] font-normal text-text-muted transition-colors hover:bg-[#222320] hover:text-[#ecebe6] focus-visible:outline-2 focus-visible:outline-[#eabd78] cursor-pointer {touchBtnClass}"
              >
                Позже
              </button>
            </div>
          </div>

          <div data-testid="question-dock-body">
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
            {:else if activeIsJsonMode}
              {#key activeAddressKey}
                <div class="space-y-2">
                  <p class="text-[13px] text-text-primary">
                    {extractDialogPrompt(activeDialog)}
                  </p>
                  {#if questions.length > 0}
                    <p class="text-[11px] text-text-secondary">
                      Режим JSON — будет отправлен этот объект вместо формы.
                    </p>
                  {/if}
                  <textarea
                    autocomplete="off"
                    rows={questions.length > 0 ? 3 : 2}
                    aria-label="JSON-ответ"
                    value={activeEdit?.rawText ?? buildInitialRawJson(activeDialog, spec)}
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
                    class="w-full rounded-[8px] border border-[#3a3c36] bg-[#1d1e1a] p-[8px] font-mono text-xs text-[#ecebe6] focus:border-[#8c7240] focus:outline-none focus-visible:outline-2 focus-visible:outline-[#eabd78]"
                  ></textarea>
                </div>
              {/key}
            {:else if activeQuestion}
              {#key activeAddressKey}
                <QuestionFieldForm
                  dialog={activeDialog}
                  question={activeQuestion}
                  draft={getQuestionDraft(activeDialog.requestId, activeQuestion.id)}
                  submitLabel={nextStepLabel}
                  {canWrite}
                  {isPhone}
                  {touchBtnClass}
                  onUpdateDraft={(patch) =>
                    updateDraft(activeDialog, questions, activeQuestion.id, patch)}
                  onChooseSingleOption={(label, e) =>
                    chooseSingleOption(activeDialog, spec, effectiveStep, activeQuestion, label, e)}
                  onSubmitCustomOther={(e) =>
                    submitCustomOther(activeDialog, spec, effectiveStep, activeQuestion, e)}
                  onAdvanceOrSubmit={(e) =>
                    advanceOrSubmitStep(activeDialog, spec, effectiveStep, e)}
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

            {#if !spec.secretBlocked && (activeIsJsonMode || (questions.length > 0 && !activeIsSingleChoice))}
              {#key activeAddressKey}
                <div class={isPhone ? "mt-2.5" : "mt-3"}>
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    data-testid="question-submit-btn"
                    class="!rounded-[8px] !border-[#3a3c36] !bg-[#222320] !px-3.5 !py-1.5 !font-normal !text-[#ecebe6] hover:!bg-[#2c2d29] hover:!text-white {touchBtnClass}"
                    disabled={!canWrite}
                    onclick={(e) =>
                      activeIsJsonMode
                        ? submitRawAnswer(activeDialog, spec, e)
                        : advanceOrSubmitStep(activeDialog, spec, effectiveStep, e)}
                  >
                    {activeIsJsonMode && questions.length > 0 ? "Отправить JSON" : nextStepLabel}
                  </Button>
                </div>
              {/key}
            {/if}

            {#if hasPayload}
              {#key activeKey}
                <details
                  data-testid="question-payload-details"
                  class={isPhone ? "mt-1.5" : "mt-2"}
                >
                  <summary
                    class="cursor-pointer select-none rounded text-[11px] text-text-muted/75 hover:text-text-secondary focus-visible:outline-2 focus-visible:outline-[#eabd78] {payloadSummaryClass}"
                  >
                    Исходные данные
                  </summary>
                  <pre
                    data-testid="question-payload-json"
                    class="mt-1.5 max-h-36 overflow-auto rounded-[8px] border border-[rgba(240,236,224,0.07)] bg-[#141413] p-[9px] font-mono text-[11px] leading-relaxed text-[#c6c4ba]"
                  >{formatJsonSafe(activeDialog.payloadJson)}</pre>
                </details>
              {/key}
            {/if}
          </div>
        </section>
      {/if}
    </div>
  </div>
{/if}
