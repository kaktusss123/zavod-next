import type {
  ReadingAnchor,
  TextFingerprint,
  TextSelectionSnapshot,
} from "../stores/readingState.svelte.js";

const MARKDOWN_CONTAINER_TAGS = new Set([
  "UL",
  "OL",
  "TABLE",
  "THEAD",
  "TBODY",
  "TFOOT",
  "BLOCKQUOTE",
]);

const MIN_SHIFTED_APPEND_LENGTH = 16;
const MIN_VISIBLE_BLOCK_SLIVER_PX = 2;
const FALLBACK_TALL_BLOCK_PX = 600;

type BlockMatchKind = "exact" | "appended" | "none";

export interface AnchorMatchResult {
  readonly element: HTMLElement;
  readonly exact: boolean;
  readonly fallbackKind: "block" | "segment" | "turn";
}

export function normalizeBlockText(text: string | null | undefined): string {
  if (!text) return "";
  return text.replace(/\s+/g, " ").trim();
}

export function computeTextFingerprint(text: string): TextFingerprint {
  // Two independent 32-bit hashes over the full content (64 bits total).
  let h1 = 0x811c9dc5;
  let h2 = 0x9e3779b9;
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i);
    h1 ^= code;
    h1 = Math.imul(h1, 0x01000193);
    h2 ^= code + ((i & 0xff) << 16);
    h2 = Math.imul(h2, 0x85ebca6b);
  }
  const hex1 = (h1 >>> 0).toString(16).padStart(8, "0");
  const hex2 = (h2 >>> 0).toString(16).padStart(8, "0");
  return {
    length: text.length,
    hash: `${hex1}${hex2}`,
  };
}

export function matchesTextFingerprint(
  text: string,
  fingerprint: TextFingerprint,
): boolean {
  if (text.length !== fingerprint.length) return false;
  return computeTextFingerprint(text).hash === fingerprint.hash;
}

function collectMarkdownBlocks(root: HTMLElement, out: HTMLElement[]): void {
  for (const child of Array.from(root.children)) {
    if (!(child instanceof HTMLElement)) continue;
    if (MARKDOWN_CONTAINER_TAGS.has(child.tagName) && child.children.length > 0) {
      collectMarkdownBlocks(child, out);
    } else {
      out.push(child);
    }
  }
}

export function collectSegmentBlocks(segmentEl: HTMLElement): HTMLElement[] {
  const markdownBody = segmentEl.querySelector<HTMLElement>(".markdown-body");
  if (markdownBody) {
    const blocks: HTMLElement[] = [];
    collectMarkdownBlocks(markdownBody, blocks);
    return blocks.length > 0 ? blocks : [markdownBody];
  }

  if (segmentEl.dataset.segmentKind === "action_group") {
    const blocks: HTMLElement[] = [];
    const toggle = segmentEl.querySelector<HTMLElement>("[data-action-group-toggle]");
    if (toggle) blocks.push(toggle);
    for (const item of segmentEl.querySelectorAll<HTMLElement>(
      "[data-action-id], [data-tool-call-id]",
    )) {
      blocks.push(item);
    }
    return blocks.length > 0 ? blocks : [segmentEl];
  }

  const messageBody = segmentEl.querySelector<HTMLElement>("[data-message-body]");
  if (!messageBody) return [segmentEl];
  if (segmentEl.dataset.segmentKind === "user_message") {
    const metaRow = segmentEl.querySelector<HTMLElement>(".zavod-msg-meta");
    if (metaRow) return [messageBody, metaRow];
  }
  return [messageBody];
}

export function findTurnElement(
  scrollEl: HTMLElement,
  turnId: string,
): HTMLElement | null {
  for (const el of scrollEl.querySelectorAll<HTMLElement>("[data-turn-id]")) {
    if (el.dataset.turnId === turnId) return el;
  }
  return null;
}

export function findSegmentElement(
  turnEl: HTMLElement,
  segmentId: string,
): HTMLElement | null {
  for (const el of turnEl.querySelectorAll<HTMLElement>("[data-segment-id]")) {
    if (el.dataset.segmentId === segmentId) return el;
  }
  return null;
}

