import type { Dialog, Schemas } from "../gen/client.js";
import { getOwnRecordValue } from "./dialogs.js";

export type PermissionOptionKind = Schemas["PermissionOptionKind"];
export type PermissionOperationKind = Schemas["PermissionActionKind"];
export type PermissionOptionMetadata = Schemas["PermissionOptionMetadata"];
export type PermissionMetadata = Schemas["PermissionMetadata"];
export type PermissionSchema = Schemas["PermissionSchema"];

export interface VerifiedDecisionMatch {
  readonly decision: unknown;
  readonly meta: PermissionOptionMetadata;
  readonly exactDecisionJson?: string;
}

export interface UnavailablePermissionOption {
  readonly optionId?: string;
  readonly name?: string;
  readonly nativeKind?: string;
  readonly reason: string;
}

export const UNAVAILABLE_RULE_REASON = "недоступно: условия правила не подтверждены";

export interface ReconciledDecisions {
  readonly matches: readonly VerifiedDecisionMatch[];
  readonly emptyDecisionList: boolean;
  readonly hasDiscrepancy: boolean;
  readonly discrepancyNote: string | null;
}

export interface ReconciledActionContext {
  readonly command: string | null;
  readonly cwd: string | null;
  readonly agentReason: string | null;
  readonly conflicts: readonly ("command" | "cwd" | "reason")[];
  readonly conflictNote: string | null;
}

const VALID_ACTION_KINDS = new Set<string>([
  "read",
  "edit",
  "write",
  "delete",
  "execute",
  "search",
  "fetch",
  "mcp",
  "other",
]);

const VALID_OPTION_KINDS = new Set<string>([
  "allow_once",
  "deny_once",
  "allow_always",
  "deny_always",
  "cancel",
  "allow_session",
  "allow_rule",
  "unknown",
]);

const VALID_ACK_MODES = new Set<string>(["written_to_stdin", "protocol_acked"]);

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function nonEmptyString(value: unknown): string | null {
  return typeof value === "string" && value.trim().length > 0 ? value : null;
}

class ExactJsonNumber {
  constructor(readonly token: string) {}

  toJSON(): unknown {
    const rawJSON = (JSON as typeof JSON & { rawJSON?: (token: string) => unknown }).rawJSON;
    return rawJSON ? rawJSON(this.token) : this.token;
  }
}

export function parseExactPermissionJson(raw: string | undefined): Record<string, unknown> | null {
  if (raw === undefined) return null;
  try {
    const value: unknown = JSON.parse(raw, (_key: string, value: unknown, context?: { source?: string }) => {
      if (typeof value !== "number") return value;
      if (context?.source === undefined || !Number.isFinite(value)) {
        throw new Error("Exact JSON numbers unavailable");
      }
      return new ExactJsonNumber(context.source);
    });
    return isRecord(value) ? value : null;
  } catch {
    return null;
  }
}

function containsSecretFlag(value: unknown, seen = new Set<object>()): boolean {
  if (typeof value !== "object" || value === null || seen.has(value)) return false;
  seen.add(value);
  if (Array.isArray(value)) return value.some((item) => containsSecretFlag(item, seen));
  const rec = value as Record<string, unknown>;
  if (getOwnRecordValue(rec, "isSecret") === true || getOwnRecordValue(rec, "is_secret") === true) {
    return true;
  }
  return Object.keys(rec).some((key) => containsSecretFlag(rec[key], seen));
}

/**
 * Produces a canonical JSON string where own object keys are sorted recursively
 * while array element order and exact string whitespace are preserved.
 * Returns null for any non-JSON value (undefined, functions, symbols, NaN/Infinity, cycles).
 */
export function canonicalJson(value: unknown, seen = new Set<object>()): string | null {
  if (value === null) return "null";
  if (typeof value === "boolean") return value ? "true" : "false";
  if (typeof value === "number") return Number.isFinite(value) ? JSON.stringify(value) : null;
  if (typeof value === "string") return JSON.stringify(value);
  if (value instanceof ExactJsonNumber) return value.token;
  if (typeof value !== "object" || seen.has(value)) return null;
  seen.add(value);

  try {
    if (Array.isArray(value)) {
      const parts: string[] = [];
      for (const item of value) {
        const encoded = canonicalJson(item, seen);
        if (encoded === null) return null;
        parts.push(encoded);
      }
      return `[${parts.join(",")}]`;
    }
    const rec = value as Record<string, unknown>;
    const parts: string[] = [];
    for (const key of Object.keys(rec).sort()) {
      const encoded = canonicalJson(rec[key], seen);
      if (encoded === null) return null;
      parts.push(`${JSON.stringify(key)}:${encoded}`);
    }
    return `{${parts.join(",")}}`;
  } finally {
    seen.delete(value);
  }
}

