// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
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
    const cache = new Map<string, ToolCallDetails>();
    let resolveFetch: ((value: ToolCallDetails | null) => void) | null = null;
    const loadSpy = vi.fn((req: ToolDetailsRequest) => {
      const key = `${req.streamId}:${req.turnId}:${req.toolCallId}`;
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
      getCached: (req) => cache.get(`${req.streamId}:${req.turnId}:${req.toolCallId}`),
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

  it("shows error with retry button on failed hydration and recovers on retry", async () => {
    let attempt = 0;
    const loader: ToolDetailsLoader = {
      getCached: () => undefined,
      load: vi.fn(async () => {
        attempt += 1;
        if (attempt === 1) {
          throw new Error("temporary failure");
        }
        return {
          toolCallId: "tc-deferred-1",
          output: "recovered output",
        };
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

  it("shows offline notice without calling loader when offline", async () => {
    const loadSpy = vi.fn(async () => null);
    const loader: ToolDetailsLoader = {
      getCached: () => undefined,
      load: loadSpy,
    };

    const target = document.createElement("div");
    document.body.appendChild(target);
    mounted.push(
      mount(ToolCallRow, {
        target,
        props: {
          tool: makeDeferredTool(),
          isOffline: true,
          toolDetailsLoader: loader,
        },
      }),
    );
    flushSync();

    target.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-deferred-1"]')!.click();
    flushSync();
    await tick();

    expect(loadSpy).not.toHaveBeenCalled();
    expect(target.querySelector('[data-testid="tool-details-error"]')?.textContent).toContain("офлайн");
  });
});
