import type { Schemas } from "../gen/client.js";
import type { IconName } from "./icons.js";

export type ChangeRequest = Schemas["ChangeRequest"];
export type ForgeProvider = Schemas["ForgeProvider"];
export type ChangeRequestState = Schemas["ChangeRequestState"];
export type ChangeRequestCIState = Schemas["ChangeRequestCIState"];

export const changeRequestEditor = Symbol("changeRequestEditor");
export type ChangeRequestEdit = {
  trigger: HTMLElement | null;
  unlink?: ChangeRequest;
};
export interface ChangeRequestEditor {
  readonly disabledReason: string | null;
  open(edit: ChangeRequestEdit): void;
}

export const CHANGE_REQUEST_SOURCE_LABELS: Record<ChangeRequest["source"], string> = {
  manual: "Связано вручную",
  branch: "Найдено по ветке",
  action: "Связано по действию агента",
  message: "Ссылка из сообщения пользователя",
  event: "Ссылка из истории сессии",
};

export const CHANGE_REQUEST_STATE_PRIORITY: readonly ChangeRequestState[] = Object.freeze([
  "open",
  "draft",
  "closed",
  "merged",
  "unknown",
]);

export const CHANGE_REQUEST_STATE_LABELS: Readonly<Record<ChangeRequestState, string>> = Object.freeze({
  open: "Открыт",
  draft: "Черновик",
  merged: "Слит",
  closed: "Закрыт",
  unknown: "Нет сведений",
});

export const CHANGE_REQUEST_CI_LABELS: Readonly<Record<ChangeRequestCIState, string>> = Object.freeze({
  passed: "Пройдены",
  failed: "Ошибка",
  running: "Выполняются",
  pending: "В очереди",
  cancelled: "Отменены",
  skipped: "Пропущены",
  none: "Не настроены",
  unknown: "Нет данных",
});

export const CHANGE_REQUEST_CI_ICONS: Readonly<Record<ChangeRequestCIState, IconName>> = Object.freeze({
  passed: "check",
  failed: "x",
  running: "loader-circle",
  pending: "clock",
  cancelled: "ban",
  skipped: "minus",
  none: "minus",
  unknown: "circle-help",
});

export interface ChangeRequestGroupSummary {
  readonly count: number;
  readonly providers: readonly ForgeProvider[];
  readonly state: ChangeRequestState;
  readonly ciState: ChangeRequestCIState | null;
  readonly ariaLabel: string;
}

export function safeExternalHttpUrl(raw?: string | null): string | null {
  if (!raw) return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "https:" || parsed.protocol === "http:") {
      return parsed.href;
    }
    return null;
  } catch {
    return null;
  }
}

// Only send the request URL. Tabs, fragments and signed query parameters
// belong to the original navigation link and are not part of the identity.
export function changeRequestUrl(raw: string): string | null {
  const input = raw.trim();
  if (!/^https?:\/\/[^/]/i.test(input) || /[\s\\]/.test(input)) return null;
  const href = safeExternalHttpUrl(input);
  if (!href) return null;
  const url = new URL(href);
  if (url.username || url.password) return null;
  const path = url.pathname.match(
    /^\/(?:[\w.-]+\/[\w.-]+\/pull|[\w.-]+(?:\/[\w.-]+)+\/merge_requests)\/[1-9]\d*(?=\/|$)/,
  );
  // URL.origin drops explicit default ports, which are part of the stored key.
  const port = raw.trim().split("/")[2]?.match(/:\d+$/)?.[0] ?? "";
  return path ? url.protocol + "//" + url.hostname + port + path[0] : null;
}

// The navigation URL may have changed after a redirect or a repository rename.
export function storedChangeRequestUrl(crq: ChangeRequest): string {
  const route = crq.provider === "github" ? "/pull/" : "/-/merge_requests/";
  return "https://" + crq.host + "/" + crq.repoPath + route + crq.number;
}

export function formatChangeRequestNumber(crq: Pick<ChangeRequest, "provider" | "number">): string {
  return crq.provider === "gitlab" ? `!${crq.number}` : `#${crq.number}`;
}

export function formatProviderDisplayName(provider: ForgeProvider): string {
  return provider === "gitlab" ? "GitLab" : "GitHub";
}

