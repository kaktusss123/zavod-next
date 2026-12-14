import type { FileLineTarget } from "./diffFiles.js";
import type { FileRootIdentity } from "../stores/inspector.svelte.js";
import type {
  ReadingSnapshot,
  ReadingStateStore,
} from "../stores/readingState.svelte.js";
import type { SessionStore } from "../stores/session.svelte.js";
import type { ChangesViewMode } from "../stores/changesDiff.svelte.js";
import type { SettingsSectionId } from "./settingsCatalog.js";
import { isOperatorAuthHash } from "./authLink.js";
import {
  createNavHistoryState,
  formatSessionHash,
  parseSessionHash,
  readNavHistoryKey,
  syncSessionHash,
} from "./sessionRoute.js";
import { uuidv7 } from "./uuidv7.js";

export type NavSurfaceKind =
  | "home"
  | "session"
  | "changes"
  | "file"
  | "palette"
  | "settings";

export interface NavFileSnapshot {
  readonly root: FileRootIdentity;
  readonly fileKey: string;
  readonly requestedPath: string;
  readonly requestedRef?: string;
  readonly filePath: string;
  readonly targetLine: FileLineTarget | null;
  readonly scrollTop: number;
  readonly inFileQuery: string;
  readonly inFileMatchIndex: number;
}

export interface NavSearchSnapshot {
  readonly query: string;
  readonly nodeFilter: string;
  readonly selectedIndex: number;
  readonly scrollTop: number;
}

export interface NavLocalSearchSnapshot {
  readonly open: boolean;
  readonly query: string;
  readonly includeTools: boolean;
  readonly activeMatchKey: string | null;
  readonly activeMatchIndex: number;
}

export interface NavChangesSnapshot {
  readonly projectFilter: string;
  readonly pathFilter: string;
  readonly viewMode: ChangesViewMode;
}

export interface NavSettingsSnapshot {
  readonly sectionId: SettingsSectionId;
  readonly fieldId: string | null;
}

export interface NavStepSnapshot {
  readonly key: string;
  readonly order: number;
  readonly kind: NavSurfaceKind;
  readonly nodeId: string | null;
  readonly sessionId: string | null;
  readonly streamId: string | null;
  readonly readingSnapshot?: ReadingSnapshot;
  readonly localSearch?: NavLocalSearchSnapshot;
  readonly changes?: NavChangesSnapshot;
  readonly file?: NavFileSnapshot;
  readonly palette?: NavSearchSnapshot;
  readonly settings?: NavSettingsSnapshot;
  readonly originSessionKey?: string;
  readonly originSearchKey?: string;
  readonly revokedReason?: string;
}

export interface NavigationRestoreOptions {
  readonly selectPaletteQuery?: boolean;
  readonly restoreToken: number;
}

export interface NavigationCallbacks {
  readonly captureCurrent?: (current: NavStepSnapshot) => Partial<NavStepSnapshot>;
  readonly onRestoreStep?: (
    step: NavStepSnapshot,
    options: NavigationRestoreOptions,
  ) => void;
  readonly onStateChange?: (summary: NavigationReturnSummary) => void;
}

export interface NavigationReturnSummary {
  readonly canGoBack: boolean;
  readonly canGoForward: boolean;
  readonly canReturnToMessage: boolean;
  readonly canReturnToSearch: boolean;
  readonly currentKind: NavSurfaceKind;
}

function matchesRevokedRoot(
  candidate: FileRootIdentity,
  revoked: FileRootIdentity,
): boolean {
  if (
    candidate.nodeId !== revoked.nodeId ||
    candidate.sessionId !== revoked.sessionId ||
    candidate.rootKind !== revoked.rootKind
  ) {
    return false;
  }
  if (revoked.nodeEpoch !== null && candidate.nodeEpoch !== revoked.nodeEpoch) {
    return false;
  }
  if (revoked.rootKind === "project") {
    if (revoked.bindingId && candidate.bindingId) {
      return candidate.bindingId === revoked.bindingId;
    }
    return (
      candidate.projectName === revoked.projectName &&
      candidate.canonicalPath === revoked.canonicalPath
    );
  }
  return candidate.canonicalPath === revoked.canonicalPath;
}

function stepMatchesRoute(
  step: NavStepSnapshot,
  route: { readonly nodeId: string; readonly sessionId: string } | null,
): boolean {
  if (route) {
    return step.nodeId === route.nodeId && step.sessionId === route.sessionId;
  }
  return step.nodeId === null && step.sessionId === null;
}