/**
 * Indexes items by canonical JSON, storing `null` for duplicate keys so callers
 * can require exact 1-to-1 matches in a single pass.
 */
function indexUniqueByJson<T>(
  items: readonly T[],
  getValue: (item: T) => unknown,
): { readonly entries: ReadonlyMap<string, T | null>; readonly hasIssues: boolean } {
  const entries = new Map<string, T | null>();
  let hasIssues = false;

  for (const item of items) {
    const key = canonicalJson(getValue(item));
    if (key === null) {
      hasIssues = true;
      continue;
    }
    if (!entries.has(key)) {
      entries.set(key, item);
    } else {
      entries.set(key, null);
      hasIssues = true;
    }
  }
  return { entries, hasIssues };
}

function containsNumber(
  value: unknown,
  matches: (value: unknown) => boolean,
  seen = new Set<object>(),
): boolean {
  if (matches(value)) return true;
  if (typeof value !== "object" || value === null || seen.has(value)) return false;
  seen.add(value);
  try {
    if (Array.isArray(value)) {
      return value.some((item) => containsNumber(item, matches, seen));
    }
    const rec = value as Record<string, unknown>;
    return Object.keys(rec).some((key) => containsNumber(rec[key], matches, seen));
  } finally {
    seen.delete(value);
  }
}

export function containsJsonNumber(value: unknown): boolean {
  return containsNumber(value, (item) => typeof item === "number");
}

export function isPermissionSecretBlocked(dialog: Dialog): boolean {
  return (
    containsSecretFlag(dialog.payloadJson) ||
    containsSecretFlag(dialog.schemaJson) ||
    containsSecretFlag(dialog.answerJson)
  );
}

export function permissionJsonProjection(dialog: Dialog) {
  return {
    schema: parseExactPermissionJson(dialog.schemaExactJson) ?? dialog.schemaJson,
    payload: parseExactPermissionJson(dialog.payloadExactJson) ?? dialog.payloadJson,
  };
}

export function computeDialogProposalFingerprint(
  dialog: Dialog,
  projection = permissionJsonProjection(dialog),
): string | null {
  if (isPermissionSecretBlocked(dialog) || containsSecretFlag(projection.schema) || containsSecretFlag(projection.payload)) {
    return null;
  }
  return canonicalJson({
    requestId: dialog.requestId,
    sessionId: dialog.sessionId,
    streamId: dialog.streamId,
    kind: dialog.kind,
    schemaJson: projection.schema,
    payloadJson: projection.payload,
    ...(dialog.permissionDecisionExactJson !== undefined
      ? { permissionDecisionExactJson: dialog.permissionDecisionExactJson }
      : {}),
    ...(dialog.schemaExactJson !== undefined ? { schemaExactJson: dialog.schemaExactJson } : {}),
    ...(dialog.payloadExactJson !== undefined ? { payloadExactJson: dialog.payloadExactJson } : {}),
  });
}

function validateOptionalStrings(record: Record<string, unknown>, fields: readonly string[]): boolean {
  return fields.every(
    (field) =>
      !Object.hasOwn(record, field) || record[field] === undefined || typeof record[field] === "string",
  );
}

function validatePermissionMetadata(raw: unknown): PermissionMetadata | null {
  if (!isRecord(raw)) return null;
  if (!validateOptionalStrings(raw, ["target", "command", "cwd", "reason", "summary", "turnId", "toolCallId"])) {
    return null;
  }
  const actionKind = getOwnRecordValue(raw, "actionKind");
  if (actionKind !== undefined && (typeof actionKind !== "string" || !VALID_ACTION_KINDS.has(actionKind))) {
    return null;
  }
  const ack = getOwnRecordValue(raw, "answerMode");
  if (ack !== undefined && (typeof ack !== "string" || !VALID_ACK_MODES.has(ack))) return null;
  return raw as PermissionMetadata;
}

