import type { FileContent, ProjectRef, Schemas } from "../gen/client.js";
type ProjectKind = Schemas["ProjectKind"];
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  resolveTargetLine,
  type DiffMode,
  type FileLineTarget,
  type LineResolution,
} from "../lib/diffFiles.js";
import { isUsableFocusTarget } from "../lib/focus.js";
import {
  resolveMarkdownFileTarget,
  type FileLinkCandidate,
} from "../lib/markdown.js";
import {
  buildChangesScope,
  ChangesDiffStore,
  diffFileKey,
  makeSessionKey,
  omitSessionEntries,
  type BuildChangesScopeParams,
  type ChangesDiffView,
  type ChangesScope,
  type ChangesSessionState,
  type ChangesViewMode,
  type DiffStaleReason,
  type PatchScrollPosition,
} from "./changesDiff.svelte.js";
import type { SessionStore } from "./session.svelte.js";

export {
  buildChangesScope,
  diffFileKey,
  type BuildChangesScopeParams,
  type ChangesDiffView,
  type ChangesScope,
  type ChangesSessionState,
  type ChangesViewMode,
  type DiffStaleReason,
  type PatchScrollPosition,
};

export interface LinkedWorktreeEntry {
  readonly name: string;
  readonly parentName: string;
  readonly parentBindingId: string | null;
  readonly parentCanonicalPath: string;
  readonly path: string;
  readonly branch: string;
}

export interface WorkspaceSessionState {
  readonly attachPath: string;
  readonly mutating: boolean;
  readonly mutationError: string | null;
  readonly projectBranches?: Readonly<Record<string, string>>;
  readonly primaryTaskRef?: string | null;
  readonly linkedWorktrees?: readonly LinkedWorktreeEntry[];
}

export interface FileRootIdentity {
  readonly nodeId: string;
  readonly nodeEpoch: string | null;
  readonly sessionId: string;
  readonly rootKind: "project" | "session" | "host";
  readonly projectName: string | null;
  readonly bindingId: string | null;
  readonly canonicalPath: string | null;
  readonly addedAt: string | null;
}

export interface OpenFileOptions {
  readonly root?: FileRootIdentity;
  readonly ref?: string;
  readonly targetLine?: FileLineTarget | null;
  readonly inFileQuery?: string;
  readonly inFileMatchIndex?: number;
  readonly scrollTop?: number;
  readonly preferCode?: boolean;
}

export interface FileViewerState {
  readonly open: boolean;
  readonly nodeId: string | null;
  readonly sessionId: string | null;
  readonly openGeneration: number;
  readonly root: FileRootIdentity | null;
  readonly fileKey: string | null;
  readonly requestedPath: string;
  readonly requestedRef: string | null;
  readonly filePath: string;
  readonly loading: boolean;
  readonly error: string | null;
  readonly stale: boolean;
  readonly file: FileContent | null;
  readonly targetLine: FileLineTarget | null;
  readonly lineResolution: LineResolution | null;
  readonly ambiguousCandidates: readonly FileLinkCandidate[] | null;
  readonly ambiguousFallback: boolean;
  readonly inFileQuery: string;
  readonly inFileMatchIndex: number;
  readonly preferCode: boolean;
}

export interface ViewerFocusTarget {
  readonly triggerEl: HTMLElement | null;
  readonly fileKey: string | null;
  readonly filePath: string | null;
}

export interface SyncInspectorOptions {
  readonly nodeEpoch?: string | null;
  readonly nodeOnline?: boolean;
  readonly projects?: readonly ProjectRef[];
  readonly onRootRevoked?: (root: FileRootIdentity) => void;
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
  root: null,
  fileKey: null,
  requestedPath: "",
  requestedRef: null,
  filePath: "",
  loading: false,
  error: null,
  stale: false,
  file: null,
  targetLine: null,
  lineResolution: null,
  ambiguousCandidates: null,
  ambiguousFallback: false,
  inFileQuery: "",
  inFileMatchIndex: 0,
  preferCode: false,
});

function trimTrailingSlash(path: string): string {
  return path.length > 1 ? path.replace(/\/+$/, "") : path;
}

export interface WorkspaceChangesOpenPlan {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly projectFilter: string;
  readonly diffMode: DiffMode;
  readonly selectedCommit: string;
  readonly shouldUpdateMode: boolean;
}

