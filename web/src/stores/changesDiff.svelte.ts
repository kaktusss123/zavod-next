import type { ProjectRef, WorkspaceDiff } from "../gen/client.js";
import { ApiError } from "../lib/api.js";
import {
  appendUniqueDiffFiles,
  createDiffKeySet,
  diffFileKey,
  projectRootKey,
  type DiffMode,
} from "../lib/diffFiles.js";
import type { SessionStore } from "./session.svelte.js";

export { diffFileKey };

export interface PatchScrollPosition {
  scrollTop: number;
  scrollLeft: number;
}

export type ChangesViewMode = "list" | "tree";

export interface ChangesSessionState {
  readonly projectFilter: string;
  readonly expandedPaths: Readonly<Record<string, PatchScrollPosition>>;
  readonly scrollTop: number;
  readonly scrollScopeKey: string | null;
}

export type DiffStaleReason = "pending_refresh" | "refreshing" | "refresh_failed";

export interface ChangesScope {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly openGeneration: number;
  readonly nodeEpoch?: string | null;
  readonly scopeKey: string;
  readonly project: string;
  readonly mode?: DiffMode;
  readonly base?: string;
  readonly commit?: string;
  readonly revision: number;
}

export interface ChangesDiffView {
  readonly data: WorkspaceDiff | null;
  readonly dataRevision: number | null;
  readonly pages: number;
  readonly loading: boolean;
  readonly loadingMore: boolean;
  readonly loadingCurrentRevision: boolean;
  readonly error: string | null;
  readonly cursorShifted: boolean;
  readonly stale: boolean;
  readonly staleReason: DiffStaleReason | null;
  readonly notice: string | null;
  readonly hasTruncatedPatches: boolean;
  readonly incomplete: boolean;
}

interface InFlightRequest {
  readonly id: number;
  readonly revision: number;
  readonly append: boolean;
  readonly background: boolean;
}

interface ActiveDiffEntry {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly openGeneration: number;
  readonly nodeEpoch: string | null;
  readonly scopeKey: string;
  readonly mode: DiffMode;
  readonly data: WorkspaceDiff | null;
  readonly dataRevision: number | null;
  readonly pages: number;
  readonly error: string | null;
  readonly cursorShifted: boolean;
  readonly unconfirmedFreshness: boolean;
  readonly reconcileAfterInFlight: boolean;
  readonly prefetchedAt: number | null;
  readonly notice: string | null;
  readonly inFlight: InFlightRequest | null;
}

const ZERO_PATCH_SCROLL: Readonly<PatchScrollPosition> = Object.freeze({
  scrollTop: 0,
  scrollLeft: 0,
});

const DEFAULT_CHANGES_STATE: ChangesSessionState = Object.freeze({
  projectFilter: "",
  expandedPaths: Object.freeze({}),
  scrollTop: 0,
  scrollScopeKey: null,
});

const EMPTY_DIFF_VIEW: ChangesDiffView = Object.freeze({
  data: null,
  dataRevision: null,
  pages: 0,
  loading: false,
  loadingMore: false,
  loadingCurrentRevision: false,
  error: null,
  cursorShifted: false,
  stale: false,
  staleReason: null,
  notice: null,
  hasTruncatedPatches: false,
  incomplete: false,
});

const DIFF_PAGE_LIMIT = 200;
const MAX_CACHED_SCOPES = 8;
const DIFF_REVISION_DEBOUNCE_MS = 250;
const PREFETCH_FRESH_WINDOW_MS = 5000;
const CURSOR_SHIFT_ERROR =
  "Изменения на диске сместились во время пагинации. Загрузите список сначала.";

export interface BuildChangesScopeParams {
  readonly nodeId: string | null;
  readonly sessionId: string | null;
  readonly openGeneration: number;
  readonly nodeEpoch: string | null;
  readonly projectFilter: string;
  readonly diffMode: DiffMode;
  readonly selectedCommit?: string;
  readonly revision: number;
  readonly projects: readonly ProjectRef[];
  readonly linkedWorktrees: readonly { readonly name: string; readonly parentName: string }[];
}

export function buildChangesScope(params: BuildChangesScopeParams): ChangesScope | null {
  if (!params.nodeId || !params.sessionId) return null;
  const filteredProjects = params.projects.filter(
    (project) =>
      !params.projectFilter ||
      project.name === params.projectFilter ||
      params.linkedWorktrees.some(
        (wt) => wt.name === params.projectFilter && wt.parentName === project.name,
      ),
  );
  const diffProjects = JSON.stringify(
    filteredProjects.map(({ bindingId, name, canonicalPath, kind, addedAt }) => [
      bindingId ?? "",
      name,
      canonicalPath,
      kind,
      addedAt,
    ]),
  );
  const selectedCommit = params.selectedCommit ?? "";
  const scopeKey =
    params.diffMode === "working"
      ? JSON.stringify([
          params.nodeId,
          params.sessionId,
          params.projectFilter,
          diffProjects,
        ])
      : JSON.stringify([
          params.nodeId,
          params.sessionId,
          params.projectFilter,
          diffProjects,
          params.diffMode,
          params.diffMode === "commit" ? selectedCommit : "",
        ]);
  return {
    nodeId: params.nodeId,
    sessionId: params.sessionId,
    openGeneration: params.openGeneration,
    nodeEpoch: params.nodeEpoch,
    scopeKey,
    project: params.projectFilter,
    mode: params.diffMode,
    ...(params.diffMode === "commit" && selectedCommit ? { commit: selectedCommit } : {}),
    revision: params.revision,
  };
}

