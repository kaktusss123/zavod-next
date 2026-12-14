import type { Dialog } from "../gen/client.js";
import {
  extractAgentQuestionElicitation,
  isAgentQuestionElicitation,
  isMCPElicitation,
} from "./mcp-elicitation.js";

export type DialogFormKind = "user_input" | "permissions" | "confirm" | "mcp_elicitation" | "raw";

export interface UserInputOption {
  label: string;
  value?: string;
  description?: string;
}

export interface UserInputQuestion {
  id: string;
  header?: string;
  question: string;
  options: UserInputOption[];
  isOther: boolean;
  isSecret: boolean;
  multiSelect?: boolean;
  elicitationFieldName?: string;
  otherFieldName?: string;
}

export type UserInputAnswerFormat = "user_input" | "mcp_elicitation";

export const SECRET_INPUT_BLOCKED_MESSAGE =
  "Secret questions require a protected input surface";

export const CRASH_RECOVERY_REDACTION_REASON = "crash_recovery_uncertain";
export const CRASH_RECOVERY_REDACTED_DIALOG_LABEL =
  "Данные скрыты после аварийного завершения запуска";
export const ADDRESS_ATTRIBUTION_REDACTION_REASON =
  "address_attribution_uncertain";
export const ADDRESS_ATTRIBUTION_REDACTED_DIALOG_LABEL =
  "Данные скрыты: протокол не подтверждает принадлежность секретного сигнала ходу";

export interface UserInputDialogSpec {
  questions: UserInputQuestion[];
  secretBlocked: boolean;
  blockedReason?: string;
  answerFormat?: UserInputAnswerFormat;
}

export interface UserInputDraftValue {
  selected?: string;
  selectedValues?: string[];
  otherText?: string;
  useOther?: boolean;
}

export type UserInputAnswer = {
  answers: Record<string, { answers: string[] }>;
};

export type MCPElicitationAcceptAnswer = {
  action: "accept";
  content: Record<string, string | string[]>;
};

export interface PermissionsRequest {
  permissions: Record<string, unknown>;
  reason?: string;
}

export type PermissionsDecisionAction = "allow_turn" | "allow_session" | "deny";

export type PermissionsAnswer = {
  permissions: Record<string, unknown>;
  scope: "turn" | "session";
};

export type ConfirmDecisionValue = string | Record<string, unknown>;

export interface ConfirmDecisionOption {
  key: string;
  label: string;
  description?: string;
  tone: "primary" | "secondary" | "danger" | "ghost";
  value: ConfirmDecisionValue;
}

export type ConfirmAnswer = {
  decision: ConfirmDecisionValue;
};

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function getOwnRecordValue<T>(
  record: Readonly<Record<string, T>> | null | undefined,
  key: string,
): T | undefined {
  if (!record || !Object.hasOwn(record, key)) {
    return undefined;
  }
  return record[key];
}

function cloneJson<T>(value: T): T {
  try {
    return JSON.parse(JSON.stringify(value)) as T;
  } catch {
    return value;
  }
}

function getSchemaDecisionEnum(schema: Record<string, unknown>): unknown[] | null {
  const props = schema["properties"];
  if (!isRecord(props)) return null;
  const decision = props["decision"];
  if (!isRecord(decision)) return null;
  const enumVal = decision["enum"];
  if (Array.isArray(enumVal)) {
    return enumVal;
  }
  const variants = Array.isArray(decision["oneOf"])
    ? decision["oneOf"]
    : Array.isArray(decision["anyOf"])
      ? decision["anyOf"]
      : null;
  if (variants) {
    const collected: unknown[] = [];
    for (const branch of variants) {
      if (!isRecord(branch)) continue;
      if ("const" in branch && branch["const"] !== undefined) {
        collected.push(branch["const"]);
      } else if (Array.isArray(branch["enum"])) {
        collected.push(...branch["enum"]);
      }
    }
    if (collected.length > 0) {
      return collected;
    }
  }
  return null;
}

function hasSchemaDecisionProperty(schema: Record<string, unknown>): boolean {
  const props = schema["properties"];
  return isRecord(props) && "decision" in props;
}

