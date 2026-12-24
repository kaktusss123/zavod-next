import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
import {
  UNAVAILABLE_COMMANDS_NOTE,
  type BuildCommandItemsOptions,
} from "../../lib/composerTriggers.js";
import { formatExecutorLabel } from "../../lib/executionSettings.js";
import { validateLaunchDraft } from "../../lib/firstSendState.js";
import { findContinuationBlocker } from "../../lib/firstSendTransitions.js";
import { launchProblem } from "../../lib/harnessAvailability.js";
import { hasPermissionModeMetadataConflict } from "../../lib/permissionModes.js";
import { getIncompleteUploadsBlocker } from "../../lib/sessionUploads.js";
import type { SessionDraft } from "../../stores/composer.svelte.js";
import type { FirstSendStore } from "../../stores/firstSend.svelte.js";

export interface ComposerParamsView {
  readonly capabilitiesList: readonly Capabilities[];
  readonly activeCapability: Capabilities | undefined;
  readonly catalogKnown: boolean;
  readonly harness: string | null;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly serviceTier: string | null;
  readonly permissionMode: string | null;
  readonly permissionModeMetadataChanged: boolean;
}

export interface ComposerModeView {
  readonly placeholder: string;
  readonly submitDisabledReason: string | undefined;
  readonly continueDisabledReason?: string | undefined;
  readonly attachDisabledReason: string | undefined;
  readonly paramsDisabledReason: string | undefined;
  readonly params: ComposerParamsView;
  readonly commandBuildBase: Omit<BuildCommandItemsOptions, "query">;
}

export interface DraftNodesStatus {
  readonly loaded: boolean;
  readonly loading: boolean;
  readonly error: string | null;
}

export function buildDraftComposerView(
  firstSend: FirstSendStore,
  draftNode: NodeInfo | undefined,
  wsConnected: boolean,
  nodesStatus: DraftNodesStatus,
): ComposerModeView {
  const capabilitiesList = draftNode?.capabilities ?? [];
  const activeCapability = capabilitiesList.find(
    (c) => c.harness === firstSend.draft.harness,
  );
  const catalogKnown = Boolean(draftNode && draftNode.state === "online");
  const permissionModesCount = activeCapability?.permissionModes.length ?? 0;

  const draftIntakeRoute = draftNode
    ? firstSend.getNodeIntakeRoute(draftNode.nodeId)
    : undefined;
  const draftUnsupported = draftIntakeRoute?.kind === "unsupported";

  let placeholder = "С чего начнём? · / команды, @ файлы, $ навыки";
  if (firstSend.isTextLocked) {
    placeholder = firstSend.busy
      ? firstSend.activity === "reconciling"
        ? "Проверяем состояние прежней попытки…"
        : "Отправка сообщения…"
      : "Ввод временно заблокирован для текущей попытки.";
  } else if (!wsConnected) {
    placeholder = "Нет соединения с сервером. Можно редактировать черновик…";
  } else if (draftNode && draftNode.state !== "online") {
    placeholder = "Выбранная машина не в сети. Можно редактировать черновик…";
  } else if (draftUnsupported) {
    placeholder =
      "Выбранная машина не поддерживает защищённый приём команд — доступен только просмотр.";
  }

  let submitDisabledReason: string | undefined;
  if (firstSend.busy) {
    submitDisabledReason =
      firstSend.activity === "reconciling"
        ? "Проверяем состояние прежней попытки…"
        : "Отправка сообщения…";
  } else if (!wsConnected) {
    submitDisabledReason = "Нет соединения с сервером. Текст остался в этой вкладке.";
  } else if (firstSend.attempt) {
    submitDisabledReason =
      !draftNode || draftNode.state !== "online"
        ? "Исходная машина не в сети. Текст остался в этой вкладке."
        : draftUnsupported
          ? "Выбранная машина не поддерживает защищённый приём команд — доступен только просмотр."
          : (findContinuationBlocker(firstSend.attempt, firstSend.files) ?? undefined);
  } else if (!firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.loading) {
    submitDisabledReason = "Загрузка списка машин…";
  } else if (!firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.error) {
    submitDisabledReason =
      "Не удалось загрузить список машин. Повторите загрузку или выберите машину.";
  } else {
    const checked = validateLaunchDraft(
      firstSend.draft,
      draftNode,
      firstSend.files,
      false,
      draftIntakeRoute,
    );
    submitDisabledReason = checked.ok ? undefined : checked.reason;
  }

  const attachDisabledReason = firstSend.busy
    ? "Выполняется отправка…"
    : firstSend.isInputFrozen
      ? "Ввод зафиксирован для текущей попытки"
      : undefined;

  let paramsDisabledReason: string | undefined;
  if (firstSend.busy) {
    paramsDisabledReason = "Параметры запуска зафиксированы на время отправки";
  } else if (firstSend.attempt !== null) {
    paramsDisabledReason =
      "Параметры запуска зафиксированы для текущей попытки. Чтобы изменить их, нажмите «Начать заново».";
  } else if (!draftNode) {
    paramsDisabledReason =
      !firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.loading
        ? "Загрузка списка машин…"
        : !firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.error
          ? "Ошибка загрузки списка машин"
          : "Выберите машину";
  } else if (draftNode.state !== "online") {
    paramsDisabledReason = "Выбранная машина не в сети";
  }

  const hasStaleHarness =
    catalogKnown &&
    firstSend.draft.harness !== null &&
    !activeCapability;
  const hasStalePermissionMode =
    activeCapability !== undefined &&
    firstSend.draft.permissionMode !== null &&
    !activeCapability.permissionModes.includes(firstSend.draft.permissionMode);

  const modelDisabledReason =
    paramsDisabledReason ??
    (capabilitiesList.length === 0 && !hasStaleHarness
      ? "Модели недоступны для выбранной машины"
      : undefined);
  const accessDisabledReason =
    paramsDisabledReason ??
    (permissionModesCount === 0 && !hasStalePermissionMode
      ? "Режимы доступа недоступны"
      : undefined);

  return {
    placeholder,
    submitDisabledReason,
    attachDisabledReason,
    paramsDisabledReason,
    params: {
      capabilitiesList,
      activeCapability,
      catalogKnown,
      harness: firstSend.draft.harness,
      modelId: firstSend.draft.modelId,
      thinkingLevel: firstSend.draft.thinkingLevel,
      serviceTier: firstSend.draft.serviceTier,
      permissionMode: firstSend.draft.permissionMode,
      permissionModeMetadataChanged: hasPermissionModeMetadataConflict(
        firstSend.draft.permissionMode,
        firstSend.draft.permissionModeKind,
        activeCapability,
      ),
    },
    commandBuildBase: {
      mode: "draft",
      canOpenModel: modelDisabledReason === undefined,
      modelDisabledReason,
      canOpenAccess: accessDisabledReason === undefined,
      accessDisabledReason,
      showProjects: true,
      canOpenProjects: paramsDisabledReason === undefined,
      projectsDisabledReason: paramsDisabledReason,
      canPickFile: attachDisabledReason === undefined,
      fileDisabledReason: attachDisabledReason,
    },
  };
}

