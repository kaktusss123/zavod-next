import type { NodeInfo, Schemas } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import type { NodeColorId, NodeIconId } from "../../lib/nodeIcons.js";
import {
  normalizeAutoRenameSettings,
  normalizeMCPSettings,
  normalizeNewSessionDefaults,
  normalizePermissionRulesRecord,
  normalizeRuntimeSettings,
  normalizeTriggerModel,
  normalizeUpdateSettings,
  normalizeWorkspaceSettings,
  type PreferencesStore,
} from "../../stores/preferences.svelte.js";
import { nodeIsLocal, type NodeRemoteSettingsCacheEntry } from "./types.js";

const EMPTY_CACHE_ENTRY: NodeRemoteSettingsCacheEntry = {
  state: null,
  loading: false,
  error: null,
};

export type NodeSettingsSliceId =
  | "agents_access"
  | "agents_defaults"
  | "agents_autorename"
  | "agents_trigger_model"
  | "agents_mcp"
  | "workspace"
  | "runtime_updates";

export interface NodeSettingsSliceMeta {
  readonly id: NodeSettingsSliceId;
  readonly label: string;
  readonly description: string;
}

export const NODE_SETTINGS_SLICES: readonly NodeSettingsSliceMeta[] = Object.freeze([
  {
    id: "agents_access",
    label: "Режимы доступа и правила",
    description: "Режимы по умолчанию и списки allow/deny для сред",
  },
  {
    id: "agents_defaults",
    label: "Агент, модель и Codex-сервер",
    description: "Умолчания новой сессии и общий сервер Codex",
  },
  {
    id: "agents_autorename",
    label: "Автогенерация названий",
    description: "Среда, модель, язык и стиль заголовков",
  },
  {
    id: "agents_trigger_model",
    label: "Модель для триггеров",
    description: "Среда и модель для оценки триггеров поручений",
  },
  {
    id: "agents_mcp",
    label: "Zavod MCP и субагенты",
    description: "Уровень доступа MCP и доставка ответов субагентов",
  },
  {
    id: "workspace",
    label: "Проекты и Git",
    description: "Корни поиска, папка клонирования и настройки Git",
  },
  {
    id: "runtime_updates",
    label: "Ресурсы и политика обновлений",
    description: "Таймаут простоя, холодный архив, автопроверка и автовозобновление",
  },
]);

export interface PropagationNodeOutcome {
  readonly nodeId: string;
  readonly ok: boolean;
  readonly error?: string;
}

function clonePermissionRules(
  raw:
    | Readonly<
        Record<
          string,
          { readonly allow?: readonly string[]; readonly deny?: readonly string[] }
        >
      >
    | null
    | undefined,
): Record<string, { allow: string[]; deny: string[] }> {
  const normalized = normalizePermissionRulesRecord(raw);
  const out: Record<string, { allow: string[]; deny: string[] }> = {};
  for (const [k, v] of Object.entries(normalized)) {
    out[k] = { allow: [...v.allow], deny: [...v.deny] };
  }
  return out;
}

/**
 * Merges ONLY the selected node-setting slices from `source` onto `target`.
 * Never copies node identity (`nodeDisplayName`, `nodeIcon`, `nodeColor`) or
 * unselected slices.
 */