/**
 * Unified browser history + in-tab navigation controller.
 *
 * Stores ONLY an opaque key (`{ zavodNavKey }`) in `history.state` and keeps
 * clean session routes (`#/nodes/:nodeId/sessions/:sessionId` or empty) in the
 * URL hash. Detailed view/scroll/search/file snapshots live exclusively in tab
 * memory and are purged immediately when roots are detached or sessions deleted.
 */
export class SessionNavigationController {
  private readonly session: SessionStore;
  private readonly readingState: ReadingStateStore;
  private callbacks: NavigationCallbacks;
  private ready = false;

  private restoreToken = 0;
  private readonly steps = new Map<string, NavStepSnapshot>();
  private currentKey: string | null = null;
  private initialStepKey: string | null = null;
  private highestOrder = 0;
  private lastLocationSig: string | null = null;

  constructor(
    session: SessionStore,
    readingState: ReadingStateStore,
    callbacks: NavigationCallbacks = {},
  ) {
    this.session = session;
    this.readingState = readingState;
    this.callbacks = callbacks;
  }

  setCallbacks(callbacks: NavigationCallbacks): void {
    this.callbacks = callbacks;
  }

  get currentStep(): NavStepSnapshot | null {
    return this.currentKey ? (this.steps.get(this.currentKey) ?? null) : null;
  }

  get currentRestoreToken(): number {
    return this.restoreToken;
  }

  getReturnSummary(): NavigationReturnSummary {
    const step = this.currentStep;
    const order = step?.order ?? 0;
    const canGoBack = order > 1 && this.hasStepWithOrderLessThan(order);
    const canGoForward = order > 0 && order < this.highestOrder && this.hasStepWithOrderGreaterThan(order);
    const originSession = step?.originSessionKey
      ? this.steps.get(step.originSessionKey)
      : undefined;
    const originSearch = step?.originSearchKey
      ? this.steps.get(step.originSearchKey)
      : undefined;
    const canReturnToMessage = Boolean(
      step &&
        step.kind !== "session" &&
        step.kind !== "home" &&
        originSession &&
        originSession.nodeId &&
        originSession.sessionId,
    );
    const canReturnToSearch = Boolean(
      step &&
        step.kind !== "palette" &&
        originSearch &&
        originSearch.palette,
    );
    return {
      canGoBack,
      canGoForward,
      canReturnToMessage,
      canReturnToSearch,
      currentKind: step?.kind ?? "home",
    };
  }

  mount(): () => void {
    const initialRoute = parseSessionHash(window.location.hash);
    if (
      initialRoute &&
      (initialRoute.nodeId !== this.session.activeNodeId ||
        initialRoute.sessionId !== this.session.activeSessionId)
    ) {
      this.session.open(initialRoute.nodeId, initialRoute.sessionId);
    }

    const activeNodeId = this.session.activeNodeId;
    const activeSessionId = this.session.activeSessionId;
    const existingKey = readNavHistoryKey(window.history.state);
    const initialKey =
      existingKey && this.steps.has(existingKey) ? existingKey : this.nextKey();
    const initialStep: NavStepSnapshot = this.steps.get(initialKey) ?? {
      key: initialKey,
      order: this.nextOrder(),
      kind: activeNodeId && activeSessionId ? "session" : "home",
      nodeId: activeNodeId,
      sessionId: activeSessionId,
      streamId: this.session.rootStream?.id ?? null,
    };
    this.steps.set(initialKey, initialStep);
    this.currentKey = initialKey;
    this.initialStepKey = existingKey ? null : initialKey;

    this.ready = true;
    this.syncEffect(
      this.session.activeNodeId,
      this.session.activeSessionId,
      this.session.subscriptionError === "not_found",
    );
    this.lastLocationSig = this.locationSignature();
    this.emitStateChange();

    const handleLocationChange = (): void => {
      this.syncFromLocation();
    };

    window.addEventListener("popstate", handleLocationChange);
    window.addEventListener("hashchange", handleLocationChange);

    return () => {
      this.ready = false;
      this.restoreToken += 1;
      window.removeEventListener("popstate", handleLocationChange);
      window.removeEventListener("hashchange", handleLocationChange);
    };
  }

