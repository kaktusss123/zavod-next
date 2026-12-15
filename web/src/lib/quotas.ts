import type {
  HarnessQuota,
  NodeInfo,
  QuotaPool,
  QuotaWindow,
} from "../gen/client.js";

export type QuotaBand = "normal" | "warning" | "critical";

export const QUOTA_RING_CX = 18;
export const QUOTA_RING_CY = 18;
export const QUOTA_RING_RADIUS = 14;
export const QUOTA_RING_STROKE_WIDTH = 2.75;
export const QUOTA_RING_CIRCUMFERENCE = 2 * Math.PI * QUOTA_RING_RADIUS;

// 1:2 split ring geometry with explicit 24° gaps on left and right:
// - Upper 5h arc: 104° (-142° -> -38°, clockwise, left -> right across 12 o'clock)
// - Lower weekly arc: 208° (+194° -> -14°, counter-clockwise in SVG y-down, left -> right across 6 o'clock)
// Total: 104° + 24° + 208° + 24° = 360°.
export const SPLIT_UPPER_START_DEG = -142;
export const SPLIT_UPPER_SPAN_DEG = 104;
export const SPLIT_LOWER_START_DEG = 194;
export const SPLIT_LOWER_SPAN_DEG = 208;

export const QUOTA_COLOR_NORMAL = "#b4b2aa";
export const QUOTA_COLOR_WARNING = "#ffc658";
export const QUOTA_COLOR_CRITICAL = "#ff766e";
export const QUOTA_TRACK_NORMAL = "rgba(240, 236, 224, 0.12)";
export const QUOTA_TRACK_DEPLETED = "rgba(255, 118, 110, 0.34)";
export const QUOTA_ICON_NORMAL = "#ecebe6";
export const QUOTA_ICON_MUTED = "#999992";

export interface QuotaRingArcSpec {
  readonly kind: QuotaWindow["kind"];
  readonly window: QuotaWindow;
  readonly trackPath: string;
  readonly fillPath: string | null;
  readonly trackColor: string;
  readonly fillColor: string;
  readonly band: QuotaBand;
  readonly disabled: boolean;
  readonly depleted: boolean;
}

export interface QuotaRingSingleSpec {
  readonly kind: "single";
  readonly harness: string;
  readonly pool: QuotaPool;
  readonly window: QuotaWindow;
  readonly remainingFraction: number;
  readonly dashOffset: number;
  readonly trackColor: string;
  readonly fillColor: string;
  readonly band: QuotaBand;
  readonly disabled: boolean;
  readonly depleted: boolean;
  readonly iconColor: string;
}

export interface QuotaRingSplitSpec {
  readonly kind: "split";
  readonly harness: string;
  readonly pool: QuotaPool;
  readonly upper: QuotaRingArcSpec;
  readonly lower: QuotaRingArcSpec;
  readonly iconColor: string;
}

export type QuotaRingModel = QuotaRingSingleSpec | QuotaRingSplitSpec;

export function clampQuotaPercent(value: number): number {
  if (!Number.isFinite(value)) return 0;
  return Math.max(0, Math.min(100, value));
}

/**
 * Color band strictly by unrounded SPENT percentage (`usedPercent`):
 * - `<= 70%`: calm neutral chalk (`#b4b2aa`)
 * - `> 70% && <= 90%`: amber (`#ffc658`)
 * - `> 90%`: red (`#ff766e`)
 */
export function getQuotaBand(usedPercent: number): QuotaBand {
  const spent = clampQuotaPercent(usedPercent);
  if (spent <= 70) return "normal";
  if (spent <= 90) return "warning";
  return "critical";
}

export function getQuotaColor(usedPercent: number): string {
  switch (getQuotaBand(usedPercent)) {
    case "normal":
      return QUOTA_COLOR_NORMAL;
    case "warning":
      return QUOTA_COLOR_WARNING;
    case "critical":
      return QUOTA_COLOR_CRITICAL;
  }
}

