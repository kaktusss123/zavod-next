<script lang="ts">
  import { onDestroy } from "svelte";
  import { makeDialogKey } from "../../lib/dialogReconciliation.js";
  import { QuestionGestureGuard } from "../../lib/questionGestureGuard.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import type {
    ClarificationResult,
    InputMode,
  } from "../../lib/sessionSubmission.js";
  import type { ClarificationTarget } from "../../lib/steerTarget.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    requestId: string;
    text: string;
    lastResult: ClarificationResult | null;
    resendLocked: boolean;
    dialogStore: DialogStore;
    composer: ComposerStore;
    canWrite: boolean;
    clarificationTarget: ClarificationTarget;
    touchBtnClass: string;
  }

  let {
    nodeId,
    sessionId,
    requestId,
    text,
    lastResult,
    resendLocked,
    dialogStore,
    composer,
    canWrite,
    clarificationTarget,
    touchBtnClass,
  }: Props = $props();

  const MODE_LABEL: Readonly<Record<InputMode, string>> = {
    steer: "Уточнение текущего хода",
    queue: "Постановка в очередь",
    send: "Новый ход",
  };

  interface StatusView {
    readonly role: "status" | "alert";
    readonly outcome: string;
    readonly mode: InputMode;
    readonly toneClass: string;
    readonly text: string;
  }

  const gestureGuard = new QuestionGestureGuard();

  const sessionDraft = $derived(composer.getDraft(nodeId, sessionId));
  const hasBlockingRecovered = $derived(
    composer.hasBlockingRecoveredInputs(nodeId, sessionId),
  );
  const pendingForThis = $derived(
    sessionDraft.pendingSubmission?.dialogRequestId === requestId
      ? sessionDraft.pendingSubmission
      : null,
  );
  const canRetry = $derived(
    Boolean(
      pendingForThis &&
        !sessionDraft.submitting &&
        !sessionDraft.ownerUncertain &&
        !sessionDraft.awaitingSync &&
        (sessionDraft.outcomeUncertain ||
          sessionDraft.errorCode === "node_offline"),
    ),
  );
  const blockedByOtherSubmission = $derived(
    Boolean(
      sessionDraft.submitting ||
        hasBlockingRecovered ||
        (sessionDraft.pendingSubmission !== null && !pendingForThis),
    ),
  );
  const sendButtonLabel = $derived(
    clarificationTarget.kind === "steer"
      ? "Уточнить текущий ход"
      : clarificationTarget.kind === "queue_only"
        ? "Уточнение в очередь"
        : "Отправить новым ходом",
  );
  const targetTurnId = $derived(
    clarificationTarget.kind === "steer"
      ? clarificationTarget.expectedTurnId
      : clarificationTarget.kind === "queue_only"
        ? (clarificationTarget.activeTurnId ?? "")
        : "",
  );
  const addressKey = $derived(
    `${makeDialogKey(nodeId, sessionId, requestId)}\u0000${clarificationTarget.kind}\u0000${targetTurnId}\u0000${pendingForThis?.commandId ?? ""}`,
  );

  function formatSettledStatus(result: ClarificationResult): StatusView {
    if (result.kind === "queued") {
      return {
        role: "status",
        outcome: "queued",
        mode: result.mode,
        toneClass: "text-text-secondary",
        text: "Предыдущее уточнение поставлено в очередь.",
      };
    }
    if (result.kind === "accepted") {
      return {
        role: "status",
        outcome: "accepted",
        mode: result.mode,
        toneClass: "text-text-secondary",
        text: "Предыдущее уточнение записано у владельца. Итог доставки смотрите в ленте.",
      };
    }
    return {
      role: "alert",
      outcome: result.kind,
      mode: result.mode,
      toneClass: "text-status-danger",
      text: `${MODE_LABEL[result.mode]}. ${result.message}`,
    };
  }

  const statusView = $derived.by<StatusView | null>(() => {
    if (pendingForThis) {
      const mode = pendingForThis.mode;
      if (sessionDraft.submitting) {
        return {
          role: "status",
          outcome: "submitting",
          mode,
          toneClass: "text-text-secondary",
          text:
            mode === "steer"
              ? "Отправляем уточнение в текущий ход…"
              : mode === "queue"
                ? "Ставим уточнение в очередь…"
                : "Отправляем уточнение новым ходом…",
        };
      }
      if (sessionDraft.ownerUncertain) {
        return {
          role: "alert",
          outcome: "owner_uncertain",
          mode,
          toneClass: "text-status-uncertain",
          text: `${MODE_LABEL[mode]}. Исход у владельца неизвестен, сверьте в панели отправки.`,
        };
      }
      if (sessionDraft.awaitingSync) {
        return {
          role: "status",
          outcome: "awaiting_sync",
          mode,
          toneClass: "text-text-secondary",
          text: `${MODE_LABEL[mode]}. Приём подтверждён квитанцией, ждём обновления истории.`,
        };
      }
      if (sessionDraft.outcomeUncertain || sessionDraft.error) {
        return {
          role: "alert",
          outcome: sessionDraft.outcomeUncertain
            ? "network_uncertain"
            : "node_offline",
          mode,
          toneClass: "text-status-uncertain",
          text: `${MODE_LABEL[mode]}. ${
            sessionDraft.error ??
            "Ответ потерян до подтверждения, повторите тем же ключом или сверьте в панели отправки."
          }`,
        };
      }
    }
    return lastResult ? formatSettledStatus(lastResult) : null;
  });

  $effect(() => {
    gestureGuard.syncAddress(addressKey);
  });

  onDestroy(() => {
    gestureGuard.dispose();
  });

  function authorizeGesture(event: MouseEvent): boolean {
    const guard = gestureGuard.authorizeSubmit(
      addressKey,
      requestId,
      sessionAddressKey(nodeId, sessionId),
      event,
    );
    if (!guard.allowed) return false;
    gestureGuard.invalidateActiveGestures();
    return true;
  }

  function sendClarification(event: MouseEvent): void {
    if (!canWrite || resendLocked || !text.trim()) return;
    if (!authorizeGesture(event)) return;
    const mode: InputMode =
      clarificationTarget.kind === "steer"
        ? "steer"
        : clarificationTarget.kind === "queue_only"
          ? "queue"
          : "send";
    void composer.submitClarification(nodeId, sessionId, text, {
      mode,
      expectedTurnId:
        clarificationTarget.kind === "steer"
          ? clarificationTarget.expectedTurnId
          : undefined,
      dialogRequestId: requestId,
    });
  }

  function retryClarification(event: MouseEvent): void {
    if (!canWrite || !pendingForThis) return;
    if (!authorizeGesture(event)) return;
    void composer.retryInput(nodeId, sessionId);
  }
