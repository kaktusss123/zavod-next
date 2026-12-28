import type { Capabilities, NodeInfo, Schemas, Session, SessionSummary } from "../gen/client.js";
import { formatExecutorLabel } from "./executionSettings.js";
import { formatSafeDeliveryReason } from "./deliveryPresentation.js";
import { launchProblem } from "./harnessAvailability.js";

export const DEFAULT_DISCUSSION_CONDITION =
  "PR/MR approvals, substantive review comments, change requests, or technical questions (from humans or review bots) that need a decision, response, or merge action. Ignore CI/build status reports, automated noise without actionable findings, and empty non-approval acknowledgments like LGTM or will check later.";

const DEFAULT_DISCUSSION_CONDITIONS = new Set([
  "Substantive human review comments, change requests, or technical questions that need a decision or response. Ignore bots, CI status reports, and empty acknowledgments like LGTM or will check later.",
  "Substantive review comments, change requests, or technical questions (from humans or review bots) that need a decision or response. Ignore CI/build status reports, automated noise without actionable findings, and empty acknowledgments like LGTM or will check later.",
  DEFAULT_DISCUSSION_CONDITION,
]);

export function isDefaultDiscussionCondition(raw?: string | null): boolean {
  const trimmed = raw?.trim() ?? "";
  return trimmed === "" || DEFAULT_DISCUSSION_CONDITIONS.has(trimmed);
}

export function resolveSessionModelLabel(
  capabilities: readonly Capabilities[] | undefined,
  harness?: string | null,
  modelId?: string | null,
): string {
  const cleanHarness = harness?.trim() ?? "";
  const cleanModel = modelId?.trim() ?? "";
  const cap = cleanHarness
    ? capabilities?.find((entry) => entry.harness === cleanHarness)
    : undefined;
  if (cleanModel) {
    const found = cap?.models.find((entry) => entry.id === cleanModel);
    if (found?.displayName?.trim()) return found.displayName.trim();
    return cleanModel;
  }
  if (cap?.defaultModelId) {
    const def = cap.models.find((entry) => entry.id === cap.defaultModelId);
    if (def?.displayName?.trim()) return def.displayName.trim();
    return cap.defaultModelId;
  }
  return cleanHarness ? formatExecutorLabel(cleanHarness) : "";
}

export type DiscussionFilterModel =
  | { readonly kind: "custom"; readonly label: string; readonly available: true }
  | {
      readonly kind: "custom_unavailable";
      readonly label: string;
      readonly available: false;
      readonly reason?: string;
    }
  | { readonly kind: "chat"; readonly label: string; readonly available: true }
  | { readonly kind: "unknown" };

export interface ResolveDiscussionFilterModelInput {
  readonly node?: Pick<NodeInfo, "capabilities" | "state" | "supportsNodeSettings"> | null;
  readonly triggerModel?: Schemas["TriggerModel"] | null;
  readonly settingsLoaded?: boolean;
  readonly sessionHarness?: Session["harness"] | null;
  readonly sessionModelId?: Session["modelId"] | null;
}

