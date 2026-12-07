import type { KeyValueStorage } from "./firstSendRecoveryStorage.js";
import {
  getSessionCommandRecoveryRecordKey,
  makeUnkeyedRecoveryKey,
  readSessionCommandRecoveryRecords,
  resolveSessionCommandStorage,
  sanitizeSessionCommandRecoveryRecord,
  serializeSessionCommandRecoveryRecords,
  writeSessionCommandRecoveryRecords,
  type SessionCommandKind,
  type SessionCommandRecoveryRecord,
  type SessionCommandRecoveryRecordByKind,
  type UnkeyedSessionCommandKind,
} from "./sessionCommandRecoveryStorage.js";

export const STORAGE_UNAVAILABLE_RECOVERY_WARNING =
  "Хранилище вкладки недоступно — при обновлении страницы восстановление незавершённой операции будет потеряно. Работа продолжается в памяти.";

export const STORAGE_CORRUPTED_RECOVERY_WARNING =
  "Сохранённые данные сверки команд в этой вкладке повреждены и были очищены. Автоматический повтор не выполняется — проверьте историю сессии перед новой отправкой.";

export const STORAGE_UNREADABLE_RECOVERY_WARNING =
  "Не удалось прочитать сохранённые данные сверки команд в этой вкладке. Автоматический повтор не выполняется — проверьте историю сессии перед новой отправкой.";

/**
 * Shared tab-scoped ledger for minimal non-private recovery keys of addressed
 * session commands (`send`, `queue`, `steer`, `queue_promote`, `dialog_respond`).
 * Writes to sessionStorage only when the serialized record set actually changes,
 * and degrades honestly to in-memory operation if storage is unavailable or fails.
 */
export class SessionCommandRecoveryLedger {
  storageWarning = $state<string | null>(null);
  corruptionWarning = $state<string | null>(null);

  private readonly storage: KeyValueStorage | null;
  private readonly records: Record<string, SessionCommandRecoveryRecord> =
    Object.create(null);
  private lastWrittenJson: string | null = null;

  constructor(customStorage?: KeyValueStorage | null) {
    const resolved = resolveSessionCommandStorage(customStorage);
    if (resolved.kind === "ok") {
      this.storage = resolved.storage;
      const read = readSessionCommandRecoveryRecords(this.storage);
      if (read.kind === "ok") {
        for (const rec of read.records) {
          this.records[getSessionCommandRecoveryRecordKey(rec)] = rec;
        }
        this.lastWrittenJson = serializeSessionCommandRecoveryRecords(
          Object.values(this.records),
        );
      } else if (read.kind === "empty") {
        this.lastWrittenJson = "[]";
      } else if (read.kind === "corrupted") {
        this.corruptionWarning = STORAGE_CORRUPTED_RECOVERY_WARNING;
        this.lastWrittenJson = read.cleared ? "[]" : null;
      } else {
        this.corruptionWarning = STORAGE_UNREADABLE_RECOVERY_WARNING;
      }
    } else {
      this.storage = null;
      if (resolved.kind === "error") {
        this.storageWarning = STORAGE_UNAVAILABLE_RECOVERY_WARNING;
      }
    }
  }

  get activeWarning(): string | null {
    return this.corruptionWarning ?? this.storageWarning;
  }

  dismissWarnings(): void {
    this.storageWarning = null;
    this.corruptionWarning = null;
  }

  getAll(): readonly SessionCommandRecoveryRecord[] {
    return Object.values(this.records);
  }

  getByKind<K extends SessionCommandKind>(
    kind: K,
  ): SessionCommandRecoveryRecordByKind<K>[] {
    const out: SessionCommandRecoveryRecordByKind<K>[] = [];
    for (const rec of Object.values(this.records)) {
      if (rec.kind === kind) {
        out.push(rec as SessionCommandRecoveryRecordByKind<K>);
      }
    }
    return out;
  }

  upsert(record: SessionCommandRecoveryRecord): boolean {
    const clean = sanitizeSessionCommandRecoveryRecord(record);
    if (!clean) return false;
    this.records[getSessionCommandRecoveryRecordKey(clean)] = clean;
    return this.flush(true);
  }

  remove(commandId: string): boolean {
    if (!(commandId in this.records)) return true;
    delete this.records[commandId];
    return this.flush(false);
  }

  removeUnkeyed(
    kind: UnkeyedSessionCommandKind,
    nodeId: string,
    sessionId: string,
  ): boolean {
    const key = makeUnkeyedRecoveryKey(kind, nodeId, sessionId);
    if (!(key in this.records)) return true;
    delete this.records[key];
    return this.flush(false);
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    const entries = Object.entries(this.records);
    if (removedIds.length === 0 || entries.length === 0) return;
    const removed: Record<string, true> = Object.create(null);
    for (const id of removedIds) {
      removed[id] = true;
    }
    let changed = false;
    for (const [commandId, rec] of entries) {
      if (rec.nodeId === nodeId && rec.sessionId in removed) {
        delete this.records[commandId];
        changed = true;
      }
    }
    if (changed) {
      this.flush(false);
    }
  }

  private flush(warnOnUnavailable: boolean): boolean {
    const list = Object.values(this.records);
    const serialized = serializeSessionCommandRecoveryRecords(list);
    if (!this.storage) {
      if (warnOnUnavailable && !this.storageWarning) {
        this.storageWarning = STORAGE_UNAVAILABLE_RECOVERY_WARNING;
      }
      return false;
    }
    if (serialized === this.lastWrittenJson) {
      return true;
    }
    const result = writeSessionCommandRecoveryRecords(this.storage, list);
    if (result.ok) {
      this.lastWrittenJson = result.serialized;
      return true;
    }
    if (warnOnUnavailable && !this.storageWarning) {
      this.storageWarning = STORAGE_UNAVAILABLE_RECOVERY_WARNING;
    }
    return false;
  }
}