export function resolveWorkspaceChangesPlan(
  session: SessionStore,
  inspector: InspectorStore,
  projectName?: string,
  preferredMode?: DiffMode,
): WorkspaceChangesOpenPlan | null {
  const nodeId = session.activeNodeId;
  const sessionId = session.activeSessionId;
  if (!nodeId || !sessionId) return null;
  const linkedWorktrees = inspector.getLinkedWorktrees(nodeId, sessionId);
  const projectFilter =
    projectName && (session.projects.length > 1 || linkedWorktrees.length > 0)
      ? projectName
      : "";
  const currentMode = inspector.changes.getDiffMode(nodeId, sessionId);
  const currentFilter = inspector.changes.getEffectiveProjectFilter(nodeId, sessionId);
  const userChoseMode = inspector.changes.hasUserChosenDiffMode(nodeId, sessionId);
  const commitResetsOnFilterSwitch =
    currentMode === "commit" && currentFilter !== projectFilter;
  const shouldUpdateMode = Boolean(preferredMode && !userChoseMode);
  const diffMode: DiffMode = shouldUpdateMode
    ? preferredMode!
    : commitResetsOnFilterSwitch
      ? "working"
      : currentMode;
  const selectedCommit =
    diffMode === "commit" ? inspector.changes.getSelectedCommit(nodeId, sessionId) : "";
  return {
    nodeId,
    sessionId,
    projectFilter,
    diffMode,
    selectedCommit,
    shouldUpdateMode,
  };
}

export function prefetchWorkspaceChanges(
  session: SessionStore,
  inspector: InspectorStore,
  projectName?: string,
  preferredMode?: DiffMode,
): void {
  const plan = resolveWorkspaceChangesPlan(session, inspector, projectName, preferredMode);
  if (!plan) return;
  const linkedWorktrees = inspector.getLinkedWorktrees(plan.nodeId, plan.sessionId);
  const nodeEpoch = session.getCursor(plan.nodeId, plan.sessionId)?.nodeEpoch ?? null;
  const scope = buildChangesScope({
    nodeId: plan.nodeId,
    sessionId: plan.sessionId,
    openGeneration: session.openGeneration,
    nodeEpoch,
    projectFilter: plan.projectFilter,
    diffMode: plan.diffMode,
    selectedCommit: plan.selectedCommit,
    revision: session.workspaceRevision,
    projects: session.projects,
    linkedWorktrees,
  });
  inspector.changes.prefetch(scope);
}

export function applyWorkspaceChangesOpen(
  session: SessionStore,
  inspector: InspectorStore,
  projectName?: string,
  preferredMode?: DiffMode,
): void {
  const plan = resolveWorkspaceChangesPlan(session, inspector, projectName, preferredMode);
  if (!plan) return;
  inspector.changes.setProjectFilter(plan.nodeId, plan.sessionId, plan.projectFilter);
  if (plan.shouldUpdateMode) {
    inspector.changes.setDiffMode(plan.nodeId, plan.sessionId, plan.diffMode, {
      userInitiated: false,
    });
  }
  const linkedWorktrees = inspector.getLinkedWorktrees(plan.nodeId, plan.sessionId);
  const nodeEpoch = session.getCursor(plan.nodeId, plan.sessionId)?.nodeEpoch ?? null;
  const scope = buildChangesScope({
    nodeId: plan.nodeId,
    sessionId: plan.sessionId,
    openGeneration: session.openGeneration,
    nodeEpoch,
    projectFilter: plan.projectFilter,
    diffMode: plan.diffMode,
    selectedCommit: plan.selectedCommit,
    revision: session.workspaceRevision,
    projects: session.projects,
    linkedWorktrees,
  });
  inspector.changes.prefetch(scope);
}

export function buildProjectRootIdentity(
  nodeId: string,
  nodeEpoch: string | null,
  sessionId: string,
  project: ProjectRef,
): FileRootIdentity {
  return {
    nodeId,
    nodeEpoch,
    sessionId,
    rootKind: "project",
    projectName: project.name,
    bindingId: project.bindingId ?? null,
    canonicalPath: trimTrailingSlash(project.canonicalPath),
    addedAt: project.addedAt ?? null,
  };
}

export function buildSessionRootIdentity(
  nodeId: string,
  nodeEpoch: string | null,
  sessionId: string,
  workspaceDir: string | null | undefined,
): FileRootIdentity {
  return {
    nodeId,
    nodeEpoch,
    sessionId,
    rootKind: "session",
    projectName: null,
    bindingId: null,
    canonicalPath: workspaceDir ? trimTrailingSlash(workspaceDir) : null,
    addedAt: null,
  };
}

export function buildHostRootIdentity(
  nodeId: string,
  nodeEpoch: string | null,
  sessionId: string,
): FileRootIdentity {
  return {
    nodeId,
    nodeEpoch,
    sessionId,
    rootKind: "host",
    projectName: null,
    bindingId: null,
    canonicalPath: null,
    addedAt: null,
  };
}

/**
 * Checks whether a captured FileRootIdentity is still authorized by the active
 * session's node, epoch, and attached project bindings. Rejects detached
 * projects and same-name rebindings to a different canonical path, bindingId,
 * or addedAt timestamp.
 */