export function makeSessionKey(nodeId: string, sessionId: string): string {
  return `${nodeId}\u0000${sessionId}`;
}

export function omitSessionEntries<T>(
  record: Record<string, T>,
  nodeId: string,
  sessionIds: readonly string[],
): Record<string, T> | null {
  let next: Record<string, T> | null = null;
  for (const sessionId of sessionIds) {
    const key = makeSessionKey(nodeId, sessionId);
    if (Object.prototype.hasOwnProperty.call(record, key)) {
      if (!next) {
        next = { ...record };
      }
      delete next[key];
    }
  }
  return next;
}

/**
 * Owns Changes tab view state (filter, expanded paths with patch scroll offsets,
 * list scroll position, path filter, tree/list mode) and a bounded per-session/generation
 * LRU cache of diff scopes across panel remounts and mode/commit switches.
 *
 * Heavy diff payloads are cached only within the active (nodeId, nodeEpoch, sessionId,
 * openGeneration) up to MAX_CACHED_SCOPES entries, and evicted on session switch,
 * generation reset, project filter change, or session deletion. Multi-page refreshes
 * reload pages 1..N from fresh cursors, preserve truncation/incompleteness flags from
 * every earlier page, and publish atomically; duplicate keys caused by numeric cursor
 * shift are never published.
 */
export class ChangesDiffStore {
  private bySession = $state<Record<string, ChangesSessionState>>({});
  private pathFilterBySession = $state<Record<string, string>>({});
  private viewModeBySession = $state<Record<string, ChangesViewMode>>({});
  private diffModeBySession = $state<Record<string, DiffMode>>({});
  private commitBySession = $state<Record<string, string>>({});
  private userChoseModeBySession = $state<Record<string, boolean>>({});
  private autoSwitchedRevisionBySession = $state<Record<string, number>>({});
  private diffCache = $state.raw<readonly ActiveDiffEntry[]>([]);
  private activeScopeKey = $state<string | null>(null);
  private requestSeq = 0;
  private refreshTimer: ReturnType<typeof setTimeout> | null = null;
  private destroyed = false;

  private readonly session: SessionStore;
  private readonly resolveLinkedWorktrees?: (
    nodeId: string,
    sessionId: string,
    attachedProjects?: readonly ProjectRef[],
  ) => readonly { readonly name: string }[];

  constructor(
    session: SessionStore,
    resolveLinkedWorktrees?: (
      nodeId: string,
      sessionId: string,
      attachedProjects?: readonly ProjectRef[],
    ) => readonly { readonly name: string }[],
  ) {
    this.session = session;
    this.resolveLinkedWorktrees = resolveLinkedWorktrees;
  }

  getSessionState(nodeId: string | null, sessionId: string | null): ChangesSessionState {
    if (!nodeId || !sessionId) return DEFAULT_CHANGES_STATE;
    return this.bySession[makeSessionKey(nodeId, sessionId)] ?? DEFAULT_CHANGES_STATE;
  }

  getPathFilter(nodeId: string | null, sessionId: string | null): string {
    if (!nodeId || !sessionId) return "";
    return this.pathFilterBySession[makeSessionKey(nodeId, sessionId)] ?? "";
  }

  setPathFilter(nodeId: string, sessionId: string, query: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    if ((this.pathFilterBySession[key] ?? "") === query) return;
    if (!query) {
      const next = { ...this.pathFilterBySession };
      delete next[key];
      this.pathFilterBySession = next;
      return;
    }
    this.pathFilterBySession = { ...this.pathFilterBySession, [key]: query };
  }

  getViewMode(nodeId: string | null, sessionId: string | null): ChangesViewMode {
    if (!nodeId || !sessionId) return "list";
    return this.viewModeBySession[makeSessionKey(nodeId, sessionId)] ?? "list";
  }

  setViewMode(nodeId: string, sessionId: string, mode: ChangesViewMode): void {
    const key = makeSessionKey(nodeId, sessionId);
    if ((this.viewModeBySession[key] ?? "list") === mode) return;
    this.viewModeBySession = { ...this.viewModeBySession, [key]: mode };
  }

  getDiffMode(nodeId: string | null, sessionId: string | null): DiffMode {
    if (!nodeId || !sessionId) return "working";
    return this.diffModeBySession[makeSessionKey(nodeId, sessionId)] ?? "working";
  }

