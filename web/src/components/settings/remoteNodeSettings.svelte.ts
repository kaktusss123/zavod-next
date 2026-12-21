import type { NodeInfo, Schemas } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import type { NodeColorId, NodeIconId } from "../../lib/nodeIcons.js";
import {
  normalizeNewSessionDefaults,
  normalizeTriggerModel,
  type PreferencesStore,
} from "../../stores/preferences.svelte.js";
import { nodeIsLocal, type NodeRemoteSettingsCacheEntry } from "./types.js";

const EMPTY_CACHE_ENTRY: NodeRemoteSettingsCacheEntry = {
  state: null,
  loading: false,
  error: null,
};

export interface RemoteNodeSettingsHost {
  readonly isOpen: () => boolean;
  readonly getNodes: () => readonly NodeInfo[];
  readonly getLocalNodeId: () => string | null;
  readonly getPreferences: () => PreferencesStore;
  readonly getOnLoadNodeSettings: () =>
    | ((nodeId: string) => Promise<Schemas["NodeSettingsResponse"]>)
    | undefined;
  readonly getOnSaveNodeSettings: () =>
    | ((
        nodeId: string,
        body: Schemas["UpdateNodeSettingsRequest"],
      ) => Promise<Schemas["NodeSettingsResponse"]>)
    | undefined;
  readonly getOnRefreshNodes: () =>
    | ((options?: { readonly refresh?: boolean }) => Promise<void> | void)
    | undefined;
}

/**
 * Coordinates cached GET/PUT NodeSettings calls for remote peers and unified
 * identity / new-session-default writes across both local and remote nodes.
 */
export class RemoteNodeSettingsController {
  cache = $state<Record<string, NodeRemoteSettingsCacheEntry>>({});
  private readonly loadSeqByNode: Record<string, number> = Object.create(null);
  private closeEpoch = 0;

  constructor(private readonly host: RemoteNodeSettingsHost) {}

  getCloseEpoch(): number {
    return this.closeEpoch;
  }

  entry(nodeId: string | null | undefined): NodeRemoteSettingsCacheEntry {
    if (!nodeId) return EMPTY_CACHE_ENTRY;
    return this.cache[nodeId] ?? EMPTY_CACHE_ENTRY;
  }

  setUpdated(nodeId: string, updated: Schemas["NodeSettingsResponse"] | null): void {
    this.cache = {
      ...this.cache,
      [nodeId]: { state: updated, loading: false, error: null },
    };
  }

  async load(nodeId: string, force = false): Promise<void> {
    const onLoad = this.host.getOnLoadNodeSettings();
    if (!onLoad) return;
    const node = this.host.getNodes().find((n) => n.nodeId === nodeId);
    if (!node || nodeIsLocal(node, this.host.getLocalNodeId())) return;
    if (node.state !== "online" || node.supportsNodeSettings !== true) return;
    const existing = this.cache[nodeId];
    if (!force && (existing?.loading || existing?.state)) return;

    const seq = (this.loadSeqByNode[nodeId] ?? 0) + 1;
    this.loadSeqByNode[nodeId] = seq;
    this.cache = {
      ...this.cache,
      [nodeId]: { state: existing?.state ?? null, loading: true, error: null },
    };
    try {
      const res = await onLoad(nodeId);
      if (this.loadSeqByNode[nodeId] !== seq) return;
      this.cache = {
        ...this.cache,
        [nodeId]: { state: res, loading: false, error: null },
      };
    } catch (err) {
      if (this.loadSeqByNode[nodeId] !== seq) return;
      const msg =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить настройки узла.";
      this.cache = {
        ...this.cache,
        [nodeId]: { state: existing?.state ?? null, loading: false, error: msg },
      };
    }
  }

