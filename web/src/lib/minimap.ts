import { redactSecretsInSummary, type XRayTurn } from "./xray.js";
import { scheduleTurnLabel } from "./schedulePresentation.js";

export type MinimapMode = "hidden" | "reveal" | "persistent";

export interface MinimapMark {
  readonly turnId: string;
  readonly turnIndex: number;
  readonly question: string;
  readonly answer: string | null;
}

export interface MinimapWindow {
  readonly visible: readonly MinimapMark[];
  readonly before: number;
  readonly after: number;
  readonly windowStart: number;
}

export const MINIMAP_PITCH_PX = 8;
export const MINIMAP_MIN_WIDTH_PX = 20;
export const MINIMAP_MAX_WIDTH_PX = 40;
export const MINIMAP_MAX_DURATION_MS = 520;

export function resolveMinimapMode(gutterWidth: number): MinimapMode {
  if (!Number.isFinite(gutterWidth) || gutterWidth < 28) return "hidden";
  return gutterWidth >= 48 ? "persistent" : "reveal";
}

export function resolveMinimapWidthPx(gutterWidth: number): number {
  if (!Number.isFinite(gutterWidth)) return MINIMAP_MIN_WIDTH_PX;
  return Math.max(
    MINIMAP_MIN_WIDTH_PX,
    Math.min(MINIMAP_MAX_WIDTH_PX, Math.floor(gutterWidth - 2)),
  );
}

export function computeMinimapScale(distance: number | null): number {
  if (distance === null) return 0.333;
  if (distance <= 0) return 1;
  if (distance === 1) return 0.667;
  if (distance === 2) return 0.417;
  return 0.333;
}

export function computeMarkPercent(index: number, count: number): number {
  if (count <= 1) return 50;
  return (Math.max(0, Math.min(index, count - 1)) / (count - 1)) * 100;
}

export function resolvePointerMarkIndex(params: {
  readonly count: number;
  readonly railTop: number;
  readonly railHeight: number;
  readonly pointerY: number;
}): number | null {
  const { count, railTop, railHeight, pointerY } = params;
  if (count <= 0) return null;
  if (count === 1) return 0;
  if (!(railHeight > 0)) return null;
  const ratio = Math.max(0, Math.min(1, (pointerY - railTop) / railHeight));
  return Math.max(0, Math.min(count - 1, Math.round(ratio * (count - 1))));
}

function summarizePreviewText(raw: string, maxChars: number): string {
  const normalized = redactSecretsInSummary(raw).replace(/\s+/g, " ").trim();
  if (!normalized) return "";
  if (normalized.length <= maxChars) return normalized;
  return `${normalized.slice(0, maxChars - 1).trimEnd()}…`;
}

const markByTurnCache = new WeakMap<
  XRayTurn,
  { readonly turnIndex: number; readonly mark: MinimapMark | null }
>();

export function buildMinimapMarks(turns: readonly XRayTurn[]): readonly MinimapMark[] {
  const marks: MinimapMark[] = [];
  for (let turnIndex = 0; turnIndex < turns.length; turnIndex += 1) {
    const turn = turns[turnIndex];
    if (!turn) continue;
    const cached = markByTurnCache.get(turn);
    if (cached && cached.turnIndex === turnIndex) {
      if (cached.mark) marks.push(cached.mark);
      continue;
    }
    if (turn.userMessages.length === 0) {
      markByTurnCache.set(turn, { turnIndex, mark: null });
      continue;
    }
    const primaryUser =
      turn.userMessages.find((m) => m.inputMode !== "steer") ?? turn.userMessages[0];
    let question =
      primaryUser.origin === "schedule_analysis" ? scheduleTurnLabel(primaryUser.text) :
      primaryUser.origin === "update_resume"
        ? primaryUser.text.includes("restarted the agent process")
          ? "Автопродолжение после перезапуска"
          : "Автопродолжение после обновления"
        : primaryUser.origin === "subagent_wake"
          ? "Ответ субагента"
          : summarizePreviewText(primaryUser.text, 160);
    if (!question && primaryUser.attachments && primaryUser.attachments.length > 0) {
      question = primaryUser.attachments[0]?.name || "(вложение)";
    }
    if (!question) {
      question = "(без текста)";
    }

    let answer: string | null = null;
    for (let i = turn.assistantMessages.length - 1; i >= 0; i -= 1) {
      const candidate = summarizePreviewText(turn.assistantMessages[i]?.text ?? "", 280);
      if (candidate) {
        answer = candidate;
        break;
      }
    }

    const mark: MinimapMark = {
      turnId: turn.id,
      turnIndex,
      question,
      answer,
    };
    markByTurnCache.set(turn, { turnIndex, mark });
    marks.push(mark);
  }
  return marks;
}

export function computeMaxVisibleMarks(availableHeightPx: number): number {
  if (!Number.isFinite(availableHeightPx) || availableHeightPx <= 0) return 40;
  // Reserve 96px for top/bottom step arrows and vertical breathing room.
  const usable = Math.max(MINIMAP_PITCH_PX, availableHeightPx - 96);
  return Math.max(1, Math.min(48, Math.floor(usable / MINIMAP_PITCH_PX) + 1));
}

export function sliceVisibleMinimapWindow(
  marks: readonly MinimapMark[],
  currentIndex: number | null,
  maxVisible: number,
): MinimapWindow {
  const cap = Math.max(1, Math.floor(maxVisible));
  if (marks.length <= cap) {
    return {
      visible: marks,
      before: 0,
      after: 0,
      windowStart: 0,
    };
  }
  const anchor = currentIndex !== null ? currentIndex : marks.length - 1;
  const clampedAnchor = Math.max(0, Math.min(marks.length - 1, anchor));
  const half = Math.floor(cap / 2);
  let start = clampedAnchor - half;
  if (start < 0) start = 0;
  if (start + cap > marks.length) start = marks.length - cap;
  return {
    visible: marks.slice(start, start + cap),
    before: start,
    after: marks.length - (start + cap),
    windowStart: start,
  };
}

export function computeSmoothScrollDurationMs(
  distancePx: number,
  reducedMotion: boolean,
): number {
  if (reducedMotion || !Number.isFinite(distancePx) || distancePx < 1) {
    return 0;
  }
  return Math.min(
    MINIMAP_MAX_DURATION_MS,
    Math.round(180 + Math.sqrt(distancePx) * 7),
  );
}
