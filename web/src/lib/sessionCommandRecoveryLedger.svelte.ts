import { SvelteMap, SvelteSet } from "svelte/reactivity";
import type { KeyValueStorage } from "./firstSendRecoveryStorage.js";
import {
  getSessionCommandRecoveryRecordKey,
  makeUnkeyedRecoveryKey,
  prepareSessionCommandRecoveryRecords,
  readSessionCommandRecoveryRecords,
  resolveSessionCommandStorage,
  sanitizeSessionCommandRecoveryRecord,
  serializeSessionCommandRecoveryRecords,
  writePreparedSessionCommandRecoveryRecords,
  type SessionCommandKind,
  type SessionCommandRecoveryRecord,
  type SessionCommandRecoveryRecordByKind,
  type UnkeyedSessionCommandKind,
} from "./sessionCommandRecoveryStorage.js";

export const STORAGE_UNAVAILABLE_RECOVERY_WARNING =
  "Хранилище вкладки недоступно — при обновлении страницы восстановление незавершённой операции будет потеряно. Работа продолжается в памяти.";

export const STORAGE_TRUNCATED_RECOVERY_WARNING =
  "Превышен лимит записей восстановления в этой вкладке — часть операций очереди может не восстановиться после перезагрузки.";

export const STORAGE_CORRUPTED_RECOVERY_WARNING =
  "Сохранённые данные сверки команд в этой вкладке повреждены и были очищены. Автоматический повтор не выполняется — проверьте историю сессии перед новой отправкой.";

export const STORAGE_UNREADABLE_RECOVERY_WARNING =
  "Не удалось прочитать сохранённые данные сверки команд в этой вкладке. Автоматический повтор не выполняется — проверьте историю сессии перед новой отправкой.";

function isQueueMutationRecord(record: SessionCommandRecoveryRecord): boolean {
  return record.kind === "queue_edit" || record.kind === "queue_delete";
}

/**
 * Shared tab-scoped ledger for minimal non-private recovery keys of addressed
 * session commands (`send`, `queue`, `steer`, `queue_promote`, `dialog_respond`,
 * unkeyed session-control commands, and versioned queue mutations).
 * Writes to sessionStorage only when the serialized record set actually changes,
 * and degrades honestly to in-memory operation if storage is unavailable or fails.
 */
export class SessionCommandRecoveryLedger {
  storageWarning = $state<string | null>(null);
  corruptionWarning = $state<string | null>(null);

  private readonly storage: KeyValueStorage | null;
  private readonly records = new SvelteMap<string, SessionCommandRecoveryRecord>();
  private lastWrittenJson: string | null = null;
  private readonly restoredLegacyKeys = new SvelteSet<string>();

  constructor(
    customStorage?: KeyValueStorage | null,
    private readonly restoreOnly = false,
  ) {
    const resolved = resolveSessionCommandStorage(customStorage);
    if (resolved.kind === "ok") {
      this.storage = resolved.storage;
      const read = readSessionCommandRecoveryRecords(this.storage);
      if (read.kind === "ok") {
        this.lastWrittenJson = serializeSessionCommandRecoveryRecords(read.records);
        for (const rec of read.records) {
          // Recovered in-flight queue mutations are uncertain after reload.
          const normalized =
            isQueueMutationRecord(rec) && rec.status === "pending"
              ? { ...rec, status: "uncertain" as const }
              : rec;
          const key = getSessionCommandRecoveryRecordKey(normalized);
          this.restoredLegacyKeys.add(key);
          this.records.set(key, normalized);
        }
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

  get(key: string): SessionCommandRecoveryRecord | undefined {
    return this.records.get(key);
  }

  getAll(): readonly SessionCommandRecoveryRecord[] {
    return Array.from(this.records.values());
  }

  getByKind<K extends SessionCommandKind>(
    kind: K,
  ): SessionCommandRecoveryRecordByKind<K>[] {
    const out: SessionCommandRecoveryRecordByKind<K>[] = [];
    for (const rec of this.records.values()) {
      if (rec.kind === kind) {
        out.push(rec as SessionCommandRecoveryRecordByKind<K>);
      }
    }
    return out;
  }

  upsert(record: SessionCommandRecoveryRecord): boolean {
    const clean = sanitizeSessionCommandRecoveryRecord(record);
    if (!clean) return false;
    const key = getSessionCommandRecoveryRecordKey(clean);
    this.records.set(key, clean);
    if (this.restoreOnly) return true;
    return this.flush(true);
  }

  remove(key: string): boolean {
    if (!this.records.has(key)) return true;
    this.records.delete(key);
    this.restoredLegacyKeys.delete(key);
    return this.flush(false);
  }

  removeUnkeyed(
    kind: UnkeyedSessionCommandKind,
    nodeId: string,
    sessionId: string,
  ): boolean {
    return this.remove(makeUnkeyedRecoveryKey(kind, nodeId, sessionId));
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0 || this.records.size === 0) return;
    const removed: Record<string, true> = Object.create(null);
    for (const id of removedIds) {
      removed[id] = true;
    }
    let changed = false;
    for (const [key, rec] of Array.from(this.records.entries())) {
      if (rec.nodeId === nodeId && rec.sessionId in removed) {
        this.records.delete(key);
        this.restoredLegacyKeys.delete(key);
        changed = true;
      }
    }
    if (changed) {
      this.flush(false);
    }
  }

  private flush(warnOnUnavailable: boolean): boolean {
    if (this.restoreOnly && this.restoredLegacyKeys.size > 0) return true;
    const prepared = prepareSessionCommandRecoveryRecords(
      this.restoreOnly ? [] : Array.from(this.records.values()),
    );
    if (!this.storage) {
      if (warnOnUnavailable && !this.storageWarning) {
        this.storageWarning = STORAGE_UNAVAILABLE_RECOVERY_WARNING;
      }
      return false;
    }
    if (prepared.serialized !== this.lastWrittenJson) {
      if (!writePreparedSessionCommandRecoveryRecords(this.storage, prepared.serialized)) {
        if (warnOnUnavailable && !this.storageWarning) {
          this.storageWarning = STORAGE_UNAVAILABLE_RECOVERY_WARNING;
        }
        return false;
      }
      this.lastWrittenJson = prepared.serialized;
    }
    if (prepared.truncated) {
      if (warnOnUnavailable && !this.storageWarning) {
        this.storageWarning = STORAGE_TRUNCATED_RECOVERY_WARNING;
      }
      return false;
    }
    return true;
  }
}
