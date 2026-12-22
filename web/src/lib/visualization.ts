import { mount, unmount } from "svelte";
import FilePenLine from "lucide-svelte/icons/file-pen-line";
import FileSpreadsheet from "lucide-svelte/icons/file-spreadsheet";
import { ICON_REGISTRY } from "./icons.js";
import type { MessageTimeFormat } from "./deliveryPresentation.js";
import type { ZavodApi } from "./api.js";

export type VisualizationMode = "auto" | "collapsed" | "expanded";

export const visualizationReader = Symbol("visualizationReader");
export type VisualizationReader = ZavodApi["readSessionFile"];
export const visualizationToggle = Symbol("visualizationToggle");
export type VisualizationToggle = (viewport: HTMLElement, opening: boolean, focusBottom?: number) => void;
export const feedDisplayPrefsContext = Symbol("feedDisplayPrefs");
export interface FeedDisplayPrefsReader {
  readonly getVisualizationMode: () => VisualizationMode;
  readonly getMessageTimeFormat: () => MessageTimeFormat;
}

const theme = {
  background: "--zavod-bg-canvas",
  foreground: "--zavod-text-primary",
  "muted-foreground": "--zavod-text-muted",
  card: "--zavod-bg-surface",
  border: "--zavod-border-default",
  primary: "--zavod-accent",
  "focus-ring": "--zavod-focus-ring",
  "chart-1": "--lamp-run",
  "chart-2": "--lamp-outcome",
  "chart-3": "--lamp-wait",
  "chart-4": "--lamp-fault",
  "chart-5": "--zavod-status-uncertain",
  "chart-6": "--chalk-2",
} as const;

const DEFAULT_FONT_SANS = 'system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif';
const DEFAULT_FONT_MONO =
  '"IBM Plex Mono", ui-monospace, "SF Mono", SFMono-Regular, Menlo, Consolas, monospace';
const DEFAULT_FONT_SIZE = "16px";
const DEFAULT_FOCUS_RING = "#e5c284";

function sanitizeCssValue(value: string): string {
  return value.replace(/[;{}<>\r\n]/g, "").trim();
}

export function visualizationThemeVars(): Record<string, string> {
  const styles = getComputedStyle(document.documentElement);
  const vars: Record<string, string> = {};
  for (const [key, name] of Object.entries(theme)) {
    const value = sanitizeCssValue(styles.getPropertyValue(name));
    vars[`--${key}`] = value || (key === "focus-ring" ? DEFAULT_FOCUS_RING : "");
  }
  const fontSans = sanitizeCssValue(styles.getPropertyValue("--font-sans")) || DEFAULT_FONT_SANS;
  const fontMono = sanitizeCssValue(styles.getPropertyValue("--font-mono")) || DEFAULT_FONT_MONO;
  const readingFont =
    sanitizeCssValue(styles.getPropertyValue("--zavod-reading-font")) || "var(--font-sans)";
  const rootFontSize = sanitizeCssValue(styles.fontSize) || DEFAULT_FONT_SIZE;
  const readingFontSize =
    sanitizeCssValue(styles.getPropertyValue("--zavod-reading-font-size")) || rootFontSize;
  vars["--font-sans"] = fontSans;
  vars["--font-mono"] = fontMono;
  vars["--reading-font"] = readingFont;
  vars["--reading-font-size"] = readingFontSize;
  return vars;
}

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
  const variables = Object.entries(visualizationThemeVars())
    .map(([name, value]) => `${name}:${value};`)
    .join("");
  return `<!doctype html><html lang="ru"><head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">
<meta name="referrer" content="no-referrer">
<style>
:root{color-scheme:dark;${variables}font-size:var(--reading-font-size)}
body{margin:0;display:flow-root;color:var(--foreground);font-family:var(--reading-font);font-size:1rem;line-height:1.55;-webkit-font-smoothing:antialiased}
code,pre,kbd,samp{font-family:var(--font-mono)}
button,input,textarea,select{font:inherit}
button{cursor:pointer}
:where(button,a,input,textarea,select,summary,[tabindex],[role="button"],[role="tab"]):focus-visible{outline:2px solid var(--focus-ring);outline-offset:2px}
</style>
<script>
(() => {
  function applyTheme(vars) {
    const root = document.documentElement.style;
    for (const [name, value] of Object.entries(vars)) {
      if (typeof name === "string" && name.startsWith("--") && typeof value === "string") {
        root.setProperty(name, value);
      }
    }
  }
  function reportHeight() {
    const body = document.body;
    if (!body) return;
    const rect = body.getBoundingClientRect();
    const marginBottom = parseFloat(getComputedStyle(body).marginBottom) || 0;
    const height = window.scrollY + rect.bottom + marginBottom;
    parent.postMessage({type:"zavod-viz-height", height}, "*");
  }
  window.addEventListener("message", (event) => {
    if (event.source !== parent) return;
    const data = event.data;
    if (!data || data.type !== "zavod-viz-theme" || !data.vars || typeof data.vars !== "object") return;
    applyTheme(data.vars);
    reportHeight();
  });
  document.addEventListener("DOMContentLoaded", () => {
    const icons = ${JSON.stringify(iconMarkup(html))};
    for (const el of document.querySelectorAll("[data-lucide]")) {
      const name = el.dataset.lucide;
      if (Object.hasOwn(icons, name)) el.outerHTML = icons[name];
    }
    new ResizeObserver(reportHeight).observe(document.body);
    // The content may have changed in fullscreen without reflowing on return.
    window.addEventListener("resize", reportHeight);
    document.addEventListener("focusin", (event) => {
      const bottom = event.target.getBoundingClientRect().bottom;
      parent.postMessage({type:"zavod-viz-focus", bottom}, "*");
    });
  });
})();
</script></head><body>${html}</body></html>`;
}