export function classifyDialog(dialog: Dialog): DialogFormKind {
  const kind = dialog.kind.trim().toLowerCase();
  if (isMCPElicitation(dialog)) return "mcp_elicitation";
  if (kind === "user_input") {
    return "user_input";
  }
  if (kind === "permissions") {
    return "permissions";
  }
  if (
    kind === "confirm" ||
    kind.includes("confirm") ||
    kind.includes("approv") ||
    Array.isArray(dialog.payloadJson["availableDecisions"]) ||
    hasSchemaDecisionProperty(dialog.schemaJson)
  ) {
    return "confirm";
  }
  return "raw";
}

export function extractDialogPrompt(dialog: Dialog): string {
  const payload = dialog.payloadJson;
  if (isAgentQuestionElicitation(dialog)) {
    const questions = extractUserInputQuestions(dialog);
    if (questions.length === 1) {
      return questions[0].header || questions[0].question;
    }
    if (questions.length > 1) {
      const rawMessage =
        typeof payload["message"] === "string" ? payload["message"].trim() : "";
      if (rawMessage && !/^the agent has \d+ questions?\.?$/i.test(rawMessage)) {
        return rawMessage;
      }
      return `Вопросы агента (${questions.length})`;
    }
  }
  for (const key of ["reason", "message", "prompt", "question", "title", "description"]) {
    const val = payload[key];
    if (typeof val === "string" && val.trim()) {
      return val;
    }
  }
  if (typeof payload["command"] === "string" && payload["command"].trim()) {
    return payload["command"];
  }
  if (classifyDialog(dialog) === "user_input") {
    const questions = extractUserInputQuestions(dialog);
    if (questions.length === 1) {
      return questions[0].header || questions[0].question;
    }
    if (questions.length > 1) {
      return `Please answer ${questions.length} questions`;
    }
  }
  return `Dialog request (${dialog.kind})`;
}

export function extractUserInputQuestions(dialog: Dialog): UserInputQuestion[] {
  const agentFields = extractAgentQuestionElicitation(dialog);
  if (agentFields) {
    return agentFields.map(({ field, otherField }) => ({
      id: field.name,
      question: field.title,
      options: field.options.map((opt) => ({
        label: opt.label,
        value: opt.value,
      })),
      isOther: Boolean(otherField),
      isSecret: false,
      ...(field.type === "array" ? { multiSelect: true } : {}),
      elicitationFieldName: field.name,
      ...(otherField ? { otherFieldName: otherField.name } : {}),
    }));
  }
  if (!isRecord(dialog.payloadJson)) {
    return [];
  }
  const rawQuestions = dialog.payloadJson["questions"];
  if (!Array.isArray(rawQuestions)) {
    return [];
  }

  const questions: UserInputQuestion[] = [];
  for (let i = 0; i < rawQuestions.length; i += 1) {
    const item = rawQuestions[i];
    if (!isRecord(item)) continue;

    const id =
      typeof item["id"] === "string" && item["id"].trim().length > 0
        ? item["id"]
        : `question_${i + 1}`;
    const header =
      typeof item["header"] === "string" && item["header"].trim().length > 0
        ? item["header"]
        : undefined;
    const question =
      typeof item["question"] === "string" && item["question"].trim().length > 0
        ? item["question"]
        : header ?? id;

    const options: UserInputOption[] = [];
    if (Array.isArray(item["options"])) {
      for (const opt of item["options"]) {
        if (typeof opt === "string") {
          options.push({ label: opt });
        } else if (isRecord(opt) && typeof opt["label"] === "string") {
          options.push({
            label: opt["label"],
            description:
              typeof opt["description"] === "string" && opt["description"].trim().length > 0
                ? opt["description"]
                : undefined,
          });
        }
      }
    }

    questions.push({
      id,
      header,
      question,
      options,
      isOther: Boolean(item["isOther"]),
      isSecret: hasSecretFlag(item),
      ...(item["multiSelect"] === true ? { multiSelect: true } : {}),
    });
  }

  return questions;
}

export function hasSecretUserInputQuestion(
  questions: readonly UserInputQuestion[],
): boolean {
  return questions.some((q) => q.isSecret);
}

function hasSecretFlag(record: Record<string, unknown>): boolean {
  return Boolean(record["isSecret"]) || Boolean(record["is_secret"]);
}

