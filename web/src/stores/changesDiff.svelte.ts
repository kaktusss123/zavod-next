import type { WorkspaceDiff } from "../gen/client.js";
import {
  appendUniqueDiffFiles,
  createDiffKeySet,
  diffFileKey,
} from "../lib/diffFiles.js";
import type { SessionStore } from "./session.svelte.js";

export { diffFileKey };

export interface PatchScrollPosition {
  scrollTop: number;
  scrollLeft: number;
}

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
  readonly scopeKey: string;
  readonly project: string;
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
}

interface InFlightRequest {
  readonly id: number;
  readonly revision: number;
  readonly append: boolean;
}

interface ActiveDiffEntry {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly openGeneration: number;
  readonly scopeKey: string;
  readonly data: WorkspaceDiff | null;
  readonly dataRevision: number | null;
  readonly pages: number;
  readonly error: string | null;
  readonly cursorShifted: boolean;
  readonly unconfirmedFreshness: boolean;
  readonly reconcileAfterInFlight: boolean;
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
});

const DIFF_PAGE_LIMIT = 50;
const DIFF_REVISION_DEBOUNCE_MS = 250;
const CURSOR_SHIFT_ERROR =
  "Changes shifted on disk while paginating. Reload from the beginning to get a consistent list.";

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
 * list scroll position) and the single active-scope diff payload/request lifecycle
 * across panel remounts.
 *
 * Heavy diff payloads are kept only for the active (nodeId, sessionId,
 * openGeneration, scopeKey). Multi-page refreshes reload pages 1..N from fresh
 * cursors and publish atomically; duplicate keys caused by numeric cursor shift
 * are never published.
 */
export class ChangesDiffStore {
  private bySession = $state<Record<string, ChangesSessionState>>({});
  private activeDiff = $state.raw<ActiveDiffEntry | null>(null);
  private requestSeq = 0;
  private refreshTimer: ReturnType<typeof setTimeout> | null = null;
  private destroyed = false;

  private readonly session: SessionStore;

  constructor(session: SessionStore) {
    this.session = session;
  }

