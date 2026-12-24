<script lang="ts">
  import { onDestroy, tick, untrack, type Snippet } from "svelte";
  import type { AtlassianApi } from "../../lib/api.js";
  import { getJiraConnected } from "../../lib/atlassianStatusCache.svelte.js";
  import type { AttachmentRef, Capabilities, NodeInfo, Session } from "../../gen/client.js";
  import {
    buildDraftFilePreviewTarget,
    buildSessionUploadPreviewTarget,
    type AttachmentPreviewTarget,
  } from "../../lib/attachmentPreview.js";
  import {
    isTouchPhoneInput,
    resolveComposerActions,
  } from "../../lib/composerActions.js";
  import {
    buildActionTargetKey,
    ComposerActionRunner,
    type ComposerActionContext,
  } from "../../lib/composerActionRunner.svelte.js";
  import {
    ComposerPopupController,
    extractClipboardFiles,
    FileDropTracker,
  } from "../../lib/composerPopupController.svelte.js";
  import type {
    ParamEditField,
    SessionParamTarget,
  } from "../../lib/composerSessionParams.svelte.js";
  import {
    formatExecutorLabel,
    type ExecutionSettings,
  } from "../../lib/executionSettings.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import {
    captureSavedSessionSettings,
    compareSavedWithLaunch,
    sameSavedSessionSettings,
    type SavedSessionSettingsSnapshot,
  } from "../../lib/sessionRuntimeSettings.js";
  import { ComposerTransitionController } from "../../lib/composerTransition.svelte.js";
  import {
    buildCommandPopupItems,
    buildMaterialPopupItems,
    buildSkillPopupItems,
    formatBacktickPath,
    matchExactAppCommand,
    removeLeadingCommandToken,
    replaceTextRange,
    type ComposerCommandId,
    type ComposerPopupItem,
    type HarnessCommandItem,
    type ProjectFileMatch,
  } from "../../lib/composerTriggers.js";
  import {
    buildDraftComposerView,
    buildSessionComposerView,
    resolvePopupFooterNote,
    type HarnessCatalogStatus,
  } from "./composerViewModel.js";
  import {
    pickDefaultModel,
    resolveServiceTierForModel,
    resolveThinkingLevelForModel,
    type FirstSendActionResult,
    type FirstSendFile,
    type FirstSendHandoff,
  } from "../../lib/firstSendState.js";
  import { resolveHandoffPermissionMode } from "../../lib/permissionModes.js";
  import {
    isFocusableElement,
    isUsableFocusTarget,
    restoreFocusWithoutTooltip,
  } from "../../lib/focus.js";
  import {
    canOfferProcessRestart,
  } from "../../lib/queuePresentation.js";
  import {
    getAcceptedAttachments,
    hasIncompleteSessionUploads,
    type SessionUploadItem,
  } from "../../lib/sessionUploads.js";
  import { resolveSteerAvailability } from "../../lib/steerTarget.js";
  import { TextareaSelectionCache } from "../../lib/textareaSelectionCache.js";
  import {
    defaultSessionDraft,
    matchesSubmissionContent,
    type ComposerStore,
    type InputMode,
  } from "../../stores/composer.svelte.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import AttachmentPreviewModal from "./AttachmentPreviewModal.svelte";
  import ApplySettingsRestartModal from "./ApplySettingsRestartModal.svelte";
  import ComposerAccessMenu from "./ComposerAccessMenu.svelte";
  import ComposerActionControl from "./ComposerActionControl.svelte";
  import ComposerModelMenu from "./ComposerModelMenu.svelte";
  import ComposerPopup from "./ComposerPopup.svelte";
  import DraftFilesList from "./DraftFilesList.svelte";
  import DraftLaunchBar from "./DraftLaunchBar.svelte";
  import DraftStatusPanel from "./DraftStatusPanel.svelte";
  import SessionAttachmentsList from "./SessionAttachmentsList.svelte";
  import SessionParamErrorAlerts from "./SessionParamErrorAlerts.svelte";
  import SessionSecretFilesPanel from "./SessionSecretFilesPanel.svelte";
  import SessionSubmissionAlerts from "./SessionSubmissionAlerts.svelte";

  interface Props {
    mode: "draft" | "session";
    nodeId: string | null;
    session: Session | null;
    sessionStore: SessionStore;
    composer: ComposerStore;
    firstSend: FirstSendStore;
    preferences: PreferencesStore;
    nodes: readonly NodeInfo[];
    nodesLoaded?: boolean;
    nodesLoading?: boolean;
    nodesError?: string | null;
    capabilities?: Capabilities;
    lastKnownTurnLaunchSettings?: ExecutionSettings | null;
    writeDisabledReason?: string | null;
    stopDisabledReason?: string | null;
    wsConnected: boolean;
    centered?: boolean;
    questionOpen?: boolean;
    discussionOffer?: Snippet;
    animateFirstSendGlide?: boolean;
    isPhone?: boolean;
    textareaEl?: HTMLTextAreaElement | null;
    onGlideStateChange?: (gliding: boolean) => void;
    onFirstSendCompleted?: (
      target: { nodeId: string; sessionId: string },
      shouldNavigate: boolean,
      handoff?: FirstSendHandoff,
    ) => void;
    onSessionSubmitStarted?: (info: {
      readonly nodeId: string;
      readonly sessionId: string;
      readonly mode: InputMode | "continue";
      readonly advance: boolean;
    }) => void;
    onOpenSession?: (nodeId: string, sessionId: string) => void;
    onOpenPeers: (triggerEl?: HTMLElement | null) => void;
    atlassian?: AtlassianApi;
    onOpenJiraSettings?: (nodeId: string, trigger: HTMLElement | null) => void;
    onNewSession?: () => void;
    onOpenWorkspace?: () => void;
    onRetryNodes?: (options?: { readonly refresh?: boolean }) => void | Promise<void>;
    onDismissRestartRequired?: () => void;
  }

  let {
    mode,
    nodeId,
    session,
    sessionStore,
    composer,
    firstSend,
    preferences,
    nodes,
    nodesLoaded = true,
    nodesLoading = false,
    nodesError = null,
    capabilities,
    lastKnownTurnLaunchSettings = null,
    writeDisabledReason = null,
    stopDisabledReason,
    wsConnected,
    centered = false,
    questionOpen = false,
    discussionOffer,
    animateFirstSendGlide = false,
    isPhone = false,
    textareaEl = $bindable(null),
    onGlideStateChange,
    onFirstSendCompleted,
    onSessionSubmitStarted,
    onOpenSession,
    onOpenPeers,
    atlassian,
    onOpenJiraSettings,
    onNewSession,
    onOpenWorkspace,
    onRetryNodes,
    onDismissRestartRequired,
  }: Props = $props();

  type ComposerMenu = "access" | "model" | "projects" | "task";

  let fileInputEl = $state<HTMLInputElement | null>(null);
  let addButtonEl = $state<HTMLButtonElement | null>(null);
  let popupRef = $state<{ openSubview(next: "projects" | "jira" | "mr"): void } | null>(null);
  let fieldBoxEl = $state<HTMLDivElement | null>(null);
  let columnEl = $state<HTMLDivElement | null>(null);
  let isComposing = $state(false);
  let validationError = $state<string | null>(null);
  let commandNotice = $state<string | null>(null);
  let activeMenu = $state<ComposerMenu | null>(null);
  let actionMenuOpen = $state(false);
  let previewTarget = $state<AttachmentPreviewTarget | null>(null);
  let previewTriggerEl: HTMLElement | null = null;
  let applyRestartSnapshot = $state<SavedSessionSettingsSnapshot | null>(null);
  let applyRestartTriggerEl: HTMLElement | null = null;
  let secretPanelOpen = $state(false);
  let projectFileMatches = $state<readonly ProjectFileMatch[]>([]);
  let projectFilesLoading = $state(false);
  let subviewFileQuery = $state<string | null>(null);
  let fileSearchTimer: ReturnType<typeof setTimeout> | null = null;
  let fileSearchSeq = 0;
  let lastFileSearchKey = "";
  let harnessCommands = $state<readonly HarnessCommandItem[]>([]);
  let harnessCatalogStatus = $state<HarnessCatalogStatus>("idle");
  let harnessCatalogKey = "";
  let harnessCatalogLoaded = false;
  let harnessCatalogLoading = false;
  let harnessCatalogSeq = 0;

  const popup = new ComposerPopupController(["@", "/", "$"]);
  const fileDrop = new FileDropTracker();
  const transition = new ComposerTransitionController();
  const selectionCache = new TextareaSelectionCache();
  const actionRunner = new ComposerActionRunner();

  let lastTargetKey = "";
  let lastSessionReady = false;
  let lastSessionTarget: SessionParamTarget | null = null;
  let lastReconciledSnapshot = { key: "", rev: -1 };

  const activeSessionId = $derived(
    mode === "session" && nodeId
      ? (session?.id ?? sessionStore.activeSessionId ?? null)
      : null,
  );
  const targetKey = $derived(
    mode === "draft"
      ? "draft"
      : sessionAddressKey(nodeId ?? "", activeSessionId ?? ""),
  );

  onDestroy(() => {
    if (fileSearchTimer) {
      clearTimeout(fileSearchTimer);
      fileSearchTimer = null;
    }
    transition.destroy(columnEl, onGlideStateChange);
    selectionCache.clear();
  });

  function getActiveTextarea(key: string): HTMLTextAreaElement | null {
    return lastTargetKey === key ? textareaEl : null;
  }

  function captureTextareaSelection(): void {
    const selection = selectionCache.capture(
      targetKey,
      textareaEl,
      textareaValue,
    );
    if (selection && mode === "draft") {
      firstSend.setSelection(selection);
    }
  }

  // --- Target switching & layout transitions ---
  $effect(() => {
    const key = targetKey;
    if (key === lastTargetKey) return;
    const prevSessionTarget = lastSessionTarget;
    lastTargetKey = key;
    lastSessionReady = Boolean(mode === "session" && nodeId && session);
    lastSessionTarget =
      mode === "session" && nodeId && activeSessionId
        ? { nodeId, sessionId: activeSessionId }
        : null;
    if (prevSessionTarget) {
      untrack(() => composer.sessionParams.clearSavedConfirmations(prevSessionTarget));
    }
    actionRunner.reset();
    isComposing = false;
    validationError = null;
    commandNotice = null;
    activeMenu = null;
    popup.reset();
    fileDrop.reset();
    previewTarget = null;
    secretPanelOpen = false;
    projectFileMatches = [];
    projectFilesLoading = false;
    subviewFileQuery = null;
    lastFileSearchKey = "";
    fileSearchSeq += 1;
    harnessCommands = [];
    harnessCatalogStatus = "idle";
    harnessCatalogKey = "";
    harnessCatalogLoaded = false;
    harnessCatalogLoading = false;
    harnessCatalogSeq += 1;
    if (fileSearchTimer) {
      clearTimeout(fileSearchTimer);
      fileSearchTimer = null;
    }

    selectionCache.restoreViewport(
      key,
      getActiveTextarea,
      mode === "draft" ? untrack(() => firstSend.draft.selection) : null,
      untrack(() => textareaValue),
    );
  });

  // Preserve saved selection and scroll when a snapshot finishes loading in the
  // background for the already-selected address, without stealing focus.
  $effect(() => {
    const key = targetKey;
    const ready = sessionReady;
    if (key !== lastTargetKey) return;
    if (ready && !lastSessionReady) {
      lastSessionReady = true;
      selectionCache.restoreViewport(
        key,
        getActiveTextarea,
        null,
        untrack(() => textareaValue),
      );
    } else if (!ready && lastSessionReady) {
      lastSessionReady = false;
    }
  });

  $effect.pre(() => {
    transition.captureBeforeUpdate(columnEl, centered, mode);
  });

  $effect(() => {
    transition.runAfterUpdate(
      columnEl,
      centered,
      mode,
      targetKey,
      animateFirstSendGlide,
      onGlideStateChange,
    );
  });

  // --- Derived view state (draft, session, controls, popup) ---
  const draftVisibleFiles = $derived(
    mode === "draft" ? firstSend.files.filter((f) => f.status !== "removed") : [],
  );
  const draftNodeId = $derived(
    mode === "draft" ? (firstSend.attempt?.nodeId ?? firstSend.draft.nodeId) : null,
  );
  const draftNode = $derived(
    draftNodeId ? nodes.find((n) => n.nodeId === draftNodeId) : undefined,
  );
  const sessionNode = $derived(
    mode === "session" && nodeId ? nodes.find((n) => n.nodeId === nodeId) : undefined,
  );

  const sessionReady = $derived(mode === "session" && Boolean(nodeId && session));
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
    mode === "session" && nodeId && activeSessionId
      ? composer.getDraft(nodeId, activeSessionId)
      : defaultSessionDraft(),
  );
  const activePendingHandoff = $derived(
    mode === "session" &&
      session &&
      sessionDraft.pendingHandoff &&
      sessionDraft.pendingHandoff.harness !== session.harness
      ? sessionDraft.pendingHandoff
      : null,
  );
  $effect(() => {
    if (
      mode === "session" &&
      nodeId &&
      session &&
      sessionDraft.pendingHandoff &&
      sessionDraft.pendingHandoff.harness === session.harness
    ) {
      untrack(() => composer.clearPendingHandoff(nodeId, session.id));
    }
  });
  const acceptedAttachments = $derived(
    mode === "session" ? getAcceptedAttachments(sessionDraft.uploads) : [],
  );
  const hasIncompleteUploads = $derived(
    mode === "session" && hasIncompleteSessionUploads(sessionDraft.uploads),
  );
  const isBusySession = $derived(
    mode === "session" &&
      session !== null &&
      (sessionStore.restarting ||
        session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );
  const showComposerRunline = $derived(
    (mode === "session" &&
      wsConnected &&
      session !== null &&
      (session.status === "running" || sessionStore.restarting)) ||
      (mode === "draft" && wsConnected && firstSend.busy),
  );
  const steerAvailability = $derived(
    activePendingHandoff
      ? {
          ok: false as const,
          reasonCode: "harness_unsupported" as const,
          reason: "Переключение агента выполняется обычной отправкой",
        }
      : resolveSteerAvailability({
          session: mode === "session" ? session : null,
          capabilities,
          restarting: sessionStore.restarting,
          activeRootTurnId: sessionStore.activeRootTurnId,
        }),
  );
  const processRestartAvailability = $derived(
    sessionStore.restartPhase === "uncertain"
      ? {
          allowed: false,
          reason:
            "Сначала сверьте состояние сессии или откажитесь от проверки прошлого перезапуска.",
        }
      : canOfferProcessRestart(
          mode === "session" ? session : null,
          sessionStore.restarting,
          canWriteSession,
          sessionWriteDisabledReason,
        ),
  );
  const hasRunningSubagents = $derived(
    mode === "session" &&
      session !== null &&
      sessionStore.streams.some(
        (s) => s.role === "subagent" && s.status === "running",
      ),
  );
  const canStop = $derived(
    mode === "session" &&
      sessionReady &&
      sessionStopDisabledReason === null &&
      (isBusySession || hasRunningSubagents),
  );
  const sessionSecrets = $derived(
    mode === "session" && nodeId && activeSessionId
      ? composer.secretFiles.getState(nodeId, activeSessionId)
      : null,
  );
  const hasSessionInput = $derived(
    mode === "session" &&
      (sessionDraft.text.trim().length > 0 ||
        acceptedAttachments.length > 0 ||
        sessionDraft.selectedSecretFileIds.length > 0),
  );
  const canContinueAfterStop = $derived(
    mode === "session" &&
      session !== null &&
      sessionStore.confirmedStop &&
      !hasSessionInput,
  );
  const actionTargetKey = $derived(
    buildActionTargetKey(mode, targetKey, sessionStore.activeRootTurnId),
  );

  const modeView = $derived(
    mode === "draft"
      ? buildDraftComposerView(firstSend, draftNode, wsConnected, {
          loaded: nodesLoaded,
          loading: nodesLoading,
          error: nodesError,
        })
      : buildSessionComposerView(sessionReady ? session : null, sessionDraft, capabilities, {
          rawWriteDisabledReason: writeDisabledReason,
          isBusySession,
          hasInput: hasSessionInput,
          newSessionDisabledReason: firstSend.isLaunchLocked
            ? "Сначала завершите предыдущую попытку создания сессии"
            : undefined,
          hasWorkspaceHandler: Boolean(onOpenWorkspace),
          sessionNode,
        }),
  );

  const attachDisabled = $derived(modeView.attachDisabledReason !== undefined);
  const paramsDisabled = $derived(modeView.paramsDisabledReason !== undefined);
  const canSubmitDraft = $derived(
    mode === "draft" && modeView.submitDisabledReason === undefined,
  );
  const canSubmitSession = $derived(
    mode === "session" && modeView.submitDisabledReason === undefined,
  );
  const canSubmitContinue = $derived(
    mode === "session" && modeView.continueDisabledReason === undefined,
  );
  const showSteerFallbackOffer = $derived(
    mode === "session" &&
      isBusySession &&
      hasSessionInput &&
      activePendingHandoff === null &&
      preferences.busySubmitMode === "steer" &&
      !steerAvailability.ok &&
      canSubmitSession,
  );
  const pendingHandoffBusyTarget = $derived(
    mode === "session" && isBusySession && activePendingHandoff
      ? formatExecutorLabel(activePendingHandoff.harness)
      : null,
  );

  const actionsState = $derived(
    resolveComposerActions({
      mode,
      isBusySession,
      hasPendingHandoff: activePendingHandoff !== null,
      hasRunningSubagents,
      hasInput: hasSessionInput,
      hasQueuedMessages: mode === "session" && sessionStore.queue.length > 0,
      hasPendingDialogs: mode === "session" && sessionStore.openDialogs.length > 0,
      queuePaused: mode === "session" && Boolean(session?.queuePaused),
      canContinueAfterStop,
      preferredMode: preferences.busySubmitMode,
      steerAvailability,
      canSubmitDraft,
      draftBusy: mode === "draft" && firstSend.busy,
      draftDisabledReason: mode === "draft" ? modeView.submitDisabledReason : undefined,
      canSubmitSession,
      canSubmitContinue,
      continueDisabledReason:
        mode === "session" ? modeView.continueDisabledReason : undefined,
      sessionSubmitting: mode === "session" && sessionDraft.submitting,
      sessionSubmitDisabledReason:
        mode === "session" ? modeView.submitDisabledReason : undefined,
      canStop,
      stopping: sessionStore.stopPending,
      stopUncertain: sessionStore.stopPhase === "uncertain",
      stopDisabledReason: sessionStopDisabledReason ?? undefined,
    }),
  );

  const pending = $derived(mode === "session" ? sessionDraft.pendingSubmission : null);
  const canRepeatPending = $derived(
    mode === "session" && nodeId && activeSessionId
      ? composer.canRepeatPending(nodeId, activeSessionId)
      : false,
  );
  const draftDiffersFromPending = $derived(
    pending !== null &&
      (hasIncompleteUploads ||
        !matchesSubmissionContent(pending, sessionDraft.text, acceptedAttachments)),
  );

  const isOptimisticInFlight = $derived(
    mode === "session" &&
      sessionDraft.submitting &&
      sessionDraft.pendingSubmission?.fromDraft === true &&
      sessionDraft.pendingSubmission.mode !== "queue" &&
      sessionDraft.draftEditSeq === sessionDraft.pendingSubmission.draftEditSeq,
  );
  const textareaValue = $derived(
    mode === "draft"
      ? firstSend.activity === "submitting"
        ? ""
        : firstSend.draft.text
      : isOptimisticInFlight
        ? ""
        : sessionDraft.text,
  );
  const editingPreview = $derived(
    mode === "session" && wsConnected && Boolean(nodeId && activeSessionId && sessionStore.loadingHistory),
  );
  const textareaReadonly = $derived(
    mode === "draft" ? firstSend.isTextLocked : !sessionReady && !editingPreview,
  );
  const textareaBusy = $derived(
    mode === "draft" ? firstSend.busy : sessionDraft.submitting,
  );

  const activeParamTarget = $derived<SessionParamTarget | null>(
    mode === "session" && nodeId && session
      ? { nodeId, sessionId: session.id }
      : null,
  );
  const activeParamEntry = $derived(
    composer.sessionParams.getEntry(activeParamTarget),
  );
  const hasPendingParamSave = $derived(
    mode === "session" &&
      (activeParamEntry.modelId.pending !== null ||
        activeParamEntry.thinkingLevel.pending !== null ||
        activeParamEntry.serviceTier.pending !== null ||
        activeParamEntry.permissionMode.pending !== null),
  );
  const applyRestartAvailability = $derived(
    hasPendingParamSave
      ? {
          allowed: false,
          reason: "Дождитесь завершения сохранения параметров сессии.",
        }
      : processRestartAvailability,
  );
  const runtimeComparison = $derived(
    mode === "session" && session
      ? compareSavedWithLaunch(
          session,
          lastKnownTurnLaunchSettings,
          modeView.params.activeCapability,
          { liveTurnSettings: sessionNode?.supportsLiveTurnSettings === true },
        )
      : null,
  );

  function matchesApplyRestartSnapshot(
    snap: SavedSessionSettingsSnapshot,
  ): boolean {
    if (mode !== "session" || !nodeId || !session) return false;
    return (
      nodeId === snap.nodeId &&
      session.id === snap.sessionId &&
      sessionStore.activeNodeId === snap.nodeId &&
      sessionStore.activeSessionId === snap.sessionId &&
      sameSavedSessionSettings(snap, captureSavedSessionSettings(nodeId, session))
    );
  }

  $effect(() => {
    const snap = applyRestartSnapshot;
    if (!snap) return;
    if (!matchesApplyRestartSnapshot(snap)) {
      applyRestartSnapshot = null;
    }
  });

  $effect(() => {
    if (mode !== "session" || !nodeId || !session) return;
    const target: SessionParamTarget = { nodeId, sessionId: session.id };
    const values = {
      modelId: session.modelId,
      thinkingLevel: session.thinkingLevel,
      serviceTier: session.serviceTier,
      permissionMode: session.permissionMode,
    };
    const nodeEpoch = sessionStore.getCursor(nodeId, session.id)?.nodeEpoch ?? null;
    const snapRev = sessionStore.snapshotRevision;
    const key = sessionAddressKey(nodeId, session.id);
    const fromSnapshot =
      lastReconciledSnapshot.key !== key || lastReconciledSnapshot.rev !== snapRev;
    lastReconciledSnapshot = { key, rev: snapRev };
    untrack(() => {
      composer.sessionParams.reconcileWithSession(target, values, nodeEpoch, {
        fromSnapshot,
      });
    });
  });

  const materialProjects = $derived(
    mode === "draft"
      ? firstSend.draft.projectPaths.map((path) => ({ path }))
      : sessionStore.projects.map((p) => ({ path: p.canonicalPath, name: p.name })),
  );
  const catalogNodeId = $derived(
    mode === "draft" ? (firstSend.draft.nodeId ?? null) : nodeId,
  );
  const catalogNodeOnline = $derived.by(() => {
    if (!catalogNodeId) return false;
    const node = nodes.find((n) => n.nodeId === catalogNodeId);
    return node ? node.state === "online" : wsConnected;
  });
  const catalogHarness = $derived(modeView.params.harness);
  const jiraConnected = $derived(getJiraConnected(atlassian, catalogNodeId));
  const catalogProjectPathsKey = $derived(
    materialProjects.map((p) => p.path).join("\u0000"),
  );
  const isCommandPopup = $derived(popup.activeTrigger === "/");
  const isSkillPopup = $derived(popup.activeTrigger === "$");
  const isAtTriggerPopup = $derived(
    popup.source === "trigger" && popup.activeTrigger === "@",
  );
  const allCommandItems = $derived(
    buildCommandPopupItems({ ...modeView.commandBuildBase, query: "" }),
  );
  const activePopupItems = $derived(
    isCommandPopup
      ? buildCommandPopupItems({
          ...modeView.commandBuildBase,
          query: popup.query,
          harnessCommands,
        })
      : isSkillPopup
        ? buildSkillPopupItems({
            query: popup.query,
            harnessCommands,
          })
        : buildMaterialPopupItems({
            mode,
            projects: materialProjects,
            projectFiles: isAtTriggerPopup ? projectFileMatches : undefined,
            query: popup.query,
            canPickFile: !attachDisabled,
            fileDisabledReason: modeView.attachDisabledReason,
            openedByTrigger: popup.source === "trigger",
            includeEmptyProjectRow: true,
            includeSecretFiles: mode === "session" && Boolean(nodeId && activeSessionId),
            canManageSecrets: sessionWriteDisabledReason === null,
            secretsDisabledReason: sessionWriteDisabledReason ?? undefined,
            selectedSecretCount: sessionDraft.selectedSecretFileIds.length,
            jiraConnected,
          }),
  );
  const activePopupOpen = $derived(
    popup.isOpen(activePopupItems) ||
      (isAtTriggerPopup && projectFilesLoading) ||
      ((isCommandPopup || isSkillPopup) && harnessCatalogStatus === "loading"),
  );
  const activePopupTitle = $derived(
    isCommandPopup ? "Команды" : isSkillPopup ? "Навыки" : "Материалы",
  );
  const activePopupFooterNote = $derived.by(() => {
    if (isCommandPopup) {
      if (harnessCatalogStatus === "loaded") {
        return `${activePopupItems.length} шт. · ↑↓ выбор · Tab/Enter вставить · Esc закрыть`;
      }
      return resolvePopupFooterNote("command", harnessCatalogStatus);
    }
    if (isSkillPopup) {
      if (harnessCatalogStatus === "loaded" && activePopupItems.length > 0) {
        return `${activePopupItems.length} шт. · ↑↓ выбор · Tab/Enter вставить · Esc закрыть`;
      }
      return resolvePopupFooterNote("skill", harnessCatalogStatus);
    }
    if (isAtTriggerPopup && activePopupItems.length > 0) {
      return `${activePopupItems.length} шт. · ↑↓ выбор · Tab/Enter вставить · Esc закрыть`;
    }
    return undefined;
  });
  const activePopupEmptyText = $derived(
    isAtTriggerPopup && projectFilesLoading
      ? "Поиск файлов…"
      : isCommandPopup && harnessCatalogStatus === "loading"
        ? "Загрузка команд среды…"
        : isSkillPopup && harnessCatalogStatus === "loading"
          ? "Загрузка навыков среды…"
          : "Ничего не найдено",
  );
  const addButtonDisabled = $derived(editingPreview || (textareaReadonly && attachDisabled));
  const popupListId = "composer-material-listbox";

  function requestProjectFileSearch(query: string): void {
    const targetNodeId = catalogNodeId;
    const targetSessionId = mode === "session" ? activeSessionId : null;
    const projectPaths = materialProjects.map((p) => p.path);
    if (
      !targetNodeId ||
      !catalogNodeOnline ||
      !composer.hasFileSearchCapability() ||
      (mode === "draft" && projectPaths.length === 0) ||
      (mode === "session" && (!targetSessionId || projectPaths.length === 0))
    ) {
      if (fileSearchTimer) {
        clearTimeout(fileSearchTimer);
        fileSearchTimer = null;
      }
      fileSearchSeq += 1;
      lastFileSearchKey = "";
      projectFileMatches = [];
      projectFilesLoading = false;
      return;
    }
    const searchKey = `${targetNodeId}\u0000${targetSessionId ?? ""}\u0000${catalogProjectPathsKey}\u0000${query}`;
    if (searchKey === lastFileSearchKey) {
      return;
    }
    if (fileSearchTimer) {
      clearTimeout(fileSearchTimer);
      fileSearchTimer = null;
    }
    lastFileSearchKey = searchKey;
    const seq = ++fileSearchSeq;
    projectFileMatches = [];
    projectFilesLoading = true;
    const delayMs = query.trim() ? 90 : 0;
    const run = () => {
      fileSearchTimer = null;
      const promise =
        mode === "session" && targetSessionId
          ? composer.searchSessionFiles(targetNodeId, targetSessionId, query, 25)
          : composer.searchProjectFiles(targetNodeId, projectPaths, query, 25);
      void promise
        .then((files) => {
          if (seq !== fileSearchSeq) return;
          projectFileMatches = files;
          projectFilesLoading = false;
        })
        .catch(() => {
          if (seq !== fileSearchSeq) return;
          projectFileMatches = [];
          projectFilesLoading = false;
          lastFileSearchKey = "";
        });
    };
    if (delayMs === 0) {
      run();
    } else {
      fileSearchTimer = setTimeout(run, delayMs);
    }
  }

  // Live `@` file autocomplete and `+ -> Файл из проекта` file search.
  $effect(() => {
    const activeAt = isAtTriggerPopup;
    const source = popup.source;
    const subQuery = subviewFileQuery;
    const triggerQuery = popup.query;
    void catalogNodeId;
    void catalogNodeOnline;
    void activeSessionId;
    void catalogProjectPathsKey;

    if (source !== "button" && subQuery !== null) {
      untrack(() => {
        subviewFileQuery = null;
      });
    }

    const effectiveSubQuery = source === "button" ? subQuery : null;
    if (!activeAt && effectiveSubQuery === null) {
      untrack(() => {
        if (fileSearchTimer) {
          clearTimeout(fileSearchTimer);
          fileSearchTimer = null;
        }
        fileSearchSeq += 1;
        lastFileSearchKey = "";
        projectFileMatches = [];
        projectFilesLoading = false;
      });
      return;
    }
    const effectiveQuery = effectiveSubQuery !== null ? effectiveSubQuery : triggerQuery;
    untrack(() => {
      requestProjectFileSearch(effectiveQuery);
    });
  });

  // Live `/` command and `$` skill discovery (cached per node/harness/project set).
  // Uses plain non-reactive cache flags so status transitions never re-trigger this effect.
  $effect(() => {
    const wantCatalog = isCommandPopup || isSkillPopup;
    const targetNodeId = catalogNodeId;
    const targetHarness = catalogHarness;
    const targetSessionId = mode === "session" ? activeSessionId : null;
    const pathsKey = catalogProjectPathsKey;
    const online = catalogNodeOnline;

    if (!wantCatalog) return;
    if (!targetNodeId || !targetHarness || !online || !composer.hasHarnessCommandsCapability()) {
      untrack(() => {
        harnessCatalogSeq += 1;
        harnessCommands = [];
        harnessCatalogStatus = "unavailable";
        harnessCatalogKey = "";
        harnessCatalogLoaded = false;
        harnessCatalogLoading = false;
      });
      return;
    }
    const nextKey = `${targetNodeId}\u0000${targetHarness}\u0000${targetSessionId ?? ""}\u0000${pathsKey}`;
    if (nextKey === harnessCatalogKey && (harnessCatalogLoaded || harnessCatalogLoading)) {
      return;
    }
    const projectPaths = untrack(() => materialProjects.map((p) => p.path));
    const seq = ++harnessCatalogSeq;
    untrack(() => {
      if (nextKey !== harnessCatalogKey) {
        harnessCommands = [];
      }
      harnessCatalogKey = nextKey;
      harnessCatalogLoaded = false;
      harnessCatalogLoading = true;
      harnessCatalogStatus = "loading";
    });
    void composer
      .listHarnessCommands(targetNodeId, {
        harness: targetHarness,
        ...(targetSessionId ? { sessionId: targetSessionId } : {}),
        ...(!targetSessionId && projectPaths.length > 0 ? { projectPaths } : {}),
      })
      .then((items) => {
        if (seq !== harnessCatalogSeq) return;
        harnessCatalogLoading = false;
        if (items === null) {
          harnessCommands = [];
          harnessCatalogStatus = "unavailable";
          harnessCatalogKey = "";
          harnessCatalogLoaded = false;
          return;
        }
        harnessCommands = items;
        harnessCatalogLoaded = true;
        harnessCatalogStatus = "loaded";
      })
      .catch(() => {
        if (seq !== harnessCatalogSeq) return;
        harnessCatalogLoading = false;
        harnessCommands = [];
        harnessCatalogStatus = "unavailable";
        harnessCatalogKey = "";
        harnessCatalogLoaded = false;
      });
  });

  $effect(() => {
    popup.syncActiveIndex(activePopupItems);
  });

  // --- App commands & suggestion popup ---
  function setActiveDraftText(next: string): void {
    commandNotice = null;
    actionRunner.noteDraftEdit();
    if (mode === "draft") {
      validationError = null;
      firstSend.setText(next);
    } else if (nodeId && activeSessionId && (sessionReady || editingPreview)) {
      composer.setDraftText(nodeId, activeSessionId, next);
    }
  }

  function restoreTextareaCursor(cursor: number, refocus: boolean): void {
    selectionCache.restoreCursor(
      targetKey,
      getActiveTextarea,
      cursor,
      refocus,
      captureTextareaSelection,
    );
  }

  function setMenuOpen(menu: ComposerMenu, next: boolean): void {
    if (next) {
      if (menu === "projects" && mode !== "draft") return;
      popup.reset();
      activeMenu = menu;
    } else if (activeMenu === menu) {
      activeMenu = null;
    }
  }

  export function openParameterMenu(menu: ComposerMenu): void {
    setMenuOpen(menu, true);
  }

  export function appendScheduleQuote(node: string, id: string, text: string): boolean {
    if (!canWriteSession || node !== nodeId || id !== session?.id ||
        node !== sessionStore.activeNodeId || id !== sessionStore.activeSessionId ||
        sessionDraft.submitting || pending || sessionDraft.pendingHandoff) return false;
    const next = sessionDraft.text ? sessionDraft.text + "\n\n" + text : text;
    setActiveDraftText(next);
    restoreTextareaCursor(next.length, true);
    return true;
  }

  export function hasOpenOverlay(): boolean {
    return (
      activeMenu !== null ||
      actionMenuOpen ||
      activePopupOpen ||
      previewTarget !== null ||
      applyRestartSnapshot !== null ||
      secretPanelOpen
    );
  }

  export function handleStopSession(): boolean {
    if (
      mode !== "session" ||
      !canStop ||
      sessionStore.stopPending ||
      sessionStore.stopPhase === "uncertain"
    ) {
      return false;
    }
    void actionRunner.stop(getActionContext());
    return true;
  }

  function openApplyRestartModal(triggerEl?: HTMLElement | null): void {
    if (mode !== "session" || !nodeId || !session) return;
    activeMenu = null;
    applyRestartTriggerEl = triggerEl ?? null;
    applyRestartSnapshot = captureSavedSessionSettings(nodeId, session);
  }

  function confirmApplyRestart(): void {
    const snap = applyRestartSnapshot;
    if (!snap || !matchesApplyRestartSnapshot(snap)) {
      applyRestartSnapshot = null;
      return;
    }
    if (!applyRestartAvailability.allowed || sessionStore.restarting) return;
    applyRestartSnapshot = null;
    void sessionStore.restart();
  }

  function restoreFocusAfterHiddenAccessTrigger(key: string): void {
    void tick().then(() => {
      if (lastTargetKey !== key || isUsableFocusTarget(document.activeElement)) return;
      if (isFocusableElement(addButtonEl)) {
        restoreFocusWithoutTooltip(addButtonEl);
      }
    });
  }

  function handleSelectHarness(nextHarness: string): void {
    if (mode === "draft") {
      validationError = null;
      firstSend.setHarness(nextHarness);
      return;
    }
    if (!nodeId || !session) return;
    if (nextHarness === session.harness) {
      composer.clearPendingHandoff(nodeId, session.id);
      return;
    }
    const targetCap = sessionNode?.capabilities.find((c) => c.harness === nextHarness);
    const defaultModel = targetCap ? pickDefaultModel(targetCap) : null;
    const modelId = defaultModel?.id ?? targetCap?.defaultModelId ?? null;
    const thinkingLevel = resolveThinkingLevelForModel(targetCap, defaultModel, null);
    const serviceTier = resolveServiceTierForModel(targetCap, defaultModel, null);
    const permissionMode = resolveHandoffPermissionMode(
      session.permissionMode ?? null,
      capabilities,
      targetCap,
    );
    composer.setPendingHandoff(nodeId, session.id, {
      harness: nextHarness,
      modelId,
      thinkingLevel,
      serviceTier,
      permissionMode,
    });
  }

  function handleParamChange(
    field: ParamEditField,
    value: string | null,
  ): void | Promise<boolean> {
    if (mode === "draft") {
      validationError = null;
      if (field === "permissionMode") {
        const willHideTrigger =
          value === null && (modeView.params.activeCapability?.permissionModes.length ?? 0) === 0;
        const key = targetKey;
        firstSend.setPermissionMode(value);
        if (willHideTrigger) restoreFocusAfterHiddenAccessTrigger(key);
      } else if (field === "modelId") {
        firstSend.setModelId(value);
      } else if (field === "serviceTier") {
        firstSend.setServiceTier(value);
      } else {
        firstSend.setThinkingLevel(value);
      }
      return;
    }
    if (activePendingHandoff && nodeId && session) {
      const targetCap = modeView.params.activeCapability;
      let next = activePendingHandoff;
      if (field === "modelId") {
        const nextModel = targetCap?.models.find((m) => m.id === value) ?? null;
        next = {
          ...activePendingHandoff,
          modelId: value,
          thinkingLevel: resolveThinkingLevelForModel(
            targetCap,
            nextModel,
            activePendingHandoff.thinkingLevel,
          ),
          serviceTier: resolveServiceTierForModel(
            targetCap,
            nextModel,
            activePendingHandoff.serviceTier,
          ),
        };
      } else if (field === "thinkingLevel") {
        next = { ...activePendingHandoff, thinkingLevel: value };
      } else if (field === "serviceTier") {
        next = { ...activePendingHandoff, serviceTier: value };
      } else {
        next = { ...activePendingHandoff, permissionMode: value };
      }
      composer.setPendingHandoff(nodeId, session.id, next);
      return Promise.resolve(true);
    }
    if (!activeParamTarget) return Promise.resolve(false);
    if (value === null && field !== "serviceTier") return Promise.resolve(false);
    return composer.sessionParams.patch(
      sessionStore,
      activeParamTarget,
      field,
      value ?? "",
      {
        canWrite: canWriteSession,
        capabilities: modeView.params.activeCapability,
        currentModelId: modeView.params.modelId,
        currentThinkingLevel: modeView.params.thinkingLevel,
        currentServiceTier: modeView.params.serviceTier,
      },
    );
  }

  function openLocalFilePicker(): void {
    if (attachDisabled) return;
    if (addButtonEl && document.activeElement === addButtonEl) {
      addButtonEl.blur();
    }
    fileInputEl?.click();
  }

  function executeAppCommand(commandId: ComposerCommandId): void {
    if (commandId === "new") onNewSession?.();
    else if (commandId === "model") openParameterMenu("model");
    else if (commandId === "access") openParameterMenu("access");
    else if (commandId === "projects") {
      if (mode === "draft") openParameterMenu("projects");
      else onOpenWorkspace?.();
    } else if (commandId === "files" && !attachDisabled) {
      openLocalFilePicker();
    }
  }

  function tryHandleExactAppCommand(): boolean {
    if (textareaReadonly || editingPreview) return false;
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

  function refreshAndPruneSecretFiles(
    targetNodeId: string,
    targetSessionId: string,
  ): void {
    void composer.secretFiles.refresh(targetNodeId, targetSessionId).then((items) => {
      if (items !== null) {
        composer.pruneSecretFiles(
          targetNodeId,
          targetSessionId,
          items.map((item) => item.id),
        );
      }
    });
  }

  function applyPopupItem(item: ComposerPopupItem): void {
    if (item.disabled) return;
    if (item.kind === "project-submenu") {
      popupRef?.openSubview("projects");
      return;
    }
    if (item.kind === "jira-link") {
      if (jiraConnected === false && onOpenJiraSettings && catalogNodeId) {
        popup.reset();
        onOpenJiraSettings(catalogNodeId, addButtonEl);
        return;
      }
      popupRef?.openSubview("jira");
      return;
    }
    if (item.kind === "mr-link" && !item.value) {
      popupRef?.openSubview("mr");
      return;
    }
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

    if ((item.kind === "harness-command" || item.kind === "harness-skill") && item.value) {
      if (textareaReadonly) return;
      const current = textareaValue;
      const start = wasTrigger && match ? match.start : (textareaEl?.selectionStart ?? current.length);
      const end = wasTrigger && match ? match.end : (textareaEl?.selectionEnd ?? current.length);
      const needsSpace =
        end >= current.length || !/^[\s.,;:!?)\]}"']/.test(current[end] ?? "");
      const inserted = needsSpace ? `${item.value} ` : item.value;
      const replaced = replaceTextRange(current, start, end, inserted);
      popup.dismissAt(replaced.text, replaced.cursor);
      setActiveDraftText(replaced.text);
      restoreTextareaCursor(replaced.cursor, true);
      return;
    }

    if ((item.kind === "project-path" || item.kind === "project-file") && item.value) {
      if (textareaReadonly) return;
      const current = textareaValue;
      const start = wasTrigger && match ? match.start : (textareaEl?.selectionStart ?? current.length);
      const end = wasTrigger && match ? match.end : (textareaEl?.selectionEnd ?? current.length);
      const codeSpan = formatBacktickPath(item.value);
      const needsTrailingSpace =
        item.kind === "project-file" &&
        (end >= current.length || !/^\s/.test(current[end] ?? ""));
      const inserted = needsTrailingSpace ? `${codeSpan} ` : codeSpan;
      const replaced = replaceTextRange(current, start, end, inserted);
      setActiveDraftText(replaced.text);
      restoreTextareaCursor(replaced.cursor, true);
      subviewFileQuery = null;
      return;
    }

    if (item.kind === "local-file" && !attachDisabled) {
      if (wasTrigger && match && !textareaReadonly) {
        const replaced = replaceTextRange(textareaValue, match.start, match.end, "");
        setActiveDraftText(replaced.text);
        restoreTextareaCursor(replaced.cursor, false);
      }
      openLocalFilePicker();
      return;
    }

    if (item.kind === "mr-link" && item.value) {
      if (textareaReadonly) return;
      const snippet = item.value;
      const current = textareaValue;
      const start = wasTrigger && match ? match.start : (textareaEl?.selectionStart ?? current.length);
      const end = wasTrigger && match ? match.end : (textareaEl?.selectionEnd ?? current.length);
      const prefix = start > 0 && !/\s/.test(current[start - 1] ?? "") ? " " : "";
      const replaced = replaceTextRange(current, start, end, `${prefix}${snippet}`);
      setActiveDraftText(replaced.text);
      restoreTextareaCursor(replaced.cursor, true);
      return;
    }

    if (item.kind === "secret-files" && mode === "session" && nodeId && activeSessionId) {
      if (sessionWriteDisabledReason !== null) return;
      secretPanelOpen = true;
      refreshAndPruneSecretFiles(nodeId, activeSessionId);
    }
  }

  function handlePopupNavigationKey(
    event: KeyboardEvent,
    allowExactCommandFallback = false,
  ): boolean {
    return popup.handleKeydown(event, activePopupItems, {
      isTouchPhone: isTouchPhoneInput(isPhone),
      isOpenOverride: activePopupOpen,
      onSelect: applyPopupItem,
      onDisabledEnter: allowExactCommandFallback
        ? () => {
            if (!actionRunner.executing) tryHandleExactAppCommand();
          }
        : undefined,
      buttonEl: addButtonEl,
      textareaEl,
    });
  }

  function toggleMaterialMenu(): void {
    if (addButtonDisabled) return;
    if (popup.toggleButton()) {
      activeMenu = null;
    }
  }

  // --- File ingestion, submission & Stop ---
  function ingestFiles(files: readonly File[]): void {
    if (files.length === 0 || attachDisabled) return;
    if (mode === "draft") {
      firstSend.addFiles(files);
      validationError = null;
      return;
    }
    if (!nodeId || !session) return;
    void composer.uploadFiles(nodeId, session.id, files);
  }

  function handlePaste(event: ClipboardEvent): void {
    const { files, hasPlainText } = extractClipboardFiles(event);
    if (files.length === 0) return;
    if (!hasPlainText) event.preventDefault();
    ingestFiles(files);
  }

  function handleFileChange(event: Event): void {
    const input = event.currentTarget as HTMLInputElement;
    const pickedFiles = input.files ? Array.from(input.files) : [];
    input.value = "";
    if (addButtonEl && document.activeElement === addButtonEl) {
      addButtonEl.blur();
    }
    if (pickedFiles.length > 0) ingestFiles(pickedFiles);
  }

  function handleFirstSendResult(result: FirstSendActionResult): void {
    if (result.kind === "completed") {
      validationError = null;
      onFirstSendCompleted?.(
        result.target,
        result.shouldNavigate,
        firstSend.lastCompletedHandoff ?? undefined,
      );
    } else if (result.kind === "background_started") {
      validationError = null;
      void tick().then(() => {
        if (textareaEl?.isConnected && isFocusableElement(textareaEl)) {
          restoreFocusWithoutTooltip(textareaEl);
        }
      });
    } else if (result.kind === "invalid") {
      validationError = result.reason;
    }
  }

  function getActionContext(): ComposerActionContext {
    return {
      mode,
      nodeId,
      session,
      sessionStore,
      composer,
      firstSend,
      actions: actionsState,
      steerAvailability,
      isBusySession,
      canSubmitDraft,
      draftDisabledReason: mode === "draft" ? modeView.submitDisabledReason : undefined,
      canSubmitSession,
      canContinueAfterStop,
      canSubmitContinue,
      canStop,
      tryHandleExactAppCommand,
      onValidationError: (reason) => {
        validationError = reason;
      },
      onFirstSendResult: handleFirstSendResult,
      onSessionSubmitStarted,
    };
  }

  function syncTextareaCursor(): void {
    captureTextareaSelection();
    popup.syncCursor(textareaEl, textareaReadonly || editingPreview);
  }

  function handleKeydown(event: KeyboardEvent): void {
    if (questionOpen) return;
    if (editingPreview || event.isComposing || isComposing || event.keyCode === 229) return;
    if (handlePopupNavigationKey(event, true)) return;
    actionRunner.handleEnterKeydown(
      event,
      isPhone,
      getActionContext(),
      preferences.submitShortcut,
    );
  }
