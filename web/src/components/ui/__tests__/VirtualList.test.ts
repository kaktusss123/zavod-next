import { createRawSnippet, flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const virtualizerSpy = vi.hoisted(() => ({
  constructCount: 0,
}));

vi.mock("@tanstack/virtual-core", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/virtual-core")>();
  class SpyVirtualizer<
    TScrollElement extends Element | Window,
    TItemElement extends Element,
  > extends actual.Virtualizer<TScrollElement, TItemElement> {
    constructor(
      opts: ConstructorParameters<
        typeof actual.Virtualizer<TScrollElement, TItemElement>
      >[0],
    ) {
      super(opts);
      virtualizerSpy.constructCount += 1;
    }
  }
  return {
    ...actual,
    Virtualizer: SpyVirtualizer,
  };
});

import VirtualList from "../VirtualList.svelte";

interface TestTurn {
  id: string;
  label: string;
}

class MockResizeObserver {
  static instances: MockResizeObserver[] = [];
  callback: ResizeObserverCallback;
  observed = new Set<Element>();
  static pendingInitial = new Set<Element>();

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    MockResizeObserver.instances.push(this);
  }

  observe(target: Element): void {
    this.observed.add(target);
    MockResizeObserver.pendingInitial.add(target);
  }

  unobserve(target: Element): void {
    this.observed.delete(target);
    MockResizeObserver.pendingInitial.delete(target);
  }

  disconnect(): void {
    for (const target of this.observed) {
      MockResizeObserver.pendingInitial.delete(target);
    }
    this.observed.clear();
  }

  static flushInitial(resolveHeight: (target: Element) => number | null): void {
    const queued = Array.from(MockResizeObserver.pendingInitial);
    MockResizeObserver.pendingInitial.clear();
    for (const target of queued) {
      if (!target.isConnected) continue;
      const height = resolveHeight(target);
      if (height !== null && height > 0) {
        MockResizeObserver.trigger(target, height);
      }
    }
  }

  static trigger(target: Element, height: number): void {
    for (const inst of MockResizeObserver.instances) {
      if (!inst.observed.has(target)) continue;
      const entry = {
        target,
        contentRect: {
          width: 800,
          height,
          top: 0,
          left: 0,
          bottom: height,
          right: 800,
          x: 0,
          y: 0,
          toJSON: () => ({}),
        },
        borderBoxSize: [{ inlineSize: 800, blockSize: height }],
        contentBoxSize: [{ inlineSize: 800, blockSize: height }],
        devicePixelContentBoxSize: [{ inlineSize: 800, blockSize: height }],
      } as unknown as ResizeObserverEntry;
      inst.callback([entry], inst as unknown as ResizeObserver);
    }
  }
}

function parseTranslateY(element: HTMLElement): number {
  expect(element.style.transform).toBe("");
  const match = /^(-?\d+(?:\.\d+)?)px$/.exec(element.style.top);
  if (!match) {
    throw new Error(`Expected top in px, got: "${element.style.top}"`);
  }
  return Number(match[1]);
}

