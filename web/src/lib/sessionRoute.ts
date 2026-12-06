export interface SessionRoute {
  nodeId: string;
  sessionId: string;
}

export type SessionHistoryMode = "replace" | "push";

const SESSION_HASH_RE = /^#\/nodes\/([^/]+)\/sessions\/([^/?#]+)$/;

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
  return `${window.location.pathname}${window.location.search}`;
}

export function syncSessionHash(
  nodeId: string | null,
  sessionId: string | null,
  isNotFound: boolean,
  mode: SessionHistoryMode = "replace",
): void {
  if (nodeId && sessionId && !isNotFound) {
    const nextHash = formatSessionHash(nodeId, sessionId);
    if (window.location.hash !== nextHash) {
      if (mode === "push") {
        window.history.pushState(null, "", nextHash);
      } else {
        window.history.replaceState(null, "", nextHash);
      }
    }
  } else if (parseSessionHash(window.location.hash)) {
    const emptyUrl = getEmptyRouteUrl();
    if (mode === "push") {
      window.history.pushState(null, "", emptyUrl);
    } else {
      window.history.replaceState(null, "", emptyUrl);
    }
  }
}