export function isFileRootStillAuthorized(
  root: FileRootIdentity,
  session: SessionStore,
  activeNodeEpoch?: string | null,
): boolean {
  if (
    session.activeNodeId !== root.nodeId ||
    session.activeSessionId !== root.sessionId ||
    session.session === null
  ) {
    return false;
  }

  const liveEpoch =
    activeNodeEpoch ??
    session.getCursor(root.nodeId, root.sessionId)?.nodeEpoch ??
    null;
  if (root.nodeEpoch !== null && liveEpoch !== null && root.nodeEpoch !== liveEpoch) {
    return false;
  }

  if (root.rootKind === "project") {
    return session.projects.some((project) => {
      if (project.name !== root.projectName) return false;
      if (
        root.canonicalPath !== null &&
        trimTrailingSlash(project.canonicalPath) !== trimTrailingSlash(root.canonicalPath)
      ) {
        return false;
      }
      if (root.bindingId !== null) {
        return (project.bindingId ?? null) === root.bindingId;
      }
      if (root.addedAt !== null) {
        return project.addedAt === root.addedAt;
      }
      return true;
    });
  }

  if (root.rootKind === "host") {
    return true;
  }

  if (root.canonicalPath !== null && session.session.workspaceDir) {
    return (
      trimTrailingSlash(session.session.workspaceDir) ===
      trimTrailingSlash(root.canonicalPath)
    );
  }
  return true;
}

/**
 * Single owner of transient inspector UI state across responsive panel mode
 * switches (pinned <-> overlay <-> phone), Details close/reopen, and tab switches.
 *
 * Workspace drafts, pending project mutations, and late errors are addressed by
 * (nodeId, sessionId) in tab memory. Heavy payloads (active diff and opened
 * file content) are bound to full root identity (nodeId, nodeEpoch, sessionId,
 * rootKind, binding/canonicalPath) and invalidated immediately on project detach,
 * rebinding, node epoch change, or session switch.
 */
export class InspectorStore {
  private workspaceBySession = $state<Record<string, WorkspaceSessionState>>({});
  viewer = $state.raw<FileViewerState>(CLOSED_VIEWER_STATE);
  readonly changes: ChangesDiffStore;

  private viewerRequestSeq = 0;
  private viewerTriggerEl: HTMLElement | null = null;
  private viewerTriggerFileKey: string | null = null;
  private viewerTriggerFilePath: string | null = null;
  private syncedActiveSession: {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly openGeneration: number;
    readonly nodeEpoch: string | null;
    readonly cursorEpoch: string | null;
    readonly onRootRevoked?: (root: FileRootIdentity) => void;
  } | null = null;
  private workspaceMutationToken: Record<string, symbol> = {};
  private workspaceScrollTopBySession: Record<string, number> = {};
  private viewerScrollTop = 0;
  private pendingPathsBySession = $state<Record<string, readonly string[]>>({});
  private workspaceMutationQueues: Record<
    string,
    Array<{
      readonly trackKey: string;
      readonly run: () => Promise<unknown>;
      readonly clearAttachPathOnSuccess: boolean;
      readonly fallbackError: string;
      readonly resolve: (ok: boolean) => void;
    }>
  > = Object.create(null);

  private readonly session: SessionStore;
  private readonly api: ZavodApi;
  private resolveAbortController: AbortController | null = null;
  private readonly onProjectAttached?: (
    nodeId: string,
    canonicalPath: string,
    kind: ProjectKind,
  ) => void;

  constructor(
    session: SessionStore,
    api: ZavodApi,
    options?: {
      readonly onProjectAttached?: (
        nodeId: string,
        canonicalPath: string,
        kind: ProjectKind,
      ) => void;
    },
  ) {
    this.session = session;
    this.api = api;
    this.onProjectAttached = options?.onProjectAttached;
    this.changes = new ChangesDiffStore(session, (nodeId, sessionId, projects) =>
      this.getLinkedWorktrees(nodeId, sessionId, projects),
    );
  }

  getPendingProjectPaths(
    nodeId: string | null,
    sessionId: string | null,
  ): readonly string[] {
    if (!nodeId || !sessionId) return [];
    return this.pendingPathsBySession[makeSessionKey(nodeId, sessionId)] ?? [];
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

  setWorkspaceProjectBranches(
    nodeId: string,
    sessionId: string,
    branches: Readonly<Record<string, string>>,
    primaryTaskRef?: string | null,
    linkedWorktrees?: readonly LinkedWorktreeEntry[],
  ): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
    this.workspaceBySession[key] = {
      ...current,
      projectBranches: branches,
      ...(primaryTaskRef !== undefined ? { primaryTaskRef } : {}),
      ...(linkedWorktrees !== undefined ? { linkedWorktrees } : {}),
    };
  }