export function resolveDiscussionFilterModel(
  input: ResolveDiscussionFilterModelInput,
): DiscussionFilterModel {
  const { node, triggerModel, settingsLoaded = true, sessionHarness, sessionModelId } = input;
  if (node && node.supportsNodeSettings === false) {
    return { kind: "unknown" };
  }
  if (!settingsLoaded) {
    return { kind: "unknown" };
  }
  const tmHarness = triggerModel?.harness?.trim() ?? "";
  const tmModelId = triggerModel?.modelId?.trim() ?? "";
  if (tmHarness && tmModelId) {
    const cap = node?.capabilities?.find((entry) => entry.harness === tmHarness);
    const model = cap?.models.find((entry) => entry.id === tmModelId);
    const baseLabel = model?.displayName?.trim() || tmModelId;
    const thinking = triggerModel?.thinkingLevel?.trim() ?? "";
    const label = thinking ? `${baseLabel} ${thinking}` : baseLabel;
    if (node && node.state !== "offline") {
      if (!cap) {
        return {
          kind: "custom_unavailable",
          label,
          available: false,
          reason: `Среда «${formatExecutorLabel(tmHarness)}» не найдена на узле`,
        };
      }
      const problem = launchProblem(cap);
      if (problem) {
        return {
          kind: "custom_unavailable",
          label,
          available: false,
          reason: problem,
        };
      }
      if (cap.models.length > 0 && !model) {
        return {
          kind: "custom_unavailable",
          label,
          available: false,
          reason: `Модель «${tmModelId}» отсутствует в каталоге «${formatExecutorLabel(tmHarness)}»`,
        };
      }
    }
    return { kind: "custom", label, available: true };
  }
  const chatLabel = resolveSessionModelLabel(
    node?.capabilities,
    sessionHarness,
    sessionModelId,
  );
  if (!chatLabel) {
    return { kind: "unknown" };
  }
  return { kind: "chat", label: chatLabel, available: true };
}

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
      parts.push(when || "Автоматизация");
  }
  if (rule.count > 1) {
    const extra = rule.count - 1;
    const form = plural.select(extra);
    parts.push("ещё " + extra + (form === "one" ? " автоматизация" : form === "few" ? " автоматизации" : " автоматизаций"));
  }
  return parts.join(" · ");
}

export function scheduleCardText(rule: CardSchedule, wait = scheduleWaitText(rule)) {
  return rule.count > 1 && rule.automatic ? wait + " · С автозапуском агента — " + rule.automatic : wait;
}

export function matchesScheduleText(text: string, needle: string): boolean {
  return "автоматизации".includes(needle) || text.toLowerCase().includes(needle);
}

export const scheduleStates = { active: "Активно", paused: "На паузе", completed: "Завершено", cancelled: "Отменено" };

export function isOpenSchedule(rule: Schemas["SessionSchedules"]["rules"][number]) {
  return rule.state === "active" || rule.state === "paused";
}

// A dismissed run does not unblock future runs. Only fresh owner state can
// establish a block, independently of any past execution or notification.
export function scheduleBlock(summary: SessionSummary, automatic = summary.schedule?.automatic): string | undefined {
  if (!automatic || summary.archivedAt) return;
  if (summary.hasUncertain) return "Завод не получил подтверждения по одной из команд в этом чате.";
  if (summary.queuePaused) return "Очередь сообщений на паузе.";
  if (summary.status === "interrupted") return "Работа в чате прервана.";
  if (summary.status === "error") return "Последний запуск в чате завершился ошибкой.";
}

export function scheduleSignal(summary: SessionSummary): string | undefined {
  return scheduleBlock(summary) ? "automation_paused" : summary.scheduleAlert;
}

const outcomes: Record<string, string> = {
  automation_paused: "Автозапуски приостановлены",
  work_running: "Агент работает",
  work_failed: "Ошибка при выполнении",
  work_completed: "Агент завершил работу",
  work_blocked: "Не удалось запустить агента",
  work_uncertain: "Неизвестно, начал ли агент работу",
  work_interrupted: "Запуск прерван",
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
  return Object.hasOwn(outcomes, signal) ? outcomes[signal] : "Сигнал автоматизации";
}

export function isScheduleFailure(signal?: string): boolean {
  return signal === "unavailable" || signal === "automation_paused" ||
    signal === "work_failed" || signal === "work_blocked";
}

export function isScheduleWarning(signal?: string): boolean {
  return signal === "work_uncertain" || signal === "work_interrupted";
}

type ScheduleResult = Schemas["SessionSchedules"]["results"][number];

export function automationTitle(reason: string): string {
  const firstLine = reason.trim().split(/\r?\n/, 1)[0].trim();
  const chars = Array.from(firstLine);
  if (chars.length <= 64) return firstLine;
  const prefix = chars.slice(0, 64).join("");
  const end = prefix.lastIndexOf(" ");
  return (end > 40 ? prefix.slice(0, end) : prefix).trimEnd() + "…";
}