  selectSession(nodeId: string, sessionId: string): void {
    const sameSession =
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId;
    const nextHash = formatSessionHash(nodeId, sessionId);
    const current = this.currentStep;

    if (
      sameSession &&
      window.location.hash === nextHash &&
      current?.kind === "session"
    ) {
      return;
    }

    this.captureBeforeTransition();

    const key = this.nextKey();
    const nextStep: NavStepSnapshot = {
      key,
      order: this.nextOrder(),
      kind: "session",
      nodeId,
      sessionId,
      streamId: sameSession ? (this.session.rootStream?.id ?? null) : null,
    };
    this.steps.set(key, nextStep);
    this.currentKey = key;
    this.restoreToken += 1;

    syncSessionHash(
      nodeId,
      sessionId,
      false,
      "push",
      createNavHistoryState(key),
      !sameSession || current?.kind !== "session",
    );
    this.lastLocationSig = this.locationSignature();

    if (!sameSession) {
      this.session.open(nodeId, sessionId);
    }
    this.emitStateChange();
  }

  navigateToEmpty(): void {
    const hasActive = Boolean(
      this.session.activeNodeId || this.session.activeSessionId,
    );
    const hasRouteHash = parseSessionHash(window.location.hash) !== null;
    const current = this.currentStep;
    if (!hasActive && !hasRouteHash && current?.kind === "home") {
      return;
    }

    this.captureBeforeTransition();

    const key = this.nextKey();
    this.steps.set(key, {
      key,
      order: this.nextOrder(),
      kind: "home",
      nodeId: null,
      sessionId: null,
      streamId: null,
    });
    this.currentKey = key;
    this.restoreToken += 1;

    syncSessionHash(null, null, false, "push", createNavHistoryState(key), true);
    this.lastLocationSig = this.locationSignature();

    if (hasActive) {
      this.session.close();
    }
    this.emitStateChange();
  }

  /**
   * Pushes a deliberate view step (file, changes, palette, settings, or
   * phrase jump) onto browser history using ONLY an opaque key in history.state.
   */
  pushViewStep(input: {
    readonly kind: NavSurfaceKind;
    readonly nodeId?: string | null;
    readonly sessionId?: string | null;
    readonly streamId?: string | null;
    readonly localSearch?: NavLocalSearchSnapshot;
    readonly changes?: NavChangesSnapshot;
    readonly file?: NavFileSnapshot;
    readonly palette?: NavSearchSnapshot;
    readonly settings?: NavSettingsSnapshot;
  }): NavStepSnapshot {
    this.captureBeforeTransition();
    const prev = this.currentStep;

    const nodeId =
      input.nodeId !== undefined ? input.nodeId : this.session.activeNodeId;
    const sessionId =
      input.sessionId !== undefined ? input.sessionId : this.session.activeSessionId;
    const streamId =
      input.streamId !== undefined
        ? input.streamId
        : (this.session.rootStream?.id ?? null);

    let originSessionKey = prev?.originSessionKey;
    if (prev?.kind === "session" && prev.nodeId && prev.sessionId) {
      originSessionKey = prev.key;
    }
    if (input.kind === "session" || input.kind === "home") {
      originSessionKey = undefined;
    }

    let originSearchKey = prev?.originSearchKey;
    if (prev?.kind === "palette") {
      originSearchKey = prev.key;
    }
    if (input.kind === "palette") {
      originSearchKey = undefined;
    }

    const key = this.nextKey();
    const nextStep: NavStepSnapshot = {
      key,
      order: this.nextOrder(),
      kind: input.kind,
      nodeId,
      sessionId,
      streamId,
      ...(input.localSearch ? { localSearch: input.localSearch } : {}),
      ...(input.changes ? { changes: input.changes } : {}),
      ...(input.file ? { file: input.file } : {}),
      ...(input.palette ? { palette: input.palette } : {}),
      ...(input.settings ? { settings: input.settings } : {}),
      ...(originSessionKey ? { originSessionKey } : {}),
      ...(originSearchKey ? { originSearchKey } : {}),
    };

    this.steps.set(key, nextStep);
    this.currentKey = key;
    this.restoreToken += 1;

    syncSessionHash(
      nodeId,
      sessionId,
      false,
      "push",
      createNavHistoryState(key),
      true,
    );
    this.lastLocationSig = this.locationSignature();
    this.emitStateChange();
    return nextStep;
  }

  /**
   * Updates the current step in tab memory without creating a new browser
   * history entry (used for typing, scrolling, measurement, and restoration).
   */
  updateCurrentStep(patch: Partial<NavStepSnapshot>): void {
    const current = this.currentStep;
    if (!current) return;
    this.steps.set(current.key, {
      ...current,
      ...patch,
      key: current.key,
      order: current.order,
    });
  }