export function inspectUserInputDialog(dialog: Dialog): UserInputDialogSpec {
  const isElicitation = isAgentQuestionElicitation(dialog);
  const questions = extractUserInputQuestions(dialog);
  const payload = isRecord(dialog.payloadJson) ? dialog.payloadJson : null;
  const rawQuestions = payload?.["questions"];
  const secretBlocked =
    !isElicitation &&
    (hasSecretUserInputQuestion(questions) ||
      Boolean(payload && hasSecretFlag(payload)) ||
      Boolean(isRecord(rawQuestions) && hasSecretFlag(rawQuestions)));
  return {
    questions,
    secretBlocked,
    answerFormat: isElicitation ? "mcp_elicitation" : "user_input",
    ...(secretBlocked ? { blockedReason: SECRET_INPUT_BLOCKED_MESSAGE } : {}),
  };
}

export function isUserInputSecretBlocked(dialog: Dialog): boolean {
  return (
    classifyDialog(dialog) === "user_input" &&
    inspectUserInputDialog(dialog).secretBlocked
  );
}

export function resolveSecretDialogRedactionLabel(dialog: Dialog): string | null {
  const payload = isRecord(dialog.payloadJson) ? dialog.payloadJson : null;
  if (!payload) return null;
  const reason = getOwnRecordValue(payload, "redactionReason");
  if (reason === CRASH_RECOVERY_REDACTION_REASON) {
    return CRASH_RECOVERY_REDACTED_DIALOG_LABEL;
  }
  if (reason === ADDRESS_ATTRIBUTION_REDACTION_REASON) {
    return ADDRESS_ATTRIBUTION_REDACTED_DIALOG_LABEL;
  }
  return null;
}

export function resolveUserInputQuestionValue(
  question: UserInputQuestion,
  draft: string | UserInputDraftValue | undefined,
): string {
  if (typeof draft === "string") {
    return draft;
  }
  if (!draft) {
    return "";
  }
  if (question.multiSelect) {
    const parts = (draft.selectedValues ?? []).filter((v) => v.length > 0);
    const other = question.isOther ? (draft.otherText ?? "") : "";
    if (other.trim().length > 0) {
      parts.push(other);
    }
    return parts.join(", ");
  }
  if (question.options.length === 0) {
    return draft.otherText ?? draft.selected ?? "";
  }
  if (question.isOther && draft.useOther) {
    return draft.otherText ?? "";
  }
  return draft.selected ?? "";
}

export function validateUserInputAnswers(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
): string | null {
  if (hasSecretUserInputQuestion(questions)) {
    return SECRET_INPUT_BLOCKED_MESSAGE;
  }
  if (questions.length === 0) {
    return "No questions found in dialog payload.";
  }
  for (const q of questions) {
    const value = resolveUserInputQuestionValue(q, getOwnRecordValue(values, q.id));
    if (value.trim().length === 0) {
      return `Please answer "${q.header ?? q.question}".`;
    }
  }
  return null;
}

export function buildUserInputAnswer(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
): UserInputAnswer;
export function buildUserInputAnswer(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
  format: "user_input",
): UserInputAnswer;
export function buildUserInputAnswer(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
  format: "mcp_elicitation",
): MCPElicitationAcceptAnswer;
export function buildUserInputAnswer(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
  format: UserInputAnswerFormat,
): UserInputAnswer | MCPElicitationAcceptAnswer;
export function buildUserInputAnswer(
  questions: readonly UserInputQuestion[],
  values: Record<string, string | UserInputDraftValue | undefined>,
  format: UserInputAnswerFormat = "user_input",
): UserInputAnswer | MCPElicitationAcceptAnswer {
  if (hasSecretUserInputQuestion(questions)) {
    throw new Error(SECRET_INPUT_BLOCKED_MESSAGE);
  }
  if (format === "mcp_elicitation") {
    const content: Record<string, string | string[]> = {};
    for (const q of questions) {
      const fieldName = q.elicitationFieldName ?? q.id;
      const rawDraft = getOwnRecordValue(values, q.id);
      const draft: UserInputDraftValue =
        typeof rawDraft === "string" ? { otherText: rawDraft } : (rawDraft ?? {});
      const wireForLabel = (label: string): string => {
        const match = q.options.find((opt) => opt.label === label);
        return match?.value ?? label;
      };
      if (q.multiSelect) {
        const selectedLabels = (draft.selectedValues ?? []).filter((v) => v.length > 0);
        if (selectedLabels.length > 0) {
          content[fieldName] = selectedLabels.map(wireForLabel);
        }
        const otherText = draft.otherText ?? "";
        if (q.isOther && q.otherFieldName && otherText.trim().length > 0) {
          content[q.otherFieldName] = otherText;
        }
      } else if (q.options.length === 0) {
        const text = draft.otherText ?? draft.selected ?? "";
        if (text.length > 0) {
          content[fieldName] = text;
        }
      } else if (q.isOther && draft.useOther && (draft.otherText ?? "").trim().length > 0) {
        content[q.otherFieldName ?? fieldName] = draft.otherText ?? "";
      } else if (draft.selected && draft.selected.length > 0) {
        content[fieldName] = wireForLabel(draft.selected);
      }
    }
    return { action: "accept", content };
  }
  const answers: Record<string, { answers: string[] }> = Object.fromEntries(
    questions.map((q): [string, { answers: string[] }] => {
      const rawDraft = getOwnRecordValue(values, q.id);
      if (q.multiSelect && typeof rawDraft === "object" && rawDraft !== null) {
        const list = (rawDraft.selectedValues ?? []).filter((v) => v.length > 0);
        if (q.isOther && (rawDraft.otherText ?? "").trim().length > 0) {
          list.push(rawDraft.otherText ?? "");
        }
        return [q.id, { answers: list }];
      }
      const value = resolveUserInputQuestionValue(q, rawDraft);
      return [q.id, { answers: value.length > 0 ? [value] : [] }];
    }),
  );
  return { answers };
}

