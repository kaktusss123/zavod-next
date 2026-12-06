import type { FileContent, WorkspaceDiff } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import { isUsableFocusTarget } from "../lib/focus.js";
import type { SessionStore } from "./session.svelte.js";

export interface WorkspaceSessionState {
  readonly attachPath: string;
  readonly mutating: boolean;
  readonly mutationError: string | null;
}

export interface ChangesSessionState {
  readonly projectFilter: string;
  readonly expandedPaths: Readonly<Record<string, boolean>>;
}

export interface FileViewerState {
  readonly open: boolean;
  readonly nodeId: string | null;
  readonly sessionId: string | null;
  readonly openGeneration: number;
  readonly fileKey: string | null;
  readonly requestedPath: string;
  readonly loading: boolean;
  readonly error: string | null;
  readonly file: FileContent | null;
}

export interface ViewerFocusTarget {
  readonly triggerEl: HTMLElement | null;
  readonly fileKey: string | null;
}

interface ActiveDiffEntry {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly openGeneration: number;
  readonly scopeKey: string;
  readonly revision: number;
  readonly data: WorkspaceDiff;
}

const DEFAULT_WORKSPACE_STATE: WorkspaceSessionState = Object.freeze({
  attachPath: "",
  mutating: false,
  mutationError: null,
});

const DEFAULT_CHANGES_STATE: ChangesSessionState = Object.freeze({
  projectFilter: "",
  expandedPaths: Object.freeze({}),
});

const CLOSED_VIEWER_STATE: FileViewerState = Object.freeze({
  open: false,
  nodeId: null,
  sessionId: null,
  openGeneration: -1,
  fileKey: null,
  requestedPath: "",
  loading: false,
  error: null,
  file: null,
});

function makeSessionKey(nodeId: string, sessionId: string): string {
  return `${nodeId}\u0000${sessionId}`;
}

/**
 * Single owner of transient inspector UI state across responsive panel mode
 * switches (pinned <-> overlay <-> phone), Details close/reopen, and tab switches.
 *
 * Workspace drafts, pending project mutations, and late errors are addressed by
 * (nodeId, sessionId) in tab memory. Project list mutations are reflected only
 * through ordered WebSocket session events/snapshots/history so unordered HTTP
 * responses never overwrite newer state. Heavy payloads (active diff and opened
 * file content) are kept only for the active session view and dropped on close
 * or session/revision changes.
 */
export class InspectorStore {
  private workspaceBySession = $state<Record<string, WorkspaceSessionState>>({});
  private changesBySession = $state<Record<string, ChangesSessionState>>({});
  private activeDiff = $state.raw<ActiveDiffEntry | null>(null);
  viewer = $state.raw<FileViewerState>(CLOSED_VIEWER_STATE);

  private viewerRequestSeq = 0;
  private viewerTriggerEl: HTMLElement | null = null;
  private viewerTriggerFileKey: string | null = null;

  private readonly session: SessionStore;
  private readonly api: ZavodApi;

  constructor(session: SessionStore, api: ZavodApi) {
    this.session = session;
    this.api = api;
  }

  getWorkspaceState(
    nodeId: string | null,
    sessionId: string | null,
  ): WorkspaceSessionState {
    if (!nodeId || !sessionId) return DEFAULT_WORKSPACE_STATE;
    return this.workspaceBySession[makeSessionKey(nodeId, sessionId)] ?? DEFAULT_WORKSPACE_STATE;
  }

  setAttachPath(nodeId: string, sessionId: string, value: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
    if (current.mutating || current.attachPath === value) return;
    this.workspaceBySession[key] = { ...current, attachPath: value };
  }

  attachProject(nodeId: string, sessionId: string): Promise<boolean> {
    const key = makeSessionKey(nodeId, sessionId);
    const raw = (this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE).attachPath.trim();
    if (!raw) return Promise.resolve(false);
    return this.runWorkspaceMutation(
      nodeId,
      sessionId,
      () => this.api.attachProject(nodeId, sessionId, raw),
      true,
      "Failed to attach project",
    );
  }

  detachProject(nodeId: string, sessionId: string, name: string): Promise<boolean> {
    return this.runWorkspaceMutation(
      nodeId,
      sessionId,
      () => this.api.detachProject(nodeId, sessionId, name),
      false,
      "Failed to detach project",
    );
  }

  private async runWorkspaceMutation(
    nodeId: string,
    sessionId: string,
    run: () => Promise<unknown>,
    clearAttachPathOnSuccess: boolean,
    fallbackError: string,
  ): Promise<boolean> {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
    if (current.mutating) return false;

    this.workspaceBySession[key] = {
      ...current,
      mutating: true,
      mutationError: null,
    };

    try {
      await run();
      const latest = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
      this.workspaceBySession[key] = {
        ...latest,
        attachPath: clearAttachPathOnSuccess ? "" : latest.attachPath,
        mutating: false,
        mutationError: null,
      };
      return true;
    } catch (err) {
      const message = err instanceof Error ? err.message : fallbackError;
      const latest = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
      this.workspaceBySession[key] = {
        ...latest,
        mutating: false,
        mutationError: message,
      };
      return false;
    }
  }

