<script lang="ts">
  import {
    AlertTriangle,
    MessageSquareWarning,
    RotateCcw,
  } from "lucide-svelte";
  import type { Dialog } from "../../gen/client.js";
  import { isAddressedQuestionDialog } from "../../lib/dialogAnswers.js";
  import {
    isDialogInFlight,
    isDialogReadyForDecision,
    makeDialogKey,
  } from "../../lib/dialogReconciliation.js";
  import { extractDialogPrompt } from "../../lib/dialogs.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    inspectMCPElicitation,
    isMCPElicitation,
  } from "../../lib/mcp-elicitation.js";
  import { isPermissionDialog } from "../../lib/permissionDialogs.js";
  import type { ClarificationTarget } from "../../lib/steerTarget.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import MCPElicitationForm from "./MCPElicitationForm.svelte";
  import PermissionDock from "./PermissionDock.svelte";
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
    clarificationTarget?: ClarificationTarget;
    isPhone?: boolean;
    onReconcileSession?: () => void;
    focusGeneration?: number;
    onPermissionCloseFocus?: (nodeId: string, sessionId: string, generation: number, gate: HTMLElement | null) => void;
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
    clarificationTarget = { kind: "send" },
    isPhone = false,
    onReconcileSession,
    focusGeneration,
    onPermissionCloseFocus,
  }: Props = $props();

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

  const permissionDialogs = $derived(
    allSessionDialogs.filter((d) => isPermissionDialog(d)),
  );

  const mcpDialogs = $derived(
    dialogs.filter((d) => {
      if (!isMCPElicitation(d)) return false;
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
    userInputDialogs.filter((d) =>
      isDialogReadyForDecision(
        d,
        dialogStore.getOperation(nodeId, sessionId, d.requestId),
      ),
    ),
  );

  const readyPermissions = $derived(
    permissionDialogs.filter((d) =>
      isDialogReadyForDecision(
        d,
        dialogStore.getOperation(nodeId, sessionId, d.requestId),
      ),
    ),
  );

  const inFlightPermissions = $derived(
    permissionDialogs.filter((d) =>
      isDialogInFlight(
        d,
        dialogStore.getOperation(nodeId, sessionId, d.requestId),
      ),
    ),
  );

  const activeReadyId = $derived.by(() => {
    if (readyQuestions.length === 0) return null;
    const stored = dialogStore.getActiveQuestionId(nodeId, sessionId);
    if (stored && readyQuestions.some((d) => d.requestId === stored)) {
      return stored;
    }
    return readyQuestions[0].requestId;
  });

  const openedPermissionId = $derived(
    dialogStore.getOpenedPermissionId(nodeId, sessionId),
  );

  const isDeferred = $derived(dialogStore.isDeferred(nodeId, sessionId));

  const dialogNotices = $derived.by<QuestionNoticeItem[]>(() => {
    const items: QuestionNoticeItem[] = [];
    const tracked = [...userInputDialogs, ...permissionDialogs];
    for (const d of tracked) {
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
      if ((d.state === "pending" || d.state === "failed") && op?.kind === "failed") {
        const isPermission = isPermissionDialog(d);
        const isHidden = isPermission
          ? d.requestId !== openedPermissionId
          : isDeferred || d.requestId !== activeReadyId;
        if (isHidden) {
          items.push({ dialog: d, operation: op, kind: "failed_background" });
          continue;
        }
      }
      if (op?.kind === "closed" && !dismissed) {
        items.push({ dialog: d, operation: op, kind: "closed_unaccepted" });
      }
    }
    return items;
  });

  const noticeCount = $derived(
    dialogNotices.length + recoveredDialogNotices.length,
  );

  function revealNoticesStart(): void {
    if (!noticesEl || !noticesEl.isConnected) return;
    noticesEl.scrollIntoView?.({ block: "start" });
    restoreFocusWithoutTooltip(noticesEl);
  }
</script>

<PermissionDock
  {nodeId}
  {sessionId}
  {readyPermissions}
  {inFlightPermissions}
  {dialogStore}
  {focusGeneration}
  {onPermissionCloseFocus}
  canWrite={nodeOnline}
  {writeDisabledReason}
  {isPhone}
/>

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
  notices={dialogNotices}
  recoveredNotices={recoveredDialogNotices}
  {dialogStore}
  {composer}
  canWrite={nodeOnline}
  {resyncing}
  {clarificationTarget}
  {isPhone}
  {onReconcileSession}
/>

{#if mcpDialogs.length > 0}
  <section class="zavod-column-track mt-1.5 border-t border-border-subtle bg-bg-panel/95 py-2">
    <div class="zavod-column-shell space-y-2">
      <div class="flex items-center gap-1.5 text-[11px] font-medium text-status-waiting">
        <MessageSquareWarning class="h-3.5 w-3.5" />
        <span>Запросы MCP ({mcpDialogs.length})</span>
      </div>

      {#each mcpDialogs as dialog (makeDialogKey(nodeId, sessionId, dialog.requestId))}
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
        {@const mcpElicitation = inspectMCPElicitation(dialog)}
        <div
          data-dialog-id={dialog.requestId}
          class="rounded-md border border-status-waiting/35 bg-bg-surface p-2.5"
        >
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
            </div>
            <p class="text-xs text-text-primary">{extractDialogPrompt(dialog)}</p>
          </div>

          {#if Object.keys(dialog.payloadJson).length > 0}
            <details class="mt-1.5">
              <summary class="cursor-pointer text-[11px] text-text-secondary hover:text-text-primary">
                Данные запроса
              </summary>
              <pre class="mt-1 max-h-32 overflow-auto rounded border border-border-subtle bg-bg-code p-2 font-mono text-[10px] text-text-secondary">{formatJsonSafe(dialog.payloadJson)}</pre>
            </details>
          {/if}

          <div class="mt-2">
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
