import { SvelteMap } from "svelte/reactivity";
import type { NodeInfo, Schemas } from "../gen/client.js";
import type { ProjectClonesStore } from "../stores/projectClones.svelte.js";
import type { ZavodApi } from "./api.js";
import { classifyFirstSendError } from "./firstSendTransitions.js";
import { deduplicatePaths } from "./firstSendState.js";

export type ProjectKind = Schemas["ProjectKind"];
export type ProjectCatalogItem = Schemas["ProjectCatalogEntry"];
export type DirectoryRoot = Schemas["DirectoryRoot"];
export type DirectoryListing = Schemas["DirectoryListingResponse"];
export type DirectoryEntry = Schemas["DirectoryEntry"];

export interface KnownProjectsEntry {
  readonly paths: readonly string[];
  readonly recent: readonly ProjectCatalogItem[];
  readonly discovered: readonly ProjectCatalogItem[];
  readonly roots: readonly DirectoryRoot[];
  readonly homeDir: string | null;
  readonly supportsFsBrowse: boolean;
  readonly loaded: boolean;
  readonly loading: boolean;
  readonly error: string | null;
}

const EMPTY_ENTRY: KnownProjectsEntry = Object.freeze({
  paths: Object.freeze([]),
  recent: Object.freeze([]),
  discovered: Object.freeze([]),
  roots: Object.freeze([]),
  homeDir: null,
  supportsFsBrowse: false,
  loaded: false,
  loading: false,
  error: null,
});

function deriveName(path: string): string {
  if (path === "/") return "/";
  const idx = path.lastIndexOf("/");
  return idx >= 0 ? path.slice(idx + 1) || path : path;
}

function collectEntryPaths(
  recent: readonly ProjectCatalogItem[],
  discovered: readonly ProjectCatalogItem[],
): readonly string[] {
  return deduplicatePaths([
    ...recent.map((item) => item.path),
    ...discovered.map((item) => item.path),
  ]);
}

/**
 * Per-node project catalog cache using the pending map entry's object identity
 * as the in-flight request token. Uses `getProjectCatalog` when the target node
 * advertises `supportsProjectDiscovery`, falling back to `listKnownProjects` on
 * older nodes. Preserves last successful data across transient errors and node switches.
 */
export class KnownProjectsCatalog {
  private readonly entries = new SvelteMap<string, KnownProjectsEntry>();
  private readonly api: ZavodApi;
  private readonly getNode: (nodeId: string) => NodeInfo | undefined;
  private readonly isNodeAwaitingCatalog?: (nodeId: string) => boolean;
  readonly clones?: ProjectClonesStore;

  constructor(
    api: ZavodApi,
    getNode: (nodeId: string) => NodeInfo | undefined,
    isNodeAwaitingCatalog?: (nodeId: string) => boolean,
    clones?: ProjectClonesStore,
  ) {
    this.api = api;
    this.getNode = getNode;
    this.isNodeAwaitingCatalog = isNodeAwaitingCatalog;
    this.clones = clones;
  }

  get(nodeId: string | null): KnownProjectsEntry {
    return nodeId ? (this.entries.get(nodeId) ?? EMPTY_ENTRY) : EMPTY_ENTRY;
  }

  supportsDiscovery(nodeId: string | null): boolean {
    if (!nodeId || !this.api.getProjectCatalog || !this.api.listNodeDirectories) {
      return false;
    }
    const node = this.getNode(nodeId);
    return Boolean(node?.supportsProjectDiscovery);
  }

  cancel(nodeId: string | null): void {
    if (!nodeId) return;
    const current = this.entries.get(nodeId);
    if (current?.loading) {
      this.entries.set(nodeId, { ...current, loading: false });
    }
  }

  destroy(): void {
    this.entries.clear();
  }

  ensureLoaded(nodeId: string | null): void {
    if (!nodeId) return;
    const node = this.getNode(nodeId);
    if (!node || node.state !== "online") return;
    if (this.isNodeAwaitingCatalog?.(nodeId)) return;
    const current = this.entries.get(nodeId);
    const needsDiscoveryUpgrade = Boolean(
      current &&
        !current.supportsFsBrowse &&
        node.supportsProjectDiscovery &&
        this.api.getProjectCatalog &&
        this.api.listNodeDirectories,
    );
    if (!needsDiscoveryUpgrade && (current?.loading || current?.loaded || current?.error)) {
      return;
    }
    void this.load(nodeId);
  }

  /**
   * Re-checks cached entries once the authoritative node catalog resolves,
   * upgrading any premature legacy fallback entries to full project discovery.
   */
  reconcileNodeCapabilities(nodeIds: readonly string[]): void {
    for (const nodeId of nodeIds) {
      const node = this.getNode(nodeId);
      if (!node || node.state !== "online") continue;
      if (this.isNodeAwaitingCatalog?.(nodeId)) continue;
      const current = this.entries.get(nodeId);
      if (!current) continue;
      const shouldUpgrade = Boolean(
        !current.supportsFsBrowse &&
          node.supportsProjectDiscovery &&
          this.api.getProjectCatalog &&
          this.api.listNodeDirectories,
      );
      if (shouldUpgrade) {
        void this.load(nodeId);
      }
    }
  }