export function mergeNodeSettingsSlices(
  target: Schemas["NodeSettings"],
  source: Schemas["NodeSettings"],
  slices: readonly NodeSettingsSliceId[],
): Schemas["NodeSettings"] {
  const hasSlice = (id: NodeSettingsSliceId): boolean => slices.includes(id);
  const next: Schemas["NodeSettings"] = { ...target };

  if (hasSlice("agents_access")) {
    next.harnessDefaultModes = { ...(source.harnessDefaultModes ?? {}) };
    next.permissionRules = clonePermissionRules(source.permissionRules);
  }

  if (hasSlice("agents_defaults")) {
    const defaults = normalizeNewSessionDefaults(source.newSessionDefaults);
    if (defaults) {
      next.newSessionDefaults = { ...defaults };
    } else {
      delete next.newSessionDefaults;
    }
  }

  if (hasSlice("agents_autorename")) {
    const autoRename = normalizeAutoRenameSettings(source.autoRename);
    if (autoRename) {
      next.autoRename = { ...autoRename };
    } else {
      delete next.autoRename;
    }
  }

  if (hasSlice("agents_trigger_model")) {
    const triggerModel = normalizeTriggerModel(source.triggerModel);
    if (triggerModel) {
      next.triggerModel = { ...triggerModel };
    } else {
      delete next.triggerModel;
    }
  }

  if (hasSlice("agents_mcp")) {
    const mcp = normalizeMCPSettings(source.mcp);
    if (mcp) {
      next.mcp = { ...mcp };
    } else {
      delete next.mcp;
    }
  }

  if (hasSlice("workspace")) {
    const ws = normalizeWorkspaceSettings(source.workspace);
    if (ws) {
      next.workspace = {
        ...ws,
        ...(ws.projectRoots ? { projectRoots: [...ws.projectRoots] } : {}),
      };
    } else {
      delete next.workspace;
    }
  }

  if (hasSlice("agents_defaults") || hasSlice("runtime_updates")) {
    const targetRt = normalizeRuntimeSettings(target.runtime) ?? {};
    const sourceRt = normalizeRuntimeSettings(source.runtime) ?? {};
    const mergedRt: Schemas["NodeRuntimeSettings"] = { ...targetRt };
    if (hasSlice("agents_defaults")) {
      if (sourceRt.shareCodexAppServer !== undefined) {
        mergedRt.shareCodexAppServer = sourceRt.shareCodexAppServer;
      } else {
        delete mergedRt.shareCodexAppServer;
      }
    }
    if (hasSlice("runtime_updates")) {
      if (sourceRt.harnessIdleTimeoutMinutes !== undefined) {
        mergedRt.harnessIdleTimeoutMinutes = sourceRt.harnessIdleTimeoutMinutes;
      } else {
        delete mergedRt.harnessIdleTimeoutMinutes;
      }
      if (sourceRt.coldArchiveAgeDays !== undefined) {
        mergedRt.coldArchiveAgeDays = sourceRt.coldArchiveAgeDays;
      } else {
        delete mergedRt.coldArchiveAgeDays;
      }
    }
    const normalizedRt = normalizeRuntimeSettings(mergedRt);
    if (normalizedRt) {
      next.runtime = normalizedRt;
    } else {
      delete next.runtime;
    }
  }

  if (hasSlice("runtime_updates")) {
    const upd = normalizeUpdateSettings(source.updates);
    if (upd) {
      next.updates = { ...upd };
    } else {
      delete next.updates;
    }
  }

  return next;
}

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
 * Coordinates cached GET/PUT NodeSettings calls for remote peers, unified
 * local/remote node-setting writes, and multi-node slice propagation.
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

  private async saveNodeField(
    node: NodeInfo | null,
    localSave: (prefs: PreferencesStore) => Promise<{ readonly ok: boolean; readonly error?: string }>,
    remoteUpdater: (cur: Schemas["NodeSettings"]) => Schemas["NodeSettings"],
    fallbackError: string,
    refreshNodes = false,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    if (!node) return { ok: false, error: "Узел не выбран." };
    if (node.state !== "online" || node.supportsNodeSettings !== true) {
      return { ok: false, error: "Узел недоступен для записи." };
    }
    const isLocal = nodeIsLocal(node, this.host.getLocalNodeId());
    if (isLocal) {
      const res = await localSave(this.host.getPreferences());
      if (res.ok && refreshNodes) {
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
    const ok = await this.save(node.nodeId, remoteUpdater);
    if (ok) {
      if (refreshNodes && this.host.getOnRefreshNodes()) {
        await this.refreshNodesQuietly();
      }
      return { ok: true };
    }
    return {
      ok: false,
      error: this.cache[node.nodeId]?.error ?? fallbackError,
    };
  }

  saveNewSessionDefaults(
    node: NodeInfo | null,
    next: Schemas["NewSessionDefaults"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeNewSessionDefaults(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setNewSessionDefaults(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.newSessionDefaults = normalized;
        else delete updated.newSessionDefaults;
        return updated;
      },
      "Не удалось сохранить умолчания новой сессии.",
      true,
    );
  }

  saveTriggerModel(
    node: NodeInfo | null,
    next: Schemas["TriggerModel"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeTriggerModel(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setTriggerModel(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.triggerModel = normalized;
        else delete updated.triggerModel;
        return updated;
      },
      "Не удалось сохранить модель для триггеров.",
    );
  }

  saveMCP(
    node: NodeInfo | null,
    next: Schemas["MCPSettings"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeMCPSettings(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setMCP(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.mcp = normalized;
        else delete updated.mcp;
        return updated;
      },
      "Не удалось сохранить настройки Zavod MCP.",
    );
  }

  saveWorkspace(
    node: NodeInfo | null,
    next: Schemas["WorkspaceSettings"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeWorkspaceSettings(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setWorkspace(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.workspace = normalized;
        else delete updated.workspace;
        return updated;
      },
      "Не удалось сохранить настройки проектов и Git.",
      true,
    );
  }

  saveRuntime(
    node: NodeInfo | null,
    next: Schemas["NodeRuntimeSettings"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeRuntimeSettings(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setRuntime(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.runtime = normalized;
        else delete updated.runtime;
        return updated;
      },
      "Не удалось сохранить настройки ресурсов узла.",
    );
  }

  saveUpdates(
    node: NodeInfo | null,
    next: Schemas["NodeUpdateSettings"] | null | undefined,
  ): Promise<{ readonly ok: boolean; readonly error?: string }> {
    const normalized = normalizeUpdateSettings(next);
    return this.saveNodeField(
      node,
      (prefs) => prefs.setUpdates(normalized),
      (cur) => {
        const updated: Schemas["NodeSettings"] = { ...cur };
        if (normalized) updated.updates = normalized;
        else delete updated.updates;
        return updated;
      },
      "Не удалось сохранить политику обновлений узла.",
    );
  }

  private readSourceSettingsSnapshot(
    sourceNode: NodeInfo,
  ):
    | { readonly ok: true; readonly settings: Schemas["NodeSettings"] }
    | { readonly ok: false; readonly error: string } {
    if (nodeIsLocal(sourceNode, this.host.getLocalNodeId())) {
      const prefs = this.host.getPreferences();
      if (prefs.serverSyncConflict) {
        return {
          ok: false,
          error: "Настройки исходного узла устарели. Обновите их перед переносом.",
        };
      }
      if (!prefs.serverSyncLoaded || prefs.serverSyncNodeId !== sourceNode.nodeId) {
        return {
          ok: false,
          error: "Настройки исходного узла ещё не загружены.",
        };
      }
      return {
        ok: true,
        settings: {
          harnessDefaultModes: { ...prefs.harnessDefaultModes },
          permissionRules: clonePermissionRules(prefs.permissionRules),
          ...(prefs.autoRename ? { autoRename: { ...prefs.autoRename } } : {}),
          ...(prefs.newSessionDefaults
            ? { newSessionDefaults: { ...prefs.newSessionDefaults } }
            : {}),
          ...(prefs.triggerModel ? { triggerModel: { ...prefs.triggerModel } } : {}),
          ...(prefs.mcp ? { mcp: { ...prefs.mcp } } : {}),
          ...(prefs.workspace ? { workspace: { ...prefs.workspace } } : {}),
          ...(prefs.runtime ? { runtime: { ...prefs.runtime } } : {}),
          ...(prefs.updates ? { updates: { ...prefs.updates } } : {}),
        },
      };
    }
    const entry = this.cache[sourceNode.nodeId];
    if (!entry?.state) {
      return {
        ok: false,
        error: entry?.error ?? "Не удалось загрузить настройки исходного узла.",
      };
    }
    return { ok: true, settings: entry.state.settings ?? {} };
  }

  /**
   * Copies ONLY the selected node-setting slices from `sourceNode` to each
   * selected target node via fresh GET -> slice merge -> CAS PUT (with 1
   * automatic retry on 409). Never copies node identity.
   */
  async propagateSlices(
    sourceNode: NodeInfo,
    targetNodeIds: readonly string[],
    slices: readonly NodeSettingsSliceId[],
  ): Promise<readonly PropagationNodeOutcome[]> {
    const onLoad = this.host.getOnLoadNodeSettings();
    const onSave = this.host.getOnSaveNodeSettings();
    if (!onLoad || !onSave) {
      return targetNodeIds.map((nodeId) => ({
        nodeId,
        ok: false,
        error: "API синхронизации настроек недоступен.",
      }));
    }
    if (slices.length === 0 || targetNodeIds.length === 0) return [];

    if (
      !nodeIsLocal(sourceNode, this.host.getLocalNodeId()) &&
      !this.cache[sourceNode.nodeId]?.state
    ) {
      await this.load(sourceNode.nodeId, true);
    }

    const sourceSnapshot = this.readSourceSettingsSnapshot(sourceNode);
    if (!sourceSnapshot.ok) {
      return targetNodeIds.map((nodeId) => ({
        nodeId,
        ok: false,
        error: sourceSnapshot.error,
      }));
    }
    const sourceSettings = sourceSnapshot.settings;

    const epoch = this.closeEpoch;
    const localNodeId = this.host.getLocalNodeId();
    const nodesById: Record<string, NodeInfo> = Object.create(null);
    for (const n of this.host.getNodes()) {
      nodesById[n.nodeId] = n;
    }
    let touchedLocal = false;

    const outcomes = await Promise.all(
      targetNodeIds.map(async (targetId): Promise<PropagationNodeOutcome> => {
        const targetNode = nodesById[targetId];
        if (!targetNode) {
          return { nodeId: targetId, ok: false, error: "Узел не найден." };
        }
        if (targetNode.state !== "online") {
          return { nodeId: targetId, ok: false, error: "Узел не в сети." };
        }
        if (targetNode.supportsNodeSettings !== true) {
          return {
            nodeId: targetId,
            ok: false,
            error: "Узел не поддерживает серверные настройки.",
          };
        }

        const isTargetLocal = nodeIsLocal(targetNode, localNodeId);

        for (let attempt = 0; attempt < 2; attempt += 1) {
          try {
            const fresh = await onLoad(targetId);
            const merged = mergeNodeSettingsSlices(
              fresh.settings ?? {},
              sourceSettings,
              slices,
            );
            const saved = await onSave(targetId, {
              expectedVersion: fresh.version,
              settings: merged,
            });
            if (isTargetLocal) {
              touchedLocal = true;
            } else if (this.host.isOpen() && epoch === this.closeEpoch) {
              this.cache = {
                ...this.cache,
                [targetId]: { state: saved, loading: false, error: null },
              };
            }
            return { nodeId: targetId, ok: true };
          } catch (err) {
            if (err instanceof ApiError && err.status === 409 && attempt === 0) {
              continue;
            }
            const msg =
              err instanceof ApiError && err.status === 409
                ? "Конфликт версий (409) — повторите попытку."
                : err instanceof Error && err.message
                  ? err.message
                  : "Не удалось применить настройки.";
            return { nodeId: targetId, ok: false, error: msg };
          }
        }
        return { nodeId: targetId, ok: false, error: "Не удалось применить настройки." };
      }),
    );

    if (touchedLocal) {
      await this.host.getPreferences().reloadNodeSettings();
    }
    if (outcomes.some((o) => o.ok)) {
      await this.refreshNodesQuietly();
    }
    return outcomes;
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
