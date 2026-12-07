<script lang="ts">
  import {
    AlertTriangle,
    Check,
    MessageSquareWarning,
    RotateCcw,
    Send,
    ShieldCheck,
    X,
  } from "lucide-svelte";
  import type { Dialog } from "../../gen/client.js";
  import { isAddressedQuestionDialog } from "../../lib/dialogAnswers.js";
  import {
    isDialogOperationInFlightOrSettled,
    makeDialogKey,
  } from "../../lib/dialogReconciliation.js";
  import {
    buildConfirmAnswer,
    buildDefaultRawDialogAnswer,
    buildPermissionsAnswer,
    classifyDialog,
    extractConfirmDecisions,
    extractDialogPrompt,
    extractPermissionsRequest,
    isUserInputSecretBlocked,
    parseRawDialogAnswer,
    type ConfirmDecisionValue,
    type PermissionsDecisionAction,
  } from "../../lib/dialogs.js";
  import { inspectMCPElicitation } from "../../lib/mcp-elicitation.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { InputMode } from "../../lib/sessionSubmission.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import MCPElicitationForm from "./MCPElicitationForm.svelte";
  import QuestionDock from "./QuestionDock.svelte";
  import QuestionNotices, {
    type QuestionNoticeItem,
    type RecoveredDialogNoticeItem,
  } from "./QuestionNotices.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    dialogs: readonly Dialog[];
    allDialogs?: readonly Dialog[];
    composer: ComposerStore;
    dialogStore: DialogStore;
    nodeOnline: boolean;
    writeDisabledReason?: string | null;
    resyncing?: boolean;
    clarificationMode?: InputMode;
    clarificationExpectedTurnId?: string;
    isPhone?: boolean;
    onReconcileSession?: () => void;
  }

  let {
    nodeId,
    sessionId,
    dialogs,
    allDialogs,
    composer,
    dialogStore,
    nodeOnline,
    writeDisabledReason = null,
    resyncing = false,
    clarificationMode = "send",
    clarificationExpectedTurnId,
    isPhone = false,
    onReconcileSession,
  }: Props = $props();

  let rawModeByKey = $state<Record<string, boolean>>({});
  let rawTextByKey = $state<Record<string, string>>({});
  let formErrorByKey = $state<Record<string, string | null>>({});
  let noticesEl = $state<HTMLElement | null>(null);

  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] px-3"
      : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:px-3",
  );
  const allSessionDialogs = $derived(allDialogs ?? dialogs);

  const userInputDialogs = $derived(
    allSessionDialogs.filter((d) => isAddressedQuestionDialog(d)),
  );

  const otherDialogs = $derived(
    dialogs.filter((d) => {
      if (isAddressedQuestionDialog(d)) return false;
      const op = dialogStore.getOperation(nodeId, sessionId, d.requestId);
      return op?.kind !== "accepted" && op?.kind !== "recovered_uncertain";
    }),
  );

  const recoveredDialogNotices = $derived.by<RecoveredDialogNoticeItem[]>(() => {
    const items: RecoveredDialogNoticeItem[] = [];
    for (const entry of dialogStore.getSessionOperations(nodeId, sessionId)) {
      if (entry.operation.kind !== "recovered_uncertain") continue;
      const dialog =
        allSessionDialogs.find((d) => d.requestId === entry.requestId) ?? null;
      items.push({
        requestId: entry.requestId,
        dialog,
        operation: entry.operation,
      });
    }
    return items;
  });

  const readyQuestions = $derived(
    userInputDialogs.filter((d) => {
      if (d.state !== "pending" && d.state !== "failed") return false;
      const op = dialogStore.getOperation(nodeId, sessionId, d.requestId);
      if (isDialogOperationInFlightOrSettled(op) || op?.kind === "closed") {
        return false;
      }
      return true;
    }),
  );

  const activeReadyId = $derived.by(() => {
    if (readyQuestions.length === 0) return null;
    const stored = dialogStore.getActiveQuestionId(nodeId, sessionId);
    if (stored && readyQuestions.some((d) => d.requestId === stored)) {
      return stored;
    }
    return readyQuestions[0].requestId;
  });

  const isDeferred = $derived(dialogStore.isDeferred(nodeId, sessionId));

  const questionNotices = $derived.by<QuestionNoticeItem[]>(() => {
    const items: QuestionNoticeItem[] = [];
    for (const d of userInputDialogs) {
      const op = dialogStore.getOperation(nodeId, sessionId, d.requestId);
      const dismissed = dialogStore.isNoticeDismissed(
        nodeId,
        sessionId,
        d.requestId,
      );
      if (op?.kind === "network_uncertain") {
        items.push({ dialog: d, operation: op, kind: "network_uncertain" });
        continue;
      }
      if (
        (d.state === "uncertain" || op?.kind === "owner_uncertain") &&
        !dismissed
      ) {
        items.push({ dialog: d, operation: op, kind: "owner_uncertain" });
        continue;
      }
      if (
        (d.state === "pending" || d.state === "failed") &&
        op?.kind === "failed" &&
        (isDeferred || d.requestId !== activeReadyId)
      ) {
        items.push({ dialog: d, operation: op, kind: "failed_background" });
        continue;
      }
      if (op?.kind === "closed" && !dismissed) {
        items.push({ dialog: d, operation: op, kind: "closed_unaccepted" });
      }
    }
    return items;
  });

  const noticeCount = $derived(
    questionNotices.length + recoveredDialogNotices.length,
  );

  function revealNoticesStart(): void {
    if (!noticesEl || !noticesEl.isConnected) return;
    noticesEl.scrollIntoView?.({ block: "start" });
    restoreFocusWithoutTooltip(noticesEl);
  }

  async function submitPermissions(
    dialog: Dialog,
    requestedPermissions: Record<string, unknown>,
    action: PermissionsDecisionAction,
  ): Promise<void> {
    if (!nodeOnline) return;
    const key = makeDialogKey(nodeId, sessionId, dialog.requestId);
    formErrorByKey = { ...formErrorByKey, [key]: null };
    const answer = buildPermissionsAnswer(requestedPermissions, action);
    await dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer,
      { streamId: dialog.streamId },
    );
  }

  async function submitConfirm(
    dialog: Dialog,
    decision: ConfirmDecisionValue,
  ): Promise<void> {
    if (!nodeOnline) return;
    const key = makeDialogKey(nodeId, sessionId, dialog.requestId);
    formErrorByKey = { ...formErrorByKey, [key]: null };
    const answer = buildConfirmAnswer(decision);
    await dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer,
      { streamId: dialog.streamId },
    );
  }

  async function submitRawJson(dialog: Dialog): Promise<void> {
    if (!nodeOnline || isUserInputSecretBlocked(dialog)) return;
    const reqId = dialog.requestId;
    const key = makeDialogKey(nodeId, sessionId, reqId);
    const raw =
      rawTextByKey[key] ??
      formatJsonSafe(buildDefaultRawDialogAnswer(dialog));
    const parsed = parseRawDialogAnswer(raw);
    if (!parsed.ok) {
      formErrorByKey = { ...formErrorByKey, [key]: parsed.error };
      return;
    }
    formErrorByKey = { ...formErrorByKey, [key]: null };
    await dialogStore.submitDialogAnswer(nodeId, sessionId, reqId, parsed.value, {
      streamId: dialog.streamId,
    });
  }

  function toggleRawMode(dialog: Dialog): void {
    if (isUserInputSecretBlocked(dialog)) return;
    const reqId = dialog.requestId;
    const key = makeDialogKey(nodeId, sessionId, reqId);
    const next = !rawModeByKey[key];
    rawModeByKey = { ...rawModeByKey, [key]: next };
    formErrorByKey = { ...formErrorByKey, [key]: null };
    if (next && rawTextByKey[key] === undefined) {
      rawTextByKey = {
        ...rawTextByKey,
        [key]: formatJsonSafe(buildDefaultRawDialogAnswer(dialog)),
      };
    }
  }
