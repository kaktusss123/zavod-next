// @vitest-environment jsdom
import { mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FileContent } from "../../../gen/client.js";
import { ClipboardCopyController } from "../../../lib/clipboardCopy.svelte.js";
import MarkdownBody from "../../ui/MarkdownBody.svelte";
import FileViewerModal from "../FileViewerModal.svelte";
import { createFileViewerPreviewState } from "./fileViewerPreviewState.svelte.js";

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

  it("aborts in-flight download preflight when switching files so stale HEAD responses never download the wrong file or leak errors", async () => {
    const firstHead: { resolve: ((res: Response) => void) | null } = { resolve: null };
    let firstSignal: AbortSignal | undefined;
    const fetchMock = vi.fn<typeof fetch>().mockImplementation((_input, init) => {
      firstSignal = init?.signal ?? undefined;
      return new Promise<Response>((resolve) => {
        firstHead.resolve = resolve;
      });
    });
    vi.stubGlobal("fetch", fetchMock);

    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, "click")
      .mockImplementation(() => {});

    const fileA: FileContent = {
      path: "/mnt/data/report-a.html",
      content: "<h1>A</h1>",
      sizeBytes: 10,
      binary: false,
      truncated: false,
    };
    const fileB: FileContent = {
      path: "/mnt/data/report-b.html",
      content: "<h1>B</h1>",
      sizeBytes: 10,
      binary: false,
      truncated: false,
    };

    const state = createFileViewerPreviewState({
      open: true,
      file: fileA,
      requestedPath: fileA.path,
      preferCode: false,
      lineResolution: null,
    });

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        get open() {
          return state.open;
        },
        loading: false,
        error: null,
        get file() {
          return state.file;
        },
        nodeId: "fleet",
        sessionId: "sess-1",
        get requestedPath() {
          return state.requestedPath;
        },
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const dlBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-download-btn"]',
      )!;
      dlBtn.click();
      await flushAll();
      expect(fetchMock).toHaveBeenCalledTimes(1);
      expect(firstSignal?.aborted).toBe(false);

      // Switch to File B while File A's HEAD preflight is still pending.
      state.file = fileB;
      state.requestedPath = fileB.path;
      await flushAll();
      expect(firstSignal?.aborted).toBe(true);

      // Resolve File A's stale HEAD response with 200 OK — must be completely ignored.
      firstHead.resolve?.(new Response(null, { status: 200 }));
      await flushAll();
      expect(clickSpy).not.toHaveBeenCalled();
      expect(document.querySelector('[data-testid="file-viewer-download-error"]')).toBeNull();
    } finally {
      await unmount(mounted);
    }
  });

  it("defaults to code when preferCode is set, switches open preview to code on missing target line, and shows truncation notice on Markdown preview", async () => {
    const htmlFile: FileContent = {
      path: "/repo/report.html",
      content: "<h1>Report</h1>",
      sizeBytes: 15,
      binary: false,
      truncated: false,
    };
    const state = createFileViewerPreviewState({
      open: true,
      file: htmlFile,
      requestedPath: htmlFile.path,
      preferCode: true,
      lineResolution: null,
    });

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        get file() {
          return state.file;
        },
        nodeId: "n1",
        sessionId: "s1",
        get requestedPath() {
          return state.requestedPath;
        },
        get preferCode() {
          return state.preferCode;
        },
        get lineResolution() {
          return state.lineResolution;
        },
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      // Opened from Changes diff (preferCode: true) -> defaults to code mode.
      expect(
        document
          .querySelector('[data-testid="file-viewer-mode-code"]')
          ?.getAttribute("aria-selected"),
      ).toBe("true");
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBeNull();

      // Switch to normal open (preferCode: false) -> defaults to preview.
      state.preferCode = false;
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).not.toBeNull();

      // Re-target already-open preview file to a missing target line -> switches to code and shows warning.
      state.lineResolution = {
        status: "missing",
        requestedLine: 500,
        warning: "Строка 500 выходит за пределы файла",
      };
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-html-frame"]')).toBeNull();
      expect(
        document
          .querySelector('[data-testid="file-viewer-mode-code"]')
          ?.getAttribute("aria-selected"),
      ).toBe("true");
      expect(document.body.textContent).toContain("Строка 500 выходит за пределы файла");

      // Truncated Markdown preview (> 2 MiB) shows truncated badge and download banner while staying in preview.
      state.lineResolution = null;
      state.file = {
        path: "/repo/large.md",
        content: "# Huge Doc\n\nTruncated content",
        sizeBytes: 3 * 1024 * 1024,
        binary: false,
        truncated: true,
      };
      state.requestedPath = "/repo/large.md";
      await flushAll();
      expect(document.querySelector('[data-testid="file-viewer-markdown-preview"]')).not.toBeNull();
      expect(document.querySelector('[data-testid="file-viewer-truncated-banner"]')).not.toBeNull();
    } finally {
      await unmount(mounted);
    }
  });

  it("always prevents default navigation on MarkdownBody file links even when onOpenFileLink is omitted", async () => {
    const mounted = mount(MarkdownBody, {
      target: host,
      props: {
        content:
          "Open [report](/mnt/data/ai-network/report.html) or visit [docs](https://example.com/docs).",
      },
    });

    try {
      await flushAll();
      const fileLink = host.querySelector<HTMLAnchorElement>("a[data-zavod-file-href]");
      expect(fileLink).not.toBeNull();
      const fileClick = new MouseEvent("click", { bubbles: true, cancelable: true });
      fileLink!.dispatchEvent(fileClick);
      expect(fileClick.defaultPrevented).toBe(true);

      const externalLink = host.querySelector<HTMLAnchorElement>(
        'a[href="https://example.com/docs"]',
      );
      expect(externalLink).not.toBeNull();
      const externalClick = new MouseEvent("click", { bubbles: true, cancelable: true });
      externalLink!.dispatchEvent(externalClick);
      expect(externalClick.defaultPrevented).toBe(false);
    } finally {
      await unmount(mounted);
    }
  });

  it("copies the full file path from the header with feedback and resets on timer or file switch", async () => {
    vi.useFakeTimers();
    const originalClipboard = navigator.clipboard;
    const writeText = vi.fn<(text: string) => Promise<void>>().mockResolvedValue(undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const sessionDir = "/Users/dev/.zavod-next/sessions/01a2a886-9ff6-7392-80ab-adf09efcf571";
    const fileA: FileContent = {
      path: `${sessionDir}/Oblako-na-noutbuke-Bare-Metal.mp4`,
      content: "",
      sizeBytes: 12 * 1024 * 1024,
      binary: true,
      truncated: false,
    };
    const fileB: FileContent = {
      path: `${sessionDir}/notes.md`,
      content: "# Notes",
      sizeBytes: 7,
      binary: false,
      truncated: false,
    };
    const state = createFileViewerPreviewState({
      open: true,
      file: fileA,
      requestedPath: fileA.path,
      preferCode: false,
      lineResolution: null,
    });

    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        get open() {
          return state.open;
        },
        loading: false,
        error: null,
        get file() {
          return state.file;
        },
        nodeId: "local",
        sessionId: "01a2a886-9ff6-7392-80ab-adf09efcf571",
        get requestedPath() {
          return state.requestedPath;
        },
        root: {
          nodeId: "local",
          nodeEpoch: null,
          sessionId: "01a2a886-9ff6-7392-80ab-adf09efcf571",
          rootKind: "session",
          projectName: null,
          bindingId: null,
          canonicalPath: sessionDir,
          addedAt: null,
        },
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();

      const copyBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-copy-path-btn"]',
      )!;
      expect(copyBtn).not.toBeNull();
      expect(copyBtn.dataset.copyState).toBe("idle");
      expect(copyBtn.getAttribute("aria-label")).toBe("Скопировать путь");

      // Click copies the full absolute path, even though header shows relative basename.
      copyBtn.click();
      await flushAll();
      expect(writeText).toHaveBeenCalledWith(fileA.path);
      expect(copyBtn.dataset.copyState).toBe("copied");
      expect(copyBtn.getAttribute("aria-label")).toBe("Путь скопирован");
      expect(
        document.querySelector('[data-testid="file-viewer-modal"] [role="status"]')?.textContent,
      ).toContain("Путь скопирован");

      // After 2000ms timer, feedback resets cleanly to idle.
      vi.advanceTimersByTime(2000);
      await flushAll();
      expect(copyBtn.dataset.copyState).toBe("idle");
      expect(copyBtn.getAttribute("aria-label")).toBe("Скопировать путь");

      // Switching files immediately clears an active copied state.
      copyBtn.click();
      await flushAll();
      expect(copyBtn.dataset.copyState).toBe("copied");

      state.file = fileB;
      state.requestedPath = fileB.path;
      await flushAll();
      expect(copyBtn.dataset.copyState).toBe("idle");

      copyBtn.click();
      await flushAll();
      expect(writeText).toHaveBeenLastCalledWith(fileB.path);
    } finally {
      await unmount(mounted);
      Object.defineProperty(navigator, "clipboard", {
        value: originalClipboard,
        configurable: true,
      });
      vi.useRealTimers();
    }
  });

  it("falls back to execCommand inside Dialog.Content when navigator.clipboard is unavailable", async () => {
    const originalClipboard = navigator.clipboard;
    const originalExecCommand = document.execCommand;
    Object.defineProperty(navigator, "clipboard", {
      value: undefined,
      configurable: true,
    });

    let appendedInsideDialog = false;
    let copiedText = "";
    const execCommandMock = vi.fn().mockImplementation((cmd: string) => {
      if (cmd !== "copy") return false;
      const modal = document.querySelector<HTMLElement>('[data-testid="file-viewer-modal"]');
      const ta = modal?.querySelector<HTMLTextAreaElement>("textarea");
      appendedInsideDialog = Boolean(ta);
      copiedText = ta?.value ?? "";
      return true;
    });
    document.execCommand = execCommandMock;

    const fullPath = "/Users/dev/repos/zavod-next/web/src/App.svelte";
    const mounted = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        file: {
          path: fullPath,
          content: "<script></script>",
          sizeBytes: 17,
          binary: false,
          truncated: false,
        },
        requestedPath: fullPath,
        root: {
          nodeId: "local",
          nodeEpoch: null,
          sessionId: "s1",
          rootKind: "project",
          projectName: "zavod-next",
          bindingId: "bind-1",
          canonicalPath: "/Users/dev/repos/zavod-next",
          addedAt: "2026-01-01T00:00:00Z",
        },
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();
      const copyBtn = document.querySelector<HTMLButtonElement>(
        '[data-testid="file-viewer-copy-path-btn"]',
      )!;
      copyBtn.focus();
      copyBtn.click();
      await flushAll();

      expect(execCommandMock).toHaveBeenCalledWith("copy");
      expect(appendedInsideDialog).toBe(true);
      expect(copiedText).toBe(fullPath);
      expect(copyBtn.dataset.copyState).toBe("copied");
      expect(
        document.querySelector('[data-testid="file-viewer-modal"] textarea'),
      ).toBeNull();
      expect(document.activeElement).toBe(copyBtn);
    } finally {
      await unmount(mounted);
      Object.defineProperty(navigator, "clipboard", {
        value: originalClipboard,
        configurable: true,
      });
      document.execCommand = originalExecCommand;
    }
  });

  it("surfaces a selectable manual-copy recovery banner on clipboard failure and hides copy button during ambiguous root picking", async () => {
    vi.useFakeTimers();
    const originalClipboard = navigator.clipboard;
    const originalExecCommand = document.execCommand;
    try {
      const writeText = vi
        .fn<(text: string) => Promise<void>>()
        .mockRejectedValueOnce(new Error("Permission denied"))
        .mockResolvedValueOnce(undefined);
      Object.defineProperty(navigator, "clipboard", {
        value: { writeText },
        configurable: true,
      });
      document.execCommand = vi.fn().mockReturnValue(false);

      const fullPath = "/Users/dev/.zavod-next/sessions/s1/recording.mp4";
      const mounted = mount(FileViewerModal, {
        target: host,
        props: {
          open: true,
          loading: false,
          error: "Файл недоступен",
          file: null,
          requestedPath: fullPath,
          isPhone: true,
          onClose: vi.fn(),
        },
      });

      try {
        await flushAll();
        // Even on load error and phone layout, copy button stays available with 44x44 touch target.
        const copyBtn = document.querySelector<HTMLButtonElement>(
          '[data-testid="file-viewer-copy-path-btn"]',
        )!;
        expect(copyBtn).not.toBeNull();
        expect(copyBtn.className).toContain("h-11");
        expect(copyBtn.className).toContain("w-11");

        copyBtn.click();
        await flushAll();

        expect(copyBtn.dataset.copyState).toBe("error");
        const errBanner = document.querySelector<HTMLElement>(
          '[data-testid="file-viewer-copy-path-error"]',
        );
        expect(errBanner).not.toBeNull();
        expect(
          errBanner?.querySelector('[data-testid="file-viewer-copy-path-fallback"]')?.textContent,
        ).toBe(fullPath);

        // Recovery banner remains visible after the 2000ms button-icon reset so user can select manually.
        vi.advanceTimersByTime(2500);
        await flushAll();
        expect(copyBtn.dataset.copyState).toBe("idle");
        expect(
          document.querySelector('[data-testid="file-viewer-copy-path-error"]'),
        ).not.toBeNull();

        // Retry succeeds, clears the error banner, and restores focus to the copy button.
        const retryBtn = errBanner?.querySelector<HTMLButtonElement>("button");
        retryBtn?.focus();
        retryBtn?.click();
        await flushAll();
        expect(copyBtn.dataset.copyState).toBe("copied");
        expect(
          document.querySelector('[data-testid="file-viewer-copy-path-error"]'),
        ).toBeNull();
        expect(document.activeElement).toBe(copyBtn);
      } finally {
        await unmount(mounted);
      }

      // Ambiguous candidates state hides the copy button until a concrete root is chosen.
      const mountedAmbiguous = mount(FileViewerModal, {
        target: host,
        props: {
          open: true,
          loading: false,
          error: null,
          file: null,
          requestedPath: "README.md",
          ambiguousCandidates: [
            {
              fullPath: "/repos/a/README.md",
              relativePath: "README.md",
              rootKind: "project",
              projectName: "a",
              bindingId: "bind-a",
              canonicalPath: "/repos/a",
              addedAt: "2026-01-01T00:00:00Z",
              line: null,
            },
            {
              fullPath: "/repos/b/README.md",
              relativePath: "README.md",
              rootKind: "project",
              projectName: "b",
              bindingId: "bind-b",
              canonicalPath: "/repos/b",
              addedAt: "2026-01-01T00:00:00Z",
              line: null,
            },
          ],
          onClose: vi.fn(),
        },
      });

      try {
        await flushAll();
        expect(
          document.querySelector('[data-testid="file-viewer-copy-path-btn"]'),
        ).toBeNull();
      } finally {
        await unmount(mountedAmbiguous);
      }
    } finally {
      Object.defineProperty(navigator, "clipboard", {
        value: originalClipboard,
        configurable: true,
      });
      document.execCommand = originalExecCommand;
      vi.useRealTimers();
    }
  });

  it("skips fallback execCommand when a superseded ClipboardCopyController attempt rejects late", async () => {
    const originalClipboard = navigator.clipboard;
    const originalExecCommand = document.execCommand;
    const execCommand = vi.fn().mockReturnValue(true);
    document.execCommand = execCommand;

    let rejectFirst!: (reason?: unknown) => void;
    let resolveSecond!: () => void;
    const writeText = vi
      .fn<(text: string) => Promise<void>>()
      .mockImplementationOnce(
        () =>
          new Promise<void>((_resolve, reject) => {
            rejectFirst = reject;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise<void>((resolve) => {
            resolveSecond = resolve;
          }),
      );

    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });

    const ctrl = new ClipboardCopyController(2000);
    try {
      const p1 = ctrl.copy("/path/old.mp4", "path", { fallbackContainer: host });
      const p2 = ctrl.copy("/path/new.mp4", "path", { fallbackContainer: host });

      resolveSecond();
      expect(await p2).toBe(true);
      expect(ctrl.getStatus("path")).toBe("copied");

      rejectFirst(new Error("late failure"));
      expect(await p1).toBe(false);
      expect(execCommand).not.toHaveBeenCalled();
      expect(ctrl.getStatus("path")).toBe("copied");
    } finally {
      ctrl.destroy();
      Object.defineProperty(navigator, "clipboard", {
        value: originalClipboard,
        configurable: true,
      });
      document.execCommand = originalExecCommand;
    }
  });
});