  goBack(): void {
    if (typeof window === "undefined") return;
    this.restoreToken += 1;
    window.history.back();
  }

  goForward(): void {
    if (typeof window === "undefined") return;
    this.restoreToken += 1;
    window.history.forward();
  }

  returnToMessage(): boolean {
    const current = this.currentStep;
    if (!current?.originSessionKey) return false;
    const origin = this.steps.get(current.originSessionKey);
    if (!origin || !origin.nodeId || !origin.sessionId) return false;

    this.captureBeforeTransition();
    const key = this.nextKey();
    const restoredStep: NavStepSnapshot = {
      ...origin,
      key,
      order: this.nextOrder(),
      kind: "session",
      originSessionKey: undefined,
    };
    this.steps.set(key, restoredStep);
    this.currentKey = key;
    const token = ++this.restoreToken;

    syncSessionHash(
      restoredStep.nodeId,
      restoredStep.sessionId,
      false,
      "push",
      createNavHistoryState(key),
      true,
    );
    this.lastLocationSig = this.locationSignature();

    this.applyStepSessionAndReading(restoredStep);
    this.callbacks.onRestoreStep?.(restoredStep, { restoreToken: token });
    this.emitStateChange();
    return true;
  }

  returnToSearch(): boolean {
    const current = this.currentStep;
    if (!current?.originSearchKey) return false;
    const origin = this.steps.get(current.originSearchKey);
    if (!origin || !origin.palette) return false;

    this.captureBeforeTransition();
    const key = this.nextKey();
    const restoredStep: NavStepSnapshot = {
      ...origin,
      key,
      order: this.nextOrder(),
      kind: "palette",
      originSearchKey: undefined,
      ...(current.originSessionKey ? { originSessionKey: current.originSessionKey } : {}),
    };
    this.steps.set(key, restoredStep);
    this.currentKey = key;
    const token = ++this.restoreToken;

    syncSessionHash(
      restoredStep.nodeId,
      restoredStep.sessionId,
      false,
      "push",
      createNavHistoryState(key),
      true,
    );
    this.lastLocationSig = this.locationSignature();

    this.callbacks.onRestoreStep?.(restoredStep, {
      selectPaletteQuery: true,
      restoreToken: token,
    });
    this.emitStateChange();
    return true;
  }

  /**
   * Purges all in-memory file snapshots bound to a revoked/detached root so
   * browser Back/Forward can never resurrect revoked file targets.
   */
  invalidateRoot(revokedRoot: FileRootIdentity): void {
    let changed = false;
    for (const [key, step] of this.steps) {
      if (step.file && matchesRevokedRoot(step.file.root, revokedRoot)) {
        this.steps.set(key, {
          ...step,
          file: undefined,
          revokedReason:
            revokedRoot.rootKind === "project" && revokedRoot.projectName
              ? `Проект «${revokedRoot.projectName}» был отвязан или изменён — возврат к файлу недоступен.`
              : "Прежний корень файла больше недоступен.",
        });
        changed = true;
      }
    }
    if (changed) {
      this.emitStateChange();
    }
  }

  clearSessions(nodeId: string, sessionIds: readonly string[]): void {
    if (sessionIds.length === 0) return;
    const removed = new Set(sessionIds);
    let changed = false;
    for (const [key, step] of this.steps) {
      if (step.nodeId === nodeId && step.sessionId && removed.has(step.sessionId)) {
        this.steps.delete(key);
        if (this.currentKey === key) {
          this.currentKey = null;
        }
        changed = true;
      }
    }
    if (changed) {
      this.emitStateChange();
    }
  }

  syncEffect(
    activeNodeId: string | null,
    activeSessionId: string | null,
    isNotFound: boolean,
  ): void {
    if (!this.ready || isOperatorAuthHash(window.location.hash)) return;
    const current = this.currentStep;
    const navState = current ? createNavHistoryState(current.key) : null;
    syncSessionHash(activeNodeId, activeSessionId, isNotFound, "replace", navState);
    if (current && !isNotFound) {
      this.steps.set(current.key, {
        ...current,
        nodeId: activeNodeId,
        sessionId: activeSessionId,
        streamId: this.session.rootStream?.id ?? current.streamId,
      });
    }
    this.lastLocationSig = this.locationSignature();
  }