  getSelectedCommit(nodeId: string | null, sessionId: string | null): string {
    if (!nodeId || !sessionId) return "";
    return this.commitBySession[makeSessionKey(nodeId, sessionId)] ?? "";
  }

  hasUserChosenDiffMode(nodeId: string | null, sessionId: string | null): boolean {
    if (!nodeId || !sessionId) return false;
    return Boolean(this.userChoseModeBySession[makeSessionKey(nodeId, sessionId)]);
  }

  getAutoSwitchedRevision(nodeId: string | null, sessionId: string | null): number | null {
    if (!nodeId || !sessionId) return null;
    const rev = this.autoSwitchedRevisionBySession[makeSessionKey(nodeId, sessionId)];
    return typeof rev === "number" ? rev : null;
  }

  setAutoSwitchedRevision(nodeId: string, sessionId: string, revision: number | null): void {
    const key = makeSessionKey(nodeId, sessionId);
    if (revision === null) {
      if (!Object.prototype.hasOwnProperty.call(this.autoSwitchedRevisionBySession, key)) return;
      const next = { ...this.autoSwitchedRevisionBySession };
      delete next[key];
      this.autoSwitchedRevisionBySession = next;
      return;
    }
    if (this.autoSwitchedRevisionBySession[key] === revision) return;
    this.autoSwitchedRevisionBySession = { ...this.autoSwitchedRevisionBySession, [key]: revision };
  }

  setDiffMode(
    nodeId: string,
    sessionId: string,
    mode: DiffMode,
    options?: { commit?: string; userInitiated?: boolean },
  ): void {
    const key = makeSessionKey(nodeId, sessionId);
    const nextCommit = mode === "commit" ? (options?.commit ?? "").trim() : "";
    if (options?.userInitiated !== false) {
      this.userChoseModeBySession = { ...this.userChoseModeBySession, [key]: true };
      this.setAutoSwitchedRevision(nodeId, sessionId, null);
    }
    if ((this.diffModeBySession[key] ?? "working") !== mode) {
      this.diffModeBySession = { ...this.diffModeBySession, [key]: mode };
    }
    if ((this.commitBySession[key] ?? "") !== nextCommit) {
      if (!nextCommit) {
        const next = { ...this.commitBySession };
        delete next[key];
        this.commitBySession = next;
      } else {
        this.commitBySession = { ...this.commitBySession, [key]: nextCommit };
      }
    }
  }

  private findCached(scopeKey: string): ActiveDiffEntry | null {
    for (const entry of this.diffCache) {
      if (entry.scopeKey === scopeKey) return entry;
    }
    return null;
  }

  private get activeDiff(): ActiveDiffEntry | null {
    return this.activeScopeKey ? this.findCached(this.activeScopeKey) : null;
  }

  private putEntry(
    entry: ActiveDiffEntry,
    options?: { readonly touch?: boolean; readonly makeActive?: boolean },
  ): void {
    const first = this.diffCache[0];
    const sameBucket =
      !first ||
      (first.nodeId === entry.nodeId &&
        first.sessionId === entry.sessionId &&
        first.openGeneration === entry.openGeneration);
    const next: ActiveDiffEntry[] = sameBucket ? [...this.diffCache] : [];

    if (options?.makeActive) {
      if (this.activeScopeKey && this.activeScopeKey !== entry.scopeKey) {
        const prevIdx = next.findIndex((item) => item.scopeKey === this.activeScopeKey);
        if (prevIdx >= 0) {
          const prev = next[prevIdx]!;
          if (prev.inFlight !== null) {
            if (prev.data === null) {
              next.splice(prevIdx, 1);
            } else {
              next[prevIdx] = {
                ...prev,
                inFlight: null,
                reconcileAfterInFlight: false,
              };
            }
          }
        }
      }
      this.activeScopeKey = entry.scopeKey;
    }

    const existingIdx = next.findIndex((item) => item.scopeKey === entry.scopeKey);
    if (options?.touch !== false) {
      if (existingIdx >= 0) {
        next.splice(existingIdx, 1);
      }
      next.push(entry);
    } else if (existingIdx >= 0) {
      next[existingIdx] = entry;
    } else {
      next.push(entry);
    }

    while (next.length > MAX_CACHED_SCOPES) {
      const evictIdx = next.findIndex((item) => item.scopeKey !== this.activeScopeKey);
      if (evictIdx < 0) break;
      next.splice(evictIdx, 1);
    }

    this.diffCache = next;
  }

  getActiveDiffFiles(nodeId: string | null, sessionId: string | null): readonly WorkspaceDiff["files"][number][] {
    const active = this.activeDiff;
    if (
      !nodeId ||
      !sessionId ||
      !active ||
      active.nodeId !== nodeId ||
      active.sessionId !== sessionId ||
      !active.data ||
      active.mode !== "working" ||
      (active.data.mode && active.data.mode !== "working")
    ) {
      return [];
    }
    return active.data.files;
  }

