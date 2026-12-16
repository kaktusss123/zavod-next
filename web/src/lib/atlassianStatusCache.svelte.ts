import type { AtlassianApi } from "./api.js";

type AtlassianStatusApi = Pick<AtlassianApi, "status">;

interface ApiCacheEntry {
  readonly jiraByNode: Map<string, boolean>;
  readonly nodeRev: Map<string, number>;
  readonly inflight: Map<string, Promise<boolean | null>>;
}

const caches = new WeakMap<object, ApiCacheEntry>();
let revision = $state(0);

function getEntry(api: AtlassianStatusApi): ApiCacheEntry {
  let entry = caches.get(api);
  if (!entry) {
    entry = {
      jiraByNode: new Map(),
      nodeRev: new Map(),
      inflight: new Map(),
    };
    caches.set(api, entry);
  }
  return entry;
}

/**
 * Returns the cached Jira connection state for `(api, nodeId)`, or `null` if unknown.
 * Reactive in Svelte `$derived` / `$effect` contexts.
 */
export function getJiraConnected(
  api: AtlassianStatusApi | undefined,
  nodeId: string | null | undefined,
): boolean | null {
  void revision;
  if (!api || !nodeId) return null;
  const entry = caches.get(api);
  if (!entry || !entry.jiraByNode.has(nodeId)) return null;
  return entry.jiraByNode.get(nodeId) ?? null;
}

/**
 * Updates the cached Jira connection state for `(api, nodeId)`.
 */
export function setJiraConnected(
  api: AtlassianStatusApi | undefined,
  nodeId: string | null | undefined,
  connected: boolean,
): void {
  if (!api || !nodeId) return;
  const entry = getEntry(api);
  entry.nodeRev.set(nodeId, (entry.nodeRev.get(nodeId) ?? 0) + 1);
  if (entry.jiraByNode.get(nodeId) === connected) return;
  entry.jiraByNode.set(nodeId, connected);
  revision += 1;
}

/**
 * Probes `api.status(nodeId)` once per `(api, nodeId)` to populate the Jira cache.
 * Deduplicates concurrent probes, ignores stale responses superseded by a fresher
 * `setJiraConnected` call, and leaves state unknown on transient errors.
 */
export function probeJiraConnection(
  api: AtlassianStatusApi | undefined,
  nodeId: string | null | undefined,
): Promise<boolean | null> {
  if (!api || !nodeId) return Promise.resolve(null);
  const entry = getEntry(api);
  if (entry.jiraByNode.has(nodeId)) {
    return Promise.resolve(entry.jiraByNode.get(nodeId) ?? null);
  }
  const existing = entry.inflight.get(nodeId);
  if (existing) return existing;

  const startRev = entry.nodeRev.get(nodeId) ?? 0;
  const req = api
    .status(nodeId)
    .then((status) => {
      if ((entry.nodeRev.get(nodeId) ?? 0) !== startRev) {
        return entry.jiraByNode.get(nodeId) ?? null;
      }
      const connected = Boolean(
        status.connections.find((c) => c.product === "jira"),
      );
      setJiraConnected(api, nodeId, connected);
      return connected;
    })
    .catch(() => null)
    .finally(() => {
      if (entry.inflight.get(nodeId) === req) {
        entry.inflight.delete(nodeId);
      }
    });
  entry.inflight.set(nodeId, req);
  return req;
}
