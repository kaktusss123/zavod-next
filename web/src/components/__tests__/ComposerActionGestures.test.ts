import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { StreamEvent } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

type PointerEventKind =
  | "pointerdown"
  | "pointermove"
  | "pointerup"
  | "pointerleave"
  | "pointercancel";

function activeTurnEvents(turnId = "turn-1"): StreamEvent[] {
  return [
    {
      seq: 1,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId,
      createdAt: "2026-12-06T00:00:01Z",
      payload: { kind: "turn", status: "started" },
    },
  ];
}

function advanceTurn(stores: AppStores, fromTurn: string, toTurn: string): void {
  const nextSeq = (stores.session.events.at(-1)?.seq ?? 1) + 1;
  stores.session.events = [
    ...stores.session.events,
    {
      seq: nextSeq,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: fromTurn,
      createdAt: "2026-12-06T00:00:02Z",
      payload: { kind: "turn", status: "completed" },
    },
    {
      seq: nextSeq + 1,
      sessionId: "sess-1",
      streamId: "stream-root",
      turnId: toTurn,
      createdAt: "2026-12-06T00:00:03Z",
      payload: { kind: "turn", status: "started" },
    },
  ];
}

function dispatchPointer(
  el: EventTarget,
  type: PointerEventKind,
  opts: {
    pointerType?: string;
    pointerId?: number;
    button?: number;
    clientX?: number;
    clientY?: number;
  } = {},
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
          pointerType: opts.pointerType ?? "mouse",
          pointerId: opts.pointerId ?? 1,
        })
      : Object.assign(new MouseEvent(type, init), {
          pointerType: opts.pointerType ?? "mouse",
          pointerId: opts.pointerId ?? 1,
        });
  el.dispatchEvent(ev);
}

function pressKey(
  el: EventTarget,
  type: "keydown" | "keyup",
  key: string,
  init: KeyboardEventInit = {},
): KeyboardEvent {
  const ev = new KeyboardEvent(type, { key, bubbles: true, cancelable: true, ...init });
  el.dispatchEvent(ev);
  return ev;
}

async function setDraft(textarea: HTMLTextAreaElement, value: string): Promise<void> {
  textarea.value = value;
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
  await flushAll();
}

function clickWithDetail(el: EventTarget, detail: number): void {
  el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail }));
}

