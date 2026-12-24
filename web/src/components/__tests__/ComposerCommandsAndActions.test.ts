import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function stubNavigatorPlatform(platform: string, userAgent: string): () => void {
  const origPlatform = Object.getOwnPropertyDescriptor(Navigator.prototype, "platform");
  const origUA = Object.getOwnPropertyDescriptor(Navigator.prototype, "userAgent");
  Object.defineProperty(Navigator.prototype, "platform", {
    configurable: true,
    get: () => platform,
  });
  Object.defineProperty(Navigator.prototype, "userAgent", {
    configurable: true,
    get: () => userAgent,
  });
  return () => {
    if (origPlatform) Object.defineProperty(Navigator.prototype, "platform", origPlatform);
    if (origUA) Object.defineProperty(Navigator.prototype, "userAgent", origUA);
  };
}

function dispatchPointer(
  el: EventTarget,
  type: "pointerdown" | "pointerup" | "pointerleave" | "pointercancel",
  opts: { pointerType?: string; pointerId?: number; button?: number; clientX?: number; clientY?: number } = {},
): void {
  const init = {
    bubbles: type !== "pointerleave",
    cancelable: true,
    button: opts.button ?? 0,
    clientX: opts.clientX ?? 20,
    clientY: opts.clientY ?? 20,
  };
  const ev =
    typeof PointerEvent === "function"
      ? new PointerEvent(type, {
          ...init,
          pointerType: opts.pointerType ?? "touch",
          pointerId: opts.pointerId ?? 1,
        })
      : Object.assign(new MouseEvent(type, init), {
          pointerType: opts.pointerType ?? "touch",
          pointerId: opts.pointerId ?? 1,
        });
  el.dispatchEvent(ev);
}

