import type { Session } from "../gen/client.js";
import { ApiError, type ZavodApi } from "./api.js";
import type { SessionCommandRecoveryLedger } from "./sessionCommandRecoveryLedger.svelte.js";
import { sessionAddressKey } from "./sessionList.js";

export type StopPhase =
  | "idle"
  | "requesting"
  | "requested"
  | "completed"
  | "uncertain"
  | "failed";

export type RestartPhase = "idle" | "requesting" | "uncertain" | "failed";

export interface StopOpState {
  phase: StopPhase;
  error: string | null;
  fromStorage: boolean;
  reconciledStatus: Session["status"] | null;
  attemptId: number;
}

export interface RestartOpState {
  phase: RestartPhase;
  error: string | null;
  fromStorage: boolean;
  reconciledOnce: boolean;
  attemptId: number;
}

export interface SessionControlState {
  stop: StopOpState;
  restart: RestartOpState;
}

const SESSION_STATUS_LABELS: Readonly<Record<Session["status"], string>> = {
  idle: "свободна",
  running: "выполняет ход",
  stopping: "останавливается",
  waiting_input: "ждёт ответа",
  interrupted: "прервана",
  error: "в состоянии ошибки",
};

export const STOP_UNCERTAIN_ERROR =
  "Нет подтверждения остановки — задержавшаяся команда всё ещё может остановить текущий или следующий ход. Автоповтор не выполняется.";

export const STOP_RECOVERED_UNCERTAIN_ERROR =
  "После перезагрузки осталась неподтверждённая остановка — задержавшаяся команда всё ещё может остановить текущий или следующий ход. Автоповтор не выполняется.";

export const RESTART_UNCERTAIN_ERROR =
  "Связь оборвалась до подтверждения перезапуска процесса сессии. Команда могла задержаться и при получении владельцем всё ещё способна перезапустить текущий процесс. Автоматический повтор не выполняется.";

export const RESTART_RECOVERED_UNCERTAIN_ERROR =
  "После перезагрузки осталась неподтверждённая команда перезапуска процесса сессии. Она могла задержаться и при получении владельцем всё ещё способна перезапустить текущий процесс. Автоматический повтор не выполняется.";

function buildStopReconciledMessage(status: Session["status"]): string {
  return `После сверки сессия ${SESSION_STATUS_LABELS[status]}. Задержавшаяся остановка всё ещё может дойти и прервать работу.`;
}

function buildRestartReconciledMessage(): string {
  return "Состояние сессии сверено, но задержавшаяся команда перезапуска всё ещё может дойти до владельца и перезапустить текущий процесс.";
}

function isUncertainControlError(error: unknown): boolean {
  if (!(error instanceof ApiError)) return true;
  return (
    error.isUncertain ||
    error.status === 0 ||
    error.status === 408 ||
    error.status >= 500 ||
    error.code === "internal_error"
  );
}

function formatStopError(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.isForbidden) {
      return "Не удалось остановить процесс сессии. Операция отклонена проверкой на машине.";
    }
    if (error.isNodeOffline) {
      return "Не удалось остановить процесс сессии. Машина не в сети.";
    }
    if (error.code === "unauthorized") {
      return "Не удалось остановить процесс сессии. Нужна авторизация.";
    }
    if (error.isNotFound) {
      return "Не удалось остановить процесс сессии. Сессия не найдена.";
    }
    if (isUncertainControlError(error)) {
      return STOP_UNCERTAIN_ERROR;
    }
  }
  return "Не удалось остановить процесс сессии. Повторите попытку.";
}

function formatRestartError(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.isForbidden) {
      return "Не удалось перезапустить процесс сессии. Операция отклонена проверкой на машине.";
    }
    if (error.isNodeOffline) {
      return "Не удалось перезапустить процесс сессии. Машина не в сети.";
    }
    if (error.code === "unauthorized") {
      return "Не удалось перезапустить процесс сессии. Нужна авторизация.";
    }
    if (error.isNotFound) {
      return "Не удалось перезапустить процесс сессии. Сессия не найдена.";
    }
    if (isUncertainControlError(error)) {
      return RESTART_UNCERTAIN_ERROR;
    }
    if (error.message) {
      return error.message;
    }
  }
  return "Не удалось перезапустить процесс сессии. Повторите попытку.";
}