function setDesktopPointer(): void {
  window.matchMedia = ((query: string) => ({
    matches: query.includes("fine") || query.includes("hover: hover"),
    media: query,
    onchange: null,
    addListener: () => {},
    removeListener: () => {},
    addEventListener: () => {},
    removeEventListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
}

describe("ComposerActionControl gesture guards", () => {
  let host: HTMLDivElement;
  let origMatchMedia: typeof window.matchMedia | undefined;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    origMatchMedia = window.matchMedia;
    setDesktopPointer();
  });

  afterEach(() => {
    host.remove();
    if (origMatchMedia === undefined) {
      delete (window as { matchMedia?: typeof window.matchMedia }).matchMedia;
    } else {
      window.matchMedia = origMatchMedia;
    }
    vi.restoreAllMocks();
  });

  function setupRunningComposer() {
    const steerSession = vi.fn<ZavodApi["steerSession"]>(async (_n, _s, commandId) => ({
      commandId,
      mode: "steer",
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stopSession = vi.fn<ZavodApi["stopSession"]>(async () => ({ ok: true }));
    const stores = createTestStores({ steerSession, stopSession });
    activateSession(stores, activeTurnEvents("turn-1"), { status: "running" });
    const component = mount(App, {
      target: host,
      props: {
        stores,
        layout: new LayoutStore({ viewportWidth: 1365, storage: null }),
        autoStart: false,
      },
    });
    const getTextarea = () =>
      host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
    const getPrimaryBtn = () =>
      host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!;
    return { stores, steerSession, stopSession, component, getTextarea, getPrimaryBtn };
  }

  it("keeps pointer destination snapshot across >10px move, leave/return, and scroll so turn change still cancels release click", async () => {
    const { stores, steerSession, component, getTextarea, getPrimaryBtn } =
      setupRunningComposer();

    try {
      await flushAll();
      await setDraft(getTextarea(), "Draft for turn 1");
      expect(getPrimaryBtn().dataset.action).toBe("steer");

      // 1. Press 7px left of center, drag 14px right inside same button -> turn changes -> release MUST NOT send
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 1, clientX: 13, clientY: 20 });
      dispatchPointer(getPrimaryBtn(), "pointermove", { pointerId: 1, clientX: 27, clientY: 20 });
      advanceTurn(stores, "turn-1", "turn-2");
      await flushAll();
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 1, clientX: 27, clientY: 20 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 2. Pointer leaves and returns while turn changes -> release MUST NOT send
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 2, clientX: 20, clientY: 20 });
      dispatchPointer(getPrimaryBtn(), "pointerleave", { pointerId: 2, clientX: 50, clientY: 20 });
      advanceTurn(stores, "turn-2", "turn-3");
      await flushAll();
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 2, clientX: 20, clientY: 20 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 3. Scroll while holding + turn change -> release MUST NOT send
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 3, clientX: 20, clientY: 20 });
      document.dispatchEvent(new Event("scroll"));
      advanceTurn(stores, "turn-3", "turn-4");
      await flushAll();
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 3, clientX: 20, clientY: 20 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 4. pointercancel clears pending press without opening menu; same-address 14px move still submits
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 4, clientX: 20, clientY: 20 });
      dispatchPointer(getPrimaryBtn(), "pointercancel", { pointerId: 4 });
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).toBeNull();

      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 5, clientX: 13, clientY: 20 });
      dispatchPointer(getPrimaryBtn(), "pointermove", { pointerId: 5, clientX: 27, clientY: 20 });
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 5, clientX: 27, clientY: 20 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-4",
        text: "Draft for turn 1",
      });
    } finally {
      unmount(component);
    }
  });

  it("cancels stale pointer/menu/Enter gestures on turn change and respects action-change guard until deliberate edit", async () => {
    let now = 20_000;
    const nowSpy = vi.spyOn(Date, "now").mockImplementation(() => now);
    const { stores, steerSession, stopSession, component, getTextarea, getPrimaryBtn } =
      setupRunningComposer();

    try {
      await flushAll();
      await setDraft(getTextarea(), "Steer for turn 1");

      // Pointerdown on turn-1 -> turn switches to turn-2 -> release blocked
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 1 });
      advanceTurn(stores, "turn-1", "turn-2");
      await flushAll();
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 1 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // Context menu closes on turn change without executing
      getPrimaryBtn().dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).not.toBeNull();
      advanceTurn(stores, "turn-2", "turn-3");
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-actions"]')).toBeNull();
      expect(stopSession).not.toHaveBeenCalled();

      // Enter keydown on turn-3 -> turn switches to turn-4 -> stale click blocked
      getPrimaryBtn().focus();
      pressKey(getPrimaryBtn(), "keydown", "Enter");
      advanceTurn(stores, "turn-3", "turn-4");
      await flushAll();
      getPrimaryBtn().click();
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // Fresh deliberate click on turn-4 succeeds
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 2 });
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 2 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-4",
        text: "Steer for turn 1",
      });

      // Immediate accidental click after steer -> stop flip is blocked; new edit clears guard
      expect(getPrimaryBtn().dataset.action).toBe("stop");
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      now += 100;
      await setDraft(getTextarea(), "Deliberate follow-up");
      expect(getPrimaryBtn().dataset.action).toBe("steer");
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(2);
      expect(steerSession.mock.calls[1][3]).toEqual({
        expectedTurnId: "turn-4",
        text: "Deliberate follow-up",
      });
    } finally {
      nowSpy.mockRestore();
      unmount(component);
    }
  });

  it("cancels held Space across turn change, address return, and action flip without blocking a subsequent independent click", async () => {
    const { stores, steerSession, stopSession, component, getTextarea, getPrimaryBtn } =
      setupRunningComposer();

    try {
      await flushAll();
      await setDraft(getTextarea(), "Steer text");

      // 1. Space hold + turn change + repeat + modifier + keyup-before-click -> blocked
      getPrimaryBtn().focus();
      pressKey(getPrimaryBtn(), "keydown", " ", { repeat: false });
      advanceTurn(stores, "turn-1", "turn-2");
      await flushAll();
      pressKey(getPrimaryBtn(), "keydown", " ", { repeat: true });
      pressKey(getPrimaryBtn(), "keydown", "Shift", { repeat: false });
      pressKey(getPrimaryBtn(), "keyup", " ");
      clickWithDetail(getPrimaryBtn(), 0);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 2. Address return (turn-2 -> turn-3 -> turn-2) while Space is held stays cancelled
      pressKey(getPrimaryBtn(), "keydown", " ", { repeat: false });
      const beforeSwitch = stores.session.events;
      advanceTurn(stores, "turn-2", "turn-3");
      await flushAll();
      stores.session.events = beforeSwitch;
      await flushAll();
      pressKey(getPrimaryBtn(), "keyup", " ");
      clickWithDetail(getPrimaryBtn(), 0);
      await flushAll();
      expect(steerSession).not.toHaveBeenCalled();

      // 3. Action change without address change (steer -> stop) cancels held Space and pointerdown
      pressKey(getPrimaryBtn(), "keydown", " ", { repeat: false });
      await setDraft(getTextarea(), "");
      expect(getPrimaryBtn().dataset.action).toBe("stop");
      pressKey(getPrimaryBtn(), "keyup", " ");
      clickWithDetail(getPrimaryBtn(), 0);
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      await setDraft(getTextarea(), "Back to steer");
      dispatchPointer(getPrimaryBtn(), "pointerdown", { pointerId: 9 });
      await setDraft(getTextarea(), "");
      dispatchPointer(getPrimaryBtn(), "pointerup", { pointerId: 9 });
      clickWithDetail(getPrimaryBtn(), 1);
      await flushAll();
      expect(stopSession).not.toHaveBeenCalled();

      // 4. Independent accessible click (detail: 0 without pointerdown/keydown) succeeds after cancellations
      await setDraft(getTextarea(), "Accessible steer");
      clickWithDetail(getPrimaryBtn(), 0);
      await flushAll();
      expect(steerSession).toHaveBeenCalledTimes(1);
      expect(steerSession.mock.calls[0][3]).toEqual({
        expectedTurnId: "turn-2",
        text: "Accessible steer",
      });
    } finally {
      unmount(component);
    }
  });
});