</script>

<QuestionDock
  {nodeId}
  {sessionId}
  {readyQuestions}
  {dialogStore}
  canWrite={nodeOnline}
  {writeDisabledReason}
  {isPhone}
  {noticeCount}
  onJumpToNotices={revealNoticesStart}
/>

<QuestionNotices
  bind:noticesEl
  {nodeId}
  {sessionId}
  notices={questionNotices}
  recoveredNotices={recoveredDialogNotices}
  {dialogStore}
  {composer}
  canWrite={nodeOnline}
  {resyncing}
  {clarificationMode}
  {clarificationExpectedTurnId}
  {isPhone}
  {onReconcileSession}
/>

{#if otherDialogs.length > 0}
  <section class="zavod-column-track mt-1.5 border-t border-border-subtle bg-bg-panel/95 py-2">
    <div class="zavod-column-shell space-y-2">
      <div class="flex items-center gap-1.5 text-[11px] font-medium text-status-waiting">
        <MessageSquareWarning class="h-3.5 w-3.5" />
        <span>Open dialogs ({otherDialogs.length})</span>
      </div>

      {#each otherDialogs as dialog (makeDialogKey(nodeId, sessionId, dialog.requestId))}
        {@const dialogKey = makeDialogKey(nodeId, sessionId, dialog.requestId)}
        {@const op = dialogStore.getOperation(nodeId, sessionId, dialog.requestId)}
        {@const submitting = op?.kind === "submitting"}
        {@const opError =
          op?.kind === "network_uncertain"
            ? (op.serverStateNote ?? op.message)
            : op?.kind === "owner_uncertain" || op?.kind === "failed"
              ? op.message
              : op?.kind === "closed"
                ? op.reason
                : null}
        {@const formKind = classifyDialog(dialog)}
        {@const permissionsReq =
          formKind === "permissions" ? extractPermissionsRequest(dialog) : null}
        {@const mcpElicitation =
          formKind === "mcp_elicitation" ? inspectMCPElicitation(dialog) : null}
        {@const confirmDecisions =
          formKind === "confirm" ? extractConfirmDecisions(dialog) : []}
        {@const effectiveRawMode =
          Boolean(rawModeByKey[dialogKey]) || formKind === "raw"}
        <div
          data-dialog-id={dialog.requestId}
          class="rounded-md border border-status-waiting/35 bg-bg-surface p-2.5"
        >
          <div class="flex items-start justify-between gap-2">
            <div class="min-w-0 space-y-1">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge tone="waiting" mono>{dialog.kind}</Badge>
                <Badge
                  tone={dialog.state === "uncertain"
                    ? "uncertain"
                    : dialog.state === "failed"
                      ? "danger"
                      : "neutral"}
                >
                  {dialog.state}
                </Badge>
                <span class="font-mono text-[10px] text-text-secondary">
                  {dialog.requestId}
                </span>
              </div>
              <p class="text-xs text-text-primary">{extractDialogPrompt(dialog)}</p>
            </div>

            {#if formKind !== "raw" && formKind !== "mcp_elicitation"}
              <button
                type="button"
                onclick={() => toggleRawMode(dialog)}
                class="shrink-0 rounded border border-border-subtle px-2 py-0.5 font-mono text-[10px] text-text-secondary hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] px-3'
                  : ''}"
              >
                {effectiveRawMode ? "form" : "json"}
              </button>
            {/if}
          </div>

          {#if Object.keys(dialog.payloadJson).length > 0}
            <details class="mt-1.5">
              <summary class="cursor-pointer text-[11px] text-text-secondary hover:text-text-primary">
                Request payload
              </summary>
              <pre class="mt-1 max-h-32 overflow-auto rounded border border-border-subtle bg-bg-code p-2 font-mono text-[10px] text-text-secondary">{formatJsonSafe(dialog.payloadJson)}</pre>
            </details>
          {/if}

          <div class="mt-2">
            {#if effectiveRawMode}
              <div class="space-y-1.5">
                <textarea
                  rows="3"
                  value={rawTextByKey[dialogKey] ??
                    formatJsonSafe(buildDefaultRawDialogAnswer(dialog))}
                  oninput={(e) => {
                    rawTextByKey = {
                      ...rawTextByKey,
                      [dialogKey]: e.currentTarget.value,
                    };
                  }}
                  disabled={!nodeOnline || submitting}
                  class="w-full rounded border border-border-default bg-bg-code p-2 font-mono text-xs text-text-primary focus:border-accent focus:outline-none"
                ></textarea>
                {#if formErrorByKey[dialogKey]}
                  <div class="text-[11px] text-status-danger">
                    {formErrorByKey[dialogKey]}
                  </div>
                {/if}
                <Button
                  variant="primary"
                  size="xs"
                  class={touchBtnClass}
                  disabled={!nodeOnline || submitting}
                  onclick={() => submitRawJson(dialog)}
                >
                  <Send class="h-3 w-3" />
                  Submit JSON answer
                </Button>
              </div>
            {:else if mcpElicitation}
              <MCPElicitationForm
                elicitation={mcpElicitation}
                disabled={!nodeOnline || submitting}
                onAnswer={(answer) =>
                  void dialogStore.submitDialogAnswer(
                    nodeId,
                    sessionId,
                    dialog.requestId,
                    answer,
                    { streamId: dialog.streamId },
                  )}
              />
            {:else if formKind === "permissions" && permissionsReq}
              <div class="space-y-2">
                <div class="rounded border border-border-subtle bg-bg-code p-2">
                  <div class="mb-1 flex items-center gap-1.5 text-[10px] font-medium uppercase tracking-wide text-text-secondary">
                    <ShieldCheck class="h-3 w-3" />
                    <span>Requested permissions</span>
                  </div>
                  <pre class="max-h-28 overflow-auto font-mono text-[11px] text-text-primary">{formatJsonSafe(permissionsReq.permissions)}</pre>
                </div>

                <div class="flex flex-wrap items-center gap-1.5">
                  <Button
                    variant="primary"
                    size="xs"
                    class={touchBtnClass}
                    disabled={!nodeOnline || submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "allow_turn")}
                  >
                    <Check class="h-3 w-3" />
                    Allow for turn
                  </Button>
                  <Button
                    variant="secondary"
                    size="xs"
                    class={touchBtnClass}
                    disabled={!nodeOnline || submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "allow_session")}
                  >
                    <ShieldCheck class="h-3 w-3" />
                    Allow for session
                  </Button>
                  <Button
                    variant="danger"
                    size="xs"
                    class={touchBtnClass}
                    disabled={!nodeOnline || submitting}
                    onclick={() =>
                      submitPermissions(dialog, permissionsReq.permissions, "deny")}
                  >
                    <X class="h-3 w-3" />
                    Deny
                  </Button>
                </div>
              </div>
            {:else}
              <div class="flex flex-wrap items-center gap-1.5">
                {#each confirmDecisions as opt (opt.key)}
                  <Tooltip text={opt.description ?? ""} disabled={!opt.description} placement="top">
                    <Button
                      variant={opt.tone}
                      size="xs"
                      class={touchBtnClass}
                      disabled={!nodeOnline || submitting}
                      onclick={() => submitConfirm(dialog, opt.value)}
                    >
                      {#if opt.value === "accept" || opt.value === "approved"}
                        <Check class="h-3 w-3" />
                      {:else if opt.value === "decline" || opt.value === "denied" || (typeof opt.value === "object" && opt.value !== null && "denied" in opt.value)}
                        <X class="h-3 w-3" />
                      {/if}
                      {opt.label}
                    </Button>
                  </Tooltip>
                {/each}
              </div>
            {/if}
          </div>

          {#if opError}
            <div
              class="mt-2 flex {isPhone
                ? 'flex-col items-stretch'
                : 'flex-wrap items-center justify-between'} gap-2 rounded border border-status-uncertain/35 bg-status-uncertain-soft px-2.5 py-1.5 text-[11px] text-status-uncertain"
            >
              <div class="flex min-w-0 flex-1 basis-52 items-start gap-1.5">
                <AlertTriangle class="mt-0.5 h-3 w-3 shrink-0" />
                <span class="min-w-0 break-words [overflow-wrap:anywhere]">
                  {opError}
                  {#if op?.kind === "network_uncertain"}
                    <code class="ml-1 opacity-80">({op.attempt.commandId.slice(0, 8)})</code>
                  {/if}
                </span>
              </div>
              {#if op?.kind === "network_uncertain"}
                <Button
                  variant="warning"
                  size="xs"
                  data-testid="dialog-retry-same-key-btn"
                  class={touchBtnClass}
                  disabled={!nodeOnline || submitting}
                  onclick={() =>
                    dialogStore.retryDialogAnswer(
                      nodeId,
                      sessionId,
                      dialog.requestId,
                    )}
                >
                  <RotateCcw class="h-3 w-3" />
                  Повторить ответ тем же ключом
                </Button>
              {/if}
            </div>
          {/if}
        </div>
      {/each}
    </div>
  </section>
{/if}