export function extractPermissionsRequest(dialog: Dialog): PermissionsRequest {
  const rawPermissions = dialog.payloadJson["permissions"];
  const permissions = isRecord(rawPermissions) ? cloneJson(rawPermissions) : {};
  const reason =
    typeof dialog.payloadJson["reason"] === "string" &&
    dialog.payloadJson["reason"].trim().length > 0
      ? dialog.payloadJson["reason"]
      : undefined;
  return { permissions, reason };
}

export function buildPermissionsAnswer(
  requestedPermissions: Record<string, unknown>,
  action: PermissionsDecisionAction,
): PermissionsAnswer {
  switch (action) {
    case "allow_turn":
      return {
        permissions: cloneJson(requestedPermissions),
        scope: "turn",
      };
    case "allow_session":
      return {
        permissions: cloneJson(requestedPermissions),
        scope: "session",
      };
    case "deny":
      return {
        permissions: {},
        scope: "turn",
      };
  }
}

function formatPolicyDecision(
  obj: Record<string, unknown>,
  index: number,
): ConfirmDecisionOption {
  const cloned = cloneJson(obj);
  const key = `policy-${index}-${JSON.stringify(cloned)}`;

  if ("acceptWithExecpolicyAmendment" in obj) {
    const inner = obj["acceptWithExecpolicyAmendment"];
    let commandPreview: string | undefined;
    if (isRecord(inner)) {
      const amendment = inner["execpolicy_amendment"] ?? inner["execpolicyAmendment"];
      if (Array.isArray(amendment)) {
        const parts = amendment.filter((p): p is string => typeof p === "string");
        if (parts.length > 0) {
          commandPreview = parts.join(" ");
        }
      }
    }
    return {
      key,
      label: commandPreview
        ? `Accept & save rule: ${commandPreview}`
        : "Accept with exec policy",
      description: commandPreview ? `Exec policy amendment: ${commandPreview}` : undefined,
      tone: "secondary",
      value: cloned,
    };
  }

  if ("applyNetworkPolicyAmendment" in obj) {
    const inner = obj["applyNetworkPolicyAmendment"];
    let actionLabel: string | undefined;
    let host: string | undefined;
    if (isRecord(inner)) {
      const amendment = inner["network_policy_amendment"] ?? inner["networkPolicyAmendment"];
      if (isRecord(amendment)) {
        if (typeof amendment["action"] === "string") {
          actionLabel = amendment["action"];
        }
        if (typeof amendment["host"] === "string") {
          host = amendment["host"];
        }
      }
    }
    const detail = [actionLabel, host].filter(Boolean).join(" ");
    return {
      key,
      label: detail ? `Apply network policy (${detail})` : "Apply network policy",
      description: detail ? `Network policy amendment: ${detail}` : undefined,
      tone: actionLabel === "deny" ? "danger" : "secondary",
      value: cloned,
    };
  }

  if ("denied" in obj) {
    const inner = obj["denied"];
    let rejection: string | undefined;
    if (
      isRecord(inner) &&
      typeof inner["rejection"] === "string" &&
      inner["rejection"].trim().length > 0
    ) {
      rejection = inner["rejection"].trim();
    }
    return {
      key,
      label: "Deny",
      description: rejection,
      tone: "danger",
      value: cloned,
    };
  }

  if ("approved_execpolicy_amendment" in obj) {
    const inner = obj["approved_execpolicy_amendment"];
    let commandPreview: string | undefined;
    if (isRecord(inner)) {
      const amendment =
        inner["proposed_execpolicy_amendment"] ??
        inner["execpolicy_amendment"] ??
        inner["execpolicyAmendment"];
      if (Array.isArray(amendment)) {
        const parts = amendment.filter((p): p is string => typeof p === "string");
        if (parts.length > 0) {
          commandPreview = parts.join(" ");
        }
      }
    }
    return {
      key,
      label: commandPreview
        ? `Allow & save rule: ${commandPreview}`
        : "Allow with exec policy",
      description: commandPreview ? `Exec policy amendment: ${commandPreview}` : undefined,
      tone: "secondary",
      value: cloned,
    };
  }

  const firstKey = Object.keys(obj)[0] ?? "Apply policy";
  return {
    key,
    label: firstKey,
    description: JSON.stringify(cloned),
    tone: "secondary",
    value: cloned,
  };
}

