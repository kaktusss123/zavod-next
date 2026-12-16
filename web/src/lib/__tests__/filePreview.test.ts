import { describe, expect, it } from "vitest";
import indexHtml from "../../../index.html?raw";
import {
  buildFileContentUrl,
  classifyFilePreview,
  detectHtmlExternalAssets,
  formatViewerFileSize,
  resolveInitialViewMode,
  supportsModeToggle,
  supportsOpenInNewTab,
} from "../filePreview.js";

describe("filePreview", () => {
  it("classifies HTML, Markdown, SVG, raster images, binaries, and code accurately", () => {
    expect(classifyFilePreview("/mnt/data/report.html", { binary: false })).toBe("html");
    expect(classifyFilePreview("index.HTM", { binary: false })).toBe("html");
    expect(classifyFilePreview("docs/SPEC.md", { binary: false })).toBe("markdown");
    expect(classifyFilePreview("chart.svg", { binary: false })).toBe("svg");
    expect(classifyFilePreview("shot.png", { binary: true })).toBe("image");
    expect(classifyFilePreview("photo.WEBP", { binary: true })).toBe("image");
    expect(classifyFilePreview("archive.tar.gz", { binary: true })).toBe("binary");
    expect(classifyFilePreview("report.html", { binary: true })).toBe("binary");
    expect(classifyFilePreview("main.go", { binary: false })).toBe("code");
  });

  it("chooses preview by default for clean renderable docs and code when targeting a line, query, or git ref", () => {
    expect(
      resolveInitialViewMode("html", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: false,
      }),
    ).toBe("preview");
    expect(
      resolveInitialViewMode("html", {
        hasTargetLine: true,
        hasInFileQuery: false,
        hasRef: false,
      }),
    ).toBe("code");
    expect(
      resolveInitialViewMode("markdown", {
        hasTargetLine: false,
        hasInFileQuery: true,
        hasRef: false,
      }),
    ).toBe("code");
    expect(
      resolveInitialViewMode("svg", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: true,
      }),
    ).toBe("code");
    expect(
      resolveInitialViewMode("html", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: false,
        preferCode: true,
      }),
    ).toBe("code");
    expect(
      resolveInitialViewMode("markdown", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: false,
        preferCode: true,
      }),
    ).toBe("code");
    expect(
      resolveInitialViewMode("image", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: true,
      }),
    ).toBe("preview");
    expect(
      resolveInitialViewMode("code", {
        hasTargetLine: false,
        hasInFileQuery: false,
        hasRef: false,
      }),
    ).toBe("code");
  });

  it("reports mode-toggle and open-in-tab capabilities per kind", () => {
    expect(supportsModeToggle("html")).toBe(true);
    expect(supportsModeToggle("markdown")).toBe(true);
    expect(supportsModeToggle("svg")).toBe(true);
    expect(supportsModeToggle("image")).toBe(false);
    expect(supportsModeToggle("binary")).toBe(false);
    expect(supportsModeToggle("code")).toBe(false);

    expect(supportsOpenInNewTab("html")).toBe(true);
    expect(supportsOpenInNewTab("svg")).toBe(true);
    expect(supportsOpenInNewTab("image")).toBe(true);
    expect(supportsOpenInNewTab("markdown")).toBe(false);
    expect(supportsOpenInNewTab("binary")).toBe(false);
    expect(supportsOpenInNewTab("code")).toBe(false);
  });

  it("detects external/relative HTML assets while ignoring self-contained inline/data URLs", () => {
    const selfContained = `<!doctype html><html><head><style>body{color:#fff}</style></head><body><img src="data:image/png;base64,AAA"><a href="#s1">Jump</a><script>console.log(1)</script></body></html>`;
    expect(detectHtmlExternalAssets(selfContained)).toBe(false);

    expect(
      detectHtmlExternalAssets(`<link rel="stylesheet" href="./styles.css">`),
    ).toBe(true);
    expect(
      detectHtmlExternalAssets(`<script src="https://cdn.example.com/chart.js"></script>`),
    ).toBe(true);
    expect(detectHtmlExternalAssets(`<img src="/assets/logo.png">`)).toBe(true);
  });

  it("builds encoded file content URLs with optional ref and reload nonce", () => {
    expect(
      buildFileContentUrl({
        nodeId: "node/1",
        sessionId: "sess-1",
        path: "/mnt/data/отчёт.html",
        ref: "abc1234",
        mode: "preview",
        reloadSeq: 2,
      }),
    ).toBe(
      "/api/nodes/node%2F1/sessions/sess-1/file/content?path=%2Fmnt%2Fdata%2F%D0%BE%D1%82%D1%87%D1%91%D1%82.html&mode=preview&ref=abc1234&_r=2",
    );
  });

  it("formats byte sizes cleanly including gigabyte files", () => {
    expect(formatViewerFileSize(512)).toBe("512 Б");
    expect(formatViewerFileSize(2048)).toBe("2.0 КБ");
    expect(formatViewerFileSize(5 * 1024 * 1024)).toBe("5.0 МБ");
    expect(formatViewerFileSize(2.5 * 1024 * 1024 * 1024)).toBe("2.50 ГБ");
  });

  it("allows same-origin preview iframes in web/index.html while keeping external frames blocked", () => {
    const doc = new DOMParser().parseFromString(indexHtml, "text/html");
    const meta = doc.querySelector('meta[http-equiv="Content-Security-Policy"]');
    expect(meta?.getAttribute("content")).toBe("frame-src 'self'");
  });
});