export function buildSessionComposerView(
  session: Session | null,
  sessionDraft: SessionDraft,
  capabilities: Capabilities | undefined,
  opts: {
    readonly rawWriteDisabledReason: string | null;
    readonly isBusySession: boolean;
    readonly hasInput: boolean;
    readonly hasWorkspaceHandler: boolean;
    readonly newSessionDisabledReason?: string;
    readonly sessionNode?: NodeInfo;
  },
): ComposerModeView {
  const effectiveWriteDisabledReason = session
    ? opts.rawWriteDisabledReason
    : (opts.rawWriteDisabledReason ?? "Загрузка снимка сессии…");
  const canWrite = session !== null && effectiveWriteDisabledReason === null;

  let placeholder: string;
  if (!session) {
    placeholder = opts.rawWriteDisabledReason
      ? `${opts.rawWriteDisabledReason}. Ввод станет доступен после загрузки сессии.`
      : "Загрузка сессии… Ввод станет доступен после получения снимка.";
  } else if (canWrite) {
    placeholder = "Сообщение агенту · / команды, @ файлы, $ навыки";
  } else {
    placeholder = `${effectiveWriteDisabledReason}. Можно редактировать черновик.`;
  }

  const pendingHandoff =
    session &&
    sessionDraft.pendingHandoff &&
    sessionDraft.pendingHandoff.harness !== session.harness
      ? sessionDraft.pendingHandoff
      : null;

  let baseSubmitBlocker: string | undefined;
  if (effectiveWriteDisabledReason) {
    baseSubmitBlocker = effectiveWriteDisabledReason;
  } else if (sessionDraft.submitting) {
    baseSubmitBlocker = "Отправка сообщения…";
  } else if (sessionDraft.outcomeUncertain) {
    baseSubmitBlocker = sessionDraft.ownerUncertain
      ? "Сначала проверьте или скройте предупреждение о прошлой отправке"
      : "Сначала повторите или скройте прошлую отправку";
  } else if (
    sessionDraft.pendingSubmission &&
    !sessionDraft.pendingSubmission.fromDraft
  ) {
    baseSubmitBlocker = "Сначала повторите или скройте прошлую отправку";
  } else if (opts.isBusySession && pendingHandoff) {
    baseSubmitBlocker = `Дождитесь завершения хода или нажмите Stop, чтобы передать контекст в ${formatExecutorLabel(pendingHandoff.harness)}`;
  } else {
    const uploadBlocker = getIncompleteUploadsBlocker(sessionDraft.uploads);
    if (uploadBlocker) {
      baseSubmitBlocker = uploadBlocker;
    }
  }
  const submitDisabledReason =
    baseSubmitBlocker ??
    (!opts.hasInput ? "Введите сообщение или прикрепите файл" : undefined);
  const continueDisabledReason = baseSubmitBlocker;

  const writeReason = effectiveWriteDisabledReason ?? undefined;
  const sessionNode = opts.sessionNode;
  const readyNodeCaps =
    session && sessionNode?.supportsSessionHandoff === true
      ? sessionNode.capabilities.filter((cap) => !launchProblem(cap))
      : [];
  let capabilitiesList: Capabilities[];
  if (readyNodeCaps.length > 1) {
    capabilitiesList = [...readyNodeCaps];
    if (
      capabilities &&
      !capabilitiesList.some((cap) => cap.harness === capabilities.harness)
    ) {
      capabilitiesList.unshift(capabilities);
    }
  } else {
    capabilitiesList = session && capabilities ? [capabilities] : [];
  }

  const activeCapability = session
    ? pendingHandoff
      ? (capabilitiesList.find((cap) => cap.harness === pendingHandoff.harness) ??
          sessionNode?.capabilities.find(
            (cap) => cap.harness === pendingHandoff.harness,
          ) ??
          capabilities)
      : capabilities
    : undefined;
  const permissionModesCount = activeCapability?.permissionModes.length ?? 0;
  const modelDisabledReason =
    writeReason ?? (!activeCapability ? "Модели недоступны для этой сессии" : undefined);
  const accessDisabledReason =
    writeReason ??
    (permissionModesCount === 0 ? "Режимы доступа недоступны" : undefined);
  const projectsDisabledReason = !opts.hasWorkspaceHandler
    ? "Проекты недоступны на этом экране"
    : !session
      ? "Загрузка снимка сессии…"
      : undefined;

  return {
    placeholder,
    submitDisabledReason,
    continueDisabledReason,
    attachDisabledReason: writeReason,
    paramsDisabledReason: writeReason,
    params: {
      capabilitiesList,
      activeCapability,
      catalogKnown: Boolean(activeCapability),
      harness: pendingHandoff ? pendingHandoff.harness : (session?.harness ?? null),
      modelId: pendingHandoff ? pendingHandoff.modelId : (session?.modelId ?? null),
      thinkingLevel: pendingHandoff
        ? pendingHandoff.thinkingLevel
        : (session?.thinkingLevel ?? null),
      serviceTier: pendingHandoff
        ? pendingHandoff.serviceTier
        : (session?.serviceTier ?? null),
      permissionMode: pendingHandoff
        ? pendingHandoff.permissionMode
        : (session?.permissionMode ?? null),
      permissionModeMetadataChanged: false,
    },
    commandBuildBase: {
      mode: "session",
      newSessionDisabledReason: session ? opts.newSessionDisabledReason : "Загрузка снимка сессии…",
      canOpenModel: modelDisabledReason === undefined,
      modelDisabledReason,
      canOpenAccess: accessDisabledReason === undefined,
      accessDisabledReason,
      showProjects: opts.hasWorkspaceHandler,
      canOpenProjects: projectsDisabledReason === undefined,
      projectsDisabledReason,
      canPickFile: writeReason === undefined,
      fileDisabledReason: writeReason,
    },
  };
}

export type HarnessCatalogStatus = "idle" | "loading" | "loaded" | "unavailable";
export type ComposerPopupMode = "material" | "command" | "skill";

export function resolvePopupFooterNote(
  popupMode: ComposerPopupMode,
  catalogStatus: HarnessCatalogStatus = "unavailable",
): string | undefined {
  if (popupMode === "command") {
    if (catalogStatus === "loading") {
      return "Загружаем команды активной среды…";
    }
    if (catalogStatus === "loaded") {
      return "↑↓ выбор · Tab/Enter вставить · Esc закрыть";
    }
    return UNAVAILABLE_COMMANDS_NOTE;
  }
  if (popupMode === "skill") {
    if (catalogStatus === "loaded") {
      return "↑↓ выбор · Tab/Enter вставить · Esc закрыть";
    }
  }
  return undefined;
}
