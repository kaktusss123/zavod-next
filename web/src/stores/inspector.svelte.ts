import type { FileContent } from "../gen/client.js";
import type { ZavodApi } from "../lib/api.js";
import { isUsableFocusTarget } from "../lib/focus.js";
import {
  ChangesDiffStore,
  diffFileKey,
  makeSessionKey,
  omitSessionEntries,
  type ChangesDiffView,
  type ChangesScope,
  type ChangesSessionState,
  type DiffStaleReason,
  type PatchScrollPosition,
} from "./changesDiff.svelte.js";
import type { SessionStore } from "./session.svelte.js";

export {
  diffFileKey,
  type ChangesDiffView,
  type ChangesScope,
  type ChangesSessionState,
  type DiffStaleReason,
  type PatchScrollPosition,
};

export interface WorkspaceSessionState {
  readonly attachPath: string;
  readonly mutating: boolean;
  readonly mutationError: string | null;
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
  readonly filePath: string | null;
}

const DEFAULT_WORKSPACE_STATE: WorkspaceSessionState = Object.freeze({
  attachPath: "",
  mutating: false,
  mutationError: null,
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

/**
 * Single owner of transient inspector UI state across responsive panel mode
 * switches (pinned <-> overlay <-> phone), Details close/reopen, and tab switches.
 *
 * Workspace drafts, pending project mutations, and late errors are addressed by
 * (nodeId, sessionId) in tab memory. Project list mutations are reflected only
 * through ordered WebSocket session events/snapshots/history so unordered HTTP
 * responses never overwrite newer state. Heavy payloads (active diff and opened
 * file content) are kept only for the active session view and dropped on close
 * or session/scope changes.
 */
export class InspectorStore {
  private workspaceBySession = $state<Record<string, WorkspaceSessionState>>({});
  viewer = $state.raw<FileViewerState>(CLOSED_VIEWER_STATE);
  readonly changes: ChangesDiffStore;

  private viewerRequestSeq = 0;
  private viewerTriggerEl: HTMLElement | null = null;
  private viewerTriggerFileKey: string | null = null;
  private viewerTriggerFilePath: string | null = null;
  private workspaceMutationToken: Record<string, symbol> = {};
  private workspaceScrollTopBySession: Record<string, number> = {};

  private readonly session: SessionStore;
  private readonly api: ZavodApi;

  constructor(session: SessionStore, api: ZavodApi) {
    this.session = session;
    this.api = api;
    this.changes = new ChangesDiffStore(session);
  }

  getWorkspaceState(
    nodeId: string | null,
    sessionId: string | null,
  ): WorkspaceSessionState {
    if (!nodeId || !sessionId) return DEFAULT_WORKSPACE_STATE;
    return this.workspaceBySession[makeSessionKey(nodeId, sessionId)] ?? DEFAULT_WORKSPACE_STATE;
  }

  getWorkspaceScrollTop(nodeId: string | null, sessionId: string | null): number {
    if (!nodeId || !sessionId) return 0;
    return this.workspaceScrollTopBySession[makeSessionKey(nodeId, sessionId)] ?? 0;
  }

  setWorkspaceScrollTop(nodeId: string, sessionId: string, scrollTop: number): void {
    const key = makeSessionKey(nodeId, sessionId);
    const clamped = Number.isFinite(scrollTop) ? Math.max(0, scrollTop) : 0;
    if (clamped === 0) {
      delete this.workspaceScrollTopBySession[key];
      return;
    }
    this.workspaceScrollTopBySession[key] = clamped;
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
      () => this.api.detachProject(
        nodeId, sessionId, name,
        this.session.projects.find((project) => project.name === name)?.bindingId,
      ),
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
    const token = Symbol();
    this.workspaceMutationToken[key] = token;

    this.workspaceBySession[key] = {
      ...current,
      mutating: true,
      mutationError: null,
    };

    try {
      await run();
      if (this.workspaceMutationToken[key] !== token) return false;
      delete this.workspaceMutationToken[key];
      const latest = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
      this.workspaceBySession[key] = {
        ...latest,
        attachPath: clearAttachPathOnSuccess ? "" : latest.attachPath,
        mutating: false,
        mutationError: null,
      };
      return true;
    } catch (err) {
      if (this.workspaceMutationToken[key] !== token) return false;
      delete this.workspaceMutationToken[key];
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

  async openFile(
    nodeId: string,
    sessionId: string,
    fileKey: string,
    requestedPath: string,
    triggerEl?: HTMLElement | null,
    filePath?: string,
  ): Promise<void> {
    const request = ++this.viewerRequestSeq;
    const generation = this.session.openGeneration;

    this.viewerTriggerEl = isUsableFocusTarget(triggerEl ?? null)
      ? (triggerEl ?? null)
      : null;
    this.viewerTriggerFileKey = fileKey;
    this.viewerTriggerFilePath = filePath ?? requestedPath;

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
      this.viewerTriggerFilePath = null;
    }
    if (this.viewer === CLOSED_VIEWER_STATE) return;
    this.viewer = CLOSED_VIEWER_STATE;
  }

  consumeViewerFocusTarget(): ViewerFocusTarget {
    const target: ViewerFocusTarget = {
      triggerEl: this.viewerTriggerEl,
      fileKey: this.viewerTriggerFileKey,
      filePath: this.viewerTriggerFilePath,
    };
    this.viewerTriggerEl = null;
    this.viewerTriggerFileKey = null;
    this.viewerTriggerFilePath = null;
    return target;
  }

  syncActiveSession(
    nodeId: string | null,
    sessionId: string | null,
    openGeneration: number,
    hasSession: boolean,
  ): void {
    this.changes.syncActiveSession(nodeId, sessionId, openGeneration, hasSession);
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

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    for (const sessionId of sessionIds) {
      const key = makeSessionKey(nodeId, sessionId);
      delete this.workspaceMutationToken[key];
      delete this.workspaceScrollTopBySession[key];
    }
    const nextWorkspace = omitSessionEntries(this.workspaceBySession, nodeId, sessionIds);
    if (nextWorkspace) {
      this.workspaceBySession = nextWorkspace;
    }
    if (
      this.viewer.open &&
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId !== null &&
      sessionIds.includes(this.viewer.sessionId)
    ) {
      this.closeFile({ clearFocusTarget: true });
    }
    this.changes.clearSessions(nodeId, sessionIds);
  }

  destroy(): void {
    this.workspaceMutationToken = {};
    this.workspaceScrollTopBySession = {};
    this.changes.destroy();
  }
}
