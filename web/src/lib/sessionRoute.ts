export interface SessionRoute {
  nodeId: string;
  sessionId: string;
}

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
