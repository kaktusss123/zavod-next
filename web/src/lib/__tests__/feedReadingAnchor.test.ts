import { afterEach, beforeEach, describe, expect, it } from "vitest";
import {
  captureReadingAnchor,
  computeAnchorScrollDelta,
  computeTextFingerprint,
  findAnchorElement,
  matchesTextFingerprint,
  normalizeBlockText,
} from "../feedReadingAnchor.js";
import {
  captureFocusTargetInFeed,
  captureSelectionInFeed,
  restoreFocusTargetInFeed,
  restoreSelectionInFeed,
} from "../feedReadingSelection.js";
import type { ReadingAnchor } from "../../stores/readingState.svelte.js";

function buildFeedDom(paragraphs: string[]): HTMLDivElement {
  const scrollEl = document.createElement("div");
  const turnEl = document.createElement("article");
  turnEl.dataset.turnId = "turn-1";
  const segmentEl = document.createElement("div");
  segmentEl.dataset.segmentId = "msg-2";
  segmentEl.dataset.segmentKind = "assistant_message";
  const md = document.createElement("div");
  md.className = "markdown-body";
  for (const text of paragraphs) {
    const p = document.createElement("p");
    p.textContent = text;
    md.appendChild(p);
  }
  segmentEl.appendChild(md);
  turnEl.appendChild(segmentEl);
  scrollEl.appendChild(turnEl);
  return scrollEl;
}

function mockRect(top: number, height: number): DOMRect {
  return {
    top,
    bottom: top + height,
    left: 0,
    right: 700,
    width: 700,
    height,
    x: 0,
    y: top,
    toJSON: () => ({}),
  } as DOMRect;
}

function makeAnchor(blockIndex: number, text: string): ReadingAnchor {
  return {
    turnId: "turn-1",
    segmentId: "msg-2",
    blockIndex,
    blockTag: "P",
    blockFingerprint: computeTextFingerprint(normalizeBlockText(text)),
    offsetPx: 0,
    withinBlockRatio: 0,
  };
}