function validateOptionMetadata(raw: unknown): PermissionOptionMetadata | null {
  if (!isRecord(raw)) return null;
  const kind = getOwnRecordValue(raw, "kind");
  if (typeof kind !== "string" || !VALID_OPTION_KINDS.has(kind)) return null;
  if (!validateOptionalStrings(raw, ["optionId", "name", "nativeKind"])) return null;
  const prefix = getOwnRecordValue(raw, "prefix");
  if (prefix !== undefined) {
    if (
      !Array.isArray(prefix) ||
      prefix.length === 0 ||
      !prefix.every((item): item is string => typeof item === "string") ||
      prefix[0].trim().length === 0
    ) {
      return null;
    }
  }
  return raw as PermissionOptionMetadata;
}

export function hasPermissionSchemaExtension(schemaJson: unknown): boolean {
  if (!isRecord(schemaJson)) return false;
  if (Object.hasOwn(schemaJson, "x-zavod-permission")) return true;
  const props = getOwnRecordValue(schemaJson, "properties");
  const decision = isRecord(props) ? getOwnRecordValue(props, "decision") : undefined;
  const anyOf = isRecord(decision) ? getOwnRecordValue(decision, "anyOf") : undefined;
  return (
    Array.isArray(anyOf) &&
    anyOf.some((branch) => isRecord(branch) && Object.hasOwn(branch, "x-zavod-option"))
  );
}

const PERMISSION_SCHEMA_KEYS = new Set<string>([
  "type",
  "required",
  "properties",
  "x-zavod-permission",
]);
const PERMISSION_PROPERTIES_KEYS = new Set<string>(["decision"]);
const DECISION_SCHEMA_KEYS = new Set<string>(["anyOf"]);
const DECISION_BRANCH_KEYS = new Set<string>(["const", "x-zavod-option"]);

function hasExactKeys(
  record: Record<string, unknown>,
  allowed: ReadonlySet<string>,
): boolean {
  const keys = Object.keys(record);
  if (keys.length !== allowed.size) return false;
  return keys.every((key) => allowed.has(key));
}

/**
 * Validates unknown JSON against the closed structural grammar emitted by
 * `BuildPermissionDialog` in one boundary function. Unknown descriptive
 * metadata keys remain allowed only inside `x-zavod-permission` and
 * `x-zavod-option`. Callers use the validated structure only when non-null.
 */
export function parsePermissionSchema(schemaJson: unknown): PermissionSchema | null {
  if (!isRecord(schemaJson) || !hasExactKeys(schemaJson, PERMISSION_SCHEMA_KEYS)) return null;
  if (getOwnRecordValue(schemaJson, "type") !== "object") return null;
  const required = getOwnRecordValue(schemaJson, "required");
  if (
    !Array.isArray(required) ||
    required.length !== 1 ||
    required[0] !== "decision"
  ) {
    return null;
  }
  const props = getOwnRecordValue(schemaJson, "properties");
  if (!isRecord(props) || !hasExactKeys(props, PERMISSION_PROPERTIES_KEYS)) return null;
  const decision = getOwnRecordValue(props, "decision");
  if (!isRecord(decision) || !hasExactKeys(decision, DECISION_SCHEMA_KEYS)) return null;
  const anyOfRaw = getOwnRecordValue(decision, "anyOf");
  if (!Array.isArray(anyOfRaw) || anyOfRaw.length === 0) return null;

  const permissionMeta = validatePermissionMetadata(
    getOwnRecordValue(schemaJson, "x-zavod-permission"),
  );
  if (!permissionMeta) return null;

  const anyOf: PermissionSchema["properties"]["decision"]["anyOf"] = [];
  for (const branch of anyOfRaw) {
    if (!isRecord(branch) || !hasExactKeys(branch, DECISION_BRANCH_KEYS)) return null;
    const constVal = getOwnRecordValue(branch, "const");
    if (constVal === undefined || constVal === null) return null;
    if (canonicalJson(constVal) === null) return null;
    const optionMeta = validateOptionMetadata(getOwnRecordValue(branch, "x-zavod-option"));
    if (!optionMeta) return null;
    anyOf.push({ const: constVal, "x-zavod-option": optionMeta });
  }

  return {
    type: "object",
    required: ["decision"],
    properties: { decision: { anyOf } },
    "x-zavod-permission": permissionMeta,
  };
}