  getLinkedWorktrees(
    nodeId: string | null,
    sessionId: string | null,
    attachedProjects?: readonly ProjectRef[],
  ): readonly LinkedWorktreeEntry[] {
    if (!nodeId || !sessionId) return [];
    const list = this.getWorkspaceState(nodeId, sessionId).linkedWorktrees;
    if (!list || list.length === 0) return [];
    const projects =
      attachedProjects ??
      (this.session.activeNodeId === nodeId && this.session.activeSessionId === sessionId
        ? this.session.projects
        : null);
    if (!projects) return list;
    return list.filter((wt) =>
      projects.some(
        (p) =>
          p.kind === "repo" &&
          p.name === wt.parentName &&
          (!wt.parentBindingId || !p.bindingId || p.bindingId === wt.parentBindingId) &&
          p.canonicalPath === wt.parentCanonicalPath,
      ),
    );
  }

  attachProject(nodeId: string, sessionId: string): Promise<boolean> {
    const key = makeSessionKey(nodeId, sessionId);
    const raw = (this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE).attachPath.trim();
    if (!raw) return Promise.resolve(false);
    return this.enqueueWorkspaceMutation(
      nodeId,
      sessionId,
      raw,
      async () => {
        const res = await this.api.attachProject(nodeId, sessionId, raw);
        if (res && "project" in res && res.project?.canonicalPath) {
          this.onProjectAttached?.(nodeId, res.project.canonicalPath, res.project.kind);
        } else {
          this.onProjectAttached?.(nodeId, raw, "dir");
        }
      },
      true,
      "Failed to attach project",
    );
  }

  attachProjectPath(
    nodeId: string,
    sessionId: string,
    rawPath: string,
  ): Promise<boolean> {
    if (rawPath.trim().length === 0) return Promise.resolve(false);
    return this.enqueueWorkspaceMutation(
      nodeId,
      sessionId,
      rawPath,
      async () => {
        const res = await this.api.attachProject(nodeId, sessionId, rawPath);
        if (res && "project" in res && res.project?.canonicalPath) {
          this.onProjectAttached?.(nodeId, res.project.canonicalPath, res.project.kind);
        } else {
          this.onProjectAttached?.(nodeId, rawPath, "dir");
        }
      },
      false,
      "Failed to attach project",
    );
  }

  detachProject(
    nodeId: string,
    sessionId: string,
    name: string,
    bindingId?: string,
    canonicalPath?: string,
  ): Promise<boolean> {
    return this.enqueueWorkspaceMutation(
      nodeId,
      sessionId,
      canonicalPath ?? `detach:${bindingId ?? name}`,
      () => this.api.detachProject(nodeId, sessionId, name, bindingId),
      false,
      "Failed to detach project",
    );
  }

  private enqueueWorkspaceMutation(
    nodeId: string,
    sessionId: string,
    trackKey: string,
    run: () => Promise<unknown>,
    clearAttachPathOnSuccess: boolean,
    fallbackError: string,
  ): Promise<boolean> {
    const key = makeSessionKey(nodeId, sessionId);
    const existingPending = this.pendingPathsBySession[key] ?? [];
    if (existingPending.includes(trackKey)) {
      return Promise.resolve(false);
    }

    return new Promise<boolean>((resolve) => {
      const nextPending = [...existingPending, trackKey];
      this.pendingPathsBySession = {
        ...this.pendingPathsBySession,
        [key]: nextPending,
      };

      const queue = this.workspaceMutationQueues[key] ?? [];
      const wasIdle = queue.length === 0;
      queue.push({
        trackKey,
        run,
        clearAttachPathOnSuccess,
        fallbackError,
        resolve,
      });
      this.workspaceMutationQueues[key] = queue;

      if (wasIdle) {
        void this.drainWorkspaceMutationQueue(nodeId, sessionId, key);
      }
    });
  }

  private async drainWorkspaceMutationQueue(
    _nodeId: string,
    _sessionId: string,
    key: string,
  ): Promise<void> {
    const token = Symbol();
    this.workspaceMutationToken[key] = token;
    let firstInBatch = true;

    while (true) {
      const queue = this.workspaceMutationQueues[key];
      if (!queue || queue.length === 0) break;
      const task = queue[0];

      const current = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
      this.workspaceBySession[key] = {
        ...current,
        mutating: true,
        mutationError: firstInBatch ? null : current.mutationError,
      };
      firstInBatch = false;

      let succeeded = false;
      let errMessage: string | null = null;
      try {
        await task.run();
        succeeded = true;
      } catch (err) {
        errMessage = err instanceof Error ? err.message : task.fallbackError;
      }

      if (this.workspaceMutationToken[key] !== token) {
        task.resolve(false);
        return;
      }

      queue.shift();
      const remaining = queue.map((item) => item.trackKey);
      if (remaining.length === 0) {
        delete this.workspaceMutationQueues[key];
        delete this.workspaceMutationToken[key];
        const nextPendingMap = { ...this.pendingPathsBySession };
        delete nextPendingMap[key];
        this.pendingPathsBySession = nextPendingMap;
      } else {
        this.pendingPathsBySession = {
          ...this.pendingPathsBySession,
          [key]: remaining,
        };
      }

      const latest = this.workspaceBySession[key] ?? DEFAULT_WORKSPACE_STATE;
      this.workspaceBySession[key] = {
        ...latest,
        attachPath:
          succeeded && task.clearAttachPathOnSuccess ? "" : latest.attachPath,
        mutating: remaining.length > 0,
        mutationError: succeeded ? latest.mutationError : errMessage,
      };
      task.resolve(succeeded);
    }
  }

