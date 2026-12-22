import type { SessionSummary } from "../gen/client.js";
import { sessionAddressKey } from "./sessionList.js";

export type NotificationEventKind =
  | "waiting_input"
  | "error"
  | "turn_completed"
  | "snooze_woken";

export type NotificationScope = "background" | "background_or_inactive";

/** Per-kind enablement persisted in browser-local preferences. */
export interface NotificationEvents {
  readonly waitingInput: boolean;
  readonly error: boolean;
  readonly turnCompleted: boolean;
  readonly snoozeWoken: boolean;
}

/** Applied when browser notification events are unset or reset. */
export const DEFAULT_NOTIFICATION_EVENTS: Readonly<NotificationEvents> = {
  waitingInput: true,
  error: true,
  turnCompleted: false,
  snoozeWoken: true,
};

export interface BackgroundAlertEvent {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly title: string;
  readonly kind: NotificationEventKind;
  readonly body: string;
}

interface SessionAlertBaseline {
  readonly status: SessionSummary["status"];
  readonly pendingDialogsCount: number;
  readonly resultTurnId: string | null;
  readonly wokenAt: number | null;
}

export function getBrowserNotificationPermission(): NotificationPermission | "unsupported" {
  if (typeof window === "undefined" || typeof Notification === "undefined") {
    return "unsupported";
  }
  return Notification.permission;
}

export async function requestBrowserNotificationPermission(): Promise<
  NotificationPermission | "unsupported"
> {
  if (typeof window === "undefined" || typeof Notification === "undefined") {
    return "unsupported";
  }
  try {
    return await Notification.requestPermission();
  } catch {
    return Notification.permission;
  }
}

export function isPageInBackground(
  doc: Pick<Document, "hidden" | "hasFocus"> | null =
    typeof document !== "undefined" ? document : null,
): boolean {
  if (!doc) return false;
  return doc.hidden || (typeof doc.hasFocus === "function" && !doc.hasFocus());
}

const CHIME_PEAK_GAIN = 0.14;
const AUDIO_RESUME_TIMEOUT_MS = 300;

let sharedAudioCtx: AudioContext | null = null;

function getAudioContextConstructor(): typeof AudioContext | undefined {
  if (typeof window === "undefined") return undefined;
  return (
    window.AudioContext ||
    (window as Window & { webkitAudioContext?: typeof AudioContext })
      .webkitAudioContext
  );
}

function getOrCreateAudioContext(): AudioContext | null {
  const AudioCtx = getAudioContextConstructor();
  if (!AudioCtx) return null;
  if (sharedAudioCtx && sharedAudioCtx.state !== "closed") {
    return sharedAudioCtx;
  }
  try {
    sharedAudioCtx = new AudioCtx();
    return sharedAudioCtx;
  } catch {
    return null;
  }
}

/**
 * Warms up the shared AudioContext during a user gesture so subsequent
 * background chimes are not blocked in a suspended state by autoplay policy.
 */
export function primeNotificationAudio(): void {
  const ctx = getOrCreateAudioContext();
  if (!ctx || ctx.state === "running") return;
  try {
    void ctx.resume().catch(() => {});
  } catch {
    // Ignore autoplay/audio device restrictions.
  }
}

/**
 * Registers capture-phase user-gesture listeners to unlock the shared
 * AudioContext once, automatically cleaning up as soon as it reaches "running".
 */
export function installNotificationAudioUnlock(): () => void {
  if (typeof window === "undefined" || !getAudioContextConstructor()) {
    return () => {};
  }
  if (sharedAudioCtx?.state === "running") {
    return () => {};
  }

  let disposed = false;
  const cleanup = () => {
    if (disposed) return;
    disposed = true;
    window.removeEventListener("pointerdown", handleGesture, true);
    window.removeEventListener("keydown", handleGesture, true);
  };

  const handleGesture = () => {
    const ctx = getOrCreateAudioContext();
    if (!ctx) {
      cleanup();
      return;
    }
    if (ctx.state === "running") {
      cleanup();
      return;
    }
    try {
      void ctx
        .resume()
        .then(() => {
          if (ctx.state === "running") {
            cleanup();
          }
        })
        .catch(() => {});
    } catch {
      // Keep listeners armed for a subsequent gesture.
    }
  };

  window.addEventListener("pointerdown", handleGesture, {
    capture: true,
    passive: true,
  });
  window.addEventListener("keydown", handleGesture, {
    capture: true,
    passive: true,
  });
  return cleanup;
}

