export const FIRST_SEND_RECOVERY_STORAGE_KEY = "zavod.firstSendRecovery.v1";

const UNSAFE_ID_CHARS_RE = /[\s/\\?#%\p{Cc}]/u;
const URL_SCHEME_RE = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;

export interface KeyValueStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export type FirstSendKeyConflict = "opaque" | "confirmed";

export type FirstSendPersistedUploadState =
  | "pending"
  | "uncertain"
  | "reattached_uncertain"
  | "integrity_conflict"
  | "accepted"
  | "removed";

export interface FirstSendPersistedUploadRecord {
  readonly attachmentId: string;
  readonly state: FirstSendPersistedUploadState;
}

/**
 * Minimal recovery ledger stored in sessionStorage. Contains ONLY technical
 * identifiers and step states; never stores user text, titles, paths, file
 * names/bytes, request parameters, tokens, errors, or server responses.
 */
export interface FirstSendRecoveryRecord {
  readonly version: 1;
  readonly nodeId: string;
  readonly supportsRecovery: boolean;
  readonly createCommandId: string;
  readonly sessionId: string | null;
  readonly createConflict?: FirstSendKeyConflict;
  readonly uploads: readonly FirstSendPersistedUploadRecord[];
  readonly inputCommandId: string | null;
  readonly inputAccepted: boolean;
}

export type ReadRecoveryResult =
  | { readonly kind: "empty" }
  | { readonly kind: "corrupted"; readonly cleared: boolean }
  | { readonly kind: "unreadable" }
  | { readonly kind: "ok"; readonly record: FirstSendRecoveryRecord };

export type StorageAccessResult =
  | { readonly kind: "ok"; readonly storage: KeyValueStorage }
  | { readonly kind: "unavailable" }
  | { readonly kind: "error" };

const VALID_UPLOAD_STATES: ReadonlySet<string> =
  new Set<FirstSendPersistedUploadState>([
    "pending",
    "uncertain",
    "reattached_uncertain",
    "integrity_conflict",
    "accepted",
    "removed",
  ]);

export function resolveDefaultSessionStorage(): StorageAccessResult {
  try {
    const candidate = globalThis.sessionStorage;
    if (
      candidate &&
      typeof candidate.getItem === "function" &&
      typeof candidate.setItem === "function" &&
      typeof candidate.removeItem === "function"
    ) {
      return { kind: "ok", storage: candidate };
    }
    return { kind: "unavailable" };
  } catch {
    return { kind: "error" };
  }
}

export function resolveStorage(
  customStorage: KeyValueStorage | null | undefined,
): StorageAccessResult {
  if (customStorage === undefined) return resolveDefaultSessionStorage();
  if (customStorage === null) return { kind: "unavailable" };
  return { kind: "ok", storage: customStorage };
}

/**
 * Validates stored entity identifiers against URL injection, path traversal,
 * whitespace, and control characters without arbitrary length caps.
 */
export function isSafeEntityId(value: unknown): value is string {
  if (typeof value !== "string" || value.length === 0) return false;
  if (value.startsWith(".") || value.includes("..")) return false;
  if (UNSAFE_ID_CHARS_RE.test(value) || URL_SCHEME_RE.test(value)) return false;
  return true;
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function parseFirstSendRecoveryRecord(
  raw: string,
): FirstSendRecoveryRecord | null {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (!isRecord(parsed) || parsed.version !== 1) return null;

  const {
    nodeId,
    supportsRecovery,
    createCommandId,
    sessionId,
    createConflict,
    uploads,
    inputCommandId,
    inputAccepted,
  } = parsed;

  if (
    !isSafeEntityId(nodeId) ||
    typeof supportsRecovery !== "boolean" ||
    !isSafeEntityId(createCommandId) ||
    (sessionId !== null && !isSafeEntityId(sessionId)) ||
    (createConflict !== undefined &&
      createConflict !== "opaque" &&
      createConflict !== "confirmed") ||
    !Array.isArray(uploads) ||
    (inputCommandId !== null && !isSafeEntityId(inputCommandId)) ||
    typeof inputAccepted !== "boolean"
  ) {
    return null;
  }

  if (sessionId !== null && createConflict !== undefined) {
    return null;
  }
  if (sessionId === null && (inputCommandId !== null || inputAccepted)) {
    return null;
  }
  if (inputAccepted && inputCommandId === null) {
    return null;
  }

  const seenUploadIds = new Set<string>();
  const cleanUploads: FirstSendPersistedUploadRecord[] = [];
  for (const item of uploads) {
    if (!isRecord(item)) return null;
    if (
      !isSafeEntityId(item.attachmentId) ||
      typeof item.state !== "string" ||
      !VALID_UPLOAD_STATES.has(item.state)
    ) {
      return null;
    }
    const state = item.state as FirstSendPersistedUploadState;
    if (
      sessionId === null &&
      (state === "accepted" ||
        state === "uncertain" ||
        state === "reattached_uncertain" ||
        state === "integrity_conflict")
    ) {
      return null;
    }
    if (seenUploadIds.has(item.attachmentId)) return null;
    seenUploadIds.add(item.attachmentId);
    cleanUploads.push({ attachmentId: item.attachmentId, state });
  }

  return {
    version: 1,
    nodeId,
    supportsRecovery,
    createCommandId,
    sessionId,
    ...(createConflict !== undefined ? { createConflict } : {}),
    uploads: cleanUploads,
    inputCommandId,
    inputAccepted,
  };
}

export function readFirstSendRecoveryRecord(
  storage: KeyValueStorage | null,
): ReadRecoveryResult {
  if (!storage) return { kind: "unreadable" };
  let raw: string | null;
  try {
    raw = storage.getItem(FIRST_SEND_RECOVERY_STORAGE_KEY);
  } catch {
    return { kind: "unreadable" };
  }
  if (raw === null || raw.trim() === "") return { kind: "empty" };
  const record = parseFirstSendRecoveryRecord(raw);
  if (!record) {
    return { kind: "corrupted", cleared: clearFirstSendRecoveryRecord(storage) };
  }
  return { kind: "ok", record };
}

export function writeFirstSendRecoveryRecord(
  storage: KeyValueStorage | null,
  record: FirstSendRecoveryRecord,
): boolean {
  if (!storage) return false;
  if (
    !isSafeEntityId(record.nodeId) ||
    !isSafeEntityId(record.createCommandId) ||
    (record.sessionId !== null && !isSafeEntityId(record.sessionId)) ||
    (record.createConflict !== undefined &&
      record.createConflict !== "opaque" &&
      record.createConflict !== "confirmed") ||
    (record.sessionId !== null && record.createConflict !== undefined) ||
    (record.inputCommandId !== null && !isSafeEntityId(record.inputCommandId))
  ) {
    return false;
  }

  const cleanUploads: FirstSendPersistedUploadRecord[] = [];
  for (const upload of record.uploads) {
    if (
      !isSafeEntityId(upload.attachmentId) ||
      !VALID_UPLOAD_STATES.has(upload.state)
    ) {
      return false;
    }
    cleanUploads.push({
      attachmentId: upload.attachmentId,
      state: upload.state,
    });
  }

  // Strictly allowlist serialized fields so user content can never be written.
  const payload: FirstSendRecoveryRecord = {
    version: 1,
    nodeId: record.nodeId,
    supportsRecovery: Boolean(record.supportsRecovery),
    createCommandId: record.createCommandId,
    sessionId: record.sessionId,
    ...(record.createConflict !== undefined
      ? { createConflict: record.createConflict }
      : {}),
    uploads: cleanUploads,
    inputCommandId: record.inputCommandId,
    inputAccepted: Boolean(record.inputAccepted),
  };

  try {
    storage.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, JSON.stringify(payload));
    return true;
  } catch {
    return false;
  }
}

export function clearFirstSendRecoveryRecord(
  storage: KeyValueStorage | null,
): boolean {
  if (!storage) return false;
  try {
    storage.removeItem(FIRST_SEND_RECOVERY_STORAGE_KEY);
    return true;
  } catch {
    // Fallback: neutralize our own completed/discarded/corrupted key with an empty string.
    try {
      storage.setItem(FIRST_SEND_RECOVERY_STORAGE_KEY, "");
      return true;
    } catch {
      return false;
    }
  }
}
