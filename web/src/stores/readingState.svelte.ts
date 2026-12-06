export interface ReadingStreamAddress {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly streamId: string;
}

export interface TextFingerprint {
  readonly length: number;
  readonly hash: string;
}

export interface ReadingAnchor {
  readonly turnId: string;
  readonly segmentId: string | null;
  readonly blockIndex: number | null;
  readonly blockTag: string | null;
  readonly blockFingerprint: TextFingerprint | null;
  readonly offsetPx: number;
  readonly withinBlockRatio: number;
}

export interface SelectionPoint {
  readonly turnId: string;
  readonly segmentId: string;
  readonly blockIndex: number;
  readonly textOffset: number;
}

export interface TextSelectionSnapshot {
  readonly start: SelectionPoint;
  readonly end: SelectionPoint;
  readonly fingerprint: TextFingerprint;
  readonly direction: "forward" | "backward";
}

export type FeedFocusTarget =
  | {
      readonly kind: "control";
      readonly turnId: string;
      readonly focusId: string;
    }
  | {
      readonly kind: "link";
      readonly turnId: string;
      readonly segmentId: string;
      readonly blockIndex: number;
      readonly linkIndex: number;
      readonly href: string | null;
    }
  | {
      readonly kind: "feed";
    };

export interface ReadingSnapshot {
  readonly followBottom: boolean;
  readonly anchor: ReadingAnchor | null;
  readonly selection: TextSelectionSnapshot | null;
  readonly focus: FeedFocusTarget | null;
  readonly nodeEpoch: string | null;
  readonly capturedAt: number;
}

export type ToolDisclosureSection = "more" | "technical" | "subagent";

export interface StreamDisclosures {
  readonly expandedGroups: Readonly<Record<string, true>>;
  readonly expandedToolMore: Readonly<Record<string, true>>;
  readonly expandedToolTechnical: Readonly<Record<string, true>>;
  readonly expandedToolSubagent: Readonly<Record<string, true>>;
}

const EMPTY_DISCLOSURES: StreamDisclosures = Object.freeze({
  expandedGroups: Object.freeze({}),
  expandedToolMore: Object.freeze({}),
  expandedToolTechnical: Object.freeze({}),
  expandedToolSubagent: Object.freeze({}),
});

export function makeReadingStreamKey(address: ReadingStreamAddress): string {
  return `${address.nodeId}\u0000${address.sessionId}\u0000${address.streamId}`;
}

function makeSessionPrefix(nodeId: string, sessionId: string): string {
  return `${nodeId}\u0000${sessionId}\u0000`;
}

function toggleKey(
  record: Readonly<Record<string, true>>,
  id: string,
): Readonly<Record<string, true>> {
  if (record[id]) {
    const next: Record<string, true> = { ...record };
    delete next[id];
    return next;
  }
  return { ...record, [id]: true };
}

function isDisclosuresEmpty(d: StreamDisclosures): boolean {
  return (
    Object.keys(d.expandedGroups).length === 0 &&
    Object.keys(d.expandedToolMore).length === 0 &&
    Object.keys(d.expandedToolTechnical).length === 0 &&
    Object.keys(d.expandedToolSubagent).length === 0
  );
}

/**
 * In-memory per-tab store of reading position, text selection, feed focus,
 * follow-bottom mode, and X-Ray disclosure state keyed by (nodeId, sessionId, streamId).
 * Retains compact snapshots for the lifetime of the tab until a session is
 * confirmed removed or explicitly cleared. Never persists to disk, Web Storage, or URL.
 */
export class ReadingStateStore {
  private readonly snapshots: Record<string, ReadingSnapshot> =
    Object.create(null) as Record<string, ReadingSnapshot>;
  private disclosuresByKey = $state<Record<string, StreamDisclosures>>({});
  private captureHandlers: Array<() => void> = [];

