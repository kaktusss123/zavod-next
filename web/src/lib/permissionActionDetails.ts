import { getOwnRecordValue } from "./dialogs.js";
import { canonicalJson, containsJsonNumber, nonEmptyString } from "./permissionProtocol.js";
import { isRecord } from "./record.js";

const PROTOCOL_PAYLOAD_KEYS = new Set<string>([
  "availableDecisions",
  "unavailablePermissionOptions",
  "threadId",
  "turnId",
  "itemId",
  "callId",
  "sessionId",
  "requestId",
  "streamId",
  "startedAtMs",
  "toolCallId",
]);

const TEXT_HEADING_KEYS = new Set<string>([
  "reason",
  "description",
  "message",
  "prompt",
  "title",
]);

export interface ShownActionSummary {
  readonly command: string | null;
  readonly cwd: string | null;
  readonly title: string | null;
  readonly description: string | null;
  readonly hasPermissionsPayload: boolean;
  readonly conflicts?: readonly ("command" | "cwd" | "reason")[];
}

function setOwnProperty(target: Record<string, unknown>, key: string, value: unknown): void {
  Object.defineProperty(target, key, {
    value,
    enumerable: true,
    writable: true,
    configurable: true,
  });
}

function hasExactRawInputArgsDuplicate(record: Record<string, unknown>): boolean {
  const rawInput = getOwnRecordValue(record, "rawInput");
  const args = getOwnRecordValue(record, "args");
  if (rawInput === undefined || rawInput === null || args === undefined || args === null) {
    return false;
  }
  if (containsJsonNumber(rawInput) || containsJsonNumber(args)) return false;
  const rawKey = canonicalJson(rawInput);
  return rawKey !== null && rawKey === canonicalJson(args);
}

function omitDuplicateArgs(record: Record<string, unknown>): Record<string, unknown> {
  if (!hasExactRawInputArgsDuplicate(record)) return record;
  const out: Record<string, unknown> = {};
  for (const key of Object.keys(record)) {
    if (key === "args") continue;
    setOwnProperty(out, key, record[key]);
  }
  return out;
}

function isAlreadyShownHeading(
  value: unknown,
  title: string | null,
  description: string | null,
): boolean {
  if (typeof value !== "string") return false;
  const trimmed = value.trim();
  if (trimmed.length === 0) return true;
  return (
    (title !== null && trimmed === title.trim()) ||
    (description !== null && trimmed === description.trim())
  );
}

export function extractRawActionTitle(payload: Record<string, unknown>): string | null {
  const direct = nonEmptyString(getOwnRecordValue(payload, "title"));
  if (direct) return direct;
  const toolCall = getOwnRecordValue(payload, "toolCall");
  return isRecord(toolCall) ? nonEmptyString(getOwnRecordValue(toolCall, "title")) : null;
}

/**
 * Projects remaining unshown payload fields into one opaque JSON-safe object
 * without re-parsing driver-specific tool schemas.
 */
export function projectActionDetails(
  payload: Record<string, unknown>,
  shown: ShownActionSummary,
): Record<string, unknown> | null {
  const conflicts = new Set<string>(shown.conflicts ?? []);
  const out: Record<string, unknown> = {};
  let count = 0;

  for (const key of Object.keys(payload)) {
    if (PROTOCOL_PAYLOAD_KEYS.has(key)) continue;
    if (key === "permissions" && shown.hasPermissionsPayload) continue;
    const val = payload[key];
    if (val === undefined || val === null) continue;

    if (!conflicts.has(key)) {
      if (key === "command" && shown.command !== null && val === shown.command) continue;
      if (key === "cwd" && shown.cwd !== null && val === shown.cwd) continue;
      if (
        TEXT_HEADING_KEYS.has(key) &&
        isAlreadyShownHeading(val, shown.title, shown.description)
      ) {
        continue;
      }
    }

    const projected = key === "toolCall" && isRecord(val) ? omitDuplicateArgs(val) : val;
    setOwnProperty(out, key, projected);
    count += 1;
  }

  if (count === 0) return null;
  return omitDuplicateArgs(out);
}