const reasons: Readonly<Record<string, string>> = {
  history_missing: "Агент не нашёл прежнюю историю. Новый чат не создан.",
  revoked: "Разрешение на запуск отозвано.",
  busy: "Агент занят.",
  dialog: "Агент ждёт ответа.",
  queue: "В очереди есть сообщения.",
  paused: "Работа в чате приостановлена.",
  unavailable: "Источник недоступен.",
  session_changed: "История, проекты или настройки чата изменились. Создайте автоматизацию заново.",
  before_intake: "Завод не принял команду на запуск.",
  pi_turn_failed: "Модель не смогла ответить.",
  agy_prompt_failed: "Агент не смог обработать запрос.",
  claude_turn_failed: "Claude Code не смог завершить работу.",
  pi_turn_stopped: "Модель достигла предела ответа.",
  pi_command_rejected: "Pi отклонил команду.",
  process_restarted: "Завод перезапустился во время работы агента.",
  launch_unavailable: "Агент недоступен.",
  launch_superseded: "Запуск отменён.",
  queue_paused: "Очередь сообщений на паузе.",
  schedule_interrupted: "Произошёл сбой до запуска агента.",
  write_not_authorized: "Завод отменил запуск.",
  forbidden: "Проверьте разрешения и настройки агента.",
};

export function executionInfo(run: NonNullable<ScheduleResult["execution"]>) {
  if (run.status === "interrupted" && run.reason === "stopped") {
    return { label: "Остановлено по команде", tone: "neutral" };
  }
  if (run.status === "uncertain") {
    return {
      label: scheduleLabel("work_uncertain"), tone: "warning",
      detail: "Завод не получил подтверждения от агента. Повторного запуска не будет, чтобы не выполнить работу дважды.",
    };
  }
  if (run.status === "preparing" || run.status === "dispatching") {
    return { label: "Завод запускает агента", tone: "neutral" };
  }
  if (run.status === "delivered") return { label: "Ждём результата от агента", tone: "neutral" };
  const signal = run.reason === "before_intake" ? "work_blocked" : "work_" + run.status;
  const failed = isScheduleFailure(signal) || run.reason === "process_restarted";
  const detail = run.reason && Object.hasOwn(reasons, run.reason)
    ? reasons[run.reason] : formatSafeDeliveryReason(run.reason ?? "");
  return {
    label: scheduleLabel(signal),
    tone: failed ? "danger" : isScheduleWarning(signal) ? "warning" : "neutral",
    detail: detail ?? (run.status === "interrupted" ? "Агент мог выполнить часть работы. Завод не будет запускать её повторно." : undefined),
  };
}

// checkedAt is the scheduler's observation, not an agent start or completion.
export function runTime(result: ScheduleResult) {
  const checked = new Date(result.checkedAt);
  const due = new Date(result.dueAt);
  const format = (date: Date, withDate: boolean) => date.toLocaleString("ru-RU", {
    dateStyle: withDate ? "medium" : undefined, timeStyle: "short",
  });
  const stamp = format(checked, true);
  if (result.startedAt) return "Проверка · " + stamp;
  const event = result.execution ? "Попытка" : "Проверка";
  if (checked.getTime() - due.getTime() < 60_000) return event + " · " + stamp;
  return event + " · " + stamp + " · по плану " + format(due, checked.toDateString() !== due.toDateString());
}

export function formatTime(iso: string, timeZone?: string) {
  try {
    return new Date(iso).toLocaleString("ru-RU", {
      timeZone, dateStyle: "medium", timeStyle: new Date(iso).getSeconds() ? "medium" : "short",
    });
  } catch {
    // The node may have newer time zone data than the browser.
    return iso;
  }
}

export function scheduleTurnLabel(_text?: string) {
  return "Автозапуск в этом чате";
}

const pending = new Set(["preparing", "dispatching", "delivered"]);

export function pendingExecution(result: Schemas["SessionSchedules"]["results"][number]) {
  return pending.has(result.execution?.status ?? "");
}