  private getActiveNodeEpoch(
    nodeId: string,
    sessionId: string,
    openGeneration = this.session.openGeneration,
  ): string | null {
    const cursorEpoch = this.session.getCursor(nodeId, sessionId)?.nodeEpoch ?? null;
    const synced = this.syncedActiveSession;
    if (
      synced &&
      synced.nodeId === nodeId &&
      synced.sessionId === sessionId &&
      synced.openGeneration === openGeneration &&
      synced.nodeEpoch !== null &&
      cursorEpoch === synced.cursorEpoch
    ) {
      return synced.nodeEpoch;
    }
    return cursorEpoch;
  }

  private resolveRootIdentity(
    nodeId: string,
    sessionId: string,
    requestedPath: string,
    explicitRoot?: FileRootIdentity,
  ): FileRootIdentity {
    const liveEpoch = this.getActiveNodeEpoch(nodeId, sessionId);
    if (explicitRoot) {
      return {
        ...explicitRoot,
        nodeEpoch: explicitRoot.nodeEpoch ?? liveEpoch,
      };
    }

    // Match the narrowest attached project if requestedPath lies inside one.
    let bestProject: ProjectRef | null = null;
    for (const proj of this.session.projects) {
      const root = trimTrailingSlash(proj.canonicalPath);
      if (requestedPath === root || requestedPath.startsWith(`${root}/`)) {
        if (!bestProject || root.length > trimTrailingSlash(bestProject.canonicalPath).length) {
          bestProject = proj;
        }
      }
    }
    if (bestProject) {
      return buildProjectRootIdentity(nodeId, liveEpoch, sessionId, bestProject);
    }

    const sessionDir = this.session.session?.workspaceDir
      ? trimTrailingSlash(this.session.session.workspaceDir)
      : null;
    if (
      requestedPath.startsWith("/") &&
      (!sessionDir ||
        (requestedPath !== sessionDir && !requestedPath.startsWith(`${sessionDir}/`)))
    ) {
      return buildHostRootIdentity(nodeId, liveEpoch, sessionId);
    }

    return buildSessionRootIdentity(
      nodeId,
      liveEpoch,
      sessionId,
      this.session.session?.workspaceDir,
    );
  }

  private cancelResolveRequest(): void {
    if (this.resolveAbortController) {
      this.resolveAbortController.abort();
      this.resolveAbortController = null;
    }
  }

  openAmbiguousFilePicker(
    nodeId: string,
    sessionId: string,
    requestedPath: string,
    candidates: readonly FileLinkCandidate[],
    triggerEl?: HTMLElement | null,
    options?: { readonly fallback?: boolean },
  ): void {
    this.cancelResolveRequest();
    this.viewerRequestSeq += 1;
    const generation = this.session.openGeneration;

    this.viewerTriggerEl = isUsableFocusTarget(triggerEl ?? null)
      ? (triggerEl ?? null)
      : null;
    this.viewerTriggerFileKey = null;
    this.viewerTriggerFilePath = requestedPath;

    this.viewerScrollTop = 0;
    this.viewer = {
      open: true,
      nodeId,
      sessionId,
      openGeneration: generation,
      root: null,
      fileKey: null,
      requestedPath,
      requestedRef: null,
      filePath: requestedPath,
      loading: false,
      error: null,
      stale: false,
      file: null,
      targetLine: null,
      lineResolution: null,
      ambiguousCandidates: [...candidates],
      ambiguousFallback: Boolean(options?.fallback),
      inFileQuery: "",
      inFileMatchIndex: 0,
      preferCode: false,
    };
  }