export function getQuotaTextColor(usedPercent: number): string {
  switch (getQuotaBand(usedPercent)) {
    case "normal":
      return QUOTA_ICON_NORMAL;
    case "warning":
      return QUOTA_COLOR_WARNING;
    case "critical":
      return QUOTA_COLOR_CRITICAL;
  }
}

export function getQuotaTrackColor(window: QuotaWindow): string {
  if (window.disabled === true) {
    return QUOTA_TRACK_NORMAL;
  }
  if (clampQuotaPercent(window.remainingPercent) <= 0) {
    return QUOTA_TRACK_DEPLETED;
  }
  return QUOTA_TRACK_NORMAL;
}

export function getPrimaryPool(quota: HarnessQuota): QuotaPool | null {
  return quota.pools.find((pool) => pool.isPrimary) ?? null;
}

function roundCoord(value: number): string {
  const rounded = Math.round(value * 1000) / 1000;
  return Object.is(rounded, -0) ? "0" : String(rounded);
}

/**
 * Generates an SVG elliptical arc command from `startDeg` to `endDeg`
 * in standard SVG screen coordinates (0° = 3 o'clock, +90° = 6 o'clock, -90° = 12 o'clock).
 * `sweepFlag = 1` sweeps clockwise; `sweepFlag = 0` sweeps counter-clockwise.
 */
export function describeRingArc(
  cx: number,
  cy: number,
  r: number,
  startDeg: number,
  endDeg: number,
  sweepFlag: 0 | 1,
): string {
  const spanDeg = Math.abs(endDeg - startDeg);
  const largeArcFlag: 0 | 1 = spanDeg > 180 ? 1 : 0;
  const startRad = (startDeg * Math.PI) / 180;
  const endRad = (endDeg * Math.PI) / 180;
  const x1 = cx + r * Math.cos(startRad);
  const y1 = cy + r * Math.sin(startRad);
  const x2 = cx + r * Math.cos(endRad);
  const y2 = cy + r * Math.sin(endRad);
  return `M ${roundCoord(x1)} ${roundCoord(y1)} A ${roundCoord(r)} ${roundCoord(r)} 0 ${largeArcFlag} ${sweepFlag} ${roundCoord(x2)} ${roundCoord(y2)}`;
}

function buildSplitArc(
  window: QuotaWindow,
  startDeg: number,
  spanDeg: number,
  sweepFlag: 0 | 1,
): QuotaRingArcSpec {
  const disabled = window.disabled === true;
  const remaining = clampQuotaPercent(window.remainingPercent);
  const depleted = !disabled && remaining <= 0;
  const fraction = disabled ? 0 : remaining / 100;
  const fullEndDeg = sweepFlag === 1 ? startDeg + spanDeg : startDeg - spanDeg;
  const trackPath = describeRingArc(
    QUOTA_RING_CX,
    QUOTA_RING_CY,
    QUOTA_RING_RADIUS,
    startDeg,
    fullEndDeg,
    sweepFlag,
  );
  let fillPath: string | null = null;
  if (!disabled && fraction > 0) {
    // Clamp ultra-tiny positive fills so SVG arc start/end never collapse to identical points.
    const effectiveSpan = Math.max(0.5, spanDeg * fraction);
    const fillEndDeg =
      sweepFlag === 1 ? startDeg + effectiveSpan : startDeg - effectiveSpan;
    fillPath = describeRingArc(
      QUOTA_RING_CX,
      QUOTA_RING_CY,
      QUOTA_RING_RADIUS,
      startDeg,
      fillEndDeg,
      sweepFlag,
    );
  }
  const band = getQuotaBand(window.usedPercent);
  return {
    kind: window.kind,
    window,
    trackPath,
    fillPath,
    trackColor: getQuotaTrackColor(window),
    fillColor: getQuotaColor(window.usedPercent),
    band,
    disabled,
    depleted,
  };
}