  getChangesState(
    nodeId: string | null,
    sessionId: string | null,
  ): ChangesSessionState {
    if (!nodeId || !sessionId) return DEFAULT_CHANGES_STATE;
    return this.changesBySession[makeSessionKey(nodeId, sessionId)] ?? DEFAULT_CHANGES_STATE;
  }

  setProjectFilter(nodeId: string, sessionId: string, projectFilter: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.changesBySession[key] ?? DEFAULT_CHANGES_STATE;
    if (current.projectFilter === projectFilter) return;
    this.changesBySession[key] = { ...current, projectFilter };
  }

  toggleExpandedPath(nodeId: string, sessionId: string, fileKey: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.changesBySession[key] ?? DEFAULT_CHANGES_STATE;
    this.changesBySession[key] = {
      ...current,
      expandedPaths: {
        ...current.expandedPaths,
        [fileKey]: !current.expandedPaths[fileKey],
      },
    };
  }

  private isCurrentDiffTarget(
    nodeId: string | null,
    sessionId: string | null,
    openGeneration: number,
    revision: number,
  ): boolean {
    return (
      Boolean(nodeId) &&
      Boolean(sessionId) &&
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId &&
      this.session.openGeneration === openGeneration &&
      this.session.workspaceRevision === revision
    );
  }

  getActiveDiff(
    nodeId: string | null,
    sessionId: string | null,
    openGeneration: number,
    scopeKey: string,
    revision: number,
  ): WorkspaceDiff | null {
    const cached = this.activeDiff;
    if (
      !cached ||
      !this.isCurrentDiffTarget(nodeId, sessionId, openGeneration, revision) ||
      cached.nodeId !== nodeId ||
      cached.sessionId !== sessionId ||
      cached.openGeneration !== openGeneration ||
      cached.scopeKey !== scopeKey ||
      cached.revision !== revision
    ) {
      return null;
    }
    return cached.data;
  }

  setActiveDiff(
    nodeId: string,
    sessionId: string,
    openGeneration: number,
    scopeKey: string,
    revision: number,
    data: WorkspaceDiff | null,
  ): void {
    if (!this.isCurrentDiffTarget(nodeId, sessionId, openGeneration, revision)) {
      return;
    }
    this.activeDiff = data
      ? { nodeId, sessionId, openGeneration, scopeKey, revision, data }
      : null;
  }

  async openFile(
    nodeId: string,
    sessionId: string,
    fileKey: string,
    requestedPath: string,
    triggerEl?: HTMLElement | null,
  ): Promise<void> {
    const request = ++this.viewerRequestSeq;
    const generation = this.session.openGeneration;

    this.viewerTriggerEl = isUsableFocusTarget(triggerEl ?? null)
      ? (triggerEl ?? null)
      : null;
    this.viewerTriggerFileKey = fileKey;

    this.viewer = {
      open: true,
      nodeId,
      sessionId,
      openGeneration: generation,
      fileKey,
      requestedPath,
      loading: true,
      error: null,
      file: null,
    };

    const isCurrent = (): boolean =>
      request === this.viewerRequestSeq &&
      this.viewer.open &&
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId === sessionId &&
      this.viewer.openGeneration === generation &&
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId &&
      this.session.openGeneration === generation;

    try {
      const result = await this.api.readSessionFile(nodeId, sessionId, requestedPath);
      if (!isCurrent()) return;
      this.viewer = {
        ...this.viewer,
        file: result,
        loading: false,
      };
    } catch (err) {
      if (!isCurrent()) return;
      this.viewer = {
        ...this.viewer,
        error: err instanceof Error ? err.message : "Failed to read file",
        loading: false,
      };
    }
  }

  closeFile(options?: { clearFocusTarget?: boolean }): void {
    this.viewerRequestSeq += 1;
    if (options?.clearFocusTarget) {
      this.viewerTriggerEl = null;
      this.viewerTriggerFileKey = null;
    }
    if (this.viewer === CLOSED_VIEWER_STATE) return;
    this.viewer = CLOSED_VIEWER_STATE;
  }

  consumeViewerFocusTarget(): ViewerFocusTarget {
    const target: ViewerFocusTarget = {
      triggerEl: this.viewerTriggerEl,
      fileKey: this.viewerTriggerFileKey,
    };
    this.viewerTriggerEl = null;
    this.viewerTriggerFileKey = null;
    return target;
  }

  syncActiveSession(
    nodeId: string | null,
    sessionId: string | null,
    openGeneration: number,
    hasSession: boolean,
  ): void {
    if (
      this.activeDiff &&
      (!hasSession ||
        this.activeDiff.nodeId !== nodeId ||
        this.activeDiff.sessionId !== sessionId ||
        this.activeDiff.openGeneration !== openGeneration)
    ) {
      this.activeDiff = null;
    }
    if (!this.viewer.open) return;
    const matches =
      hasSession &&
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId === sessionId &&
      this.viewer.openGeneration === openGeneration;
    if (!matches) {
      this.closeFile({ clearFocusTarget: true });
    }
  }
}