  async resolveRelativeFile(
    nodeId: string,
    sessionId: string,
    requestedPath: string,
    line: number | null,
    onSelectCandidate: (candidate: FileLinkCandidate, triggerEl: HTMLElement | null) => void,
    triggerEl?: HTMLElement | null,
  ): Promise<void> {
    const computeFallback = () =>
      resolveMarkdownFileTarget(
        {
          kind: "file",
          rawHref: requestedPath,
          path: requestedPath,
          isAbsolute: false,
          line,
          column: null,
        },
        this.session.projects,
        this.session.session?.workspaceDir,
      );

    if (!this.api.resolveSessionFile) {
      const fallback = computeFallback();
      if (fallback.status === "resolved") {
        onSelectCandidate(fallback.candidate, triggerEl ?? null);
      } else if (fallback.status === "ambiguous") {
        this.openAmbiguousFilePicker(
          nodeId,
          sessionId,
          requestedPath,
          fallback.candidates,
          triggerEl,
          { fallback: true },
        );
      }
      return;
    }

    this.cancelResolveRequest();
    const request = ++this.viewerRequestSeq;
    const generation = this.session.openGeneration;
    const controller = new AbortController();
    this.resolveAbortController = controller;

    this.viewerTriggerEl = isUsableFocusTarget(triggerEl ?? null)
      ? (triggerEl ?? null)
      : null;
    this.viewerTriggerFileKey = null;
    this.viewerTriggerFilePath = requestedPath;
    this.viewerScrollTop = 0;

    this.viewer = {
      open: true,
      nodeId,
      sessionId,
      openGeneration: generation,
      root: null,
      fileKey: null,
      requestedPath,
      requestedRef: null,
      filePath: requestedPath,
      loading: true,
      error: null,
      stale: false,
      file: null,
      targetLine: line ? { line } : null,
      lineResolution: null,
      ambiguousCandidates: null,
      ambiguousFallback: false,
      inFileQuery: "",
      inFileMatchIndex: 0,
      preferCode: false,
    };

    const isSameSessionAndViewer = (): boolean =>
      request === this.viewerRequestSeq &&
      this.viewer.open &&
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId === sessionId &&
      this.viewer.openGeneration === generation &&
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId &&
      this.session.openGeneration === generation &&
      this.session.session !== null;

    try {
      const res = await this.api.resolveSessionFile(
        nodeId,
        sessionId,
        requestedPath,
        controller.signal,
      );
      if (this.resolveAbortController === controller) {
        this.resolveAbortController = null;
      }
      if (!isSameSessionAndViewer()) return;

      const candidates: FileLinkCandidate[] = [];
      for (const item of res.candidates) {
        if (item.rootKind === "project") {
          const itemCanonical = trimTrailingSlash(item.canonicalPath);
          const proj = this.session.projects.find(
            (p) =>
              p.name === item.projectName &&
              trimTrailingSlash(p.canonicalPath) === itemCanonical &&
              (!item.bindingId || (p.bindingId ?? null) === item.bindingId),
          );
          if (!proj) continue;
          candidates.push({
            rootKind: "project",
            projectName: proj.name,
            bindingId: proj.bindingId ?? item.bindingId ?? null,
            canonicalPath: trimTrailingSlash(item.canonicalPath),
            addedAt: proj.addedAt ?? null,
            fullPath: item.fullPath,
            relativePath: item.relativePath,
            line,
          });
        } else if (item.rootKind === "session") {
          if (!this.session.session?.workspaceDir) continue;
          candidates.push({
            rootKind: "session",
            projectName: null,
            bindingId: null,
            canonicalPath: trimTrailingSlash(item.canonicalPath),
            addedAt: null,
            fullPath: item.fullPath,
            relativePath: item.relativePath,
            line,
          });
        }
      }

      if (candidates.length === 1) {
        onSelectCandidate(candidates[0]!, this.viewerTriggerEl);
        return;
      }
      if (candidates.length > 1) {
        this.viewer = {
          ...this.viewer,
          loading: false,
          error: null,
          ambiguousCandidates: candidates,
          ambiguousFallback: false,
        };
        return;
      }
      this.viewer = {
        ...this.viewer,
        loading: false,
        ambiguousCandidates: null,
        ambiguousFallback: false,
        error: `Файл «${requestedPath}» не найден в подключённых проектах и каталоге сессии.`,
      };
    } catch (err) {
      if (this.resolveAbortController === controller) {
        this.resolveAbortController = null;
      }
      if (controller.signal.aborted || !isSameSessionAndViewer()) return;

      if (err instanceof ApiError && err.status === 501) {
        const fallback = computeFallback();
        if (fallback.status === "resolved") {
          onSelectCandidate(fallback.candidate, this.viewerTriggerEl);
          return;
        }
        if (fallback.status === "ambiguous") {
          this.viewer = {
            ...this.viewer,
            loading: false,
            error: null,
            ambiguousCandidates: [...fallback.candidates],
            ambiguousFallback: true,
          };
          return;
        }
        this.viewer = {
          ...this.viewer,
          loading: false,
          ambiguousCandidates: null,
          ambiguousFallback: false,
          error: fallback.reason,
        };
        return;
      }

      this.viewer = {
        ...this.viewer,
        loading: false,
        ambiguousCandidates: null,
        ambiguousFallback: false,
        error: err instanceof Error ? err.message : "Не удалось найти файл",
      };
    }
  }