function setPointerMedia(mode: "desktop" | "touchPhone"): void {
  window.matchMedia = ((query: string) => ({
    matches:
      mode === "touchPhone"
        ? query.includes("coarse") || query.includes("hover: none")
        : query.includes("fine") || query.includes("hover: hover"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

function setWindowSize(width: number, height: number): void {
  Object.defineProperty(window, "innerWidth", {
    configurable: true,
    writable: true,
    value: width,
  });
  Object.defineProperty(window, "innerHeight", {
    configurable: true,
    writable: true,
    value: height,
  });
}

describe("Composer slash commands, mid-token triggers, keyboard rules, single button, and one-shot menu", () => {
  let host: HTMLDivElement;
  let origMatchMedia: typeof window.matchMedia | undefined;
  let origInnerWidthDesc: PropertyDescriptor | undefined;
  let origInnerHeightDesc: PropertyDescriptor | undefined;

  beforeEach(() => {
    window.sessionStorage.clear();
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    origMatchMedia = window.matchMedia;
    origInnerWidthDesc = Object.getOwnPropertyDescriptor(window, "innerWidth");
    origInnerHeightDesc = Object.getOwnPropertyDescriptor(window, "innerHeight");
  });

  afterEach(() => {
    vi.useRealTimers();
    host.remove();
    window.sessionStorage.clear();
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = origMatchMedia;
    }
    if (origInnerWidthDesc) {
      Object.defineProperty(window, "innerWidth", origInnerWidthDesc);
    } else {
      delete (window as { innerWidth?: number }).innerWidth;
    }
    if (origInnerHeightDesc) {
      Object.defineProperty(window, "innerHeight", origInnerHeightDesc);
    } else {
      delete (window as { innerHeight?: number }).innerHeight;
    }
    vi.restoreAllMocks();
  });

  it("opens an editable launch draft from /new without sending or creating a session", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>();
    const stores = createTestStores({ createSession, submitInput });
    const task = { key: "DEV-42", title: "Fix tests", source: "jira" as const };
    const cap = stores.shell.nodes["node-local"]!.capabilities[0]!;
    cap.models.push({
      id: "other", displayName: "Other", thinkingLevels: ["low", "high"],
      serviceTiers: [{ id: "fast", name: "Fast" }],
    });
    activateSession(stores, [], {
      task, modelId: "other", serviceTier: "fast", permissionMode: "full-access",
    });
    stores.session.projects = ["one", "two"].map((name) => ({
      name, canonicalPath: "/work/" + name, kind: "repo", addedAt: "2026-12-06T00:00:00Z",
    }));
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.focus();
      textarea.value = "/new";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')?.textContent).toContain("/new");
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();

      expect(host.querySelector('[data-testid="draft-launch-bar"]')).not.toBeNull();
      expect(stores.firstSend.draft).toMatchObject({
        nodeId: "node-local", projectPaths: ["/work/one", "/work/two"], task,
        harness: "codex", modelId: "other", thinkingLevel: "high", serviceTier: "fast",
        permissionMode: "full-access", permissionModeKind: "unrestricted", title: "", text: "",
      });
      expect(textarea.value).toBe("");
      textarea.value = "New message";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(stores.firstSend.draft.text).toBe("New message");
      expect(stores.composer.getDraft("node-local", "sess-1").text).toBe("");
      expect(createSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();
    } finally {
      await unmount(component);
    }
  });

  it("preserves an existing launch draft when replacement via exact /new is declined", async () => {
    const stores = createTestStores();
    stores.firstSend.setText("Unfinished");
    activateSession(stores);
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, { target: host, props: { stores, layout, autoStart: false } });
    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      textarea.focus();
      textarea.value = "/new";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      for (const key of ["Escape", "Enter"]) {
        textarea.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
        await flushAll();
      }
      expect(confirm).toHaveBeenCalledOnce();
      expect(stores.firstSend.draft.text).toBe("Unfinished");
      expect(stores.session.activeSessionId).toBe("sess-1");
    } finally {
      await unmount(component);
    }
  });

  it("handles / app commands, honest skills note, mid-token replacement, and never sends recognized app commands as prompt input", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>();
    const submitInput = vi.fn<ZavodApi["submitInput"]>();
    const stores = createTestStores({ createSession, submitInput });
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.setProjectPaths(["/work/проект-один"]);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;

      // Mid-token @ replacement replaces full token without tail or swallowing punctuation
      textarea.focus();
      textarea.value = "до @проект, после";
      textarea.setSelectionRange(7, 7);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      const matPopup = document.body.querySelector<HTMLElement>(
        '[data-testid="composer-suggestion-popup"]',
      )!;
      expect(matPopup).not.toBeNull();
      expect(composerRegion.contains(matPopup)).toBe(false);

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("до `/work/проект-один`, после");
      expect(createSession).not.toHaveBeenCalled();

      // Leading / opens only supported app commands with honest unavailable skills catalog note
      textarea.value = "/модель текст";
      textarea.setSelectionRange(3, 3);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      const cmdPopup = document.body.querySelector<HTMLElement>(
        '[data-testid="composer-suggestion-popup"]',
      )!;
      expect(cmdPopup).not.toBeNull();
      expect(composerRegion.contains(cmdPopup)).toBe(false);
      expect(cmdPopup.textContent).toContain("/model");
      expect(cmdPopup.textContent).toContain("Приложение:");
      expect(cmdPopup.textContent).toContain("Каталог команд среды недоступен");

      // Applying /model removes full /модель token, keeps remaining text, opens model menu, never submits
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("текст");
      expect(document.body.querySelector('[data-testid="composer-model-menu"]')).not.toBeNull();
      expect(createSession).not.toHaveBeenCalled();

      // Close model menu via Esc
      document.body
        .querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();

      // Typing /model, dismissing with Esc, then pressing Enter still runs app command locally instead of sending
      textarea.focus();
      textarea.value = "/model";
      textarea.setSelectionRange(6, 6);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
      expect(textarea.value).toBe("/model");
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("");
      expect(document.body.querySelector('[data-testid="composer-model-menu"]')).not.toBeNull();
      expect(createSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();

      // URLs and filesystem paths never trigger / popup
      textarea.value = "https://example.com/model";
      textarea.setSelectionRange(25, 25);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      textarea.value = "/usr/local/bin";
      textarea.setSelectionRange(14, 14);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("enforces desktop/phone Enter, IME/repeat/double-click guards, single round button, Cmd+Enter alternative, and portaled one-shot menu", async () => {
    const restorePlatform = stubNavigatorPlatform(
      "MacIntel",
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)",
    );
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const steerSession = vi.fn<ZavodApi["steerSession"]>(async (_n, _s, commandId) => ({
      commandId,
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ submitInput, steerSession, stopSession });
    stores.preferences.setBusySubmitMode("queue");
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
      ],
      { status: "running" },
    );
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const primaryTipDesc = () => {
        const id = primaryBtn().getAttribute("aria-describedby");
        return id ? (document.getElementById(id)?.textContent ?? "") : "";
      };

      // Permanent mode row is removed; only one round primary button exists
      const modeButtons = Array.from(host.querySelectorAll<HTMLButtonElement>("button")).filter(
        (b) => ["send", "queue", "steer"].includes(b.textContent?.trim() ?? ""),
      );
      expect(modeButtons).toHaveLength(0);

      // Busy session + empty input -> Stop session process
      expect(primaryBtn().getAttribute("aria-label")).toBe("Остановить процесс сессии");
      expect(primaryTipDesc()).toContain("на момент получения команды");
      expect(primaryTipDesc()).toContain("поставит очередь на паузу");
      expect(primaryTipDesc()).toContain("открытые запросы");
      expect(primaryTipDesc()).not.toContain("..");
      expect(primaryTipDesc()).toContain("Сочетание: Enter");

      // Busy session + input -> Queue message; Shift+Enter, IME, repeat do not submit
      textarea.focus();
      textarea.value = "Follow up";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().getAttribute("aria-label")).toBe("Поставить в очередь");
      expect(primaryTipDesc()).toContain("Сочетание: Enter · ⌘↵");

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", shiftKey: true, bubbles: true, cancelable: true }));
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true, cancelable: true }));
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", repeat: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).not.toHaveBeenCalled();

      // Cmd+Enter executes the primary Queue mode without switching to Steer and advances to home (no other inbox items)
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(submitInput.mock.calls[0][3].mode).toBe("queue");
      expect(steerSession).not.toHaveBeenCalled();
      expect(stores.session.activeSessionId).toBeNull();

      // Re-open sess-1 and verify desktop plain Enter executes primary Queue while staying in sess-1
      activateSession(
        stores,
        [
          {
            seq: 1,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "turn-1",
            createdAt: "2026-12-06T00:00:00Z",
            payload: { kind: "turn", status: "started" },
          },
        ],
        { status: "running" },
      );
      await flushAll();
      textarea.focus();
      textarea.value = "Queued via Enter";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][3].mode).toBe("queue");
      expect(stores.session.activeSessionId).toBe("sess-1");

      // Right-click opens compact portaled one-shot menu (alternatives only, no duplicate primary, no ⌘ shortcut badge);
      // selecting Steer executes one-shot guarded Steer without changing Queue preference
      textarea.value = "Follow up";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      const steerMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-actions"]')!;
      expect(steerMenu).not.toBeNull();
      expect(composerRegion.contains(steerMenu)).toBe(false);
      expect(steerMenu.className).toContain("w-[min(260px");
      const menuItems = Array.from(steerMenu.querySelectorAll<HTMLButtonElement>('[data-testid="composer-action-item"]'));
      expect(menuItems.map((el) => el.dataset.action)).toEqual(["steer", "stop"]);
      expect(menuItems[0].textContent).not.toContain("⌘");
      expect(menuItems[1].textContent).not.toContain("⌘");
      menuItems[0].click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-1",
        text: "Follow up",
      });

      // Selecting Stop from the one-shot menu executes stop and keeps text
      textarea.value = "Keep my draft";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-actions"]')!;
      menu.querySelector<HTMLButtonElement>('[data-action="stop"]')!.click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);
      expect(textarea.value).toBe("Keep my draft");

      // Shift+F10 opens one-shot menu; if turn finishes while open, stale Steer click is ignored
      primaryBtn().dispatchEvent(
        new KeyboardEvent("keydown", { key: "F10", shiftKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      const menuBeforeFinish = document.body.querySelector<HTMLElement>(
        '[data-testid="composer-actions"]',
      )!;
      expect(menuBeforeFinish).not.toBeNull();
      const steerItem = menuBeforeFinish.querySelector<HTMLButtonElement>('[data-action="steer"]')!;
      stores.session.session = makeSession({ id: "sess-1", status: "idle" });
      await flushAll();
      steerItem.click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(submitInput).toHaveBeenCalledTimes(2);

      // When supportsSteer is false, one-shot menu shows disabled Steer explanation without shortcut,
      // and Stop explains queue consequences; when preference is steer, Cmd+Enter must NOT silently redirect to queue
      stores.session.session = makeSession({ id: "sess-1", status: "running" });
      stores.session.queue = [
        {
          id: "q-1",
          sessionId: "sess-1",
          position: 1,
          intakeCommandId: "cmd-q-1",
          state: "queued",
          text: "Waiting item",
          version: 1,
          createdAt: "2026-12-06T00:00:01Z",
          updatedAt: "2026-12-06T00:00:01Z",
        },
      ];
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        capabilities: [
          {
            ...stores.shell.nodes["node-local"].capabilities[0],
            supportsSteer: false,
          },
        ],
      };
      stores.preferences.setBusySubmitMode("steer");
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true, cancelable: true }));
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(submitInput).toHaveBeenCalledTimes(2);
      stores.preferences.setBusySubmitMode("queue");
      await flushAll();
      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      const noSteerMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-actions"]')!;
      const disabledSteer = noSteerMenu.querySelector<HTMLButtonElement>('[data-action="steer"]')!;
      const stopWithQueue = noSteerMenu.querySelector<HTMLButtonElement>('[data-action="stop"]')!;
      expect(disabledSteer.disabled).toBe(true);
      expect(disabledSteer.textContent).not.toContain("⌘");
      expect(disabledSteer.textContent).toContain("не поддерживает уточнение");
      expect(stopWithQueue.textContent).toContain("поставит очередь на паузу");
      primaryBtn().click();
      stores.session.queue = [];
      await flushAll();

      // Narrow desktop window (780x900 with mouse): Enter selects /model suggestion and submits normal text
      setPointerMedia("desktop");
      layout.setViewportWidth(780);
      await flushAll();
      textarea.focus();
      textarea.value = "/mod";
      textarea.setSelectionRange(4, 4);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).not.toBeNull();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-model-menu"]')).not.toBeNull();
      document.body
        .querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();

      textarea.value = "Narrow desktop submit";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryTipDesc()).toContain("Сочетание: Enter · ⌘↵");
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(3);

      // Touch phone (320px, coarse pointer): plain Enter inserts newline (no submit),
      // tooltip keeps Ctrl+Enter shortcut without ⌘↵, and 1.6s long-press keeps menu open after release
      layout.setViewportWidth(1365);
      await flushAll();
      setPointerMedia("touchPhone");
      setWindowSize(320, window.innerHeight);
      layout.setViewportWidth(320);
      textarea.value = "Touch phone draft";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryTipDesc()).toContain("Сочетание: Ctrl+Enter");
      expect(primaryTipDesc()).not.toContain("⌘↵");
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(3);

      vi.useFakeTimers();
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "touch", pointerId: 7 });
      vi.advanceTimersByTime(1600);
      vi.useRealTimers();
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();

      setWindowSize(320, 520);
      window.dispatchEvent(new Event("resize"));
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "touch", pointerId: 7 });
      primaryBtn().click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();
      expect(submitInput).toHaveBeenCalledTimes(3);
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Touch phone 320px: one-shot menu exposes Steer without ⌘ shortcut badge,
      // and disabled state keeps blocking reason
      primaryBtn().click();
      stores.shell.nodes["node-local"] = {
        ...stores.shell.nodes["node-local"],
        capabilities: [
          { ...stores.shell.nodes["node-local"].capabilities[0], supportsSteer: true },
        ],
      };
      await flushAll();
      expect(primaryTipDesc()).toContain("Сочетание: Ctrl+Enter");
      expect(primaryTipDesc()).not.toContain("⌘↵");

      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      const phoneMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-actions"]')!;
      expect(phoneMenu).not.toBeNull();
      const phoneSteerItem = phoneMenu.querySelector<HTMLButtonElement>('[data-action="steer"]')!;
      expect(phoneSteerItem.disabled).toBe(false);
      expect(phoneSteerItem.textContent).not.toContain("⌘");
      primaryBtn().click();
      await flushAll();

      stores.session.session = makeSession({ id: "sess-1", status: "idle" });
      stores.composer.setDraftText("node-local", "sess-1", "");
      await flushAll();
      expect(primaryTipDesc()).toContain("Введите сообщение или прикрепите файл");
      expect(primaryTipDesc()).toContain("Сочетание: Ctrl+Enter");
    } finally {
      unmount(component);
      restorePlatform();
    }
  });

  it("blocks unintended Stop on Enter repeat, double-click/tap across action change, and handles mouse hold/leave/scroll/cancel", async () => {
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ submitInput, stopSession });
    stores.preferences.setBusySubmitMode("queue");
    activateSession(stores, [], { status: "running" });
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    setPointerMedia("desktop");

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

      // Holding Enter on primary button: first press submits Queue, button flips to Stop,
      // repeated Enter keydown is prevented and follow-up click before keyup does not trigger Stop.
      textarea.value = "First queued";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("queue");

      primaryBtn().focus();
      primaryBtn().dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", repeat: false, bubbles: true, cancelable: true }),
      );
      primaryBtn().click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(primaryBtn().dataset.action).toBe("stop");

      const repeatEv = new KeyboardEvent("keydown", {
        key: "Enter",
        repeat: true,
        bubbles: true,
        cancelable: true,
      });
      primaryBtn().dispatchEvent(repeatEv);
      expect(repeatEv.defaultPrevented).toBe(true);
      primaryBtn().click();
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();
      primaryBtn().dispatchEvent(new KeyboardEvent("keyup", { key: "Enter", bubbles: true }));

      // An earlier tap on another control can increment detail. This
      // independent gesture sends the edited draft without enabling Stop
      // on the subsequent duplicate or rapid tap.
      textarea.value = "Second queued";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "touch", pointerId: 10, button: 0 });
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "touch", pointerId: 10, button: 0 });
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 3 }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(primaryBtn().dataset.action).toBe("stop");
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 2 }));
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      // Pointerdown as Queue, action flips to Stop before release -> click does not trigger Stop
      textarea.value = "Third queued";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "mouse", pointerId: 2, button: 0 });
      stores.composer.setDraftText("node-local", "sess-1", "");
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("stop");
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "mouse", pointerId: 2, button: 0 });
      primaryBtn().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      // Mouse 1.6s hold opens menu and keeps it open on release; repeat Enter on menuitem is prevented
      textarea.value = "Hold menu draft";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      vi.useFakeTimers();
      dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "mouse", pointerId: 3, button: 0 });
      vi.advanceTimersByTime(1600);
      vi.useRealTimers();
      await flushAll();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-actions"]')!;
      expect(menu).not.toBeNull();
      dispatchPointer(primaryBtn(), "pointerup", { pointerType: "mouse", pointerId: 3, button: 0 });
      primaryBtn().click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();

      const menuRepeat = new KeyboardEvent("keydown", {
        key: "Enter",
        repeat: true,
        bubbles: true,
        cancelable: true,
      });
      menu.querySelector<HTMLButtonElement>('[data-action="stop"]')!.dispatchEvent(menuRepeat);
      expect(menuRepeat.defaultPrevented).toBe(true);
      expect(stopSession).not.toHaveBeenCalled();

      // Close menu, then verify pointerleave / scroll / pointercancel cancel pending long-press
      primaryBtn().click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).toBeNull();

      for (const cancelKind of ["leave", "scroll", "cancel"] as const) {
        vi.useFakeTimers();
        dispatchPointer(primaryBtn(), "pointerdown", { pointerType: "mouse", pointerId: 9, button: 0 });
        vi.advanceTimersByTime(200);
        if (cancelKind === "leave") {
          dispatchPointer(primaryBtn(), "pointerleave", { pointerType: "mouse", pointerId: 9 });
        } else if (cancelKind === "scroll") {
          document.dispatchEvent(new Event("scroll"));
        } else {
          dispatchPointer(primaryBtn(), "pointercancel", { pointerType: "mouse", pointerId: 9 });
        }
        vi.advanceTimersByTime(500);
        vi.useRealTimers();
        await flushAll();
        expect(document.body.querySelector('[data-testid="composer-actions"]')).toBeNull();
      }
    } finally {
      unmount(component);
    }
  });

  it("keeps primary Queue after one-shot Cmd+Enter Steer rejection or 502 and retries explicitly with original Steer mode and expectedTurnId", async () => {
    const steerSession = vi
      .fn<ZavodApi["steerSession"]>()
      .mockRejectedValueOnce(new ApiError(409, "conflict", "Steer rejected"))
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockImplementationOnce(async (_n, _s, commandId) => ({
        commandId,
        mode: "steer",
        accepted: true,
        replayed: true,
        deliveryState: "delivered",
      }));
    const stores = createTestStores({ steerSession });
    stores.preferences.setBusySubmitMode("queue");
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
      ],
      { status: "running" },
    );
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    setPointerMedia("desktop");

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

      textarea.focus();
      textarea.value = "Urgent steer";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(primaryBtn().dataset.action).toBe("queue");

      // Server rejection on one-shot menu Steer keeps primary button as Queue
      const triggerMenuSteer = async () => {
        primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
        await flushAll();
        document.body
          .querySelector<HTMLButtonElement>('[data-testid="composer-actions"] [data-action="steer"]')!
          .click();
        await flushAll();
      };
      await triggerMenuSteer();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-1",
        text: "Urgent steer",
      });
      expect(primaryBtn().dataset.action).toBe("queue");

      // 502 uncertain on one-shot menu Steer keeps primary as Queue, shows unchanged pending STEER alert,
      // and explicit retry resends with the original commandId and expectedTurnId
      await triggerMenuSteer();
      expect(primaryBtn().dataset.action).toBe("queue");
      expect(primaryBtn().getAttribute("aria-disabled")).toBe("true");
      primaryBtn().click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(2);
      const alert = host.querySelector<HTMLElement>('[data-testid="session-submission-alert"]')!;
      expect(alert.textContent).toContain("Уточнение");
      expect(alert.textContent).toContain("Повторите с тем же ключом");
      expect(alert.textContent).not.toContain("новый черновик сохранится");

      const retryBtn = alert.querySelector<HTMLButtonElement>('[data-testid="retry-same-id-btn"]')!;
      retryBtn.click();
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(3);
      expect(steerSession.mock.calls[2][2]).toBe(steerSession.mock.calls[1][2]);
      expect(steerSession.mock.calls[2][3]).toEqual({
        expectedTurnId: "turn-1",
        text: "Urgent steer",
      });
      expect(textarea.value).toBe("");
    } finally {
      unmount(component);
    }
  });

  it("handles local / commands on draft recovery continue without breaking immutable frozen key replay", async () => {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: makeSession({ id: "sess-cmd-rec", title: "Recovery commands" }),
    }));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "Rejected first send"))
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Tunnel dropped"))
      .mockImplementationOnce(async (_n, _s, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: true,
        deliveryAttemptId: "del-retry",
        deliveryState: "delivered" as const,
      }));
    const stores = createTestStores({ createSession, submitInput });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    setPointerMedia("desktop");
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    const typeAndDismiss = async (textarea: HTMLTextAreaElement, value: string) => {
      textarea.value = value;
      textarea.setSelectionRange(value.length, value.length);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();
    };

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      const fileClickSpy = vi
        .spyOn(host.querySelector<HTMLInputElement>('input[type="file"][multiple]')!, "click")
        .mockImplementation(() => {});

      textarea.focus();
      await typeAndDismiss(textarea, "Initial prompt");
      host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);

      // /files runs locally via draft-continue; disabled /model shows reason and keeps text
      await typeAndDismiss(textarea, "/files");
      host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
      await flushAll();
      expect(fileClickSpy).toHaveBeenCalledTimes(1);
      expect(textarea.value).toBe("");
      expect(submitInput).toHaveBeenCalledTimes(1);

      await typeAndDismiss(textarea, "/model");
      host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(textarea.value).toBe("/model");
      expect(host.querySelector('[data-testid="draft-validation-alert"]')?.textContent).toContain(
        "Параметры запуска зафиксированы",
      );

      // 502 freezes pending input; continue replays exact commandId
      await typeAndDismiss(textarea, "Real prompt after recovery");
      host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
      await flushAll();
      const frozenCommandId = submitInput.mock.calls[1][2];
      host.querySelector<HTMLButtonElement>('[data-testid="draft-continue"]')!.click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(3);
      expect(submitInput.mock.calls[2][2]).toBe(frozenCommandId);
      expect(submitInput.mock.calls[2][3].text).toBe("Real prompt after recovery");
    } finally {
      unmount(component);
    }
  });

  it("handles session / commands across one-shot menu and Ctrl+Enter while preserving immutable Retry (same ID)", async () => {
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Session send lost"))
      .mockImplementationOnce(async (_n, _s, commandId, body) => ({
        commandId,
        mode: body.mode,
        accepted: true,
        replayed: true,
        deliveryState: "delivered" as const,
      }));
    const stores = createTestStores({ submitInput });
    stores.preferences.setBusySubmitMode("queue");
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-cmd-live",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
      ],
      { id: "sess-cmd-live", status: "running" },
    );
    setPointerMedia("desktop");
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      const fileClickSpy = vi
        .spyOn(host.querySelector<HTMLInputElement>('input[type="file"][multiple]')!, "click")
        .mockImplementation(() => {});

      textarea.value = "/files";
      textarea.setSelectionRange(6, 6);
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      await flushAll();

      host
        .querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!
        .dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>('[data-testid="composer-actions"] [data-action="steer"]')!
        .click();
      await flushAll();
      expect(fileClickSpy).toHaveBeenCalledTimes(1);
      expect(textarea.value).toBe("");
      expect(submitInput).not.toHaveBeenCalled();

      // Disabled command on Ctrl+Enter while resyncing shows notice and keeps text
      stores.session.resyncing = true;
      textarea.value = "/files";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(submitInput).not.toHaveBeenCalled();
      expect(textarea.value).toBe("/files");
      expect(host.querySelector('[data-testid="composer-command-notice"]')?.textContent).toContain(
        "Unavailable while resyncing session",
      );

      // Immutable Retry (same ID) replays frozen message even if draft now contains /files
      stores.session.resyncing = false;
      textarea.value = "Frozen session message";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      const pendingCmdId = submitInput.mock.calls[0][2];

      textarea.value = "/files";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="retry-same-id-btn"]')!
        .click();
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(2);
      expect(submitInput.mock.calls[1][2]).toBe(pendingCmdId);
      expect(submitInput.mock.calls[1][3].text).toBe("Frozen session message");
      expect(textarea.value).toBe("/files");
    } finally {
      unmount(component);
    }
  });

  it("keeps a single session-wide Stop control in Composer, isolates stale session responses, and shows localized 403 stop errors", async () => {
    let rejectStopA!: (err: Error) => void;
    let rejectStopB!: (err: Error) => void;
    const stopSession = vi
      .fn<ZavodApi["stopSession"]>()
      .mockImplementationOnce(() => new Promise((_res, rej) => { rejectStopA = rej; }))
      .mockImplementationOnce(() => new Promise((_res, rej) => { rejectStopB = rej; }))
      .mockResolvedValueOnce({ ok: true });
    const stores = createTestStores({ stopSession });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    let now = 1_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => now);

    const openSessionSnapshot = async (overrides: Partial<Session>) => {
      const session = makeSession(overrides);
      stores.session.open("node-local", session.id);
      stores.session.handleFrame({
        type: "session.snapshot",
        subId: stores.session.activeSubId!,
        nodeId: "node-local",
        sessionId: session.id,
        nodeEpoch: "epoch-1",
        seq: 1,
        state: {
          session,
          streams: [makeRootStream({ sessionId: session.id })],
          events: [],
          queue: [],
          dialogs: [],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();
    };

    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    const primaryStop = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;

    try {
      await openSessionSnapshot({ id: "sess-a", status: "running", queuePaused: true });

      // Single Stop button only (no duplicate Stop in queue); held Stop disables it and prevents duplicates
      expect(
        host.querySelectorAll('button[data-action="stop"], button[aria-label="Остановить процесс сессии"]'),
      ).toHaveLength(1);
      primaryStop().click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);
      expect(primaryStop().disabled).toBe(true);
      primaryStop().click();
      await stores.session.stop();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(1);

      // Real target switch to sess-b resets Stop state; late 403 from sess-a does not alter sess-b or show stale error
      await openSessionSnapshot({ id: "sess-b", status: "running", queuePaused: true });
      expect(primaryStop().disabled).toBe(false);

      now += 500;
      primaryStop().click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(2);
      expect(primaryStop().disabled).toBe(true);

      rejectStopA(new ApiError(403, "forbidden", "Denied A"));
      await flushAll();
      expect(stores.session.stopping).toBe(true);
      expect(primaryStop().disabled).toBe(true);
      expect(host.querySelector('[data-testid="session-stop-error"]')).toBeNull();

      // 403 on current session shows localized alert without unhandled ApiError and allows retry
      rejectStopB(new ApiError(403, "forbidden", "Denied B"));
      await flushAll();
      expect(host.querySelector('[data-testid="session-stop-error"]')?.textContent).toContain(
        "Не удалось остановить процесс сессии",
      );
      expect(primaryStop().disabled).toBe(false);

      primaryStop().click();
      await flushAll();
      expect(stopSession).toHaveBeenCalledTimes(3);
      expect(host.querySelector('[data-testid="session-stop-error"]')).toBeNull();
    } finally {
      nowSpy.mockRestore();
      unmount(component);
    }
  });

  function pressKey(
    target: EventTarget,
    key: string,
    init: KeyboardEventInit = {},
  ): KeyboardEvent {
    const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
    target.dispatchEvent(ev);
    return ev;
  }

  async function setTextAtEnd(textarea: HTMLTextAreaElement, value: string): Promise<void> {
    textarea.focus();
    textarea.value = value;
    textarea.setSelectionRange(value.length, value.length);
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
  }

  function setupDisabledAccessPopupApp(overrides: Partial<ZavodApi> = {}) {
    const createSession = vi.fn<ZavodApi["createSession"]>(async (_n, commandId) => ({
      commandId,
      created: true,
      session: makeSession({ id: "sess-created" }),
    }));
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stores = createTestStores({ createSession, submitInput, ...overrides });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      capabilities: [{ ...stores.shell.nodes["node-local"].capabilities[0], permissionModes: [] }],
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    setPointerMedia("desktop");
    return { stores, layout, createSession, submitInput };
  }

  it("absorbs Enter on disabled /acc popup in draft mode with attachment while preserving IME, Shift+Enter, exact /access notice, and Tab/Shift+Tab on + menu", async () => {
    const { stores, layout, createSession, submitInput } = setupDisabledAccessPopupApp();
    stores.firstSend.setNodeId("node-local");
    stores.firstSend.addFiles([new File(["draft-body"], "note.txt", { type: "text/plain" })]);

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
      const fileClickSpy = vi
        .spyOn(host.querySelector<HTMLInputElement>('input[type="file"][multiple]')!, "click")
        .mockImplementation(() => {});

      // Draft mode with attachment: disabled /access absorbs Enter and repeat Enter without creating session
      await setTextAtEnd(textarea, "/acc");
      expect(
        document.body.querySelector('[data-testid="composer-suggestion-popup"]')?.textContent,
      ).toContain("/access");

      const enterDraft = pressKey(textarea, "Enter");
      const repeatDraft = pressKey(textarea, "Enter", { repeat: true });
      await flushAll();
      expect(enterDraft.defaultPrevented).toBe(true);
      expect(repeatDraft.defaultPrevented).toBe(true);
      expect(createSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();
      expect(textarea.value).toBe("/acc");
      expect(document.body.querySelector('[data-testid="composer-access-menu"]')).toBeNull();

      // IME and Shift+Enter are not swallowed while popup is open
      expect(pressKey(textarea, "Enter", { isComposing: true }).defaultPrevented).toBe(false);
      expect(pressKey(textarea, "Enter", { shiftKey: true }).defaultPrevented).toBe(false);

      // Exact disabled /access still surfaces explicit validation notice without submitting
      await setTextAtEnd(textarea, "/access");
      pressKey(textarea, "Enter");
      await flushAll();
      expect(createSession).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="draft-validation-alert"]')?.textContent).toContain(
        "Режимы доступа недоступны",
      );

      // Shift+Tab from + material popup closes popup without preventing default or opening file picker
      addBtn.focus();
      addBtn.click();
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).not.toBeNull();
      const shiftTabAdd = pressKey(addBtn, "Tab", { shiftKey: true });
      await flushAll();
      expect(shiftTabAdd.defaultPrevented).toBe(false);
      expect(fileClickSpy).not.toHaveBeenCalled();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      // Plain Tab on + button still activates the enabled file picker item
      addBtn.click();
      await flushAll();
      const tabAdd = pressKey(addBtn, "Tab");
      await flushAll();
      expect(tabAdd.defaultPrevented).toBe(true);
      expect(fileClickSpy).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("absorbs Enter on disabled /acc popup in session mode with attachment while preserving Shift+Tab, unmatched /zzz submit, and touch-phone newline", async () => {
    const putSessionUpload = vi.fn<ZavodApi["putSessionUpload"]>(
      async (_n, _s, attachmentId, file) => ({
        id: attachmentId,
        name: file.name,
        relativePath: `uploads/${file.name}`,
        mimeType: file.type || "text/plain",
        sizeBytes: file.size,
        createdAt: "2026-12-06T00:00:00Z",
      }),
    );
    const { stores, layout, submitInput } = setupDisabledAccessPopupApp({ putSessionUpload });
    activateSession(stores, [], { id: "sess-acc", status: "idle" });

    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      await stores.composer.uploadFiles(
        "node-local",
        "sess-acc",
        [new File(["session-body"], "report.txt", { type: "text/plain" })],
      );
      await flushAll();
      expect(stores.composer.getDraft("node-local", "sess-acc").uploads).toHaveLength(1);

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;

      // Session mode with attached file: /acc with disabled /access absorbs Enter without sending text or attachments
      await setTextAtEnd(textarea, "/acc");
      const enterSession = pressKey(textarea, "Enter");
      await flushAll();
      expect(enterSession.defaultPrevented).toBe(true);
      expect(submitInput).not.toHaveBeenCalled();
      expect(textarea.value).toBe("/acc");

      // Shift+Tab in textarea with open / popup closes popup naturally without selecting
      const shiftTabTextarea = pressKey(textarea, "Tab", { shiftKey: true });
      await flushAll();
      expect(shiftTabTextarea.defaultPrevented).toBe(false);
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
      expect(textarea.value).toBe("/acc");

      // Empty query /zzz hides popup so desktop Enter submits text and attached file normally
      await setTextAtEnd(textarea, "/zzz");
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
      pressKey(textarea, "Enter");
      await flushAll();
      expect(submitInput).toHaveBeenCalledTimes(1);
      expect(submitInput.mock.calls[0][3].text).toBe("/zzz");
      expect(submitInput.mock.calls[0][3].attachments).toHaveLength(1);

      // Touch phone: Enter with open /acc popup is not prevented (keeps newline) and does not submit
      setPointerMedia("touchPhone");
      layout.setViewportWidth(360);
      await flushAll();
      await setTextAtEnd(textarea, "/acc");
      const phoneEnter = pressKey(textarea, "Enter");
      await flushAll();
      expect(phoneEnter.defaultPrevented).toBe(false);
      expect(submitInput).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("handles Cmd+. / Ctrl+. stop hotkey preserving text & selection, respects focus/modal guards, and exposes shortcut-rich tooltip on Mac and non-Mac", async () => {
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ stopSession });
    stores.preferences.setBusySubmitMode("queue");
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-06T00:00:01Z",
          payload: { kind: "message", role: "assistant", text: "Working on task" },
        },
      ],
      { status: "running" },
    );
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    setPointerMedia("desktop");

    const restoreMac = stubNavigatorPlatform(
      "MacIntel",
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)",
    );
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      const primaryBtn = () =>
        host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const primaryTipDesc = () => {
        const id = primaryBtn().getAttribute("aria-describedby");
        return id ? (document.getElementById(id)?.textContent ?? "") : "";
      };

      // Strictly 1 circular action button on the right; zero native title attrs on composer buttons
      expect(host.querySelectorAll('[data-testid="composer-send"]')).toHaveLength(1);
      expect(primaryBtn().getAttribute("title")).toBeNull();

      // Busy with draft text: tooltip advertises primary action, Cmd+Enter alternative, Cmd+. stop, and RMB menu
      textarea.focus();
      textarea.value = "Draft with selected words";
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      textarea.setSelectionRange(6, 10);
      textarea.dispatchEvent(new Event("select", { bubbles: true }));
      await flushAll();

      const macDesc = primaryTipDesc();
      expect(macDesc).toContain("Поставить в очередь");
      expect(macDesc).toContain("⌘↵ — отправить и перейти дальше");
      expect(macDesc).toContain("⌘. — остановить ход");
      expect(macDesc).toContain("ПКМ");

      // Only an expanded native dialog owns shortcuts. Keep it inline for the
      // positive search and stop checks below.
      const preview = document.createElement("dialog");
      preview.open = true;
      preview.setAttribute("aria-modal", "true");
      host.append(preview);
      for (const key of [".", "k", "f"]) {
        const command = new KeyboardEvent("keydown", { key, metaKey: true, bubbles: true, cancelable: true });
        window.dispatchEvent(command);
        expect(command.defaultPrevented).toBe(false);
      }
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();
      expect(document.querySelector('[data-testid="command-palette"], [data-testid="session-search-bar"]')).toBeNull();
      preview.setAttribute("aria-modal", "false");

      // Guard: while focus is in sidebar, Cmd+. does NOT trigger stop
      const sidebarBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-new-session-btn"]',
      )!;
      sidebarBtn.focus();
      const sidebarDot = new KeyboardEvent("keydown", {
        key: ".",
        metaKey: true,
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(sidebarDot);
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      // Guard: while local search is open, Cmd+. does NOT trigger stop
      textarea.focus();
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: "f", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(document.querySelector('[data-testid="session-search-bar"]')).not.toBeNull();
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: ".", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();
      document
        .querySelector<HTMLInputElement>('[data-testid="session-search-input"]')!
        .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
      await flushAll();

      // Guard: while composer one-shot menu is open, Cmd+. does NOT trigger stop
      primaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();
      window.dispatchEvent(
        new KeyboardEvent("keydown", { key: ".", metaKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();
      primaryBtn().click();
      await flushAll();

      // Focused in composer textarea: Cmd+. stops active turn WITHOUT clearing draft text or selection!
      textarea.focus();
      textarea.setSelectionRange(6, 10);
      const stopHotkey = new KeyboardEvent("keydown", {
        key: ".",
        metaKey: true,
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(stopHotkey);
      await flushAll();
      expect(stopHotkey.defaultPrevented).toBe(true);
      expect(stopSession).toHaveBeenCalledTimes(1);
      expect(textarea.value).toBe("Draft with selected words");
      expect(textarea.selectionStart).toBe(6);
      expect(textarea.selectionEnd).toBe(10);

      // Ctrl+. also works when focus is in the feed (after stopPhase resets for a new active turn)
      stores.session.dismissStopError();
      stores.session.stopPhase = "idle";
      stores.session.stopPending = false;
      await flushAll();
      const feedScroll = host.querySelector<HTMLElement>(".virtual-scroll-region")!;
      feedScroll.focus();
      const ctrlDot = new KeyboardEvent("keydown", {
        key: ".",
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      window.dispatchEvent(ctrlDot);
      await flushAll();
      expect(ctrlDot.defaultPrevented).toBe(true);
      expect(stopSession).toHaveBeenCalledTimes(2);
    } finally {
      unmount(component);
      restoreMac();
    }

    // Non-Mac platform renders Ctrl+↵ and Ctrl+. in tooltip instead of ⌘,
    // routes Ctrl+Enter to primary send-and-advance (keeping Queue while busy and Send when idle).
    const restoreWin = stubNavigatorPlatform(
      "Win32",
      "Mozilla/5.0 (Windows NT 10.0; Win64; x64)",
    );
    const winComponent = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    try {
      stores.session.stopPhase = "idle";
      stores.session.stopPending = false;
      await flushAll();
      const winBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
      const winDesc = document.getElementById(winBtn.getAttribute("aria-describedby")!)?.textContent ?? "";
      expect(winDesc).toContain("Ctrl+↵ — отправить и перейти дальше");
      expect(winDesc).toContain("Ctrl+. — остановить ход");
      expect(winDesc).not.toContain("⌘");

      // Pressing Ctrl+Enter on Windows triggers the primary Queue mode (without switching to Steer)
      const steerSpy = vi.spyOn(stores.api, "steerSession").mockResolvedValue({
        commandId: "cmd-win-steer",
        mode: "steer",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-win-steer",
        deliveryState: "dispatching",
      });
      const submitSpy = vi.spyOn(stores.api, "submitInput").mockResolvedValue({
        commandId: "cmd-win-idle",
        mode: "queue",
        accepted: true,
        replayed: false,
        deliveryState: "delivered",
      });
      const winTa = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      winTa.focus();
      winTa.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(steerSpy).not.toHaveBeenCalled();
      expect(submitSpy).toHaveBeenCalledTimes(1);
      expect(submitSpy.mock.calls[0][3].mode).toBe("queue");

      // When session becomes idle on Windows/Linux, Ctrl+Enter submits primary send
      activateSession(stores, [], { status: "idle" });
      stores.composer.setDraftText("node-local", "sess-1", "Idle Windows prompt");
      await flushAll();
      winTa.focus();
      winTa.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(submitSpy).toHaveBeenCalledTimes(2);
      expect(submitSpy.mock.calls[1][3].mode).toBe("send");
    } finally {
      unmount(winComponent);
      restoreWin();
    }
  });
});
