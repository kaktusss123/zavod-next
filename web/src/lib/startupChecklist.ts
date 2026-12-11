import type { Schemas, Session } from "../gen/client.js";
import type { FirstSendAttempt, FirstSendFile } from "./firstSendState.js";
import type { XRayTurn } from "./xray.js";

export type StartupStepStatus = "pending" | "active" | "done" | "error";

export interface StartupStep {
  readonly id: string;
  readonly label: string;
  readonly detail?: string;
  readonly status: StartupStepStatus;
}

export interface StartupChecklistInput {
  readonly harness: string | null | undefined;
  readonly projectCount: number;
  readonly sessionCreated: boolean;
  readonly uploadTotal: number;
  readonly uploadAccepted: number;
  readonly uploadFailed?: boolean;
  readonly sessionLoaded: boolean;
  readonly nativeSessionId?: string | null;
  readonly sessionStatus?: Session["status"] | null;
  readonly deliveryState?: Schemas["DeliveryState"] | null;
  readonly hasAgentActivity: boolean;
  readonly terminal?: boolean;
}

export function formatHarnessDisplayName(harness: string | null | undefined): string {
  switch ((harness ?? "").trim().toLowerCase()) {
    case "agy":
      return "Antigravity";
    case "codex":
      return "Codex";
    case "pi":
      return "Pi";
    default:
      return harness?.trim() || "агента";
  }
}

function formatProjectCount(count: number): string {
  const mod10 = count % 10;
  const mod100 = count % 100;
  if (mod10 === 1 && mod100 !== 11) return `${count} проект`;
  if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) {
    return `${count} проекта`;
  }
  return `${count} проектов`;
}

export function summarizeDraftUploads(
  files: readonly FirstSendFile[],
): { total: number; accepted: number; failed: boolean } {
  let total = 0;
  let accepted = 0;
  let failed = false;
  for (const item of files) {
    if (item.status === "removed") continue;
    total += 1;
    if (item.status === "accepted") {
      accepted += 1;
    } else if (
      item.status === "failed" ||
      item.status === "integrity_conflict" ||
      item.status === "uncertain"
    ) {
      failed = true;
    }
  }
  return { total, accepted, failed };
}

export function buildDraftStartupChecklist(
  attempt: FirstSendAttempt | null,
  harness: string | null,
  projectCount: number,
  files: readonly FirstSendFile[],
): readonly StartupStep[] | null {
  const uploads = summarizeDraftUploads(files);
  return buildStartupChecklist({
    harness,
    projectCount,
    sessionCreated: Boolean(attempt?.sessionId),
    uploadTotal: uploads.total,
    uploadAccepted: uploads.accepted,
    uploadFailed: uploads.failed,
    sessionLoaded: false,
    nativeSessionId: null,
    sessionStatus: null,
    deliveryState:
      attempt?.input.kind === "accepted" ? attempt.input.deliveryState : null,
    hasAgentActivity: false,
    terminal: false,
  });
}

