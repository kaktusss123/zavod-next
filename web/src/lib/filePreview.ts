import type { FileContent } from "../gen/client.js";

export type FilePreviewKind =
  | "html"
  | "markdown"
  | "svg"
  | "image"
  | "binary"
  | "code";

export type FileViewMode = "preview" | "code";

const HTML_EXT_RE = /\.html?$/i;
const MARKDOWN_EXT_RE = /\.(?:md|markdown)$/i;
const SVG_EXT_RE = /\.svg$/i;
const SAFE_RASTER_EXT_RE = /\.(?:png|jpe?g|webp|gif|bmp|avif)$/i;

const EXTERNAL_STYLE_RE =
  /<link\b[^>]*\brel\s*=\s*["']?[^"'>]*stylesheet[^>]*\bhref\s*=\s*["']?\s*(?!data:|#)[^"'>\s]+|<link\b[^>]*\bhref\s*=\s*["']?\s*(?!data:|#)[^"'>\s]+[^>]*\brel\s*=\s*["']?[^"'>]*stylesheet/i;
const EXTERNAL_SCRIPT_RE =
  /<script\b[^>]*\bsrc\s*=\s*["']?\s*(?!data:)[^"'>\s]+/i;
const EXTERNAL_IMG_RE =
  /<img\b[^>]*\bsrc\s*=\s*["']?\s*(?!data:)[^"'>\s]+/i;

export function classifyFilePreview(
  filePath: string,
  file: Pick<FileContent, "binary"> | null,
): FilePreviewKind {
  const clean = filePath.trim();
  if (SAFE_RASTER_EXT_RE.test(clean)) {
    return "image";
  }
  if (file?.binary) {
    return "binary";
  }
  if (HTML_EXT_RE.test(clean)) {
    return "html";
  }
  if (MARKDOWN_EXT_RE.test(clean)) {
    return "markdown";
  }
  if (SVG_EXT_RE.test(clean)) {
    return "svg";
  }
  return "code";
}

export function supportsModeToggle(kind: FilePreviewKind): boolean {
  return kind === "html" || kind === "markdown" || kind === "svg";
}

export function supportsOpenInNewTab(kind: FilePreviewKind): boolean {
  return kind === "html" || kind === "svg" || kind === "image";
}

export function resolveInitialViewMode(
  kind: FilePreviewKind,
  context: {
    readonly hasTargetLine: boolean;
    readonly hasInFileQuery: boolean;
    readonly hasRef: boolean;
    readonly preferCode?: boolean;
  },
): FileViewMode {
  if (supportsModeToggle(kind)) {
    if (
      context.hasTargetLine ||
      context.hasInFileQuery ||
      context.hasRef ||
      context.preferCode
    ) {
      return "code";
    }
    return "preview";
  }
  if (kind === "image" || kind === "binary") {
    return "preview";
  }
  return "code";
}

export function detectHtmlExternalAssets(html: string | null | undefined): boolean {
  if (!html) return false;
  return (
    EXTERNAL_STYLE_RE.test(html) ||
    EXTERNAL_SCRIPT_RE.test(html) ||
    EXTERNAL_IMG_RE.test(html)
  );
}

export function buildFileContentUrl(params: {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly path: string;
  readonly ref?: string | null;
  readonly mode: "download" | "preview";
  readonly reloadSeq?: number;
}): string {
  const query = new URLSearchParams();
  query.set("path", params.path);
  query.set("mode", params.mode);
  const trimmedRef = params.ref?.trim();
  if (trimmedRef) {
    query.set("ref", trimmedRef);
  }
  if (params.reloadSeq && params.reloadSeq > 0) {
    query.set("_r", String(params.reloadSeq));
  }
  return `/api/nodes/${encodeURIComponent(params.nodeId)}/sessions/${encodeURIComponent(params.sessionId)}/file/content?${query.toString()}`;
}

export function formatViewerFileSize(bytes: number | undefined): string {
  if (bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes < 1024) return `${bytes} Б`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} КБ`;
  if (bytes < 1024 * 1024 * 1024) {
    return `${(bytes / (1024 * 1024)).toFixed(1)} МБ`;
  }
  return `${(bytes / (1024 * 1024 * 1024)).toFixed(2)} ГБ`;
}