function computeCenterIconColor(windows: readonly QuotaWindow[]): string {
  const active = windows.filter((w) => w.disabled !== true);
  if (active.length === 0) {
    return QUOTA_ICON_MUTED;
  }
  if (
    active.some(
      (w) =>
        clampQuotaPercent(w.remainingPercent) <= 0 ||
        getQuotaBand(w.usedPercent) === "critical",
    )
  ) {
    return QUOTA_COLOR_CRITICAL;
  }
  return QUOTA_ICON_NORMAL;
}

/**
 * Builds the sidebar footer ring render model strictly from the harness's primary pool.
 * Secondary pools (for example `Claude and GPT models` on `agy`) are never reflected
 * on the footer ring — neither as arcs nor as alert dots.
 */
export function buildQuotaRingModel(quota: HarnessQuota): QuotaRingModel | null {
  if (quota.status !== "ok") return null;
  const primary = getPrimaryPool(quota);
  if (!primary || primary.windows.length === 0) return null;

  const win5h = primary.windows.find((w) => w.kind === "5h");
  const winWeekly = primary.windows.find((w) => w.kind === "weekly");

  if (win5h && winWeekly) {
    const upper = buildSplitArc(
      win5h,
      SPLIT_UPPER_START_DEG,
      SPLIT_UPPER_SPAN_DEG,
      1,
    );
    const lower = buildSplitArc(
      winWeekly,
      SPLIT_LOWER_START_DEG,
      SPLIT_LOWER_SPAN_DEG,
      0,
    );
    return {
      kind: "split",
      harness: quota.harness,
      pool: primary,
      upper,
      lower,
      iconColor: computeCenterIconColor([win5h, winWeekly]),
    };
  }

  const singleWin = winWeekly ?? win5h ?? primary.windows[0]!;
  const disabled = singleWin.disabled === true;
  const remaining = clampQuotaPercent(singleWin.remainingPercent);
  const depleted = !disabled && remaining <= 0;
  const remainingFraction = disabled ? 0 : remaining / 100;
  return {
    kind: "single",
    harness: quota.harness,
    pool: primary,
    window: singleWin,
    remainingFraction,
    dashOffset: QUOTA_RING_CIRCUMFERENCE * (1 - remainingFraction),
    trackColor: getQuotaTrackColor(singleWin),
    fillColor: getQuotaColor(singleWin.usedPercent),
    band: getQuotaBand(singleWin.usedPercent),
    disabled,
    depleted,
    iconColor: computeCenterIconColor([singleWin]),
  };
}

export function formatQuotaPercent(remainingPercent: number): string {
  const clamped = clampQuotaPercent(remainingPercent);
  if (clamped > 0 && clamped < 0.5) {
    return "<1%";
  }
  return `${Math.round(clamped)}%`;
}

export function formatQuotaWindowLabel(window: QuotaWindow): string {
  switch (window.kind) {
    case "5h":
      return "5 часов";
    case "weekly":
      return "Неделя";
    default: {
      const mins = window.durationMinutes;
      if (mins && mins > 0) {
        if (mins % 1440 === 0) return `${mins / 1440} дн.`;
        if (mins % 60 === 0) return `${mins / 60} ч`;
        return `${mins} мин`;
      }
      return "Лимит";
    }
  }
}

export function formatQuotaWindowShortLabel(window: QuotaWindow): string {
  switch (window.kind) {
    case "5h":
      return "5ч";
    case "weekly":
      return "нед";
    default:
      return formatQuotaWindowLabel(window);
  }
}

/**
 * Formats a relative reset countdown in Russian (`через 2ч 11м`, `через 1д 20ч`).
 */