/** Resets the cached AudioContext between unit tests. */
export function resetNotificationAudioForTests(): void {
  const ctx = sharedAudioCtx;
  sharedAudioCtx = null;
  if (ctx && ctx.state !== "closed") {
    try {
      void ctx.close().catch(() => {});
    } catch {
      // Ignore close errors in test mocks.
    }
  }
}

function scheduleNotificationChime(
  ctx: AudioContext,
  kind: NotificationEventKind,
): boolean {
  try {
    const now = ctx.currentTime;
    const freqs = kind === "error" ? [440, 349.23] : [587.33, 783.99];
    freqs.forEach((freq, idx) => {
      const start = now + idx * 0.12;
      const osc = ctx.createOscillator();
      const gain = ctx.createGain();
      osc.type = "sine";
      osc.frequency.setValueAtTime(freq, start);
      gain.gain.setValueAtTime(0.0001, start);
      gain.gain.exponentialRampToValueAtTime(CHIME_PEAK_GAIN, start + 0.015);
      gain.gain.exponentialRampToValueAtTime(0.0001, start + 0.24);
      osc.connect(gain);
      gain.connect(ctx.destination);
      osc.onended = () => {
        try {
          osc.disconnect();
          gain.disconnect();
        } catch {
          // Ignore teardown errors on closed contexts.
        }
      };
      osc.start(start);
      osc.stop(start + 0.26);
    });
    return true;
  } catch {
    return false;
  }
}

function isAudioContextRunning(ctx: AudioContext): boolean {
  return ctx.state === "running";
}

/**
 * Plays a gentle two-note sine chime via a shared Web Audio API context without
 * external audio assets. Resolves to true when scheduled on a running context,
 * or false if Web Audio is unavailable or blocked by autoplay policy.
 */
export async function playSubtleNotificationChime(
  kind: NotificationEventKind,
): Promise<boolean> {
  const ctx = getOrCreateAudioContext();
  if (!ctx) return false;

  if (isAudioContextRunning(ctx)) {
    return scheduleNotificationChime(ctx, kind);
  }

  let timer: ReturnType<typeof setTimeout> | null = null;
  try {
    await Promise.race([
      ctx.resume().catch(() => {}),
      new Promise<void>((resolve) => {
        timer = setTimeout(resolve, AUDIO_RESUME_TIMEOUT_MS);
      }),
    ]);
  } catch {
    return false;
  } finally {
    if (timer !== null) {
      clearTimeout(timer);
    }
  }

  if (!isAudioContextRunning(ctx)) {
    return false;
  }
  return scheduleNotificationChime(ctx, kind);
}

/**
 * Tracks session status baselines and emits alerts strictly on transitions into
 * amber (`waiting_input` / new pending dialog), red (`error`), newly woken
 * snooze reminder (`wokenEntries` timestamp change), or a newly confirmed
 * completed root turn (`result.turnId` change with `result.status === "completed"`),
 * skipping archived/snoozed sessions, kinds disabled in `events`, and never
 * firing on initial load. At most one alert per session is emitted per
 * evaluation, in priority order error, waiting, snooze woken, turn completed.
 */
export class BackgroundNotificationTracker {
  private readonly baselines = new Map<string, SessionAlertBaseline>();

