// @vitest-environment jsdom
import { mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FileContent } from "../../../gen/client.js";
import FileViewerModal from "../FileViewerModal.svelte";

async function flushAll(): Promise<void> {
  await tick();
  await Promise.resolve();
  await tick();
}

describe("FileViewerModal preview, fullscreen, and download", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    host.remove();
  });

  it("opens HTML in sandboxed preview by default, toggles to code via icon switch, and collapses fullscreen on first Escape", async () => {
    const onClose = vi.fn();
    const htmlFile: FileContent = {
      path: "/mnt/data/ai-network/report.html",
      content: "<!doctype html><html><body><h1>Отчёт</h1></body></html>",
      sizeBytes: 56,
      binary: false,
      truncated: false,
    };

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: htmlFile,
        nodeId: "fleet-node",
        sessionId: "sess-1",
        requestedPath: htmlFile.path,
        onClose,
      },
    });

    try {
      await flushAll();

      // Default mode is preview with strict sandboxed iframe pointing to /file/content?mode=preview.
      const frame = document.querySelector<HTMLIFrameElement>(
        '[data-testid="file-viewer-html-frame"]',
      );
      expect(frame).not.toBeNull();
      expect(frame?.getAttribute("sandbox")).toBe(
        "allow-scripts allow-popups allow-popups-to-escape-sandbox",
      );
      expect(frame?.getAttribute("src")).toContain(
        "/api/nodes/fleet-node/sessions/sess-1/file/content?",
      );
      expect(frame?.getAttribute("src")).toContain("mode=preview");

      // Icon-only segmented control + icon-only download + new-tab link + expand button exist without verbose text labels.
      const previewTab = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-mode-preview"]',
      )!;
      const codeTab = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-mode-code"]',
      )!;
      const downloadBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-download-btn"]',
      )!;
      const newTabLink = document.querySelector<HTMLAnchorElement>(
        '[data-testid="file-viewer-new-tab-link"]',
      )!;
      const expandBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-expand-btn"]',
      )!;

      expect(previewTab.getAttribute("aria-selected")).toBe("true");
      expect(previewTab.textContent?.trim()).toBe("");
      expect(codeTab.textContent?.trim()).toBe("");
      expect(downloadBtn.textContent?.trim()).toBe("");
      expect(newTabLink.getAttribute("target")).toBe("_blank");
      expect(newTabLink.getAttribute("rel")).toBe("noopener noreferrer");

      // In-file search icon is hidden in HTML preview mode.
      expect(document.querySelector('[data-testid="file-viewer-search-btn"]')).toBeNull();

      // Expand to fullscreen keeps the same iframe mounted; first Escape collapses back to drawer without closing modal.
      expandBtn.click();
      await flushAll();
      const modal = document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]')!;
      expect(modal.dataset.expanded).toBe("true");
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBe(frame);

      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(modal.dataset.expanded).toBe("false");
      expect(onClose).not.toHaveBeenCalled();

      // Switch to Code mode -> shows source table and in-file search button.
      codeTab.click();
      await flushAll();
      expect(codeTab.getAttribute("aria-selected")).toBe("true");
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBeNull();
      expect(document.querySelector('[data-testid="file-viewer-search-btn"]')).not.toBeNull();
      expect(modal.textContent).toContain("<!doctype html>");

      // Second Escape (from drawer mode) closes the modal.
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(onClose).toHaveBeenCalledTimes(1);
    } finally {
      await unmount(mounted);
    }
  });

  it("opens HTML in code mode when a target line is requested", async () => {
    const htmlFile: FileContent = {
      path: "/mnt/data/report.html",
      content: "line1\nline2\nline3",
      sizeBytes: 17,
      binary: false,
      truncated: false,
    };
    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: htmlFile,
        nodeId: "n1",
        sessionId: "s1",
        requestedPath: htmlFile.path,
        lineResolution: { status: "exact", line: 2, warning: null },
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBeNull();
      expect(
        document
          .querySelector('[data-testid="file-viewer-mode-code"]')
          ?.getAttribute("aria-selected"),
      ).toBe("true");
      expect(document.querySelector('[data-testid="file-viewer-target-line"]')).not.toBeNull();
    } finally {
      await unmount(mounted);
    }
  });

  it("renders scriptless sandbox iframe for SVG, MarkdownBody for Markdown, and zoomable stage for raster images", async () => {
    const svgFile: FileContent = {
      path: "chart.svg",
      content: "<svg></svg>",
      sizeBytes: 11,
      binary: false,
      truncated: false,
    };
    const mountedSvg = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: svgFile,
        nodeId: "n1",
        sessionId: "s1",
        requestedPath: svgFile.path,
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      const svgFrame = document.querySelector<HTMLIFrameElement>(
        '[data-testid="file-viewer-svg-frame"]',
      );
      expect(svgFrame).not.toBeNull();
      expect(svgFrame?.getAttribute("sandbox")).toBe("");
    } finally {
      await unmount(mountedSvg);
    }

    const onOpenFileLink = vi.fn();
    const mdFile: FileContent = {
      path: "docs/SPEC.md",
      content: "# Заголовок\n\nСм. [отчёт](report.html).",
      sizeBytes: 42,
      binary: false,
      truncated: false,
    };
    const mountedMd = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: mdFile,
        nodeId: "n1",
        sessionId: "s1",
        requestedPath: mdFile.path,
        onOpenFileLink,
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      const mdPreview = document.querySelector('[data-testid="file-viewer-markdown-preview"]');
      expect(mdPreview?.querySelector("h1")?.textContent).toBe("Заголовок");
      const link = mdPreview?.querySelector<HTMLAnchorElement>("a[data-zavod-file-href]");
      expect(link).not.toBeNull();
      link!.click();
      expect(onOpenFileLink).toHaveBeenCalledWith("report.html", link);
    } finally {
      await unmount(mountedMd);
    }

    const imgFile: FileContent = {
      path: "/tmp/shot.png",
      content: "",
      sizeBytes: 4096,
      binary: true,
      truncated: false,
    };
    const mountedImg = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: imgFile,
        nodeId: "n1",
        sessionId: "s1",
        requestedPath: imgFile.path,
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-image-preview"]')).not.toBeNull();
      expect(document.querySelector('[data-testid="file-viewer-mode-preview"]')).toBeNull();
      const zoomIn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-zoom-in"]',
      )!;
      zoomIn.click();
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-zoom-value"]')?.textContent?.trim()).toBe(
        "125%",
      );
    } finally {
      await unmount(mountedImg);
    }
  });

  it("renders binary artifact card with download action and surfaces inline error recovery when HEAD fails", async () => {
    const fetchMock = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(new Response(null, { status: 503 }))
      .mockResolvedValueOnce(new Response(null, { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => {});

    const binFile: FileContent = {
      path: "/mnt/data/capture.pcap.gz",
      content: "",
      sizeBytes: 15 * 1024 * 1024,
      binary: true,
      truncated: false,
    };
    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: binFile,
        nodeId: "fleet",
        sessionId: "sess-1",
        requestedPath: binFile.path,
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const card = document.querySelector('[data-testid="file-viewer-binary-card"]');
      expect(card?.textContent).toContain("capture.pcap.gz");
      expect(card?.textContent).toContain("15.0 МБ");

      const dlBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-binary-download-btn"]',
      )!;
      dlBtn.click();
      await flushAll();

      // 503 surfaces non-destructive inline error banner without losing binary card.
      const errBanner = document.querySelector('[data-testid="file-viewer-download-error"]');
      expect(errBanner).not.toBeNull();
      expect(errBanner?.textContent).toContain("Узел не отвечает");
      expect(clickSpy).not.toHaveBeenCalled();

      // Retry succeeds with 200 HEAD and triggers native streaming <a download> click.
      dlBtn.click();
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-download-error"]')).toBeNull();
      expect(clickSpy).toHaveBeenCalledTimes(1);
    } finally {
      await unmount(mounted);
    }
  });
});
