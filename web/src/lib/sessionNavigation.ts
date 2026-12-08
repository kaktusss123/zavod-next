import type { ReadingStateStore } from "../stores/readingState.svelte.js";
import type { SessionStore } from "../stores/session.svelte.js";
import { isOperatorAuthHash } from "./authLink.js";
import {
  formatSessionHash,
  parseSessionHash,
  syncSessionHash,
} from "./sessionRoute.js";

/**
 * Owns browser hash/history navigation for active sessions and coordinates
 * pre-navigation reading-state capture so deliberate transitions create one
 * history entry while initial sync, technical updates, and back/forward never
 * duplicate entries.
 */
export class SessionNavigationController {
  private readonly session: SessionStore;
  private readonly readingState: ReadingStateStore;
  private ready = false;

  constructor(session: SessionStore, readingState: ReadingStateStore) {
    this.session = session;
    this.readingState = readingState;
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
    this.ready = true;
    this.syncEffect(
      this.session.activeNodeId,
      this.session.activeSessionId,
      this.session.subscriptionError === "not_found",
    );

    const handleLocationChange = (): void => {
      this.syncFromLocation();
    };

    window.addEventListener("popstate", handleLocationChange);
    window.addEventListener("hashchange", handleLocationChange);

    return () => {
      this.ready = false;
      window.removeEventListener("popstate", handleLocationChange);
      window.removeEventListener("hashchange", handleLocationChange);
    };
  }

  selectSession(nodeId: string, sessionId: string): void {
    const sameSession =
      this.session.activeNodeId === nodeId &&
      this.session.activeSessionId === sessionId;
    const nextHash = formatSessionHash(nodeId, sessionId);

    if (sameSession && window.location.hash === nextHash) {
      return;
    }

    if (!sameSession) {
      this.readingState.captureActive();
    }

    syncSessionHash(nodeId, sessionId, false, "push");

    if (!sameSession) {
      this.session.open(nodeId, sessionId);
    }
  }

  navigateToEmpty(): void {
    const hasActive = Boolean(
      this.session.activeNodeId || this.session.activeSessionId,
    );
    const hasRouteHash = parseSessionHash(window.location.hash) !== null;
    if (!hasActive && !hasRouteHash) {
      return;
    }

    if (hasActive) {
      this.readingState.captureActive();
    }

    syncSessionHash(null, null, false, "push");

    if (hasActive) {
      this.session.close();
    }
  }

  syncEffect(
    activeNodeId: string | null,
    activeSessionId: string | null,
    isNotFound: boolean,
  ): void {
    if (!this.ready || isOperatorAuthHash(window.location.hash)) return;
    syncSessionHash(activeNodeId, activeSessionId, isNotFound, "replace");
  }

  private syncFromLocation(): void {
    if (isOperatorAuthHash(window.location.hash)) {
      return;
    }
    const route = parseSessionHash(window.location.hash);
    if (route) {
      if (
        route.nodeId !== this.session.activeNodeId ||
        route.sessionId !== this.session.activeSessionId
      ) {
        this.readingState.captureActive();
        this.session.open(route.nodeId, route.sessionId);
      }
      return;
    }

    if (this.session.activeNodeId || this.session.activeSessionId) {
      this.readingState.captureActive();
      this.session.close();
    }
  }
}