export function reconcileActionContext(
  meta: PermissionMetadata,
  payload: Record<string, unknown>,
): ReconciledActionContext {
  const conflicts: ("command" | "cwd" | "reason")[] = [];
  const resolve = (field: "command" | "cwd" | "reason"): string | null => {
    const metaVal = nonEmptyString(meta[field]);
    const hasPayload =
      Object.hasOwn(payload, field) && payload[field] !== undefined && payload[field] !== null;
    const payloadRaw = hasPayload ? payload[field] : undefined;
    const payloadVal = nonEmptyString(payloadRaw);
    if (
      (metaVal !== null && hasPayload && payloadRaw !== metaVal) ||
      (metaVal === null && payloadVal !== null)
    ) {
      conflicts.push(field);
      return null;
    }
    return metaVal;
  };
  return {
    command: resolve("command"),
    cwd: resolve("cwd"),
    agentReason: resolve("reason"),
    conflicts,
    conflictNote:
      conflicts.length > 0
        ? `Сведения о действии в схеме и исходном запросе расходятся (${conflicts.join(", ")})`
        : null,
  };
}

function verifiedNumericDecisions(
  branches: PermissionSchema["properties"]["decision"]["anyOf"],
  exactValues: unknown,
  available: readonly unknown[] | undefined,
): VerifiedDecisionMatch[] {
  // Compatibility with owners that verified numeric choices before emitting
  // exact schema and payload projections.
  if (!isRecord(exactValues)) return [];
  const availableKeys = available && new Set(available.map((value) => canonicalJson(value)));
  const numeric: Array<VerifiedDecisionMatch & { exactDecisionJson: string }> = [];
  const exactCounts = new Map<string, number>();

  branches.forEach((branch, index) => {
    if (!containsJsonNumber(branch.const)) return;
    const exact = getOwnRecordValue(exactValues, String(index));
    const key = canonicalJson(branch.const);
    if (typeof exact !== "string" || key === null || (availableKeys && !availableKeys.has(key))) return;
    try {
      if (canonicalJson(JSON.parse(exact)) !== key) return;
    } catch {
      return;
    }

    // The API includes only exact, unique values verified against both sources.
    // The parsed value checks projection consistency, never numeric identity.
    exactCounts.set(exact, (exactCounts.get(exact) ?? 0) + 1);
    numeric.push({ decision: branch.const, meta: branch["x-zavod-option"], exactDecisionJson: exact });
  });

  return numeric.filter((match) => exactCounts.get(match.exactDecisionJson) === 1);
}

export function reconcileVerifiedDecisions(
  schema: PermissionSchema,
  payloadJson: Record<string, unknown>,
  exactValues?: unknown,
): ReconciledDecisions {
  const branches = schema.properties.decision.anyOf;
  const rawAvailable = payloadJson["availableDecisions"];
  let available: unknown[] | undefined;
  if (Object.hasOwn(payloadJson, "availableDecisions")) {
    if (!Array.isArray(rawAvailable)) {
      return {
        matches: [],
        emptyDecisionList: false,
        hasDiscrepancy: true,
        discrepancyNote: "Список допустимых решений повреждён и не совпадает со схемой",
      };
    }
    if (rawAvailable.length === 0) {
      return {
        matches: [],
        emptyDecisionList: true,
        hasDiscrepancy: true,
        discrepancyNote: "Сервер передал пустой список решений, варианты схемы не применяются",
      };
    }
    available = rawAvailable;
  }

  const exactBranches = branches.filter((branch) => !containsJsonNumber(branch.const));
  const schemaIndex = indexUniqueByJson(exactBranches, (branch) => branch.const);
  const candidates = available
    ? available.filter((value) => !containsJsonNumber(value))
    : exactBranches.map((branch) => branch.const);
  const candidateIndex = indexUniqueByJson(candidates, (value) => value);
  const matches: VerifiedDecisionMatch[] = [];
  for (const decision of candidates) {
    const key = canonicalJson(decision);
    if (key === null || candidateIndex.entries.get(key) === null) continue;
    const branch = schemaIndex.entries.get(key);
    if (branch) {
      matches.push({
        decision,
        meta: branch["x-zavod-option"],
        exactDecisionJson: containsNumber(decision, (item) => item instanceof ExactJsonNumber)
          ? key
          : undefined,
      });
    }
  }
  matches.push(...verifiedNumericDecisions(branches, exactValues, available));

  const hasDiscrepancy =
    schemaIndex.hasIssues ||
    candidateIndex.hasIssues ||
    matches.length !== branches.length ||
    (available !== undefined && matches.length !== available.length);
  const noMatches = available
    ? "Ни один вариант не совпал однозначно между схемой и списком сервера, отправка заблокирована"
    : "В схеме не осталось однозначных вариантов решения, отправка заблокирована";
  const partial = available
    ? "Часть вариантов пропущена из-за дубликатов или расхождения со схемой, показаны только однозначно совпавшие"
    : "Дублирующиеся или неподтверждённые варианты схемы пропущены, показаны только однозначные";
  return {
    matches,
    emptyDecisionList: false,
    hasDiscrepancy,
    discrepancyNote: matches.length === 0 ? noMatches : hasDiscrepancy ? partial : null,
  };
}

