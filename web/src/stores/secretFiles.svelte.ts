import { SvelteMap } from "svelte/reactivity";
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  isSecretFileExpired,
  type SecretFile,
} from "../lib/sessionSecretFiles.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { uuidv7 } from "../lib/uuidv7.js";

export interface SessionSecretsState {
  readonly items: readonly SecretFile[];
  readonly loading: boolean;
  readonly loaded: boolean;
  readonly busyId: string | null;
  readonly saving: boolean;
  readonly error: string | null;
}

const EMPTY_STATE: SessionSecretsState = {
  items: [],
  loading: false,
  loaded: false,
  busyId: null,
  saving: false,
  error: null,
};

function formatSecretError(err: unknown, fallback: string): string {
  if (err instanceof ApiError) {
    if (err.isNodeOffline) return "Машина не в сети.";
    if (err.isUncertain) return "Ответ потерян до подтверждения. Обновите список перед повтором.";
    if (err.isNotFound) return "Секретный файл уже удалён или истёк.";
    return err.message || fallback;
  }
  if (err instanceof Error && err.message) {
    return err.message;
  }
  return fallback;
}

export class SecretFilesStore {
  private readonly states = new SvelteMap<string, SessionSecretsState>();
  private readonly api: ZavodApi;
  private readonly generateId: () => string;

  constructor(api: ZavodApi, generateId: () => string = uuidv7) {
    this.api = api;
    this.generateId = generateId;
  }

  getState(nodeId: string, sessionId: string): SessionSecretsState {
    return this.states.get(sessionAddressKey(nodeId, sessionId)) ?? EMPTY_STATE;
  }

  private patch(
    nodeId: string,
    sessionId: string,
    updater: (prev: SessionSecretsState) => SessionSecretsState,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const prev = this.states.get(key) ?? EMPTY_STATE;
    this.states.set(key, updater(prev));
  }

  async refresh(nodeId: string, sessionId: string): Promise<readonly SecretFile[]> {
    if (!this.api.listSecretFiles) {
      return [];
    }
    this.patch(nodeId, sessionId, (prev) => ({
      ...prev,
      loading: true,
      error: null,
    }));
    try {
      const raw = await this.api.listSecretFiles(nodeId, sessionId);
      const now = Date.now();
      const items = raw.filter((item) => !isSecretFileExpired(item, now));
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        items,
        loading: false,
        loaded: true,
        error: null,
      }));
      return items;
    } catch (err) {
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        loading: false,
        error: formatSecretError(err, "Не удалось загрузить секретные файлы."),
      }));
      return this.getState(nodeId, sessionId).items;
    }
  }

  async create(
    nodeId: string,
    sessionId: string,
    params: {
      readonly name: string;
      readonly value: string;
      readonly keepUntilDeleted: boolean;
    },
  ): Promise<string | null> {
    if (!this.api.createSecretFile) {
      return null;
    }
    this.patch(nodeId, sessionId, (prev) => ({
      ...prev,
      saving: true,
      error: null,
    }));
    const secretId = this.generateId();
    const commandId = this.generateId();
    try {
      const receipt = await this.api.createSecretFile(
        nodeId,
        sessionId,
        {
          secretId,
          name: params.name,
          value: params.value,
          keepUntilDeleted: params.keepUntilDeleted,
        },
        commandId,
      );
      await this.refresh(nodeId, sessionId);
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        saving: false,
        error: null,
      }));
      return receipt.resultId ?? secretId;
    } catch (err) {
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        saving: false,
        error: formatSecretError(err, "Не удалось сохранить секретный файл."),
      }));
      return null;
    }
  }

  async setKeepUntilDeleted(
    nodeId: string,
    sessionId: string,
    secretId: string,
    keepUntilDeleted: boolean,
  ): Promise<boolean> {
    if (!this.api.updateSecretFileRetention) {
      return false;
    }
    this.patch(nodeId, sessionId, (prev) => ({
      ...prev,
      busyId: secretId,
      error: null,
    }));
    try {
      await this.api.updateSecretFileRetention(nodeId, sessionId, secretId, keepUntilDeleted);
      await this.refresh(nodeId, sessionId);
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        busyId: null,
      }));
      return true;
    } catch (err) {
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        busyId: null,
        error: formatSecretError(err, "Не удалось обновить срок хранения."),
      }));
      await this.refresh(nodeId, sessionId);
      return false;
    }
  }

  async remove(
    nodeId: string,
    sessionId: string,
    secretId: string,
  ): Promise<boolean> {
    if (!this.api.deleteSecretFile) {
      return false;
    }
    this.patch(nodeId, sessionId, (prev) => ({
      ...prev,
      busyId: secretId,
      error: null,
    }));
    try {
      await this.api.deleteSecretFile(nodeId, sessionId, secretId);
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        items: prev.items.filter((item) => item.id !== secretId),
        busyId: null,
      }));
      return true;
    } catch (err) {
      this.patch(nodeId, sessionId, (prev) => ({
        ...prev,
        busyId: null,
        error: formatSecretError(err, "Не удалось удалить секретный файл."),
      }));
      await this.refresh(nodeId, sessionId);
      return false;
    }
  }

  clearSession(nodeId: string, sessionId: string): void {
    this.states.delete(sessionAddressKey(nodeId, sessionId));
  }
}
