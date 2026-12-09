import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import { ApiError } from "../../lib/api.js";
import { getSessionWriteDisabledReason } from "../../lib/writeAccess.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { installReadingGeometryMock } from "./readingGeometryMock.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function createDeferred<T>(): {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
} {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function touchPointer(
  el: EventTarget,
  type: "pointerdown" | "pointermove" | "pointerup",
  id: number,
  clientX: number,
  clientY: number,
): void {
  const init = { bubbles: true, cancelable: true, clientX, clientY };
  const ev =
    typeof PointerEvent === "function"
      ? new PointerEvent(type, { ...init, pointerType: "touch", pointerId: id })
      : Object.assign(new MouseEvent(type, init), {
          pointerType: "touch",
          pointerId: id,
        });
  el.dispatchEvent(ev);
}

describe("Session rename, disabled touch tooltips, and write availability reasons", () => {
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

  it("preserves intentional focus shifts, reports 409 conflicts, and protects newer rename drafts across cancel and reopen", async () => {
    const p1 = createDeferred<ReturnType<typeof makeSession>>();
    const p2 = createDeferred<ReturnType<typeof makeSession>>();
    const p3 = createDeferred<ReturnType<typeof makeSession>>();
    const p4 = createDeferred<ReturnType<typeof makeSession>>();
    const patchSession = vi
      .fn()
      .mockReturnValueOnce(p1.promise)
      .mockReturnValueOnce(p2.promise)
      .mockReturnValueOnce(p3.promise)
      .mockReturnValueOnce(p4.promise);

    const stores = createTestStores({ patchSession });
    activateSession(stores, [], { title: "Initial title" });
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    async function openRename(): Promise<HTMLInputElement> {
      const existingMenu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-title-menu"]',
      );
      if (!existingMenu) {
        host
          .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
          .click();
        await flushAll();
      }
      const menu = document.body.querySelector<HTMLElement>(
        '[data-testid="session-title-menu"]',
      )!;
      Array.from(menu.querySelectorAll("button"))
        .find((b) => b.textContent?.includes("Переименовать…"))!
        .click();
      await flushAll();
      return document.body.querySelector<HTMLInputElement>(
        'input[aria-label="Название сессии"]',
      )!;
    }

    function submitRename(input: HTMLInputElement, nextTitle: string): void {
      input.value = nextTitle;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.form!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
    }

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;

      // Moving focus to the composer during a delayed rename keeps focus in the composer
      const input1 = await openRename();
      submitRename(input1, "Renamed title");
      await flushAll();
      textarea.focus();
      p1.resolve(makeSession({ title: "Renamed title" }));
      await flushAll();
      expect(document.body.querySelector('input[aria-label="Название сессии"]')).toBeNull();
      expect(document.activeElement).toBe(textarea);

      // 409 rejection shows full accessible alert, keeps draft text, and does not steal composer focus
      const input2 = await openRename();
      submitRename(input2, "Conflicting title");
      await flushAll();
      textarea.focus();
      p2.reject(new ApiError(409, "conflict", "Session title conflict (409)"));
      await flushAll();

      const erroredInput = document.body.querySelector<HTMLInputElement>(
        'input[aria-label="Название сессии"]',
      )!;
      expect(erroredInput.value).toBe("Conflicting title");
      expect(erroredInput.getAttribute("aria-invalid")).toBe("true");
      const alert = document.body.querySelector<HTMLElement>('[role="alert"]')!;
      expect(alert.textContent).toContain("Session title conflict (409)");
      expect(alert.className).not.toContain("truncate");
      expect(document.activeElement).toBe(textarea);

      erroredInput.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('input[aria-label="Название сессии"]')).toBeNull();

      // Cancel during in-flight save + reopen + save newer draft: stale response must not clobber or clear busy
      const input3 = await openRename();
      submitRename(input3, "Stale title");
      await flushAll();
      input3.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();

      const input4 = await openRename();
      submitRename(input4, "Fresh title");
      await flushAll();

      p3.resolve(makeSession({ title: "Stale title" }));
      await flushAll();
      const reopenedInput = document.body.querySelector<HTMLInputElement>(
        'input[aria-label="Название сессии"]',
      )!;
      expect(reopenedInput).not.toBeNull();
      expect(reopenedInput.value).toBe("Fresh title");
      expect(
        reopenedInput.form!.querySelector<HTMLButtonElement>('button[type="submit"]')!
          .disabled,
      ).toBe(true);

      p4.resolve(makeSession({ title: "Fresh title" }));
      await flushAll();
      expect(document.body.querySelector('input[aria-label="Название сессии"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("shows disabled control explanation on touch tap without activating it, ignores scroll, and closes on repeat tap or Escape", async () => {
    const stores = createTestStores();
    activateSession(stores, [], { status: "idle" });
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const submitSpy = vi.spyOn(stores.composer, "submitInput");

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      const sendBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="composer-send"]',
      )!;
      expect(sendBtn.disabled).toBe(true);
      const wrapper = sendBtn.parentElement!;

      // Scroll gesture does not open tooltip
      touchPointer(wrapper, "pointerdown", 1, 40, 40);
      touchPointer(wrapper, "pointermove", 1, 40, 70);
      touchPointer(wrapper, "pointerup", 1, 40, 70);
      await flushAll();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Touch tap focuses wrapper, opens tooltip, survives synthetic click, and does not submit
      touchPointer(wrapper, "pointerdown", 2, 40, 40);
      touchPointer(wrapper, "pointerup", 2, 40, 40);
      wrapper.click();
      await flushAll();
      expect(document.activeElement).toBe(wrapper);
      expect(
        document.body.querySelector('[role="tooltip"]')?.textContent,
      ).toContain("Введите сообщение или прикрепите файл");
      expect(submitSpy).not.toHaveBeenCalled();

      // Repeat tap closes tooltip while keeping wrapper focused so synthetic mouse events do not reopen it
      touchPointer(wrapper, "pointerdown", 3, 40, 40);
      touchPointer(wrapper, "pointerup", 3, 40, 40);
      wrapper.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
      wrapper.click();
      await flushAll();
      expect(document.activeElement).toBe(wrapper);
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();

      // Third tap reopens tooltip and Escape dismisses it
      touchPointer(wrapper, "pointerdown", 4, 40, 40);
      touchPointer(wrapper, "pointerup", 4, 40, 40);
      wrapper.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
      wrapper.click();
      await flushAll();
      expect(document.body.querySelector('[role="tooltip"]')).not.toBeNull();
      document.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
      await flushAll();
      expect(document.body.querySelector('[role="tooltip"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("distinguishes resyncing, reconnecting, missing node metadata, and offline node across banners, composer, and queue", async () => {
    expect(
      getSessionWriteDisabledReason({
        nodeState: "online",
        wsStatus: "connected",
        resyncing: false,
        subscriptionError: null,
      }),
    ).toBeNull();
    expect(
      getSessionWriteDisabledReason({
        nodeState: "online",
        wsStatus: "reconnecting",
        resyncing: false,
        subscriptionError: null,
      }),
    ).toBe("Unavailable while reconnecting to the server");

    const geometry = installReadingGeometryMock();
    const stores = createTestStores();
    activateSession(stores, [], { status: "running", queuePaused: true });
    stores.session.queue = [
      {
        id: "q-resync-1",
        sessionId: "sess-1",
        position: 1,
        intakeCommandId: "cmd-q-resync-1",
        version: 1,
        text: "Queued during resync",
        state: "paused",
        createdAt: "2026-12-06T00:00:01Z",
        updatedAt: "2026-12-06T00:00:01Z",
      },
    ];
    stores.session.resyncing = true;
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Resyncing online node never claims offline
      expect(host.textContent).not.toContain("is offline");
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      expect(textarea.placeholder).toContain("Unavailable while resyncing session");

      const primaryBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="composer-send"]',
      )!;
      expect(primaryBtn.getAttribute("aria-label")).toBe("Остановить процесс сессии");
      const stopDesc = document.getElementById(primaryBtn.getAttribute("aria-describedby")!);
      expect(stopDesc?.textContent).toContain("Unavailable while resyncing session");

      textarea.value = "Queued while resyncing";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn.getAttribute("aria-label")).toBe("Уточнить сейчас");
      const queueDesc = document.getElementById(primaryBtn.getAttribute("aria-describedby")!);
      expect(queueDesc?.textContent).toContain("Unavailable while resyncing session");

      const addBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="Добавить материалы"]',
      )!;
      const addDesc = document.getElementById(addBtn.getAttribute("aria-describedby")!);
      expect(addDesc?.textContent).toContain("Unavailable while resyncing session");

      addBtn.click();
      await flushAll();
      const fileItem = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="local-file"]',
      )!;
      expect(fileItem.disabled).toBe(true);
      expect(fileItem.textContent).toContain("Unavailable while resyncing session");
      const fileDesc = document.getElementById(fileItem.getAttribute("aria-describedby")!);
      expect(fileDesc?.textContent).toContain("Unavailable while resyncing session");
      addBtn.click();
      await flushAll();

      const resumeBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="queue-resume-btn"]',
      )!;
      expect(resumeBtn).not.toBeNull();
      const resumeDesc = document.getElementById(
        resumeBtn.getAttribute("aria-describedby")!,
      );
      expect(resumeDesc?.textContent).toContain("Unavailable while resyncing session");

      // Missing node metadata shows waiting status instead of offline
      stores.session.resyncing = false;
      stores.shell.nodes = {};
      await flushAll();
      expect(host.textContent).not.toContain("is offline");
      expect(textarea.placeholder).toContain("Waiting for node status");

      // Offline node shows offline banner and composer reason
      stores.shell.nodes = {
        "node-local": {
          nodeId: "node-local",
          name: "work-mac",
          role: "local",
          state: "offline",
          nodeEpoch: "epoch-1",
          capabilities: [],
        },
      };
      await flushAll();
      expect(host.textContent).toContain("is offline");
      expect(textarea.placeholder).toContain("Unavailable while node is offline");
    } finally {
      unmount(component);
      geometry.restore();
    }
  });
});