</script>

<svelte:window
  onkeyup={(e) => gestureGuard.onKeyUp(e)}
  onblur={() => gestureGuard.onWindowBlur()}
/>

<div
  onpointerdowncapture={(e) => gestureGuard.onPointerDown(e)}
  onkeydowncapture={(e) => {
    if (e.target instanceof HTMLTextAreaElement) return;
    gestureGuard.onKeyDown(e);
  }}
  class="space-y-1.5 border-t border-status-uncertain/25 pt-2 pl-5"
>
  <label
    for={`q-clarify-${requestId}`}
    class="block text-[11px] font-medium text-text-primary"
  >
    Отдельное уточнение (не меняет основной черновик и вложения)
  </label>
  <textarea
    autocomplete="off"
    id={`q-clarify-${requestId}`}
    rows="2"
    data-testid="question-clarification-input"
    aria-label="Уточнение по вопросу"
    value={text}
    disabled={!canWrite}
    oninput={(e) =>
      dialogStore.setClarificationText(
        nodeId,
        sessionId,
        requestId,
        e.currentTarget.value,
      )}
    placeholder="Напишите уточнение для исполнителя…"
    class="w-full resize-none rounded-lg border border-border-default bg-bg-field px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-secondary/80 focus:border-focus-ring focus:outline-none focus-visible:outline-2 focus-visible:outline-focus-ring"
  ></textarea>

  {#if clarificationTarget.kind === "queue_only"}
    <p
      data-testid="question-clarification-target"
      data-clarification-mode="queue"
      class="text-[11px] text-status-warning"
    >
      {clarificationTarget.reason}.
    </p>
  {/if}

  {#if statusView}
    <p
      role={statusView.role}
      data-testid="question-clarification-status"
      data-outcome={statusView.outcome}
      data-mode={statusView.mode}
      class="text-[11px] {statusView.toneClass}"
    >
      {statusView.text}
    </p>
  {/if}

  {#if resendLocked && !pendingForThis}
    <p
      role="status"
      data-testid="question-clarification-duplicate-guard"
      class="text-[11px] text-status-warning"
    >
      Текст уже отправлялся. Проверьте ленту перед новой попыткой.
    </p>
  {/if}

  <div class="flex flex-wrap items-center gap-1.5">
    {#if canRetry}
      <Button
        variant="warning"
        size="xs"
        data-testid="question-clarification-retry-btn"
        class={touchBtnClass}
        disabled={!canWrite ||
          sessionDraft.submitting ||
          sessionDraft.reconcilingPending}
        onclick={retryClarification}
      >
        <Icon name="rotate-ccw" size={12} />
        Повторить прежний текст (тот же ключ)
      </Button>
    {/if}
    {#if resendLocked && !pendingForThis}
      <Button
        variant="ghost"
        size="xs"
        data-testid="question-clarification-prepare-new-btn"
        class={touchBtnClass}
        disabled={!canWrite}
        onclick={() =>
          dialogStore.unlockClarificationResend(nodeId, sessionId, requestId)}
      >
        Подготовить новую отправку
      </Button>
    {/if}
    <Button
      variant="secondary"
      size="xs"
      data-testid="question-clarification-send-btn"
      class={touchBtnClass}
      disabled={!canWrite ||
        blockedByOtherSubmission ||
        Boolean(pendingForThis) ||
        resendLocked ||
        !text.trim()}
      onclick={sendClarification}
    >
      {sendButtonLabel}
    </Button>
  </div>
</div>
