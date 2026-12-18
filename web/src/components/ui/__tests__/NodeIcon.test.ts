import { flushSync, mount, unmount } from "svelte";
import { afterEach, describe, expect, it } from "vitest";
import {
  NODE_ICON_OPTIONS,
  normalizeNodeColorId,
  normalizeNodeIconId,
  resolveNodeIconWithLocality,
} from "../../../lib/nodeIcons.js";
import NodeIcon from "../NodeIcon.svelte";

let host: HTMLElement | null = null;
let component: ReturnType<typeof mount> | null = null;

function render(props: Record<string, unknown>): HTMLElement {
  host = document.createElement("div");
  document.body.appendChild(host);
  component = mount(NodeIcon, { target: host, props: props as never });
  flushSync();
  return host;
}

afterEach(cleanup);

function cleanup(): void {
  if (component) unmount(component);
  host?.remove();
  component = null;
  host = null;
}

describe("NodeIcon color and icon catalog", () => {
  it("keeps the inherited color when neutral and uses the palette variable when colored", () => {
    const neutral = render({ icon: "rocket" }).querySelector("svg")!;
    expect(neutral.getAttribute("stroke")).toBe("currentColor");
    cleanup();

    const colored = render({ icon: "rocket", color: "violet" }).querySelector("svg")!;
    expect(colored.getAttribute("data-icon")).toBe("rocket");
    expect(colored.getAttribute("stroke")).toBe("var(--zavod-node-violet)");
  });

  it("colors the custom Apple glyph through CSS color", () => {
    const svg = render({ icon: "apple", color: "green" }).querySelector("svg")!;
    expect(svg.style.color).toBe("var(--zavod-node-green)");
  });

  it("resolves legacy and extended icon ids and rejects unknown colors", () => {
    for (const id of ["box", "server-cog", "gamepad", "flask", "building", "shield"]) {
      expect(normalizeNodeIconId(id)).toBe(id);
    }
    expect(NODE_ICON_OPTIONS.every((o) => o.id === "apple" || o.lucide)).toBe(true);
    expect(normalizeNodeIconId("gamepad-2")).toBe("");
    expect(normalizeNodeColorId(" Violet ")).toBe("violet");
    expect(normalizeNodeColorId("purple")).toBe("");
    expect(resolveNodeIconWithLocality({ icon: "", platform: "darwin/arm64" }, false)).toBe("apple");
    expect(resolveNodeIconWithLocality(undefined, true)).toBe("laptop");
  });
});