describe("feedReadingAnchor and feedReadingSelection", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    window.getSelection()?.removeAllRanges();
    host.remove();
  });

  it("detects equal-length edits anywhere in long content with a compact fingerprint", () => {
    const prefix = "a".repeat(240);
    const original = `${prefix} point27 ${"b".repeat(240)}`;
    const edited = `${prefix} other27 ${"b".repeat(240)}`;
    expect(original.length).toBe(edited.length);

    const fp = computeTextFingerprint(original);
    expect(fp.hash).toHaveLength(16);
    expect(fp.length).toBe(original.length);
    expect(matchesTextFingerprint(original, fp)).toBe(true);
    expect(matchesTextFingerprint(edited, fp)).toBe(false);
  });

  it("marks equal-length word substitution at the saved index as non-exact while keeping nearest block fallback", () => {
    const originalText = "Paragraph 27 containing token point27 for anchor test.";
    const editedText = "Paragraph 27 containing token other27 for anchor test.";
    const scrollEl = buildFeedDom(["Intro paragraph.", editedText, "Outro."]);
    host.appendChild(scrollEl);

    const resolved = findAnchorElement(scrollEl, makeAnchor(1, originalText));
    expect(resolved).not.toBeNull();
    expect(resolved?.exact).toBe(false);
    expect(resolved?.fallbackKind).toBe("block");
    expect(resolved?.element.textContent).toBe(editedText);
  });

  it("treats streaming suffix growth on the same block as exact, but rejects prefix edits with suffix growth", () => {
    const initial = "Streaming answer starts cleanly here";
    const appended = `${initial} and continues with more details.`;
    const editedAndAppended =
      "Rewritten answer starts cleanly here and continues with more details.";

    const scrollAppended = buildFeedDom([appended]);
    const resAppended = findAnchorElement(scrollAppended, makeAnchor(0, initial));
    expect(resAppended?.exact).toBe(true);
    expect(resAppended?.element.textContent).toBe(appended);

    const scrollEdited = buildFeedDom([editedAndAppended]);
    const resEdited = findAnchorElement(scrollEdited, makeAnchor(0, initial));
    expect(resEdited?.exact).toBe(false);
  });

  it("resolves a uniquely shifted paragraph as exact, but refuses to claim an ambiguous duplicate as exact", () => {
    const target = "Unique paragraph that shifted down by one.";
    const uniqueScroll = buildFeedDom(["Inserted header.", "Other.", target]);
    const uniqueRes = findAnchorElement(uniqueScroll, makeAnchor(1, target));
    expect(uniqueRes?.exact).toBe(true);
    expect(uniqueRes?.element.textContent).toBe(target);

    const repeated = "Repeated boilerplate paragraph.";
    const ambiguousScroll = buildFeedDom([repeated, "Changed slot.", repeated]);
    const ambiguousRes = findAnchorElement(ambiguousScroll, makeAnchor(1, repeated));
    expect(ambiguousRes).not.toBeNull();
    expect(ambiguousRes?.exact).toBe(false);
  });

  it("verifies selection by compact fingerprint without retaining full text and refuses to highlight mutated content", () => {
    const originalText = "Select point27 inside this markdown paragraph.";
    const scrollEl = buildFeedDom([originalText]);
    host.appendChild(scrollEl);

    const p = scrollEl.querySelector("p")!;
    const textNode = p.firstChild as Text;
    const start = textNode.data.indexOf("point27");
    const range = document.createRange();
    range.setStart(textNode, start);
    range.setEnd(textNode, start + "point27".length);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const snapshot = captureSelectionInFeed(scrollEl);
    expect(snapshot).not.toBeNull();
    expect("text" in (snapshot as unknown as Record<string, unknown>)).toBe(false);
    expect(snapshot?.fingerprint.length).toBe("point27".length);

    sel.removeAllRanges();
    expect(restoreSelectionInFeed(scrollEl, snapshot!)).toBe("restored");
    expect(window.getSelection()?.toString()).toBe("point27");

    // Mutate to equal-length text at the exact same offsets -> must reject and not highlight
    sel.removeAllRanges();
    p.textContent = "Select other27 inside this markdown paragraph.";
    expect(restoreSelectionInFeed(scrollEl, snapshot!)).toBe("text_mismatch");
    expect(window.getSelection()?.toString() ?? "").toBe("");
  });

  it("preserves exact negative pixel offset for short paragraphs on width reflow, falls back to proportional when widened past block height or for tall unsplit blocks", () => {
    const scrollEl = buildFeedDom(["Short paragraph for offset test."]);
    host.appendChild(scrollEl);
    const p = scrollEl.querySelector("p")!;

    scrollEl.getBoundingClientRect = () => mockRect(50, 700);

    // 1. Short paragraph grew from 50px to 76px on narrowing; saved offset -12.59px stays exact
    p.getBoundingClientRect = () => mockRect(50 - 12.59, 76);
    const shortAnchor: ReadingAnchor = {
      ...makeAnchor(0, "Short paragraph for offset test."),
      offsetPx: -12.59,
      withinBlockRatio: 12.59 / 50,
    };
    const resolvedExact = {
      element: p,
      exact: true,
      fallbackKind: "block" as const,
    };
    expect(computeAnchorScrollDelta(scrollEl, resolvedExact, shortAnchor)).toBeCloseTo(
      0,
      2,
    );

    // 2. Short paragraph shrank from 90px to 40px on widening; -70px would push it off-screen,
    // so proportional offset (-70/90 * 40 = -31.11px) keeps the block visible.
    p.getBoundingClientRect = () => mockRect(50, 40);
    const shrunkAnchor: ReadingAnchor = {
      ...makeAnchor(0, "Short paragraph for offset test."),
      offsetPx: -70,
      withinBlockRatio: 70 / 90,
    };
    expect(computeAnchorScrollDelta(scrollEl, resolvedExact, shrunkAnchor)).toBeCloseTo(
      (70 / 90) * 40,
      2,
    );

    // 3. Tall unsplit block (> 700px viewport) uses proportional offset across height growth
    p.getBoundingClientRect = () => mockRect(50 - 800, 2000);
    const tallAnchor: ReadingAnchor = {
      ...makeAnchor(0, "Short paragraph for offset test."),
      offsetPx: -800,
      withinBlockRatio: 0.5,
    };
    // Current offset is -800, target proportional offset is -0.5 * 2000 = -1000 -> delta = +200
    expect(computeAnchorScrollDelta(scrollEl, resolvedExact, tallAnchor)).toBeCloseTo(
      200,
      2,
    );
  });

  it("stores a compact href fingerprint instead of the raw URL when capturing and restoring link focus", () => {
    const scrollEl = buildFeedDom(["Links container"]);
    const p = scrollEl.querySelector("p")!;
    const longHref = `https://example.test/path?payload=${"x".repeat(4096)}`;
    const linkA = document.createElement("a");
    linkA.href = "https://example.test/other";
    linkA.textContent = "Other";
    const linkB = document.createElement("a");
    linkB.href = longHref;
    linkB.textContent = "Long target";
    p.append(" ", linkA, " ", linkB);
    host.appendChild(scrollEl);

    linkB.focus();
    const target = captureFocusTargetInFeed(scrollEl, document.activeElement);
    expect(target?.kind).toBe("link");
    expect("href" in (target as unknown as Record<string, unknown>)).toBe(false);
    if (target?.kind === "link") {
      expect(target.hrefFingerprint?.length).toBe(longHref.length);
      expect(target.hrefFingerprint?.hash).toHaveLength(16);
    }

    // Shift linkB to index 0 by removing linkA -> fallback by hrefFingerprint still restores linkB
    linkB.blur();
    linkA.remove();
    expect(restoreFocusTargetInFeed(scrollEl, target!)).toBe(true);
    expect(document.activeElement).toBe(linkB);

    // Mutate href -> must refuse to focus the wrong link
    linkB.blur();
    linkB.href = "https://example.test/different";
    expect(restoreFocusTargetInFeed(scrollEl, target!)).toBe(false);
  });

  it("anchors user_message metadata when text scrolls past the top edge so expanding settings does not shift scroll", () => {
    const scrollEl = buildFeedDom(["Assistant reply below."]);
    const turnEl = scrollEl.querySelector<HTMLElement>("[data-turn-id]")!;
    const assistantSeg = scrollEl.querySelector<HTMLElement>("[data-segment-id]")!;
    const replyP = assistantSeg.querySelector<HTMLElement>("p")!;

    const userSeg = document.createElement("div");
    userSeg.dataset.segmentId = "msg-1";
    userSeg.dataset.segmentKind = "user_message";
    const body = document.createElement("div");
    body.dataset.messageBody = "true";
    body.textContent = "Long user prompt scrolled past the header.";
    const metaRow = document.createElement("div");
    metaRow.className = "zavod-msg-meta";
    metaRow.textContent = "18:40";
    userSeg.append(body, metaRow);
    turnEl.prepend(userSeg);
    host.appendChild(scrollEl);

    scrollEl.getBoundingClientRect = () => mockRect(56, 700);
    turnEl.getBoundingClientRect = () => mockRect(-140, 400);
    userSeg.getBoundingClientRect = () => mockRect(-140, 234);
    assistantSeg.getBoundingClientRect = () => mockRect(110, 120);
    replyP.getBoundingClientRect = () => mockRect(112, 48);

    // Text visible -> index 0 stays on the text body.
    body.getBoundingClientRect = () => mockRect(-140, 210);
    metaRow.getBoundingClientRect = () => mockRect(76, 22);
    expect(captureReadingAnchor(scrollEl, null)).toMatchObject({ segmentId: "msg-1", blockIndex: 0 });

    // Text scrolled above top while .zavod-msg-meta stays visible -> anchors to index 1 (metaRow),
    // so expanding/closing an inline settings panel keeps zero scroll delta.
    body.getBoundingClientRect = () => mockRect(-155, 210);
    metaRow.getBoundingClientRect = () => mockRect(72, 22);
    const metaAnchor = captureReadingAnchor(scrollEl, null)!;
    expect(metaAnchor).toMatchObject({ segmentId: "msg-1", blockIndex: 1 });

    const panel = document.createElement("div");
    panel.textContent = "Сохранённые настройки ввода deepseek/deepseek-v4-pro";
    metaRow.appendChild(panel);
    metaRow.getBoundingClientRect = () => mockRect(72, 300);
    replyP.getBoundingClientRect = () => mockRect(386, 48);
    const openMatch = findAnchorElement(scrollEl, metaAnchor)!;
    expect(openMatch.element).toBe(metaRow);
    expect(computeAnchorScrollDelta(scrollEl, openMatch, metaAnchor)).toBe(0);

    panel.remove();
    metaRow.getBoundingClientRect = () => mockRect(72, 22);
    replyP.getBoundingClientRect = () => mockRect(112, 48);
    const closedMatch = findAnchorElement(scrollEl, metaAnchor)!;
    expect(closedMatch).toMatchObject({ element: metaRow, exact: true });
    expect(computeAnchorScrollDelta(scrollEl, closedMatch, metaAnchor)).toBe(0);

    // Without [data-message-body], the whole segment stays the anchor.
    body.remove();
    userSeg.getBoundingClientRect = () => mockRect(20, 74);
    const segAnchor = captureReadingAnchor(scrollEl, null)!;
    expect(segAnchor).toMatchObject({ segmentId: "msg-1", blockIndex: 0 });
    expect(findAnchorElement(scrollEl, segAnchor)?.element).toBe(userSeg);
  });
});
