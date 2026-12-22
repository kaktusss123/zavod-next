import { mount, unmount } from "svelte";
import { SvelteMap } from "svelte/reactivity";
import { afterEach, describe, expect, it, vi } from "vitest";
import StreamFeed from "../feed/StreamFeed.svelte";
import type { FileContent, StreamEvent } from "../../gen/client.js";
import {
  visualizationDocument,
  visualizationReader,
  visualizationThemeVars,
  visualizationToggle,
  type VisualizationReader,
} from "../../lib/visualization.js";
import { buildSixtyParagraphEvents, settleFrames } from "./readingFixtures.js";
import { makeRootStream } from "./shellFixtures.js";

const path = "zavod-viz:" + "a".repeat(64);
const marker = `![Preview](${path}?wide)`;
const native = '\ue200visualize\ue202{"path":"/home/example/.codex/visualizations/thread-1/demo.html"}\ue201';
const page = (path: string): FileContent => ({
  path,
  content: "<input><script>window.ready = true</script>",
  binary: false,
  truncated: false,
  sizeBytes: 43,
});

describe("visual replies", () => {
  const host = document.createElement("div");
  const read = vi.fn<VisualizationReader>(async (_, _s, path) => page(path));
  const onToggle = vi.fn();
  let cleanup: (() => void) | undefined;

  async function open(text: string, streaming = false, end?: "failed" | "interrupted" | "uncertain" | "completed") {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: marker };
    events[1].payload = { kind: "message", role: "assistant", text, delta: streaming, messageId: "reply" };
    if (end) events[2].payload = { kind: "turn", status: end };
    else if (streaming) events.pop();
    return mountFeed(events);
  }

  async function mountFeed(initial: StreamEvent[]) {
    document.body.appendChild(host);
    const address = new SvelteMap([["node", "node-local"]]);
    const feed = new SvelteMap([["events", initial]]);
    const component = mount(StreamFeed, {
      target: host,
      context: new Map<symbol, unknown>([[visualizationReader, read], [visualizationToggle, onToggle]]),
      props: {
        get nodeId() { return address.get("node"); },
        sessionId: "sess-1",
        streamId: "stream-root",
        get events() { return feed.get("events")!; },
        streams: [makeRootStream()],
        nested: true,
      },
    });
    cleanup = () => {
      unmount(component);
      host.remove();
    };
    await settleFrames();
    return { address, feed };
  }

  afterEach(() => {
    cleanup?.();
    cleanup = undefined;
    read.mockReset();
    onToggle.mockReset();
    document.documentElement.style.removeProperty("--zavod-reading-font-size");
    document.documentElement.style.removeProperty("--zavod-reading-font");
    document.documentElement.style.removeProperty("--zavod-focus-ring");
    document.documentElement.style.removeProperty("font-size");
  });

  it("keeps two isolated frames in the requested order within assistant Markdown", async () => {
    await open([
      "[Before][ref]", marker, "**Between**", native, "After", "[ref]: https://example.org",
      "```md\n" + marker + "\n```",
    ].join("\n\n"));
    expect(read.mock.calls).toEqual([
      ["node-local", "sess-1", path],
      ["node-local", "sess-1", "zavod-viz:codex/thread-1/demo.html"],
    ]);
    const reply = host.querySelector(".zavod-assistant-msg")!;
    expect(reply.querySelector("a")?.textContent).toBe("Before");
    expect(reply.querySelector("code")?.textContent).toBe(marker);
    expect(Array.from(reply.querySelectorAll("p, iframe")).map((el) => el.textContent || el.tagName))
      .toEqual(["Before", "IFRAME", "Between", "IFRAME", "After"]);
    expect(reply.querySelector("script")).toBeNull();
    const frame = reply.querySelector("iframe")!;
    expect(frame.title).toBe("Preview");
    expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
    expect(frame.getAttribute("referrerpolicy")).toBe("no-referrer");
    expect(frame.srcdoc).toContain("default-src 'none'");
    expect(frame.srcdoc).toContain("form-action 'none'");
    expect(frame.srcdoc).toContain(page(path).content);
  });

  it("waits only until a streamed marker paragraph closes, then renders live without reloading", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: marker };
    events[1].payload = { kind: "message", role: "assistant", text: "Intro\n\n" + marker, delta: true, messageId: "reply" };
    events.pop();
    const { feed } = await mountFeed(events);

    expect(host.textContent).toContain("Подготовка визуализации");
    expect(host.querySelector("iframe")).toBeNull();
    expect(read).not.toHaveBeenCalled();

    const closedEvents: StreamEvent[] = [
      ...events,
      { ...events[1], seq: events[1].seq + 1, payload: { kind: "message", role: "assistant", text: "\n\nAfter", delta: true, messageId: "reply" } },
    ];
    feed.set("events", closedEvents);
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(1);
    const frame = host.querySelector("iframe")!;
    expect(frame).not.toBeNull();
    const contentWindow = frame.contentWindow;

    feed.set("events", [
      ...closedEvents,
      { ...events[1], seq: events[1].seq + 2, payload: { kind: "message", role: "assistant", text: " more text", delta: true, messageId: "reply" } },
    ]);
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")?.contentWindow).toBe(contentWindow);

    feed.set("events", [
      ...closedEvents,
      { ...events[1], seq: events[1].seq + 2, payload: { kind: "message", role: "assistant", text: " more text", delta: true, messageId: "reply" } },
      { ...events[1], seq: events[1].seq + 3, payload: { kind: "turn", status: "completed" } },
    ]);
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")?.contentWindow).toBe(contentWindow);
  });

  it("does not oscillate or reload while streaming a list without a preceding blank line", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: "show" };
    events[1].payload = { kind: "message", role: "assistant", text: marker + "\n-\tFirst", delta: true, messageId: "reply" };
    events.pop();
    const { feed } = await mountFeed(events);

    let seq = events[1].seq;
    let current = [...events];
    for (const chunk of [" ", " ", "item", "\n", "-", "\tSecond"]) {
      current = [
        ...current,
        { ...events[1], seq: ++seq, payload: { kind: "message", role: "assistant", text: chunk, delta: true, messageId: "reply" } },
      ];
      feed.set("events", current);
      await settleFrames();
      expect(host.querySelector("iframe")).toBeNull();
      expect(read).not.toHaveBeenCalled();
    }

    current = [
      ...current,
      { ...events[1], seq: ++seq, payload: { kind: "message", role: "assistant", text: "\n\n", delta: true, messageId: "reply" } },
    ];
    feed.set("events", current);
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(1);
    const frameWindow = host.querySelector("iframe")!.contentWindow;

    current = [
      ...current,
      { ...events[1], seq: ++seq, payload: { kind: "message", role: "assistant", text: "-", delta: true, messageId: "reply" } },
    ];
    feed.set("events", current);
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")?.contentWindow).toBe(frameWindow);
  });

  it("does not prematurely load an unclosed GFM table delimiter that later collapses into prose", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: "show" };
    events[1].payload = { kind: "message", role: "assistant", text: marker + "\n| A | B |\n| --- | --- |", delta: true, messageId: "reply" };
    events.pop();
    const { feed } = await mountFeed(events);

    expect(host.textContent).toContain("Подготовка визуализации");
    expect(read).not.toHaveBeenCalled();

    feed.set("events", [
      ...events,
      { ...events[1], seq: events[1].seq + 1, payload: { kind: "message", role: "assistant", text: "x", delta: true, messageId: "reply" } },
    ]);
    await settleFrames();
    expect(host.querySelector("iframe")).toBeNull();
    expect(read).not.toHaveBeenCalled();
  });

  it("does not prematurely load when an unclosed streaming line turns back into plain Markdown", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: "show" };
    events[1].payload = { kind: "message", role: "assistant", text: marker + "\n#", delta: true, messageId: "reply" };
    events.pop();
    const { feed } = await mountFeed(events);

    expect(host.textContent).toContain("Подготовка визуализации");
    expect(read).not.toHaveBeenCalled();

    feed.set("events", [
      ...events,
      { ...events[1], seq: events[1].seq + 1, payload: { kind: "message", role: "assistant", text: "not-a-heading", delta: true, messageId: "reply" } },
    ]);
    await settleFrames();
    expect(host.querySelector("iframe")).toBeNull();
    expect(read).not.toHaveBeenCalled();
  });

  it("renders a delta-only assistant message immediately when a mid-turn tool call ends its stream", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[0].payload = { kind: "message", role: "user", text: "compare" };
    events[1].payload = { kind: "message", role: "assistant", text: marker, delta: true };
    events.pop();
    events.push({
      ...events[1],
      seq: events[1].seq + 1,
      payload: { kind: "tool_call", toolCallId: "ask-1", name: "ask_question", category: "other", status: "running" },
    });
    await mountFeed(events);

    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();
  });

  it.each(["interrupted", "failed", "uncertain", "completed"] as const)("renders a delta-only message once streaming ends on a %s turn", async (end) => {
    await open(marker, true, end);
    expect(read).toHaveBeenCalledTimes(1);
    expect(host.querySelector("iframe")).not.toBeNull();
  });

  it("retains a confirmed message when the rest of the turn fails", async () => {
    await open(marker, false, "failed");
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("requires an explicit click after eight embedded pages", async () => {
    await open(Array(9).fill(marker).join("\n\n"));
    expect(read).toHaveBeenCalledTimes(8);
    expect(host.querySelectorAll("iframe")).toHaveLength(8);
    host.querySelectorAll(".visualization")[8].querySelector("button")!.click();
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(9);
    expect(host.querySelectorAll("iframe")).toHaveLength(9);
  });

  it.each([
    { path: "different" },
    { binary: true },
    { truncated: true },
    { sizeBytes: 1024 * 1024 + 1 },
    { content: "" },
  ])("rejects an invalid snapshot %o and retries on demand", async (patch) => {
    read.mockResolvedValueOnce({ ...page(path), ...patch });
    await open(marker);
    expect(host.querySelector("iframe")).toBeNull();
    expect(host.textContent).toContain("Не удалось открыть визуализацию");
    host.querySelector<HTMLButtonElement>(".visualization button")!.click();
    await settleFrames();
    expect(read).toHaveBeenCalledTimes(2);
    expect(host.querySelector("iframe")?.srcdoc).toContain(page(path).content);
  });

  it("ignores a late reply from a previous node with the same session and file IDs", async () => {
    let resolveOld!: (file: FileContent) => void;
    read.mockReturnValueOnce(new Promise((resolve) => { resolveOld = resolve; }));
    const { address } = await open(marker);
    expect(host.textContent).toContain("Загружаем визуализацию");
    address.set("node", "node-other");
    await settleFrames();
    expect(read).toHaveBeenLastCalledWith("node-other", "sess-1", path);
    resolveOld({ ...page(path), content: "stale" });
    await settleFrames();
    expect(host.querySelector("iframe")?.srcdoc).toContain(page(path).content);
  });

  it("keeps the live frame loaded when completed work is folded and reopened", async () => {
    const events = buildSixtyParagraphEvents("sess-1");
    events[1].payload = { kind: "message", role: "assistant", text: marker, messageId: "reply" };
    const end = events.pop()!;
    events.push({ ...end, payload: { kind: "compaction", phase: "completed", tokensAfter: 32000 } });
    const { feed } = await mountFeed(events);
    const contentWindow = host.querySelector("iframe")!.contentWindow!;
    expect(host.querySelector('[data-testid="compaction-divider"]')).not.toBeNull();
    feed.set("events", [...events, { ...end, seq: end.seq + 1 }]);
    await settleFrames();
    expect(host.querySelector('[data-testid="compaction-divider"]')).toBeNull();
    expect(host.querySelector("iframe")?.contentWindow === contentWindow).toBe(true);

    const toggle = host.querySelector<HTMLButtonElement>('[data-testid="turn-summary-fold"]')!;
    for (const expanded of [true, false]) {
      toggle.click();
      await settleFrames();
      expect(!!host.querySelector('[data-testid="compaction-divider"]')).toBe(expanded);
      expect(host.querySelector("iframe")?.contentWindow === contentWindow).toBe(true);
    }
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("reveals a focused control beneath the fade only for the active frame", async () => {
    await open(marker);
    const frame = host.querySelector("iframe")!;
    const toggle = () => host.querySelector("button[aria-controls]")?.getAttribute("aria-expanded");
    function send(data: object) {
      window.dispatchEvent(new MessageEvent("message", {
        source: frame.contentWindow, origin: "null", data,
      }));
    }
    send({ type: "zavod-viz-height", height: 3000 });
    await settleFrames();
    const panel = host.querySelector<HTMLElement>(".visualization")!;
    const preview = parseInt(panel.style.getPropertyValue("--visible-height"));
    send({ type: "zavod-viz-focus", bottom: 1600 });
    await settleFrames();
    expect(toggle()).toBe("false");
    frame.focus();
    send({ type: "zavod-viz-focus", bottom: 80 });
    send({ type: "zavod-viz-focus", bottom: 5000 });
    await settleFrames();
    expect(toggle()).toBe("false");
    send({ type: "zavod-viz-focus", bottom: preview - 40 });
    await settleFrames();
    expect(toggle()).toBe("true");
    expect(onToggle).toHaveBeenCalledWith(frame.parentElement, true, preview - 40);
  });

  it("clips only the preview and preserves the full frame while toggling and resizing", async () => {
    await open(marker);
    const panel = host.querySelector<HTMLElement>(".visualization")!;
    const frame = panel.querySelector("iframe")!;
    function resize(source: Window, height: number, origin = "null") {
      window.dispatchEvent(new MessageEvent("message", {
        source, origin, data: { type: "zavod-viz-height", height },
      }));
    }
    const toggle = () => panel.querySelector<HTMLButtonElement>("button[aria-controls]");
    resize(frame.contentWindow!, 2048);
    await settleFrames();
    expect(panel.style.getPropertyValue("--visible-height")).toBe("2048px");
    expect(toggle()).toBeNull();
    resize(frame.contentWindow!, 2049);
    await settleFrames();
    expect(panel.style.getPropertyValue("--frame-height")).toBe("2049px");
    expect(parseInt(panel.style.getPropertyValue("--visible-height"))).toBeLessThanOrEqual(560);
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    expect(toggle()?.textContent).toContain("Показать полностью");
    expect(toggle()?.getAttribute("aria-controls")).toBe(frame.id);
    toggle()!.click();
    await settleFrames();
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
    expect(toggle()?.textContent).toContain("Свернуть");
    expect(panel.querySelector("iframe")).toBe(frame);
    expect(onToggle).toHaveBeenCalledWith(frame.parentElement, true, undefined);
    resize(window, 140);
    resize(frame.contentWindow!, 180, location.origin);
    resize(frame.contentWindow!, Infinity);
    resize(frame.contentWindow!, -1);
    await settleFrames();
    expect(panel.style.getPropertyValue("--frame-height")).toBe("2049px");
    resize(frame.contentWindow!, 3055.5);
    await settleFrames();
    expect(panel.style.getPropertyValue("--frame-height")).toBe("3056px");
    expect(parseInt(panel.style.getPropertyValue("--visible-height"))).toBeGreaterThanOrEqual(3056);
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
    toggle()!.click();
    await settleFrames();
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    expect(panel.querySelector("iframe")).toBe(frame);
    expect(onToggle).toHaveBeenCalledWith(frame.parentElement, false, undefined);
    expect(read).toHaveBeenCalledTimes(1);
    resize(frame.contentWindow!, Number.MAX_VALUE);
    await settleFrames();
    expect(panel.style.getPropertyValue("--frame-height")).toBe("100000px");
    resize(frame.contentWindow!, 120);
    await settleFrames();
    expect(panel.style.getPropertyValue("--frame-height")).toBe("120px");
    expect(panel.style.getPropertyValue("--visible-height")).toBe("120px");
    expect(toggle()).toBeNull();
  });

  it("matches host reading typography in srcdoc and falls back to host root font size", async () => {
    document.documentElement.style.setProperty("font-size", "18px");
    document.documentElement.style.setProperty("--zavod-reading-font-size", "19px");
    document.documentElement.style.setProperty("--zavod-reading-font", "var(--font-mono)");
    document.documentElement.style.setProperty("--zavod-focus-ring", "#e5c284");

    await open(marker);
    const frame = host.querySelector("iframe")!;
    expect(frame.srcdoc).toContain("--reading-font-size:19px;");
    expect(frame.srcdoc).toContain("--reading-font:var(--font-mono);");
    expect(frame.srcdoc).toContain("--font-mono:");
    expect(frame.srcdoc).toContain("--focus-ring:#e5c284;");
    expect(frame.srcdoc).toContain("font-size:var(--reading-font-size)");
    expect(frame.srcdoc).toContain("font-family:var(--reading-font);font-size:1rem;");
    expect(frame.srcdoc).not.toContain("14px/1.5");

    document.documentElement.style.removeProperty("--zavod-reading-font-size");
    const fallbackVars = visualizationThemeVars();
    expect(fallbackVars["--reading-font-size"]).toBe("18px");

    document.documentElement.style.setProperty("--zavod-reading-font-size", "17px;}body{display:none}</style>");
    const sanitized = visualizationDocument("<p>ok</p>");
    expect(sanitized).toContain("--reading-font-size:17pxbodydisplay:none/style;");
    expect(sanitized).not.toContain("17px;}body");
  });

  it("pushes live typography updates to mounted frames without reloading them", async () => {
    document.documentElement.style.setProperty("--zavod-reading-font-size", "15px");
    await open(marker);
    const frame = host.querySelector("iframe")!;
    const frameWindow = frame.contentWindow!;
    const postSpy = vi.spyOn(frameWindow, "postMessage");

    frame.dispatchEvent(new Event("load"));
    expect(postSpy).toHaveBeenCalledTimes(1);
    expect(postSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        type: "zavod-viz-theme",
        vars: expect.objectContaining({ "--reading-font-size": "15px" }),
      }),
      "*",
    );

    // Unchanged resize must not emit redundant theme messages.
    window.dispatchEvent(new Event("resize"));
    await settleFrames();
    expect(postSpy).toHaveBeenCalledTimes(1);

    // Updating reading size/font on <html> pushes a live theme update without remounting the iframe.
    document.documentElement.style.setProperty("--zavod-reading-font-size", "21px");
    document.documentElement.style.setProperty("--zavod-reading-font", '"Avenir Next", sans-serif');
    await settleFrames();
    expect(postSpy).toHaveBeenCalledTimes(2);
    expect(postSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        type: "zavod-viz-theme",
        vars: expect.objectContaining({
          "--reading-font-size": "21px",
          "--reading-font": '"Avenir Next", sans-serif',
        }),
      }),
      "*",
    );
    expect(host.querySelector("iframe")?.contentWindow).toBe(frameWindow);
    expect(read).toHaveBeenCalledTimes(1);

    // Restarting mounts a fresh iframe whose onload re-syncs the latest host typography over cached srcdoc.
    host.querySelector<HTMLButtonElement>('button[aria-label="Запустить заново"]')!.click();
    await settleFrames();
    const restartedFrame = host.querySelector("iframe")!;
    expect(restartedFrame).not.toBe(frame);
    const restartedSpy = vi.spyOn(restartedFrame.contentWindow!, "postMessage");
    restartedFrame.dispatchEvent(new Event("load"));
    expect(restartedSpy).toHaveBeenCalledTimes(1);
    expect(restartedSpy).toHaveBeenLastCalledWith(
      expect.objectContaining({
        type: "zavod-viz-theme",
        vars: expect.objectContaining({
          "--reading-font-size": "21px",
          "--reading-font": '"Avenir Next", sans-serif',
        }),
      }),
      "*",
    );

    // When --zavod-reading-font-size is unset, a resize that changes root font-size pushes the updated fallback.
    document.documentElement.style.removeProperty("--zavod-reading-font-size");
    document.documentElement.style.setProperty("font-size", "16px");
    await settleFrames();
    restartedSpy.mockClear();
    const originalGetComputedStyle = window.getComputedStyle;
    const computedSpy = vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) => {
      const result = originalGetComputedStyle(el, pseudo);
      if (el !== document.documentElement) return result;
      return new Proxy(result, {
        get(target, prop, receiver) {
          if (prop === "fontSize") return "18px";
          const val = Reflect.get(target, prop, receiver);
          return typeof val === "function" ? val.bind(target) : val;
        },
      });
    });
    try {
      window.dispatchEvent(new Event("resize"));
      await settleFrames();
      expect(restartedSpy).toHaveBeenCalledTimes(1);
      expect(restartedSpy).toHaveBeenLastCalledWith(
        expect.objectContaining({
          type: "zavod-viz-theme",
          vars: expect.objectContaining({ "--reading-font-size": "18px" }),
        }),
        "*",
      );
    } finally {
      computedSpy.mockRestore();
    }
  });

  it("executes the embedded iframe theme receiver safely and ignores untrusted sources", () => {
    const docHtml = visualizationDocument("<p>hello</p>");
    const scriptMatch = docHtml.match(/<script>([\s\S]*?)<\/script>/);
    expect(scriptMatch).not.toBeNull();

    const listeners = new Map<string, Array<(event: unknown) => void>>();
    const setProps = new Map<string, string>();
    const parentPostMessage = vi.fn();
    const fakeParent = { postMessage: parentPostMessage };
    const fakeBody = {
      getBoundingClientRect: () => ({ bottom: 142 }),
    };
    const fakeDocument = {
      documentElement: {
        style: {
          setProperty: (name: string, value: string) => {
            setProps.set(name, value);
          },
        },
      },
      body: fakeBody,
      addEventListener: vi.fn(),
      querySelectorAll: () => [],
    };
    const fakeWindow = {
      scrollY: 0,
      addEventListener: (type: string, cb: (event: unknown) => void) => {
        const list = listeners.get(type) ?? [];
        list.push(cb);
        listeners.set(type, list);
      },
    };
    const fakeGetComputedStyle = () => ({ marginBottom: "8px" });
    const FakeResizeObserver = class {
      observe() {}
    };

    const run = new Function(
      "window",
      "document",
      "parent",
      "getComputedStyle",
      "ResizeObserver",
      scriptMatch![1],
    );
    run(fakeWindow, fakeDocument, fakeParent, fakeGetComputedStyle, FakeResizeObserver);

    const onMsg = listeners.get("message")?.[0];
    expect(onMsg).toBeTypeOf("function");

    // Reject messages from any source other than parent.
    onMsg!({
      source: {},
      data: { type: "zavod-viz-theme", vars: { "--reading-font-size": "99px" } },
    });
    expect(setProps.size).toBe(0);
    expect(parentPostMessage).not.toHaveBeenCalled();

    // Apply only --* custom properties from parent and report updated height.
    onMsg!({
      source: fakeParent,
      data: {
        type: "zavod-viz-theme",
        vars: {
          "--reading-font-size": "20px",
          "--reading-font": '"IBM Plex Mono", monospace',
          color: "red",
        },
      },
    });
    expect(setProps.get("--reading-font-size")).toBe("20px");
    expect(setProps.get("--reading-font")).toBe('"IBM Plex Mono", monospace');
    expect(setProps.has("color")).toBe(false);
    expect(parentPostMessage).toHaveBeenCalledWith({ type: "zavod-viz-height", height: 150 }, "*");
  });
});