  async save(
    nodeId: string,
    updater: (current: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
  ): Promise<boolean> {
    const onSave = this.host.getOnSaveNodeSettings();
    if (!onSave) return false;
    const entry = this.cache[nodeId];
    if (!entry?.state) return false;
    const epoch = this.closeEpoch;
    try {
      const res = await onSave(nodeId, {
        expectedVersion: entry.state.version,
        settings: updater(entry.state.settings ?? {}),
      });
      if (this.host.isOpen() && epoch === this.closeEpoch) {
        this.cache = {
          ...this.cache,
          [nodeId]: { state: res, loading: false, error: null },
        };
      }
      return true;
    } catch (err) {
      if (!this.host.isOpen() || epoch !== this.closeEpoch) return false;
      const msg =
        err instanceof ApiError && err.status === 409
          ? "Настройки узла изменены в другом браузере. Обновите данные узла."
          : err instanceof Error && err.message
            ? err.message
            : "Не удалось сохранить настройки узла.";
      this.cache = {
        ...this.cache,
        [nodeId]: { state: entry.state, loading: false, error: msg },
      };
      return false;
    }
  }

  async saveNodeIdentity(
    node: NodeInfo | null,
    next: {
      readonly displayName?: string;
      readonly icon?: NodeIconId | "";
      readonly color?: NodeColorId | "";
    },
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    if (!node) return { ok: false, error: "Узел не выбран." };
    if (node.state !== "online" || node.supportsNodeSettings !== true) {
      return { ok: false, error: "Узел недоступен для записи." };
    }
    const isLocal = nodeIsLocal(node, this.host.getLocalNodeId());
    if (isLocal) {
      const res = await this.host.getPreferences().setNodeIdentity(next);
      if (res.ok) {
        await this.refreshNodesQuietly();
      }
      return res;
    }
    if (!this.host.getOnSaveNodeSettings()) {
      return { ok: false, error: "Сохранение настроек удалённого узла недоступно." };
    }
    if (!this.cache[node.nodeId]?.state) {
      await this.load(node.nodeId, true);
    }
    const ok = await this.save(node.nodeId, (cur) => ({
      ...cur,
      ...(next.displayName !== undefined ? { nodeDisplayName: next.displayName } : {}),
      ...(next.icon !== undefined ? { nodeIcon: next.icon } : {}),
      ...(next.color !== undefined ? { nodeColor: next.color } : {}),
    }));
    if (ok) {
      await this.refreshNodesQuietly();
      return { ok: true };
    }
    return {
      ok: false,
      error: this.cache[node.nodeId]?.error ?? "Не удалось сохранить имя и иконку узла.",
    };
  }

  async saveNewSessionDefaults(
    node: NodeInfo | null,
    next: Schemas["NewSessionDefaults"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    if (!node) return { ok: false, error: "Узел не выбран." };
    if (node.state !== "online" || node.supportsNodeSettings !== true) {
      return { ok: false, error: "Узел недоступен для записи." };
    }
    const normalized = normalizeNewSessionDefaults(next);
    const isLocal = nodeIsLocal(node, this.host.getLocalNodeId());
    if (isLocal) {
      const res = await this.host.getPreferences().setNewSessionDefaults(normalized);
      if (res.ok) {
        await this.refreshNodesQuietly();
      }
      return res;
    }
    if (!this.host.getOnSaveNodeSettings()) {
      return { ok: false, error: "Сохранение настроек удалённого узла недоступно." };
    }
    if (!this.cache[node.nodeId]?.state) {
      await this.load(node.nodeId, true);
    }
    const ok = await this.save(node.nodeId, (cur) => {
      const updated: Schemas["NodeSettings"] = { ...cur };
      if (normalized) {
        updated.newSessionDefaults = normalized;
      } else {
        delete updated.newSessionDefaults;
      }
      return updated;
    });
    if (ok) {
      await this.refreshNodesQuietly();
      return { ok: true };
    }
    return {
      ok: false,
      error: this.cache[node.nodeId]?.error ?? "Не удалось сохранить умолчания новой сессии.",
    };
  }

  async saveTriggerModel(
    node: NodeInfo | null,
    next: Schemas["TriggerModel"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    if (!node) return { ok: false, error: "Узел не выбран." };
    if (node.state !== "online" || node.supportsNodeSettings !== true) {
      return { ok: false, error: "Узел недоступен для записи." };
    }
    const normalized = normalizeTriggerModel(next);
    const isLocal = nodeIsLocal(node, this.host.getLocalNodeId());
    if (isLocal) {
      return this.host.getPreferences().setTriggerModel(normalized);
    }
    if (!this.host.getOnSaveNodeSettings()) {
      return { ok: false, error: "Сохранение настроек удалённого узла недоступно." };
    }
    if (!this.cache[node.nodeId]?.state) {
      await this.load(node.nodeId, true);
    }
    const ok = await this.save(node.nodeId, (cur) => {
      const updated: Schemas["NodeSettings"] = { ...cur };
      if (normalized) {
        updated.triggerModel = normalized;
      } else {
        delete updated.triggerModel;
      }
      return updated;
    });
    if (ok) {
      return { ok: true };
    }
    return {
      ok: false,
      error: this.cache[node.nodeId]?.error ?? "Не удалось сохранить модель для триггеров.",
    };
  }

  resetOnClose(): void {
    this.closeEpoch += 1;
    this.cache = {};
    for (const key of Object.keys(this.loadSeqByNode)) {
      this.loadSeqByNode[key] = (this.loadSeqByNode[key] ?? 0) + 1;
    }
  }

  canSaveNode(node: NodeInfo): boolean {
    const prefs = this.host.getPreferences();
    if (nodeIsLocal(node, this.host.getLocalNodeId())) {
      return (
        prefs.serverSyncLoaded &&
        prefs.serverSyncNodeId === node.nodeId &&
        !prefs.serverSyncConflict
      );
    }
    const entry = this.entry(node.nodeId);
    return Boolean(this.host.getOnSaveNodeSettings()) && !entry.loading && entry.state !== null;
  }

  identitySyncNotice(node: NodeInfo): string | null {
    const prefs = this.host.getPreferences();
    if (nodeIsLocal(node, this.host.getLocalNodeId())) {
      if (prefs.serverSyncConflict) {
        return "Обновите настройки узла перед изменением имени и иконки.";
      }
      if (prefs.serverSyncError) return prefs.serverSyncError;
      if (!prefs.serverSyncLoaded && node.supportsNodeSettings === true) {
        return "Загрузка настроек узла…";
      }
      return null;
    }
    const entry = this.entry(node.nodeId);
    if (entry.error) return entry.error;
    if (entry.loading && !entry.state) return "Загрузка настроек узла…";
    return null;
  }

  async reloadNode(node: NodeInfo): Promise<void> {
    if (nodeIsLocal(node, this.host.getLocalNodeId())) {
      await this.host.getPreferences().reloadNodeSettings();
    } else if (this.host.getOnLoadNodeSettings()) {
      await this.load(node.nodeId, true);
    }
    await this.refreshNodesQuietly();
  }

  private async refreshNodesQuietly(): Promise<void> {
    try {
      await this.host.getOnRefreshNodes()?.();
    } catch {
      // Save succeeded; ignore best-effort catalog refresh failures.
    }
  }
}
