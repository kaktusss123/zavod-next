export interface RemovedSessionMatcher {
  matchesStreamKey(key: string): boolean;
  hasSessionId(sessionId: string): boolean;
}

/**
 * Returns IDs present in `previous` that are absent from `next`.
 */
export function findRemovedSessionIds(
  previous: readonly { readonly id: string }[],
  next: readonly { readonly id: string }[],
): string[] {
  if (previous.length === 0) return [];
  const nextIds = new Set(next.map((item) => item.id));
  return previous
    .filter((item) => !nextIds.has(item.id))
    .map((item) => item.id);
}

/**
 * Builds a matcher for a batch of removed session IDs on one node.
 * Stream keys use `${nodePrefix}${sessionId}${keySeparator}${streamId}`.
 */
export function createRemovedSessionMatcher(
  sessionIds: readonly string[],
  nodePrefix: string,
  keySeparator: string,
): RemovedSessionMatcher {
  const removedIds = new Set(sessionIds);
  return {
    matchesStreamKey(key: string): boolean {
      if (!key.startsWith(nodePrefix)) return false;
      const secondSep = key.indexOf(keySeparator, nodePrefix.length);
      if (secondSep < 0) return false;
      return removedIds.has(key.slice(nodePrefix.length, secondSep));
    },
    hasSessionId(sessionId: string): boolean {
      return removedIds.has(sessionId);
    },
  };
}