</script>

<footer
  data-testid="composer-footer"
  data-centered={centered ? "true" : "false"}
  data-mode={mode}
  class="zavod-column-track shrink-0 {centered ? 'bg-transparent py-4' : 'composer-footer-docked bg-bg-canvas pt-2 pb-[1.375rem]'}"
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
        onClearValidationError={() => {
          validationError = null;
          firstSend.clearRecoveryNotice();
        }}
        onContinue={() => void actionRunner.runDraftContinue(getActionContext())}
        onOpenSession={(nId, sId) => onOpenSession?.(nId, sId)}
        onRetryNodes={onRetryNodes ? () => void onRetryNodes({ refresh: true }) : undefined}
      />
      {#if firstSend.pendingAttachmentNames.length > 0 && !firstSend.showRecoveryPanel}
        <div
          role="status"
          data-testid="draft-restored-attachments-notice"
          class="flex items-start justify-between gap-2 rounded-xl border border-border-default bg-bg-surface px-3 py-2 text-xs text-text-secondary"
        >
          <span class="min-w-0 flex-1 break-words [overflow-wrap:anywhere]">
            Файлы до перезагрузки нужно прикрепить заново: {firstSend.pendingAttachmentNames.join(", ")}
          </span>
          <button
            type="button"
            aria-label="Скрыть напоминание о файлах"
            onclick={() => firstSend.clearPendingAttachmentNames()}
            class="shrink-0 rounded p-0.5 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <Icon name="x" size={12} />
          </button>
        </div>
      {/if}
    {:else if nodeId && activeSessionId}
      <SessionSubmissionAlerts
        {commandNotice}
        {sessionDraft}
        {pending}
        {canRepeatPending}
        {draftDiffersFromPending}
        {canWriteSession}
        {sessionWriteDisabledReason}
        stopPhase={sessionStore.stopPhase}
        stopError={sessionStore.stopError}
        restartPhase={sessionStore.restartPhase}
        restartError={sessionStore.restartError}
        resyncing={sessionStore.resyncing}
        canRestartProcess={processRestartAvailability.allowed}
        restartProcessDisabledReason={processRestartAvailability.reason ?? null}
        restartingProcess={sessionStore.restarting}
        showSteerFallbackOffer={!questionOpen && showSteerFallbackOffer}
        steerUnavailableReason={steerAvailability.ok ? null : steerAvailability.reason}
        pendingHandoffBusyTarget={!questionOpen ? pendingHandoffBusyTarget : null}
        {isPhone}
        onCancelPendingHandoff={() =>
          composer.clearPendingHandoff(nodeId, activeSessionId)}
        onDismissCommandNotice={() => (commandNotice = null)}
        onDismissStopError={() => sessionStore.dismissStopError()}
        onReconcileStop={() => sessionStore.reconcileStop()}
        onDismissRestartError={() => sessionStore.dismissRestartError()}
        onReconcileRestart={() => sessionStore.reconcileRestart()}
        onReconcileSession={() =>
          sessionStore.resubscribeAddress(nodeId, activeSessionId, true)}
        onRestartProcess={() => void sessionStore.restart()}
        onQueueOnce={() => void actionRunner.execute("queue", getActionContext())}
        onRetryInput={() => composer.retryInput(nodeId, activeSessionId)}
        onDiscardPending={() => {
          const wasRestartRequired = sessionDraft.restartRequired;
          composer.discardPendingSubmission(nodeId, activeSessionId);
          if (wasRestartRequired) {
            onDismissRestartRequired?.();
          }
        }}
      >
        <SessionParamErrorAlerts
          paramEntry={activeParamEntry}
          activeParams={modeView.params}
          {canWriteSession}
          {isPhone}
          onRetryParamEdit={(field) =>
            void composer.sessionParams.retryFailed(
              sessionStore,
              { nodeId, sessionId: activeSessionId },
              field,
              {
                canWrite: canWriteSession,
                capabilities: modeView.params.activeCapability,
                currentModelId: modeView.params.modelId,
                currentThinkingLevel: modeView.params.thinkingLevel,
                currentServiceTier: modeView.params.serviceTier,
              },
            )}
          onDismissParamEdit={(field) =>
            composer.sessionParams.dismissFailedEdit(
              { nodeId, sessionId: activeSessionId },
              field,
            )}
        />
      </SessionSubmissionAlerts>

      <SessionSecretFilesPanel
        open={!questionOpen && secretPanelOpen}
        items={sessionSecrets?.items ?? []}
        selectedIds={sessionDraft.selectedSecretFileIds}
        loading={sessionSecrets?.loading ?? false}
        saving={sessionSecrets?.saving ?? false}
        busyId={sessionSecrets?.busyId ?? null}
        error={sessionSecrets?.error ?? null}
        canWrite={canWriteSession}
        {isPhone}
        onClose={() => {
          secretPanelOpen = false;
        }}
        onRefresh={() => refreshAndPruneSecretFiles(nodeId, activeSessionId)}
        onCreate={async (params) => {
          const targetNodeId = nodeId;
          const targetSessionId = activeSessionId;
          const createdId = await composer.secretFiles.create(targetNodeId, targetSessionId, params);
          if (createdId) {
            composer.toggleSecretFile(targetNodeId, targetSessionId, createdId);
            return true;
          }
          return false;
        }}
        onToggleSelect={(secretId) => {
          const targetNodeId = nodeId;
          const targetSessionId = activeSessionId;
          composer.toggleSecretFile(targetNodeId, targetSessionId, secretId);
        }}
        onToggleKeepUntilDeleted={(secretId, nextValue) => {
          const targetNodeId = nodeId;
          const targetSessionId = activeSessionId;
          void composer.secretFiles.setKeepUntilDeleted(
            targetNodeId,
            targetSessionId,
            secretId,
            nextValue,
          );
        }}
        onDelete={(secretId) => {
          const targetNodeId = nodeId;
          const targetSessionId = activeSessionId;
          void composer.secretFiles.remove(targetNodeId, targetSessionId, secretId).then((removed) => {
            if (removed) {
              composer.removeSecretFile(targetNodeId, targetSessionId, secretId);
            }
          });
        }}
      />
    {/if}

    <div
      bind:this={fieldBoxEl}
      hidden={questionOpen}
      inert={questionOpen}
      role="group"
      aria-label="Поле ввода сообщения"
      data-testid="composer-field-box"
      data-dragging-files={fileDrop.dragging ? "true" : "false"}
      ondragenter={(e) => fileDrop.onDragEnter(e, attachDisabled)}
      ondragover={(e) => fileDrop.onDragOver(e, attachDisabled)}
      ondragleave={(e) => fileDrop.onDragLeave(e)}
      ondrop={(e) => fileDrop.onDrop(e, ingestFiles)}
      class="composer-field-box relative rounded-composer px-[0.6875rem] pt-[0.625rem] pb-[0.5625rem] transition-[box-shadow,background-color] {fileDrop.dragging
        ? 'is-dragging'
        : ''}"
    >
      {@render discussionOffer?.()}
      {#if showComposerRunline}
        <div class="zavod-composer-runline" aria-hidden="true"></div>
      {/if}
      <ComposerPopup
        bind:this={popupRef}
        open={activePopupOpen}
        listId={popupListId}
        title={activePopupTitle}
        items={activePopupItems}
        projectPaths={materialProjects}
        {projectFileMatches}
        {projectFilesLoading}
        wideMode={isCommandPopup || isSkillPopup || isAtTriggerPopup}
        preferredSide={centered ? "bottom" : "top"}
        activeIndex={popup.activeIndex}
        anchorEl={popup.source === "button" ? addButtonEl : fieldBoxEl}
        emptyText={activePopupEmptyText}
        footerNote={activePopupFooterNote}
        {isPhone}
        ignoreOutsideEl={addButtonEl}
        {textareaEl}
        keepOpenOnTextareaClick={popup.source === "trigger"}
        onSelect={applyPopupItem}
        {atlassian}
        jiraNodeId={catalogNodeId}
        {jiraConnected}
        currentTaskKey={mode === "draft" ? (firstSend.draft.task?.key ?? null) : (session?.task?.key ?? null)}
        onOpenJiraSettings={onOpenJiraSettings && catalogNodeId
          ? () => {
              popup.reset();
              onOpenJiraSettings(catalogNodeId, addButtonEl);
            }
          : undefined}
        onSelectTask={(mode === "draft" ? !firstSend.isLaunchLocked : canWriteSession)
          ? async (nextTask) => {
              subviewFileQuery = null;
              popup.close({ buttonEl: addButtonEl, textareaEl });
              if (mode === "draft") {
                firstSend.setTask(nextTask);
                return;
              }
              commandNotice = null;
              const reqTargetKey = targetKey;
              const reqGen = sessionStore.openGeneration;
              try {
                const res = await sessionStore.patchSession({ taskPatch: { task: nextTask } });
                if (targetKey !== reqTargetKey || sessionStore.openGeneration !== reqGen) {
                  return;
                }
                if (!res) {
                  commandNotice = "Не удалось прикрепить задачу к сессии.";
                }
              } catch (err) {
                if (targetKey !== reqTargetKey || sessionStore.openGeneration !== reqGen) {
                  return;
                }
                commandNotice =
                  err instanceof Error && err.message.trim()
                    ? err.message
                    : "Не удалось прикрепить задачу к сессии.";
              }
            }
          : undefined}
        onProjectFileQueryChange={(q) => {
          subviewFileQuery = q;
        }}
        onInsertReference={(refText) => {
          if (!refText.trim()) return;
          popup.reset();
          subviewFileQuery = null;
          if (textareaReadonly) return;
          const current = textareaValue;
          const start = textareaEl?.selectionStart ?? current.length;
          const end = textareaEl?.selectionEnd ?? current.length;
          const separator = refText.includes("\n") ? "\n" : " ";
          const needsSeparator = (ch: string) => ch && (separator === "\n" ? ch !== "\n" : !/\s/.test(ch));
          const prefix = needsSeparator(current[start - 1] ?? "") ? separator : "";
          const suffix = needsSeparator(current[end] ?? "") ? separator : "";
          const replaced = replaceTextRange(current, start, end, `${prefix}${refText}${suffix}`);
          setActiveDraftText(replaced.text);
          restoreTextareaCursor(replaced.cursor, true);
        }}
        onHoverIndex={(idx) => {
          popup.activeIndex = idx;
        }}
        onClose={(opts) => {
          subviewFileQuery = null;
          popup.close(
            opts?.restoreFocus === false
              ? undefined
              : { buttonEl: addButtonEl, textareaEl },
          );
        }}
      />

      {#if mode === "draft" && draftVisibleFiles.length > 0}
        <DraftFilesList
          {firstSend}
          files={draftVisibleFiles}
          {isPhone}
          onPreviewFile={(item: FirstSendFile, idx: number, triggerEl: HTMLElement | null) => {
            previewTriggerEl = triggerEl;
            previewTarget = buildDraftFilePreviewTarget(item, idx);
          }}
          onFilesChanged={() => {
            validationError = null;
          }}
        />
      {:else if mode === "session" && nodeId && activeSessionId}
        <SessionAttachmentsList
          uploads={sessionDraft.uploads}
          canWrite={canWriteSession}
          {isPhone}
          resolveAttachmentUrl={(att: AttachmentRef) =>
            wsConnected && att.id
              ? `/api/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(activeSessionId)}/uploads/${encodeURIComponent(att.id)}/content`
              : null}
          onPreview={(item: SessionUploadItem, triggerEl: HTMLElement | null) => {
            previewTriggerEl = triggerEl;
            previewTarget = buildSessionUploadPreviewTarget(item);
          }}
          onReconcile={(localId) =>
            void composer.reconcileUpload(nodeId, activeSessionId, localId)}
          onCancel={(localId) => composer.cancelUpload(nodeId, activeSessionId, localId)}
          onRetry={(localId) =>
            void composer.retryUpload(nodeId, activeSessionId, localId)}
          onReuploadAsNew={(localId) =>
            void composer.reuploadAsNew(nodeId, activeSessionId, localId)}
          onRemove={(localId) => composer.removeUpload(nodeId, activeSessionId, localId)}
        />
      {/if}

      <textarea
        autocomplete="off"
        bind:this={textareaEl}
        rows={1}
        value={textareaValue}
        oncompositionstart={() => {
          isComposing = true;
        }}
        oncompositionend={() => {
          isComposing = false;
        }}
        onbeforeinput={(e) => {
          const box = e.currentTarget;
          if (box.value && box.selectionStart === box.selectionEnd && e.inputType?.startsWith("insert")) return;
          // Undo, deletion or replacement can briefly shrink the field when
          // a wrapped placeholder reappears, clamping the feed offset.
          // Hold through rapid edits in this frame, even if input is cancelled.
          box.style.minHeight = box.getBoundingClientRect().height + "px";
          requestAnimationFrame(() => { box.style.minHeight = ""; });
        }}
        oninput={(e) => {
          if (textareaReadonly) return;
          setActiveDraftText(e.currentTarget.value);
          syncTextareaCursor();
        }}
        onselect={syncTextareaCursor}
        onkeyup={syncTextareaCursor}
        onmouseup={syncTextareaCursor}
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
        placeholder={editingPreview ? "Напишите черновик…" : modeView.placeholder}
        class="composer-textarea block w-full [field-sizing:content] {centered
          ? 'min-h-[3.70875rem]'
          : 'min-h-[2.25rem]'} max-h-[28dvh] overflow-y-auto resize-none rounded-lg border-0 bg-transparent px-[0.3125rem] py-[0.375rem] text-base leading-[1.48] text-text-primary placeholder:text-text-muted focus:outline-none read-only:opacity-60"
      ></textarea>

      <div
        data-testid="composer-controls-row"
        class="composer-controls-row mt-[0.5rem] flex items-center justify-between gap-[0.3125rem] {isPhone
          ? 'flex-nowrap'
          : 'flex-wrap'}"
      >
        <div class="flex min-w-0 items-center gap-[0.3125rem] {isPhone ? 'shrink-0' : ''}">
          <input
            bind:this={fileInputEl}
            type="file"
            multiple
            class="hidden"
            onchange={handleFileChange}
          />
          <Tooltip
            text="Добавить материалы"
            detail={attachDisabled ? modeView.attachDisabledReason : undefined}
            disabled={activePopupOpen}
            placement="top"
          >
            <button
              bind:this={addButtonEl}
              type="button"
              data-testid="composer-add"
              disabled={addButtonDisabled}
              aria-haspopup="listbox"
              aria-expanded={activePopupOpen && !isCommandPopup && !isSkillPopup ? "true" : "false"}
              aria-controls={activePopupOpen && activePopupItems.length > 0 ? popupListId : undefined}
              onclick={toggleMaterialMenu}
              onkeydown={(e) => handlePopupNavigationKey(e)}
              aria-label="Добавить материалы"
              class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {activePopupOpen && !isCommandPopup && !isSkillPopup
                ? 'bg-bg-elevated text-text-primary'
                : ''} {isPhone ? 'h-11 w-11' : 'h-8 w-8'}"
            >
              <Icon name="plus" size={16} />
            </button>
          </Tooltip>

          <ComposerAccessMenu
            bind:open={() => activeMenu === "access", (v) => setMenuOpen("access", v)}
            modes={modeView.params.activeCapability?.permissionModes ?? []}
            permissionModeKinds={modeView.params.activeCapability?.permissionModeKinds}
            value={modeView.params.permissionMode}
            hasCapability={Boolean(modeView.params.activeCapability)}
            metadataChanged={modeView.params.permissionModeMetadataChanged}
            requireSelection={mode === "draft"}
            disabled={paramsDisabled}
            disabledReason={modeView.paramsDisabledReason}
            fieldState={activeParamEntry.permissionMode}
            canClear={mode === "draft"}
            refreshingCapabilities={nodesLoading}
            onRefreshCapabilities={onRetryNodes}
            {isPhone}
            onChange={(nextMode) => handleParamChange("permissionMode", nextMode)}
          />

          {#if mode === "session" && nodeId && activeSessionId}
            {@const selectedSecretCount = sessionDraft.selectedSecretFileIds.length}
            {@const knownSecretCount = sessionSecrets?.items.length ?? 0}
            {@const secretsDisabledReason = sessionWriteDisabledReason ?? undefined}
            {@const secretsDisabled = secretsDisabledReason !== undefined}
            {#if secretPanelOpen || selectedSecretCount > 0 || knownSecretCount > 0}
              <Tooltip
                text="Секретные файлы задачи"
                detail={secretsDisabled
                  ? secretsDisabledReason
                  : selectedSecretCount > 0
                    ? `Выбрано: ${selectedSecretCount}`
                    : undefined}
                disabled={activePopupOpen}
                placement="top"
              >
                <button
                  type="button"
                  data-testid="composer-secrets-btn"
                  disabled={secretsDisabled}
                  aria-expanded={secretPanelOpen ? "true" : "false"}
                  aria-label="Секретные файлы задачи"
                  onclick={() => {
                    if (secretsDisabled) return;
                    const nextOpen = !secretPanelOpen;
                    secretPanelOpen = nextOpen;
                    if (nextOpen) {
                      refreshAndPruneSecretFiles(nodeId, activeSessionId);
                    }
                  }}
                  class="relative inline-flex shrink-0 items-center justify-center rounded-md transition-colors hover:bg-bg-hover hover:text-text-primary hover:opacity-100 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {secretPanelOpen ||
                  selectedSecretCount > 0
                    ? 'bg-bg-elevated text-text-primary opacity-100'
                    : 'text-text-muted opacity-55'} {isPhone ? 'h-11 w-11' : 'h-8 w-8'}"
                >
                  <Icon name="lock-keyhole" size={14} />
                  {#if selectedSecretCount > 0}
                    <span
                      data-testid="composer-secrets-count"
                      class="absolute -top-0.5 -right-0.5 flex h-4 min-w-[1rem] items-center justify-center rounded-full bg-accent px-1 text-[0.625rem] font-semibold text-text-primary"
                    >
                      {selectedSecretCount}
                    </span>
                  {/if}
                </button>
              </Tooltip>
            {/if}
          {/if}
        </div>

        <div
          class="flex min-w-0 items-center {isPhone
            ? 'flex-1 justify-end gap-1'
            : 'shrink-0 gap-1.5'}"
        >
          <ComposerModelMenu
            bind:open={() => activeMenu === "model", (v) => setMenuOpen("model", v)}
            {mode}
            params={modeView.params}
            disabled={paramsDisabled}
            disabledReason={modeView.paramsDisabledReason}
            modelState={activeParamEntry.modelId}
            thinkingState={activeParamEntry.thinkingLevel}
            serviceTierState={activeParamEntry.serviceTier}
            runtimeComparison={activePendingHandoff ? null : runtimeComparison}
            restartAvailability={applyRestartAvailability}
            refreshingCapabilities={nodesLoading}
            onRefreshCapabilities={onRetryNodes}
            {isPhone}
            onRequestApplyRestart={openApplyRestartModal}
            onSelectHarness={handleSelectHarness}
            onChange={(field, value) => handleParamChange(field, value)}
          />

          <ComposerActionControl
            {mode}
            bind:menuOpen={actionMenuOpen}
            actions={actionsState}
            targetKey={actionTargetKey}
            editVersion={actionRunner.draftEditVersion}
            {isPhone}
            submitShortcut={preferences.submitShortcut}
            onExecute={(kind) => void actionRunner.execute(kind, getActionContext())}
          />
        </div>
      </div>
    </div>

    {#if mode === "draft" && !animateFirstSendGlide}
      <DraftLaunchBar
        {firstSend}
        onRetry={() => void actionRunner.execute("send", getActionContext())}
        {nodes}
        {nodesLoaded}
        {nodesLoading}
        {nodesError}
        {isPhone}
        bind:projectsMenuOpen={() => activeMenu === "projects", (v) => setMenuOpen("projects", v)}
        bind:taskMenuOpen={() => activeMenu === "task", (v) => setMenuOpen("task", v)}
        {atlassian}
        {onOpenPeers}
        {onOpenJiraSettings}
      />
    {:else if transition.fadingLaunchLabels}
      <div
        aria-hidden="true"
        data-testid="draft-launch-bar-exit"
        onanimationend={(e) => {
          if (e.target === e.currentTarget) transition.clearFade();
        }}
        class="zavod-draft-bar-exit pointer-events-none absolute top-full right-0 left-0 mt-2 flex flex-wrap items-center gap-2 pl-1 select-none"
      >
        {#each transition.fadingLaunchLabels as label, index (index)}
          <span
            class="inline-flex max-w-[12.5rem] items-center rounded-lg px-2 text-sm leading-[1.26875rem] text-text-secondary truncate {isPhone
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
        ? "Создание сессии и отправка сообщения…"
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

  <ApplySettingsRestartModal
    snapshot={applyRestartSnapshot}
    capabilities={modeView.params.activeCapability}
    openDialogsCount={mode === "session" ? sessionStore.openDialogs.length : 0}
    queueCount={mode === "session" ? sessionStore.queue.length : 0}
    queuePaused={mode === "session" && Boolean(session?.queuePaused)}
    restartAvailability={applyRestartAvailability}
    restarting={sessionStore.restarting}
    {isPhone}
    onConfirm={confirmApplyRestart}
    onCancel={() => {
      applyRestartSnapshot = null;
    }}
    onAfterClose={() => {
      const targetEl = applyRestartTriggerEl;
      applyRestartTriggerEl = null;
      restoreFocusWithoutTooltip(targetEl?.isConnected ? targetEl : textareaEl);
    }}
  />
</footer>

<style>
  /* Keep the sweep strictly on a GPU-composited transform layer inside a plain
     rounded clip, and knock out the interior with an opaque ::after cover
     instead of CSS mask-composite: subtract, which can stall repaints on
     mobile Chromium. */
  .zavod-composer-runline {
    position: absolute;
    inset: 0 0 auto;
    height: min(2.5rem, calc(100% - 2px));
    pointer-events: none;
    z-index: -1;
    overflow: hidden;
    contain: layout paint;
    border-top-left-radius: var(--composer-top-radius);
    border-top-right-radius: var(--composer-top-radius);
  }

  .zavod-composer-runline::before {
    content: "";
    position: absolute;
    inset: 0;
    z-index: 0;
    background: radial-gradient(
      20% 95% at 50% 0%,
      #66d9a5 0%,
      rgb(102 217 165 / 0) 100%
    );
    will-change: transform;
    animation: composer-sweep 3s infinite alternate;
  }

  .zavod-composer-runline::after {
    content: "";
    position: absolute;
    inset: 2px 2px 0;
    z-index: 1;
    border-top-left-radius: max(0px, calc(var(--composer-top-radius) - 2px));
    border-top-right-radius: max(0px, calc(var(--composer-top-radius) - 2px));
    background-color: var(--composer-bg, #101010);
    transition: background-color 150ms cubic-bezier(0.4, 0, 0.2, 1);
  }

  @keyframes composer-sweep {
    0% {
      transform: translate3d(-50%, 0, 0);
      animation-timing-function: cubic-bezier(0.5, 0, 0.67, 0.34);
    }
    22% {
      transform: translate3d(-36%, 0, 0);
      animation-timing-function: linear;
    }
    78% {
      transform: translate3d(36%, 0, 0);
      animation-timing-function: cubic-bezier(0.33, 0.66, 0.5, 1);
    }
    100% {
      transform: translate3d(50%, 0, 0);
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-composer-runline::before {
      animation: none;
      will-change: auto;
      background: linear-gradient(
        180deg,
        #66d9a5 55%,
        rgb(102 217 165 / 0) 95%
      );
      opacity: 0.55;
    }
  }

  .composer-field-box {
    --composer-bg: var(--zavod-bg-field);
    --composer-top-radius: var(--message-top-radius, var(--zavod-radius-composer));
    border-top-left-radius: var(--composer-top-radius);
    border-top-right-radius: var(--composer-top-radius);
    background-color: var(--composer-bg);
    box-shadow: inset 0 0 0 1px var(--zavod-border-default);
    isolation: isolate;
    overflow: clip;
    overflow-clip-margin: 0;
  }

  .composer-field-box[hidden] {
    display: none;
  }

  .composer-footer-docked {
    padding-top: var(--question-gap, 0.5rem);
  }

  .composer-field-box:focus-within {
    box-shadow: inset 0 0 0 1px var(--zavod-border-strong);
  }

  .composer-field-box.is-dragging {
    --composer-bg: var(--zavod-bg-surface);
    box-shadow: inset 0 0 0 1px var(--zavod-status-running);
  }

  .composer-field-box :global(button:focus-visible) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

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

  @container zavod-permission-pane (max-height: 480px) {
    .composer-footer-docked {
      padding-top: var(--question-gap, 0.375rem);
      padding-bottom: 0.5rem;
    }

    .composer-field-box {
      padding-top: 0.375rem;
      padding-bottom: 0.375rem;
    }

    .composer-textarea {
      min-height: 1.875rem;
      max-height: 2rem;
    }

    .composer-controls-row {
      margin-top: 0.375rem;
    }
  }
</style>
