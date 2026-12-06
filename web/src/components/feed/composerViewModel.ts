import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
import type { ComposerPopupSource } from "../../lib/composerPopupController.svelte.js";
import {
  UNAVAILABLE_SKILLS_NOTE,
  type BuildCommandItemsOptions,
} from "../../lib/composerTriggers.js";
import { findContinuationBlocker } from "../../lib/firstSendRecovery.js";
import { validateLaunchDraft } from "../../lib/firstSendState.js";
import { getIncompleteUploadsBlocker } from "../../lib/sessionUploads.js";
import type { SessionDraft } from "../../stores/composer.svelte.js";
import type { FirstSendStore } from "../../stores/firstSend.svelte.js";

export interface ComposerModeView {
  readonly placeholder: string;
  readonly submitDisabledReason: string | undefined;
  readonly attachDisabledReason: string | undefined;
  readonly paramsDisabledReason: string | undefined;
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
  const permissionModesCount = activeCapability?.permissionModes.length ?? 0;

  let placeholder = "С чего начнём?";
  if (firstSend.isTextLocked) {
    placeholder = firstSend.busy
      ? "Отправка сообщения…"
      : "Ввод временно заблокирован для текущей попытки.";
  } else if (!wsConnected) {
    placeholder = "Нет соединения с сервером. Можно редактировать черновик…";
  } else if (draftNode && draftNode.state !== "online") {
    placeholder = "Выбранная машина не в сети. Можно редактировать черновик…";
  }

  let submitDisabledReason: string | undefined;
  if (firstSend.busy) {
    submitDisabledReason = "Отправка сообщения…";
  } else if (!wsConnected) {
    submitDisabledReason = "Нет соединения с сервером. Текст остался в этой вкладке.";
  } else if (firstSend.attempt) {
    submitDisabledReason =
      !draftNode || draftNode.state !== "online"
        ? "Исходная машина не в сети. Текст остался в этой вкладке."
        : (findContinuationBlocker(
            firstSend.attempt,
            firstSend.files,
            firstSend.targetNodeSupportsRecovery,
          ) ?? undefined);
  } else if (!firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.loading) {
    submitDisabledReason = "Загрузка списка машин…";
  } else if (!firstSend.draft.nodeId && !nodesStatus.loaded && nodesStatus.error) {
    submitDisabledReason =
      "Не удалось загрузить список машин. Повторите загрузку или выберите машину.";
  } else {
    const checked = validateLaunchDraft(firstSend.draft, draftNode, firstSend.files);
    submitDisabledReason = checked.ok ? undefined : checked.reason;
  }

  const attachDisabledReason = firstSend.busy
    ? "Выполняется отправка…"
    : firstSend.isInputFrozen
      ? "Ввод зафиксирован для текущей попытки"
      : undefined;

  let paramsDisabledReason: string | undefined;
  if (firstSend.isLaunchLocked) {
    paramsDisabledReason = "Параметры запуска зафиксированы для текущей попытки";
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

  const modelDisabledReason =
    paramsDisabledReason ??
    (capabilitiesList.length === 0
      ? "Модели недоступны для выбранной машины"
      : undefined);
  const accessDisabledReason =
    paramsDisabledReason ??
    (permissionModesCount === 0 ? "Режимы доступа недоступны" : undefined);

  return {
    placeholder,
    submitDisabledReason,
    attachDisabledReason,
    paramsDisabledReason,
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
    readonly nodeSupportsDedup: boolean;
    readonly hasWorkspaceHandler: boolean;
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
  } else if (sessionDraft.submitting) {
    placeholder = "Отправка сообщения…";
  } else if (canWrite) {
    placeholder = opts.isBusySession
      ? "Session is running — queue next instruction" +
        (capabilities?.supportsSteer ? " or steer active turn..." : "...")
      : "Send instruction to session...";
  } else {
    placeholder = `${effectiveWriteDisabledReason}. Можно редактировать черновик.`;
  }

  let submitDisabledReason: string | undefined;
  if (effectiveWriteDisabledReason) {
    submitDisabledReason = effectiveWriteDisabledReason;
  } else if (sessionDraft.submitting) {
    submitDisabledReason = "Sending message...";
  } else if (sessionDraft.outcomeUncertain) {
    submitDisabledReason = "Resolve or dismiss the uncertain submission first";
  } else {
    const uploadBlocker = getIncompleteUploadsBlocker(
      sessionDraft.uploads,
      opts.nodeSupportsDedup,
    );
    if (uploadBlocker) {
      submitDisabledReason = uploadBlocker;
    } else if (!opts.hasInput) {
      submitDisabledReason = "Enter a message or attach a file";
    }
  }

  const writeReason = effectiveWriteDisabledReason ?? undefined;
  const permissionModesCount = capabilities?.permissionModes.length ?? 0;
  const modelDisabledReason =
    writeReason ?? (!capabilities ? "Модели недоступны для этой сессии" : undefined);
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
    attachDisabledReason: writeReason,
    paramsDisabledReason: writeReason,
    commandBuildBase: {
      mode: "session",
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

export function resolvePopupFooterNote(
  isCommandPopup: boolean,
  popupSource: ComposerPopupSource,
  mode: "draft" | "session",
  materialProjectsCount: number,
): string | undefined {
  if (isCommandPopup) return UNAVAILABLE_SKILLS_NOTE;
  if (popupSource === "button" && materialProjectsCount === 0) {
    return mode === "draft"
      ? "Проекты не выбраны. Выберите их ниже, чтобы вставлять пути."
      : "К сессии не прикреплены проекты.";
  }
  return undefined;
}
