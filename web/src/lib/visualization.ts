import { mount, unmount } from "svelte";
import FilePenLine from "lucide-svelte/icons/file-pen-line";
import FileSpreadsheet from "lucide-svelte/icons/file-spreadsheet";
import { ICON_REGISTRY } from "./icons.js";
import type { ZavodApi } from "./api.js";

export const visualizationReader = Symbol("visualizationReader");
export type VisualizationReader = ZavodApi["readSessionFile"];
export const visualizationToggle = Symbol("visualizationToggle");
export type VisualizationToggle = (viewport: HTMLElement, opening: boolean, focusBottom?: number) => void;

const theme = {
  background: "--zavod-bg-canvas",
  foreground: "--zavod-text-primary",
  "muted-foreground": "--zavod-text-muted",
  card: "--zavod-bg-surface",
  border: "--zavod-border-default",
  primary: "--zavod-accent",
  "chart-1": "--lamp-run",
  "chart-2": "--lamp-outcome",
  "chart-3": "--lamp-wait",
  "chart-4": "--lamp-fault",
  "chart-5": "--zavod-status-uncertain",
  "chart-6": "--chalk-2",
};

const icons = { ...ICON_REGISTRY, "file-pen-line": FilePenLine, "file-spreadsheet": FileSpreadsheet };

// Render only known local icons, into a detached element. The model's markup
// is never parsed or executed in the application document.
function iconMarkup(html: string): Record<string, string> {
  const result: Record<string, string> = {};
  const target = document.createElement("div");
  for (const [, name] of html.matchAll(/data-lucide=["']([\w-]+)["']/g)) {
    if (!Object.hasOwn(icons, name) || Object.hasOwn(result, name)) continue;
    const icon = mount(icons[name as keyof typeof icons], { target, props: { size: 16 } });
    result[name] = target.querySelector("svg")!.outerHTML;
    void unmount(icon);
  }
  return result;
}

export function visualizationDocument(html: string): string {
  const styles = getComputedStyle(document.documentElement);
  const variables = Object.entries(theme)
    .map(([key, name]) => `--${key}:${styles.getPropertyValue(name)};`)
    .join("");
  return `<!doctype html><html lang="ru"><head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">
<meta name="referrer" content="no-referrer">
<style>
:root{color-scheme:dark;${variables}}
body{margin:0;display:flow-root;color:var(--foreground);font:14px/1.5 system-ui,sans-serif}
button,input,textarea,select{font:inherit}
button{cursor:pointer}
</style>
<script>
document.addEventListener("DOMContentLoaded", () => {
  const icons = ${JSON.stringify(iconMarkup(html))};
  for (const el of document.querySelectorAll("[data-lucide]")) {
    const name = el.dataset.lucide;
    if (Object.hasOwn(icons, name)) el.outerHTML = icons[name];
  }
  function reportHeight() {
    const body = document.body;
    const rect = body.getBoundingClientRect();
    const height = window.scrollY + rect.bottom + parseFloat(getComputedStyle(body).marginBottom);
    parent.postMessage({type:"zavod-viz-height", height}, "*");
  }
  new ResizeObserver(reportHeight).observe(document.body);
  // The content may have changed in fullscreen without reflowing on return.
  window.addEventListener("resize", reportHeight);
  document.addEventListener("focusin", (event) => {
    const bottom = event.target.getBoundingClientRect().bottom;
    parent.postMessage({type:"zavod-viz-focus", bottom}, "*");
  });
});
</script></head><body>${html}</body></html>`;
}
