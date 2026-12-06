<script lang="ts">
  import { onDestroy, tick } from "svelte";
  import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
  import { ApiError } from "../../lib/api.js";
  import { findContinuationBlocker } from "../../lib/firstSendRecovery.js";
  import {
    validateLaunchDraft,
    type FirstSendActionResult,
  } from "../../lib/firstSendState.js";
  import type { ComposerStore, InputMode } from "../../stores/composer.svelte.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ComposerAccessMenu from "./ComposerAccessMenu.svelte";
  import ComposerModelMenu from "./ComposerModelMenu.svelte";
  import DraftLaunchBar from "./DraftLaunchBar.svelte";
  import DraftStatusPanel from "./DraftStatusPanel.svelte";

  interface Props {
    mode: "draft" | "session";
    nodeId: string | null;
    session: Session | null;
    sessionStore: SessionStore;
    composer: ComposerStore;
    firstSend: FirstSendStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    capabilities?: Capabilities;
    writeDisabledReason?: string | null;
    wsConnected: boolean;
    centered?: boolean;
    animateFirstSendGlide?: boolean;
    isPhone?: boolean;
    textareaEl?: HTMLTextAreaElement | null;
    onGlideStateChange?: (gliding: boolean) => void;
    onFirstSendCompleted?: (
      target: { nodeId: string; sessionId: string },
      shouldNavigate: boolean,
    ) => void;
    onOpenSession?: (nodeId: string, sessionId: string) => void;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
    onRetryNodes?: () => void;
  }

  let {
    mode,
    nodeId,
    session,
    sessionStore,
    composer,
    firstSend,
    nodes,
    nodesLoaded = true,
    nodesLoading = false,
    nodesError = null,
    capabilities,
    writeDisabledReason = null,
    wsConnected,
    centered = false,
    animateFirstSendGlide = false,
    isPhone = false,
    textareaEl = $bindable(null),
    onGlideStateChange,
    onFirstSendCompleted,
    onOpenSession,
    onOpenPeers,
    onRetryNodes,
  }: Props = $props();

  let fileInputEl = $state<HTMLInputElement | null>(null);
  let columnEl = $state<HTMLDivElement | null>(null);
  let uploading = $state(false);
  let uploadError = $state<string | null>(null);
  let stopping = $state(false);
  let validationError = $state<string | null>(null);
  type ParamEditField = "modelId" | "thinkingLevel" | "permissionMode";
  interface ParamEditIssue {
    readonly field: ParamEditField;
    readonly attemptedValue: string;
    readonly uncertain: boolean;
    readonly message: string;
  }

  let paramSaving = $state(false);
  let paramSavedNote = $state<string | null>(null);
  let failedParamEdit = $state<ParamEditIssue | null>(null);
  let accessMenuOpen = $state(false);
  let modelMenuOpen = $state(false);
  let projectsMenuOpen = $state(false);

  let paramRequestSeq = 0;
  let lastTargetKey = "";
  let prevCentered: boolean | null = null;
  let prevMode: "draft" | "session" | null = null;
  let prevTargetKey = "";
  let prevColumnTop: number | null = null;
  let pendingFadeLabels: readonly string[] | null = null;
  let fadingLaunchLabels = $state<readonly string[] | null>(null);
  let glideTimer: ReturnType<typeof setTimeout> | null = null;
  let fadeTimer: ReturnType<typeof setTimeout> | null = null;
  let activeGlideCleanup: (() => void) | null = null;
  const selectionCache: Record<
    string,
    { start: number; end: number; scrollTop: number }
  > = Object.create(null);

  const targetKey = $derived(
    mode === "draft"
      ? "draft"
      : `${nodeId ?? ""}\u0000${session?.id ?? sessionStore.activeSessionId ?? ""}`,
  );

  function prefersReducedMotion(): boolean {
    return (
      typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    );
  }

  function clearLaunchBarFade(): void {
    if (fadeTimer) {
      clearTimeout(fadeTimer);
      fadeTimer = null;
    }
    fadingLaunchLabels = null;
  }

  function clearActiveGlide(): void {
    if (activeGlideCleanup) {
      activeGlideCleanup();
      return;
    }
    if (glideTimer) {
      clearTimeout(glideTimer);
      glideTimer = null;
    }
    if (columnEl) {
      columnEl.style.transition = "";
      columnEl.style.transform = "";
    }
    onGlideStateChange?.(false);
  }

  onDestroy(() => {
    clearActiveGlide();
    clearLaunchBarFade();
  });

  function captureTextareaSelection(): void {
    const el = textareaEl;
    if (!el) return;
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? el.value.length;
    selectionCache[targetKey] = { start, end, scrollTop: el.scrollTop };
    if (mode === "draft") {
      firstSend.setSelection({ start, end });
    }
  }

  // Isolate transient state and restore per-target selection/scroll when switching
  // between draft and sessions without unmounting the physical textarea.
  $effect(() => {
    const key = targetKey;
    if (key === lastTargetKey) return;
    lastTargetKey = key;
    uploading = false;
    uploadError = null;
    stopping = false;
    validationError = null;
    paramSaving = false;
    paramSavedNote = null;
    failedParamEdit = null;
    accessMenuOpen = false;
    modelMenuOpen = false;
    projectsMenuOpen = false;
    paramRequestSeq += 1;

    const cached = selectionCache[key];
    const savedSelection =
      mode === "draft"
        ? (firstSend.draft.selection ?? cached ?? null)
        : (cached ?? null);
    const savedScrollTop = cached?.scrollTop ?? 0;

    void tick().then(() => {
      if (lastTargetKey !== key || !textareaEl?.isConnected) return;
      if (savedSelection) {
        const len = textareaEl.value.length;
        const start = Math.max(0, Math.min(len, savedSelection.start));
        const end = Math.max(start, Math.min(len, savedSelection.end));
        try {
          textareaEl.setSelectionRange(start, end);
        } catch {
          // Ignore selection errors on unsupported environments.
        }
      }
      textareaEl.scrollTop = savedScrollTop;
    });
  });

  // Smooth vertical FLIP glide (~440ms) on first send or first turn in the same
  // session, without animating ordinary session switches.
  $effect.pre(() => {
    const isCentered = centered;
    const currentMode = mode;
    if (prevCentered !== null && prevCentered !== isCentered && columnEl) {
      prevColumnTop = columnEl.getBoundingClientRect().top;
    } else if (prevCentered === null) {
      prevColumnTop = null;
    }
    if (prevMode === "draft" && currentMode !== "draft" && columnEl) {
      const bar = columnEl.querySelector<HTMLElement>('[data-testid="draft-launch-bar"]');
      pendingFadeLabels = bar
        ? Array.from(bar.querySelectorAll("button"))
            .map((btn) => btn.textContent?.trim() ?? "")
            .filter(Boolean)
        : null;
    } else if (prevMode !== "draft") {
      pendingFadeLabels = null;
    }
  });

  $effect(() => {
    const isCentered = centered;
    const currentMode = mode;
    const currentKey = targetKey;
    const isFirstSendTransition = animateFirstSendGlide;
    const wasCentered = prevCentered;
    const wasMode = prevMode;
    const wasKey = prevTargetKey;
    const fromTop = prevColumnTop;
    const fadeLabels = pendingFadeLabels;
    prevCentered = isCentered;
    prevMode = currentMode;
    prevTargetKey = currentKey;
    prevColumnTop = null;
    pendingFadeLabels = null;

    if (currentMode === "draft") {
      clearLaunchBarFade();
    } else if (
      wasMode === "draft" &&
      isFirstSendTransition &&
      fadeLabels &&
      fadeLabels.length > 0 &&
      !prefersReducedMotion()
    ) {
      clearLaunchBarFade();
      fadingLaunchLabels = fadeLabels;
      fadeTimer = setTimeout(clearLaunchBarFade, 180);
    } else if (wasMode === "draft") {
      clearLaunchBarFade();
    }

    const allowGlide = isFirstSendTransition || wasKey === currentKey;
    if (
      wasCentered === true &&
      !isCentered &&
      allowGlide &&
      fromTop !== null &&
      columnEl &&
      !prefersReducedMotion()
    ) {
      const el = columnEl;
      const toTop = el.getBoundingClientRect().top;
      const deltaY = fromTop - toTop;
      if (Math.abs(deltaY) > 1) {
        clearActiveGlide();
        onGlideStateChange?.(true);
        el.style.transition = "none";
        el.style.transform = `translateY(${deltaY}px)`;
        void el.offsetHeight;
        el.style.transition = "transform 440ms cubic-bezier(0.22, 1, 0.36, 1)";
        el.style.transform = "translateY(0px)";
        const onTransitionEnd = (event: TransitionEvent): void => {
          if (event.target !== el || event.propertyName !== "transform") return;
          clear();
        };
        const clear = (): void => {
          el.style.transition = "";
          el.style.transform = "";
          el.removeEventListener("transitionend", onTransitionEnd);
          if (glideTimer) {
            clearTimeout(glideTimer);
            glideTimer = null;
          }
          if (activeGlideCleanup === clear) {
            activeGlideCleanup = null;
          }
          onGlideStateChange?.(false);
        };
        activeGlideCleanup = clear;
        el.addEventListener("transitionend", onTransitionEnd);
        glideTimer = setTimeout(clear, 500);
      }
    } else if (wasCentered !== null && wasCentered !== isCentered) {
      clearActiveGlide();
    }
  });

  // --- Draft mode state ---
  const draftNodeId = $derived(
    firstSend.attempt?.nodeId ?? firstSend.draft.nodeId,
  );
  const draftNode = $derived(
    draftNodeId ? nodes.find((n) => n.nodeId === draftNodeId) : undefined,
  );
  const draftCapabilitiesList = $derived<readonly Capabilities[]>(
    draftNode?.capabilities ?? [],
  );
  const draftActiveCapability = $derived<Capabilities | undefined>(
    draftCapabilitiesList.find((c) => c.harness === firstSend.draft.harness),
  );

  const draftSubmitDisabledReason = $derived.by<string | undefined>(() => {
    if (firstSend.busy) return "Отправка сообщения…";
    if (!wsConnected) {
      return "Нет соединения с сервером. Текст остался в этой вкладке.";
    }
    if (firstSend.attempt) {
      if (!draftNode || draftNode.state !== "online") {
        return "Исходная машина не в сети. Текст остался в этой вкладке.";
      }
      const blocker = findContinuationBlocker(firstSend.attempt, firstSend.files);
      if (blocker) return blocker;
      return undefined;
    }
    if (!firstSend.draft.nodeId) {
      if (!nodesLoaded && nodesLoading) return "Загрузка списка машин…";
      if (!nodesLoaded && nodesError) {
        return "Не удалось загрузить список машин. Повторите загрузку или выберите машину.";
      }
    }
    const checked = validateLaunchDraft(firstSend.draft, draftNode, firstSend.files);
    return checked.ok ? undefined : checked.reason;
  });

  const canSubmitDraft = $derived(draftSubmitDisabledReason === null || draftSubmitDisabledReason === undefined);

  // --- Session mode state ---
  const sessionReady = $derived(mode === "session" && Boolean(nodeId && session));
  const sessionWriteDisabledReason = $derived<string | null>(
    mode === "session"
      ? sessionReady
        ? writeDisabledReason
        : (writeDisabledReason ?? "Загрузка снимка сессии…")
      : null,
  );
  const canWriteSession = $derived(
    sessionReady && sessionWriteDisabledReason === null,
  );
  const sessionDraft = $derived(
    nodeId && session
      ? composer.getDraft(nodeId, session.id)
      : {
          text: "",
          mode: "send" as InputMode,
          attachments: [],
          pendingSubmission: null,
          submitting: false,
          error: null,
          errorCode: null,
          outcomeUncertain: false,
        },
  );
  const supportsSteer = $derived(Boolean(capabilities?.supportsSteer));
  const isBusySession = $derived(
    session !== null &&
      (session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );
  const canStop = $derived(
    mode === "session" &&
      canWriteSession &&
      session !== null &&
      (sessionStore.restarting ||
        session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );

  const effectiveMode = $derived.by<InputMode>(() => {
    if (isBusySession) {
      if (sessionDraft.mode === "steer" && supportsSteer) return "steer";
      return "queue";
    }
    if (sessionDraft.mode === "steer") return "send";
    return sessionDraft.mode;
  });

  const canSubmitSession = $derived(
    canWriteSession &&
      !sessionDraft.submitting &&
      !sessionDraft.outcomeUncertain &&
      (sessionDraft.text.trim().length > 0 || sessionDraft.attachments.length > 0),
  );

  const sessionSubmitDisabledReason = $derived.by<string | undefined>(() => {
    if (sessionWriteDisabledReason) return sessionWriteDisabledReason;
    if (sessionDraft.submitting) return "Sending message...";
    if (sessionDraft.outcomeUncertain) {
      return "Resolve or dismiss the uncertain submission first";
    }
    if (
      sessionDraft.text.trim().length === 0 &&
      sessionDraft.attachments.length === 0
    ) {
      return "Enter a message or attach a file";
    }
    return undefined;
  });

  const pending = $derived(mode === "session" ? sessionDraft.pendingSubmission : null);

  const draftDiffersFromPending = $derived.by(() => {
    if (!pending) return false;
    if (effectiveMode !== pending.mode || sessionDraft.text !== pending.text) {
      return true;
    }
    if (sessionDraft.attachments.length !== pending.attachments.length) {
      return true;
    }
    return sessionDraft.attachments.some(
      (att, idx) => att.id !== pending.attachments[idx]?.id,
    );
  });

  // --- Shared unified bindings ---
  const textareaValue = $derived(
    mode === "draft" ? firstSend.draft.text : sessionDraft.text,
  );
  const textareaReadonly = $derived(
    mode === "draft"
      ? firstSend.isTextLocked
      : !sessionReady || sessionDraft.submitting,
  );
  const textareaBusy = $derived(
    mode === "draft" ? firstSend.busy : sessionDraft.submitting,
  );
  const textareaPlaceholder = $derived.by(() => {
    if (mode === "draft") {
      if (firstSend.isTextLocked) {
        return firstSend.busy
          ? "Отправка сообщения…"
          : "Ввод временно заблокирован для текущей попытки.";
      }
      if (!wsConnected) return "Нет соединения с сервером. Можно редактировать черновик…";
      if (draftNode && draftNode.state !== "online") {
        return "Выбранная машина не в сети. Можно редактировать черновик…";
      }
      return "С чего начнём?";
    }
    if (!sessionReady) {
      return writeDisabledReason
        ? `${writeDisabledReason}. Ввод станет доступен после загрузки сессии.`
        : "Загрузка сессии… Ввод станет доступен после получения снимка.";
    }
    if (sessionDraft.submitting) {
      return "Отправка сообщения…";
    }
    if (canWriteSession) {
      return isBusySession
        ? "Session is running — queue next instruction" +
            (supportsSteer ? " or steer active turn..." : "...")
        : "Send instruction to session (Ctrl/Cmd+Enter)...";
    }
    return `${sessionWriteDisabledReason}. Можно редактировать черновик.`;
  });

  const attachDisabled = $derived(
    mode === "draft"
      ? firstSend.busy || firstSend.isInputFrozen
      : !canWriteSession || uploading,
  );
  const attachDisabledReason = $derived<string | undefined>(
    mode === "draft"
      ? firstSend.busy
        ? "Выполняется отправка…"
        : firstSend.isInputFrozen
          ? "Ввод зафиксирован для текущей попытки"
          : undefined
      : (sessionWriteDisabledReason ??
          (uploading ? "Uploading attachment..." : undefined)),
  );

  const canSubmit = $derived(
    mode === "draft" ? canSubmitDraft : canSubmitSession,
  );
  const submitDisabledReason = $derived(
    mode === "draft" ? draftSubmitDisabledReason : sessionSubmitDisabledReason,
  );

  const activePermissionModes = $derived<readonly string[]>(
    mode === "draft"
      ? (draftActiveCapability?.permissionModes ?? [])
      : (capabilities?.permissionModes ?? []),
  );
  const activePermissionValue = $derived<string | null>(
    mode === "draft"
      ? firstSend.draft.permissionMode
      : (session?.permissionMode ?? null),
  );
  const activeHarness = $derived<string | null>(
    mode === "draft" ? firstSend.draft.harness : (session?.harness ?? null),
  );
  const activeModelId = $derived<string | null>(
    mode === "draft" ? firstSend.draft.modelId : (session?.modelId ?? null),
  );
  const activeThinkingLevel = $derived<string | null>(
    mode === "draft"
      ? firstSend.draft.thinkingLevel
      : (session?.thinkingLevel ?? null),
  );
  const paramsDisabled = $derived(
    mode === "draft"
      ? firstSend.isLaunchLocked || !draftNode || draftNode.state !== "online"
      : !canWriteSession,
  );
  const paramsDisabledReason = $derived<string | undefined>(
    mode === "draft"
      ? firstSend.isLaunchLocked
        ? "Параметры запуска зафиксированы для текущей попытки"
        : !draftNode
          ? !firstSend.draft.nodeId && !nodesLoaded && nodesLoading
            ? "Загрузка списка машин…"
            : !firstSend.draft.nodeId && !nodesLoaded && nodesError
              ? "Ошибка загрузки списка машин"
              : "Выберите машину"
          : draftNode.state !== "online"
            ? "Выбранная машина не в сети"
            : undefined
      : (sessionWriteDisabledReason ?? undefined),
  );

  function summarizePendingText(text: string): string {
    const collapsed = text.replace(/\s+/g, " ").trim();
    if (collapsed.length <= 72) return collapsed;
    return `${collapsed.slice(0, 69)}...`;
  }

  function handleFirstSendResult(result: FirstSendActionResult): void {
    if (result.kind === "completed") {
      validationError = null;
      onFirstSendCompleted?.(result.target, result.shouldNavigate);
    } else if (result.kind === "invalid") {
      validationError = result.reason;
    }
  }

  async function handleSubmit(overrideMode?: InputMode): Promise<void> {
    if (mode === "draft") {
      if (!canSubmitDraft) {
        validationError = draftSubmitDisabledReason ?? null;
        return;
      }
      validationError = null;
      const result = await firstSend.submit();
      handleFirstSendResult(result);
      return;
    }

    if (!canSubmitSession || !nodeId || !session) return;
    const targetMode = overrideMode ?? effectiveMode;
    if (targetMode === "steer" && (!supportsSteer || !isBusySession)) return;
    if (targetMode === "send" && isBusySession) return;
    await composer.submitInput(nodeId, session.id, targetMode);
  }

  async function handleReconcile(): Promise<void> {
    validationError = null;
    const result = await firstSend.reconcile();
    handleFirstSendResult(result);
  }

  async function handleContinue(): Promise<void> {
    validationError = null;
    const result = await firstSend.continueAttempt();
    handleFirstSendResult(result);
  }

  async function handleReplayLostInput(): Promise<void> {
    validationError = null;
    const result = await firstSend.replayLostInputWithSameKey();
    handleFirstSendResult(result);
  }

  async function handleStop(): Promise<void> {
    if (!canStop || stopping) return;
    stopping = true;
    try {
      await sessionStore.stop();
    } finally {
      stopping = false;
    }
  }

  async function patchSessionParam(
    patch: { modelId?: string; thinkingLevel?: string; permissionMode?: string },
  ): Promise<boolean> {
    if (mode !== "session" || !canWriteSession || paramSaving) return false;
    const seq = ++paramRequestSeq;
    const field: "modelId" | "thinkingLevel" | "permissionMode" =
      patch.permissionMode !== undefined
        ? "permissionMode"
        : patch.thinkingLevel !== undefined
          ? "thinkingLevel"
          : "modelId";
    const attemptedValue =
      patch.permissionMode ?? patch.thinkingLevel ?? patch.modelId ?? "";
    paramSaving = true;
    paramSavedNote = null;
    try {
      const updated = await sessionStore.patchSession(patch);
      if (seq !== paramRequestSeq) return false;
      if (updated) {
        failedParamEdit = null;
        paramSavedNote = "Сохранено в настройках сессии.";
        return true;
      }
      return false;
    } catch (err) {
      if (seq !== paramRequestSeq) return false;
      const uncertain =
        !(err instanceof ApiError) ||
        err.isUncertain ||
        err.isNodeOffline ||
        err.status === 0 ||
        err.status === 404 ||
        err.status === 408 ||
        err.status >= 500 ||
        err.code === "internal_error";
      const message = uncertain
        ? "Результат сохранения неизвестен — проверьте настройки сессии."
        : err instanceof ApiError && err.message.trim()
          ? err.message
          : "Узел отклонил изменение параметра.";
      failedParamEdit = { field, attemptedValue, uncertain, message };
      return false;
    } finally {
      if (seq === paramRequestSeq) {
        paramSaving = false;
      }
    }
  }

  function retryFailedParamEdit(): void {
    const failed = failedParamEdit;
    if (!failed) return;
    if (failed.field === "permissionMode") {
      void patchSessionParam({ permissionMode: failed.attemptedValue });
    } else if (failed.field === "thinkingLevel") {
      void patchSessionParam({ thinkingLevel: failed.attemptedValue });
    } else {
      void patchSessionParam({ modelId: failed.attemptedValue });
    }
  }

  export function openParameterMenu(
    menu: "access" | "model" | "projects",
  ): void {
    accessMenuOpen = menu === "access";
    modelMenuOpen = menu === "model";
    projectsMenuOpen = menu === "projects" && mode === "draft";
  }

  function handleKeydown(event: KeyboardEvent): void {
    if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
      event.preventDefault();
      if (event.repeat || textareaBusy) return;
      void handleSubmit();
    }
  }

  async function handleFileChange(event: Event): Promise<void> {
    const input = event.currentTarget as HTMLInputElement;
    const pickedFiles = input.files;
    if (!pickedFiles || pickedFiles.length === 0) return;

    if (mode === "draft") {
      firstSend.addFiles(Array.from(pickedFiles));
      validationError = null;
      input.value = "";
      return;
    }

    if (!nodeId || !session) {
      input.value = "";
      return;
    }
    const targetNodeId = nodeId;
    const targetSessionId = session.id;
    const keyAtStart = targetKey;

    uploading = true;
    uploadError = null;
    try {
      for (const file of Array.from(pickedFiles)) {
        await composer.uploadAttachment(targetNodeId, targetSessionId, file);
      }
    } catch (err) {
      if (lastTargetKey === keyAtStart) {
        uploadError = err instanceof Error ? err.message : "Upload failed";
      }
    } finally {
      if (lastTargetKey === keyAtStart) {
        uploading = false;
      }
      input.value = "";
    }
  }
</script>

<footer
  data-testid="composer-footer"
  data-centered={centered ? "true" : "false"}
  data-mode={mode}
  class="zavod-column-track shrink-0 bg-bg-canvas {centered ? 'py-4' : 'pt-2 pb-[22px]'}"
>
  <div
    bind:this={columnEl}
    class="zavod-column-shell relative space-y-2"
    data-testid="composer-column"
  >
    {#if mode === "draft"}
      <DraftStatusPanel
        {firstSend}
        {nodes}
        {nodesLoaded}
        {nodesLoading}
        {nodesError}
        {validationError}
        onClearValidationError={() => (validationError = null)}
        onReconcile={() => void handleReconcile()}
        onContinue={() => void handleContinue()}
        onReplayLostInput={() => void handleReplayLostInput()}
        onOpenSession={(nId, sId) => onOpenSession?.(nId, sId)}
        {onRetryNodes}
      />
    {:else}
      {#if sessionDraft.error || (pending && sessionDraft.outcomeUncertain)}
        <div
          role="alert"
          class="flex flex-wrap items-start justify-between gap-2 rounded-md border px-3 py-2 text-xs {sessionDraft.outcomeUncertain
            ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
            : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
        >
          <div class="min-w-0 flex-1 space-y-1">
            <div class="flex items-center gap-2">
              <Icon name="triangle-alert" size={14} />
              <span>
                {sessionDraft.error ?? "Pending submission requires confirmation"}
                {#if pending}
                  <code class="ml-1 text-[10px] opacity-85">
                    cmd={pending.commandId}
                  </code>
                {/if}
              </span>
            </div>

            {#if pending}
              <div class="pl-5 text-[11px] opacity-90">
                <span class="font-mono uppercase">{pending.mode}</span>
                {#if pending.text.trim()}
                  <span class="mx-1">·</span>
                  <span>"{summarizePendingText(pending.text)}"</span>
                {/if}
                {#if pending.attachments.length > 0}
                  <span class="mx-1">·</span>
                  <span>
                    {pending.attachments.length}
                    {pending.attachments.length === 1 ? "attachment" : "attachments"}
                  </span>
                {/if}
              </div>
            {/if}

            {#if sessionDraft.outcomeUncertain && pending}
              <p class="pl-5 text-[11px] opacity-90">
                {#if draftDiffersFromPending}
                  Retry or dismiss the previous submission before sending your draft. Retrying sends the original message and keeps your edits.
                {:else}
                  Retry with the same command ID to avoid duplicates, or dismiss to abandon the retry.
                {/if}
              </p>
            {/if}
          </div>

          <div class="flex shrink-0 items-center gap-1.5">
            {#if pending && nodeId && session}
              <Tooltip
                disabled={canWriteSession && !sessionDraft.submitting}
                text={sessionWriteDisabledReason ?? "Submission in progress"}
                placement="top"
              >
                <Button
                  variant="warning"
                  size="xs"
                  disabled={!canWriteSession || sessionDraft.submitting}
                  onclick={() => composer.retryInput(nodeId, session.id)}
                >
                  <Icon name="rotate-ccw" size={12} />
                  Retry (same ID)
                </Button>
              </Tooltip>
            {/if}
            {#if nodeId && session}
              <Button
                variant="ghost"
                size="xs"
                disabled={sessionDraft.submitting}
                onclick={() => composer.discardPendingSubmission(nodeId, session.id)}
              >
                Dismiss
              </Button>
            {/if}
          </div>
        </div>
      {/if}

      {#if uploadError}
        <div class="rounded border border-status-danger/30 bg-status-danger-soft px-2.5 py-1.5 text-[11px] text-status-danger">
          {uploadError}
        </div>
      {/if}

      {#if failedParamEdit}
        {@const currentParamValue =
          failedParamEdit.field === "permissionMode"
            ? (activePermissionValue ?? "не задано")
            : failedParamEdit.field === "thinkingLevel"
              ? (activeThinkingLevel ?? "не задано")
              : (activeModelId ?? "не задано")}
        <div
          role="alert"
          data-testid="session-param-error"
          data-uncertain={failedParamEdit.uncertain ? "true" : "false"}
          class="flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3 py-2 text-xs {failedParamEdit.uncertain
            ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
            : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
        >
          <div class="min-w-0 flex-1 space-y-0.5">
            <div>{failedParamEdit.message}</div>
            <div class="text-[11px] text-text-secondary">
              В настройках: {currentParamValue} · Выбрано: {failedParamEdit.attemptedValue} ({failedParamEdit.uncertain
                ? "исход неизвестен"
                : "отклонено"})
            </div>
          </div>
          <div class="flex shrink-0 items-center gap-1.5">
            <Button
              variant="secondary"
              size="xs"
              disabled={!canWriteSession || paramSaving}
              onclick={retryFailedParamEdit}
            >
              Повторить
            </Button>
            <Button
              variant="ghost"
              size="xs"
              onclick={() => {
                failedParamEdit = null;
              }}
            >
              Скрыть
            </Button>
          </div>
        </div>
      {/if}

      {#if sessionDraft.attachments.length > 0 && nodeId && session}
        <div class="flex flex-wrap gap-1.5">
          {#each sessionDraft.attachments as att (att.id)}
            <Badge tone="neutral" mono>
              <Icon name="paperclip" size={10} />
              <span>{att.name}</span>
              <button
                type="button"
                onclick={() => composer.removeAttachment(nodeId, session.id, att.id)}
                class="ml-0.5 rounded hover:text-status-danger cursor-pointer"
                aria-label="Remove attachment {att.name}"
              >
                <Icon name="x" size={10} />
              </button>
            </Badge>
          {/each}
        </div>
      {/if}
    {/if}

    <div
      class="rounded-[22px] border border-border-default bg-bg-field px-[11px] pt-[10px] pb-[9px] transition-colors focus-within:border-border-strong"
    >
      <textarea
        bind:this={textareaEl}
        rows={1}
        value={textareaValue}
        oninput={(e) => {
          if (textareaReadonly) return;
          const next = e.currentTarget.value;
          if (mode === "draft") {
            validationError = null;
            firstSend.setText(next);
          } else if (nodeId && session) {
            composer.setDraftText(nodeId, session.id, next);
          }
          captureTextareaSelection();
        }}
        onselect={captureTextareaSelection}
        onkeyup={captureTextareaSelection}
        onmouseup={captureTextareaSelection}
        onscroll={captureTextareaSelection}
        onkeydown={handleKeydown}
        readonly={textareaReadonly}
        aria-busy={textareaBusy ? "true" : undefined}
        aria-label="Message to agent"
        placeholder={textareaPlaceholder}
        class="block w-full [field-sizing:content] {centered
          ? 'min-h-[52px]'
          : 'min-h-[30px]'} max-h-[28dvh] overflow-y-auto resize-none bg-transparent px-1.5 pt-[6px] pb-0 text-[16px] leading-[23.68px] text-text-primary placeholder:text-text-secondary focus:outline-none read-only:opacity-60"
      ></textarea>

      <div
        data-testid="composer-controls-row"
        class="flex items-center justify-between pt-3 {isPhone
          ? 'flex-nowrap gap-1'
          : 'flex-wrap gap-2'}"
      >
        <div class="flex min-w-0 items-center gap-1 {isPhone ? 'shrink-0' : ''}">
          <input
            bind:this={fileInputEl}
            type="file"
            multiple
            class="hidden"
            onchange={handleFileChange}
          />
          <Tooltip
            text={uploading
              ? "Uploading attachment..."
              : mode === "draft"
                ? "Прикрепить файл"
                : "Attach file"}
            detail={attachDisabledReason}
            placement="top"
          >
            <button
              type="button"
              data-testid="composer-add"
              disabled={attachDisabled}
              onclick={() => fileInputEl?.click()}
              aria-label={uploading ? "Uploading attachment" : "Attach file"}
              class="inline-flex shrink-0 items-center justify-center rounded-full text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-8 w-8'}"
            >
              <Icon name="plus" size={16} />
            </button>
          </Tooltip>

          <ComposerAccessMenu
            bind:open={accessMenuOpen}
            modes={activePermissionModes}
            value={activePermissionValue}
            disabled={paramsDisabled}
            disabledReason={paramsDisabledReason}
            saving={paramSaving}
            errorSummary={failedParamEdit?.field === "permissionMode"
              ? failedParamEdit.message
              : null}
            failedAttemptValue={failedParamEdit?.field === "permissionMode"
              ? failedParamEdit.attemptedValue
              : null}
            failedAttemptUncertain={failedParamEdit?.field === "permissionMode"
              ? failedParamEdit.uncertain
              : false}
            {isPhone}
            closeKey={targetKey}
            onSelect={(nextMode) => {
              if (mode === "draft") {
                firstSend.setPermissionMode(nextMode);
                return;
              }
              return patchSessionParam({ permissionMode: nextMode });
            }}
          />

          {#if mode === "session" && nodeId && session}
            <div class="inline-flex shrink-0 items-center rounded-lg border border-border-subtle bg-bg-panel p-0.5">
              <Tooltip
                disabled={!isBusySession}
                text="Unavailable while a turn is active"
                placement="top"
              >
                <button
                  type="button"
                  disabled={isBusySession}
                  aria-pressed={effectiveMode === "send"}
                  onclick={() => composer.setDraftMode(nodeId, session.id, "send")}
                  class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {effectiveMode === 'send'
                    ? 'bg-bg-active text-text-primary font-medium'
                    : 'text-text-secondary hover:text-text-primary'}"
                >
                  send
                </button>
              </Tooltip>
              <button
                type="button"
                aria-pressed={effectiveMode === "queue"}
                onclick={() => composer.setDraftMode(nodeId, session.id, "queue")}
                class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer {effectiveMode === 'queue'
                  ? 'bg-bg-active text-text-primary font-medium'
                  : 'text-text-secondary hover:text-text-primary'}"
              >
                queue
              </button>
              {#if supportsSteer}
                <Tooltip
                  disabled={isBusySession}
                  text="Available only while a turn is active"
                  placement="top"
                >
                  <button
                    type="button"
                    disabled={!isBusySession}
                    aria-pressed={effectiveMode === "steer"}
                    onclick={() => composer.setDraftMode(nodeId, session.id, "steer")}
                    class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {effectiveMode === 'steer'
                      ? 'bg-accent-soft text-accent font-medium'
                      : 'text-text-secondary hover:text-text-primary'}"
                  >
                    steer
                  </button>
                </Tooltip>
              {/if}
            </div>
          {/if}
        </div>

        <div
          class="flex min-w-0 items-center {isPhone
            ? 'flex-1 justify-end gap-1'
            : 'shrink-0 gap-1.5'}"
        >
          <ComposerModelMenu
            bind:open={modelMenuOpen}
            {mode}
            capabilitiesList={mode === "draft"
              ? draftCapabilitiesList
              : capabilities
                ? [capabilities]
                : []}
            activeCapability={mode === "draft" ? draftActiveCapability : capabilities}
            harness={activeHarness}
            modelId={activeModelId}
            thinkingLevel={activeThinkingLevel}
            disabled={paramsDisabled}
            disabledReason={paramsDisabledReason}
            saving={paramSaving}
            savedNote={paramSavedNote}
            errorSummary={failedParamEdit && failedParamEdit.field !== "permissionMode"
              ? failedParamEdit.message
              : null}
            failedField={failedParamEdit && failedParamEdit.field !== "permissionMode"
              ? failedParamEdit.field
              : null}
            failedAttemptValue={failedParamEdit &&
            failedParamEdit.field !== "permissionMode"
              ? failedParamEdit.attemptedValue
              : null}
            failedAttemptUncertain={failedParamEdit &&
            failedParamEdit.field !== "permissionMode"
              ? failedParamEdit.uncertain
              : false}
            {isPhone}
            closeKey={targetKey}
            onSelectHarness={(nextHarness) => firstSend.setHarness(nextHarness)}
            onSelectModel={(nextModel) => {
              if (mode === "draft") {
                firstSend.setModelId(nextModel);
                return;
              }
              return patchSessionParam({ modelId: nextModel });
            }}
            onSelectThinking={(nextLevel) => {
              if (mode === "draft") {
                firstSend.setThinkingLevel(nextLevel);
                return;
              }
              return patchSessionParam({ thinkingLevel: nextLevel });
            }}
          />

          {#if canStop}
            <Tooltip
              text="Stop active run"
              detail={stopping ? "Stopping active run..." : undefined}
              placement="top"
            >
              <button
                type="button"
                disabled={stopping}
                onclick={handleStop}
                aria-label="Stop active run"
                class="inline-flex shrink-0 items-center justify-center rounded-full bg-primary-bg text-primary-fg transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                  ? 'h-11 w-11'
                  : 'h-8 w-8'}"
              >
                <Icon name="square" size={12} filled />
              </button>
            </Tooltip>
          {/if}

          <Tooltip
            text={mode === "draft"
              ? "Отправить сообщение"
              : effectiveMode === "queue"
                ? "Queue message"
                : effectiveMode === "steer"
                  ? "Steer active turn"
                  : "Send message"}
            detail={submitDisabledReason}
            shortcut="Ctrl+Enter"
            placement="top"
          >
            <button
              type="button"
              disabled={!canSubmit}
              onclick={() => void handleSubmit()}
              aria-label={mode === "draft"
                ? firstSend.busy
                  ? "Sending message"
                  : "Send message"
                : effectiveMode === "queue"
                  ? sessionDraft.submitting
                    ? "Queueing message"
                    : "Queue message"
                  : effectiveMode === "steer"
                    ? sessionDraft.submitting
                      ? "Steering active turn"
                      : "Steer active turn"
                    : sessionDraft.submitting
                      ? "Sending message"
                      : "Send message"}
              class="inline-flex shrink-0 items-center justify-center rounded-full transition-colors cursor-pointer disabled:cursor-not-allowed {canSubmit
                ? 'bg-primary-bg text-primary-fg hover:opacity-90'
                : 'bg-bg-active text-text-muted'} {isPhone
                ? 'h-11 w-11'
                : 'h-8 w-8'}"
            >
              {#if textareaBusy}
                <Icon name="loader-circle" size={16} class="motion-safe:animate-spin" />
              {:else}
                <Icon name="arrow-up" size={16} />
              {/if}
            </button>
          </Tooltip>
        </div>
      </div>
    </div>

    {#if mode === "draft"}
      <DraftLaunchBar
        {firstSend}
        {nodes}
        {nodesLoaded}
        {nodesLoading}
        {nodesError}
        {isPhone}
        bind:projectsMenuOpen
        {onOpenPeers}
      />
    {:else if fadingLaunchLabels}
      <div
        aria-hidden="true"
        data-testid="draft-launch-bar-exit"
        onanimationend={(e) => {
          if (e.target === e.currentTarget) clearLaunchBarFade();
        }}
        class="zavod-draft-bar-exit pointer-events-none absolute top-full right-0 left-0 mt-2 flex flex-wrap items-center gap-2 pl-1 select-none"
      >
        {#each fadingLaunchLabels as label, index (index)}
          <span
            class="inline-flex max-w-[200px] items-center rounded-lg px-2 text-[14px] leading-[20.3px] text-text-secondary truncate {isPhone
              ? 'min-h-[44px] py-2'
              : 'h-8'}"
          >
            {label}
          </span>
        {/each}
      </div>
    {/if}
  </div>
  {#if (mode === "draft" && firstSend.busy) || (mode === "session" && sessionDraft.submitting)}
    <span
      role="status"
      aria-live="polite"
      data-testid="composer-busy-status"
      class="sr-only"
    >
      {mode === "draft"
        ? firstSend.reconciling
          ? "Сверка состояния отправки…"
          : "Создание сессии и отправка сообщения…"
        : "Отправка сообщения…"}
    </span>
  {/if}
</footer>

<style>
  @keyframes zavod-draft-bar-fade {
    from {
      opacity: 1;
    }
    to {
      opacity: 0;
    }
  }

  .zavod-draft-bar-exit {
    animation: zavod-draft-bar-fade 150ms ease-out forwards;
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-draft-bar-exit {
      animation: none;
      opacity: 0;
    }
  }
</style>
