import type { Schemas } from "../gen/client.js";

export const scheduleTriggers: Readonly<Record<string, string>> = {
  manual: "Вручную",
  timer: "По расписанию",
  inbox: "Новые задачи",
  inbox_retry: "Повтор разбора",
  inbox_update: "Разбор обновления",
};

export function backgroundLabel(bg: Schemas["Background"]) {
  if (bg.objectId) return `Фон · ${bg.objectId} · версия ${bg.objectVersion} · инструкция v${bg.playbookVersion}`;
  if (!bg.playbookVersion) return "Фон · Наблюдение";
  const mode = bg.ruleId ? "По расписанию" : "Разовый запуск";
  return `Фон · ${mode} · инструкция v${bg.playbookVersion}`;
}

export function pendingAnalysis(result: Schemas["SessionSchedules"]["results"][number]) {
  return ["preparing", "dispatching", "delivered"].includes(result.analysis?.status ?? "");
}
