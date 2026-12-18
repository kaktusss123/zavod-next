import type { Schemas, SessionSummary } from "../gen/client.js";
import { sessionAddressKey } from "./sessionList.js";

export type NotificationEventKind = "waiting_input" | "error" | "turn_completed";

/** Per-kind enablement persisted in `NodeSettings.notificationEvents`. */
export type NotificationEvents = Schemas["NotificationEvents"];

/** Applied when node settings omit `notificationEvents` (matches the server default). */
export const DEFAULT_NOTIFICATION_EVENTS: Readonly<NotificationEvents> = {
  waitingInput: true,
  error: true,
  turnCompleted: false,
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

/**
 * Plays a gentle two-note sine chime via Web Audio API without external audio
 * assets. Silently no-ops if Web Audio is unavailable or blocked by autoplay policy.
 */
export function playSubtleNotificationChime(kind: NotificationEventKind): void {
  if (typeof window === "undefined") return;
  const AudioCtx =
    window.AudioContext ||
    (window as Window & { webkitAudioContext?: typeof AudioContext }).webkitAudioContext;
  if (!AudioCtx) return;
  try {
    const ctx = new AudioCtx();
    const now = ctx.currentTime;
    const freqs = kind === "error" ? [440, 349.23] : [587.33, 783.99];
    freqs.forEach((freq, idx) => {
      const osc = ctx.createOscillator();
      const gain = ctx.createGain();
      osc.type = "sine";
      osc.frequency.setValueAtTime(freq, now + idx * 0.11);
      gain.gain.setValueAtTime(0.0001, now + idx * 0.11);
      gain.gain.exponentialRampToValueAtTime(0.045, now + idx * 0.11 + 0.02);
      gain.gain.exponentialRampToValueAtTime(0.0001, now + idx * 0.11 + 0.18);
      osc.connect(gain);
      gain.connect(ctx.destination);
      osc.start(now + idx * 0.11);
      osc.stop(now + idx * 0.11 + 0.2);
    });
    setTimeout(() => {
      void ctx.close().catch(() => {});
    }, 500);
  } catch {
    // Ignore autoplay/audio device restrictions.
  }
}

/**
 * Tracks session status baselines and emits background alerts strictly on
 * transitions into amber (`waiting_input` / new pending dialog), red (`error`)
 * or a newly confirmed completed root turn (`result.turnId` change with
 * `result.status === "completed"`), skipping archived/snoozed sessions, kinds
 * disabled in `events`, and never firing on initial load. At most one alert
 * per session is emitted per evaluation, in priority order error, waiting,
 * turn completed.
 */
export class BackgroundNotificationTracker {
  private readonly baselines = new Map<string, SessionAlertBaseline>();

  evaluate(
    sessions: readonly SessionSummary[],
    options: {
      readonly enabled: boolean;
      readonly isDocumentHidden: boolean;
      readonly isSnoozed: (nodeId: string, sessionId: string) => boolean;
      readonly events?: Readonly<NotificationEvents>;
    },
  ): readonly BackgroundAlertEvent[] {
    const seen = new Set<string>();
    const alerts: BackgroundAlertEvent[] = [];
    const events = options.events ?? DEFAULT_NOTIFICATION_EVENTS;

    for (const s of sessions) {
      const key = sessionAddressKey(s.nodeId, s.id);
      seen.add(key);
      const pendingDialogs = s.pendingDialogsCount ?? 0;
      const prev = this.baselines.get(key);
      const resultTurnId = s.result?.turnId ?? null;
      this.baselines.set(key, {
        status: s.status,
        pendingDialogsCount: pendingDialogs,
        resultTurnId,
      });

      if (!prev || !options.enabled || !options.isDocumentHidden) {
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
    readonly sound: boolean;
    readonly onActivate?: (nodeId: string, sessionId: string) => void;
  },
): boolean {
  if (options.sound) {
    playSubtleNotificationChime(alert.kind);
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