export function findBlockElement(
  scrollEl: HTMLElement,
  turnId: string,
  segmentId: string | null,
  blockIndex: number | null,
): HTMLElement | null {
  const turnEl = findTurnElement(scrollEl, turnId);
  if (!turnEl) return null;
  if (!segmentId) return turnEl;
  const segmentEl = findSegmentElement(turnEl, segmentId);
  if (!segmentEl) return null;
  if (blockIndex === null || blockIndex < 0) return segmentEl;
  const blocks = collectSegmentBlocks(segmentEl);
  return blocks[blockIndex] ?? null;
}

function matchBlock(element: HTMLElement, anchor: ReadingAnchor): BlockMatchKind {
  if (anchor.blockTag && element.tagName !== anchor.blockTag) {
    return "none";
  }
  const normalized = normalizeBlockText(element.textContent);
  if (!anchor.blockFingerprint) {
    return normalized.length === 0 ? "exact" : "none";
  }
  if (matchesTextFingerprint(normalized, anchor.blockFingerprint)) {
    return "exact";
  }
  // Treat strict suffix growth of the same block as an active streaming append,
  // while any edit in the previously captured prefix fails verification.
  if (
    normalized.length > anchor.blockFingerprint.length &&
    matchesTextFingerprint(
      normalized.slice(0, anchor.blockFingerprint.length),
      anchor.blockFingerprint,
    )
  ) {
    return "appended";
  }
  return "none";
}

export function findAnchorElement(
  scrollEl: HTMLElement,
  anchor: ReadingAnchor,
): AnchorMatchResult | null {
  const turnEl = findTurnElement(scrollEl, anchor.turnId);
  if (!turnEl) return null;
  if (!anchor.segmentId) {
    return { element: turnEl, exact: true, fallbackKind: "turn" };
  }
  const segmentEl = findSegmentElement(turnEl, anchor.segmentId);
  if (!segmentEl) {
    return { element: turnEl, exact: false, fallbackKind: "turn" };
  }
  if (anchor.blockIndex === null || anchor.blockIndex < 0) {
    const matched = matchBlock(segmentEl, anchor);
    return {
      element: segmentEl,
      exact: matched !== "none",
      fallbackKind: "segment",
    };
  }

  const blocks = collectSegmentBlocks(segmentEl);
  const direct = blocks[anchor.blockIndex];
  if (direct && matchBlock(direct, anchor) !== "none") {
    return { element: direct, exact: true, fallbackKind: "block" };
  }

  // If blocks shifted within the same segment, accept only an unambiguous match.
  const exactMatches: HTMLElement[] = [];
  const appendedMatches: HTMLElement[] = [];
  for (const candidate of blocks) {
    const kind = matchBlock(candidate, anchor);
    if (kind === "exact") {
      exactMatches.push(candidate);
    } else if (kind === "appended") {
      appendedMatches.push(candidate);
    }
  }

  if (exactMatches.length === 1) {
    return { element: exactMatches[0], exact: true, fallbackKind: "block" };
  }
  if (
    exactMatches.length === 0 &&
    appendedMatches.length === 1 &&
    anchor.blockFingerprint !== null &&
    anchor.blockFingerprint.length >= MIN_SHIFTED_APPEND_LENGTH
  ) {
    return { element: appendedMatches[0], exact: true, fallbackKind: "block" };
  }

  if (direct) {
    return { element: direct, exact: false, fallbackKind: "block" };
  }
  if (blocks.length > 0) {
    const clampedIndex = Math.max(0, Math.min(anchor.blockIndex, blocks.length - 1));
    return { element: blocks[clampedIndex], exact: false, fallbackKind: "block" };
  }
  return { element: segmentEl, exact: false, fallbackKind: "segment" };
}

function makeAnchorFromElement(
  scrollRect: DOMRect,
  turnId: string,
  segmentId: string | null,
  blockIndex: number | null,
  element: HTMLElement,
): ReadingAnchor {
  const rect = element.getBoundingClientRect();
  const offsetPx = rect.top - scrollRect.top;
  const withinBlockRatio =
    offsetPx < 0 && rect.height > 0
      ? Math.min(1, Math.max(0, -offsetPx / rect.height))
      : 0;
  const normalized = normalizeBlockText(element.textContent);
  return {
    turnId,
    segmentId,
    blockIndex,
    blockTag: element.tagName,
    blockFingerprint: normalized ? computeTextFingerprint(normalized) : null,
    offsetPx,
    withinBlockRatio,
  };
}

