import type {
  NodeUpdateStatus,
  UpdateActivity,
  UpdateBuildInfo,
  UpdateChannel,
  UpdateProgress,
  UpdateRelease,
  UpdateState,
} from "../gen/client.js";

export function normalizeCommit(commit?: string | null): string | null {
  const trimmed = commit?.trim() ?? "";
  if (!trimmed || trimmed.toLowerCase() === "unknown") {
    return null;
  }
  return trimmed;
}

export function shortCommit(commit?: string | null): string | null {
  const normalized = normalizeCommit(commit);
  if (!normalized) return null;
  return normalized.length > 7 ? normalized.slice(0, 7) : normalized;
}

export function isUpdateAvailable(status?: NodeUpdateStatus | null): boolean {
  if (!status?.available || status.available.isDowngrade === true) return false;
  return status.state === "available" || status.state === "error";
}

export function isDowngradeAvailable(status?: NodeUpdateStatus | null): boolean {
  if (!status?.available || status.available.isDowngrade !== true) return false;
  return !isUpdateBusy(status);
}

export function isUpdateBusy(status?: NodeUpdateStatus | null): boolean {
  if (!status) return false;
  return (
    status.state === "downloading" ||
    status.state === "verifying" ||
    status.state === "restarting"
  );
}

export function isUpdateActionable(
  status?: NodeUpdateStatus | null,
  online = true,
): boolean {
  return (
    online &&
    Boolean(status?.canSelfUpdate) &&
    isUpdateAvailable(status) &&
    !isUpdateBusy(status)
  );
}

export function formatChannelLabel(channel?: UpdateChannel): string {
  switch (channel) {
    case "edge":
      return "edge";
    case "stable":
      return "stable";
    case "dev":
      return "dev";
    default:
      return "unknown";
  }
}

export function formatBuildLabel(
  info?: Pick<UpdateBuildInfo, "version" | "commit"> | Pick<UpdateRelease, "version" | "commit" | "tag"> | null,
  channel?: UpdateChannel,
): string {
  if (!info) return "—";
  const version = info.version?.trim() || "";
  const sha = shortCommit(info.commit);
  if (channel === "edge" || version === "edge") {
    return sha ? `edge · ${sha}` : "edge";
  }
  if (channel === "dev" || version === "dev") {
    return sha ? `dev · ${sha}` : version || "dev";
  }
  if (version) {
    return version;
  }
  return sha ?? "—";
}

const DISABLED_REASON_LABELS: Readonly<Record<string, string>> = {
  dev_build: "dev-сборка не обновляется автоматически",
  unsupported_platform: "Платформа не поддерживается",
  exec_is_symlink: "Бинарный файл установлен через симлинк",
  exec_dir_not_writable: "Нет прав записи в каталог бинарного файла",
  exec_path_unavailable: "Не удалось определить путь к бинарному файлу",
  exec_not_accessible: "Бинарный файл недоступен",
  exec_not_regular_file: "Бинарный файл не является обычным файлом",
};

export function formatDisabledReason(
  reason?: string | null,
  online = true,
): string {
  if (!online) return "Узел не в сети";
  const key = reason?.trim() ?? "";
  if (key && Object.hasOwn(DISABLED_REASON_LABELS, key)) {
    return DISABLED_REASON_LABELS[key]!;
  }
  return "Автообновление недоступно";
}

export function formatProgressPercent(
  progress?: UpdateProgress | null,
): number | null {
  if (
    !progress ||
    typeof progress.bytesDownloaded !== "number" ||
    typeof progress.bytesTotal !== "number" ||
    !Number.isFinite(progress.bytesDownloaded) ||
    !Number.isFinite(progress.bytesTotal) ||
    progress.bytesTotal <= 0
  ) {
    return null;
  }
  return Math.max(
    0,
    Math.min(100, Math.round((progress.bytesDownloaded / progress.bytesTotal) * 100)),
  );
}

export function safeReleaseUrl(raw?: string | null): string | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    return parsed.protocol === "https:" ? parsed.href : null;
  } catch {
    return null;
  }
}