  private captureBeforeTransition(): void {
    const current = this.currentStep;
    if (this.session.activeNodeId && this.session.activeSessionId) {
      this.readingState.captureActive();
    }
    if (!current) return;
    const extra = this.callbacks.captureCurrent?.(current) ?? {};
    let readingSnapshot = extra.readingSnapshot ?? current.readingSnapshot;
    if (
      !readingSnapshot &&
      this.session.activeNodeId &&
      this.session.activeSessionId &&
      this.session.rootStream?.id
    ) {
      readingSnapshot = this.readingState.getSnapshot({
        nodeId: this.session.activeNodeId,
        sessionId: this.session.activeSessionId,
        streamId: this.session.rootStream.id,
      });
    }
    this.steps.set(current.key, {
      ...current,
      ...extra,
      ...(readingSnapshot ? { readingSnapshot } : {}),
      key: current.key,
      order: current.order,
    });
  }

  private applyStepSessionAndReading(step: NavStepSnapshot): void {
    if (step.nodeId && step.sessionId) {
      if (step.readingSnapshot && step.streamId) {
        this.readingState.saveSnapshot(
          {
            nodeId: step.nodeId,
            sessionId: step.sessionId,
            streamId: step.streamId,
          },
          step.readingSnapshot,
        );
      }
      if (
        step.nodeId !== this.session.activeNodeId ||
        step.sessionId !== this.session.activeSessionId
      ) {
        this.session.open(step.nodeId, step.sessionId);
      }
      return;
    }

    if (this.session.activeNodeId || this.session.activeSessionId) {
      this.session.close();
    }
  }

  private syncFromLocation(): void {
    if (isOperatorAuthHash(window.location.hash)) {
      return;
    }

    const sig = this.locationSignature();
    if (sig === this.lastLocationSig) {
      return;
    }
    this.lastLocationSig = sig;

    const route = parseSessionHash(window.location.hash);
    const navKey = readNavHistoryKey(window.history.state);
    let savedStep = navKey ? this.steps.get(navKey) : undefined;
    if (savedStep && !stepMatchesRoute(savedStep, route)) {
      savedStep = undefined;
    }
    if (!savedStep && !navKey && this.initialStepKey) {
      const candidate = this.steps.get(this.initialStepKey);
      if (candidate && stepMatchesRoute(candidate, route)) {
        savedStep = candidate;
      }
    }

    if (savedStep) {
      if (this.currentKey !== savedStep.key) {
        this.captureBeforeTransition();
      }
      this.currentKey = savedStep.key;
      const token = ++this.restoreToken;
      this.applyStepSessionAndReading(savedStep);
      this.callbacks.onRestoreStep?.(savedStep, {
        selectPaletteQuery: savedStep.kind === "palette",
        restoreToken: token,
      });
      this.emitStateChange();
      return;
    }

    // Fallback when tab memory has no matching record for this history entry (e.g., reload or manual hash).
    this.captureBeforeTransition();
    const key = navKey && !this.steps.has(navKey) ? navKey : this.nextKey();
    const fallbackStep: NavStepSnapshot = route
      ? {
          key,
          order: this.nextOrder(),
          kind: "session",
          nodeId: route.nodeId,
          sessionId: route.sessionId,
          streamId: null,
        }
      : {
          key,
          order: this.nextOrder(),
          kind: "home",
          nodeId: null,
          sessionId: null,
          streamId: null,
        };
    this.steps.set(key, fallbackStep);
    this.currentKey = key;
    const token = ++this.restoreToken;

    if (route) {
      if (
        route.nodeId !== this.session.activeNodeId ||
        route.sessionId !== this.session.activeSessionId
      ) {
        this.session.open(route.nodeId, route.sessionId);
      }
    } else if (this.session.activeNodeId || this.session.activeSessionId) {
      this.session.close();
    }

    this.callbacks.onRestoreStep?.(fallbackStep, { restoreToken: token });
    this.emitStateChange();
  }

  private locationSignature(): string {
    const key = readNavHistoryKey(window.history.state) ?? "";
    return `${key}|${window.location.hash}`;
  }

  private nextKey(): string {
    return `nav-${uuidv7()}`;
  }

  private nextOrder(): number {
    this.highestOrder += 1;
    return this.highestOrder;
  }

  private hasStepWithOrderLessThan(order: number): boolean {
    for (const step of this.steps.values()) {
      if (step.order < order) return true;
    }
    return false;
  }

  private hasStepWithOrderGreaterThan(order: number): boolean {
    for (const step of this.steps.values()) {
      if (step.order > order) return true;
    }
    return false;
  }

  private emitStateChange(): void {
    this.callbacks.onStateChange?.(this.getReturnSummary());
  }
}