export function isUnverifiedPersistentNativeOption(meta: PermissionOptionMetadata): boolean {
  if (meta.nativeKind !== "allow_always" && meta.nativeKind !== "reject_always") return false;
  if (meta.kind === "allow_always" || meta.kind === "deny_always") return false;
  return !(meta.kind === "allow_rule" && Array.isArray(meta.prefix) && meta.prefix.length > 0);
}

export function extractPayloadUnavailableOptions(
  payload: Record<string, unknown>,
): UnavailablePermissionOption[] {
  const raw = getOwnRecordValue(payload, "unavailablePermissionOptions");
  if (!Array.isArray(raw)) return [];
  const out: UnavailablePermissionOption[] = [];
  for (const entry of raw) {
    if (!isRecord(entry)) continue;
    const optionId = nonEmptyString(getOwnRecordValue(entry, "optionId")) ?? undefined;
    const name = nonEmptyString(getOwnRecordValue(entry, "name")) ?? undefined;
    const nativeKind = nonEmptyString(getOwnRecordValue(entry, "nativeKind")) ?? undefined;
    if (!optionId && !name && !nativeKind) continue;
    out.push({ optionId, name, nativeKind, reason: UNAVAILABLE_RULE_REASON });
  }
  return out;
}

export function isLegacyAcpConfirm(
  schemaJson: Record<string, unknown>,
  payload: Record<string, unknown>,
): boolean {
  if (!isRecord(getOwnRecordValue(payload, "toolCall"))) return false;
  const avail = getOwnRecordValue(payload, "availableDecisions");
  if (!Array.isArray(avail) || avail.length === 0) return false;
  const props = getOwnRecordValue(schemaJson, "properties");
  const decision = isRecord(props) ? getOwnRecordValue(props, "decision") : undefined;
  const schemaEnum = isRecord(decision) ? getOwnRecordValue(decision, "enum") : undefined;
  if (!Array.isArray(schemaEnum) || schemaEnum.length !== avail.length) return false;
  return avail.every(
    (item, idx) =>
      typeof item === "string" && typeof schemaEnum[idx] === "string" && item === schemaEnum[idx],
  );
}

const LEGACY_EDITABLE_DENIED_REJECTION_SCHEMA_JSON = canonicalJson({
  type: "object",
  required: ["decision"],
  properties: {
    decision: {
      oneOf: [
        { type: "string", enum: ["approved", "approved_for_session", "abort"] },
        {
          type: "object",
          required: ["denied"],
          additionalProperties: false,
          properties: {
            denied: {
              type: "object",
              required: ["rejection"],
              additionalProperties: false,
              properties: { rejection: { type: "string" } },
            },
          },
        },
      ],
    },
  },
});

/**
 * Matches only the exact canonical legacy confirm schema produced by
 * execCommandApproval/applyPatchApproval so extra schema constraints
 * (e.g. maxLength/const) never get silently ignored.
 */
export function schemaAllowsEditableDeniedRejection(schemaJson: Record<string, unknown>): boolean {
  return (
    LEGACY_EDITABLE_DENIED_REJECTION_SCHEMA_JSON !== null &&
    canonicalJson(schemaJson) === LEGACY_EDITABLE_DENIED_REJECTION_SCHEMA_JSON
  );
}

export function extractDeniedRejection(value: unknown): string | null {
  if (!isRecord(value)) return null;
  const keys = Object.keys(value);
  if (keys.length !== 1 || keys[0] !== "denied") return null;
  const denied = value["denied"];
  if (!isRecord(denied)) return null;
  const deniedKeys = Object.keys(denied);
  if (deniedKeys.length !== 1 || deniedKeys[0] !== "rejection") return null;
  return typeof denied["rejection"] === "string" ? denied["rejection"] : null;
}
