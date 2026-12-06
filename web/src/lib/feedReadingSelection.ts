import {
  collectSegmentBlocks,
  computeTextFingerprint,
  findBlockElement,
  findTurnElement,
  matchesTextFingerprint,
} from "./feedReadingAnchor.js";
import { isUsableFocusTarget, restoreFocusWithoutTooltip } from "./focus.js";
import type {
  FeedFocusTarget,
  SelectionPoint,
  TextSelectionSnapshot,
} from "../stores/readingState.svelte.js";

function computeTextOffsetInContainer(
  container: HTMLElement,
  targetNode: Node,
  targetOffset: number,
): number | null {
  if (!container.contains(targetNode)) return null;
  const walker = document.createTreeWalker(container, NodeFilter.SHOW_TEXT);
  let total = 0;

  if (targetNode.nodeType === Node.TEXT_NODE) {
    let current = walker.nextNode();
    while (current) {
      const textNode = current as Text;
      if (textNode === targetNode) {
        return total + Math.max(0, Math.min(targetOffset, textNode.data.length));
      }
      total += textNode.data.length;
      current = walker.nextNode();
    }
    return null;
  }

  const boundaryChild = targetNode.childNodes[targetOffset] ?? null;
  let current = walker.nextNode();
  while (current) {
    const textNode = current as Text;
    if (boundaryChild) {
      const pos = textNode.compareDocumentPosition(boundaryChild);
      if (pos & Node.DOCUMENT_POSITION_FOLLOWING) {
        total += textNode.data.length;
      } else {
        break;
      }
    } else if (
      targetNode.contains(textNode) ||
      Boolean(
        textNode.compareDocumentPosition(targetNode) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      )
    ) {
      total += textNode.data.length;
    } else {
      break;
    }
    current = walker.nextNode();
  }
  return total;
}

function resolveDomPointFromTextOffset(
  container: HTMLElement,
  targetOffset: number,
): { node: Text; offset: number } | null {
  if (targetOffset < 0) return null;
  const walker = document.createTreeWalker(container, NodeFilter.SHOW_TEXT);
  let consumed = 0;
  let lastText: Text | null = null;
  let current = walker.nextNode();

  while (current) {
    const textNode = current as Text;
    const len = textNode.data.length;
    if (consumed + len >= targetOffset) {
      return { node: textNode, offset: targetOffset - consumed };
    }
    consumed += len;
    lastText = textNode;
    current = walker.nextNode();
  }

  if (lastText && consumed === targetOffset) {
    return { node: lastText, offset: lastText.data.length };
  }
  return null;
}

function resolveSelectionPoint(
  scrollEl: HTMLElement,
  node: Node,
  offset: number,
): SelectionPoint | null {
  const el =
    node.nodeType === Node.ELEMENT_NODE
      ? (node as HTMLElement)
      : node.parentElement;
  if (!el) return null;

  const turnEl = el.closest<HTMLElement>("[data-turn-id]");
  const segmentEl = el.closest<HTMLElement>("[data-segment-id]");
  if (
    !turnEl ||
    !segmentEl ||
    !scrollEl.contains(turnEl) ||
    !turnEl.contains(segmentEl)
  ) {
    return null;
  }
  const turnId = turnEl.dataset.turnId;
  const segmentId = segmentEl.dataset.segmentId;
  if (!turnId || !segmentId) return null;

  const blocks = collectSegmentBlocks(segmentEl);
  let blockIndex = -1;
  let container: HTMLElement = segmentEl;
  for (let i = 0; i < blocks.length; i += 1) {
    if (blocks[i].contains(node)) {
      blockIndex = i;
      container = blocks[i];
      break;
    }
  }

  const textOffset = computeTextOffsetInContainer(container, node, offset);
  if (textOffset === null) return null;

  return { turnId, segmentId, blockIndex, textOffset };
}

export function captureSelectionInFeed(
  scrollEl: HTMLElement,
): TextSelectionSnapshot | null {
  if (typeof window === "undefined") return null;
  const sel = window.getSelection();
  if (!sel || sel.rangeCount === 0 || sel.isCollapsed) return null;

  const range = sel.getRangeAt(0);
  if (
    !scrollEl.contains(range.startContainer) ||
    !scrollEl.contains(range.endContainer)
  ) {
    return null;
  }

  const text = range.toString();
  if (!text) return null;

  const start = resolveSelectionPoint(
    scrollEl,
    range.startContainer,
    range.startOffset,
  );
  const end = resolveSelectionPoint(
    scrollEl,
    range.endContainer,
    range.endOffset,
  );
  if (!start || !end) return null;

  const isForward =
    sel.anchorNode === range.startContainer &&
    sel.anchorOffset === range.startOffset;

  return {
    start,
    end,
    fingerprint: computeTextFingerprint(text),
    direction: isForward ? "forward" : "backward",
  };
}

export type SelectionRestoreResult =
  | "restored"
  | "missing_target"
  | "text_mismatch";