export function formatUpdateCheckTime(iso?: string | null, nowMs = Date.now()): string | null {
  if (!iso) return null;
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return null;
  const now = new Date(nowMs);
  const sameDay =
    date.getFullYear() === now.getFullYear() &&
    date.getMonth() === now.getMonth() &&
    date.getDate() === now.getDate();
  const hh = String(date.getHours()).padStart(2, "0");
  const mm = String(date.getMinutes()).padStart(2, "0");
  if (sameDay) {
    return `${hh}:${mm}`;
  }
  const dd = String(date.getDate()).padStart(2, "0");
  const mo = String(date.getMonth() + 1).padStart(2, "0");
  return `${dd}.${mo} ${hh}:${mm}`;
}

const NON_RESUMABLE_REASON_LABELS: Readonly<Record<string, string>> = {
  empty_native_session_id: "нет идентификатора сессии исполнителя",
  has_uncertain: "неподтверждённая доставка",
  pending_or_uncertain_delivery: "незавершённая или неподтверждённая доставка",
  open_dialog: "открыт вопрос исполнителя",
  stopping: "ход уже останавливается",
  no_active_turn: "нет активного хода в памяти",
  unrecorded_turn: "ход ещё не зафиксирован",
  driver_unavailable: "исполнитель недоступен",
  archived: "сессия в архиве",
  deleted: "сессия удалена",
  no_active_runtime: "нет активного процесса исполнителя",
  auto_resume_disabled: "автовозобновление отключено в настройках узла",
};

export function formatNonResumableReason(reason: string): string {
  const key = reason.trim();
  if (key && Object.hasOwn(NON_RESUMABLE_REASON_LABELS, key)) {
    return NON_RESUMABLE_REASON_LABELS[key]!;
  }
  if (key.startsWith("status_")) {
    return `неподходящий статус (${key.slice("status_".length)})`;
  }
  return key || "неизвестная причина";
}

export function formatNonResumableReasons(
  reasons?: Readonly<Record<string, number>> | null,
): string[] {
  if (!reasons) return [];
  return Object.entries(reasons)
    .filter(([, count]) => typeof count === "number" && Number.isFinite(count) && count > 0)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([reason, count]) => `${formatNonResumableReason(reason)}: ${count}`);
}

export function hasActiveSessionsNotice(
  activity?: UpdateActivity | null,
): boolean {
  if (!activity) return false;
  return (
    activity.runningSessions > 0 ||
    activity.waitingInputSessions > 0 ||
    activity.otherBlockingSessions > 0
  );
}

export function formatSidebarUpdateLabel(
  availableCount: number,
  busyStates: readonly UpdateState[],
): string {
  if (busyStates.includes("restarting")) {
    return "Перезапуск…";
  }
  if (busyStates.length > 0) {
    return "Обновление…";
  }
  if (availableCount > 1) {
    return `Обновления · ${availableCount}`;
  }
  if (availableCount === 1) {
    return "Доступно обновление";
  }
  return "Обновления";
}

export function formatNodeUpdateSummary(
  status?: NodeUpdateStatus | null,
  online = true,
  checking = false,
): string {
  if (!online) return "Не в сети";
  if (checking) return "Проверка обновлений…";
  if (!status) return "Нет данных";
  if (status.state === "checking") return "Проверка обновлений…";
  if (status.state === "downloading") {
    const pct = formatProgressPercent(status.progress);
    return pct !== null ? `Скачивание ${pct}%` : "Скачивание…";
  }
  if (status.state === "verifying") return "Проверка…";
  if (status.state === "restarting") return "Перезапуск…";
  if (isUpdateAvailable(status)) {
    const target = formatBuildLabel(status.available, status.channel);
    return `Доступно обновление: ${target}`;
  }
  if (status.noStableReleases) {
    return "Стабильных релизов пока нет";
  }
  if (isDowngradeAvailable(status)) {
    return "Ожидание нового стабильного релиза";
  }
  if (!status.canSelfUpdate && status.disabledReason) {
    return formatDisabledReason(status.disabledReason, true);
  }
  if (status.state === "error") {
    return "Ошибка проверки обновлений";
  }
  return "Актуальная версия";
}
