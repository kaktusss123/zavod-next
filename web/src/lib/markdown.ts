import DOMPurify, {
  type Config as DOMPurifyConfig,
  type DOMPurify as DOMPurifyInstance,
} from "dompurify";
import { Marked, type Tokens } from "marked";

function normalizeHref(href: string): string {
  let start = 0;
  let end = href.length;
  while (start < end && href.charCodeAt(start) <= 0x20) start += 1;
  while (end > start && href.charCodeAt(end - 1) <= 0x20) end -= 1;
  return href.slice(start, end).replace(/[\t\n\r]/g, "");
}

function isSafeExternalUrl(href: string): boolean {
  const normalized = normalizeHref(href);
  if (!normalized) return false;
  try {
    const parsed = new URL(normalized);
    return parsed.protocol === "http:" || parsed.protocol === "https:";
  } catch {
    return false;
  }
}

function isAllowedHref(href: string): boolean {
  const normalized = normalizeHref(href);
  if (!normalized) return false;
  if (normalized.startsWith("#")) return true;
  // Reject protocol-relative URLs (//host, /\host, \/host, \\host).
  if (/^[/\\]{2}/.test(normalized)) return false;
  if (normalized.startsWith("/")) return true;
  try {
    const parsed = new URL(normalized);
    return (
      parsed.protocol === "http:" ||
      parsed.protocol === "https:" ||
      parsed.protocol === "mailto:"
    );
  } catch {
    // Reject protocol-like schemes (e.g. javascript:, data:, vbscript:)
    return !/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(normalized);
  }
}

function escapeHtml(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}

const markdownParser = new Marked({
  gfm: true,
  breaks: true,
  async: false,
  renderer: {
    link(this, { href, title, tokens }: Tokens.Link): string {
      const label = this.parser.parseInline(tokens);
      if (!href || !isAllowedHref(href)) {
        return label;
      }
      const titleAttr = title ? ` title="${escapeHtml(title)}"` : "";
      const externalAttrs = isSafeExternalUrl(href)
        ? ' target="_blank" rel="noopener noreferrer"'
        : "";
      return `<a href="${escapeHtml(href)}"${titleAttr}${externalAttrs}>${label}</a>`;
    },
  },
});

let purifier: DOMPurifyInstance | null = null;

function getPurifier(): DOMPurifyInstance | null {
  if (typeof window === "undefined") return null;
  if (!purifier) {
    const instance = DOMPurify(window);
    if (!instance.isSupported) return null;
    instance.addHook("afterSanitizeAttributes", (node: Element) => {
      if (node.tagName === "A") {
        const href = node.getAttribute("href");
        if (!href || !isAllowedHref(href)) {
          node.removeAttribute("href");
          node.removeAttribute("target");
          node.removeAttribute("rel");
        } else if (isSafeExternalUrl(href)) {
          node.setAttribute("target", "_blank");
          node.setAttribute("rel", "noopener noreferrer");
        } else {
          node.removeAttribute("target");
          node.removeAttribute("rel");
        }
      }
    });
    purifier = instance;
  }
  return purifier;
}

const SANITIZE_CONFIG: DOMPurifyConfig = {
  USE_PROFILES: { html: true },
  FORBID_TAGS: ["style", "iframe", "object", "embed", "form", "script"],
  FORBID_ATTR: ["style"],
};

/**
 * Renders GFM Markdown into sanitized HTML safe for injection into the DOM.
 * External http(s) links always open in a new tab with rel="noopener noreferrer".
 */
export function renderMarkdown(source: string): string {
  if (!source) return "";
  const activePurifier = getPurifier();
  if (!activePurifier) {
    return escapeHtml(source);
  }
  const rawHtml = markdownParser.parse(source, { async: false });
  return activePurifier.sanitize(rawHtml, SANITIZE_CONFIG);
}