  private isActiveProjectsReady(nodeId: string, sessionId: string): boolean {
    return (
      !this.destroyed &&
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId &&
      this.session.session !== null &&
      this.session.session.id === sessionId &&
      !this.session.loading
    );
  }

  private currentNodeEpoch(nodeId: string, sessionId: string): string | null {
    return this.session.getCursor(nodeId, sessionId)?.nodeEpoch ?? null;
  }

  private isProjectAvailable(
    nodeId: string,
    sessionId: string,
    projectName: string,
    projectsOverride?: readonly ProjectRef[],
  ): boolean {
    if (!projectName) return true;
    if (!this.isActiveProjectsReady(nodeId, sessionId)) return true;
    const projects = projectsOverride ?? this.session.projects;
    if (projects.some((project) => project.name === projectName)) {
      return true;
    }
    const worktrees = this.resolveLinkedWorktrees?.(nodeId, sessionId, projects) ?? [];
    return worktrees.some((wt) => wt.name === projectName);
  }

  getEffectiveProjectFilter(nodeId: string | null, sessionId: string | null): string {
    if (!nodeId || !sessionId) return "";
    const stored = this.getSessionState(nodeId, sessionId).projectFilter;
    return this.isProjectAvailable(nodeId, sessionId, stored) ? stored : "";
  }

  reconcileProjectFilter(nodeId: string | null, sessionId: string | null): void {
    if (!nodeId || !sessionId) return;
    const stored = this.getSessionState(nodeId, sessionId).projectFilter;
    if (stored && !this.getEffectiveProjectFilter(nodeId, sessionId)) {
      this.setProjectFilter(nodeId, sessionId, "");
    }
  }

  setProjectFilter(nodeId: string, sessionId: string, projectFilter: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.bySession[key] ?? DEFAULT_CHANGES_STATE;
    if (current.projectFilter === projectFilter) return;
    this.bySession[key] = {
      ...current,
      projectFilter,
      scrollTop: 0,
      scrollScopeKey: null,
    };
    // A selected commit SHA belongs to a specific repository; reset commit mode
    // when switching project filters so another repo is never queried for a foreign SHA.
    if (this.diffModeBySession[key] === "commit") {
      this.diffModeBySession = { ...this.diffModeBySession, [key]: "working" };
      if (Object.prototype.hasOwnProperty.call(this.commitBySession, key)) {
        const nextCommits = { ...this.commitBySession };
        delete nextCommits[key];
        this.commitBySession = nextCommits;
      }
      this.setAutoSwitchedRevision(nodeId, sessionId, null);
    }
    // Scope keys already include projectFilter, so keep cached scopes across
    // project switches for instant back-and-forth navigation; detach/session
    // eviction is enforced by syncActiveSession.
    this.clearRefreshTimer();
  }

  getScrollTop(nodeId: string | null, sessionId: string | null, scopeKey: string): number {
    if (!nodeId || !sessionId) return 0;
    const state = this.bySession[makeSessionKey(nodeId, sessionId)];
    if (!state || state.scrollScopeKey !== scopeKey) return 0;
    return state.scrollTop;
  }