export function formatQuotaResetCountdown(
  resetAt: string | undefined,
  nowMs: number,
): string | null {
  if (!resetAt) return null;
  const targetMs = Date.parse(resetAt);
  if (Number.isNaN(targetMs)) return null;
  const diffMs = targetMs - nowMs;
  if (diffMs <= 0) return "скоро";
  if (diffMs < 60_000) return "через <1м";

  const totalMins = Math.floor(diffMs / 60_000);
  const days = Math.floor(totalMins / 1440);
  const hours = Math.floor((totalMins % 1440) / 60);
  const mins = totalMins % 60;

  if (days > 0) {
    return hours > 0 ? `через ${days}д ${hours}ч` : `через ${days}д`;
  }
  if (hours > 0) {
    return mins > 0 ? `через ${hours}ч ${mins}м` : `через ${hours}ч`;
  }
  return `через ${mins}м`;
}

export function formatHarnessDisplayName(harness: string): string {
  switch (harness.trim().toLowerCase()) {
    case "agy":
      return "Antigravity";
    case "codex":
      return "Codex";
    case "pi":
      return "Pi";
    default:
      return harness;
  }
}

export function formatPlanTypeBadge(planType: string | undefined): string | null {
  const trimmed = planType?.trim();
  if (!trimmed) return null;
  const lower = trimmed.toLowerCase();
  switch (lower) {
    case "pro":
      return "Pro";
    case "plus":
      return "Plus";
    case "team":
      return "Team";
    case "enterprise":
      return "Enterprise";
    case "free":
      return "Free";
    default:
      return trimmed.charAt(0).toUpperCase() + trimmed.slice(1);
  }
}

export function resolveQuotaContextNodeId(input: {
  readonly selectedNodeFilter?: string | null;
  readonly activeSessionNodeId?: string | null;
  readonly draftNodeId?: string | null;
  readonly localNodeId?: string | null;
  readonly nodes: Readonly<Record<string, NodeInfo>>;
}): string | null {
  const candidates = [
    input.selectedNodeFilter && input.selectedNodeFilter !== "all"
      ? input.selectedNodeFilter
      : null,
    input.activeSessionNodeId || null,
    input.draftNodeId || null,
    input.localNodeId || null,
  ];
  for (const id of candidates) {
    if (id && input.nodes[id]) {
      return id;
    }
  }
  return input.localNodeId ?? Object.keys(input.nodes)[0] ?? null;
}

export interface QuotaRingTooltipCopy {
  readonly title: string;
  readonly detail: string;
  readonly ariaLabel: string;
}

/**
 * Formats hover tooltip and accessible label for one footer ring strictly from its primary pool.
 */
export function buildQuotaRingTooltip(
  model: QuotaRingModel,
  options: {
    readonly nodeName?: string | null;
    readonly showNodeName: boolean;
    readonly nowMs: number;
  },
): QuotaRingTooltipCopy {
  const harnessLabel = formatHarnessDisplayName(model.harness);
  const poolName = model.pool.name.trim();
  const baseTitle =
    poolName && poolName.toLowerCase() !== harnessLabel.toLowerCase()
      ? `${harnessLabel} · ${poolName}`
      : harnessLabel;
  const title =
    options.showNodeName && options.nodeName?.trim()
      ? `${options.nodeName.trim()} — ${baseTitle}`
      : baseTitle;

  const windows: readonly QuotaWindow[] =
    model.kind === "split"
      ? [model.upper.window, model.lower.window]
      : [model.window];

  const lines: string[] = [];
  const ariaParts: string[] = [title];
  for (const w of windows) {
    const label = formatQuotaWindowLabel(w);
    if (w.disabled === true) {
      lines.push(`${label}: не применяется`);
      ariaParts.push(`${label} не применяется`);
      continue;
    }
    const pct = formatQuotaPercent(w.remainingPercent);
    const countdown = formatQuotaResetCountdown(w.resetAt, options.nowMs);
    lines.push(countdown ? `${label}: ${pct} (${countdown})` : `${label}: ${pct}`);
    ariaParts.push(countdown ? `${label} ${pct}, сброс ${countdown}` : `${label} ${pct}`);
  }

  return {
    title,
    detail: lines.join("\n"),
    ariaLabel: `Квота ${ariaParts.join(", ")}`,
  };
}
