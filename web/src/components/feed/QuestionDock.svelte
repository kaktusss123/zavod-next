<script lang="ts">
  import { onDestroy, tick, untrack } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import { formatUserInputAnswerSummary } from "../../lib/dialogAnswers.js";
  import { makeDialogKey } from "../../lib/dialogReconciliation.js";
  import {
    buildUserInputAnswer,
    getOwnRecordValue,
    hasSecretUserInputQuestion,
    inspectUserInputDialog,
    isUserInputSecretBlocked,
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
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import QuestionFieldForm from "./QuestionFieldForm.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    readyQuestions: readonly Dialog[];
    messageInput: HTMLTextAreaElement | null;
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
    messageInput,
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
  const nextStepLabel = $derived.by(() => {
    if (!activeSpec || activeSpec.questions.length <= 1) return "Ответить";
    const draft = activeEdit?.userInputDraft ?? {};
    return findNextUnansweredStep(activeSpec.questions, draft, effectiveStep) >= 0
      ? "Далее"
      : "Ответить";
  });
  const activeSkipKind = $derived.by<"cancel" | "next_step" | null>(() => {
    if (!activeSpec || activeSpec.secretBlocked) return null;
    if (activeSpec.answerFormat === "mcp_elicitation") return "cancel";
    if (
      activeSpec.questions.length > 1 &&
      effectiveStep < activeSpec.questions.length - 1
    ) {
      return "next_step";
    }
    return null;
  });
  const activeAddressKey = $derived(
    activeDialog && !deferred
      ? addressFor(activeDialog.requestId, effectiveStep)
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
  function dialogKey(requestId: string): string {
    return makeDialogKey(nodeId, sessionId, requestId);
  }

  function addressFor(requestId: string, step: number): string {
    return `${dialogKey(requestId)}:form:${step}`;
  }

  function guardStepId(requestId: string, step: number): string {
    return `${requestId}:${step}`;
  }

  let savedSelection: { address: string; start: number; end: number } | null = null;

  async function foldQuestion(): Promise<void> {
    const key = sessionKey;
    const field = dockEl?.querySelector("textarea");
    savedSelection = field && activeAddressKey
      ? { address: activeAddressKey, start: field.selectionStart, end: field.selectionEnd }
      : null;
    gestureGuard.invalidateActiveGestures();
    dialogStore.setDeferred(nodeId, sessionId, true);
    await tick();
    if (key === sessionKey && !isPhone && messageInput?.isConnected && !messageInput.closest("[hidden]")) {
      restoreFocusWithoutTooltip(messageInput);
    }
  }

  async function reopenQuestion(): Promise<void> {
    const key = activeDialogKey;
    dialogStore.setDeferred(nodeId, sessionId, false);
    await tick();
    if (key !== activeDialogKey || !dockEl) return;
    const field = dockEl.querySelector("textarea");
    if (field && savedSelection?.address === activeAddressKey) {
      field.setSelectionRange(savedSelection.start, savedSelection.end);
    }
    const resume = field && !field.disabled && (!activeQuestion?.options.length || field.value);
    restoreFocusWithoutTooltip(resume && !isPhone ? field : dockEl);
    dockEl.scrollIntoView?.({ block: "nearest" });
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
    event?: MouseEvent,
  ): void {
    if (!canWrite || question.isSecret || isUserInputSecretBlocked(dialog)) return;
    const fromGuardId = guardStepId(dialog.requestId, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, step),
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
    const fromGuardId = guardStepId(dialog.requestId, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, step),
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
    const fromGuardId = guardStepId(dialog.requestId, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, step),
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

  function submitElicitationCancel(
    dialog: Dialog,
    step: number,
    event: MouseEvent,
  ): void {
    if (!canWrite) return;
    const fromGuardId = guardStepId(dialog.requestId, step);
    const guard = gestureGuard.authorizeSubmit(
      addressFor(dialog.requestId, step),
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

  function isEditableElement(target: EventTarget | null): boolean {
    if (!(target instanceof HTMLElement)) return false;
    return (
      target instanceof HTMLInputElement ||
      target instanceof HTMLTextAreaElement ||
      target instanceof HTMLSelectElement ||
      target.isContentEditable
    );
  }

  function hasBlockingOverlayOrSurface(includePermissions = true): boolean {
    if (typeof document === "undefined") return false;
    const blockingSelectors = [
      '[data-popover-content]',
      '[role="dialog"]',
      '[role="alertdialog"]',
      'dialog[open]:not([aria-modal="false"])',
      '[role="menu"]',
      ...(includePermissions ? ['[data-testid="permission-dock"]', '[data-testid="permission-gate-bar"]'] : []),
    ].join(", ");
    for (const el of document.querySelectorAll(blockingSelectors)) {
      if (
        el.hasAttribute("hidden") ||
        el.getAttribute("aria-hidden") === "true" ||
        el.closest('[hidden], [aria-hidden="true"], [inert]')
      ) {
        continue;
      }
      return true;
    }
    return false;
  }

  function handleWindowKeydown(event: KeyboardEvent): void {
    if (event.key === "Escape") {
      if (!dockEl || event.defaultPrevented || event.isComposing || event.keyCode === 229 || event.repeat) return;
      const focused = dockEl.contains(document.activeElement);
      if (!focused && document.activeElement !== document.body) return;
      // A neighboring permission prompt only takes precedence over global shortcuts.
      if (!hasBlockingOverlayOrSurface(!focused)) {
        event.preventDefault();
        void foldQuestion();
      }
      return;
    }
    if (
      deferred ||
      !canWrite ||
      !activeDialog ||
      !activeSpec ||
      activeSpec.secretBlocked ||
      !activeQuestion ||
      activeQuestion.options.length === 0
    ) {
      return;
    }
    if (
      event.defaultPrevented ||
      event.isComposing ||
      event.keyCode === 229 ||
      event.repeat ||
      event.metaKey ||
      event.ctrlKey ||
      event.altKey
    ) {
      return;
    }
    if (
      isEditableElement(event.target) ||
      isEditableElement(typeof document !== "undefined" ? document.activeElement : null)
    ) {
      return;
    }
    if (hasBlockingOverlayOrSurface()) {
      return;
    }
    if (event.key < "1" || event.key > "9") return;
    const idx = Number.parseInt(event.key, 10) - 1;
    const opt = activeQuestion.options[idx];
    if (!opt) return;
    event.preventDefault();
    if (!activeQuestion.multiSelect) {
      chooseSingleOption(activeDialog, activeSpec, effectiveStep, activeQuestion, opt.label);
      return;
    }
    const draft = getQuestionDraft(activeDialog.requestId, activeQuestion.id);
    const current = draft.selectedValues ?? [];
    const next = current.includes(opt.label)
      ? current.filter((label) => label !== opt.label)
      : [...current, opt.label];
    const ordered = activeQuestion.options
      .map((item) => item.label)
      .filter((label) => next.includes(label));
    updateDraft(activeDialog, activeSpec.questions, activeQuestion.id, {
      selectedValues: ordered,
    });
  }
</script>

<svelte:window
  onkeydown={handleWindowKeydown}
  onkeyup={(e) => gestureGuard.onKeyUp(e)}
  onblur={() => gestureGuard.onWindowBlur()}
/>

{#if readyQuestions.length > 0}
  <div class="zavod-column-track pt-1.5" class:question-folded={deferred}>
    <div class="zavod-column-shell">
      {#if deferred}
        <div data-testid="question-deferred-bar">
          <button
            type="button"
            data-testid="question-restore-btn"
            aria-expanded="false"
            onclick={reopenQuestion}
            class="question-restore flex min-h-11 w-full cursor-pointer items-center gap-3 rounded-composer border border-status-warning-border bg-bg-surface px-4 py-2 text-left text-sm font-medium text-text-primary hover:bg-bg-elevated focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-focus-ring"
          >
            <Icon name="circle-help" size={17} class="text-status-warning-text" />
            <span class="sr-only">Развернуть вопрос</span>
            <span class="min-w-0 flex-1 truncate">
              {activeSpec?.secretBlocked ? "Требуется защищённый ввод" : activeQuestion?.question || "Вопрос агента"}
            </span>
            {#if readyQuestions.length > 1}
              <span class="text-xs tabular-nums text-text-secondary">{activeIndex + 1} из {readyQuestions.length}</span>
            {/if}
            <Icon name="chevron-up" size={18} class="text-status-warning-text" />
          </button>
        </div>
      {:else if activeDialog && activeSpec}
        {@const activeKey = dialogKey(activeDialog.requestId)}
        {@const op = dialogStore.getOperation(nodeId, sessionId, activeDialog.requestId)}
        {@const spec = activeSpec}
        {@const questions = spec.questions}
        {@const showStepNav = !spec.secretBlocked && questions.length > 1}
        {@const showDialogNav = readyQuestions.length > 1}
        {@const inlineError =
          formErrorByKey[activeKey] ?? (op?.kind === "failed" ? op.message : null)}
        <section
          bind:this={dockEl}
          tabindex="-1"
          aria-label="Вопрос исполнителя"
          data-testid="question-dock"
          data-question-form
          data-dialog-id={activeDialog.requestId}
          class="zavod-request-card rounded-composer border border-status-warning-border bg-bg-surface px-2 pt-2 pb-2 text-text-primary shadow-card focus-within:border-status-warning/65 focus:outline-none"
        >
          <div data-testid="question-dock-body">
            <div class="relative flex min-h-11 flex-wrap items-center justify-between gap-x-2 gap-y-1 pr-12 pl-2.5 pb-1">
              <div class="flex min-w-0 flex-1 basis-[12rem] items-start gap-3 py-1.5">
                <Icon name="circle-help" size={18} class="mx-0.5 mt-0.5 text-status-warning-text/85" />
                <div class="min-w-0 flex-1 [overflow-wrap:anywhere]" aria-live="polite">
                  {#if !spec.secretBlocked && activeQuestion?.header && activeQuestion.header !== activeQuestion.question}
                    <p class="text-xs font-medium text-status-warning-text">{activeQuestion.header}</p>
                  {/if}
                  <p class="text-base leading-snug font-semibold text-text-primary">
                    {spec.secretBlocked ? "Вопрос агента" : activeQuestion?.question || "Вопрос агента"}
                  </p>
                </div>
              </div>

              <div class="ml-auto flex max-w-full flex-wrap items-center justify-end gap-1">
                {#if noticeCount > 0 && onJumpToNotices}
                  <button
                    type="button"
                    data-testid="question-notices-jump-btn"
                    aria-label={`Перейти к уведомлениям (${noticeCount})`}
                    onclick={onJumpToNotices}
                    class="inline-flex shrink-0 items-center gap-1 rounded-full border border-status-uncertain/45 bg-status-uncertain-soft px-2 py-0.5 text-xs font-medium text-status-uncertain transition-opacity hover:opacity-90 focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {touchBtnClass}"
                  >
                    <Icon name="triangle-alert" size={12} class="shrink-0" />
                    <span>Уведомления</span>
                    <span class="tabular-nums">({noticeCount})</span>
                  </button>
                {/if}

                {#if showStepNav}
                  <div class="inline-flex shrink-0 items-center gap-0.5 text-text-secondary">
                    <button
                      type="button"
                      data-testid="question-step-prev"
                      aria-label={showDialogNav ? "Предыдущий шаг" : "Предыдущий вопрос"}
                      onclick={() => stepWithinDialog(-1, questions.length)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-left" size={14} />
                    </button>
                    <span
                      data-testid="question-series-counter"
                      class="whitespace-nowrap px-1 text-xs tabular-nums text-text-secondary"
                    >
                      {effectiveStep + 1} из {questions.length}
                    </span>
                    <button
                      type="button"
                      data-testid="question-step-next"
                      aria-label={showDialogNav ? "Следующий шаг" : "Следующий вопрос"}
                      onclick={() => stepWithinDialog(1, questions.length)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-right" size={14} />
                    </button>
                  </div>
                  {#if showDialogNav}
                    <div class="inline-flex shrink-0 items-center gap-0.5 border-l border-border-default pl-1.5">
                      <button
                        type="button"
                        aria-label="Предыдущий вопрос"
                        onclick={() => stepDialog(-1)}
                        class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                      >
                        <Icon name="chevron-left" size={14} />
                      </button>
                      <span
                        data-testid="question-dialog-counter"
                        class="whitespace-nowrap px-0.5 text-[0.6875rem] tabular-nums text-text-muted"
                      >
                        Запрос {activeIndex + 1}/{readyQuestions.length}
                      </span>
                      <button
                        type="button"
                        aria-label="Следующий вопрос"
                        onclick={() => stepDialog(1)}
                        class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                      >
                        <Icon name="chevron-right" size={14} />
                      </button>
                    </div>
                  {/if}
                {:else if showDialogNav}
                  <div class="inline-flex shrink-0 items-center gap-0.5 text-text-secondary">
                    <button
                      type="button"
                      aria-label="Предыдущий вопрос"
                      onclick={() => stepDialog(-1)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-left" size={14} />
                    </button>
                    <span
                      data-testid="question-series-counter"
                      class="whitespace-nowrap px-1 text-xs tabular-nums text-text-secondary"
                    >
                      {activeIndex + 1} из {readyQuestions.length}
                    </span>
                    <button
                      type="button"
                      aria-label="Следующий вопрос"
                      onclick={() => stepDialog(1)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {arrowBtnClass}"
                    >
                      <Icon name="chevron-right" size={14} />
                    </button>
                  </div>
                {/if}

                <button
                  type="button"
                  data-testid="question-defer-btn"
                  aria-label="Свернуть вопрос"
                  aria-expanded="true"
                  aria-keyshortcuts="Escape"
                  onclick={foldQuestion}
                  class="absolute top-0 right-0 inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                    ? 'h-11 w-11 min-h-[44px] min-w-[44px]'
                    : 'h-10 w-10 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11 [@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]'}"
                >
                  <Icon name="chevron-down" size={18} />
                </button>
              </div>
            </div>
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
                    <p class="text-[0.6875rem] text-text-primary">
                      Отправка секретных ответов в открытом виде отключена.
                    </p>
                  </div>
                </div>
                {#if questions.length > 0}
                  <ul class="space-y-0.5 pl-5 text-[0.6875rem] text-text-secondary">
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
            {:else if activeQuestion}
              {#key activeAddressKey}
                <QuestionFieldForm
                  dialog={activeDialog}
                  question={activeQuestion}
                  draft={getQuestionDraft(activeDialog.requestId, activeQuestion.id)}
                  submitLabel={nextStepLabel}
                  skipKind={activeSkipKind}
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
                  onSkip={(e) => {
                    if (activeSkipKind === "cancel") {
                      submitElicitationCancel(activeDialog, effectiveStep, e);
                    } else if (activeSkipKind === "next_step") {
                      stepWithinDialog(1, questions.length);
                    }
                  }}
                />
              {/key}
            {:else}
              <p role="alert" class="px-2.5 py-2 text-sm text-text-secondary">
                Агент не передал поля для ответа. Сверните вопрос, чтобы вернуться к сообщению.
              </p>
              {#if spec.answerFormat === "mcp_elicitation"}
                <button
                  type="button"
                  data-testid="question-cancel-btn"
                  disabled={!canWrite}
                  onclick={(e) => submitElicitationCancel(activeDialog, effectiveStep, e)}
                  class="rounded-full border border-border-default px-3 py-2 text-sm {touchBtnClass}"
                >Пропустить</button>
              {/if}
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
        </section>
      {/if}
    </div>
  </div>
{/if}

<style>
  .zavod-request-card:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }
</style>
