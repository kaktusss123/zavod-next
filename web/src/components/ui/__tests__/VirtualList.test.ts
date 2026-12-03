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

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    MockResizeObserver.instances.push(this);
  }

  observe(target: Element): void {
    this.observed.add(target);
  }

  unobserve(target: Element): void {
    this.observed.delete(target);
  }

  disconnect(): void {
    this.observed.clear();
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
  const match = /translateY\((-?\d+(?:\.\d+)?)px\)/.exec(element.style.transform);
  if (!match) {
    throw new Error(`Expected translateY in transform, got: "${element.style.transform}"`);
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
      heightsByTurnId.set("turn-1", 560);
      MockResizeObserver.trigger(getRow(0), 560);
      flushSync();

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
});