describe("VirtualList height persistence across appends and dynamic resizes", () => {
  const heightsByTurnId = new Map<string, number>();
  let originalResizeObserver: typeof globalThis.ResizeObserver | undefined;
  let originalGetBoundingClientRect: typeof HTMLElement.prototype.getBoundingClientRect;
  let originalClientHeightDescriptor: PropertyDescriptor | undefined;
  let originalClientWidthDescriptor: PropertyDescriptor | undefined;
  let host: HTMLDivElement;

  beforeEach(() => {
    virtualizerSpy.constructCount = 0;
    heightsByTurnId.clear();
    MockResizeObserver.instances = [];
    MockResizeObserver.pendingInitial.clear();

    originalResizeObserver = globalThis.ResizeObserver;
    globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver;

    originalGetBoundingClientRect = HTMLElement.prototype.getBoundingClientRect;
    HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
      const turnEl = this.querySelector<HTMLElement>("[data-turn-id]");
      const turnId = turnEl?.dataset.turnId;
      const height = turnId ? (heightsByTurnId.get(turnId) ?? 140) : 0;
      return {
        width: 800,
        height,
        top: 0,
        left: 0,
        bottom: height,
        right: 800,
        x: 0,
        y: 0,
        toJSON: () => ({}),
      };
    };

    originalClientHeightDescriptor = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "clientHeight",
    );
    originalClientWidthDescriptor = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "clientWidth",
    );
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get() {
        return 1000;
      },
    });
    Object.defineProperty(HTMLElement.prototype, "clientWidth", {
      configurable: true,
      get() {
        return 800;
      },
    });

    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    if (originalResizeObserver) {
      globalThis.ResizeObserver = originalResizeObserver;
    } else {
      Reflect.deleteProperty(globalThis, "ResizeObserver");
    }
    HTMLElement.prototype.getBoundingClientRect = originalGetBoundingClientRect;
    if (originalClientHeightDescriptor) {
      Object.defineProperty(
        HTMLElement.prototype,
        "clientHeight",
        originalClientHeightDescriptor,
      );
    }
    if (originalClientWidthDescriptor) {
      Object.defineProperty(
        HTMLElement.prototype,
        "clientWidth",
        originalClientWidthDescriptor,
      );
    }
  });

  it("does not recreate Virtualizer when items grow from 1 to 2 to 3 and preserves row 0 measured height (420px)", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const state = createVirtualListTestState([
      { id: "turn-1", label: "First long turn" },
    ]);
    heightsByTurnId.set("turn-1", 420);
    heightsByTurnId.set("turn-2", 180);
    heightsByTurnId.set("turn-3", 210);
    const offsets: number[] = [];

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 140,
        getItemKey: (item) => item.id,
        get overscan() {
          return state.overscan;
        },
        onLayoutChange() {
          const row = host.querySelector<HTMLElement>('[data-index="1"]');
          if (row) offsets.push(parseTranslateY(row));
        },
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      expect(virtualizerSpy.constructCount).toBe(1);

      const getRow = (index: number): HTMLElement => {
        const el = host.querySelector<HTMLElement>(`[data-index="${index}"]`);
        expect(el).not.toBeNull();
        return el!;
      };

      expect(parseTranslateY(getRow(0))).toBe(0);

      // Grow items: 1 -> 2
      state.items = [
        ...state.items,
        { id: "turn-2", label: "Second turn" },
      ];
      flushSync();

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(0))).toBe(0);
      expect(parseTranslateY(getRow(1))).toBeGreaterThanOrEqual(420);

      // Grow items: 2 -> 3
      state.items = [
        ...state.items,
        { id: "turn-3", label: "Third turn" },
      ];
      flushSync();

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(0))).toBe(0);
      expect(parseTranslateY(getRow(1))).toBe(420);
      expect(parseTranslateY(getRow(2))).toBe(600);

      // Simulate streaming / X-Ray expansion growing row 0 from 420px -> 560px
      offsets.length = 0;
      heightsByTurnId.set("turn-1", 560);
      MockResizeObserver.trigger(getRow(0), 560);
      flushSync();
      expect(offsets).toContain(560);
      expect(offsets).not.toContain(420);

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(1))).toBe(560);
      expect(parseTranslateY(getRow(2))).toBe(740);

      // Simulate collapsing X-Ray back down from 560px -> 300px
      heightsByTurnId.set("turn-1", 300);
      MockResizeObserver.trigger(getRow(0), 300);
      flushSync();

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(1))).toBe(300);
      expect(parseTranslateY(getRow(2))).toBe(480);

      // Updating overscan or replacing items array reference must not recreate Virtualizer
      state.overscan = 8;
      state.items = state.items.map((item) => ({ ...item }));
      flushSync();

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(1))).toBe(300);
      expect(parseTranslateY(getRow(2))).toBe(480);

      // Prepending a turn shifts existing keyed row indices; measureRow.update re-measures cleanly
      heightsByTurnId.set("turn-0", 260);
      state.items = [{ id: "turn-0", label: "Prepended turn" }, ...state.items];
      flushSync();

      expect(virtualizerSpy.constructCount).toBe(1);
      expect(parseTranslateY(getRow(0))).toBe(0);
      expect(parseTranslateY(getRow(1))).toBe(260);
      expect(parseTranslateY(getRow(2))).toBe(560);
    } finally {
      unmount(component);
    }
  });

  it("auto-scrolls to bottom when followBottom is pinned and stops forcing scroll after user scrolls up", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 10 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        row: rowSnippet,
      },
    });

    try {
      flushSync();

      const scrollEl = host.querySelector<HTMLElement>(".overflow-y-auto");
      expect(scrollEl).not.toBeNull();
      const el = scrollEl!;

      // Initial render of 10 items (2000px total) should pin to bottom
      expect(el.scrollTop).toBeGreaterThanOrEqual(1000);
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();

      // Appending a turn while pinned advances scrollTop further down
      const prevTop = el.scrollTop;
      heightsByTurnId.set("turn-11", 200);
      state.items = [...state.items, { id: "turn-11", label: "Turn 11" }];
      flushSync();
      expect(el.scrollTop).toBeGreaterThan(prevTop);

      // User scrolls up away from bottom -> unpins and reveals Jump to bottom button
      el.scrollTop = 100;
      el.dispatchEvent(new Event("scroll"));
      flushSync();

      const jumpBtn = host.querySelector<HTMLButtonElement>(
        'button[aria-label="К свежему тексту"]',
      );
      expect(jumpBtn).not.toBeNull();
      expect(jumpBtn!.textContent?.trim()).toBe("");
      expect(jumpBtn!.getAttribute("title")).toBeNull();
      expect(jumpBtn!.className).toContain("rounded-full");
      expect(jumpBtn!.className).toContain("h-9");
      expect(jumpBtn!.className).toContain("w-9");
      expect(jumpBtn!.querySelector('svg[data-icon="arrow-down"]')).not.toBeNull();
      const tipDescId = jumpBtn!.getAttribute("aria-describedby");
      expect(tipDescId).toBeTruthy();
      expect(document.getElementById(tipDescId!)?.textContent).toContain("К свежему тексту");

      // Appending another turn must NOT yank the user back down
      heightsByTurnId.set("turn-12", 200);
      state.items = [...state.items, { id: "turn-12", label: "Turn 12" }];
      flushSync();
      expect(el.scrollTop).toBe(100);

      // Clicking Jump to bottom animates smoothly back down and re-pins
      let rafNow = 0;
      const queuedFrames: FrameRequestCallback[] = [];
      const rafSpy = vi
        .spyOn(window, "requestAnimationFrame")
        .mockImplementation((cb: FrameRequestCallback) => {
          queuedFrames.push(cb);
          return queuedFrames.length;
        });
      const cafSpy = vi
        .spyOn(window, "cancelAnimationFrame")
        .mockImplementation(() => {});
      try {
        jumpBtn!.click();
        flushSync();
        for (let step = 0; step < 10 && queuedFrames.length > 0; step += 1) {
          const cb = queuedFrames.shift()!;
          cb(rafNow);
          rafNow += 120;
        }
        flushSync();
        expect(el.scrollTop).toBeGreaterThanOrEqual(1400);
        expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();
      } finally {
        rafSpy.mockRestore();
        cafSpy.mockRestore();
      }
    } finally {
      unmount(component);
    }
  });

  it.each(["scroll first", "resize first", "resize only"])(
    "preserves reading intent when the composer changes height before the next frame (%s)",
    async (order) => {
      const items = Array.from({ length: 10 }, (_, i) => ({ id: String(i), label: "Turn" }));
      for (const item of items) heightsByTurnId.set(item.id, 200);
      const onUserScroll = vi.fn();
      const component = mount(VirtualList<TestTurn>, {
        target: host,
        props: {
          items,
          estimateSize: () => 200,
          getItemKey: (item) => item.id,
          followBottom: true,
          onUserScroll,
          row: createRawSnippet<[TestTurn, number]>((getItem) => ({
            render: () => `<div data-turn-id="${getItem().id}">Turn</div>`,
          })),
        },
      });
      try {
        flushSync();
        const el = component.getScrollElement()!;
        let height = 1000;
        let top = 1000;
        Object.defineProperties(el, {
          clientHeight: { configurable: true, get: () => height },
          scrollHeight: { configurable: true, get: () => 2000 },
          scrollTop: {
            configurable: true, get: () => top,
            set(value: number) { top = Math.min(value, 2000 - height); },
          },
        });
        component.setProgrammaticScrollTop(1000);
        height = 1023;
        const reading = order !== "resize only";
        el.scrollTop = reading ? 477 : 977;
        if (order !== "resize first") el.dispatchEvent(new Event("scroll"));
        MockResizeObserver.trigger(el, height);
        el.dispatchEvent(new Event("scroll"));
        flushSync();
        expect(el.scrollTop).toBe(reading ? 477 : 977);
        expect(component.isPinnedToBottom()).toBe(!reading);
        expect(onUserScroll).toHaveBeenCalledTimes(reading ? 1 : 0);
      } finally {
        await unmount(component);
      }
    },
  );

  it.each([
    { first: 634, final: 586, content: 3376, clamp: 23, growth: 0 },
    { first: 457, final: 634, content: 4468, clamp: 199, growth: 541 },
    { first: 900, final: 900, content: 2400, clamp: 2, growth: 665 },
  ])("keeps the previous bottom through a transient $clamp px clamp", async ({first, final, content, clamp, growth}) => {
    const items = Array.from({length:10}, (_, i)=>({id:String(i), label:"Turn"}));
    const component = mount(VirtualList<TestTurn>, {
      target: host, props: {
        items, followBottom: true, estimateSize: () => 200,
        getItemKey: (item) => item.id,
        row: createRawSnippet<[TestTurn, number]>((getItem) => ({
          render: () => `<div data-turn-id="${getItem().id}">Turn</div>`,
        })),
      },
    });
    try {
      flushSync();
      const el = component.getScrollElement()!;
      let height = first;
      let size = content;
      let top = size - height;
      Object.defineProperties(el, {
        clientHeight: { configurable:true, get:()=>height },
        scrollHeight: { configurable:true, get:()=>size },
        scrollTop: { configurable:true, get:()=>top, set(value:number){top=Math.min(value,size-height);} },
      });
      component.setProgrammaticScrollTop(top);
      // The browser reports the intermediate clamp only after the final layout.
      top -= clamp;
      height = final;
      size += growth;
      el.dispatchEvent(new Event("scroll"));
      expect(component.isPinnedToBottom()).toBe(true);
      MockResizeObserver.trigger(el, height);
      component.setProgrammaticScrollTop(size-height);
      for(let i=0;i<9;i++){
        top -= 8;
        el.dispatchEvent(new Event("scroll"));
      }
      expect(component.isPinnedToBottom()).toBe(false);
      // Shrinking the draft reveals the end without a user scroll.
      height += 120;
      top = size-height;
      el.dispatchEvent(new Event("scroll"));
      MockResizeObserver.trigger(el, height);
      expect(component.isPinnedToBottom()).toBe(true);
      // The next upward gesture must still take precedence over a resize.
      height -= 48;
      const requested = top - 85;
      top = requested;
      MockResizeObserver.trigger(el, height);
      expect(top).toBe(requested);
      expect(component.isPinnedToBottom()).toBe(false);
    } finally { await unmount(component); }
  });

  it("stays pinned when an async scroll event fires after scrollHeight grows > 64px with unchanged scrollTop", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 10 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        row: rowSnippet,
      },
    });

    try {
      flushSync();

      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      // Simulate real-browser clamping of scrollTop to [0, scrollHeight - clientHeight]
      let simulatedScrollHeight = 2000;
      let simulatedScrollTop = 1000;
      Object.defineProperty(el, "scrollHeight", {
        configurable: true,
        get: () => simulatedScrollHeight,
      });
      Object.defineProperty(el, "scrollTop", {
        configurable: true,
        get: () => simulatedScrollTop,
        set: (value: number) => {
          const maxTop = Math.max(0, simulatedScrollHeight - el.clientHeight);
          simulatedScrollTop = Math.max(0, Math.min(value, maxTop));
        },
      });

      // Append turn-11 (scrollHeight becomes 2200, scrollToBottom clamps scrollTop to 1200)
      simulatedScrollHeight = 2200;
      heightsByTurnId.set("turn-11", 200);
      state.items = [...state.items, { id: "turn-11", label: "Turn 11" }];
      flushSync();
      expect(el.scrollTop).toBe(1200);

      // Streaming grows scrollHeight by 240px (> 64px) before the async scroll event fires,
      // while scrollTop remains unchanged at 1200 (distanceFromBottom = 2440 - 1200 - 1000 = 240 > 64)
      simulatedScrollHeight = 2440;
      el.dispatchEvent(new Event("scroll"));
      flushSync();

      // Must NOT unpin or show "Jump to bottom"
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();

      // Subsequent growth continues following to the bottom
      simulatedScrollHeight = 2640;
      heightsByTurnId.set("turn-12", 200);
      state.items = [...state.items, { id: "turn-12", label: "Turn 12" }];
      flushSync();
      expect(el.scrollTop).toBe(1640);
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();

      // Actual upward user scroll (scrollTop decreases with distanceFromBottom > 64) MUST unpin
      el.scrollTop = 1100;
      el.dispatchEvent(new Event("scroll"));
      flushSync();
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("clears Jump to bottom and re-pins when content shrinks to fit the viewport", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 10 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;

      // User scrolls up to unpin
      el.scrollTop = 100;
      el.dispatchEvent(new Event("scroll"));
      flushSync();
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).not.toBeNull();

      // Shrink list to 2 items (400px <= 1000px viewport) -> Jump to bottom must disappear
      state.items = initialItems.slice(0, 2);
      flushSync();
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();

      // Growing back beyond the viewport should follow bottom again since it re-pinned
      state.items = initialItems;
      flushSync();
      expect(el.scrollTop).toBeGreaterThanOrEqual(1000);
      expect(host.querySelector('button[aria-label="К свежему тексту"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("keeps the scroll container in sequential keyboard tab order when non-empty and omits tabindex when empty", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const state = createVirtualListTestState([
      { id: "turn-1", label: "First turn" },
    ]);
    heightsByTurnId.set("turn-1", 200);

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      expect(el.tabIndex).toBe(0);
      expect(el.getAttribute("tabindex")).toBe("0");
      expect(el.classList.contains("focus:outline-none")).toBe(false);

      el.focus();
      expect(document.activeElement).toBe(el);

      state.items = [];
      flushSync();
      expect(el.hasAttribute("tabindex")).toBe(false);
    } finally {
      unmount(component);
    }
  });

  it("eases smoothScrollToIndex within 520ms, unpins upward jumps, clamps destination, and cancels on user input or unmount", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 12 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);
    const onUserScroll = vi.fn();

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const frames = new Map<number, FrameRequestCallback>();
    let nextRafId = 1;
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        const id = nextRafId++;
        frames.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id: number) => {
        frames.delete(id);
      });

    const flushFrame = (ts: number): void => {
      const next = frames.entries().next();
      if (next.done) return;
      const [id, cb] = next.value;
      frames.delete(id);
      cb(ts);
    };

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        onUserScroll,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      expect(component.isPinnedToBottom()).toBe(true);
      const startTop = el.scrollTop;
      expect(startTop).toBeGreaterThanOrEqual(1400);
      // Clear any mount-time follow rAF so we track only the smooth-scroll animation frames.
      frames.clear();

      // Jump upward to index 1 -> unpins immediately so growth doesn't yank back to bottom.
      const onDone = vi.fn();
      component.smoothScrollToIndex(1, { align: "start", onDone });
      expect(component.isPinnedToBottom()).toBe(false);
      expect(frames.size).toBe(1);

      // Simulate new item arriving mid-animation (must NOT abort upward jump back to bottom).
      heightsByTurnId.set("turn-13", 200);
      state.items = [...state.items, { id: "turn-13", label: "Turn 13" }];
      flushSync();
      expect(component.isPinnedToBottom()).toBe(false);

      // First frame anchors t=0, midpoint moves smoothly, final frame at +520ms finishes.
      flushFrame(1000);
      expect(el.scrollTop).toBe(startTop);
      flushFrame(1220);
      expect(el.scrollTop).toBeLessThan(startTop);
      expect(el.scrollTop).toBeGreaterThan(200);
      flushFrame(1520);
      expect(el.scrollTop).toBe(200);
      expect(onDone).toHaveBeenCalledTimes(1);
      expect(frames.size).toBe(0);

      // Clicking a mark near the bottom clamps destination to maxScroll.
      component.smoothScrollToIndex(12, { align: "start" });
      flushFrame(2000);
      flushFrame(2600);
      const maxScroll = Math.max(0, Math.max(el.scrollHeight, state.items.length * 200) - el.clientHeight);
      expect(el.scrollTop).toBe(maxScroll);
      expect(component.isPinnedToBottom()).toBe(true);

      // Wheel input cancels an active smooth scroll immediately.
      component.smoothScrollToIndex(0, { align: "start" });
      flushFrame(3000);
      flushFrame(3150);
      const midTop = el.scrollTop;
      expect(frames.size).toBe(1);
      document.dispatchEvent(new WheelEvent("wheel", { deltaY: 10 }));
      expect(frames.size).toBe(0);
      expect(onUserScroll).toHaveBeenCalled();
      expect(el.scrollTop).toBe(midTop);

      // Start another animation to a distant turn and verify unmount cancels pending rAF cleanly.
      component.smoothScrollToIndex(0, { align: "start" });
      expect(frames.size).toBe(1);
    } finally {
      unmount(component);
      expect(frames.size).toBe(0);
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  it("jumps instantaneously under prefers-reduced-motion: reduce without scheduling rAF", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 10 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);
    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const originalMatchMedia = window.matchMedia;
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(prefers-reduced-motion: reduce)",
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }));
    const rafSpy = vi.spyOn(window, "requestAnimationFrame");

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      rafSpy.mockClear();
      const onDone = vi.fn();
      component.smoothScrollToIndex(1, { align: "start", onDone });
      expect(el.scrollTop).toBe(200);
      expect(onDone).toHaveBeenCalledTimes(1);
      expect(rafSpy).not.toHaveBeenCalled();

      // A target inside a row may need space for sticky controls above it.
      const target = host.querySelector<HTMLElement>('[data-turn-id="turn-2"]')!;
      target.style.scrollMarginTop = "64px";
      vi.spyOn(target, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 160, 800, 36));
      component.smoothScrollToIndex(1, { targetSelector: '[data-turn-id="turn-2"]' });
      expect(el.scrollTop).toBe(200 + 160 - 64 - 12);
    } finally {
      unmount(component);
      rafSpy.mockRestore();
      window.matchMedia = originalMatchMedia;
    }
  });

  it("eases smoothScrollToTop, eagerly unpins distant targets, clamps bounds, and syncs pinned state in onDone", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 12 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 200);
    }
    const state = createVirtualListTestState(initialItems);
    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const frames = new Map<number, FrameRequestCallback>();
    let nextRafId = 1;
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        const id = nextRafId++;
        frames.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id: number) => {
        frames.delete(id);
      });
    const flushFrame = (ts: number): void => {
      const next = frames.entries().next();
      if (next.done) return;
      const [id, cb] = next.value;
      frames.delete(id);
      cb(ts);
    };

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      expect(component.isPinnedToBottom()).toBe(true);
      frames.clear();

      // Scroll smoothly up to top=320: eagerly unpins and fires onDone only after finishing.
      const onDoneUp = vi.fn();
      component.smoothScrollToTop(320, { onDone: onDoneUp });
      expect(component.isPinnedToBottom()).toBe(false);
      expect(onDoneUp).not.toHaveBeenCalled();

      flushFrame(1000);
      flushFrame(1200);
      expect(el.scrollTop).toBeGreaterThan(320);
      expect(onDoneUp).not.toHaveBeenCalled();

      flushFrame(1600);
      expect(el.scrollTop).toBe(320);
      expect(component.isPinnedToBottom()).toBe(false);
      expect(onDoneUp).toHaveBeenCalledTimes(1);

      // Scroll smoothly down past maxScroll: clamps to maxScroll and re-pins in onDone.
      const onDoneDown = vi.fn();
      component.smoothScrollToTop(99999, { onDone: onDoneDown });
      flushFrame(2000);
      flushFrame(2600);
      const maxScroll = Math.max(
        0,
        Math.max(el.scrollHeight, state.items.length * 200) - el.clientHeight,
      );
      expect(el.scrollTop).toBe(maxScroll);
      expect(component.isPinnedToBottom()).toBe(true);
      expect(onDoneDown).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  it("mounts pinned-to-bottom lists at the bottom without mounting index 0 first", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 40 }, (_, idx) => ({
      id: `turn-${idx}`,
      label: `Turn ${idx}`,
    }));
    const state = createVirtualListTestState(initialItems);
    const renderedIds = new Set<string>();

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => {
        const item = getItem();
        renderedIds.add(item.id);
        return `<div data-turn-id="${item.id}">${item.label}</div>`;
      },
    }));

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 200,
        getItemKey: (item) => item.id,
        followBottom: true,
        initialPinnedToBottom: true,
        overscan: 3,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      expect(renderedIds.has("turn-39")).toBe(true);
      expect(renderedIds.has("turn-0")).toBe(false);
    } finally {
      unmount(component);
    }
  });

  it("lands on distant unmeasured tall rows in both directions without firing false user-scroll events", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 50 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (let idx = 0; idx < initialItems.length; idx += 1) {
      heightsByTurnId.set(initialItems[idx]!.id, 1100 + (idx % 4) * 350);
    }
    const state = createVirtualListTestState(initialItems);
    const onUserScroll = vi.fn();

    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const frames = new Map<number, FrameRequestCallback>();
    let nextRafId = 1;
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        const id = nextRafId++;
        frames.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id: number) => {
        frames.delete(id);
      });

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 140,
        getItemKey: (item) => item.id,
        followBottom: true,
        overscan: 4,
        onUserScroll,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      const inner = el.firstElementChild as HTMLElement;
      let simulatedTop = el.scrollTop;
      const pendingNativeScrolls: Array<() => void> = [];

      Object.defineProperty(el, "scrollHeight", {
        configurable: true,
        get: () => Number.parseFloat(inner.style.height) || 0,
      });
      Object.defineProperty(el, "scrollTop", {
        configurable: true,
        get: () => simulatedTop,
        set: (value: number) => {
          const maxTop = Math.max(0, el.scrollHeight - el.clientHeight);
          const next = Math.max(0, Math.min(value, maxTop));
          if (next !== simulatedTop) {
            simulatedTop = next;
            pendingNativeScrolls.push(() => el.dispatchEvent(new Event("scroll")));
          }
        },
      });
      el.scrollTo = ((arg: ScrollToOptions | number, y?: number) => {
        const top = typeof arg === "number" ? (y ?? 0) : (arg.top ?? 0);
        el.scrollTop = top;
      }) as typeof el.scrollTo;

      const origRect = HTMLElement.prototype.getBoundingClientRect;
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
        if (this === el) {
          return new DOMRect(0, 0, 800, 1000);
        }
        const rowWrapper = this.closest<HTMLElement>("[data-index]");
        const turnEl = this.hasAttribute("data-turn-id")
          ? this
          : this.querySelector<HTMLElement>("[data-turn-id]");
        const turnId = turnEl?.dataset.turnId;
        const height = turnId ? (heightsByTurnId.get(turnId) ?? 140) : 0;
        const rowTop = rowWrapper ? Number.parseFloat(rowWrapper.style.top) || 0 : 0;
        return new DOMRect(0, rowTop - el.scrollTop, 800, height);
      };

      const flushRowObservations = (): void => {
        MockResizeObserver.flushInitial((target) => {
          if (!(target instanceof HTMLElement) || target.dataset.index === undefined) {
            return null;
          }
          const turnId = target.querySelector<HTMLElement>("[data-turn-id]")?.dataset.turnId;
          return turnId ? (heightsByTurnId.get(turnId) ?? 140) : null;
        });
      };

      const driveFrames = (startTs: number, maxSteps = 80): number => {
        let ts = startTs;
        for (let step = 0; step < maxSteps && frames.size > 0; step += 1) {
          // Match browser timing: newly observed rows report their measured
          // size via ResizeObserver and pending async scroll events fire
          // before the next animation frame.
          flushRowObservations();
          flushSync();
          while (pendingNativeScrolls.length > 0) {
            pendingNativeScrolls.shift()!();
          }
          const next = frames.entries().next();
          if (next.done) break;
          const [id, cb] = next.value;
          frames.delete(id);
          cb(ts);
          flushSync();
          ts += 24;
        }
        flushRowObservations();
        flushSync();
        while (pendingNativeScrolls.length > 0) {
          pendingNativeScrolls.shift()!();
        }
        flushSync();
        return ts;
      };

      try {
        flushRowObservations();
        flushSync();
        frames.clear();
        onUserScroll.mockClear();
        const scrollToSpy = vi.spyOn(el, "scrollTo");
        const initialHeight = el.scrollHeight;

        // Upward jump from bottom (turn-50) to distant unmeasured turn-11 (index 10).
        let scrollToCallsAtDoneUp = -1;
        const onDoneUp = vi.fn(() => {
          scrollToCallsAtDoneUp = scrollToSpy.mock.calls.length;
        });
        component.smoothScrollToIndex(10, {
          align: "start",
          targetSelector: '[data-turn-id="turn-11"]',
          onDone: onDoneUp,
        });
        const afterUpTs = driveFrames(1000);

        // Unmeasured intermediate and target rows must have actually measured
        // and grown total height well beyond initial 140px estimates, without
        // TanStack Virtual's scroll adjustment fighting during the jump or
        // firing false onUserScroll events (even on post-jump adjustments).
        expect(el.scrollHeight).toBeGreaterThan(initialHeight + 10_000);
        expect(scrollToCallsAtDoneUp).toBe(0);
        expect(onDoneUp).toHaveBeenCalledTimes(1);
        expect(onUserScroll).not.toHaveBeenCalled();
        const turn11 = el.querySelector<HTMLElement>('[data-turn-id="turn-11"]');
        expect(turn11).not.toBeNull();
        expect(Math.abs(turn11!.getBoundingClientRect().top - 12)).toBeLessThanOrEqual(2);

        // Downward jump back to turn-41 (index 40) also aligns accurately without
        // triggering virtualizer scrollTo or false user-scroll events.
        scrollToSpy.mockClear();
        let scrollToCallsAtDoneDown = -1;
        const onDoneDown = vi.fn(() => {
          scrollToCallsAtDoneDown = scrollToSpy.mock.calls.length;
        });
        component.smoothScrollToIndex(40, {
          align: "start",
          targetSelector: '[data-turn-id="turn-41"]',
          onDone: onDoneDown,
        });
        driveFrames(afterUpTs + 100);

        expect(scrollToCallsAtDoneDown).toBe(0);
        expect(onDoneDown).toHaveBeenCalledTimes(1);
        expect(onUserScroll).not.toHaveBeenCalled();
        const turn41 = el.querySelector<HTMLElement>('[data-turn-id="turn-41"]');
        expect(turn41).not.toBeNull();
        expect(Math.abs(turn41!.getBoundingClientRect().top - 12)).toBeLessThanOrEqual(2);
      } finally {
        HTMLElement.prototype.getBoundingClientRect = origRect;
      }
    } finally {
      unmount(component);
      rafSpy.mockRestore();
      cafSpy.mockRestore();
    }
  });

  it("settles distant unmounted targets under prefers-reduced-motion and cancels settle on user input", async () => {
    const { createVirtualListTestState } = await import("./virtualListState.svelte.js");
    const initialItems = Array.from({ length: 40 }, (_, idx) => ({
      id: `turn-${idx + 1}`,
      label: `Turn ${idx + 1}`,
    }));
    for (const item of initialItems) {
      heightsByTurnId.set(item.id, 900);
    }
    const state = createVirtualListTestState(initialItems);
    const rowSnippet = createRawSnippet<[TestTurn, number]>((getItem) => ({
      render: () => `<div data-turn-id="${getItem().id}">${getItem().label}</div>`,
    }));

    const originalMatchMedia = window.matchMedia;
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(prefers-reduced-motion: reduce)",
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false,
    }));

    const frames = new Map<number, FrameRequestCallback>();
    let nextRafId = 1;
    const rafSpy = vi
      .spyOn(window, "requestAnimationFrame")
      .mockImplementation((cb: FrameRequestCallback) => {
        const id = nextRafId++;
        frames.set(id, cb);
        return id;
      });
    const cafSpy = vi
      .spyOn(window, "cancelAnimationFrame")
      .mockImplementation((id: number) => {
        frames.delete(id);
      });

    const component = mount(VirtualList<TestTurn>, {
      target: host,
      props: {
        get items() {
          return state.items;
        },
        estimateSize: () => 140,
        getItemKey: (item) => item.id,
        followBottom: true,
        overscan: 3,
        row: rowSnippet,
      },
    });

    try {
      flushSync();
      const el = host.querySelector<HTMLElement>(".overflow-y-auto")!;
      const inner = el.firstElementChild as HTMLElement;
      Object.defineProperty(el, "scrollHeight", {
        configurable: true,
        get: () => Number.parseFloat(inner.style.height) || 0,
      });
      const origRect = HTMLElement.prototype.getBoundingClientRect;
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
        if (this === el) return new DOMRect(0, 0, 800, 1000);
        const rowWrapper = this.closest<HTMLElement>("[data-index]");
        const turnEl = this.hasAttribute("data-turn-id")
          ? this
          : this.querySelector<HTMLElement>("[data-turn-id]");
        const turnId = turnEl?.dataset.turnId;
        const height = turnId ? (heightsByTurnId.get(turnId) ?? 140) : 0;
        const rowTop = rowWrapper ? Number.parseFloat(rowWrapper.style.top) || 0 : 0;
        return new DOMRect(0, rowTop - el.scrollTop, 800, height);
      };

      const flushRowObservations = (): void => {
        MockResizeObserver.flushInitial((target) => {
          if (!(target instanceof HTMLElement) || target.dataset.index === undefined) {
            return null;
          }
          const turnId = target.querySelector<HTMLElement>("[data-turn-id]")?.dataset.turnId;
          return turnId ? (heightsByTurnId.get(turnId) ?? 140) : null;
        });
      };

      try {
        flushRowObservations();
        flushSync();
        frames.clear();
        const initialHeight = el.scrollHeight;
        const onDone = vi.fn();
        component.smoothScrollToIndex(5, {
          align: "start",
          targetSelector: '[data-turn-id="turn-6"]',
          onDone,
        });
        // Target turn-6 was not mounted yet -> enters bounded settle loop.
        expect(onDone).not.toHaveBeenCalled();
        expect(frames.size).toBe(1);

        let ts = 100;
        for (let step = 0; step < 20 && frames.size > 0; step += 1) {
          flushSync();
          flushRowObservations();
          flushSync();
          const next = frames.entries().next();
          if (next.done) break;
          const [id, cb] = next.value;
          frames.delete(id);
          cb(ts);
          ts += 16;
        }
        flushRowObservations();
        flushSync();
        expect(el.scrollHeight).toBeGreaterThan(initialHeight + 4_000);
        expect(onDone).toHaveBeenCalledTimes(1);
        const turn6 = el.querySelector<HTMLElement>('[data-turn-id="turn-6"]');
        expect(turn6).not.toBeNull();
        expect(Math.abs(turn6!.getBoundingClientRect().top - 12)).toBeLessThanOrEqual(2);

        // User wheel input during settle cancels immediately without firing onDone.
        const onCancelledDone = vi.fn();
        component.smoothScrollToIndex(32, {
          align: "start",
          targetSelector: '[data-turn-id="turn-33"]',
          onDone: onCancelledDone,
        });
        expect(frames.size).toBe(1);
        document.dispatchEvent(new WheelEvent("wheel", { deltaY: -20 }));
        expect(frames.size).toBe(0);
        expect(onCancelledDone).not.toHaveBeenCalled();
      } finally {
        HTMLElement.prototype.getBoundingClientRect = origRect;
      }
    } finally {
      unmount(component);
      rafSpy.mockRestore();
      cafSpy.mockRestore();
      window.matchMedia = originalMatchMedia;
    }
  });
});
