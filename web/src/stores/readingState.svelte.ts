import { createRemovedSessionMatcher } from "../lib/removedSessions.js";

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
      readonly hrefFingerprint: TextFingerprint | null;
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
  readonly expandedGroups: Readonly<Record<string, boolean>>;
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

const READING_STREAM_KEY_SEPARATOR = "\u0000";

export function makeReadingStreamKey(address: ReadingStreamAddress): string {
  return `${address.nodeId}${READING_STREAM_KEY_SEPARATOR}${address.sessionId}${READING_STREAM_KEY_SEPARATOR}${address.streamId}`;
}

function isMeaningfulReadingSnapshot(snapshot: ReadingSnapshot): boolean {
  return (
    !snapshot.followBottom ||
    snapshot.anchor !== null ||
    snapshot.selection !== null ||
    snapshot.focus !== null
  );
}

function makeNodePrefix(nodeId: string): string {
  return `${nodeId}${READING_STREAM_KEY_SEPARATOR}`;
}

interface CaptureRegistration {
  readonly handler: () => void;
  readonly nodeId?: string;
  readonly sessionId?: string;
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
 * Retains only meaningful non-default snapshots and disclosures for the lifetime
 * of the tab until a session is confirmed removed by its owner or explicitly cleared.
 * Never persists to disk, Web Storage, or URL.
 */
export class ReadingStateStore {
  private readonly snapshots: Record<string, ReadingSnapshot> =
    Object.create(null) as Record<string, ReadingSnapshot>;
  private disclosuresByKey = $state<Record<string, StreamDisclosures>>({});
  private captureHandlers: CaptureRegistration[] = [];

  get snapshotCount(): number {
    return Object.keys(this.snapshots).length;
  }

  get disclosureStreamCount(): number {
    return Object.keys(this.disclosuresByKey).length;
  }

  getSnapshot(address: ReadingStreamAddress): ReadingSnapshot | undefined {
    return this.snapshots[makeReadingStreamKey(address)];
  }

  saveSnapshot(address: ReadingStreamAddress, snapshot: ReadingSnapshot): void {
    const key = makeReadingStreamKey(address);
    if (!isMeaningfulReadingSnapshot(snapshot)) {
      delete this.snapshots[key];
      return;
    }
    this.snapshots[key] = snapshot;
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
    this.clearSessions(nodeId, [sessionId]);
  }

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    const removed = createRemovedSessionMatcher(
      sessionIds,
      makeNodePrefix(nodeId),
      READING_STREAM_KEY_SEPARATOR,
    );

    for (const key of Object.keys(this.snapshots)) {
      if (removed.matchesStreamKey(key)) {
        delete this.snapshots[key];
      }
    }

    let nextDisclosures: Record<string, StreamDisclosures> | null = null;
    for (const key of Object.keys(this.disclosuresByKey)) {
      if (removed.matchesStreamKey(key)) {
        if (!nextDisclosures) {
          nextDisclosures = { ...this.disclosuresByKey };
        }
        delete nextDisclosures[key];
      }
    }
    if (nextDisclosures) {
      this.disclosuresByKey = nextDisclosures;
    }

    if (this.captureHandlers.length > 0) {
      this.captureHandlers = this.captureHandlers.filter(
        (entry) =>
          entry.nodeId !== nodeId ||
          entry.sessionId === undefined ||
          !removed.hasSessionId(entry.sessionId),
      );
    }
  }

  getDisclosures(address: ReadingStreamAddress): StreamDisclosures {
    return this.disclosuresByKey[makeReadingStreamKey(address)] ?? EMPTY_DISCLOSURES;
  }

  getGroupOverride(
    address: ReadingStreamAddress,
    groupId: string,
  ): boolean | undefined {
    return this.getDisclosures(address).expandedGroups[groupId];
  }

  isGroupExpanded(
    address: ReadingStreamAddress,
    groupId: string,
    defaultExpanded = false,
  ): boolean {
    const override = this.getGroupOverride(address, groupId);
    return override !== undefined ? override : defaultExpanded;
  }

  setGroupExpanded(
    address: ReadingStreamAddress,
    groupId: string,
    expanded: boolean,
  ): void {
    const key = makeReadingStreamKey(address);
    const current = this.disclosuresByKey[key] ?? EMPTY_DISCLOSURES;
    if (current.expandedGroups[groupId] === expanded) return;
    this.setDisclosures(key, {
      ...current,
      expandedGroups: { ...current.expandedGroups, [groupId]: expanded },
    });
  }

  toggleGroup(
    address: ReadingStreamAddress,
    groupId: string,
    defaultExpanded = false,
  ): void {
    const next = !this.isGroupExpanded(address, groupId, defaultExpanded);
    this.setGroupExpanded(address, groupId, next);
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

  registerCapture(
    handler: () => void,
    address?: Pick<ReadingStreamAddress, "nodeId" | "sessionId">,
  ): () => void {
    if (!this.captureHandlers.some((existing) => existing.handler === handler)) {
      this.captureHandlers.push({
        handler,
        nodeId: address?.nodeId,
        sessionId: address?.sessionId,
      });
    }
    return () => {
      this.captureHandlers = this.captureHandlers.filter(
        (existing) => existing.handler !== handler,
      );
    };
  }

  captureActive(): void {
    for (const entry of [...this.captureHandlers]) {
      entry.handler();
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
