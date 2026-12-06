import { describe, expect, it, vi } from "vitest";
import {
  loadAttachmentPreview,
  MAX_IMAGE_PREVIEW_BYTES,
  MAX_TEXT_PREVIEW_BYTES,
  revokePreviewContent,
} from "../attachmentPreview.js";
import {
  buildMaterialPopupItems,
  findCursorTrigger,
  formatBacktickPath,
  replaceTextRange,
} from "../composerTriggers.js";

describe("composerTriggers", () => {
  it.each([
    { text: "@", cursor: 1, expected: { trigger: "@", start: 0, end: 1, query: "" } },
    { text: "check @app", cursor: 10, expected: { trigger: "@", start: 6, end: 10, query: "app" } },
    { text: "(@repo/src) tail", cursor: 10, expected: { trigger: "@", start: 1, end: 10, query: "repo/src" } },
    { text: "user@example.com", cursor: 16, expected: null },
    { text: "hello @foo bar", cursor: 14, expected: null },
  ])("detects cursor trigger for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@"])).toEqual(expected);
  });

  it("replaces only the active token and formats paths safely in backticks", () => {
    const res = replaceTextRange(
      "Look at @app please",
      8,
      12,
      formatBacktickPath("/work/my app"),
    );
    expect(res).toEqual({
      text: "Look at `/work/my app` please",
      cursor: 22,
    });
    expect(formatBacktickPath("/work/a`b")).toBe("``/work/a`b``");
  });

  it("explains draft vs session upload behavior and hides @ popup when nothing matches", () => {
    const draftItems = buildMaterialPopupItems({
      mode: "draft",
      projects: [{ path: "/work/app" }],
      query: "",
      canPickFile: true,
      openedByTrigger: false,
    });
    expect(draftItems.map((i) => i.kind)).toEqual(["project-path", "local-file"]);
    expect(draftItems[1].detail).toContain("Локальный выбор до создания сессии");

    const sessionItems = buildMaterialPopupItems({
      mode: "session",
      projects: [{ path: "/srv/api", name: "api" }],
      query: "",
      canPickFile: true,
      openedByTrigger: false,
    });
    expect(sessionItems[1].detail).toContain("Сразу загружается в папку сессии");

    const emptyTrigger = buildMaterialPopupItems({
      mode: "draft",
      projects: [{ path: "/work/app" }],
      query: "zzz-no-match",
      canPickFile: true,
      openedByTrigger: true,
    });
    expect(emptyTrigger).toEqual([]);
  });
});

describe("attachmentPreview", () => {
  it("renders SVG and HTML strictly as plain text and bounds text reads to MAX_TEXT_PREVIEW_BYTES", async () => {
    const svg = new File(['<svg onload="alert(1)"></svg>'], "icon.svg", {
      type: "image/svg+xml",
    });
    const svgPreview = await loadAttachmentPreview({ name: svg.name, file: svg });
    expect(svgPreview.kind).toBe("text");
    if (svgPreview.kind === "text") {
      expect(svgPreview.text).toContain("<svg");
      expect(svgPreview.truncated).toBe(false);
    }

    const html = new File(["<script>alert(1)</script>"], "page.html", {
      type: "text/html",
    });
    const htmlPreview = await loadAttachmentPreview({ name: html.name, file: html });
    expect(htmlPreview.kind).toBe("text");

    const oversized = new File(["a".repeat(MAX_TEXT_PREVIEW_BYTES + 2048)], "big.log", {
      type: "text/plain",
    });
    const bigPreview = await loadAttachmentPreview({ name: oversized.name, file: oversized });
    expect(bigPreview.kind).toBe("text");
    if (bigPreview.kind === "text") {
      expect(bigPreview.truncated).toBe(true);
      expect(bigPreview.previewBytes).toBe(MAX_TEXT_PREVIEW_BYTES);
      expect(bigPreview.totalBytes).toBe(MAX_TEXT_PREVIEW_BYTES + 2048);
    }
  });

  it("handles safe raster images with object URL revocation, binary files, size limits, and missing files", async () => {
    const urlObj = URL as unknown as Record<string, unknown>;
    const hasCreate = Object.prototype.hasOwnProperty.call(URL, "createObjectURL");
    const hasRevoke = Object.prototype.hasOwnProperty.call(URL, "revokeObjectURL");
    const origCreate = urlObj.createObjectURL;
    const origRevoke = urlObj.revokeObjectURL;
    const createStub = vi.fn(() => "blob:preview-1");
    const revokeStub = vi.fn();
    Object.defineProperty(URL, "createObjectURL", {
      configurable: true,
      writable: true,
      value: createStub,
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      configurable: true,
      writable: true,
      value: revokeStub,
    });

    try {
      const png = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", {
        type: "image/png",
      });
      const imgPreview = await loadAttachmentPreview({ name: png.name, file: png });
      expect(imgPreview).toMatchObject({ kind: "image", objectUrl: "blob:preview-1" });
      expect(createStub).toHaveBeenCalledTimes(1);
      revokePreviewContent(imgPreview);
      expect(revokeStub).toHaveBeenCalledWith("blob:preview-1");

      const hugePng = new File(["x"], "huge.png", { type: "image/png" });
      Object.defineProperty(hugePng, "size", { value: MAX_IMAGE_PREVIEW_BYTES + 1 });
      const hugeRes = await loadAttachmentPreview({ name: hugePng.name, file: hugePng });
      expect(hugeRes.kind).toBe("unsupported");

      const bin = new File([new Uint8Array([0x00, 0x01, 0x02])], "blob.bin", {
        type: "application/octet-stream",
      });
      expect((await loadAttachmentPreview({ name: bin.name, file: bin })).kind).toBe("unsupported");

      const missing = await loadAttachmentPreview({
        name: "lost.txt",
        file: null,
        unavailableReason: "Недоступно после перезагрузки",
      });
      expect(missing).toEqual({
        kind: "unavailable",
        reason: "Недоступно после перезагрузки",
      });
    } finally {
      if (hasCreate) {
        Object.defineProperty(URL, "createObjectURL", {
          configurable: true,
          writable: true,
          value: origCreate,
        });
      } else {
        delete urlObj.createObjectURL;
      }
      if (hasRevoke) {
        Object.defineProperty(URL, "revokeObjectURL", {
          configurable: true,
          writable: true,
          value: origRevoke,
        });
      } else {
        delete urlObj.revokeObjectURL;
      }
    }
  });
});
