import type { Dialog } from "../gen/client.js";
import type { DialogAckMode, DialogState } from "./dialogAnswers.js";
import {
  getOwnRecordValue,
  resolveSecretDialogRedactionLabel,
} from "./dialogs.js";
import {
  canonicalJson,
  formatOptionMeta,
  inspectPermissionDialog,
  type PermissionActionKind,
  type PermissionActionOption,
  type PermissionDialogMode,
  type PermissionDialogSpec,
} from "./permissionDialogs.js";
import {
  containsJsonNumber,
  extractDeniedRejection,
  isRecord,
  nonEmptyString,
} from "./permissionProtocol.js";
import type { ToolCallStatus, XRayToolCall } from "./xray.js";

type PermissionDecisionKind =
  | PermissionActionKind
  | "legacy"
  | "unmatched"
  | "raw";

export interface PermissionDecisionSummary {
  readonly kind: PermissionDecisionKind;
  readonly label: string;
  readonly scopeHint?: string;
  readonly optionMeta?: string;
  readonly rulePrefix?: readonly string[];
}

export interface PermissionToolExecution {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly status: ToolCallStatus;
  readonly exitCode?: number;
  readonly firstEventBeforeRequest: boolean;
}

export interface XRayPermissionHistoryEntry {
  readonly requestId: string;
  readonly seq: number;
  readonly updatedSeq: number;
  readonly state: DialogState;
  readonly mode: PermissionDialogMode;
  readonly kindLabel: string;
  readonly title: string;
  readonly command?: string;
  readonly cwd?: string;
  readonly secretRedacted: boolean;
  readonly decision?: PermissionDecisionSummary;
  readonly recordedAckMode?: DialogAckMode;
  readonly toolExecution?: PermissionToolExecution;
}

export interface XRayPermissionHistory {
  kind: "permission_history";
  id: string;
  entry: XRayPermissionHistoryEntry;
}

export interface BuiltPermissionHistory {
  readonly entry: XRayPermissionHistoryEntry;
  readonly provenAddress?: {
    readonly turnId: string;
    readonly toolCallId: string;
  };
}

const KNOWN_LEGACY_DECISION_TOKENS = new Set<string>([
  "accept",
  "acceptForSession",
  "decline",
  "cancel",
  "approved",
  "approved_for_session",
  "denied",
  "abort",
]);

function resolveKindLabel(mode: PermissionDialogMode): string {
  switch (mode) {
    case "verified_confirm":
      return "Разрешение";
    case "structured_permissions":
      return "Запрос прав";
    case "legacy_confirm":
      return "Подтверждение";
    case "raw_fallback":
    case "blocked":
      return "Запрос разрешения";
  }
}

function resolveProvenPermissionAddress(
  spec: PermissionDialogSpec,
  eventTurnId?: string,
): BuiltPermissionHistory["provenAddress"] {
  if (
    spec.mode !== "verified_confirm" ||
    spec.hasDiscrepancy ||
    !spec.permissionMeta
  ) {
    return undefined;
  }
  const turnId = nonEmptyString(spec.permissionMeta.turnId);
  const toolCallId = nonEmptyString(spec.permissionMeta.toolCallId);
  if (!turnId || !toolCallId) {
    return undefined;
  }
  if (
    eventTurnId !== undefined &&
    eventTurnId !== "" &&
    eventTurnId !== turnId
  ) {
    return undefined;
  }
  return { turnId, toolCallId };
}

function findExactMatchingOption(
  answerJson: Record<string, unknown>,
  options: readonly PermissionActionOption[],
  answerExactJson?: string,
): PermissionActionOption | null {
  const answerKey = canonicalJson(answerJson);
  if (answerKey === null) return null;

  if (containsJsonNumber(answerJson)) {
    if (typeof answerExactJson !== "string" || answerExactJson.trim().length === 0) {
      return null;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(answerExactJson);
    } catch {
      return null;
    }
    if (canonicalJson(parsed) !== answerKey) {
      return null;
    }
    let matched: PermissionActionOption | null = null;
    for (const opt of options) {
      if (opt.exactAnswerJson === answerExactJson) {
        if (matched !== null) return null;
        matched = opt;
      }
    }
    return matched;
  }

  let matched: PermissionActionOption | null = null;
  for (const opt of options) {
    if (opt.exactAnswerJson !== undefined || containsJsonNumber(opt.answer)) {
      continue;
    }
    const optKey = canonicalJson(opt.answer);
    if (optKey !== null && optKey === answerKey) {
      if (matched !== null) return null;
      matched = opt;
    }
  }
  return matched;
}

function isEditableDeniedRejectionAnswer(
  answerJson: Record<string, unknown>,
): boolean {
  const keys = Object.keys(answerJson);
  return (
    keys.length === 1 &&
    keys[0] === "decision" &&
    extractDeniedRejection(answerJson["decision"]) !== null
  );
}