export function captureReadingAnchor(
  scrollEl: HTMLElement,
  preferredSelection: TextSelectionSnapshot | null,
): ReadingAnchor | null {
  const scrollRect = scrollEl.getBoundingClientRect();

  // If the user has an active selection inside a visible block, anchor directly
  // to that block so width reflows keep the selected paragraph at its exact offset.
  if (preferredSelection) {
    const selBlock = findBlockElement(
      scrollEl,
      preferredSelection.start.turnId,
      preferredSelection.start.segmentId,
      preferredSelection.start.blockIndex >= 0
        ? preferredSelection.start.blockIndex
        : null,
    );
    if (selBlock) {
      const rect = selBlock.getBoundingClientRect();
      const visible =
        rect.height > 0 &&
        rect.bottom > scrollRect.top + 2 &&
        rect.top < scrollRect.bottom - 2;
      if (visible) {
        return makeAnchorFromElement(
          scrollRect,
          preferredSelection.start.turnId,
          preferredSelection.start.segmentId,
          preferredSelection.start.blockIndex >= 0
            ? preferredSelection.start.blockIndex
            : null,
          selBlock,
        );
      }
    }
  }

  const turns = Array.from(scrollEl.querySelectorAll<HTMLElement>("[data-turn-id]"))
    .map((el) => ({ el, rect: el.getBoundingClientRect() }))
    .sort((a, b) => a.rect.top - b.rect.top);

  for (const { el: turnEl, rect: turnRect } of turns) {
    // A large upward scroll can leave every mounted turn below the viewport
    // until the virtual list renders the new range.
    if (turnRect.top >= scrollRect.bottom - MIN_VISIBLE_BLOCK_SLIVER_PX) break;
    if (turnRect.bottom <= scrollRect.top + MIN_VISIBLE_BLOCK_SLIVER_PX) continue;
    const turnId = turnEl.dataset.turnId;
    if (!turnId) continue;

    const segments = Array.from(
      turnEl.querySelectorAll<HTMLElement>("[data-segment-id]"),
    );
    for (const segmentEl of segments) {
      const segmentId = segmentEl.dataset.segmentId;
      if (!segmentId) continue;
      const blocks = collectSegmentBlocks(segmentEl);
      for (let i = 0; i < blocks.length; i += 1) {
        const blockEl = blocks[i];
        const blockRect = blockEl.getBoundingClientRect();
        if (blockRect.height > 0 && blockRect.bottom > scrollRect.top + 2) {
          return makeAnchorFromElement(
            scrollRect,
            turnId,
            segmentId,
            i,
            blockEl,
          );
        }
      }
    }

    return makeAnchorFromElement(scrollRect, turnId, null, null, turnEl);
  }

  return null;
}

export function computeAnchorScrollDelta(
  scrollEl: HTMLElement,
  resolved: AnchorMatchResult,
  anchor: ReadingAnchor,
): number {
  const scrollRect = scrollEl.getBoundingClientRect();
  const blockRect = resolved.element.getBoundingClientRect();
  const currentOffset = blockRect.top - scrollRect.top;
  if (!resolved.exact && resolved.fallbackKind !== "block") {
    return currentOffset;
  }
  let targetOffset = anchor.offsetPx;
  if (anchor.offsetPx < 0 && blockRect.height > 0) {
    const viewportHeight =
      scrollRect.height > 0 ? scrollRect.height : scrollEl.clientHeight;
    const tallThreshold =
      viewportHeight > 0 ? viewportHeight : FALLBACK_TALL_BLOCK_PX;
    // Preserve exact pixel offset for normal blocks across width reflows when
    // the block still stays visible at the top edge; fall back to proportional
    // offset only for unsplit blocks taller than the viewport or when widening
    // shrinks the block past the saved absolute offset.
    const isTallUnsplitBlock = blockRect.height > tallThreshold;
    const absoluteStillVisible =
      -anchor.offsetPx < blockRect.height - MIN_VISIBLE_BLOCK_SLIVER_PX;
    if (isTallUnsplitBlock || !absoluteStillVisible) {
      targetOffset = -anchor.withinBlockRatio * blockRect.height;
    }
  }
  return currentOffset - targetOffset;
}
