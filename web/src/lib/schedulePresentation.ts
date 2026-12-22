import type { Schemas } from "../gen/client.js";

type CardSchedule = Schemas["ScheduleSummary"];

function scheduleTime({ nextAt, dailyAt, zone }: CardSchedule, nowMs: number) {
  if (dailyAt) {
    const clock = dailyAt.length === 8 && dailyAt.endsWith(":00") ? dailyAt.slice(0, 5) : dailyAt;
    const local = new Intl.DateTimeFormat().resolvedOptions().timeZone;
    return "Ежедневно в " + clock + (zone && zone !== local ? " · " + zone : "");
  }
  if (!nextAt) return "";
  const at = new Date(nextAt);
  if (!Number.isFinite(at.getTime())) return "";
  const timeStyle = at.getSeconds() ? "medium" : "short";
  const today = new Date(nowMs);
  const tomorrow = new Date(nowMs);
  tomorrow.setDate(today.getDate() + 1);
  const day = at.toDateString() === today.toDateString() ? "Сегодня"
    : at.toDateString() === tomorrow.toDateString() ? "Завтра"
    : at.toLocaleDateString("ru-RU", {
        day: "numeric", month: "short",
        year: at.getFullYear() === today.getFullYear() ? undefined : "numeric",
      });
  return day + " в " + at.toLocaleTimeString("ru-RU", { timeStyle });
}

export function discussionTarget(url: string): {
  label: string;
  project: string;
  provider?: "github" | "gitlab";
} {
  const mr = url.match(/^https?:\/\/(.+?)\/(?:-\/)?merge_requests\/(\d+)$/);
  const pr = url.match(/^https?:\/\/(.+?)\/pull\/(\d+)$/);
  return mr ? { label: "MR !" + mr[2], project: mr[1], provider: "gitlab" }
    : pr ? { label: "PR #" + pr[2], project: pr[1], provider: "github" }
    : { label: url, project: "" };
}

const plural = new Intl.PluralRules("ru");

export function scheduleWaitText(rule: CardSchedule, nowMs = Date.now()): string {
  const when = scheduleTime(rule, nowMs);
  const parts: string[] = [];
  if (rule.automatic && rule.count === 1) parts.push("Автозапуск");
  switch (rule.kind) {
    case "review":
      if (rule.target?.startsWith("!") || rule.target?.startsWith("#")) {
        parts.push("Ждёт ответа в " + (rule.target[0] === "!" ? "MR " : "PR ") + rule.target);
      } else {
        parts.push("Ждёт ревью PR #" + rule.target);
      }
      if (when) parts.push("напомнить " + when.toLowerCase().replace(/^сегодня /, ""));
      break;
    case "review_check":
      parts.push("Проверка ревью PR #" + rule.target, when);
      break;
    default:
      parts.push(when || "Поручение");
  }
  if (rule.count > 1) {
    const extra = rule.count - 1;
    const form = plural.select(extra);
    parts.push("ещё " + extra + (form === "one" ? " поручение" : form === "few" ? " поручения" : " поручений"));
  }
  return parts.join(" · ");
}

export function scheduleCardText(rule: CardSchedule, wait = scheduleWaitText(rule)) {
  return rule.count > 1 && rule.automatic ? wait + " · Поручений с автозапуском агента — " + rule.automatic : wait;
}

export const scheduleStates = { active: "Включено", paused: "На паузе", completed: "Завершено", cancelled: "Отменено" };

export function isOpenSchedule(rule: Schemas["SessionSchedules"]["rules"][number]) {
  return rule.state === "active" || rule.state === "paused";
}

const outcomes: Record<string, string> = {
  work_running: "Поручение выполняется",
  work_failed: "Ошибка поручения",
  work_completed: "Агент завершил ход",
  work_blocked: "Поручение не запущено",
  work_uncertain: "Проверьте доставку поручения",
  reviewed: "Ревью получено",
  missing: "Нет ревью текущей версии",
  reminder: "Напоминание",
  unavailable: "Сбой проверки",
  changed: "Новая версия",
  unchanged: "К сроку изменений нет",
};

export function scheduleLabel(signal: string, compact = false): string {
  if (compact && signal === "missing") return "Нет ревью";
  if (compact && signal === "unchanged") return "Без изменений";
  return outcomes[signal] ?? "Сигнал поручения";
}

export function isScheduleFailure(signal?: string): boolean {
  return signal === "unavailable" ||
    signal === "work_failed" || signal === "work_uncertain" || signal === "work_blocked";
}

export const reasons: Readonly<Record<string, string>> = {
  history_missing: "исполнитель не нашёл прежнюю историю. Новый разговор не создан",
  revoked: "разрешение отозвано", busy: "сессия занята",
  dialog: "ожидается ответ", queue: "есть очередь", paused: "сессия остановлена",
  uncertain: "нужно сверить доставку", unavailable: "источник недоступен",
  session_changed: "изменились история, проекты или настройки разговора. Поставьте поручение заново",
  before_intake: "команда не принята",
  pi_turn_failed: "сбой ответа модели", pi_turn_stopped: "достигнут предел ответа",
  pi_command_rejected: "Pi отклонил команду",
  process_restarted: "процесс перезапущен", launch_unavailable: "исполнитель недоступен",
  launch_superseded: "запуск остановлен", queue_paused: "очередь на паузе",
  schedule_interrupted: "сбой до передачи команды", write_not_authorized: "передача отменена",
  forbidden: "проверьте разрешение и настройки исполнителя",
};

export function executionText(run: NonNullable<Schemas["SessionSchedules"]["results"][number]["execution"]>) {
  const phase = pending.has(run.status) ? "running" : run.status === "interrupted" ? "uncertain" : run.status;
  const label = scheduleLabel("work_" + phase);
  const reason = run.reason && (reasons[run.reason] ?? run.reason);
  return [label, reason].filter(Boolean).join(" · ");
}

export function formatTime(iso: string, timeZone?: string) {
  try {
    return new Date(iso).toLocaleString("ru-RU", {
      timeZone, dateStyle: "medium", timeStyle: "medium",
    });
  } catch {
    // The node may have newer time zone data than the browser.
    return iso;
  }
}

export function scheduleTurnLabel(_text?: string) {
  return "Поручение в этом разговоре";
}

const pending = new Set(["preparing", "dispatching", "delivered"]);

export function pendingExecution(result: Schemas["SessionSchedules"]["results"][number]) {
  return pending.has(result.execution?.status ?? "");
}