export function restoreSelectionInFeed(
  scrollEl: HTMLElement,
  saved: TextSelectionSnapshot,
): SelectionRestoreResult {
  if (typeof window === "undefined") return "missing_target";
  const sel = window.getSelection();
  if (!sel) return "missing_target";

  const startContainer = findBlockElement(
    scrollEl,
    saved.start.turnId,
    saved.start.segmentId,
    saved.start.blockIndex >= 0 ? saved.start.blockIndex : null,
  );
  const endContainer = findBlockElement(
    scrollEl,
    saved.end.turnId,
    saved.end.segmentId,
    saved.end.blockIndex >= 0 ? saved.end.blockIndex : null,
  );
  if (!startContainer || !endContainer) return "missing_target";

  const startPoint = resolveDomPointFromTextOffset(
    startContainer,
    saved.start.textOffset,
  );
  const endPoint = resolveDomPointFromTextOffset(
    endContainer,
    saved.end.textOffset,
  );
  if (!startPoint || !endPoint) return "text_mismatch";

  const range = document.createRange();
  range.setStart(startPoint.node, startPoint.offset);
  range.setEnd(endPoint.node, endPoint.offset);

  if (!matchesTextFingerprint(range.toString(), saved.fingerprint)) {
    return "text_mismatch";
  }

  if (
    saved.direction === "backward" &&
    typeof sel.setBaseAndExtent === "function"
  ) {
    sel.setBaseAndExtent(
      endPoint.node,
      endPoint.offset,
      startPoint.node,
      startPoint.offset,
    );
  } else {
    sel.removeAllRanges();
    sel.addRange(range);
  }
  return "restored";
}

export function captureFocusTargetInFeed(
  scrollEl: HTMLElement,
  activeEl: Element | null,
): FeedFocusTarget | null {
  if (!(activeEl instanceof HTMLElement) || !scrollEl.contains(activeEl)) {
    return null;
  }
  if (activeEl === scrollEl) {
    return { kind: "feed" };
  }

  const turnEl = activeEl.closest<HTMLElement>("[data-turn-id]");
  const turnId = turnEl?.dataset.turnId;
  if (!turnEl || !turnId) {
    return { kind: "feed" };
  }

  const focusControl = activeEl.closest<HTMLElement>("[data-focus-id]");
  if (
    focusControl &&
    turnEl.contains(focusControl) &&
    focusControl.dataset.focusId
  ) {
    return {
      kind: "control",
      turnId,
      focusId: focusControl.dataset.focusId,
    };
  }

  if (activeEl.tagName === "A") {
    const segmentEl = activeEl.closest<HTMLElement>("[data-segment-id]");
    const segmentId = segmentEl?.dataset.segmentId;
    if (segmentEl && segmentId) {
      const blocks = collectSegmentBlocks(segmentEl);
      const blockIndex = blocks.findIndex((block) => block.contains(activeEl));
      const container = blockIndex >= 0 ? blocks[blockIndex] : segmentEl;
      const links = Array.from(
        container.querySelectorAll<HTMLAnchorElement>("a"),
      );
      const linkIndex = links.indexOf(activeEl as HTMLAnchorElement);
      if (linkIndex >= 0) {
        const rawHref = activeEl.getAttribute("href");
        return {
          kind: "link",
          turnId,
          segmentId,
          blockIndex,
          linkIndex,
          hrefFingerprint:
            rawHref !== null ? computeTextFingerprint(rawHref) : null,
        };
      }
    }
  }

  return { kind: "feed" };
}

export function restoreFocusTargetInFeed(
  scrollEl: HTMLElement,
  target: FeedFocusTarget,
): boolean {
  if (target.kind === "feed") {
    if (isUsableFocusTarget(scrollEl)) {
      restoreFocusWithoutTooltip(scrollEl);
      return document.activeElement === scrollEl;
    }
    return false;
  }

  const turnEl = findTurnElement(scrollEl, target.turnId);
  if (!turnEl) return false;

  if (target.kind === "control") {
    for (const el of turnEl.querySelectorAll<HTMLElement>("[data-focus-id]")) {
      if (el.dataset.focusId === target.focusId && isUsableFocusTarget(el)) {
        restoreFocusWithoutTooltip(el);
        return document.activeElement === el;
      }
    }
    return false;
  }

  const container = findBlockElement(
    scrollEl,
    target.turnId,
    target.segmentId,
    target.blockIndex >= 0 ? target.blockIndex : null,
  );
  if (!container) return false;
  const links = Array.from(container.querySelectorAll<HTMLAnchorElement>("a"));
  const matchesHref = (anchorEl: HTMLAnchorElement): boolean => {
    if (target.hrefFingerprint === null) return true;
    const rawHref = anchorEl.getAttribute("href");
    return (
      rawHref !== null &&
      matchesTextFingerprint(rawHref, target.hrefFingerprint)
    );
  };
  const exact = links[target.linkIndex];
  if (exact && matchesHref(exact) && isUsableFocusTarget(exact)) {
    restoreFocusWithoutTooltip(exact);
    return document.activeElement === exact;
  }
  if (target.hrefFingerprint !== null) {
    const byHref = links.find(
      (a) => matchesHref(a) && isUsableFocusTarget(a),
    );
    if (byHref) {
      restoreFocusWithoutTooltip(byHref);
      return document.activeElement === byHref;
    }
  }
  return false;
}
