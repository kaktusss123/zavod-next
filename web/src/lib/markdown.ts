import DOMPurify, {
  type Config as DOMPurifyConfig,
  type DOMPurify as DOMPurifyInstance,
} from "dompurify";
import { Marked, type Tokens } from "marked";

function isSafeExternalUrl(href: string): boolean {
  try {
    const parsed = new URL(href);
    return parsed.protocol === "http:" || parsed.protocol === "https:";
  } catch {
    return false;
  }
}

function isAllowedHref(href: string): boolean {
  const trimmed = href.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith("#") || trimmed.startsWith("/")) return true;
  try {
    const parsed = new URL(trimmed);
    return (
      parsed.protocol === "http:" ||
      parsed.protocol === "https:" ||
      parsed.protocol === "mailto:"
    );
  } catch {
    // Reject protocol-like schemes (e.g. javascript:, data:, vbscript:)
    return !/^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(trimmed);
  }
}

function escapeHtmlAttr(value: string): string {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&quot;")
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
      const titleAttr = title ? ` title="${escapeHtmlAttr(title)}"` : "";
      const externalAttrs = isSafeExternalUrl(href)
        ? ' target="_blank" rel="noopener noreferrer"'
        : "";
      return `<a href="${escapeHtmlAttr(href)}"${titleAttr}${externalAttrs}>${label}</a>`;
    },
  },
});

let purifier: DOMPurifyInstance | null = null;

function getPurifier(): DOMPurifyInstance {
  if (!purifier) {
    purifier = typeof window !== "undefined" ? DOMPurify(window) : DOMPurify;
    purifier.addHook("afterSanitizeAttributes", (node: Element) => {
      if (node.tagName === "A") {
        const href = node.getAttribute("href");
        if (href && isSafeExternalUrl(href)) {
          node.setAttribute("target", "_blank");
          node.setAttribute("rel", "noopener noreferrer");
        } else {
          node.removeAttribute("target");
          node.removeAttribute("rel");
        }
      }
    });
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
  const rawHtml = markdownParser.parse(source, { async: false });
  return getPurifier().sanitize(rawHtml, SANITIZE_CONFIG);
}