  async openFile(
    nodeId: string,
    sessionId: string,
    fileKey: string,
    requestedPath: string,
    triggerEl?: HTMLElement | null,
    filePath?: string,
    options?: OpenFileOptions,
  ): Promise<void> {
    this.cancelResolveRequest();
    const request = ++this.viewerRequestSeq;
    const generation = this.session.openGeneration;
    const root = this.resolveRootIdentity(nodeId, sessionId, requestedPath, options?.root);
    const activeNodeEpoch = this.getActiveNodeEpoch(nodeId, sessionId, generation);

    // Refuse opening immediately if an explicit root is already detached/unauthorized.
    if (
      (root.rootKind === "project" || options?.root !== undefined) &&
      this.session.session !== null &&
      !isFileRootStillAuthorized(root, this.session, activeNodeEpoch)
    ) {
      this.closeFile({ clearFocusTarget: true });
      return;
    }

    this.viewerTriggerEl = isUsableFocusTarget(triggerEl ?? null)
      ? (triggerEl ?? null)
      : null;
    this.viewerTriggerFileKey = fileKey;
    this.viewerTriggerFilePath = filePath ?? requestedPath;

    const targetLine = options?.targetLine ?? null;
    const requestedRef = options?.ref?.trim() || null;
    const displayPath = filePath ?? requestedPath;

    const initialScrollTop = options?.scrollTop ?? 0;
    this.viewerScrollTop = Number.isFinite(initialScrollTop) ? Math.max(0, initialScrollTop) : 0;

    this.viewer = {
      open: true,
      nodeId,
      sessionId,
      openGeneration: generation,
      root,
      fileKey,
      requestedPath,
      requestedRef,
      filePath: displayPath,
      loading: true,
      error: null,
      stale: false,
      file: null,
      targetLine,
      lineResolution: null,
      ambiguousCandidates: null,
      ambiguousFallback: false,
      inFileQuery: options?.inFileQuery ?? "",
      inFileMatchIndex: options?.inFileMatchIndex ?? 0,
      preferCode: Boolean(options?.preferCode),
    };

    const isSameSessionAndViewer = (): boolean =>
      request === this.viewerRequestSeq &&
      this.viewer.open &&
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId === sessionId &&
      this.viewer.openGeneration === generation &&
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId &&
      this.session.openGeneration === generation &&
      this.session.session !== null;

    const isCurrent = (): boolean =>
      isSameSessionAndViewer() &&
      isFileRootStillAuthorized(
        root,
        this.session,
        this.getActiveNodeEpoch(nodeId, sessionId, generation),
      );

    const closeIfStillPending = (): void => {
      if (request !== this.viewerRequestSeq || !this.viewer.open) return;
      const rootRevoked =
        isSameSessionAndViewer() &&
        !isFileRootStillAuthorized(
          root,
          this.session,
          this.getActiveNodeEpoch(nodeId, sessionId, generation),
        );
      const onRootRevoked =
        rootRevoked &&
        this.syncedActiveSession &&
        this.syncedActiveSession.nodeId === nodeId &&
        this.syncedActiveSession.sessionId === sessionId &&
        this.syncedActiveSession.openGeneration === generation
          ? this.syncedActiveSession.onRootRevoked
          : undefined;
      this.closeFile({ clearFocusTarget: true });
      onRootRevoked?.(root);
    };

    try {
      const result = requestedRef
        ? await this.api.readSessionFile(nodeId, sessionId, requestedPath, requestedRef)
        : await this.api.readSessionFile(nodeId, sessionId, requestedPath);
      if (!isCurrent()) {
        closeIfStillPending();
        return;
      }
      const lines = result.content ? result.content.split("\n") : [];
      const lineResolution =
        targetLine && !result.binary
          ? resolveTargetLine(lines, targetLine, result.truncated)
          : null;
      this.viewer = {
        ...this.viewer,
        file: result,
        loading: false,
        stale: false,
        lineResolution,
      };
    } catch (err) {
      if (!isCurrent()) {
        closeIfStillPending();
        return;
      }
      this.viewer = {
        ...this.viewer,
        error: err instanceof Error ? err.message : "Failed to read file",
        loading: false,
      };
    }
  }

  async refreshOpenFile(): Promise<void> {
    const current = this.viewer;
    if (
      !current.open ||
      !current.nodeId ||
      !current.sessionId ||
      !current.root ||
      !current.fileKey ||
      current.ambiguousCandidates
    ) {
      return;
    }
    const activeNodeEpoch = this.getActiveNodeEpoch(
      current.nodeId,
      current.sessionId,
      current.openGeneration,
    );
    if (!isFileRootStillAuthorized(current.root, this.session, activeNodeEpoch)) {
      this.closeFile({ clearFocusTarget: true });
      return;
    }
    await this.openFile(
      current.nodeId,
      current.sessionId,
      current.fileKey ?? current.requestedPath,
      current.requestedPath,
      this.viewerTriggerEl,
      current.filePath,
      {
        root: current.root,
        ...(current.requestedRef ? { ref: current.requestedRef } : {}),
        targetLine: current.targetLine,
        inFileQuery: current.inFileQuery,
        inFileMatchIndex: current.inFileMatchIndex,
        scrollTop: this.viewerScrollTop,
        preferCode: current.preferCode,
      },
    );
  }