  getSessionState(nodeId: string | null, sessionId: string | null): ChangesSessionState {
    if (!nodeId || !sessionId) return DEFAULT_CHANGES_STATE;
    return this.bySession[makeSessionKey(nodeId, sessionId)] ?? DEFAULT_CHANGES_STATE;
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

  private isProjectAvailable(
    nodeId: string,
    sessionId: string,
    projectName: string,
  ): boolean {
    if (!projectName) return true;
    if (!this.isActiveProjectsReady(nodeId, sessionId)) return true;
    return this.session.projects.some((project) => project.name === projectName);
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
    if (
      this.activeDiff &&
      this.activeDiff.nodeId === nodeId &&
      this.activeDiff.sessionId === sessionId
    ) {
      this.resetActiveDiff();
    }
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
    if (!this.activeDiff || this.activeDiff.notice === message) return;
    this.activeDiff = { ...this.activeDiff, notice: message };
  }

  cancelPendingRefresh(): void {
    this.clearRefreshTimer();
    if (this.activeDiff?.reconcileAfterInFlight) {
      this.activeDiff = { ...this.activeDiff, reconcileAfterInFlight: false };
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
    this.activeDiff = null;
  }

  private isCurrentAddress(scope: ChangesScope): boolean {
    return (
      !this.destroyed &&
      Boolean(scope.nodeId) &&
      Boolean(scope.sessionId) &&
      this.session.activeNodeId === scope.nodeId &&
      this.session.activeSessionId === scope.sessionId &&
      this.session.openGeneration === scope.openGeneration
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
    return (
      entry !== null &&
      entry.nodeId === scope.nodeId &&
      entry.sessionId === scope.sessionId &&
      entry.openGeneration === scope.openGeneration &&
      entry.scopeKey === scope.scopeKey
    );
  }

  private getMatchingActive(scope: ChangesScope): ActiveDiffEntry | null {
    return this.matchesScope(this.activeDiff, scope) ? this.activeDiff : null;
  }

  private isCurrentRequest(requestId: number, scope: ChangesScope): boolean {
    return (
      this.activeDiff !== null &&
      this.activeDiff.inFlight?.id === requestId &&
      this.matchesScope(this.activeDiff, scope) &&
      this.isCurrentTarget(scope)
    );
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
    };
  }

  activate(scope: ChangesScope): void {
    if (!this.isScopeValid(scope)) return;
    const existing = this.getMatchingActive(scope);
    if (existing?.inFlight?.append && existing.inFlight.revision === scope.revision) {
      if (!existing.unconfirmedFreshness || !existing.reconcileAfterInFlight) {
        this.activeDiff = {
          ...existing,
          unconfirmedFreshness: true,
          reconcileAfterInFlight: true,
        };
      }
      return;
    }
    if (existing && existing.data !== null && !existing.unconfirmedFreshness) {
      this.activeDiff = {
        ...existing,
        unconfirmedFreshness: true,
      };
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
      this.activeDiff = {
        ...existing,
        error: null,
        cursorShifted: false,
      };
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
    this.activeDiff = {
      ...current,
      error,
      cursorShifted,
      unconfirmedFreshness:
        (!append || current.reconcileAfterInFlight) && current.data !== null
          ? true
          : current.unconfirmedFreshness,
      reconcileAfterInFlight: false,
      inFlight: null,
    };
  }

  private async fetchPages(
    scope: ChangesScope,
    existing: ActiveDiffEntry | null,
    append: boolean,
  ): Promise<void> {
    const requestId = ++this.requestSeq;

    this.activeDiff = {
      nodeId: scope.nodeId,
      sessionId: scope.sessionId,
      openGeneration: scope.openGeneration,
      scopeKey: scope.scopeKey,
      data: existing?.data ?? null,
      dataRevision: existing?.dataRevision ?? null,
      pages: existing?.pages ?? 0,
      error: null,
      cursorShifted: false,
      unconfirmedFreshness: Boolean(existing?.unconfirmedFreshness),
      reconcileAfterInFlight: false,
      notice: existing?.notice ?? null,
      inFlight: { id: requestId, revision: scope.revision, append },
    };

    try {
      const files = append && existing?.data ? [...existing.data.files] : [];
      const seen = createDiffKeySet(files);
      let cursor = append ? existing?.data?.nextCursor : undefined;
      const maxPages = append ? 1 : Math.max(1, existing?.pages ?? 1);
      const basePages = append ? (existing?.pages ?? 0) : 0;
      let lastRes: WorkspaceDiff | null = null;
      let loadedPages = basePages;

      for (let page = 1; page <= maxPages; page++) {
        const res = await this.session.getLocalDiff({
          ...(scope.project ? { project: scope.project } : {}),
          ...(cursor ? { cursor } : {}),
          limit: DIFF_PAGE_LIMIT,
        });
        if (!res || !this.isCurrentRequest(requestId, scope)) return;

        if (!appendUniqueDiffFiles(files, seen, res.files)) {
          this.failActiveDiff(append, CURSOR_SHIFT_ERROR, true);
          return;
        }

        lastRes = res;
        loadedPages = basePages + page;
        cursor = res.nextCursor;
        if (!cursor) break;
      }

      if (!lastRes || !this.isCurrentRequest(requestId, scope)) return;
      const current = this.activeDiff!;
      const needsReconcile = append && current.reconcileAfterInFlight;
      this.activeDiff = {
        ...current,
        data: { ...lastRes, files },
        dataRevision: scope.revision,
        pages: loadedPages,
        error: null,
        cursorShifted: false,
        unconfirmedFreshness: needsReconcile,
        reconcileAfterInFlight: false,
        inFlight: null,
      };
      if (needsReconcile) {
        void this.refresh(scope);
      }
    } catch (err) {
      if (!this.isCurrentRequest(requestId, scope)) return;
      this.failActiveDiff(
        append,
        err instanceof Error ? err.message : "Failed to load git diff",
        false,
      );
    } finally {
      if (this.activeDiff?.inFlight?.id === requestId) {
        this.activeDiff = { ...this.activeDiff, inFlight: null };
      }
    }
  }

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    const nextBySession = omitSessionEntries(this.bySession, nodeId, sessionIds);
    if (nextBySession) {
      this.bySession = nextBySession;
    }
    if (
      this.activeDiff &&
      this.activeDiff.nodeId === nodeId &&
      sessionIds.includes(this.activeDiff.sessionId)
    ) {
      this.resetActiveDiff();
    }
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
      this.resetActiveDiff();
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
