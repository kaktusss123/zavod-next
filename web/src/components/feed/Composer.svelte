<script lang="ts">
  import { onDestroy, tick, untrack } from "svelte";
  import { SvelteMap } from "svelte/reactivity";
  import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
  import { supportsFirstSendRecovery } from "../../lib/api.js";
  import {
    buildDraftFilePreviewTarget,
    buildSessionUploadPreviewTarget,
    type AttachmentPreviewTarget,
  } from "../../lib/attachmentPreview.js";
  import {
    isTouchPhoneInput,
    resolveComposerActions,
    type ComposerActionKind,
  } from "../../lib/composerActions.js";
  import {
    captureLaunchBarLabels,
    prefersReducedMotion,
    startColumnFlipGlide,
  } from "../../lib/composerGlide.js";
  import {
    ComposerPopupController,
    extractClipboardFiles,
    FileDropTracker,
  } from "../../lib/composerPopupController.svelte.js";
  import { SessionParamController } from "../../lib/composerSessionParams.svelte.js";
  import {
    buildCommandPopupItems,
    buildMaterialPopupItems,
    formatBacktickPath,
    matchExactAppCommand,
    removeLeadingCommandToken,
    replaceTextRange,
    UNAVAILABLE_SKILLS_NOTE,
    type ComposerCommandId,
    type ComposerPopupItem,
  } from "../../lib/composerTriggers.js";
  import { findContinuationBlocker } from "../../lib/firstSendRecovery.js";
  import {
    validateLaunchDraft,
    type FirstSendActionResult,
    type FirstSendFile,
  } from "../../lib/firstSendState.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    getAcceptedAttachments,
    getIncompleteUploadsBlocker,
    hasIncompleteSessionUploads,
    type SessionUploadItem,
  } from "../../lib/sessionUploads.js";
  import {
    defaultSessionDraft,
    matchesSubmissionContent,
    type ComposerStore,
    type InputMode,
  } from "../../stores/composer.svelte.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import AttachmentPreviewModal from "./AttachmentPreviewModal.svelte";
  import ComposerAccessMenu from "./ComposerAccessMenu.svelte";
  import ComposerActionControl from "./ComposerActionControl.svelte";
  import ComposerModelMenu from "./ComposerModelMenu.svelte";
  import ComposerPopup from "./ComposerPopup.svelte";
  import DraftLaunchBar from "./DraftLaunchBar.svelte";
  import DraftStatusPanel from "./DraftStatusPanel.svelte";
  import SessionAttachmentsList from "./SessionAttachmentsList.svelte";
  import SessionSubmissionAlerts from "./SessionSubmissionAlerts.svelte";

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
    stopDisabledReason?: string | null;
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
    onOpenWorkspace?: () => void;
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
    stopDisabledReason,
    wsConnected,
    centered = false,
    animateFirstSendGlide = false,
    isPhone = false,
    textareaEl = $bindable(null),
    onGlideStateChange,
    onFirstSendCompleted,
    onOpenSession,
    onOpenPeers,
    onOpenWorkspace,
    onRetryNodes,
  }: Props = $props();

  let fileInputEl = $state<HTMLInputElement | null>(null);
  let addButtonEl = $state<HTMLButtonElement | null>(null);
  let fieldBoxEl = $state<HTMLDivElement | null>(null);
  let columnEl = $state<HTMLDivElement | null>(null);
  let stopping = $state(false);
  let executingAction = $state(false);
  let isComposing = $state(false);
  let validationError = $state<string | null>(null);
  let commandNotice = $state<string | null>(null);
  let accessMenuOpen = $state(false);
  let modelMenuOpen = $state(false);
  let projectsMenuOpen = $state(false);
  const popup = new ComposerPopupController(["@", "/"]);
  const fileDrop = new FileDropTracker();
  const sessionParams = new SessionParamController();
  let previewTarget = $state<AttachmentPreviewTarget | null>(null);
  let previewTriggerEl: HTMLElement | null = null;

  let lastTargetKey = "";
  let prevLayout: { centered: boolean; mode: "draft" | "session"; key: string } | null =
    null;
  let pendingTransition: {
    top: number | null;
    fadeLabels: readonly string[] | null;
  } = { top: null, fadeLabels: null };
  let fadingLaunchLabels = $state<readonly string[] | null>(null);
  let fadeTimer: ReturnType<typeof setTimeout> | null = null;
  let activeGlideCleanup: (() => void) | null = null;
  const selectionCache = new SvelteMap<
    string,
    { start: number; end: number; scrollTop: number }
  >();

  const targetKey = $derived(
    mode === "draft"
      ? "draft"
      : `${nodeId ?? ""}\u0000${session?.id ?? sessionStore.activeSessionId ?? ""}`,
  );

  function clearLaunchBarFade(): void {
    if (fadeTimer) {
      clearTimeout(fadeTimer);
      fadeTimer = null;
    }
    fadingLaunchLabels = null;
  }

  function clearActiveGlide(): void {
    const cleanup = activeGlideCleanup;
    activeGlideCleanup = null;
    if (cleanup) {
      cleanup();
    } else if (columnEl) {
      columnEl.style.transition = "";
      columnEl.style.transform = "";
      onGlideStateChange?.(false);
    }
  }

  onDestroy(() => {
    clearActiveGlide();
    clearLaunchBarFade();
    selectionCache.clear();
  });

  function captureTextareaSelection(): void {
    const el = textareaEl;
    if (!el) return;
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? el.value.length;
    selectionCache.delete(targetKey);
    selectionCache.set(targetKey, { start, end, scrollTop: el.scrollTop });
    if (selectionCache.size > 32) {
      const oldest = selectionCache.keys().next().value;
      if (oldest !== undefined) selectionCache.delete(oldest);
    }
    if (mode === "draft") {
      firstSend.setSelection({ start, end });
    }
  }

  $effect(() => {
    const key = targetKey;
    if (key === lastTargetKey) return;
    lastTargetKey = key;
    stopping = false;
    executingAction = false;
    isComposing = false;
    validationError = null;
    commandNotice = null;
    accessMenuOpen = false;
    modelMenuOpen = false;
    projectsMenuOpen = false;
    popup.reset();
    fileDrop.reset();
    sessionParams.reset();
    previewTarget = null;

    const cached = untrack(() => selectionCache.get(key));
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

  $effect.pre(() => {
    const isCentered = centered;
    const currentMode = mode;
    pendingTransition = {
      top:
        prevLayout && prevLayout.centered !== isCentered && columnEl
          ? columnEl.getBoundingClientRect().top
          : null,
      fadeLabels:
        prevLayout?.mode === "draft" && currentMode !== "draft"
          ? captureLaunchBarLabels(columnEl)
          : null,
    };
  });

  $effect(() => {
    const isCentered = centered;
    const currentMode = mode;
    const currentKey = targetKey;
    const isFirstSendTransition = animateFirstSendGlide;
    const prev = prevLayout;
    const { top: fromTop, fadeLabels } = pendingTransition;
    prevLayout = { centered: isCentered, mode: currentMode, key: currentKey };
    pendingTransition = { top: null, fadeLabels: null };

    if (
      prev?.mode === "draft" &&
      currentMode !== "draft" &&
      isFirstSendTransition &&
      fadeLabels &&
      fadeLabels.length > 0 &&
      !prefersReducedMotion()
    ) {
      clearLaunchBarFade();
      fadingLaunchLabels = fadeLabels;
      fadeTimer = setTimeout(clearLaunchBarFade, 180);
    } else if (currentMode === "draft" || prev?.mode === "draft") {
      clearLaunchBarFade();
    }

    const allowGlide = isFirstSendTransition || prev?.key === currentKey;
    if (
      prev?.centered === true &&
      !isCentered &&
      allowGlide &&
      fromTop !== null &&
      columnEl &&
      !prefersReducedMotion()
    ) {
      clearActiveGlide();
      activeGlideCleanup = startColumnFlipGlide(columnEl, fromTop, onGlideStateChange);
    } else if (prev && prev.centered !== isCentered) {
      clearActiveGlide();
    }
  });

  // --- Draft mode state ---
  const draftNodeId = $derived(firstSend.attempt?.nodeId ?? firstSend.draft.nodeId);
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
    if (!wsConnected) return "Нет соединения с сервером. Текст остался в этой вкладке.";
    if (firstSend.attempt) {
      if (!draftNode || draftNode.state !== "online") {
        return "Исходная машина не в сети. Текст остался в этой вкладке.";
      }
      return (
        findContinuationBlocker(
          firstSend.attempt,
          firstSend.files,
          firstSend.targetNodeSupportsRecovery,
        ) ?? undefined
      );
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
  const canSubmitDraft = $derived(draftSubmitDisabledReason === undefined);

  // --- Session mode state ---
  const sessionReady = $derived(mode === "session" && Boolean(nodeId && session));
  const sessionNode = $derived(
    nodeId ? nodes.find((n) => n.nodeId === nodeId) : undefined,
  );
  const sessionNodeSupportsDedup = $derived(supportsFirstSendRecovery(sessionNode));
  const sessionWriteDisabledReason = $derived<string | null>(
    mode === "session"
      ? sessionReady
        ? writeDisabledReason
        : (writeDisabledReason ?? "Загрузка снимка сессии…")
      : null,
  );
  const effectiveStopDisabledProp = $derived(
    stopDisabledReason === undefined ? writeDisabledReason : stopDisabledReason,
  );
  const sessionStopDisabledReason = $derived<string | null>(
    mode === "session"
      ? sessionReady
        ? effectiveStopDisabledProp
        : (effectiveStopDisabledProp ?? "Загрузка снимка сессии…")
      : null,
  );
  const canWriteSession = $derived(
    sessionReady && sessionWriteDisabledReason === null,
  );
  const sessionDraft = $derived(
    nodeId && session ? composer.getDraft(nodeId, session.id) : defaultSessionDraft(),
  );
  const acceptedAttachments = $derived(
    mode === "session" ? getAcceptedAttachments(sessionDraft.uploads) : [],
  );
  const hasIncompleteUploads = $derived(
    mode === "session" && hasIncompleteSessionUploads(sessionDraft.uploads),
  );
  const sessionUploadBlocker = $derived(
    mode === "session"
      ? getIncompleteUploadsBlocker(sessionDraft.uploads, sessionNodeSupportsDedup)
      : null,
  );
  const supportsSteer = $derived(Boolean(capabilities?.supportsSteer));
  const isBusySession = $derived(
    session !== null &&
      (sessionStore.restarting ||
        session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );
  const canStop = $derived(
    mode === "session" &&
      sessionReady &&
      sessionStopDisabledReason === null &&
      isBusySession,
  );
  const hasSessionInput = $derived(
    mode === "session" &&
      (sessionDraft.text.trim().length > 0 || acceptedAttachments.length > 0),
  );
  const canSubmitSession = $derived(
    canWriteSession &&
      !sessionDraft.submitting &&
      !sessionDraft.outcomeUncertain &&
      !hasIncompleteUploads &&
      hasSessionInput,
  );
  const sessionSubmitDisabledReason = $derived.by<string | undefined>(() => {
    if (sessionWriteDisabledReason) return sessionWriteDisabledReason;
    if (sessionDraft.submitting) return "Sending message...";
    if (sessionDraft.outcomeUncertain) {
      return "Resolve or dismiss the uncertain submission first";
    }
    if (sessionUploadBlocker) return sessionUploadBlocker;
    if (!hasSessionInput) return "Enter a message or attach a file";
    return undefined;
  });

  const actionsState = $derived(
    resolveComposerActions({
      mode,
      isBusySession,
      hasInput: hasSessionInput,
      hasQueuedMessages: mode === "session" && sessionStore.queue.length > 0,
      hasPendingDialogs: mode === "session" && sessionStore.openDialogs.length > 0,
      preferredMode: sessionDraft.mode,
      supportsSteer,
      canSubmitDraft,
      draftBusy: firstSend.busy,
      draftDisabledReason: draftSubmitDisabledReason,
      canSubmitSession,
      sessionSubmitting: sessionDraft.submitting,
      sessionSubmitDisabledReason,
      canStop,
      stopping,
      stopDisabledReason: sessionStopDisabledReason ?? undefined,
    }),
  );

  const pending = $derived(mode === "session" ? sessionDraft.pendingSubmission : null);
  const draftDiffersFromPending = $derived(
    pending !== null &&
      (hasIncompleteUploads ||
        !matchesSubmissionContent(pending, sessionDraft.text, acceptedAttachments)),
  );

  // --- Shared bindings ---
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
    if (sessionDraft.submitting) return "Отправка сообщения…";
    if (canWriteSession) {
      return isBusySession
        ? "Session is running — queue next instruction" +
            (supportsSteer ? " or steer active turn..." : "...")
        : "Send instruction to session...";
    }
    return `${sessionWriteDisabledReason}. Можно редактировать черновик.`;
  });

  const attachDisabled = $derived(
    mode === "draft" ? firstSend.busy || firstSend.isInputFrozen : !canWriteSession,
  );
  const attachDisabledReason = $derived<string | undefined>(
    mode === "draft"
      ? firstSend.busy
        ? "Выполняется отправка…"
        : firstSend.isInputFrozen
          ? "Ввод зафиксирован для текущей попытки"
          : undefined
      : (sessionWriteDisabledReason ?? undefined),
  );
  const activePermissionModes = $derived<readonly string[]>(
    mode === "draft"
      ? (draftActiveCapability?.permissionModes ?? [])
      : (capabilities?.permissionModes ?? []),
  );
  const activePermissionValue = $derived<string | null>(
    mode === "draft" ? firstSend.draft.permissionMode : (session?.permissionMode ?? null),
  );
  const activeHarness = $derived<string | null>(
    mode === "draft" ? firstSend.draft.harness : (session?.harness ?? null),
  );
  const activeModelId = $derived<string | null>(
    mode === "draft" ? firstSend.draft.modelId : (session?.modelId ?? null),
  );
  const activeThinkingLevel = $derived<string | null>(
    mode === "draft" ? firstSend.draft.thinkingLevel : (session?.thinkingLevel ?? null),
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

  // --- Suggestions popup (+, @, /) ---
  const materialProjects = $derived(
    mode === "draft"
      ? firstSend.draft.projectPaths.map((path) => ({ path }))
      : sessionStore.projects.map((p) => ({ path: p.canonicalPath, name: p.name })),
  );
  const isCommandPopup = $derived(popup.activeTrigger === "/");
  const commandBuildBase = $derived({
    mode,
    canOpenModel:
      !paramsDisabled &&
      (mode === "draft" ? draftCapabilitiesList.length > 0 : Boolean(capabilities)),
    modelDisabledReason:
      paramsDisabledReason ??
      (mode === "draft"
        ? draftCapabilitiesList.length === 0
          ? "Модели недоступны для выбранной машины"
          : undefined
        : !capabilities
          ? "Модели недоступны для этой сессии"
          : undefined),
    canOpenAccess: !paramsDisabled && activePermissionModes.length > 0,
    accessDisabledReason:
      paramsDisabledReason ??
      (activePermissionModes.length === 0 ? "Режимы доступа недоступны" : undefined),
    showProjects: mode === "draft" || Boolean(onOpenWorkspace),
    canOpenProjects:
      mode === "draft" ? !paramsDisabled : Boolean(onOpenWorkspace && sessionReady),
    projectsDisabledReason:
      mode === "draft"
        ? paramsDisabledReason
        : !onOpenWorkspace
          ? "Проекты недоступны на этом экране"
          : !sessionReady
            ? "Загрузка снимка сессии…"
            : undefined,
    canPickFile: !attachDisabled,
    fileDisabledReason: attachDisabledReason,
  });
  const allCommandItems = $derived(
    buildCommandPopupItems({ ...commandBuildBase, query: "" }),
  );
  const activePopupItems = $derived(
    isCommandPopup
      ? buildCommandPopupItems({ ...commandBuildBase, query: popup.query })
      : buildMaterialPopupItems({
          mode,
          projects: materialProjects,
          query: popup.query,
          canPickFile: !attachDisabled,
          fileDisabledReason: attachDisabledReason,
          openedByTrigger: popup.source === "trigger",
        }),
  );
  const activePopupOpen = $derived(popup.isOpen(activePopupItems));
  const activePopupTitle = $derived(
    isCommandPopup ? "Команды приложения" : "Материалы",
  );
  const activePopupFooterNote = $derived<string | undefined>(
    isCommandPopup
      ? UNAVAILABLE_SKILLS_NOTE
      : popup.source === "button" && materialProjects.length === 0
        ? mode === "draft"
          ? "Проекты не выбраны. Выберите их ниже, чтобы вставлять пути."
          : "К сессии не прикреплены проекты."
        : undefined,
  );
  const addButtonDisabled = $derived(textareaReadonly && attachDisabled);
  const popupListId = "composer-material-listbox";

  $effect(() => {
    popup.syncActiveIndex(activePopupItems);
  });

  function setActiveDraftText(next: string): void {
    commandNotice = null;
    if (mode === "draft") {
      validationError = null;
      firstSend.setText(next);
    } else if (nodeId && session) {
      composer.setDraftText(nodeId, session.id, next);
    }
  }

  function restoreTextareaCursor(cursor: number, refocus: boolean): void {
    void tick().then(() => {
      if (!textareaEl?.isConnected) return;
      if (refocus) restoreFocusWithoutTooltip(textareaEl);
      try {
        textareaEl.setSelectionRange(cursor, cursor);
      } catch {
        // Ignore selection errors in unsupported environments.
      }
      captureTextareaSelection();
    });
  }

  function executeAppCommand(commandId: ComposerCommandId): void {
    if (commandId === "model") {
      openParameterMenu("model");
    } else if (commandId === "access") {
      openParameterMenu("access");
    } else if (commandId === "projects") {
      if (mode === "draft") openParameterMenu("projects");
      else onOpenWorkspace?.();
    } else if (commandId === "files") {
      if (!attachDisabled) fileInputEl?.click();
    }
  }

  function tryHandleExactAppCommand(): boolean {
    if (textareaReadonly) return false;
    const exact = matchExactAppCommand(textareaValue, allCommandItems);
    if (!exact?.commandId) return false;
    popup.reset();
    if (exact.disabled) {
      const reason = exact.disabledReason ?? "Команда сейчас недоступна.";
      if (mode === "draft") validationError = reason;
      else commandNotice = reason;
      return true;
    }
    setActiveDraftText("");
    restoreTextareaCursor(0, false);
    executeAppCommand(exact.commandId);
    return true;
  }

  function applyPopupItem(item: ComposerPopupItem): void {
    if (item.disabled) return;
    const wasTrigger = popup.source === "trigger";
    const match = popup.triggerMatch;
    popup.reset();

    if (item.kind === "command" && item.commandId) {
      if (wasTrigger && match && !textareaReadonly) {
        const cleaned = removeLeadingCommandToken(textareaValue, match.start, match.end);
        setActiveDraftText(cleaned.text);
        restoreTextareaCursor(cleaned.cursor, false);
      }
      executeAppCommand(item.commandId);
      return;
    }

    if (item.kind === "project-path" && item.value) {
      if (textareaReadonly) return;
      const inserted = formatBacktickPath(item.value);
      const current = textareaValue;
      const start = wasTrigger && match ? match.start : (textareaEl?.selectionStart ?? current.length);
      const end = wasTrigger && match ? match.end : (textareaEl?.selectionEnd ?? current.length);
      const replaced = replaceTextRange(current, start, end, inserted);
      setActiveDraftText(replaced.text);
      restoreTextareaCursor(replaced.cursor, true);
      return;
    }

    if (item.kind === "local-file") {
      if (attachDisabled) return;
      if (wasTrigger && match && !textareaReadonly) {
        const replaced = replaceTextRange(textareaValue, match.start, match.end, "");
        setActiveDraftText(replaced.text);
        restoreTextareaCursor(replaced.cursor, false);
      }
      fileInputEl?.click();
    }
  }

  function handlePopupNavigationKey(event: KeyboardEvent): boolean {
    return popup.handleKeydown(event, activePopupItems, {
      isTouchPhone: isTouchPhoneInput(isPhone),
      onSelect: applyPopupItem,
      buttonEl: addButtonEl,
      textareaEl,
    });
  }

  function toggleMaterialMenu(): void {
    if (addButtonDisabled) return;
    if (popup.toggleButton()) {
      accessMenuOpen = false;
      modelMenuOpen = false;
      projectsMenuOpen = false;
    }
  }

  function ingestFiles(files: readonly File[]): void {
    if (files.length === 0 || attachDisabled) return;
    if (mode === "draft") {
      firstSend.addFiles(files);
      validationError = null;
      return;
    }
    if (!nodeId || !session) return;
    void composer.uploadFiles(nodeId, session.id, files, {
      supportsDedup: sessionNodeSupportsDedup,
    });
  }

  function handlePaste(event: ClipboardEvent): void {
    const { files, hasPlainText } = extractClipboardFiles(event);
    if (files.length === 0) return;
    if (!hasPlainText) event.preventDefault();
    ingestFiles(files);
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
      handleFirstSendResult(await firstSend.submit());
      return;
    }

    if (!canSubmitSession || !nodeId || !session) return;
    const fallbackMode: InputMode =
      actionsState.primary.kind === "stop" ? "queue" : actionsState.primary.kind;
    const targetMode = overrideMode ?? fallbackMode;
    if (targetMode === "steer" && (!supportsSteer || !isBusySession)) return;
    if (targetMode === "send" && isBusySession) return;
    await composer.submitInput(nodeId, session.id, targetMode);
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

  async function runEditableTextAction(action: () => Promise<void>): Promise<void> {
    if (executingAction) return;
    if (tryHandleExactAppCommand()) return;
    executingAction = true;
    try {
      await action();
    } finally {
      executingAction = false;
    }
  }

  async function executeAction(kind: ComposerActionKind): Promise<void> {
    if (kind === "stop") {
      await handleStop();
      return;
    }
    await runEditableTextAction(() => handleSubmit(kind));
  }

  async function handleDraftContinue(): Promise<void> {
    await runEditableTextAction(async () => {
      validationError = null;
      handleFirstSendResult(await firstSend.continueAttempt());
    });
  }

  async function handleDraftReplayLostInput(): Promise<void> {
    await runEditableTextAction(async () => {
      validationError = null;
      handleFirstSendResult(await firstSend.replayLostInputWithSameKey());
    });
  }

  export function openParameterMenu(menu: "access" | "model" | "projects"): void {
    popup.reset();
    accessMenuOpen = menu === "access";
    modelMenuOpen = menu === "model";
    projectsMenuOpen = menu === "projects" && mode === "draft";
  }

  function handleKeydown(event: KeyboardEvent): void {
    if (event.isComposing || isComposing || event.keyCode === 229) return;
    if (handlePopupNavigationKey(event)) return;
    if (event.key !== "Enter") return;
    if (event.shiftKey || event.altKey) return;

    const touchPhone = isTouchPhoneInput(isPhone);
    if (event.repeat) {
      if (!touchPhone || event.ctrlKey || event.metaKey) event.preventDefault();
      return;
    }

    if (event.metaKey && !event.ctrlKey) {
      event.preventDefault();
      const alt = actionsState.alternative;
      if (alt && !alt.disabled && !alt.busy) {
        void executeAction(alt.kind);
      } else if (alt && !alt.busy) {
        tryHandleExactAppCommand();
      }
      return;
    }

    if (event.ctrlKey && !event.metaKey) {
      event.preventDefault();
      if (actionsState.primary.kind === "stop") {
        if (!actionsState.primary.disabled && !actionsState.primary.busy) {
          void executeAction("stop");
        }
        return;
      }
      if (tryHandleExactAppCommand()) return;
      if (!actionsState.primary.disabled && !actionsState.primary.busy) {
        void executeAction(actionsState.primary.kind);
      }
      return;
    }

    if (touchPhone) return;
    event.preventDefault();
    if (actionsState.primary.kind === "stop") {
      if (!actionsState.primary.disabled && !actionsState.primary.busy) {
        void executeAction("stop");
      }
      return;
    }
    if (tryHandleExactAppCommand()) return;
    if (!actionsState.primary.disabled && !actionsState.primary.busy) {
      void executeAction(actionsState.primary.kind);
    }
  }

  function handleFileChange(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    const pickedFiles = input.files ? Array.from(input.files) : [];
    input.value = "";
    if (pickedFiles.length > 0) ingestFiles(pickedFiles);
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
        {isPhone}
        onClearValidationError={() => (validationError = null)}
        onReconcile={() => {
          validationError = null;
          void firstSend.reconcile().then(handleFirstSendResult);
        }}
        onContinue={() => void handleDraftContinue()}
        onReplayLostInput={() => void handleDraftReplayLostInput()}
        onOpenSession={(nId, sId) => onOpenSession?.(nId, sId)}
        onPreviewFile={(item: FirstSendFile, idx: number, triggerEl: HTMLElement | null) => {
          previewTriggerEl = triggerEl;
          previewTarget = buildDraftFilePreviewTarget(item, idx);
        }}
        {onRetryNodes}
      />
    {:else if nodeId && session}
      {#if commandNotice}
        <div
          role="alert"
          data-testid="composer-command-notice"
          class="flex items-start justify-between gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
        >
          <span>{commandNotice}</span>
          <button
            type="button"
            aria-label="Скрыть предупреждение"
            onclick={() => (commandNotice = null)}
            class="shrink-0 rounded p-0.5 hover:bg-bg-hover cursor-pointer"
          >
            <Icon name="x" size={12} />
          </button>
        </div>
      {/if}

      <SessionSubmissionAlerts
        {sessionDraft}
        {pending}
        {draftDiffersFromPending}
        {canWriteSession}
        {sessionWriteDisabledReason}
        failedParamEdit={sessionParams.failedEdit}
        {activePermissionValue}
        {activeThinkingLevel}
        {activeModelId}
        paramSaving={sessionParams.saving}
        onRetryInput={() => composer.retryInput(nodeId, session.id)}
        onDiscardPending={() => composer.discardPendingSubmission(nodeId, session.id)}
        onRetryParamEdit={() => sessionParams.retryFailed(sessionStore, canWriteSession)}
        onDismissParamEdit={() => sessionParams.dismissFailedEdit()}
      />

      <SessionAttachmentsList
        uploads={sessionDraft.uploads}
        canWrite={canWriteSession}
        nodeSupportsDedup={sessionNodeSupportsDedup}
        {isPhone}
        onPreview={(item: SessionUploadItem, triggerEl: HTMLElement | null) => {
          previewTriggerEl = triggerEl;
          previewTarget = buildSessionUploadPreviewTarget(item);
        }}
        onReconcile={(localId) =>
          void composer.reconcileUpload(nodeId, session.id, localId, sessionNodeSupportsDedup)}
        onRetry={(localId) =>
          void composer.retryUpload(nodeId, session.id, localId, sessionNodeSupportsDedup)}
        onReuploadAsNew={(localId) =>
          void composer.reuploadAsNew(nodeId, session.id, localId, sessionNodeSupportsDedup)}
        onRemove={(localId) => composer.removeUpload(nodeId, session.id, localId)}
      />
    {/if}

    <div
      bind:this={fieldBoxEl}
      role="group"
      aria-label="Поле ввода сообщения"
      data-testid="composer-field-box"
      data-dragging-files={fileDrop.dragging ? "true" : "false"}
      ondragenter={(e) => fileDrop.onDragEnter(e, attachDisabled)}
      ondragover={(e) => fileDrop.onDragOver(e, attachDisabled)}
      ondragleave={(e) => fileDrop.onDragLeave(e)}
      ondrop={(e) => fileDrop.onDrop(e, ingestFiles)}
      class="relative rounded-[22px] border bg-bg-field px-[11px] pt-[10px] pb-[9px] transition-colors focus-within:border-border-strong {fileDrop.dragging
        ? 'border-accent bg-bg-surface'
        : 'border-border-default'}"
    >
      <ComposerPopup
        open={activePopupOpen}
        listId={popupListId}
        title={activePopupTitle}
        items={activePopupItems}
        activeIndex={popup.activeIndex}
        anchorEl={fieldBoxEl}
        footerNote={activePopupFooterNote}
        {isPhone}
        ignoreOutsideEl={addButtonEl}
        {textareaEl}
        onSelect={applyPopupItem}
        onHoverIndex={(idx) => {
          popup.activeIndex = idx;
        }}
        onClose={() => popup.close({ buttonEl: addButtonEl, textareaEl })}
      />

      <textarea
        bind:this={textareaEl}
        rows={1}
        value={textareaValue}
        oncompositionstart={() => {
          isComposing = true;
        }}
        oncompositionend={() => {
          isComposing = false;
        }}
        oninput={(e) => {
          if (textareaReadonly) return;
          setActiveDraftText(e.currentTarget.value);
          captureTextareaSelection();
          popup.syncCursor(textareaEl, textareaReadonly);
        }}
        onselect={() => {
          captureTextareaSelection();
          popup.syncCursor(textareaEl, textareaReadonly);
        }}
        onkeyup={() => {
          captureTextareaSelection();
          popup.syncCursor(textareaEl, textareaReadonly);
        }}
        onmouseup={() => {
          captureTextareaSelection();
          popup.syncCursor(textareaEl, textareaReadonly);
        }}
        onscroll={captureTextareaSelection}
        onkeydown={handleKeydown}
        onpaste={handlePaste}
        readonly={textareaReadonly}
        aria-busy={textareaBusy ? "true" : undefined}
        aria-label="Message to agent"
        aria-haspopup="listbox"
        aria-autocomplete="list"
        aria-controls={activePopupOpen && activePopupItems.length > 0 ? popupListId : undefined}
        aria-activedescendant={activePopupOpen && activePopupItems[popup.activeIndex]
          ? `${popupListId}-option-${popup.activeIndex}`
          : undefined}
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
            text="Добавить материалы"
            detail={attachDisabled ? attachDisabledReason : undefined}
            disabled={activePopupOpen}
            placement="top"
          >
            <button
              bind:this={addButtonEl}
              type="button"
              data-testid="composer-add"
              disabled={addButtonDisabled}
              aria-haspopup="listbox"
              aria-expanded={activePopupOpen && !isCommandPopup ? "true" : "false"}
              aria-controls={activePopupOpen && activePopupItems.length > 0 ? popupListId : undefined}
              onclick={toggleMaterialMenu}
              onkeydown={handlePopupNavigationKey}
              aria-label="Добавить материалы"
              class="inline-flex shrink-0 items-center justify-center rounded-full text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {activePopupOpen && !isCommandPopup
                ? 'bg-bg-hover text-text-primary'
                : ''} {isPhone ? 'h-11 w-11' : 'h-8 w-8'}"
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
            saving={sessionParams.saving}
            errorSummary={sessionParams.failedEdit?.field === "permissionMode"
              ? sessionParams.failedEdit.message
              : null}
            failedAttemptValue={sessionParams.failedEdit?.field === "permissionMode"
              ? sessionParams.failedEdit.attemptedValue
              : null}
            failedAttemptUncertain={sessionParams.failedEdit?.field === "permissionMode"
              ? sessionParams.failedEdit.uncertain
              : false}
            {isPhone}
            closeKey={targetKey}
            onSelect={(nextMode) => {
              if (mode === "draft") {
                firstSend.setPermissionMode(nextMode);
                return;
              }
              return sessionParams.patch(sessionStore, canWriteSession, {
                permissionMode: nextMode,
              });
            }}
          />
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
            saving={sessionParams.saving}
            savedNote={sessionParams.savedNote}
            errorSummary={sessionParams.failedEdit && sessionParams.failedEdit.field !== "permissionMode"
              ? sessionParams.failedEdit.message
              : null}
            failedField={sessionParams.failedEdit && sessionParams.failedEdit.field !== "permissionMode"
              ? sessionParams.failedEdit.field
              : null}
            failedAttemptValue={sessionParams.failedEdit && sessionParams.failedEdit.field !== "permissionMode"
              ? sessionParams.failedEdit.attemptedValue
              : null}
            failedAttemptUncertain={sessionParams.failedEdit && sessionParams.failedEdit.field !== "permissionMode"
              ? sessionParams.failedEdit.uncertain
              : false}
            {isPhone}
            closeKey={targetKey}
            onSelectHarness={(nextHarness) => firstSend.setHarness(nextHarness)}
            onSelectModel={(nextModel) => {
              if (mode === "draft") {
                firstSend.setModelId(nextModel);
                return;
              }
              return sessionParams.patch(sessionStore, canWriteSession, {
                modelId: nextModel,
              });
            }}
            onSelectThinking={(nextLevel) => {
              if (mode === "draft") {
                firstSend.setThinkingLevel(nextLevel);
                return;
              }
              return sessionParams.patch(sessionStore, canWriteSession, {
                thinkingLevel: nextLevel,
              });
            }}
          />

          <ComposerActionControl
            actions={actionsState}
            {targetKey}
            {isPhone}
            onExecute={(kind) => void executeAction(kind)}
          />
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

  <AttachmentPreviewModal
    open={previewTarget !== null}
    target={previewTarget}
    {isPhone}
    onClose={() => {
      previewTarget = null;
    }}
    onAfterClose={() => {
      const targetEl = previewTriggerEl;
      previewTriggerEl = null;
      restoreFocusWithoutTooltip(targetEl ?? textareaEl);
    }}
  />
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