  getSnapshot(address: ReadingStreamAddress): ReadingSnapshot | undefined {
    return this.snapshots[makeReadingStreamKey(address)];
  }

  saveSnapshot(address: ReadingStreamAddress, snapshot: ReadingSnapshot): void {
    this.snapshots[makeReadingStreamKey(address)] = snapshot;
  }

  clearStream(address: ReadingStreamAddress): void {
    const key = makeReadingStreamKey(address);
    delete this.snapshots[key];
    if (key in this.disclosuresByKey) {
      const next = { ...this.disclosuresByKey };
      delete next[key];
      this.disclosuresByKey = next;
    }
  }

  clearSession(nodeId: string, sessionId: string): void {
    const prefix = makeSessionPrefix(nodeId, sessionId);
    for (const key of Object.keys(this.snapshots)) {
      if (key.startsWith(prefix)) {
        delete this.snapshots[key];
      }
    }
    let changed = false;
    const next = { ...this.disclosuresByKey };
    for (const key of Object.keys(next)) {
      if (key.startsWith(prefix)) {
        delete next[key];
        changed = true;
      }
    }
    if (changed) {
      this.disclosuresByKey = next;
    }
  }

  getDisclosures(address: ReadingStreamAddress): StreamDisclosures {
    return this.disclosuresByKey[makeReadingStreamKey(address)] ?? EMPTY_DISCLOSURES;
  }

  isGroupExpanded(address: ReadingStreamAddress, groupId: string): boolean {
    return Boolean(this.getDisclosures(address).expandedGroups[groupId]);
  }

  toggleGroup(address: ReadingStreamAddress, groupId: string): void {
    const key = makeReadingStreamKey(address);
    const current = this.disclosuresByKey[key] ?? EMPTY_DISCLOSURES;
    this.setDisclosures(key, {
      ...current,
      expandedGroups: toggleKey(current.expandedGroups, groupId),
    });
  }

  isToolExpanded(
    address: ReadingStreamAddress,
    toolId: string,
    section: ToolDisclosureSection,
  ): boolean {
    const current = this.getDisclosures(address);
    switch (section) {
      case "more":
        return Boolean(current.expandedToolMore[toolId]);
      case "technical":
        return Boolean(current.expandedToolTechnical[toolId]);
      case "subagent":
        return Boolean(current.expandedToolSubagent[toolId]);
    }
  }

  toggleTool(
    address: ReadingStreamAddress,
    toolId: string,
    section: ToolDisclosureSection,
  ): void {
    const key = makeReadingStreamKey(address);
    const current = this.disclosuresByKey[key] ?? EMPTY_DISCLOSURES;
    switch (section) {
      case "more":
        this.setDisclosures(key, {
          ...current,
          expandedToolMore: toggleKey(current.expandedToolMore, toolId),
        });
        return;
      case "technical":
        this.setDisclosures(key, {
          ...current,
          expandedToolTechnical: toggleKey(current.expandedToolTechnical, toolId),
        });
        return;
      case "subagent":
        this.setDisclosures(key, {
          ...current,
          expandedToolSubagent: toggleKey(current.expandedToolSubagent, toolId),
        });
        return;
    }
  }

  registerCapture(handler: () => void): () => void {
    if (!this.captureHandlers.includes(handler)) {
      this.captureHandlers.push(handler);
    }
    return () => {
      this.captureHandlers = this.captureHandlers.filter((h) => h !== handler);
    };
  }

  captureActive(): void {
    for (const handler of [...this.captureHandlers]) {
      handler();
    }
  }

  private setDisclosures(key: string, nextValue: StreamDisclosures): void {
    if (isDisclosuresEmpty(nextValue)) {
      if (key in this.disclosuresByKey) {
        const next = { ...this.disclosuresByKey };
        delete next[key];
        this.disclosuresByKey = next;
      }
      return;
    }
    this.disclosuresByKey = {
      ...this.disclosuresByKey,
      [key]: nextValue,
    };
  }
}
