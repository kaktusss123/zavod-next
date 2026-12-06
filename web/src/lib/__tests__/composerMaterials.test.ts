import { describe, expect, it, vi } from "vitest";
import {
  loadAttachmentPreview,
  MAX_IMAGE_PREVIEW_BYTES,
  MAX_TEXT_PREVIEW_BYTES,
  revokePreviewContent,
} from "../attachmentPreview.js";
import {
  buildCommandPopupItems,
  buildMaterialPopupItems,
  findCursorTrigger,
  formatBacktickPath,
  matchExactAppCommand,
  removeLeadingCommandToken,
  replaceTextRange,
} from "../composerTriggers.js";
import { resolveComposerActions } from "../composerActions.js";

describe("composerTriggers", () => {
  it.each([
    { text: "@", cursor: 1, expected: { trigger: "@", start: 0, end: 1, query: "" } },
    { text: "check @app", cursor: 10, expected: { trigger: "@", start: 6, end: 10, query: "app" } },
    { text: "(@repo/src) tail", cursor: 10, expected: { trigger: "@", start: 1, end: 10, query: "repo/src" } },
    { text: "до @проект после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "до @проект, после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "до @проект. после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "(@repo/src) tail", cursor: 5, expected: { trigger: "@", start: 1, end: 10, query: "rep" } },
    { text: "user@example.com", cursor: 16, expected: null },
    { text: "hello @foo bar", cursor: 14, expected: null },
  ])("detects cursor trigger for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@"])).toEqual(expected);
  });

  it.each([
    { text: "/", cursor: 1, expected: { trigger: "/", start: 0, end: 1, query: "" } },
    { text: "  /mod", cursor: 6, expected: { trigger: "/", start: 2, end: 6, query: "mod" } },
    { text: "/модель текст", cursor: 3, expected: { trigger: "/", start: 0, end: 7, query: "мо" } },
    { text: "hello /model", cursor: 12, expected: null },
    { text: "https://example.com/model", cursor: 25, expected: null },
    { text: "/usr/local/bin", cursor: 14, expected: null },
    { text: "/usr/local/bin", cursor: 3, expected: null },
  ])("detects leading slash command only for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@", "/"])).toEqual(expected);
  });

  it("matches only supported app commands and ignores paths/URLs/unknown commands", () => {
    const items = buildCommandPopupItems({
      mode: "draft",
      query: "",
      canOpenModel: true,
      canOpenAccess: true,
      showProjects: true,
      canOpenProjects: true,
      canPickFile: true,
    });
    expect(items.map((i) => i.commandId)).toEqual(["model", "access", "projects", "files"]);
    expect(items.every((i) => i.badge === "приложение" && i.detail?.includes("Приложение:"))).toBe(
      true,
    );

    expect(matchExactAppCommand("/model", items)?.commandId).toBe("model");
    expect(matchExactAppCommand(" /доступ ", items)?.commandId).toBe("access");
    expect(matchExactAppCommand("/usr/local/bin", items)).toBeNull();
    expect(matchExactAppCommand("https://example.com/model", items)).toBeNull();
    expect(matchExactAppCommand("/unknown", items)).toBeNull();
    expect(matchExactAppCommand("/model extra text", items)).toBeNull();

    expect(removeLeadingCommandToken("/модель текст", 0, 7)).toEqual({
      text: "текст",
      cursor: 0,
    });
  });

  it("resolves primary, alternative, and one-shot composer actions without silent Steer fallback", () => {
    const busyEmpty = resolveComposerActions({
      mode: "session",
      isBusySession: true,
      hasInput: false,
      preferredMode: "send",
      supportsSteer: true,
      canSubmitDraft: false,
      draftBusy: false,
      canSubmitSession: false,
      sessionSubmitting: false,
      canStop: true,
      stopping: false,
    });
    expect(busyEmpty.primary).toMatchObject({ kind: "stop", ariaLabel: "Stop active run", disabled: false });
    expect(busyEmpty.alternative).toBeNull();

    const busyWithSteer = resolveComposerActions({
      mode: "session",
      isBusySession: true,
      hasInput: true,
      preferredMode: "send",
      supportsSteer: true,
      canSubmitDraft: false,
      draftBusy: false,
      canSubmitSession: true,
      sessionSubmitting: false,
      canStop: true,
      stopping: false,
    });
    expect(busyWithSteer.primary.kind).toBe("queue");
    expect(busyWithSteer.alternative?.kind).toBe("steer");
    expect(busyWithSteer.menuItems.map((i) => i.kind)).toEqual(["queue", "steer", "stop"]);

    const unsupportedSteer = resolveComposerActions({
      mode: "session",
      isBusySession: true,
      hasInput: true,
      preferredMode: "steer",
      supportsSteer: false,
      canSubmitDraft: false,
      draftBusy: false,
      canSubmitSession: true,
      sessionSubmitting: false,
      canStop: true,
      stopping: false,
    });
    expect(unsupportedSteer.primary.kind).toBe("steer");
    expect(unsupportedSteer.primary.disabled).toBe(true);
    expect(unsupportedSteer.primary.disabledReason).toContain("Steer");
    expect(unsupportedSteer.alternative?.kind).toBe("queue");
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