  evaluate(
    sessions: readonly SessionSummary[],
    options: {
      readonly enabled: boolean;
      readonly isBackground: boolean;
      readonly scope?: NotificationScope;
      readonly activeSessionKey?: string | null;
      readonly isSnoozed: (nodeId: string, sessionId: string) => boolean;
      readonly events?: Readonly<Partial<NotificationEvents>>;
      readonly wokenEntries?: Readonly<Record<string, number>>;
    },
  ): readonly BackgroundAlertEvent[] {
    const seen = new Set<string>();
    const alerts: BackgroundAlertEvent[] = [];
    const events: NotificationEvents = {
      waitingInput:
        options.events?.waitingInput ?? DEFAULT_NOTIFICATION_EVENTS.waitingInput,
      error: options.events?.error ?? DEFAULT_NOTIFICATION_EVENTS.error,
      turnCompleted:
        options.events?.turnCompleted ?? DEFAULT_NOTIFICATION_EVENTS.turnCompleted,
      snoozeWoken:
        options.events?.snoozeWoken ?? DEFAULT_NOTIFICATION_EVENTS.snoozeWoken,
    };
    const scope: NotificationScope = options.scope ?? "background";

    for (const s of sessions) {
      const key = sessionAddressKey(s.nodeId, s.id);
      seen.add(key);
      const pendingDialogs = s.pendingDialogsCount ?? 0;
      const prev = this.baselines.get(key);
      const resultTurnId = s.result?.turnId ?? null;
      const rawWoken = options.wokenEntries?.[key];
      const wokenAt = typeof rawWoken === "number" && Number.isFinite(rawWoken) ? rawWoken : null;
      this.baselines.set(key, {
        status: s.status,
        pendingDialogsCount: pendingDialogs,
        resultTurnId,
        wokenAt,
      });

      if (!prev || !options.enabled) {
        continue;
      }
      const scopeEligible =
        scope === "background_or_inactive"
          ? options.isBackground || key !== options.activeSessionKey
          : options.isBackground;
      if (!scopeEligible) {
        continue;
      }
      if (s.archivedAt || options.isSnoozed(s.nodeId, s.id)) {
        continue;
      }

      const title = s.title?.trim() || s.id;
      const enteredError = s.status === "error" && prev.status !== "error";
      const wasWaiting =
        prev.status === "waiting_input" || prev.pendingDialogsCount > 0;
      const isWaiting = s.status === "waiting_input" || pendingDialogs > 0;
      const enteredWaiting =
        isWaiting &&
        (!wasWaiting || pendingDialogs > prev.pendingDialogsCount);
      const enteredSnoozeWoken = wokenAt !== null && wokenAt !== prev.wokenAt;
      const turnCompleted =
        s.result?.status === "completed" &&
        resultTurnId !== null &&
        resultTurnId !== prev.resultTurnId;

      if (enteredError && events.error) {
        alerts.push({
          nodeId: s.nodeId,
          sessionId: s.id,
          title,
          kind: "error",
          body: "Ошибка в задаче — требуется проверка",
        });
      } else if (enteredWaiting && events.waitingInput) {
        alerts.push({
          nodeId: s.nodeId,
          sessionId: s.id,
          title,
          kind: "waiting_input",
          body:
            pendingDialogs > 0
              ? "Агент ждёт разрешения или ответа"
              : "Агент ждёт вашего ввода",
        });
      } else if (enteredSnoozeWoken && events.snoozeWoken) {
        alerts.push({
          nodeId: s.nodeId,
          sessionId: s.id,
          title,
          kind: "snooze_woken",
          body: "Сработало напоминание по отложенной задаче",
        });
      } else if (turnCompleted && events.turnCompleted) {
        alerts.push({
          nodeId: s.nodeId,
          sessionId: s.id,
          title,
          kind: "turn_completed",
          body: "Агент завершил ход",
        });
      }
    }

    for (const key of this.baselines.keys()) {
      if (!seen.has(key)) {
        this.baselines.delete(key);
      }
    }

    return alerts;
  }
}

export function dispatchBrowserNotification(
  alert: BackgroundAlertEvent,
  options: {
    readonly notify?: boolean;
    readonly sound: boolean;
    readonly onActivate?: (nodeId: string, sessionId: string) => void;
  },
): boolean {
  if (options.sound) {
    void playSubtleNotificationChime(alert.kind);
  }
  if (options.notify === false) {
    return false;
  }
  if (
    typeof window === "undefined" ||
    typeof Notification === "undefined" ||
    Notification.permission !== "granted"
  ) {
    return false;
  }
  try {
    const notif = new Notification(alert.title, {
      body: alert.body,
      tag: `zavod:${alert.nodeId}:${alert.sessionId}`,
    });
    notif.onclick = () => {
      window.focus();
      options.onActivate?.(alert.nodeId, alert.sessionId);
      notif.close();
    };
    return true;
  } catch {
    return false;
  }
}
