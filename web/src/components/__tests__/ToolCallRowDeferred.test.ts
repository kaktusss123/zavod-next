// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ToolCallDetails } from "../../gen/client.js";
import type { ToolDetailsLoader, ToolDetailsRequest } from "../../lib/toolDetailsContext.js";
import type { XRayToolCall } from "../../lib/xray.js";
import ToolCallRow from "../feed/ToolCallRow.svelte";

function makeDeferredTool(overrides: Partial<XRayToolCall> = {}): XRayToolCall {
  return {
    kind: "tool_call",
    id: "tc-deferred-1",
    seq: 42,
    streamId: "sess-1:root",
    turnId: "turn-1",
    name: "bash",
    category: "bash",
    status: "completed",
    summary: "echo hello",
    outputTruncated: false,
    detailsDeferred: true,
    createdAt: "2026-12-20T10:00:00Z",
    canonical: {
      kind: "tool_call",
      toolCallId: "tc-deferred-1",
      name: "bash",
      category: "bash",
      status: "completed",
      summary: "echo hello",
      detailsDeferred: true,
    },
    ...overrides,
  };
}

function makeCacheKey(req: ToolDetailsRequest): string {
  return `${req.streamId}:${req.turnId}:${req.toolCallId}`;
}

describe("ToolCallRow deferred details hydration", () => {
  const mounted: Array<ReturnType<typeof mount>> = [];

  afterEach(() => {
    while (mounted.length > 0) {
      const comp = mounted.pop();
      if (comp) void unmount(comp);
    }
    document.body.innerHTML = "";
  });

  it("shows more button, lazily fetches once on expand, renders output and rawArguments, and reuses cache", async () => {
    const cache = new SvelteMap<string, ToolCallDetails>();
    let resolveFetch: ((value: ToolCallDetails | null) => void) | null = null;
    const loadSpy = vi.fn((req: ToolDetailsRequest) => {
      const key = makeCacheKey(req);
      const hit = cache.get(key);
      if (hit) return Promise.resolve(hit);
      return new Promise<ToolCallDetails | null>((resolve) => {
        resolveFetch = (val) => {
          if (val) cache.set(key, val);
          resolve(val);
        };
      });
    });
    const loader: ToolDetailsLoader = {
      getCached: (req) => cache.get(makeCacheKey(req)),
      load: loadSpy,
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted.push(
      mount(ToolCallRow, {
        target,
        props: {
          tool: makeDeferredTool(),
          toolDetailsLoader: loader,
        },
      }),
    );
    flushSync();

    // Collapsed deferred row does not fetch until expanded, but shows the `more` button.
    expect(loadSpy).not.toHaveBeenCalled();
    const moreBtn = target.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]');
    expect(moreBtn).not.toBeNull();

    // Expand -> triggers fetch and displays loading indicator.
    moreBtn!.click();
    flushSync();
    await tick();
    expect(loadSpy).toHaveBeenCalledTimes(1);
    expect(loadSpy).toHaveBeenCalledWith({
      streamId: "sess-1:root",
      turnId: "turn-1",
      toolCallId: "tc-deferred-1",
    });
    expect(target.querySelector('[data-testid="tool-details-loading"]')).not.toBeNull();

    // Resolve fetch -> renders full output and technical rawArguments.
    resolveFetch!({
      toolCallId: "tc-deferred-1",
      summary: "echo hello && echo world",
      rawArguments: '{"command":"echo hello && echo world","cwd":"/repo"}',
      output: "hello\nworld\n",
      outputTruncated: true,
    });
    await Promise.resolve();
    await tick();
    flushSync();

    expect(target.querySelector('[data-testid="tool-details-loading"]')).toBeNull();
    expect(target.textContent).toContain("hello\nworld");
    expect(target.textContent).toContain("truncated");

    const techBtn = target.querySelector<HTMLButtonElement>('[data-focus-id="tool-tech:tc-deferred-1"]');
    techBtn!.click();
    flushSync();
    expect(target.textContent).toContain('"command": "echo hello && echo world"');

    // Collapse and re-expand -> uses hydrated details without fetching again.
    moreBtn!.click();
    flushSync();
    moreBtn!.click();
    flushSync();
    await tick();
    expect(loadSpy).toHaveBeenCalledTimes(1);
  });

  it("drops rendered details immediately on mounted row when reactive cache is cleared", async () => {
    const cache = new SvelteMap<string, ToolCallDetails>();
    const reqKey = makeCacheKey({ streamId: "sess-1:root", turnId: "turn-1", toolCallId: "tc-deferred-1" });
    cache.set(reqKey, {
      toolCallId: "tc-deferred-1",
      output: "sensitive cached output",
    });
    const loader: ToolDetailsLoader = {
      getCached: (req) => cache.get(makeCacheKey(req)),
      load: vi.fn(async () => null),
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted.push(
      mount(ToolCallRow, {
        target,
        props: {
          tool: makeDeferredTool({ detailsDeferred: false }),
          toolDetailsLoader: loader,
        },
      }),
    );
    flushSync();

    target.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    expect(target.textContent).toContain("sensitive cached output");

    // Clearing the reactive cache (e.g., on resync or secret redaction) immediately clears mounted UI.
    cache.clear();
    flushSync();
    expect(target.textContent).not.toContain("sensitive cached output");
  });

  it("shows error with retry button on failed hydration and recovers on retry", async () => {
    const cache = new SvelteMap<string, ToolCallDetails>();
    let attempt = 0;
    const loader: ToolDetailsLoader = {
      getCached: (req) => cache.get(makeCacheKey(req)),
      load: vi.fn(async (req) => {
        attempt += 1;
        if (attempt === 1) {
          throw new Error("temporary failure");
        }
        const details: ToolCallDetails = {
          toolCallId: "tc-deferred-1",
          output: "recovered output",
        };
        cache.set(makeCacheKey(req), details);
        return details;
      }),
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted.push(
      mount(ToolCallRow, {
        target,
        props: {
          tool: makeDeferredTool(),
          toolDetailsLoader: loader,
        },
      }),
    );
    flushSync();

    target.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    await tick();
    await Promise.resolve();
    await tick();
    flushSync();

    const errEl = target.querySelector('[data-testid="tool-details-error"]');
    expect(errEl?.textContent).toContain("temporary failure");

    target.querySelector<HTMLButtonElement>('[data-testid="tool-details-retry"]')!.click();
    flushSync();
    await tick();
    await Promise.resolve();
    await tick();
    flushSync();

    expect(target.querySelector('[data-testid="tool-details-error"]')).toBeNull();
    expect(target.textContent).toContain("recovered output");
  });

  it("shows offline notice without loader and renders already-cached details when offline", async () => {
    // 1. Offline without loader still shows explicit offline notice.
    const targetNoLoader = document.createElement("div");
    document.body.appendChild(targetNoLoader);
    mounted.push(
      mount(ToolCallRow, {
        target: targetNoLoader,
        props: {
          tool: makeDeferredTool(),
          isOffline: true,
        },
      }),
    );
    flushSync();

    targetNoLoader.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    await tick();
    expect(targetNoLoader.querySelector('[data-testid="tool-details-error"]')?.textContent).toContain("офлайн");

    // 2. Offline with cached details renders cached output without calling load().
    const cache = new SvelteMap<string, ToolCallDetails>();
    cache.set(
      makeCacheKey({ streamId: "sess-1:root", turnId: "turn-1", toolCallId: "tc-deferred-1" }),
      { toolCallId: "tc-deferred-1", output: "cached offline output" },
    );
    const loadSpy = vi.fn(async () => null);
    const targetCached = document.createElement("div");
    document.body.appendChild(targetCached);
    mounted.push(
      mount(ToolCallRow, {
        target: targetCached,
        props: {
          tool: makeDeferredTool(),
          isOffline: true,
          toolDetailsLoader: {
            getCached: (req) => cache.get(makeCacheKey(req)),
            load: loadSpy,
          },
        },
      }),
    );
    flushSync();

    targetCached.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    await tick();
    expect(loadSpy).not.toHaveBeenCalled();
    expect(targetCached.querySelector('[data-testid="tool-details-error"]')).toBeNull();
    expect(targetCached.textContent).toContain("cached offline output");
  });

  it("does not display a false error when an in-flight load is fenced/superseded and resolves null", async () => {
    const cache = new SvelteMap<string, ToolCallDetails>();
    let resolveLoad: ((val: ToolCallDetails | null) => void) | null = null;
    const loadSpy = vi.fn(
      () =>
        new Promise<ToolCallDetails | null>((resolve) => {
          resolveLoad = resolve;
        }),
    );
    const loader: ToolDetailsLoader = {
      getCached: (req) => cache.get(makeCacheKey(req)),
      load: loadSpy,
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted.push(
      mount(ToolCallRow, {
        target,
        props: {
          tool: makeDeferredTool({ status: "running", detailsDeferred: true }),
          toolDetailsLoader: loader,
        },
      }),
    );
    flushSync();

    target.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    await tick();
    expect(loadSpy).toHaveBeenCalledTimes(1);

    // Simulates live tool_call / resync fencing the stale in-flight request to resolve null.
    resolveLoad!(null);
    await Promise.resolve();
    await tick();
    flushSync();

    expect(target.querySelector('[data-testid="tool-details-error"]')).toBeNull();
  });
});