export function buildLiveSessionStartupChecklist(
  session: Session | null,
  rootTurns: readonly XRayTurn[],
  projectCount: number,
  openDialogsCount: number,
  handoff?: {
    readonly harness: string | null;
    readonly projectCount: number;
    readonly uploadedCount: number;
  } | null,
): readonly StartupStep[] | null {
  if (!session) {
    if (!handoff) return null;
    return buildStartupChecklist({
      harness: handoff.harness,
      projectCount: handoff.projectCount,
      sessionCreated: true,
      uploadTotal: handoff.uploadedCount,
      uploadAccepted: handoff.uploadedCount,
      sessionLoaded: false,
      nativeSessionId: null,
      sessionStatus: null,
      deliveryState: "dispatching",
      hasAgentActivity: false,
      terminal: false,
    });
  }

  if (rootTurns.length > 1) return null;
  const firstTurn = rootTurns[0];
  if (!firstTurn) {
    if (!handoff) return null;
    return buildStartupChecklist({
      harness: session.harness || handoff.harness,
      projectCount: Math.max(projectCount, handoff.projectCount),
      sessionCreated: true,
      uploadTotal: handoff.uploadedCount,
      uploadAccepted: handoff.uploadedCount,
      sessionLoaded: true,
      nativeSessionId: session.nativeSessionId ?? null,
      sessionStatus: session.status,
      deliveryState: "dispatching",
      hasAgentActivity: false,
      terminal: false,
    });
  }

  const hasAgentActivity =
    openDialogsCount > 0 ||
    firstTurn.assistantMessages.length > 0 ||
    firstTurn.actions.length > 0;
  const terminal =
    firstTurn.status === "completed" ||
    firstTurn.status === "failed" ||
    firstTurn.status === "interrupted" ||
    firstTurn.status === "uncertain" ||
    session.status === "error" ||
    session.status === "interrupted";
  const deliveryState =
    firstTurn.deliveryState ??
    firstTurn.userMessages[0]?.deliveryState ??
    null;

  // Show checklist for an initial session turn only while bootstrapping or dispatching
  // before the agent emits its first visible work.
  const isInitialBootstrap =
    !hasAgentActivity &&
    !terminal &&
    (deliveryState === "dispatching" ||
      !session.nativeSessionId ||
      session.status === "running" ||
      Boolean(handoff));
  if (!isInitialBootstrap) {
    return null;
  }

  const attachmentCount =
    handoff?.uploadedCount ?? firstTurn.userMessages[0]?.attachments?.length ?? 0;

  return buildStartupChecklist({
    harness: session.harness || handoff?.harness,
    projectCount: Math.max(projectCount, handoff?.projectCount ?? 0),
    sessionCreated: true,
    uploadTotal: attachmentCount,
    uploadAccepted: attachmentCount,
    sessionLoaded: true,
    nativeSessionId: session.nativeSessionId ?? null,
    sessionStatus: session.status,
    deliveryState,
    hasAgentActivity,
    terminal,
  });
}

export function buildStartupChecklist(
  input: StartupChecklistInput,
): readonly StartupStep[] | null {
  if (input.hasAgentActivity || input.terminal) {
    return null;
  }

  const steps: StartupStep[] = [];
  const hasProjects = input.projectCount > 0;
  const uploadsDone =
    input.uploadTotal === 0 || input.uploadAccepted >= input.uploadTotal;
  const harnessName = formatHarnessDisplayName(input.harness);
  const harnessReady =
    Boolean(input.nativeSessionId) || input.deliveryState === "delivered";

  steps.push({
    id: "prepare-session",
    label: hasProjects
      ? "Подготовка сессии и рабочего пространства"
      : "Создание сессии",
    detail: hasProjects ? formatProjectCount(input.projectCount) : undefined,
    status: input.sessionCreated ? "done" : "active",
  });

  if (input.uploadTotal > 0) {
    let status: StartupStepStatus = "pending";
    if (input.uploadFailed) {
      status = "error";
    } else if (uploadsDone) {
      status = "done";
    } else if (input.sessionCreated) {
      status = "active";
    }
    steps.push({
      id: "upload-attachments",
      label: "Загрузка вложений",
      detail: `${Math.min(input.uploadAccepted, input.uploadTotal)} из ${input.uploadTotal}`,
      status,
    });
  }

  const canStartHarness = input.sessionCreated && uploadsDone && !input.uploadFailed;
  steps.push({
    id: "launch-harness",
    label: `Запуск процесса ${harnessName}`,
    status: !canStartHarness
      ? "pending"
      : harnessReady
        ? "done"
        : "active",
  });

  steps.push({
    id: "deliver-prompt",
    label:
      input.deliveryState === "delivered"
        ? "Ожидание первого ответа"
        : "Передача сообщения агенту",
    status: !canStartHarness || !harnessReady ? "pending" : "active",
  });

  return steps;
}
