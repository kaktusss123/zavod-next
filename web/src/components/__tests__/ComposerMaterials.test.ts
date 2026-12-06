import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { AttachmentRef } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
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

function typeAt(textarea: HTMLTextAreaElement, value: string, cursor = value.length): void {
  textarea.value = value;
  textarea.setSelectionRange(cursor, cursor);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

function pressKey(el: EventTarget, key: string): void {
  el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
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

function stubObjectUrl(returnUrl: string) {
  const urlObj = URL as unknown as Record<string, unknown>;
  const saved = (["createObjectURL", "revokeObjectURL"] as const).map((key) => ({
    key,
    hadOwn: Object.prototype.hasOwnProperty.call(URL, key),
    orig: urlObj[key],
  }));
  const createObjectURL = vi.fn(() => returnUrl);
  const revokeObjectURL = vi.fn();
  const stubs = { createObjectURL, revokeObjectURL };

  for (const key of ["createObjectURL", "revokeObjectURL"] as const) {
    Object.defineProperty(URL, key, { configurable: true, writable: true, value: stubs[key] });
  }
  return {
    createObjectURL,
    revokeObjectURL,
    restore: () => {
      for (const { key, hadOwn, orig } of saved) {
        if (hadOwn) {
          Object.defineProperty(URL, key, { configurable: true, writable: true, value: orig });
        } else {
          delete urlObj[key];
        }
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
  let mounted: Array<ReturnType<typeof mount>>;
  let cleanups: Array<() => void>;

  async function mountApp(stores: AppStores, viewportWidth = 1365): Promise<LayoutStore> {
    const layout = new LayoutStore({ viewportWidth, storage: null });
    mounted.push(mount(App, { target: host, props: { stores, layout, autoStart: false } }));
    await flushAll();
    return layout;
  }

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    mounted = [];
    cleanups = [];
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    while (cleanups.length > 0) cleanups.pop()!();
    host.remove();
    vi.restoreAllMocks();
  });

  it("supports + and @ material picker with keyboard navigation in draft and session without silently attaching projects", async () => {
    const attachProject = vi.fn<ZavodApi["attachProject"]>();
    const stores = createTestStores({ attachProject });
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.setProjectPaths(["/work/alpha", "/work/beta"]);
    const layout = await mountApp(stores);

    const textarea = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    const addBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!;
    const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
    const popupEl = () =>
      document.body.querySelector<HTMLElement>('[data-testid="composer-suggestion-popup"]');

    // Clicking + opens shared material picker in a portal outside composer-region and restores focus on Esc
    addBtn.click();
    await flushAll();
    expect(popupEl()).not.toBeNull();
    expect(composerRegion.contains(popupEl()!)).toBe(false);
    expect(popupEl()!.textContent).toContain("/work/alpha");
    expect(popupEl()!.textContent).toContain("Локальный выбор до создания сессии");

    pressKey(addBtn, "Escape");
    await flushAll();
    expect(popupEl()).toBeNull();
    expect(document.activeElement).toBe(addBtn);

    // Typing @ opens popup, empty query hides it, editing brings it back, ArrowDown+Enter inserts backtick path
    textarea.focus();
    typeAt(textarea, "Check @zzz");
    await flushAll();
    expect(popupEl()).toBeNull();

    typeAt(textarea, "Check @");
    await flushAll();
    expect(popupEl()).not.toBeNull();

    pressKey(textarea, "ArrowDown");
    await flushAll();
    pressKey(textarea, "Enter");
    await flushAll();
    expect(textarea.value).toBe("Check `/work/beta`");
    expect(popupEl()).toBeNull();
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
    expect(popupEl()).not.toBeNull();
    expect(composerRegion.contains(popupEl()!)).toBe(false);
    expect(popupEl()!.textContent).toContain("/srv/backend");
    expect(popupEl()!.textContent).toContain("Сразу загружается в папку сессии");
    addBtn.click();
    await flushAll();

    textarea.focus();
    typeAt(textarea, "Read @back now", 10);
    await flushAll();
    pressKey(textarea, "Tab");
    await flushAll();
    expect(textarea.value).toBe("Read `/srv/backend` now");
    expect(attachProject).not.toHaveBeenCalled();

    // Touch phone layout: Enter does not apply @ suggestion and + keeps 44x44 touch target
    cleanups.push(setTouchPhoneMedia());
    layout.setViewportWidth(360);
    await flushAll();
    expect(addBtn.className).toContain("h-11");
    typeAt(textarea, "@back");
    await flushAll();
    pressKey(textarea, "Enter");
    await flushAll();
    expect(textarea.value).toBe("@back");
  });

  it("preserves plain text paste, ingests pasted/dropped files before node catalog loads, and previews SVG safely without object URL leaks", async () => {
    const urlStub = stubObjectUrl("blob:test-img");
    cleanups.push(urlStub.restore);

    const stores = createTestStores();
    stores.shell.localNodeId = null;
    stores.shell.nodes = {};
    const layout = await mountApp(stores);

    const textarea = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;

    // Ordinary text paste without files must NOT be intercepted
    expect(dispatchPaste(textarea, { text: "plain clipboard text" }).defaultPrevented).toBe(false);
    expect(stores.firstSend.files).toHaveLength(0);

    // Paste with both text and file preserves text and ingests file before catalog loads
    const svgFile = new File(['<svg><script>alert(1)</script></svg>'], "diagram.svg", {
      type: "image/svg+xml",
    });
    expect(dispatchPaste(textarea, { files: [svgFile], text: "keep me" }).defaultPrevented).toBe(
      false,
    );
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
    const closePreviewBtn = () =>
      document.body.querySelector<HTMLButtonElement>('button[aria-label="Закрыть просмотр файла"]')!;

    previewBtns[0].click();
    await vi.waitFor(() => {
      expect(
        document.body.querySelector('[data-testid="attachment-preview-text"]')?.textContent,
      ).toContain("<svg><script>");
    });
    expect(document.body.querySelector('[data-testid="attachment-preview-image"]')).toBeNull();
    closePreviewBtn().click();
    await vi.waitFor(() => {
      expect(document.body.querySelector('[data-testid="attachment-preview-modal"]')).toBeNull();
    });

    // Preview PNG -> creates object URL and revokes it on close
    previewBtns[1].click();
    await vi.waitFor(() => {
      expect(
        document.body
          .querySelector<HTMLImageElement>('[data-testid="attachment-preview-image"]')
          ?.getAttribute("src"),
      ).toBe("blob:test-img");
    });
    expect(urlStub.createObjectURL).toHaveBeenCalledTimes(1);
    closePreviewBtn().click();
    await vi.waitFor(() => {
      expect(urlStub.revokeObjectURL).toHaveBeenCalledWith("blob:test-img");
    });

    // Once node catalog resolves, early files require explicit confirmation before sending
    const readyStores = createTestStores();
    stores.shell.localNodeId = "node-local";
    stores.shell.nodes = readyStores.shell.nodes;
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
      expect(
        document.body.querySelector('[data-testid="attachment-preview-modal"]'),
      ).not.toBeNull();
    });
    expect(closePreviewBtn().className).toContain("h-11");
    expect(closePreviewBtn().className).toContain("w-11");
    closePreviewBtn().click();
    await flushAll();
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
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));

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
    await mountApp(stores);

    const fieldBox = host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!;
    const sendBtn = () =>
      host.querySelector<HTMLButtonElement>('button[aria-label="Отправить сообщение"]')!;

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
    typeAt(
      host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!,
      "Message for B",
    );
    await flushAll();
    expect(sendBtn().disabled).toBe(false);

    const slowUploadId = stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)!.localId;
    resolveDelayedA(makeAttachmentRef(slowUploadId, "slow-a.txt"));
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-B").uploads).toHaveLength(0);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads.at(-1)?.status).toBe(
      "accepted",
    );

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
    const legacyButtons = Array.from(legacyRow.querySelectorAll<HTMLButtonElement>("button")).map(
      (b) => b.textContent?.trim(),
    );
    expect(legacyButtons).not.toContain("Сверить");
    expect(legacyButtons).not.toContain("Повторить");
    expect(legacyButtons).toContain("Загрузить заново");
    expect(legacyButtons).toContain("Убрать");
  });

  it("blocks uncertain PUT retry on recovery downgrade and restores controls", async () => {
    const putSessionUpload = vi
      .fn<ZavodApi["putSessionUpload"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    const uploadSessionFile = vi.fn<ZavodApi["uploadSessionFile"]>();
    const stores = createTestStores({ putSessionUpload, uploadSessionFile });
    activateSession(stores, [], { id: "sess-down" });
    await mountApp(stores);

    dispatchDrop(
      host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!,
      [new File(["data"], "report.txt", { type: "text/plain" })],
    );
    await flushAll();

    const uploadId = stores.composer.getDraft("node-local", "sess-down").uploads[0].localId;
    const row = () => host.querySelector<HTMLElement>('[data-testid="session-attachment-row"]')!;
    const labels = () => Array.from(row().querySelectorAll("button"), (b) => b.textContent?.trim());
    expect(row().dataset.uploadStatus).toBe("uncertain");

    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-local": { ...stores.shell.nodes["node-local"], supportsFirstSendRecovery: false },
    };
    await flushAll();
    expect(labels()).not.toContain("Сверить");
    expect(labels()).not.toContain("Повторить");
    expect(labels()).toContain("Загрузить заново");
    expect(labels()).toContain("Убрать");
    expect(row().textContent).toContain("не поддерживает сверку");

    await stores.composer.retryUpload("node-local", "sess-down", uploadId, false);
    expect(uploadSessionFile).not.toHaveBeenCalled();

    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-local": { ...stores.shell.nodes["node-local"], supportsFirstSendRecovery: true },
    };
    await flushAll();
    expect(labels()).toContain("Сверить");
    expect(labels()).toContain("Повторить");
  });

  it("guards in-flight removal, warns on uncertain copy, and isolates late reconcile", async () => {
    let rejectUpload!: (err: unknown) => void;
    let resolveReconcile!: (ref: AttachmentRef) => void;
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      () => new Promise<AttachmentRef>((_r, reject) => { rejectUpload = reject; }),
    );
    const getSessionUpload = vi.fn<ZavodApi["getSessionUpload"]>(
      () => new Promise<AttachmentRef>((resolve) => { resolveReconcile = resolve; }),
    );
    const stores = createTestStores({ putSessionUpload, getSessionUpload });
    activateSession(stores, [], { id: "sess-A" });
    await mountApp(stores);

    dispatchDrop(
      host.querySelector<HTMLElement>('[data-testid="composer-field-box"]')!,
      [new File(["data"], "inflight.txt", { type: "text/plain" })],
    );
    await flushAll();

    const uploadId = stores.composer.getDraft("node-local", "sess-A").uploads[0].localId;
    const row = () => host.querySelector<HTMLElement>('[data-testid="session-attachment-row"]')!;
    const removeBtn = () =>
      host.querySelector<HTMLButtonElement>('button[aria-label="Remove attachment inflight.txt"]')!;
    const rowBtn = (text: string) =>
      Array.from(row().querySelectorAll<HTMLButtonElement>("button")).find(
        (b) => b.textContent?.trim() === text,
      )!;

    expect(removeBtn().disabled).toBe(true);
    stores.composer.removeUpload("node-local", "sess-A", uploadId);
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(1);

    rejectUpload(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"));
    await flushAll();
    expect(row().dataset.uploadStatus).toBe("uncertain");
    expect(row().textContent).toContain("Копия файла могла остаться в сессии");

    rowBtn("Сверить").click();
    await flushAll();
    expect(rowBtn("Убрать").disabled).toBe(true);
    stores.composer.removeUpload("node-local", "sess-A", uploadId);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(1);

    // Switch to sess-B while reconcile is in-flight; late response updates only sess-A.
    activateSession(stores, [], { id: "sess-B" });
    await flushAll();
    resolveReconcile(makeAttachmentRef(uploadId, "inflight.txt"));
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-B").uploads).toHaveLength(0);
    expect(stores.composer.getDraft("node-local", "sess-A").uploads[0].status).toBe("accepted");

    activateSession(stores, [], { id: "sess-A" });
    await flushAll();
    expect(removeBtn().disabled).toBe(false);
    removeBtn().click();
    await flushAll();
    expect(stores.composer.getDraft("node-local", "sess-A").uploads).toHaveLength(0);
  });
});
