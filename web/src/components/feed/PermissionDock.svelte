<script lang="ts">
  import { onDestroy, tick, untrack } from "svelte";
  import type { Dialog } from "../../gen/client.js";
  import {
    canEditShared,
    isCommandPrefix,
    sharedCommandChoice,
    sharedError,
    updateSharedList,
  } from "../../lib/agySharedPermissions.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import {
    isDialogReadyForDecision,
    makeDialogKey,
  } from "../../lib/dialogReconciliation.js";
  import {
    buildDefaultRawDialogAnswer,
    getOwnRecordValue,
    parseRawDialogAnswer,
  } from "../../lib/dialogs.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    computeDialogProposalFingerprint,
    inspectPermissionDialog,
    type PermissionActionOption,
  } from "../../lib/permissionDialogs.js";
  import {
    QuestionGestureGuard,
    type ClickCoords,
  } from "../../lib/questionGestureGuard.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import type { DialogStore } from "../../stores/dialogs.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import AgyRuleStep from "./AgyRuleStep.svelte";
  import PermissionCard from "./PermissionCard.svelte";
  import type { PendingPermissionConfirmation } from "./PermissionConfirmStep.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    agySharedApi?: AgySharedApi;
    onSharedNotice?: (message: string) => void;
    readyPermissions: readonly Dialog[];
    inFlightPermissions?: readonly Dialog[];
    dialogStore: DialogStore;
    canWrite: boolean;
    writeDisabledReason: string | null;
    isPhone?: boolean;
    focusGeneration?: number;
    onPermissionCloseFocus?: (nodeId: string, sessionId: string, generation: number, gate: HTMLElement | null) => void;
  }

  let {
    nodeId,
    sessionId,
    agySharedApi,
    onSharedNotice,
    readyPermissions,
    inFlightPermissions = [],
    dialogStore,
    canWrite,
    writeDisabledReason,
    isPhone = false,
    focusGeneration = 0,
    onPermissionCloseFocus,
  }: Props = $props();

  let dockEl = $state<HTMLElement | null>(null);
  let gateEl = $state<HTMLElement | null>(null);
  let cardEl = $state<HTMLElement | null>(null);
  let confirmStepEl = $state<HTMLElement | null>(null);
  let pendingConfirmation = $state.raw<PendingPermissionConfirmation | null>(null);
  let sharedDraft = $state<{ address: string; busy: boolean } | null>(null);
  let rawJsonError = $state.raw<{ readonly key: string; readonly message: string } | null>(null);

  const gestureGuard = new QuestionGestureGuard();
  let trackedSession: { nodeId: string; sessionId: string } | null = null;
  let trackedDialogKey: string | null = null;

  $effect(() => {
    const el = dockEl;
    if (!el) return;
    const onPointerDown = (e: PointerEvent) => gestureGuard.onPointerDown(e);
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && sharedDraft) {
        e.preventDefault();
        e.stopPropagation();
        cancelSharedRule();
        return;
      }
      if (e.key === "Escape" && pendingConfirmation) {
        e.preventDefault();
        e.stopPropagation();
        handleConfirmCancel();
        return;
      }
      gestureGuard.onKeyDown(e);
    };
    el.addEventListener("pointerdown", onPointerDown, true);
    el.addEventListener("keydown", onKeyDown, true);
    return () => {
      el.removeEventListener("pointerdown", onPointerDown, true);
      el.removeEventListener("keydown", onKeyDown, true);
    };
  });

  const sessionKey = $derived(sessionAddressKey(nodeId, sessionId));
  const openedId = $derived(
    dialogStore.getOpenedPermissionId(nodeId, sessionId),
  );
  const openedDialog = $derived<Dialog | null>(
    openedId
      ? (readyPermissions.find((d) => d.requestId === openedId) ?? null)
      : null,
  );
  const activeSpec = $derived(
    openedDialog ? inspectPermissionDialog(openedDialog) : null,
  );
  const shared = $derived(
    openedDialog?.state === "pending" && openedDialog.sessionId === sessionId &&
      activeSpec?.fingerprint && canEditShared(agySharedApi)
      ? sharedCommandChoice(activeSpec)
      : null,
  );
  const sharedAddress = $derived(
    shared && openedDialog
      ? `${sessionKey}:${openedDialog.createdAt}:${activeSpec?.fingerprint}`
      : null,
  );
  const editingShared = $derived(sharedDraft !== null && sharedDraft.address === sharedAddress);
  const activeEdit = $derived(
    openedDialog
      ? dialogStore.getEdit(nodeId, sessionId, openedDialog.requestId)
      : undefined,
  );
  const activeIsJsonMode = $derived(
    Boolean(
      openedDialog &&
        activeSpec &&
        activeSpec.canUseRawJson &&
        (activeSpec.mode === "raw_fallback" || activeEdit?.rawMode),
    ),
  );
  const activeRawText = $derived(
    openedDialog && activeIsJsonMode
      ? (activeEdit?.rawText ?? formatJsonSafe(buildDefaultRawDialogAnswer(openedDialog)))
      : "",
  );

  const activeAddressKey = $derived.by(() => {
    if (readyPermissions.length === 0) return null;
    if (!openedDialog || !activeSpec) {
      const ids = readyPermissions.map((d) => d.requestId).join(",");
      return `${sessionKey}:gate:${ids}`;
    }
    const base = makeDialogKey(nodeId, sessionId, openedDialog.requestId);
    if (activeSpec.fingerprint === null) return `${base}:blocked`;
    if (editingShared) return `${sharedAddress}:shared`;
    if (pendingConfirmation) {
      const optKey =
        pendingConfirmation.kind === "option"
          ? pendingConfirmation.option.key
          : "raw-json";
      return `${base}:${activeSpec.fingerprint}:confirm:${optKey}`;
    }
    return `${base}:${activeSpec.fingerprint}:${activeIsJsonMode ? "json" : "form"}`;
  });

  // Collapse opened permission and reset confirmation when switching sessions.
  $effect(() => {
    const nextNode = nodeId;
    const nextSession = sessionId;
    const prev = trackedSession;
    if (prev && (prev.nodeId !== nextNode || prev.sessionId !== nextSession)) {
      untrack(() => {
        dialogStore.collapsePermission(prev.nodeId, prev.sessionId);
        pendingConfirmation = null;
        rawJsonError = null;
        gestureGuard.invalidateActiveGestures();
      });
    }
    trackedSession = { nodeId: nextNode, sessionId: nextSession };
  });

  // Reset confirmation and transient JSON error whenever target dialog or content changes.
  $effect(() => {
    const nextKey = openedDialog
      ? makeDialogKey(nodeId, sessionId, openedDialog.requestId)
      : null;
    if (nextKey !== trackedDialogKey) {
      trackedDialogKey = nextKey;
      rawJsonError = null;
    }
    const pc = pendingConfirmation;
    if (!pc) return;
    const stillMatches =
      openedDialog !== null &&
      activeSpec !== null &&
      pc.nodeId === nodeId &&
      pc.sessionId === sessionId &&
      pc.requestId === openedDialog.requestId &&
      pc.fingerprint === activeSpec.fingerprint;
    if (!stillMatches) {
      pendingConfirmation = null;
    }
  });

  $effect(() => {
    if (sharedDraft && !editingShared) sharedDraft = null;
    gestureGuard.syncAddress(activeAddressKey);
  });

  onDestroy(() => {
    sharedDraft = null;
    pendingConfirmation = null;
    if (trackedSession) {
      dialogStore.collapsePermission(
        trackedSession.nodeId,
        trackedSession.sessionId,
      );
    }
    gestureGuard.dispose();
  });

  const touchBtnClass = $derived(
    isPhone
      ? "min-h-[44px] min-w-[44px] px-3"
      : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px] [@media(pointer:coarse)]:px-3",
  );

  function dialogKey(requestId: string): string {
    return makeDialogKey(nodeId, sessionId, requestId);
  }

  function setRawJsonError(requestId: string, message: string | null): void {
    rawJsonError = message ? { key: dialogKey(requestId), message } : null;
  }

  function previewForGate(dialog: Dialog): string {
    const spec = inspectPermissionDialog(dialog);
    if (spec.secretBlocked) return "Запрос со скрытыми полями";
    if (spec.command) return spec.command;
    const rawCommand = getOwnRecordValue(spec.actionDetails, "command");
    if (rawCommand !== undefined) {
      return typeof rawCommand === "string" ? rawCommand : JSON.stringify(rawCommand);
    }
    return spec.description ?? spec.title;
  }

  function openConfirmation(next: PendingPermissionConfirmation): void {
    pendingConfirmation = next;
    void tick().then(() => {
      if (
        !confirmStepEl ||
        !confirmStepEl.isConnected ||
        pendingConfirmation !== next
      ) {
        return;
      }
      confirmStepEl.scrollIntoView?.({ block: "start" });
      restoreFocusWithoutTooltip(confirmStepEl);
    });
  }

  function handleOpenWaiting(dialog: Dialog, event: MouseEvent): void {
    if (!activeAddressKey) return;
    const guard = gestureGuard.authorizeSubmit(
      activeAddressKey,
      "__permission_gate__",
      sessionKey,
      event,
    );
    if (!guard.allowed) return;
    const target = { nodeId, sessionId, requestId: dialog.requestId };
    gestureGuard.recordAdvance(sessionKey, "__permission_gate__", guard.coords);
    gestureGuard.invalidateActiveGestures();
    pendingConfirmation = null;
    dialogStore.openPermission(nodeId, sessionId, dialog.requestId);
    void tick().then(() => {
      if (
        !dockEl ||
        !dockEl.isConnected ||
        pendingConfirmation !== null ||
        nodeId !== target.nodeId ||
        sessionId !== target.sessionId ||
        openedDialog?.requestId !== target.requestId
      ) {
        return;
      }
      if (cardEl?.isConnected) restoreFocusWithoutTooltip(cardEl);
    });
  }

  function handleCollapseToGate(): void {
    const returnTarget = openedDialog
      ? { nodeId, sessionId, requestId: openedDialog.requestId }
      : null;
    gestureGuard.invalidateActiveGestures();
    pendingConfirmation = null;
    dialogStore.collapsePermission(nodeId, sessionId, true);
    void tick().then(() => {
      if (
        !dockEl ||
        !dockEl.isConnected ||
        !returnTarget ||
        pendingConfirmation !== null ||
        nodeId !== returnTarget.nodeId ||
        sessionId !== returnTarget.sessionId ||
        openedDialog !== null
      ) {
        return;
      }
      let target: HTMLElement | null = null;
      for (const item of dockEl.querySelectorAll<HTMLElement>('[data-testid="permission-gate-item"]')) {
        if (item.dataset.dialogId === returnTarget.requestId) {
          target = item.querySelector<HTMLElement>('[data-testid="permission-open-btn"]');
          break;
        }
      }
      if (!target || !target.isConnected) {
        target = gateEl;
      }
      if (!target || !target.isConnected) return;
      target.scrollIntoView?.({ block: "nearest" });
      restoreFocusWithoutTooltip(target);
    });
  }

  function returnFocusAfterClose(): void {
    const target = { nodeId, sessionId, generation: focusGeneration };
    void tick().then(() => {
      if (cardEl?.isConnected) return;
      onPermissionCloseFocus?.(target.nodeId, target.sessionId, target.generation, gateEl);
    });
  }

  function verifyLiveProposal(
    expectedNodeId: string,
    expectedSessionId: string,
    expectedRequestId: string,
    expectedFingerprint: string | null,
  ): Dialog | null {
    if (!canWrite || expectedFingerprint === null) return null;
    if (expectedNodeId !== nodeId || expectedSessionId !== sessionId) return null;
    const live = readyPermissions.find((d) => d.requestId === expectedRequestId);
    if (!live) return null;
    const op = dialogStore.getOperation(nodeId, sessionId, expectedRequestId);
    if (!isDialogReadyForDecision(live, op)) return null;
    if (computeDialogProposalFingerprint(live) !== expectedFingerprint) {
      return null;
    }
    return live;
  }

  function dispatchAnswer(
    dialog: Dialog,
    answer: Readonly<Record<string, unknown>>,
    summaryText: string,
    advanceFromId: string,
    coords: ClickCoords,
    exactAnswerJson?: string,
  ): void {
    setRawJsonError(dialog.requestId, null);
    pendingConfirmation = null;
    gestureGuard.recordAdvance(sessionKey, advanceFromId, coords);
    gestureGuard.invalidateActiveGestures();
    dialogStore.collapsePermission(nodeId, sessionId, true);
    void dialogStore.submitDialogAnswer(
      nodeId,
      sessionId,
      dialog.requestId,
      answer,
      {
        streamId: dialog.streamId,
        summaryText,
        isSecret: false,
        ...(exactAnswerJson !== undefined ? { exactAnswerJson } : {}),
      },
    );
  }

  function openSharedRule(event: MouseEvent): void {
    if (!activeAddressKey || !sharedAddress || !openedDialog || !activeSpec || !canWrite) return;
    const guard = gestureGuard.authorizeSubmit(activeAddressKey, openedDialog.requestId, sessionKey, event);
    if (!guard.allowed || !verifyLiveProposal(nodeId, sessionId, openedDialog.requestId, activeSpec.fingerprint)) return;
    gestureGuard.recordAdvance(sessionKey, openedDialog.requestId, guard.coords);
    sharedDraft = { address: sharedAddress, busy: false };
  }

  function cancelSharedRule(): void {
    if (sharedDraft?.busy) return;
    sharedDraft = null;
    void tick().then(() => {
      const button = cardEl?.querySelector<HTMLButtonElement>('[data-testid="permission-create-rule"]');
      if (button?.isConnected) restoreFocusWithoutTooltip(button);
    });
  }

  async function saveSharedRule(prefix: string, event: MouseEvent): Promise<string | null> {
    const draft = sharedDraft;
    const api = agySharedApi;
    if (
      !draft || draft.busy || !editingShared || !activeAddressKey || !openedDialog ||
      !activeSpec || !shared || !canEditShared(api) || !isCommandPrefix(shared.command, prefix)
    ) return null;
    const { requestId } = openedDialog;
    const { choice } = shared;
    const target = [nodeId, sessionId, requestId, activeSpec.fingerprint] as const;
    const live = () => draft === sharedDraft && editingShared && agySharedApi === api
      ? verifyLiveProposal(...target)
      : null;
    const action = `${requestId}:shared`;
    const guard = gestureGuard.authorizeSubmit(activeAddressKey, action, sessionKey, event);
    if (!guard.allowed || !live()) return null;
    draft.busy = true;
    let saving = false;
    try {
      const profile = await api.getAgySharedPermissions(target[0]);
      if (!live()) return null;
      const rule = `command(${prefix})`;
      if (profile.ask.includes(rule) || profile.deny.includes(rule)) {
        return "Такое правило уже есть в Ask или Deny. Проверьте Shared в настройках доступа.";
      }
      if (!profile.allow.includes(rule)) {
        saving = true;
        const result = await updateSharedList(api, target[0], profile, "allow", [...profile.allow, rule]);
        if (!result.allow.includes(rule)) return "Запись не подтверждена. Проверьте правила Shared.";
      }
      const dialog = live();
      if (!dialog) {
        onSharedNotice?.("Правило есть в Shared. Запрос изменился или недоступен, ответ не отправлен.");
        return null;
      }
      sharedDraft = null;
      onSharedNotice?.("Правило есть в Shared. Открытой сессии может понадобиться перезапуск agy.");
      dispatchAnswer(dialog, choice.answer, choice.label, action, guard.coords, choice.exactAnswerJson);
      return null;
    } catch (error) {
      const message = sharedError(error, saving);
      if (saving && !live()) onSharedNotice?.(message);
      return message;
    } finally {
      draft.busy = false;
    }
  }

  function handleOptionClick(
    dialog: Dialog,
    fingerprint: string | null,
    option: PermissionActionOption,
    event: MouseEvent,
  ): void {
    if (!activeAddressKey || fingerprint === null) return;
    const guard = gestureGuard.authorizeSubmit(
      activeAddressKey,
      dialog.requestId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;

    const live = verifyLiveProposal(nodeId, sessionId, dialog.requestId, fingerprint);
    if (!live) return;

    if (!option.requiresConfirmation) {
      dispatchAnswer(
        live,
        option.answer,
        option.label,
        live.requestId,
        guard.coords,
        option.exactAnswerJson,
      );
      return;
    }

    gestureGuard.recordAdvance(sessionKey, `${live.requestId}:form`, guard.coords);
    gestureGuard.invalidateActiveGestures();
    openConfirmation({
      kind: "option",
      nodeId,
      sessionId,
      requestId: live.requestId,
      fingerprint,
      option,
    });
  }

  function handleReviewRawJson(
    dialog: Dialog,
    fingerprint: string | null,
    event: MouseEvent,
  ): void {
    if (!activeAddressKey || !activeIsJsonMode || fingerprint === null) return;
    const guard = gestureGuard.authorizeSubmit(
      activeAddressKey,
      dialog.requestId,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;
    const live = verifyLiveProposal(nodeId, sessionId, dialog.requestId, fingerprint);
    if (!live) return;

    const raw = activeRawText;
    const parsed = parseRawDialogAnswer(raw);
    if (!parsed.ok) {
      setRawJsonError(live.requestId, "Введите корректный JSON-объект перед проверкой");
      return;
    }
    setRawJsonError(live.requestId, null);

    gestureGuard.recordAdvance(sessionKey, `${live.requestId}:json`, guard.coords);
    gestureGuard.invalidateActiveGestures();
    openConfirmation({
      kind: "raw_json",
      nodeId,
      sessionId,
      requestId: live.requestId,
      fingerprint,
      answer: Object.freeze(parsed.value),
      summaryText: raw,
    });
  }

  function handleConfirmSubmit(event: MouseEvent): void {
    const pc = pendingConfirmation;
    if (!pc || !activeAddressKey) return;
    const optKey = pc.kind === "option" ? pc.option.key : "raw-json";
    const guard = gestureGuard.authorizeSubmit(
      activeAddressKey,
      `${pc.requestId}:confirm:${optKey}`,
      sessionKey,
      event,
    );
    if (!guard.allowed) return;

    const live = verifyLiveProposal(pc.nodeId, pc.sessionId, pc.requestId, pc.fingerprint);
    if (!live) {
      pendingConfirmation = null;
      return;
    }
    dispatchAnswer(
      live,
      pc.kind === "option" ? pc.option.answer : pc.answer,
      pc.kind === "option" ? pc.option.label : pc.summaryText,
      `${pc.requestId}:confirm:${optKey}`,
      guard.coords,
      pc.kind === "option" ? pc.option.exactAnswerJson : undefined,
    );
  }

  function handleConfirmCancel(): void {
    const returnTarget = pendingConfirmation
      ? {
          nodeId: pendingConfirmation.nodeId,
          sessionId: pendingConfirmation.sessionId,
          requestId: pendingConfirmation.requestId,
          optionKey:
            pendingConfirmation.kind === "option"
              ? pendingConfirmation.option.key
              : "raw-json",
        }
      : null;
    gestureGuard.invalidateActiveGestures();
    pendingConfirmation = null;
    void tick().then(() => {
      if (
        !dockEl ||
        !dockEl.isConnected ||
        !returnTarget ||
        pendingConfirmation !== null ||
        nodeId !== returnTarget.nodeId ||
        sessionId !== returnTarget.sessionId ||
        openedDialog?.requestId !== returnTarget.requestId
      ) {
        return;
      }
      let target: HTMLElement | null = null;
      if (returnTarget.optionKey === "raw-json") {
        target = dockEl.querySelector<HTMLElement>(
          '[data-testid="permission-json-review-btn"]',
        );
      } else {
        for (const btn of dockEl.querySelectorAll<HTMLElement>("[data-permission-option]")) {
          if (btn.dataset.permissionOption === returnTarget.optionKey) {
            target = btn;
            break;
          }
        }
      }
      if (!target) return;
      target.scrollIntoView?.({ block: "nearest" });
      restoreFocusWithoutTooltip(target);
    });
  }

  function handleToggleJsonMode(dialog: Dialog, canUseRawJson: boolean): void {
    if (!canUseRawJson) return;
    pendingConfirmation = null;
    gestureGuard.invalidateActiveGestures();
    const current = Boolean(activeEdit?.rawMode);
    dialogStore.setRawMode(nodeId, sessionId, dialog.requestId, !current, false);
    setRawJsonError(dialog.requestId, null);
  }
</script>

<svelte:window
  onkeyup={(e) => gestureGuard.onKeyUp(e)}
  onblur={() => gestureGuard.onWindowBlur()}
/>

{#if readyPermissions.length > 0 || inFlightPermissions.length > 0}
  <div bind:this={dockEl} data-testid="permission-dock-track" class="permission-dock-track zavod-column-track pt-1.5">
    <div class="zavod-column-shell space-y-1.5">
      {#if inFlightPermissions.length > 0}
        {#each inFlightPermissions as dialog (makeDialogKey(nodeId, sessionId, dialog.requestId))}
          {@const op = dialogStore.getOperation(nodeId, sessionId, dialog.requestId)}
          <div
            role="status"
            data-testid="permission-inflight-status"
            data-dialog-id={dialog.requestId}
            class="mb-[0.4375rem] flex items-center gap-2 rounded-composer border border-status-warning-border bg-bg-surface px-4 py-3 text-[0.8125rem] text-text-secondary shadow-card"
          >
            <Icon name="loader-circle" size={13} class="shrink-0 motion-safe:animate-spin text-status-warning-text/80" />
            <span class="min-w-0 break-words [overflow-wrap:anywhere]">
              {op?.kind === "dispatching" || dialog.state === "answering"
                ? `Решение передаётся исполнителю · ${previewForGate(dialog)}`
                : `Отправляется решение · ${previewForGate(dialog)}`}
            </span>
          </div>
        {/each}
      {/if}

      {#if readyPermissions.length > 0}
        {#if !openedDialog || !activeSpec}
          <section
            bind:this={gateEl}
            tabindex="-1"
            aria-label="Ожидающие запросы разрешений"
            data-testid="permission-gate-bar"
            class="permission-gate-bar mb-[0.4375rem] rounded-composer border border-status-warning-border bg-bg-surface px-4 py-3.5 text-text-primary shadow-card transition-colors focus-within:border-status-warning-border focus:outline-none focus-visible:outline-solid focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring"
          >
            <div class="flex min-w-0 items-center gap-2 text-[0.8125rem] font-medium text-text-secondary">
              <Icon name="shield" size={15} class="shrink-0 text-status-warning-text/80" />
              <span data-testid="permission-waiting-count">
                {readyPermissions.length === 1
                  ? "Ожидает запрос разрешения"
                  : `Ожидают запросы разрешений · ${readyPermissions.length}`}
              </span>
            </div>

            <ul class="mt-2.5 space-y-1.5">
              {#each readyPermissions as dialog, idx (makeDialogKey(nodeId, sessionId, dialog.requestId))}
                {@const preview = previewForGate(dialog)}
                <li
                  data-testid="permission-gate-item"
                  data-dialog-id={dialog.requestId}
                  class="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-bg-elevated px-3 py-2"
                >
                  <span class="min-w-0 flex-1 font-mono text-[0.8125rem] text-text-primary whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{preview}</span>
                  <Button
                    variant="secondary"
                    size="sm"
                    data-testid="permission-open-btn"
                    aria-label={readyPermissions.length > 1
                      ? `Открыть запрос ${idx + 1} · ${preview}`
                      : undefined}
                    class="shrink-0 !rounded-full !border-border-default !bg-bg-elevated !px-3.5 !text-text-primary hover:!bg-bg-elevated hover:!text-text-primary {touchBtnClass}"
                    onclick={(e) => handleOpenWaiting(dialog, e)}
                  >
                    Открыть
                  </Button>
                </li>
              {/each}
            </ul>
          </section>
        {:else}
          {@const activeKey = dialogKey(openedDialog.requestId)}
          {@const op = dialogStore.getOperation(nodeId, sessionId, openedDialog.requestId)}
          {@const inlineError =
            (rawJsonError?.key === activeKey ? rawJsonError.message : null) ??
            (op?.kind === "failed" ? op.message : null)}
          {#snippet sharedEditor()}
            {#if shared && sharedDraft}
              <AgyRuleStep
                command={shared.command}
                busy={sharedDraft.busy}
                {canWrite}
                {writeDisabledReason}
                onCancel={cancelSharedRule}
                onSave={saveSharedRule}
              />
            {/if}
          {/snippet}
          <PermissionCard
            onCreateRule={shared ? openSharedRule : undefined}
            sharedEditor={editingShared ? sharedEditor : undefined}
            active={{
              dialog: openedDialog,
              spec: activeSpec,
              dialogKey: activeKey,
              remainingCount: readyPermissions.length - 1,
              pendingConfirmation,
              isJsonMode: activeIsJsonMode,
              rawText: activeRawText,
              inlineError,
            }}
            actions={{
              onCollapseToGate: handleCollapseToGate,
              onToggleJsonMode: () =>
                handleToggleJsonMode(openedDialog, activeSpec.canUseRawJson),
              onRawInput: (value) => {
                dialogStore.setRawDraft(
                  nodeId,
                  sessionId,
                  openedDialog.requestId,
                  value,
                  false,
                );
                setRawJsonError(openedDialog.requestId, null);
              },
              onReviewRawJson: (e) =>
                handleReviewRawJson(openedDialog, activeSpec.fingerprint, e),
              onOptionClick: (opt, e) =>
                handleOptionClick(openedDialog, activeSpec.fingerprint, opt, e),
              onConfirmSubmit: handleConfirmSubmit,
              onConfirmCancel: handleConfirmCancel,
            }}
            {canWrite}
            {writeDisabledReason}
            {touchBtnClass}
            bind:confirmStepEl
            bind:cardEl
            onCloseFocus={returnFocusAfterClose}
          />
        {/if}
      {/if}
    </div>
  </div>
{/if}

<style>
  @container zavod-permission-pane (max-height: 480px) {
    .permission-dock-track {
      padding-top: 0.25rem;
    }

    .permission-gate-bar {
      padding: 0.625rem 0.75rem;
    }
  }
</style>