function emptyStopState(): StopOpState {
  return {
    phase: "idle",
    error: null,
    fromStorage: false,
    reconciledStatus: null,
    attemptId: 0,
  };
}

function emptyRestartState(): RestartOpState {
  return {
    phase: "idle",
    error: null,
    fromStorage: false,
    reconciledOnce: false,
    attemptId: 0,
  };
}

const IDLE_STOP: Readonly<StopOpState> = Object.freeze(emptyStopState());
const IDLE_RESTART: Readonly<RestartOpState> = Object.freeze(emptyRestartState());

/**
 * Narrow address-scoped owner for unkeyed session-control operations (`stop`
 * and `restart`) and per-address `restartEpoch` fencing.
 *
 * State survives navigation (`A -> B -> A`), subscription switches, and page
 * reload (via minimal non-private records in `SessionCommandRecoveryLedger`)
 * without duplicating authoritative server state in `SessionStore`.
 */
export class SessionControlOps {
  bySession = $state<Record<string, SessionControlState>>({});

  private readonly api?: ZavodApi;
  private readonly ledger: SessionCommandRecoveryLedger | null;
  private readonly onSessionRestarted?: (nodeId: string, sessionId: string) => void;
  private readonly restartEpochs: Record<string, number> = Object.create(null);
  private readonly generations: Record<string, number> = Object.create(null);
  private readonly stopSawInactive: Record<string, boolean> = Object.create(null);
  private nextAttemptId = 0;

  constructor(options?: {
    readonly api?: ZavodApi;
    readonly ledger?: SessionCommandRecoveryLedger | null;
    readonly onSessionRestarted?: (nodeId: string, sessionId: string) => void;
  }) {
    this.api = options?.api;
    this.ledger = options?.ledger ?? null;
    this.onSessionRestarted = options?.onSessionRestarted;
    this.hydrateFromLedger();
  }

  getStopState(
    nodeId: string | null | undefined,
    sessionId: string | null | undefined,
  ): Readonly<StopOpState> {
    if (!nodeId || !sessionId) return IDLE_STOP;
    return this.bySession[sessionAddressKey(nodeId, sessionId)]?.stop ?? IDLE_STOP;
  }

  getRestartState(
    nodeId: string | null | undefined,
    sessionId: string | null | undefined,
  ): Readonly<RestartOpState> {
    if (!nodeId || !sessionId) return IDLE_RESTART;
    return (
      this.bySession[sessionAddressKey(nodeId, sessionId)]?.restart ?? IDLE_RESTART
    );
  }