export type ChangeRequestKindLabel = "PR" | "MR" | "CRQ";

export function formatChangeRequestKind(
  items: readonly Pick<ChangeRequest, "provider">[] | null | undefined,
): ChangeRequestKindLabel {
  if (!items || items.length === 0) return "CRQ";
  let hasGitHub = false;
  let hasGitLab = false;
  for (const item of items) {
    if (item.provider === "github") {
      hasGitHub = true;
    } else if (item.provider === "gitlab") {
      hasGitLab = true;
    } else {
      return "CRQ";
    }
    if (hasGitHub && hasGitLab) return "CRQ";
  }
  if (hasGitHub) return "PR";
  if (hasGitLab) return "MR";
  return "CRQ";
}

export function formatRelatedChangeRequestsHeading(
  items: readonly Pick<ChangeRequest, "provider">[] | null | undefined,
): string {
  const kind = formatChangeRequestKind(items);
  return items && items.length === 1 ? `Связанный ${kind}` : `Связанные ${kind}`;
}

export function formatRefreshChangeRequestsLabel(
  items: readonly Pick<ChangeRequest, "provider">[] | null | undefined,
): string {
  return `Обновить ${formatChangeRequestKind(items)} и CI`;
}

/**
 * Aggregates a session's change requests for the compact sidebar badge:
 * - State color: open > draft > closed > merged > unknown
 * - CI badge: first present in [failed, running, pending, cancelled]; otherwise
 *   passed when at least one CRQ passed and every remaining CRQ is passed, none,
 *   or skipped (never when any CRQ is unknown); null otherwise.
 */
export function summarizeChangeRequests(
  items: readonly ChangeRequest[] | null | undefined,
  stale = false,
): ChangeRequestGroupSummary | null {
  if (!items || items.length === 0) return null;

  const providerSet = new Set<ForgeProvider>();
  for (const item of items) {
    providerSet.add(item.provider);
  }
  const providers = Array.from(providerSet);

  let state: ChangeRequestState = "unknown";
  for (const candidate of CHANGE_REQUEST_STATE_PRIORITY) {
    if (items.some((item) => item.state === candidate)) {
      state = candidate;
      break;
    }
  }

  let ciState: ChangeRequestCIState | null = null;
  for (const candidate of ["failed", "running", "pending", "cancelled"] as const) {
    if (items.some((item) => item.ciState === candidate)) {
      ciState = candidate;
      break;
    }
  }
  if (
    ciState === null &&
    items.some((item) => item.ciState === "passed") &&
    items.every(
      (item) =>
        item.ciState === "passed" ||
        item.ciState === "none" ||
        item.ciState === "skipped",
    )
  ) {
    ciState = "passed";
  }

  const providerNames = providers.map(formatProviderDisplayName).join(" и ");
  const parts = [
    providerNames,
    `запросов ${items.length}`,
    CHANGE_REQUEST_STATE_LABELS[state],
  ];
  if (ciState) {
    parts.push(`проверки · ${CHANGE_REQUEST_CI_LABELS[ciState]}`);
  }
  if (stale) {
    parts.push("данные устарели");
  }

  return {
    count: items.length,
    providers,
    state,
    ciState,
    ariaLabel: parts.join(", "),
  };
}

/**
 * Orders change requests for summary popovers: when more than 4 rows exist,
 * failed CI items are surfaced first (matching 4Zh / 6.html).
 */
export function orderChangeRequestsForSummary(
  items: readonly ChangeRequest[],
): readonly ChangeRequest[] {
  if (items.length <= 4) return items;
  return [...items].sort(
    (a, b) => Number(b.ciState === "failed") - Number(a.ciState === "failed"),
  );
}

export function crqStateColorClass(state: ChangeRequestState): string {
  switch (state) {
    case "open":
      return "text-status-running-text";
    case "draft":
      return "text-status-warning-text";
    case "merged":
      return "text-accent-text";
    case "closed":
      return "text-status-danger-text";
    default:
      return "text-text-secondary";
  }
}

export function crqCIColorClass(ciState: ChangeRequestCIState): string {
  switch (ciState) {
    case "passed":
      return "text-status-running-text";
    case "failed":
      return "text-status-danger-text";
    case "running":
    case "pending":
      return "text-status-warning-text";
    default:
      return "text-text-secondary";
  }
}
