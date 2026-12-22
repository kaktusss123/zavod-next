import type { Capabilities } from "../gen/client.js";

export function launchProblem(cap: Capabilities): string | undefined {
  switch (cap.availability) {
    case "missing":
      return "Программа не найдена на этой машине";
    case "auth_required":
      return "Требуется вход в учётную запись";
    case "unavailable":
      if (cap.harness === "pi") {
        return "Не удалось получить список моделей Pi. Проверьте запуск Pi и доступ к моделям на этой машине, затем обновите список машин";
      }
      return "Проверка среды не удалась. Проверьте параметры запуска и обновите список машин";
  }
}

export function harnessNotice(cap?: Capabilities): string | undefined {
  if (!cap) return;
  if (cap.availability === "unverified") return "Среда доступна, но подтвердить вход не удалось";
  return launchProblem(cap);
}
