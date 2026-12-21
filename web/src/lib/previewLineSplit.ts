export interface PreviewLineSplit {
  /** Full-width first line, or null when the entire preview fits on a single line beside corner links. */
  readonly line1: string | null;
  /** Second line (or sole line when line1 is null) sharing width with corner links. */
  readonly line2: string;
  /** Separator preserved in DOM textContent between line1 and line2 when broken on whitespace. */
  readonly separator: " " | "";
}

export type TextWidthMeasurer = (text: string) => number;

const MEASURE_SAFETY_PX = 2;

let cachedCanvas: HTMLCanvasElement | null = null;

function getMeasureContext(): CanvasRenderingContext2D | null {
  if (typeof document === "undefined") {
    return null;
  }
  try {
    if (!cachedCanvas) {
      cachedCanvas = document.createElement("canvas");
    }
    return cachedCanvas.getContext("2d");
  } catch {
    return null;
  }
}

export function readElementFont(el: HTMLElement): string {
  if (typeof window === "undefined" || typeof window.getComputedStyle !== "function") {
    return "";
  }
  const style = window.getComputedStyle(el);
  if (!style.fontSize) {
    return "";
  }
  const fontStyle = style.fontStyle && style.fontStyle !== "normal" ? `${style.fontStyle} ` : "";
  const fontWeight = style.fontWeight && style.fontWeight !== "normal" ? `${style.fontWeight} ` : "";
  const fontFamily = style.fontFamily || "system-ui, sans-serif";
  return `${fontStyle}${fontWeight}${style.fontSize} ${fontFamily}`;
}

export function createCanvasTextMeasurer(font: string): TextWidthMeasurer | null {
  if (!font) {
    return null;
  }
  const ctx = getMeasureContext();
  if (!ctx) {
    return null;
  }
  return (text: string) => {
    ctx.font = font;
    return ctx.measureText(text).width;
  };
}

function isWhitespace(ch: string): boolean {
  return /\s/.test(ch);
}

function isSoftBreakChar(ch: string): boolean {
  return ch === "-" || ch === "/";
}

/**
 * Splits a single-line preview string into a full-width first line and a trailing
 * second line that shares width with bottom-right link badges.
 */
export function splitPreviewLines(
  text: string,
  fullWidth: number,
  tailWidth: number,
  measure: TextWidthMeasurer,
): PreviewLineSplit {
  if (!text || !Number.isFinite(fullWidth) || fullWidth <= 0) {
    return { line1: null, line2: text, separator: "" };
  }

  const safeFull = Math.max(0, fullWidth - MEASURE_SAFETY_PX);
  const safeTail = Math.max(0, Math.min(tailWidth, fullWidth) - MEASURE_SAFETY_PX);

  const totalWidth = measure(text);
  if (totalWidth <= safeTail) {
    return { line1: null, line2: text, separator: "" };
  }
  if (totalWidth <= safeFull) {
    return { line1: text, line2: "", separator: "" };
  }

  const chars = Array.from(text);
  let lo = 1;
  let hi = chars.length;
  let fitCount = 1;

  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (measure(chars.slice(0, mid).join("")) <= safeFull) {
      fitCount = mid;
      lo = mid + 1;
    } else {
      hi = mid - 1;
    }
  }

  if (fitCount >= chars.length) {
    return { line1: text, line2: "", separator: "" };
  }

  // Prefer breaking on a whitespace boundary so whole words stay together.
  if (isWhitespace(chars[fitCount] ?? "")) {
    const line1 = chars.slice(0, fitCount).join("").trimEnd();
    const line2 = chars.slice(fitCount).join("").trimStart();
    if (line1) {
      return { line1, line2, separator: line2 ? " " : "" };
    }
  }

  for (let i = fitCount - 1; i >= 1; i -= 1) {
    if (isWhitespace(chars[i] ?? "")) {
      const line1 = chars.slice(0, i).join("").trimEnd();
      const line2 = chars.slice(i).join("").trimStart();
      if (line1) {
        return { line1, line2, separator: line2 ? " " : "" };
      }
      break;
    }
  }

  // No whitespace in the fitting prefix: try natural hyphen/slash break before hard wrap.
  for (let i = fitCount - 1; i >= 1; i -= 1) {
    if (isSoftBreakChar(chars[i] ?? "")) {
      const line1 = chars.slice(0, i + 1).join("");
      const line2 = chars.slice(i + 1).join("");
      return { line1, line2, separator: "" };
    }
  }

  return {
    line1: chars.slice(0, fitCount).join(""),
    line2: chars.slice(fitCount).join(""),
    separator: "",
  };
}