  /**
   * Optimistically promotes newly used or attached project paths to the front of
   * `recent` for immediate chip updates, then refreshes the node catalog in background.
   */
  promoteRecent(
    nodeId: string | null,
    paths: readonly string[],
    kindByPath?: Readonly<Record<string, ProjectKind>>,
  ): void {
    if (!nodeId || paths.length === 0) return;
    const unique = deduplicatePaths(paths);
    if (unique.length === 0) return;

    const current = this.entries.get(nodeId) ?? EMPTY_ENTRY;
    const existingByPath: Record<string, ProjectCatalogItem> = Object.create(null);
    for (const item of current.recent) existingByPath[item.path] = item;
    for (const item of current.discovered) {
      if (!(item.path in existingByPath)) existingByPath[item.path] = item;
    }

    const promoted: ProjectCatalogItem[] = unique.map((path) => {
      const prev = existingByPath[path];
      return {
        path,
        name: prev?.name ?? deriveName(path),
        kind: kindByPath?.[path] ?? prev?.kind ?? "dir",
        exists: true,
        ...(prev?.lastUsedAt ? { lastUsedAt: prev.lastUsedAt } : {}),
      };
    });

    const nextRecent = [
      ...promoted,
      ...current.recent.filter((item) => !unique.includes(item.path)),
    ];
    const nextDiscovered = current.discovered.filter(
      (item) => !unique.includes(item.path),
    );

    this.entries.set(nodeId, {
      ...current,
      recent: nextRecent,
      discovered: nextDiscovered,
      paths: collectEntryPaths(nextRecent, nextDiscovered),
      loading: false,
    });

    const node = this.getNode(nodeId);
    if (node?.state === "online") {
      void this.load(nodeId);
    }
  }

  async load(nodeId: string): Promise<readonly string[] | null> {
    const node = this.getNode(nodeId);
    if (!node || node.state !== "online") {
      return null;
    }
    const useDiscovery = Boolean(
      node.supportsProjectDiscovery && this.api.getProjectCatalog,
    );
    const prev = this.entries.get(nodeId);
    const pending: KnownProjectsEntry = {
      paths: prev?.paths ?? EMPTY_ENTRY.paths,
      recent: prev?.recent ?? EMPTY_ENTRY.recent,
      discovered: prev?.discovered ?? EMPTY_ENTRY.discovered,
      roots: prev?.roots ?? EMPTY_ENTRY.roots,
      homeDir: prev?.homeDir ?? null,
      supportsFsBrowse: useDiscovery && Boolean(this.api.listNodeDirectories),
      loaded: prev?.loaded ?? false,
      loading: true,
      error: null,
    };
    this.entries.set(nodeId, pending);

    try {
      if (useDiscovery && this.api.getProjectCatalog) {
        const res = await this.api.getProjectCatalog(nodeId);
        if (this.entries.get(nodeId) !== pending) return null;
        const recent = res.recent ?? [];
        const discovered = res.discovered ?? [];
        const roots = res.roots ?? [];
        const paths = collectEntryPaths(recent, discovered);
        this.entries.set(nodeId, {
          paths,
          recent,
          discovered,
          roots,
          homeDir: res.homeDir ?? null,
          supportsFsBrowse: Boolean(this.api.listNodeDirectories),
          loaded: true,
          loading: false,
          error: null,
        });
        return paths;
      }

      const res = await this.api.listKnownProjects(nodeId);
      if (this.entries.get(nodeId) !== pending) return null;
      const paths = deduplicatePaths(res.paths);
      const recent: ProjectCatalogItem[] = paths.map((path) => ({
        path,
        name: deriveName(path),
        kind: "dir",
        exists: true,
      }));
      this.entries.set(nodeId, {
        paths,
        recent,
        discovered: [],
        roots: [],
        homeDir: null,
        supportsFsBrowse: false,
        loaded: true,
        loading: false,
        error: null,
      });
      return paths;
    } catch (err) {
      if (this.entries.get(nodeId) !== pending) return null;
      const classified = classifyFirstSendError(err, "known_projects");
      this.entries.set(nodeId, {
        ...pending,
        loading: false,
        error: classified.issue.message,
      });
      return null;
    }
  }

  async listDirectories(
    nodeId: string,
    path?: string,
    includeHidden = false,
  ): Promise<DirectoryListing> {
    if (!this.api.listNodeDirectories) {
      throw new Error("Обзор папок не поддерживается на этом узле.");
    }
    return this.api.listNodeDirectories(nodeId, {
      ...(path ? { path } : {}),
      ...(includeHidden ? { includeHidden: true } : {}),
    });
  }

  async cloneProject(
    nodeId: string,
    request: Schemas["CloneProjectRequest"],
    options?: { readonly signal?: AbortSignal },
  ): Promise<ProjectCatalogItem> {
    if (!this.api.cloneProject) {
      throw new Error("Клонирование репозиториев не поддерживается на этом узле.");
    }
    const res = await this.api.cloneProject(nodeId, request, options);
    const project = res.project;
    if (!options?.signal?.aborted) {
      this.promoteRecent(nodeId, [project.path], { [project.path]: project.kind });
    }
    return project;
  }
}
