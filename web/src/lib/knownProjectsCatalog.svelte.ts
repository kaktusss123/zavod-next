import { SvelteMap } from "svelte/reactivity";
import type { NodeInfo } from "../gen/client.js";
import { supportsFirstSendRecovery, type ZavodApi } from "./api.js";
import { classifyFirstSendError } from "./firstSendRecovery.js";
import { deduplicatePaths } from "./firstSendState.js";

export interface KnownProjectsEntry {
  readonly paths: readonly string[];
  readonly loading: boolean;
  readonly error: string | null;
}

const EMPTY_ENTRY: KnownProjectsEntry = Object.freeze({
  paths: Object.freeze([]),
  loading: false,
  error: null,
});

/**
 * Per-node known-projects cache using the pending map entry's object identity
 * as the in-flight request token. Preserves last successful paths across
 * transient errors and target switches.
 */
export class KnownProjectsCatalog {
  private readonly entries = new SvelteMap<string, KnownProjectsEntry>();
  private readonly api: ZavodApi;
  private readonly getNode: (nodeId: string) => NodeInfo | undefined;

  constructor(api: ZavodApi, getNode: (nodeId: string) => NodeInfo | undefined) {
    this.api = api;
    this.getNode = getNode;
  }

  get(nodeId: string | null): KnownProjectsEntry {
    return nodeId ? (this.entries.get(nodeId) ?? EMPTY_ENTRY) : EMPTY_ENTRY;
  }

  cancel(nodeId: string | null): void {
    if (!nodeId) return;
    const current = this.entries.get(nodeId);
    if (current?.loading) {
      this.entries.set(nodeId, { paths: current.paths, loading: false, error: current.error });
    }
  }

  destroy(): void {
    this.entries.clear();
  }

  async load(nodeId: string): Promise<readonly string[] | null> {
    const node = this.getNode(nodeId);
    if (!node || node.state !== "online" || !supportsFirstSendRecovery(node)) {
      return null;
    }
    const prev = this.entries.get(nodeId);
    const pending: KnownProjectsEntry = {
      paths: prev?.paths ?? EMPTY_ENTRY.paths,
      loading: true,
      error: null,
    };
    this.entries.set(nodeId, pending);
    try {
      const res = await this.api.listKnownProjects(nodeId);
      if (this.entries.get(nodeId) !== pending) return null;
      const paths = deduplicatePaths(res.paths);
      this.entries.set(nodeId, { paths, loading: false, error: null });
      return paths;
    } catch (err) {
      if (this.entries.get(nodeId) !== pending) return null;
      const classified = classifyFirstSendError(err, "known_projects");
      this.entries.set(nodeId, {
        paths: pending.paths,
        loading: false,
        error: classified.issue.message,
      });
      return null;
    }
  }
}