function summarizeDecision(
  mode: PermissionDialogMode,
  answerJson: Record<string, unknown> | undefined,
  options: readonly PermissionActionOption[],
  answerExactJson?: string,
): {
  readonly decision?: PermissionDecisionSummary;
  readonly exactVerifiedMatch: boolean;
} {
  if (!answerJson || !isRecord(answerJson)) {
    return { exactVerifiedMatch: false };
  }

  if (mode === "raw_fallback" || mode === "blocked") {
    return {
      decision: {
        kind: "raw",
        label: "Ответ без проверенной схемы (содержимое скрыто)",
      },
      exactVerifiedMatch: false,
    };
  }

  if (
    mode === "legacy_confirm" &&
    options.some((opt) => opt.editableRejection) &&
    isEditableDeniedRejectionAnswer(answerJson)
  ) {
    return {
      decision: {
        kind: "legacy",
        label: "Отклонено",
        scopeHint: "без проверенной схемы",
      },
      exactVerifiedMatch: false,
    };
  }

  const matched = findExactMatchingOption(answerJson, options, answerExactJson);
  if (!matched) {
    return {
      decision: {
        kind: "unmatched",
        label: "Ответ не совпал с известными вариантами",
      },
      exactVerifiedMatch: false,
    };
  }

  if (mode === "verified_confirm") {
    const optionMeta = formatOptionMeta(matched.meta) ?? undefined;
    const rulePrefix =
      matched.kind === "allow_rule" &&
      matched.meta?.prefix &&
      matched.meta.prefix.length > 0
        ? matched.meta.prefix
        : undefined;
    // Never leak raw canonicalJson snippets from unknown option labels into history.
    const label =
      matched.kind === "unknown"
        ? matched.meta?.name?.trim() || "Неизвестный вариант"
        : matched.label;
    const scopeHint =
      matched.kind === "unknown" ? "неизвестная область" : undefined;

    return {
      decision: {
        kind: matched.kind,
        label,
        ...(scopeHint ? { scopeHint } : {}),
        ...(optionMeta ? { optionMeta } : {}),
        ...(rulePrefix ? { rulePrefix } : {}),
      },
      exactVerifiedMatch: true,
    };
  }

  if (mode === "structured_permissions") {
    return {
      decision: {
        kind: matched.kind,
        label: matched.label,
      },
      exactVerifiedMatch: false,
    };
  }

  // Legacy confirm without verified schema: keep safe token names only, never raw JSON.
  const rawDecision = getOwnRecordValue(matched.answer, "decision");
  const safeToken =
    typeof rawDecision === "string" && KNOWN_LEGACY_DECISION_TOKENS.has(rawDecision)
      ? rawDecision
      : undefined;
  return {
    decision: {
      kind: "legacy",
      label: "Выбран вариант из списка",
      scopeHint: "без проверенной схемы",
      ...(safeToken ? { optionMeta: safeToken } : {}),
    },
    exactVerifiedMatch: false,
  };
}

export function buildPermissionHistoryEntry(
  dialog: Dialog,
  seq: number,
  meta?: {
    readonly firstSeq?: number;
    readonly eventTurnId?: string;
  },
): BuiltPermissionHistory {
  const spec = inspectPermissionDialog(dialog);
  const firstSeq = meta?.firstSeq ?? seq;

  if (spec.secretBlocked) {
    return {
      entry: {
        requestId: dialog.requestId,
        seq: firstSeq,
        updatedSeq: seq,
        state: dialog.state,
        mode: "blocked",
        kindLabel: "Разрешение",
        title:
          resolveSecretDialogRedactionLabel(dialog) ??
          "Запрос разрешения со скрытыми полями",
        secretRedacted: true,
      },
    };
  }

  const schemaAnswerMode = spec.permissionMeta?.answerMode;
  const { decision, exactVerifiedMatch } = summarizeDecision(
    spec.mode,
    dialog.answerJson,
    spec.options,
    dialog.answerExactJson,
  );

  // Confirm protocol/stdin ack level only on answered dialogs with a complete
  // verified PermissionSchema, no discrepancy, explicit answerMode, and exact
  // owner decision match.
  const recordedAckMode: DialogAckMode | undefined =
    dialog.state === "answered" &&
    spec.mode === "verified_confirm" &&
    !spec.hasDiscrepancy &&
    exactVerifiedMatch &&
    schemaAnswerMode !== undefined
      ? schemaAnswerMode
      : undefined;

  const provenAddress = resolveProvenPermissionAddress(spec, meta?.eventTurnId);

  return {
    entry: {
      requestId: dialog.requestId,
      seq: firstSeq,
      updatedSeq: seq,
      state: dialog.state,
      mode: spec.mode,
      kindLabel: resolveKindLabel(spec.mode),
      title: spec.title,
      ...(spec.command ? { command: spec.command } : {}),
      ...(spec.cwd ? { cwd: spec.cwd } : {}),
      secretRedacted: false,
      ...(decision ? { decision } : {}),
      ...(recordedAckMode ? { recordedAckMode } : {}),
    },
    ...(provenAddress ? { provenAddress } : {}),
  };
}

export function createPermissionHistorySegment(
  entry: XRayPermissionHistoryEntry,
): XRayPermissionHistory {
  return {
    kind: "permission_history",
    id: `perm-${entry.requestId}`,
    entry,
  };
}

export function buildPermissionToolExecution(
  tool: Pick<XRayToolCall, "id" | "name" | "status" | "exitCode" | "seq">,
  requestFirstSeq: number,
): PermissionToolExecution {
  return {
    toolCallId: tool.id,
    toolName: tool.name,
    status: tool.status,
    ...(tool.exitCode !== undefined ? { exitCode: tool.exitCode } : {}),
    firstEventBeforeRequest: tool.seq < requestFirstSeq,
  };
}

export function formatPermissionExecutionText(
  execution: PermissionToolExecution,
): string {
  const statusText =
    execution.status === "running"
      ? "Получено начало, итог неизвестен"
      : execution.status === "completed"
        ? "Завершён"
        : "Ошибка или отказ";
  const parts = ["Последний известный статус инструмента", statusText];
  if (execution.toolName.trim()) {
    parts.push(execution.toolName.trim());
  }
  if (execution.exitCode !== undefined) {
    parts.push(`код ${execution.exitCode}`);
  }
  if (execution.firstEventBeforeRequest) {
    parts.push("Первое событие инструмента пришло до запроса");
  }
  return parts.join(" · ");
}
