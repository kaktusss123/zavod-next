import type { SessionSummary } from "../gen/client.js";
import { sessionAddressKey } from "./sessionList.js";

export type NotificationEventKind = "waiting_input" | "error";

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
 * transitions into amber (`waiting_input` / new pending dialog) or red (`error`),
 * skipping archived/snoozed sessions and never firing on initial load.
 */
export class BackgroundNotificationTracker {
  private readonly baselines = new Map<string, SessionAlertBaseline>();

  evaluate(
    sessions: readonly SessionSummary[],
    options: {
      readonly enabled: boolean;
      readonly isDocumentHidden: boolean;
      readonly isSnoozed: (nodeId: string, sessionId: string) => boolean;
    },
  ): readonly BackgroundAlertEvent[] {
    const seen = new Set<string>();
    const alerts: BackgroundAlertEvent[] = [];

    for (const s of sessions) {
      const key = sessionAddressKey(s.nodeId, s.id);
      seen.add(key);
      const pendingDialogs = s.pendingDialogsCount ?? 0;
      const prev = this.baselines.get(key);
      this.baselines.set(key, {
        status: s.status,
        pendingDialogsCount: pendingDialogs,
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

      if (enteredError) {
        alerts.push({
          nodeId: s.nodeId,
          sessionId: s.id,
          title,
          kind: "error",
          body: "Ошибка в задаче — требуется проверка",
        });
      } else if (enteredWaiting) {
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
