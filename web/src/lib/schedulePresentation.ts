import type { Schemas } from "../gen/client.js";

export const scheduleStates = { active: "Включено", paused: "На паузе", completed: "Завершено", cancelled: "Отменено" };

export function isOpenSchedule(rule: Schemas["SessionSchedules"]["rules"][number]) {
  return rule.state === "active" || rule.state === "paused";
}

const outcomes: Record<string, string> = {
  work_running: "Поручение выполняется",
  work_failed: "Ошибка поручения",
  work_completed: "Поручение выполнено",
  work_blocked: "Поручение не запущено",
  work_uncertain: "Проверьте доставку поручения",
  analysis_failed: "Ошибка разбора",
  analysis_blocked: "Разбор не запущен",
  analysis_running: "Разбор начат",
  analysis_completed: "Разбор завершён",
  analysis_deleted: "Разбор удалён",
  analysis_uncertain: "Проверьте исход разбора",
  analysis_limit: "Лимит исчерпан",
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
  return signal === "unavailable" || signal === "analysis_failed" || signal === "analysis_uncertain" ||
    signal === "work_failed" || signal === "work_uncertain" || signal === "work_blocked";
}

const phases: Record<string, string> = {
  preparing: "Подготовка разбора",
  dispatching: "Передаём команду Pi",
  delivered: "Pi принял команду · ждём итог",
  uncertain: "Исход неизвестен · проверьте историю",
  blocked: "Разбор не запущен",
  completed: "Разбор завершён",
  failed: "Ошибка разбора",
  interrupted: "Разбор прерван",
};

export const reasons: Readonly<Record<string, string>> = {
  history_missing: "исполнитель не нашёл прежнюю историю. Новый разговор не создан",
  limit: "лимит исчерпан", reserved: "лимит временно зарезервирован",
  session_limit: "достигнут лимит фоновых разговоров для правила",
  rule_paused: "правило на паузе", project_detached: "проект отсоединён",
  item_removed: "записи нет в zavod-inbox.json — верните её и нажмите «Проверить сейчас»",
  target_deleted: "фоновый разговор удалён", target_archived: "фоновый разговор в архиве",
  revoked: "разрешение отозвано", busy: "сессия занята",
  dialog: "ожидается ответ", queue: "есть очередь", paused: "сессия остановлена",
  uncertain: "нужно сверить доставку", configuration: "проверьте модель, уровень рассуждений и адрес сервиса Pi",
  pi_installation: "проверьте запуск Pi на машине владельца. В ZAVOD_ANALYSIS_PI нужен абсолютный путь к исполняемому файлу",
  pi_path_mismatch: "укажите один и тот же абсолютный путь в ZAVOD_ANALYSIS_PI и --pi-bin",
  pi_launch_override: "очистите команду и переменные окружения Pi в настройках агентов на машине владельца",
  plan_changed: "условия изменились", session_changed: "сессия изменилась",
  analysis_target_changed: "условия запуска Pi изменились",
  analysis_profile_changed: "для этого разбора верните прежние модель, уровень и адрес сервиса Pi",
  before_intake: "команда не принята", tools_rejected: "Pi запросил запрещённый инструмент",
  unsupported: "на этой машине нет исполнителя Pi", history_required: "сначала отправьте сообщение в рабочем разговоре",
  pi_turn_failed: "сбой ответа модели", pi_turn_stopped: "достигнут предел ответа",
  pi_command_rejected: "Pi отклонил команду",
  source_unavailable: "файл недоступен",
  source_changed: "версия изменилась или источник недоступен",
  process_restarted: "процесс перезапущен", launch_unavailable: "Pi не готов к безопасному запуску",
  launch_superseded: "запуск остановлен", queue_paused: "очередь на паузе",
  analysis_interrupted: "сбой до передачи команды", write_not_authorized: "передача отменена",
  forbidden: "проверьте разрешение, готовность Pi и настройки модели",
};

export function analysisText(run: NonNullable<Schemas["SessionSchedules"]["results"][number]["analysis"]>, trigger?: string) {
  if (trigger === "continuation") {
    const phase = pending.has(run.status) ? "running" : run.status === "interrupted" ? "uncertain" : run.status;
    const reason = run.reason === "launch_unavailable" ? "исполнитель недоступен" :
      run.reason === "session_changed" ? "изменились история, проекты или настройки разговора. Поставьте поручение заново" :
      run.reason && (reasons[run.reason] ?? run.reason);
    return [scheduleLabel("work_" + phase), reason].filter(Boolean).join(" · ");
  }
  if (run.status === "deleted") {
    if (run.reason === "not_sent") return "Разговор удалён до передачи · ход не списан";
    if (run.reason === "delivered") return "Разговор удалён · команда передана · учтён 1 ход";
    return "Разговор удалён · передача не подтверждена · учтён 1 ход без повтора";
  }
  if (run.status === "blocked" && run.deliveryState === "not_sent") {
    return "Передача не состоялась · ход не списан" + (run.reason ? " · " + (reasons[run.reason] ?? run.reason) : "");
  }
  return (phases[run.status] ?? run.status) + (run.reason ? " · " + (reasons[run.reason] ?? run.reason) : "");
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
  manual: "Вручную",
  timer: "По расписанию",
  inbox: "Новые задачи",
  inbox_retry: "Повтор разбора",
  inbox_update: "Разбор обновления",
};

export function scheduleTurnLabel(text: string) {
  if (text.startsWith("Session task: ")) return "Поручение в этом разговоре";
  return text.startsWith("Playbook ") ? "Разбор по инструкции" : "Авторазбор по наблюдению";
}

export function backgroundLabel(bg: Schemas["Background"]) {
  if (bg.objectId) return `Фон · ${bg.objectId} · версия ${bg.objectVersion} · инструкция v${bg.playbookVersion}`;
  if (!bg.playbookVersion) return "Фон · Наблюдение";
  const mode = bg.ruleId ? "По расписанию" : "Разовый запуск";
  return `Фон · ${mode} · инструкция v${bg.playbookVersion}`;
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

export function pendingAnalysis(result: Schemas["SessionSchedules"]["results"][number]) {
  return pending.has(result.analysis?.status ?? "");
}

export function isManualProblem(run?: Schemas["SessionSchedules"]["results"][number]["analysis"]): boolean {
  if (!run) return false;
  return (
    ["failed", "uncertain", "interrupted"].includes(run.status) ||
    (run.status === "deleted" && run.reason === "uncertain") ||
    (run.status === "blocked" && run.deliveryState === "not_sent")
  );
}