  getRestartEpoch(nodeId: string, sessionId: string): number {
    return this.restartEpochs[sessionAddressKey(nodeId, sessionId)] ?? 0;
  }

  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    this.ledger?.clearSessions(nodeId, removedIds);
    for (const sessionId of removedIds) {
      const key = sessionAddressKey(nodeId, sessionId);
      this.generations[key] = (this.generations[key] ?? 0) + 1;
      delete this.bySession[key];
      delete this.restartEpochs[key];
      delete this.stopSawInactive[key];
    }
  }

  dismissStop(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const entry = this.bySession[key];
    if (!entry || entry.stop.phase === "requesting") return;
    delete this.stopSawInactive[key];
    this.ledger?.removeUnkeyed("session_stop", nodeId, sessionId);
    entry.stop = emptyStopState();
    this.pruneIfIdle(key);
  }

  dismissRestart(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const entry = this.bySession[key];
    if (!entry || entry.restart.phase === "requesting") return;
    this.ledger?.removeUnkeyed("session_restart", nodeId, sessionId);
    entry.restart = emptyRestartState();
    this.pruneIfIdle(key);
  }

  async stop(
    nodeId: string,
    sessionId: string,
    readLiveSession: () => {
      readonly status: Session["status"] | null;
      readonly confirmedStop: boolean;
    },
  ): Promise<void> {
    if (!this.api) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.bySession[key]?.stop;
    const liveBefore = readLiveSession();
    if (
      current?.phase === "requesting" ||
      current?.phase === "requested" ||
      current?.phase === "uncertain" ||
      liveBefore.status === "stopping"
    ) {
      return;
    }

    const gen = this.generations[key] ?? 0;
    const attemptId = ++this.nextAttemptId;
    this.stopSawInactive[key] = false;
    const entry = this.ensureEntry(key);
    entry.stop = {
      phase: "requesting",
      error: null,
      fromStorage: false,
      reconciledStatus: null,
      attemptId,
    };

    // Persist temporary ambiguity marker BEFORE sending the unkeyed HTTP command.
    this.ledger?.upsert({
      version: 1,
      kind: "session_stop",
      nodeId,
      sessionId,
      status: "pending",
    });

    const isCurrentAttempt = (): boolean => {
      if ((this.generations[key] ?? 0) !== gen) return false;
      const live = this.bySession[key]?.stop;
      return Boolean(live && live.attemptId === attemptId && live.phase === "requesting");
    };

    try {
      await this.api.stopSession(nodeId, sessionId);
      if (!isCurrentAttempt()) return;
      const sawInactive = Boolean(this.stopSawInactive[key]);
      delete this.stopSawInactive[key];
      const live = readLiveSession();
      this.ledger?.removeUnkeyed("session_stop", nodeId, sessionId);
      const stop = this.bySession[key].stop;
      if (live.status === "interrupted" && live.confirmedStop) {
        stop.phase = "completed";
        stop.error = null;
      } else if (
        live.status === "stopping" ||
        ((live.status === "running" || live.status === "waiting_input") &&
          !sawInactive)
      ) {
        stop.phase = "requested";
        stop.error = null;
      } else {
        stop.phase = "idle";
        stop.error = null;
        this.pruneIfIdle(key);
      }
    } catch (error) {
      if (!isCurrentAttempt()) return;
      delete this.stopSawInactive[key];
      const uncertain = isUncertainControlError(error);
      const stop = this.bySession[key].stop;
      if (uncertain) {
        stop.phase = "uncertain";
        stop.error = STOP_UNCERTAIN_ERROR;
        stop.reconciledStatus = null;
        this.ledger?.upsert({
          version: 1,
          kind: "session_stop",
          nodeId,
          sessionId,
          status: "uncertain",
        });
      } else {
        stop.phase = "failed";
        stop.error = formatStopError(error);
        this.ledger?.removeUnkeyed("session_stop", nodeId, sessionId);
      }
    }
  }

  async restart(nodeId: string, sessionId: string): Promise<void> {
    if (!this.api) return;
    const key = sessionAddressKey(nodeId, sessionId);
    const current = this.bySession[key]?.restart;
    if (current?.phase === "requesting" || current?.phase === "uncertain") {
      return;
    }

    const gen = this.generations[key] ?? 0;
    const attemptId = ++this.nextAttemptId;
    const entry = this.ensureEntry(key);
    entry.restart = {
      phase: "requesting",
      error: null,
      fromStorage: false,
      reconciledOnce: false,
      attemptId,
    };

    this.ledger?.upsert({
      version: 1,
      kind: "session_restart",
      nodeId,
      sessionId,
      status: "pending",
    });

    const isCurrentAttempt = (): boolean => {
      if ((this.generations[key] ?? 0) !== gen) return false;
      const live = this.bySession[key]?.restart;
      return Boolean(
        live && live.attemptId === attemptId && live.phase === "requesting",
      );
    };

    try {
      await this.api.restartSession(nodeId, sessionId);
      if (!isCurrentAttempt()) return;
      this.restartEpochs[key] = (this.restartEpochs[key] ?? 0) + 1;
      this.ledger?.removeUnkeyed("session_restart", nodeId, sessionId);
      this.bySession[key].restart = emptyRestartState();
      this.pruneIfIdle(key);
      this.onSessionRestarted?.(nodeId, sessionId);
    } catch (error) {
      if (!isCurrentAttempt()) return;
      const uncertain = isUncertainControlError(error);
      const restart = this.bySession[key].restart;
      if (uncertain) {
        restart.phase = "uncertain";
        restart.error = RESTART_UNCERTAIN_ERROR;
        restart.reconciledOnce = false;
        this.ledger?.upsert({
          version: 1,
          kind: "session_restart",
          nodeId,
          sessionId,
          status: "uncertain",
        });
      } else {
        restart.phase = "failed";
        restart.error = formatRestartError(error);
        this.ledger?.removeUnkeyed("session_restart", nodeId, sessionId);
      }
    }
  }

  syncFromSession(
    nodeId: string,
    sessionId: string,
    nextSession: Session,
    fromSnapshot: boolean,
    isConfirmedStop: boolean,
  ): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const entry = this.bySession[key];
    if (!entry) return;

    this.syncStop(key, entry.stop, nextSession, fromSnapshot, isConfirmedStop);
    if (fromSnapshot && entry.restart.phase === "uncertain") {
      entry.restart.reconciledOnce = true;
      entry.restart.error = buildRestartReconciledMessage();
    }
    this.pruneIfIdle(key);
  }

  private syncStop(
    key: string,
    stop: StopOpState,
    nextSession: Session,
    fromSnapshot: boolean,
    isConfirmedStop: boolean,
  ): void {
    const status = nextSession.status;

    // In-flight HTTP request: wait for the HTTP outcome instead of attributing
    // unkeyed WS transitions (which may come from another client) to this request.
    if (stop.phase === "requesting") {
      if (status !== "running" && status !== "waiting_input") {
        this.stopSawInactive[key] = true;
      }
      return;
    }

    // Uncertain (dropped or recovered): without command correlation, never clear
    // uncertainty or its ledger entry on WS events/snapshots; report owner status
    // separately until the user explicitly dismisses the check.
    if (stop.phase === "uncertain") {
      if (fromSnapshot || stop.reconciledStatus !== null) {
        stop.reconciledStatus = status;
        stop.error = buildStopReconciledMessage(status);
      }
      return;
    }

    // HTTP 200 confirmed: wait for owner interruption, or clear if work ended/resumed.
    if (stop.phase === "requested") {
      if (status === "stopping") return;
      if (status === "interrupted" && isConfirmedStop) {
        stop.phase = "completed";
        stop.error = null;
        return;
      }
      if (
        status === "idle" ||
        status === "error" ||
        status === "interrupted" ||
        fromSnapshot
      ) {
        stop.phase = "idle";
        stop.error = null;
      }
      return;
    }

    if (
      (stop.phase === "completed" || stop.phase === "failed") &&
      (status === "running" || status === "waiting_input" || status === "stopping")
    ) {
      stop.phase = "idle";
      stop.error = null;
      stop.reconciledStatus = null;
    }
  }

  private hydrateFromLedger(): void {
    if (!this.ledger) return;
    for (const rec of this.ledger.getByKind("session_stop")) {
      const key = sessionAddressKey(rec.nodeId, rec.sessionId);
      const entry = this.ensureEntry(key);
      entry.stop = {
        phase: "uncertain",
        error: STOP_RECOVERED_UNCERTAIN_ERROR,
        fromStorage: true,
        reconciledStatus: null,
        attemptId: ++this.nextAttemptId,
      };
    }
    for (const rec of this.ledger.getByKind("session_restart")) {
      const key = sessionAddressKey(rec.nodeId, rec.sessionId);
      const entry = this.ensureEntry(key);
      entry.restart = {
        phase: "uncertain",
        error: RESTART_RECOVERED_UNCERTAIN_ERROR,
        fromStorage: true,
        reconciledOnce: false,
        attemptId: ++this.nextAttemptId,
      };
    }
  }

  private ensureEntry(key: string): SessionControlState {
    if (!this.bySession[key]) {
      this.bySession[key] = {
        stop: emptyStopState(),
        restart: emptyRestartState(),
      };
    }
    return this.bySession[key];
  }

  private pruneIfIdle(key: string): void {
    const entry = this.bySession[key];
    if (!entry) return;
    if (
      entry.stop.phase === "idle" &&
      entry.stop.error === null &&
      entry.restart.phase === "idle" &&
      entry.restart.error === null
    ) {
      delete this.bySession[key];
    }
  }
}
