import { describe, expect, it } from "vitest";
import {
  formatMegabytes,
  isInlineImageMime,
  MAX_INLINE_IMAGE_BYTES,
  MAX_TURN_INLINE_IMAGE_BYTES,
  PAYLOAD_TOO_LARGE_INPUT_MESSAGE,
  PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE,
  validateInlineImageBudget,
} from "../attachmentBudget.js";

describe("attachmentBudget", () => {
  it("recognizes image MIME types and formats megabytes consistently", () => {
    expect(isInlineImageMime("image/png")).toBe(true);
    expect(isInlineImageMime(" IMAGE/JPEG; charset=binary ")).toBe(true);
    expect(isInlineImageMime("text/plain")).toBe(false);
    expect(isInlineImageMime("application/octet-stream")).toBe(false);

    expect(formatMegabytes(10 * 1024 * 1024)).toBe("10.0 МБ");
    expect(formatMegabytes(12.4 * 1024 * 1024)).toBe("12.4 МБ");
    expect(formatMegabytes(-5)).toBe("0.0 МБ");
  });

  it("accepts images within per-file 10 MiB and per-turn 48 MiB limits and ignores non-images", () => {
    expect(
      validateInlineImageBudget([
        { name: "archive.zip", sizeBytes: 200 * 1024 * 1024, mimeType: "application/zip" },
        { name: "a.png", sizeBytes: MAX_INLINE_IMAGE_BYTES, mimeType: "image/png" },
        { name: "b.jpg", sizeBytes: MAX_INLINE_IMAGE_BYTES, mimeType: "image/jpeg" },
        { name: "c.webp", sizeBytes: MAX_INLINE_IMAGE_BYTES, mimeType: "image/webp" },
        { name: "d.png", sizeBytes: MAX_INLINE_IMAGE_BYTES, mimeType: "image/png" },
        { name: "e.png", sizeBytes: 8 * 1024 * 1024, mimeType: "image/png" },
      ]),
    ).toEqual({ ok: true });
  });

  it("rejects individual images exceeding 10 MiB with actual size and offending indices", () => {
    const single = validateInlineImageBudget([
      { name: "notes.txt", sizeBytes: 50 * 1024 * 1024, mimeType: "text/plain" },
      { name: "huge-shot.png", sizeBytes: Math.round(12.4 * 1024 * 1024), mimeType: "image/png" },
    ]);
    expect(single.ok).toBe(false);
    if (!single.ok) {
      expect(single.offendingIndices).toEqual([1]);
      expect(single.message).toContain("huge-shot.png");
      expect(single.message).toContain("12.4 МБ");
      expect(single.message).toContain("10 МБ");
    }

    const multi = validateInlineImageBudget([
      { name: "a.png", sizeBytes: MAX_INLINE_IMAGE_BYTES + 100, mimeType: "image/png" },
      { name: "b.png", sizeBytes: MAX_INLINE_IMAGE_BYTES + 200, mimeType: "image/png" },
    ]);
    expect(multi.ok).toBe(false);
    if (!multi.ok) {
      expect(multi.offendingIndices).toEqual([0, 1]);
      expect(multi.message).toContain("и ещё 1");
      expect(multi.message).toContain("10 МБ");
    }
  });

  it("rejects cumulative inline images exceeding 48 MiB with total size and overflowing indices", () => {
    const res = validateInlineImageBudget([
      { name: "log.txt", sizeBytes: 100 * 1024 * 1024, mimeType: "text/plain" },
      { name: "1.png", sizeBytes: 10 * 1024 * 1024, mimeType: "image/png" },
      { name: "2.png", sizeBytes: 10 * 1024 * 1024, mimeType: "image/png" },
      { name: "3.png", sizeBytes: 10 * 1024 * 1024, mimeType: "image/png" },
      { name: "4.png", sizeBytes: 10 * 1024 * 1024, mimeType: "image/png" },
      { name: "5.png", sizeBytes: 9 * 1024 * 1024, mimeType: "image/png" },
    ]);
    expect(res.ok).toBe(false);
    if (!res.ok) {
      expect(res.offendingIndices).toEqual([5]);
      expect(res.message).toContain("49.0 МБ");
      expect(res.message).toContain("48 МБ");
    }
    expect(MAX_TURN_INLINE_IMAGE_BYTES).toBe(48 * 1024 * 1024);
  });

  it("uses consistent Russian terminology in 413 payload messages", () => {
    expect(PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE).toContain("удалённая машина");
    expect(PAYLOAD_TOO_LARGE_UPLOAD_MESSAGE).not.toContain("нода");
    expect(PAYLOAD_TOO_LARGE_INPUT_MESSAGE).toContain("удалённая машина");
    expect(PAYLOAD_TOO_LARGE_INPUT_MESSAGE).not.toContain("нода");
    expect(PAYLOAD_TOO_LARGE_INPUT_MESSAGE).not.toContain("кадр");
  });
});
