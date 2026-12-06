import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { AttachmentRef } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function dispatchPaste(
  el: HTMLElement,
  opts: { files?: File[]; text?: string },
): ClipboardEvent {
  const event = new Event("paste", { bubbles: true, cancelable: true }) as ClipboardEvent;
  const files = opts.files ?? [];
  const text = opts.text ?? "";
  Object.defineProperty(event, "clipboardData", {
    value: {
      files,
      items: files.map((file) => ({ kind: "file", getAsFile: () => file })),
      getData: (type: string) => (type === "text/plain" ? text : ""),
    },
  });
  el.dispatchEvent(event);
  return event;
}

function dispatchDrop(el: HTMLElement, files: File[]): DragEvent {
  const event = new Event("drop", { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(event, "dataTransfer", {
    value: { files, types: files.length > 0 ? ["Files"] : [] },
  });
  el.dispatchEvent(event);
  return event;
}

function makeAttachmentRef(id: string, name: string): AttachmentRef {
  return {
    id,
    name,
    relativePath: `uploads/${name}`,
    mimeType: "text/plain",
    sizeBytes: 12,
    createdAt: "2026-12-06T00:00:00Z",
  };
}

function stubObjectUrl(returnUrl: string): {
  createObjectURL: ReturnType<typeof vi.fn>;
  revokeObjectURL: ReturnType<typeof vi.fn>;
  restore: () => void;
} {
  const urlObj = URL as unknown as Record<string, unknown>;
  const hasCreate = Object.prototype.hasOwnProperty.call(URL, "createObjectURL");
  const hasRevoke = Object.prototype.hasOwnProperty.call(URL, "revokeObjectURL");
  const origCreate = urlObj.createObjectURL;
  const origRevoke = urlObj.revokeObjectURL;
  const createObjectURL = vi.fn(() => returnUrl);
  const revokeObjectURL = vi.fn();
  Object.defineProperty(URL, "createObjectURL", {
    configurable: true,
    writable: true,
    value: createObjectURL,
  });
  Object.defineProperty(URL, "revokeObjectURL", {
    configurable: true,
    writable: true,
    value: revokeObjectURL,
  });
  return {
    createObjectURL,
    revokeObjectURL,
    restore: () => {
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
    },
  };
}

function setTouchPhoneMedia(): () => void {
  const orig = window.matchMedia;
  window.matchMedia = ((query: string) => ({
    matches: query.includes("coarse") || query.includes("hover: none"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return () => {
    if (orig === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = orig;
    }
  };
}

describe("Composer materials (+, @, keyboard, paste/drop, preview, session upload dedup)", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("supports + and @ material picker with keyboard navigation in draft and session without silently attaching projects", async () => {
    const attachProject = vi.fn<ZavodApi["attachProject"]>();
    const stores = createTestStores({ attachProject });
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.setProjectPaths(["/work/alpha", "/work/beta"]);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const addBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!;

      // Clicking + opens shared material picker in a portal outside composer-region and restores focus on Esc
      const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
      addBtn.click();
      await flushAll();
      const popup = document.body.querySelector<HTMLElement>('[data-testid="composer-suggestion-popup"]')!;
      expect(popup).not.toBeNull();
      expect(composerRegion.contains(popup)).toBe(false);
      expect(popup.textContent).toContain("/work/alpha");
      expect(popup.textContent).toContain("Локальный выбор до создания сессии");

      addBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
      expect(document.activeElement).toBe(addBtn);

      // Typing @ opens popup, empty query hides it, editing brings it back, ArrowDown+Enter inserts backtick path
      textarea.focus();
      textarea.value = "Check @zzz";
      textarea.setSelectionRange(10, 10);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      textarea.value = "Check @";
      textarea.setSelectionRange(7, 7);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).not.toBeNull();

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushAll();

      expect(textarea.value).toBe("Check `/work/beta`");
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
      expect(stores.firstSend.draft.projectPaths).toEqual(["/work/alpha", "/work/beta"]);

      // Session mode: shows real attached projects + session upload explanation; @ + Tab inserts path without attachProject
      activateSession(stores, []);
      stores.session.projects = [
        {
          name: "backend",
          canonicalPath: "/srv/backend",
          kind: "repo",
          addedAt: "2026-12-06T00:00:00Z",
        },
      ];
      await flushAll();

      addBtn.click();
      await flushAll();
      const sessionPopup = document.body.querySelector<HTMLElement>(
        '[data-testid="composer-suggestion-popup"]',
      )!;
      expect(sessionPopup).not.toBeNull();
      expect(composerRegion.contains(sessionPopup)).toBe(false);
      expect(sessionPopup.textContent).toContain("/srv/backend");
      expect(sessionPopup.textContent).toContain("Сразу загружается в папку сессии");
      addBtn.click();
      await flushAll();

      textarea.focus();
      textarea.value = "Read @back now";
      textarea.setSelectionRange(10, 10);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true }));
      await flushAll();

      expect(textarea.value).toBe("Read `/srv/backend` now");
      expect(attachProject).not.toHaveBeenCalled();

      // Touch phone layout: Enter does not apply @ suggestion and + keeps 44x44 touch target
      const restoreMedia = setTouchPhoneMedia();
      try {
        layout.setViewportWidth(360);
        await flushAll();
        expect(addBtn.className).toContain("h-11");
        textarea.value = "@back";
        textarea.setSelectionRange(5, 5);
        textarea.dispatchEvent(new Event("input", { bubbles: true }));
        await flushAll();
        textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
        await flushAll();
        expect(textarea.value).toBe("@back");
      } finally {
        restoreMedia();
      }
    } finally {
      unmount(component);
    }
  });

  it("preserves plain text paste, ingests pasted/dropped files before node catalog loads, and previews SVG safely without object URL leaks", async () => {
    const urlStub = stubObjectUrl("blob:test-img");

    const stores = createTestStores();
    stores.shell.localNodeId = null;
    stores.shell.catalogLoaded = false;
    stores.shell.nodes = {};
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;

      // Ordinary text paste without files must NOT be intercepted
      const textOnlyPaste = dispatchPaste(textarea, { text: "plain clipboard text" });
      expect(textOnlyPaste.defaultPrevented).toBe(false);
      expect(stores.firstSend.files).toHaveLength(0);

      // Paste with both text and file preserves text (not prevented) and ingests file before catalog loads
      const svgFile = new File(['<svg><script>alert(1)</script></svg>'], "diagram.svg", {
        type: "image/svg+xml",
      });
      const mixedPaste = dispatchPaste(textarea, { files: [svgFile], text: "keep me" });
      expect(mixedPaste.defaultPrevented).toBe(false);
      await flushAll();

      // Drop raster image before catalog loads -> both files queued in draft
      const pngFile = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", {
        type: "image/png",
      });
      dispatchDrop(fieldBox, [pngFile]);
      await flushAll();
      expect(stores.firstSend.files).toHaveLength(2);

      // Preview SVG -> rendered strictly as plain text, never <img>
      const previewBtns = host.querySelectorAll<HTMLButtonElement>(
        '[data-testid="draft-file-preview-btn"]',
      );
      previewBtns[0].click();
      await vi.waitFor(() => {
        expect(
          document.body.querySelector('[data-testid="attachment-preview-text"]')?.textContent,
        ).toContain("<svg><script>");
      });
      expect(document.body.querySelector('[data-testid="attachment-preview-image"]')).toBeNull();
      document.body
        .querySelector<HTMLButtonElement>('button[aria-label="Закрыть просмотр файла"]')!
        .click();
      await vi.waitFor(() => {
        expect(document.body.querySelector('[data-testid="attachment-preview-modal"]')).toBeNull();
      });

      // Preview PNG -> creates object URL and revokes it on close
      previewBtns[1].click();
      await vi.waitFor(() => {
        expect(
          document.body.querySelector<HTMLImageElement>('[data-testid="attachment-preview-image"]')
            ?.getAttribute("src"),
        ).toBe("blob:test-img");
      });
      expect(urlStub.createObjectURL).toHaveBeenCalledTimes(1);
      document.body
        .querySelector<HTMLButtonElement>('button[aria-label="Закрыть просмотр файла"]')!
        .click();
      await vi.waitFor(() => {
        expect(urlStub.revokeObjectURL).toHaveBeenCalledWith("blob:test-img");
      });

      // Once node catalog resolves, early files require explicit confirmation before sending
      const readyStores = createTestStores();
      stores.shell.localNodeId = "node-local";
      stores.shell.nodes = readyStores.shell.nodes;
      stores.shell.catalogLoaded = true;
      await flushAll();
      expect(
        Array.from(host.querySelectorAll<HTMLElement>('[data-testid="draft-file-row"]')).every(
          (row) => row.dataset.fileStatus === "needs_node_confirmation",
        ),
      ).toBe(true);

      // Phone 390px: draft attachment preview, remove, and preview modal close keep 44x44 touch targets
      layout.setViewportWidth(390);
      await flushAll();
      const phonePreviewBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="draft-file-preview-btn"]',
      )!;
      expect(phonePreviewBtn.className).toContain("min-h-[44px]");
      const phoneRemoveBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label^="Удалить файл"]',
      )!;
      expect(phoneRemoveBtn.className).toContain("h-11");
      expect(phoneRemoveBtn.className).toContain("w-11");

      phonePreviewBtn.click();
      await vi.waitFor(() => {
        expect(document.body.querySelector('[data-testid="attachment-preview-modal"]')).not.toBeNull();
      });
      const phoneCloseBtn = document.body.querySelector<HTMLButtonElement>(
        'button[aria-label="Закрыть просмотр файла"]',
      )!;
      expect(phoneCloseBtn.className).toContain("h-11");
      expect(phoneCloseBtn.className).toContain("w-11");
      phoneCloseBtn.click();
      await flushAll();
    } finally {
      unmount(component);
      urlStub.restore();
    }
  });

  it("uses idempotent PUT in sessions, isolates per-file errors and session switches, blocks incomplete send, and forbids unsafe retry on legacy nodes", async () => {
    let resolveDelayedA!: (ref: AttachmentRef) => void;
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(413, "payload_too_large", "Too big"))
      .mockImplementationOnce(async (_n, _s, attachmentId, file) =>
        makeAttachmentRef(attachmentId, file.name),
      )
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockImplementationOnce(
        () =>
          new Promise<AttachmentRef>((resolve) => {
            resolveDelayedA = resolve;
          }),
      );
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(
      async (_n, _s, attachmentId) => makeAttachmentRef(attachmentId, "uncertain.txt"),
    );
    const uploadSessionFile = vi
      .fn<ZavodApi["uploadSessionFile"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost response"));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(
      async (_n, _s, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
        seq: 5,
      }),
    );

    const stores = createTestStores({
      putSessionUpload,
      getSessionUpload,
      uploadSessionFile,
      submitInput,
    });
    stores.shell.nodes["node-legacy"] = {
      ...stores.shell.nodes["node-local"],
      nodeId: "node-legacy",
      name: "old-box",
      supportsFirstSendRecovery: false,
    };
    activateSession(stores, [], { id: "sess-A" });

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await flushAll();
      const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;
      const sendBtn = () =>
        host.querySelector<HTMLButtonElement>('button[aria-label="Send message"]')!;

      // Drop 2 files: first fails (413), second succeeds via PUT; Send stays blocked until failed file removed
      dispatchDrop(fieldBox, [
        new File(["big"], "huge.txt", { type: "text/plain" }),
        new File(["ok"], "good.txt", { type: "text/plain" }),
      ]);
      await flushAll();

      const rows = host.querySelectorAll<HTMLElement>('[data-testid="session-attachment-row"]');
      expect(rows).toHaveLength(2);
      expect(rows[0].dataset.uploadStatus).toBe("failed");
      expect(rows[0].textContent).toContain("Файл превышает допустимый размер");
      expect(rows[1].dataset.uploadStatus).toBe("accepted");
      expect(sendBtn().disabled).toBe(true);

      // Remove only the failed file -> good.txt remains and Send becomes enabled
      rows[0]
        .querySelector<HTMLButtonElement>('button[aria-label="Remove attachment huge.txt"]')!
        .click();
      await flushAll();
      expect(sendBtn().disabled).toBe(false);

      // Uncertain PUT on supporting node -> no automatic retry, Send blocked, manual reconcile via GET recovers it
      dispatchDrop(fieldBox, [new File(["maybe"], "uncertain.txt", { type: "text/plain" })]);
      await flushAll();
      expect(putSessionUpload).toHaveBeenCalledTimes(3);
      expect(sendBtn().disabled).toBe(true);
      const uncertainRow = host.querySelector<HTMLElement>(
        '[data-testid="session-attachment-row"][data-upload-status="uncertain"]',
      )!;
      expect(uncertainRow).not.toBeNull();
      Array.from(uncertainRow.querySelectorAll<HTMLButtonElement>("button"))
        .find((b) => b.textContent?.trim() === "Сверить")!
        .click();
      await flushAll();
      expect(getSessionUpload).toHaveBeenCalledTimes(1);
      expect(sendBtn().disabled).toBe(false);

      // Start an in-flight upload on sess-A, then switch to sess-B: sess-B is unblocked and late A result stays in A
      dispatchDrop(fieldBox, [new File(["slow"], "slow-a.txt", { type: "text/plain" })]);
      await flushAll();
      expect(sendBtn().disabled).toBe(true);

      activateSession(stores, [], { id: "sess-B" });
      await flushAll();
      expect(host.querySelector('[data-testid="session-attachments-list"]')).toBeNull();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      textarea.value = "Message for B";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(sendBtn().disabled).toBe(false);

      const slowUploadId = stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)!.localId;
      resolveDelayedA(makeAttachmentRef(slowUploadId, "slow-a.txt"));
      await flushAll();
      expect(stores.composer.getDraft("node-local", "sess-B").uploads).toHaveLength(0);
      expect(
        stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)?.status,
      ).toBe("accepted");

      // Legacy node without recovery/dedup: lost POST becomes legacy_uncertain without same-ID retry
      stores.session.activeNodeId = "node-legacy";
      stores.session.activeSessionId = "sess-legacy";
      stores.session.session = makeSession({ id: "sess-legacy" });
      await flushAll();
      dispatchDrop(fieldBox, [new File(["old"], "legacy.txt", { type: "text/plain" })]);
      await flushAll();
      expect(uploadSessionFile).toHaveBeenCalledTimes(1);
      const legacyRow = host.querySelector<HTMLElement>(
        '[data-testid="session-attachment-row"][data-upload-status="legacy_uncertain"]',
      )!;
      expect(legacyRow).not.toBeNull();
      const legacyButtons = Array.from(legacyRow.querySelectorAll<HTMLButtonElement>("button")).map(
        (b) => b.textContent?.trim(),
      );
      expect(legacyButtons).not.toContain("Сверить");
      expect(legacyButtons).not.toContain("Повторить");
      expect(legacyButtons).toContain("Загрузить заново");
      expect(legacyButtons).toContain("Убрать");
    } finally {
      unmount(component);
    }
  });
});
