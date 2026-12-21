import { describe, expect, it } from "vitest";
import { splitPreviewLines } from "../previewLineSplit.js";

// Deterministic monospace measurer: 10px per code point.
const fixedMeasure = (text: string) => Array.from(text).length * 10;

describe("splitPreviewLines", () => {
  it("keeps short preview on a single line beside corner links", () => {
    const result = splitPreviewLines("Готово.", 230, 140, fixedMeasure);
    expect(result).toEqual({
      line1: null,
      line2: "Готово.",
      separator: "",
    });
  });

  it("places medium preview on full-width line 1 and reserves line 2 for links", () => {
    // 18 chars = 180px: wider than tailWidth (140 - 2), fits fullWidth (230 - 2).
    const text = "Обновил зависимости";
    const result = splitPreviewLines(text, 230, 140, fixedMeasure);
    expect(result).toEqual({
      line1: text,
      line2: "",
      separator: "",
    });
  });

  it("fills line 1 up to fullWidth on word boundaries and moves the rest to line 2", () => {
    // fullWidth 230 => safeFull 228 => max 22 chars on line 1.
    const text = "nessie-instance !92 (6b2e06a8): кодсканирование упало";
    const result = splitPreviewLines(text, 230, 140, fixedMeasure);
    expect(result).toEqual({
      line1: "nessie-instance !92",
      line2: "(6b2e06a8): кодсканирование упало",
      separator: " ",
    });
    expect(`${result.line1}${result.separator}${result.line2}`).toBe(text);
  });

  it("breaks long single tokens after hyphens or slashes when no whitespace fits", () => {
    // safeFull 168 => max 16 chars; "https://example/" is 16 chars.
    const text = "https://example/very-long-endpoint/details";
    const result = splitPreviewLines(text, 170, 90, fixedMeasure);
    expect(result).toEqual({
      line1: "https://example/",
      line2: "very-long-endpoint/details",
      separator: "",
    });
    expect(`${result.line1}${result.separator}${result.line2}`).toBe(text);
  });

  it("falls back to hard character wrap for unbroken tokens without losing surrogate pairs", () => {
    const text = "😀😀😀😀😀😀😀😀😀😀";
    // safeFull 58 => 5 emoji code points.
    const result = splitPreviewLines(text, 60, 30, fixedMeasure);
    expect(result).toEqual({
      line1: "😀😀😀😀😀",
      line2: "😀😀😀😀😀",
      separator: "",
    });
    expect(`${result.line1}${result.separator}${result.line2}`).toBe(text);
  });

  it("handles empty or non-positive widths safely", () => {
    expect(splitPreviewLines("text", 0, 0, fixedMeasure)).toEqual({
      line1: null,
      line2: "text",
      separator: "",
    });
    expect(splitPreviewLines("", 200, 120, fixedMeasure)).toEqual({
      line1: null,
      line2: "",
      separator: "",
    });
  });
});
