export interface SessionRoute {
  nodeId: string;
  sessionId: string;
}

export type SessionHistoryMode = "replace" | "push";

/**
 * Opaque history.state payload stored in browser history.
 * Detailed navigation snapshots live strictly in tab memory — never in URL or history.state.
 */
export interface NavHistoryState {
  readonly zavodNavKey: string;
}

const SESSION_HASH_RE = /^#\/nodes\/([^/]+)\/sessions\/([^/?#]+)$/;

export function createNavHistoryState(navKey: string): NavHistoryState {
  return { zavodNavKey: navKey };
}

export function readNavHistoryKey(state: unknown): string | null {
  if (!state || typeof state !== "object") return null;
  const key = (state as { zavodNavKey?: unknown }).zavodNavKey;
  return typeof key === "string" && key.length > 0 ? key : null;
}

export function formatSessionHash(nodeId: string, sessionId: string): string {
  return `#/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(sessionId)}`;
}

export function parseSessionHash(hash: string): SessionRoute | null {
  const match = SESSION_HASH_RE.exec(hash.trim());
  if (!match) return null;
  try {
    const nodeId = decodeURIComponent(match[1]);
    const sessionId = decodeURIComponent(match[2]);
    if (!nodeId || !sessionId) return null;
    return { nodeId, sessionId };
  } catch {
    return null;
  }
}

export function getEmptyRouteUrl(): string {
  return `/${window.location.search}`;
}

export function syncSessionHash(
  nodeId: string | null,
  sessionId: string | null,
  isNotFound: boolean,
  mode: SessionHistoryMode = "replace",
  navState: NavHistoryState | null = null,
  forcePush = false,
): void {
  const needsPathReset = window.location.pathname !== "/";
  if (nodeId && sessionId && !isNotFound) {
    const nextHash = formatSessionHash(nodeId, sessionId);
    const nextUrl = `/${window.location.search}${nextHash}`;
    const routeChanged = window.location.hash !== nextHash || needsPathReset;

    if (mode === "push") {
      if (routeChanged || forcePush) {
        window.history.pushState(navState, "", nextUrl);
      }
    } else if (routeChanged) {
      window.history.replaceState(navState, "", nextUrl);
    }
    return;
  }

  const hasSessionHash = parseSessionHash(window.location.hash) !== null;
  if (mode === "push") {
    if (hasSessionHash || needsPathReset || forcePush) {
      const targetUrl =
        hasSessionHash || needsPathReset ? getEmptyRouteUrl() : window.location.href;
      window.history.pushState(navState, "", targetUrl);
    }
  } else if (hasSessionHash || needsPathReset) {
    window.history.replaceState(navState, "", getEmptyRouteUrl());
  }
}