  setScrollTop(
    nodeId: string,
    sessionId: string,
    scopeKey: string,
    scrollTop: number,
  ): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.bySession[key] ?? DEFAULT_CHANGES_STATE;
    const clamped = Math.max(0, scrollTop);
    if (current.scrollScopeKey === scopeKey && current.scrollTop === clamped) return;
    this.bySession[key] = {
      ...current,
      scrollTop: clamped,
      scrollScopeKey: scopeKey,
    };
  }

  toggleExpandedPath(nodeId: string, sessionId: string, fileKey: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.bySession[key] ?? DEFAULT_CHANGES_STATE;
    if (Object.prototype.hasOwnProperty.call(current.expandedPaths, fileKey)) {
      const nextExpanded = { ...current.expandedPaths };
      delete nextExpanded[fileKey];
      this.bySession[key] = { ...current, expandedPaths: nextExpanded };
      return;
    }
    this.bySession[key] = {
      ...current,
      expandedPaths: {
        ...current.expandedPaths,
        [fileKey]: { scrollTop: 0, scrollLeft: 0 },
      },
    };
  }

  expandAllPaths(nodeId: string, sessionId: string, fileKeys: readonly string[]): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.bySession[key] ?? DEFAULT_CHANGES_STATE;
    const nextExpanded: Record<string, PatchScrollPosition> = { ...current.expandedPaths };
    let changed = false;
    for (const fileKey of fileKeys) {
      if (!Object.prototype.hasOwnProperty.call(nextExpanded, fileKey)) {
        nextExpanded[fileKey] = { scrollTop: 0, scrollLeft: 0 };
        changed = true;
      }
    }
    if (!changed) return;
    this.bySession[key] = { ...current, expandedPaths: nextExpanded };
  }

  collapseAllPaths(nodeId: string, sessionId: string): void {
    const key = makeSessionKey(nodeId, sessionId);
    const current = this.bySession[key];
    if (!current || Object.keys(current.expandedPaths).length === 0) return;
    this.bySession[key] = { ...current, expandedPaths: {} };
  }

  getPatchScroll(
    nodeId: string | null,
    sessionId: string | null,
    fileKey: string,
  ): Readonly<PatchScrollPosition> {
    if (!nodeId || !sessionId) return ZERO_PATCH_SCROLL;
    const offset = this.bySession[makeSessionKey(nodeId, sessionId)]?.expandedPaths[fileKey];
    if (!offset) return ZERO_PATCH_SCROLL;
    return { scrollTop: offset.scrollTop, scrollLeft: offset.scrollLeft };
  }

  setPatchScroll(
    nodeId: string,
    sessionId: string,
    fileKey: string,
    scrollTop: number,
    scrollLeft: number,
  ): void {
    const offset = this.bySession[makeSessionKey(nodeId, sessionId)]?.expandedPaths[fileKey];
    if (!offset) return;
    offset.scrollTop = Math.max(0, scrollTop);
    offset.scrollLeft = Math.max(0, scrollLeft);
  }

  setNotice(message: string | null): void {
    const active = this.activeDiff;
    if (!active || active.notice === message) return;
    this.putEntry({ ...active, notice: message }, { touch: false });
  }

  cancelPendingRefresh(): void {
    this.clearRefreshTimer();
    const active = this.activeDiff;
    if (active?.reconcileAfterInFlight) {
      this.putEntry({ ...active, reconcileAfterInFlight: false }, { touch: false });
    }
  }

  private clearRefreshTimer(): void {
    if (this.refreshTimer !== null) {
      clearTimeout(this.refreshTimer);
      this.refreshTimer = null;
    }
  }

  private resetActiveDiff(): void {
    this.clearRefreshTimer();
    this.requestSeq += 1;
    this.activeScopeKey = null;
    if (this.diffCache.length > 0) {
      this.diffCache = [];
    }
  }

  private isEpochMatch(scope: ChangesScope): boolean {
    const liveEpoch = this.currentNodeEpoch(scope.nodeId, scope.sessionId);
    if (scope.nodeEpoch && liveEpoch && scope.nodeEpoch !== liveEpoch) {
      return false;
    }
    return true;
  }

  private isCurrentAddress(scope: ChangesScope): boolean {
    return (
      !this.destroyed &&
      Boolean(scope.nodeId) &&
      Boolean(scope.sessionId) &&
      this.session.activeNodeId === scope.nodeId &&
      this.session.activeSessionId === scope.sessionId &&
      this.session.openGeneration === scope.openGeneration &&
      this.isEpochMatch(scope)
    );
  }

  private isScopeValid(scope: ChangesScope): boolean {
    return (
      this.isCurrentAddress(scope) &&
      this.isProjectAvailable(scope.nodeId, scope.sessionId, scope.project)
    );
  }

  private isCurrentTarget(scope: ChangesScope): boolean {
    return this.isScopeValid(scope) && this.session.workspaceRevision === scope.revision;
  }

  private matchesScope(
    entry: ActiveDiffEntry | null,
    scope: ChangesScope,
  ): entry is ActiveDiffEntry {
    if (entry === null) return false;
    const scopeEpoch = scope.nodeEpoch ?? this.currentNodeEpoch(scope.nodeId, scope.sessionId);
    const epochMatches =
      entry.nodeEpoch === null ||
      scopeEpoch === null ||
      entry.nodeEpoch === scopeEpoch;
    return (
      entry.nodeId === scope.nodeId &&
      entry.sessionId === scope.sessionId &&
      entry.openGeneration === scope.openGeneration &&
      entry.scopeKey === scope.scopeKey &&
      epochMatches
    );
  }

  private getMatchingActive(scope: ChangesScope): ActiveDiffEntry | null {
    const entry = this.findCached(scope.scopeKey);
    return this.matchesScope(entry, scope) ? entry : null;
  }

  private getCurrentRequestEntry(
    requestId: number,
    scope: ChangesScope,
  ): ActiveDiffEntry | null {
    if (!this.isCurrentTarget(scope)) return null;
    const entry = this.findCached(scope.scopeKey);
    if (
      entry === null ||
      entry.inFlight?.id !== requestId ||
      !this.matchesScope(entry, scope)
    ) {
      return null;
    }
    if (!entry.inFlight.background && this.activeScopeKey !== scope.scopeKey) {
      return null;
    }
    return entry;
  }

  getView(scope: ChangesScope | null): ChangesDiffView {
    if (!scope || !this.isScopeValid(scope)) return EMPTY_DIFF_VIEW;
    const entry = this.getMatchingActive(scope);
    if (!entry) return EMPTY_DIFF_VIEW;
    const loading = Boolean(entry.inFlight && !entry.inFlight.append);
    const loadingMore = Boolean(entry.inFlight && entry.inFlight.append);
    const loadingCurrentRevision = Boolean(
      entry.inFlight && entry.inFlight.revision === scope.revision,
    );
    const stale =
      entry.data !== null &&
      ((entry.dataRevision !== null && entry.dataRevision !== scope.revision) ||
        entry.unconfirmedFreshness);

    let staleReason: DiffStaleReason | null = null;
    if (stale) {
      if (loadingCurrentRevision) {
        staleReason = "refreshing";
      } else if (entry.error !== null) {
        staleReason = "refresh_failed";
      } else {
        staleReason = "pending_refresh";
      }
    }

    const hasTruncatedPatches = Boolean(
      entry.data?.files.some((file) => file.truncated),
    );
    const incomplete = Boolean(
      entry.data?.truncated || entry.data?.nextCursor || hasTruncatedPatches,
    );

    return {
      data: entry.data,
      dataRevision: entry.dataRevision,
      pages: entry.pages,
      loading,
      loadingMore,
      loadingCurrentRevision,
      error: entry.error,
      cursorShifted: entry.cursorShifted,
      stale,
      staleReason,
      notice: entry.notice,
      hasTruncatedPatches,
      incomplete,
    };
  }

  prefetch(scope: ChangesScope | null): void {
    if (!scope || !this.isScopeValid(scope)) return;
    const existing = this.getMatchingActive(scope);
    if (existing?.inFlight && existing.inFlight.revision === scope.revision) {
      return;
    }
    if (
      existing?.data !== null &&
      existing?.data !== undefined &&
      existing.dataRevision === scope.revision &&
      !existing.unconfirmedFreshness
    ) {
      return;
    }
    void this.fetchPages(scope, existing, false, true);
  }

  activate(scope: ChangesScope): void {
    if (!this.isScopeValid(scope)) return;
    const existing = this.getMatchingActive(scope);
    if (
      existing?.inFlight &&
      existing.inFlight.background &&
      !existing.inFlight.append &&
      existing.inFlight.revision === scope.revision
    ) {
      // Coalesce with an already in-flight prefetch request for the same scope/revision.
      this.putEntry(
        {
          ...existing,
          error: null,
          cursorShifted: false,
          inFlight: { ...existing.inFlight, background: false },
        },
        { touch: true, makeActive: true },
      );
      return;
    }
    if (
      existing?.inFlight?.append &&
      existing.inFlight.revision === scope.revision &&
      this.activeScopeKey === scope.scopeKey
    ) {
      if (!existing.unconfirmedFreshness || !existing.reconcileAfterInFlight) {
        this.putEntry(
          {
            ...existing,
            unconfirmedFreshness: true,
            reconcileAfterInFlight: true,
          },
          { touch: true, makeActive: true },
        );
      }
      return;
    }
    if (
      existing &&
      existing.data !== null &&
      existing.dataRevision === scope.revision &&
      !existing.unconfirmedFreshness &&
      existing.prefetchedAt !== null &&
      Date.now() - existing.prefetchedAt <= PREFETCH_FRESH_WINDOW_MS
    ) {
      this.putEntry(
        {
          ...existing,
          prefetchedAt: null,
          reconcileAfterInFlight: false,
        },
        { touch: true, makeActive: true },
      );
      return;
    }
    if (existing && existing.data !== null) {
      this.putEntry(
        {
          ...existing,
          prefetchedAt: null,
          unconfirmedFreshness: true,
          reconcileAfterInFlight: false,
        },
        { touch: true, makeActive: true },
      );
    }
    void this.refresh(scope);
  }

  onRevisionChange(scope: ChangesScope): void {
    if (!this.isScopeValid(scope)) return;
    const existing = this.getMatchingActive(scope);
    if (existing?.dataRevision === scope.revision && !existing.unconfirmedFreshness) return;
    if (existing?.inFlight?.revision === scope.revision) return;

    this.clearRefreshTimer();
    if (existing) {
      this.putEntry(
        {
          ...existing,
          error: null,
          cursorShifted: false,
        },
        { touch: false },
      );
    }
    this.refreshTimer = setTimeout(() => {
      this.refreshTimer = null;
      if (!this.isCurrentTarget(scope)) return;
      void this.refresh(scope);
    }, DIFF_REVISION_DEBOUNCE_MS);
  }

  async refresh(scope: ChangesScope): Promise<void> {
    if (!this.isScopeValid(scope)) return;
    this.clearRefreshTimer();
    await this.fetchPages(scope, this.getMatchingActive(scope), false);
  }

  async loadMore(scope: ChangesScope): Promise<void> {
    if (!this.isCurrentTarget(scope)) return;
    const existing = this.getMatchingActive(scope);
    if (
      !existing ||
      !existing.data?.nextCursor ||
      existing.dataRevision !== scope.revision ||
      existing.unconfirmedFreshness ||
      existing.inFlight !== null ||
      this.refreshTimer !== null
    ) {
      return;
    }
    await this.fetchPages(scope, existing, true);
  }

  private failActiveDiff(append: boolean, error: string, cursorShifted: boolean): void {
    const current = this.activeDiff;
    if (!current) return;
    this.putEntry(
      {
        ...current,
        error,
        cursorShifted,
        unconfirmedFreshness:
          (!append || current.reconcileAfterInFlight) && current.data !== null
            ? true
            : current.unconfirmedFreshness,
        reconcileAfterInFlight: false,
        inFlight: null,
      },
      { touch: false },
    );
  }

  private async fetchPages(
    scope: ChangesScope,
    existing: ActiveDiffEntry | null,
    append: boolean,
    background = false,
  ): Promise<void> {
    const requestId = ++this.requestSeq;
    const resolvedEpoch =
      scope.nodeEpoch ?? this.currentNodeEpoch(scope.nodeId, scope.sessionId);

    this.putEntry(
      {
        nodeId: scope.nodeId,
        sessionId: scope.sessionId,
        openGeneration: scope.openGeneration,
        nodeEpoch: resolvedEpoch,
        scopeKey: scope.scopeKey,
        mode: scope.mode ?? "working",
        data: existing?.data ?? null,
        dataRevision: existing?.dataRevision ?? null,
        pages: existing?.pages ?? 0,
        error: background ? (existing?.error ?? null) : null,
        cursorShifted: background ? Boolean(existing?.cursorShifted) : false,
        unconfirmedFreshness: Boolean(existing?.unconfirmedFreshness),
        reconcileAfterInFlight: false,
        prefetchedAt: existing?.prefetchedAt ?? null,
        notice: existing?.notice ?? null,
        inFlight: { id: requestId, revision: scope.revision, append, background },
      },
      { touch: !background, makeActive: !background },
    );

    let usedCursor = false;
    try {
      const resolveRootKey = (file: WorkspaceDiff["files"][number]): string =>
        projectRootKey(this.session.projects.find((p) => p.name === file.projectName));
      const files = append && existing?.data ? [...existing.data.files] : [];
      const seen = createDiffKeySet(files, resolveRootKey);
      const projectLeftRefs: Record<string, string> = Object.create(null);
      const projectRightRefs: Record<string, string> = Object.create(null);
      const recordAndCheckProjectRefs = (
        batch: readonly WorkspaceDiff["files"][number][],
      ): boolean => {
        for (const f of batch) {
          const pKey = resolveRootKey(f) || f.projectName || "";
          if (f.leftRef) {
            const prevLeft = projectLeftRefs[pKey];
            if (prevLeft !== undefined && prevLeft !== f.leftRef) {
              return false;
            }
            projectLeftRefs[pKey] = f.leftRef;
          }
          if (f.rightRef) {
            const prevRight = projectRightRefs[pKey];
            if (prevRight !== undefined && prevRight !== f.rightRef) {
              return false;
            }
            projectRightRefs[pKey] = f.rightRef;
          }
        }
        return true;
      };
      recordAndCheckProjectRefs(files);
      let anyTruncated = append && existing?.data ? existing.data.truncated : false;
      let cursor = append ? existing?.data?.nextCursor : undefined;
      const maxPages = append ? 1 : Math.max(1, existing?.pages ?? 1);
      const basePages = append ? (existing?.pages ?? 0) : 0;
      let lastRes: WorkspaceDiff | null = null;
      let loadedPages = basePages;

      for (let page = 1; page <= maxPages; page++) {
        usedCursor = Boolean(cursor);
        const res = await this.session.getLocalDiff({
          ...(scope.project ? { project: scope.project } : {}),
          ...(scope.mode && scope.mode !== "working" ? { mode: scope.mode } : {}),
          ...(scope.base ? { base: scope.base } : {}),
          ...(scope.mode === "commit" && scope.commit ? { commit: scope.commit } : {}),
          ...(cursor ? { cursor } : {}),
          limit: DIFF_PAGE_LIMIT,
        });
        const liveEntry = this.getCurrentRequestEntry(requestId, scope);
        if (!res || !liveEntry) return;

        const baseline = lastRes ?? (append ? existing?.data ?? null : null);
        if (
          baseline &&
          ((baseline.headSha ?? "") !== (res.headSha ?? "") ||
            (baseline.mergeBaseSha ?? "") !== (res.mergeBaseSha ?? ""))
        ) {
          if (!liveEntry.inFlight?.background) {
            this.failActiveDiff(append, CURSOR_SHIFT_ERROR, true);
          }
          return;
        }
        if (!recordAndCheckProjectRefs(res.files)) {
          if (!liveEntry.inFlight?.background) {
            this.failActiveDiff(append, CURSOR_SHIFT_ERROR, true);
          }
          return;
        }

        if (!appendUniqueDiffFiles(files, seen, res.files, resolveRootKey)) {
          if (!liveEntry.inFlight?.background) {
            this.failActiveDiff(append, CURSOR_SHIFT_ERROR, true);
          }
          return;
        }

        anyTruncated = anyTruncated || res.truncated;
        lastRes = res;
        loadedPages = basePages + page;
        cursor = res.nextCursor;
        if (!cursor) break;
      }

      const current = this.getCurrentRequestEntry(requestId, scope);
      if (!lastRes || !current) return;
      const stillBackground = Boolean(current.inFlight?.background);
      const needsReconcile = append && current.reconcileAfterInFlight;
      this.putEntry(
        {
          ...current,
          data: { ...lastRes, files, truncated: anyTruncated },
          dataRevision: scope.revision,
          pages: loadedPages,
          error: null,
          cursorShifted: false,
          unconfirmedFreshness: needsReconcile,
          reconcileAfterInFlight: false,
          prefetchedAt: stillBackground ? Date.now() : null,
          inFlight: null,
        },
        { touch: !stillBackground, makeActive: !stillBackground },
      );
      if (needsReconcile) {
        void this.refresh(scope);
      }
    } catch (err) {
      const current = this.getCurrentRequestEntry(requestId, scope);
      if (!current) return;
      if (current.inFlight?.background) {
        return;
      }
      const shifted = usedCursor && err instanceof ApiError && err.isConflict;
      this.failActiveDiff(
        append,
        shifted
          ? CURSOR_SHIFT_ERROR
          : err instanceof Error
            ? err.message
            : "Не удалось загрузить git diff",
        shifted,
      );
    } finally {
      const settled = this.findCached(scope.scopeKey);
      if (settled?.inFlight?.id === requestId) {
        if (settled.data === null && this.activeScopeKey !== scope.scopeKey) {
          this.diffCache = this.diffCache.filter((item) => item.scopeKey !== scope.scopeKey);
        } else {
          this.putEntry({ ...settled, inFlight: null }, { touch: false });
        }
      }
    }
  }

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    const nextBySession = omitSessionEntries(this.bySession, nodeId, sessionIds);
    if (nextBySession) {
      this.bySession = nextBySession;
    }
    const nextPathFilters = omitSessionEntries(
      this.pathFilterBySession,
      nodeId,
      sessionIds,
    );
    if (nextPathFilters) {
      this.pathFilterBySession = nextPathFilters;
    }
    const nextViewModes = omitSessionEntries(
      this.viewModeBySession,
      nodeId,
      sessionIds,
    );
    if (nextViewModes) {
      this.viewModeBySession = nextViewModes;
    }
    const nextDiffModes = omitSessionEntries(
      this.diffModeBySession,
      nodeId,
      sessionIds,
    );
    if (nextDiffModes) {
      this.diffModeBySession = nextDiffModes;
    }
    const nextCommits = omitSessionEntries(
      this.commitBySession,
      nodeId,
      sessionIds,
    );
    if (nextCommits) {
      this.commitBySession = nextCommits;
    }
    const nextUserChose = omitSessionEntries(
      this.userChoseModeBySession,
      nodeId,
      sessionIds,
    );
    if (nextUserChose) {
      this.userChoseModeBySession = nextUserChose;
    }
    const nextAutoSwitched = omitSessionEntries(
      this.autoSwitchedRevisionBySession,
      nodeId,
      sessionIds,
    );
    if (nextAutoSwitched) {
      this.autoSwitchedRevisionBySession = nextAutoSwitched;
    }
    for (const entry of this.diffCache) {
      if (entry.nodeId === nodeId && sessionIds.includes(entry.sessionId)) {
        this.resetActiveDiff();
        break;
      }
    }
  }

  syncActiveSession(
    nodeId: string | null,
    sessionId: string | null,
    openGeneration: number,
    hasSession: boolean,
    nodeEpoch?: string | null,
    projects?: readonly ProjectRef[],
  ): void {
    if (this.diffCache.length > 0) {
      let shouldEvict = false;
      for (const entry of this.diffCache) {
        const epochChanged = Boolean(
          entry.nodeEpoch && nodeEpoch && entry.nodeEpoch !== nodeEpoch,
        );
        const addressChanged =
          !hasSession ||
          entry.nodeId !== nodeId ||
          entry.sessionId !== sessionId ||
          entry.openGeneration !== openGeneration;

        // Drop stale cached diffs immediately if any project represented in them was detached.
        let detachedProjectInDiff = false;
        if (
          !addressChanged &&
          !epochChanged &&
          projects &&
          entry.data &&
          entry.data.files.length > 0 &&
          nodeId &&
          sessionId &&
          this.isActiveProjectsReady(nodeId, sessionId)
        ) {
          detachedProjectInDiff = entry.data.files.some(
            (f) =>
              Boolean(f.projectName) &&
              !this.isProjectAvailable(nodeId, sessionId, f.projectName, projects),
          );
        }

        if (addressChanged || epochChanged || detachedProjectInDiff) {
          shouldEvict = true;
          break;
        }
      }
      if (shouldEvict) {
        this.resetActiveDiff();
      }
    }
    if (hasSession) {
      this.reconcileProjectFilter(nodeId, sessionId);
    }
  }

  destroy(): void {
    this.destroyed = true;
    this.resetActiveDiff();
  }
}
