import type { Schemas } from "../gen/client.js";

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
  work_deleted: "Разговор заявки удалён",
  inbox_limit: "Лимит исчерпан",
  inbox_blocked: "Проверьте правило входящих",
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
  return signal === "unavailable" || signal === "inbox_blocked" ||
    signal === "work_failed" || signal === "work_uncertain" || signal === "work_blocked";
}

export const reasons: Readonly<Record<string, string>> = {
  history_missing: "исполнитель не нашёл прежнюю историю. Новый разговор не создан",
  limit: "лимит исчерпан", reserved: "лимит временно зарезервирован",
  session_limit: "достигнут лимит фоновых разговоров для правила",
  rule_paused: "правило на паузе", project_detached: "проект отсоединён",
  item_removed: "записи нет в zavod-inbox.json — верните её и нажмите «Проверить сейчас»",
  target_deleted: "фоновый разговор удалён", target_archived: "фоновый разговор в архиве",
  revoked: "разрешение отозвано", busy: "сессия занята",
  dialog: "ожидается ответ", queue: "есть очередь", paused: "сессия остановлена",
  uncertain: "нужно сверить доставку", unavailable: "источник недоступен",
  plan_changed: "условия изменились", session_changed: "сессия изменилась",
  before_intake: "команда не принята", history_required: "сначала отправьте сообщение в рабочем разговоре",
  pi_turn_failed: "сбой ответа модели", pi_turn_stopped: "достигнут предел ответа",
  pi_command_rejected: "Pi отклонил команду",
  source_unavailable: "файл недоступен",
  source_changed: "версия изменилась или источник недоступен",
  process_restarted: "процесс перезапущен", launch_unavailable: "исполнитель недоступен",
  launch_superseded: "запуск остановлен", queue_paused: "очередь на паузе",
  schedule_interrupted: "сбой до передачи команды", write_not_authorized: "передача отменена",
  forbidden: "проверьте разрешение и настройки исполнителя",
};

export function executionText(run: NonNullable<Schemas["SessionSchedules"]["results"][number]["execution"]>, trigger?: string) {
  if (run.status === "deleted") {
    if (run.reason === "not_sent") return "Разговор удалён до передачи · ход не списан";
    if (run.reason === "delivered") return "Разговор удалён · команда передана · учтён 1 ход";
    return "Разговор удалён · передача не подтверждена · учтён 1 ход без повтора";
  }
  const phase = pending.has(run.status) ? "running" : run.status === "interrupted" ? "uncertain" : run.status;
  const label = trigger !== "continuation" && run.status === "blocked" && run.deliveryState === "not_sent"
    ? "Передача не состоялась · ход не списан" : scheduleLabel("work_" + phase);
  const reason = trigger === "continuation" && run.reason === "session_changed"
    ? "изменились история, проекты или настройки разговора. Поставьте поручение заново"
    : run.reason && (reasons[run.reason] ?? run.reason);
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

export const scheduleTriggers: Readonly<Record<string, string>> = {
  inbox: "Новые задачи",
  inbox_retry: "Повтор разбора",
  inbox_update: "Разбор обновления",
};

export function scheduleTurnLabel(text: string) {
  return text.startsWith("Session task: ") ? "Поручение в этом разговоре" : "Заявка по инструкции";
}

export function backgroundLabel(bg: Schemas["Background"]) {
  return `Фон · ${bg.objectId} · версия ${bg.objectVersion} · инструкция v${bg.playbookVersion}`;
}

export function gitObservation(result: Schemas["SessionSchedules"]["results"][number]) {
  if (result.trigger === "continuation" || result.playbook || result.reviewUrl || !result.seq) return undefined;
  const oneLine = (value?: string) => value?.replace(/[\r\n\u2028\u2029]+/g, " ").trim();
  const project = oneLine(result.projectName);
  const head = oneLine(result.head);
  if (!project || !head) return undefined;
  return { project, head, header: `> Git HEAD · ${project} · ${head} · #${result.seq}\n` };
}

const pending = new Set(["preparing", "dispatching", "delivered"]);

export function pendingExecution(result: Schemas["SessionSchedules"]["results"][number]) {
  return pending.has(result.execution?.status ?? "");
}
