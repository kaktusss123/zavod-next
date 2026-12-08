import type { Dialog } from "../gen/client.js";
import {
  extractUserInputAnswerLines,
  type DialogDeliveryStatusOptions,
  type DialogState,
  type QuestionAnswerLine,
} from "./dialogAnswers.js";
import {
  extractDialogPrompt,
  isUserInputSecretBlocked,
  resolveSecretDialogRedactionLabel,
} from "./dialogs.js";

export interface XRayDialogEntry {
  readonly requestId: string;
  readonly streamId: string;
  readonly seq: number;
  readonly updatedSeq: number;
  readonly createdAt: string;
  readonly resolvedAt?: string;
  readonly prompt: string;
  readonly state: DialogState;
  readonly secretRedacted: boolean;
  readonly lines: readonly QuestionAnswerLine[];
  readonly commandId?: string;
  readonly deliveryAttemptId?: string;
}

export interface XRayDialogSeries {
  kind: "dialog_series";
  id: string;
  entries: XRayDialogEntry[];
}

export interface DialogSeriesSummaryStats {
  readonly totalCount: number;
  readonly answeredCount: number;
  readonly answeringCount: number;
  readonly uncertainCount: number;
  readonly failedCount: number;
  readonly closedCount: number;
}

export function buildDialogHistoryEntry(
  dialog: Dialog,
  seq: number,
  meta?: {
    readonly commandId?: string;
    readonly deliveryAttemptId?: string;
    readonly firstSeq?: number;
  },
): XRayDialogEntry {
  const secretRedacted = isUserInputSecretBlocked(dialog);
  const redactionLabel = secretRedacted
    ? resolveSecretDialogRedactionLabel(dialog)
    : null;
  return {
    requestId: dialog.requestId,
    streamId: dialog.streamId,
    seq: meta?.firstSeq ?? seq,
    updatedSeq: seq,
    createdAt: dialog.createdAt,
    ...(dialog.resolvedAt ? { resolvedAt: dialog.resolvedAt } : {}),
    prompt: secretRedacted
      ? (redactionLabel ?? `Dialog request (${dialog.kind})`)
      : extractDialogPrompt(dialog),
    state: dialog.state,
    secretRedacted,
    lines: redactionLabel !== null ? [] : extractUserInputAnswerLines(dialog),
    ...(meta?.commandId ? { commandId: meta.commandId } : {}),
    ...(meta?.deliveryAttemptId
      ? { deliveryAttemptId: meta.deliveryAttemptId }
      : {}),
  };
}

export function createDialogSeriesSegment(
  id: string,
  firstEntry: XRayDialogEntry,
): XRayDialogSeries {
  return {
    kind: "dialog_series",
    id,
    entries: [firstEntry],
  };
}

export function summarizeDialogSeries(
  entries: readonly XRayDialogEntry[],
): DialogSeriesSummaryStats {
  let answeredCount = 0;
  let answeringCount = 0;
  let uncertainCount = 0;
  let failedCount = 0;
  let closedCount = 0;

  for (const entry of entries) {
    switch (entry.state) {
      case "answered":
        answeredCount += 1;
        break;
      case "answering":
        answeringCount += 1;
        break;
      case "uncertain":
        uncertainCount += 1;
        break;
      case "failed":
        failedCount += 1;
        break;
      case "cancelled":
      case "expired":
        closedCount += 1;
        break;
      case "pending":
        break;
    }
  }

  return {
    totalCount: entries.length,
    answeredCount,
    answeringCount,
    uncertainCount,
    failedCount,
    closedCount,
  };
}

export function formatDialogSeriesSummary(
  entries: readonly XRayDialogEntry[],
  options?: DialogDeliveryStatusOptions,
): string {
  const stats = summarizeDialogSeries(entries);
  const parts: string[] = [];
  if (stats.answeredCount > 0) {
    const verb =
      options?.recordedAckMode === "protocol_acked"
        ? "подтверждено"
        : options?.recordedAckMode === "written_to_stdin" ||
            options?.currentCapabilityMode === "written_to_stdin"
          ? "записано"
          : "передано";
    parts.push(`${verb} ${stats.answeredCount} из ${stats.totalCount}`);
  } else {
    parts.push(`ответов 0 из ${stats.totalCount}`);
  }
  if (stats.answeringCount > 0) {
    parts.push(`отправляется ${stats.answeringCount}`);
  }
  if (stats.uncertainCount > 0) {
    parts.push(`не подтверждено ${stats.uncertainCount}`);
  }
  if (stats.failedCount > 0) {
    parts.push(`с ошибкой ${stats.failedCount}`);
  }
  if (stats.closedCount > 0) {
    parts.push(`закрыто ${stats.closedCount}`);
  }
  return `Ответы на вопросы · ${parts.join(", ")}`;
}