function formatStringDecision(decision: string, index: number): ConfirmDecisionOption {
  const key = `str-${index}-${decision}`;
  switch (decision) {
    case "accept":
      return { key, label: "Accept", tone: "primary", value: decision };
    case "acceptForSession":
      return { key, label: "Accept for session", tone: "secondary", value: decision };
    case "decline":
      return { key, label: "Decline", tone: "danger", value: decision };
    case "cancel":
      return { key, label: "Cancel", tone: "ghost", value: decision };
    case "approved":
      return { key, label: "Allow once", tone: "primary", value: decision };
    case "approved_for_session":
      return { key, label: "Allow for session", tone: "secondary", value: decision };
    case "denied":
      return { key, label: "Deny", tone: "danger", value: decision };
    case "abort":
      return { key, label: "Abort", tone: "ghost", value: decision };
    default:
      return { key, label: decision, tone: "secondary", value: decision };
  }
}

export function extractConfirmDecisions(dialog: Dialog): ConfirmDecisionOption[] {
  const payloadDecisions = dialog.payloadJson["availableDecisions"];
  let rawDecisions: unknown[];

  if (Array.isArray(payloadDecisions)) {
    rawDecisions = payloadDecisions;
  } else {
    const schemaEnum = getSchemaDecisionEnum(dialog.schemaJson);
    rawDecisions = schemaEnum ?? ["accept", "decline"];
  }

  const options: ConfirmDecisionOption[] = [];
  for (let i = 0; i < rawDecisions.length; i += 1) {
    const entry = rawDecisions[i];
    if (typeof entry === "string" && entry.length > 0) {
      options.push(formatStringDecision(entry, i));
    } else if (isRecord(entry)) {
      options.push(formatPolicyDecision(entry, i));
    }
  }

  return options;
}

export function buildConfirmAnswer(decision: ConfirmDecisionValue): ConfirmAnswer {
  return {
    decision: typeof decision === "string" ? decision : cloneJson(decision),
  };
}

export function parseRawDialogAnswer(
  raw: string,
): { ok: true; value: Record<string, unknown> } | { ok: false; error: string } {
  try {
    const parsed = JSON.parse(raw) as unknown;
    if (!isRecord(parsed)) {
      return { ok: false, error: "Answer JSON must be an object." };
    }
    return { ok: true, value: parsed };
  } catch {
    return { ok: false, error: "Invalid JSON syntax." };
  }
}

export function buildDefaultRawDialogAnswer(dialog: Dialog): Record<string, unknown> {
  const kind = classifyDialog(dialog);
  switch (kind) {
    case "user_input": {
      const spec = inspectUserInputDialog(dialog);
      if (spec.secretBlocked) {
        return {};
      }
      return buildUserInputAnswer(spec.questions, {});
    }
    case "permissions": {
      const req = extractPermissionsRequest(dialog);
      return buildPermissionsAnswer(req.permissions, "allow_turn");
    }
    case "confirm": {
      const decisions = extractConfirmDecisions(dialog);
      return decisions[0] ? buildConfirmAnswer(decisions[0].value) : {};
    }
    case "mcp_elicitation":
      return { action: "decline" };
    case "raw":
      return {};
  }
}