  setViewerInFileSearch(query: string, matchIndex = 0): void {
    if (!this.viewer.open) return;
    if (this.viewer.inFileQuery === query && this.viewer.inFileMatchIndex === matchIndex) {
      return;
    }
    this.viewer = {
      ...this.viewer,
      inFileQuery: query,
      inFileMatchIndex: Math.max(0, matchIndex),
    };
  }

  getViewerScrollTop(): number {
    return this.viewer.open ? this.viewerScrollTop : 0;
  }

  setViewerScrollTop(scrollTop: number): void {
    if (!this.viewer.open) return;
    const clamped = Number.isFinite(scrollTop) ? Math.max(0, scrollTop) : 0;
    this.viewerScrollTop = clamped;
  }

  closeFile(options?: { clearFocusTarget?: boolean }): void {
    this.cancelResolveRequest();
    this.viewerRequestSeq += 1;
    this.viewerScrollTop = 0;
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
    options?: SyncInspectorOptions,
  ): void {
    const cursorEpoch =
      nodeId && sessionId ? (this.session.getCursor(nodeId, sessionId)?.nodeEpoch ?? null) : null;
    const liveEpoch = options?.nodeEpoch ?? cursorEpoch;
    this.syncedActiveSession =
      nodeId && sessionId && hasSession
        ? {
            nodeId,
            sessionId,
            openGeneration,
            nodeEpoch: liveEpoch,
            cursorEpoch,
            ...(options?.onRootRevoked ? { onRootRevoked: options.onRootRevoked } : {}),
          }
        : null;

    this.changes.syncActiveSession(
      nodeId,
      sessionId,
      openGeneration,
      hasSession,
      liveEpoch,
      options?.projects ?? this.session.projects,
    );

    if (!this.viewer.open) return;

    const sameSession =
      this.viewer.nodeId === nodeId &&
      this.viewer.sessionId === sessionId &&
      this.viewer.openGeneration === openGeneration;

    if (!sameSession) {
      // Normal session switch or navigating away: close the open viewer without
      // revoking the previous session's file history steps.
      this.closeFile({ clearFocusTarget: true });
      return;
    }

    if (!hasSession) {
      this.closeFile({ clearFocusTarget: true });
      return;
    }

    const rootStillValid =
      this.viewer.root === null ||
      isFileRootStillAuthorized(this.viewer.root, this.session, liveEpoch);

    if (!rootStillValid) {
      const revokedRoot = this.viewer.root;
      this.closeFile({ clearFocusTarget: true });
      if (revokedRoot) {
        options?.onRootRevoked?.(revokedRoot);
      }
      return;
    }

    if (options?.nodeOnline === false) {
      // Cancel any in-flight read when disconnected and mark open file content stale.
      if (this.viewer.loading) {
        this.cancelResolveRequest();
        this.viewerRequestSeq += 1;
        this.viewer = {
          ...this.viewer,
          loading: false,
          stale: true,
          error: "Машина недоступна. Повторите чтение после восстановления связи.",
        };
      } else if (!this.viewer.stale) {
        this.viewer = { ...this.viewer, stale: true };
      }
    }
  }

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    for (const sessionId of sessionIds) {
      const key = makeSessionKey(nodeId, sessionId);
      delete this.workspaceMutationToken[key];
      delete this.workspaceScrollTopBySession[key];
      const queued = this.workspaceMutationQueues[key];
      if (queued) {
        for (const item of queued) item.resolve(false);
        delete this.workspaceMutationQueues[key];
      }
    }
    const nextPending = omitSessionEntries(this.pendingPathsBySession, nodeId, sessionIds);
    if (nextPending) {
      this.pendingPathsBySession = nextPending;
    }
    const nextWorkspace = omitSessionEntries(this.workspaceBySession, nodeId, sessionIds);
    if (nextWorkspace) {
      this.workspaceBySession = nextWorkspace;
    }
    if (
      this.syncedActiveSession &&
      this.syncedActiveSession.nodeId === nodeId &&
      sessionIds.includes(this.syncedActiveSession.sessionId)
    ) {
      this.syncedActiveSession = null;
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
    this.cancelResolveRequest();
    this.viewerRequestSeq += 1;
    this.syncedActiveSession = null;
    this.workspaceMutationToken = {};
    this.workspaceScrollTopBySession = {};
    this.viewerScrollTop = 0;
    for (const queued of Object.values(this.workspaceMutationQueues)) {
      for (const item of queued) item.resolve(false);
    }
    this.workspaceMutationQueues = Object.create(null);
    this.pendingPathsBySession = {};
    this.changes.destroy();
  }
}
