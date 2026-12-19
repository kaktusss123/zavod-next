import { computeTextFingerprint } from "./feedReadingAnchor.js";
import type { XRayTurn } from "./xray.js";

export type SessionSearchArea =
  | "user"
  | "assistant"
  | "thinking"
  | "tool_summary"
  | "tool_output";

export interface SessionSearchMatch {
  /** Stable identity across pagination/insertions: turn, segment, action, area, range, and context. */
  readonly key: string;
  readonly turnId: string;
  readonly turnIndex: number;
  readonly segmentId: string;
  readonly groupId: string | null;
  readonly toolId: string | null;
  readonly area: SessionSearchArea;
  readonly matchStart: number;
  readonly matchEnd: number;
  readonly occurrenceInSegment: number;
  readonly snippet: string;
}

export interface SessionSearchOptions {
  readonly includeTools?: boolean;
}

const SNIPPET_RADIUS = 36;
const MARK_ATTR = "data-zavod-search-mark";
const ACTIVE_MARK_ATTR = "data-zavod-search-active";

function buildSnippet(text: string, start: number, end: number): string {
  const from = Math.max(0, start - SNIPPET_RADIUS);
  const to = Math.min(text.length, end + SNIPPET_RADIUS);
  const prefix = from > 0 ? "…" : "";
  const suffix = to < text.length ? "…" : "";
  return `${prefix}${text.slice(from, to).replace(/\s+/g, " ")}${suffix}`;
}

function makeMatchKey(
  turnId: string,
  segmentId: string,
  toolId: string | null,
  area: SessionSearchArea,
  start: number,
  end: number,
  text: string,
): string {
  const ctxFrom = Math.max(0, start - 16);
  const ctxTo = Math.min(text.length, end + 16);
  const fp = computeTextFingerprint(text.slice(ctxFrom, ctxTo));
  return JSON.stringify([turnId, segmentId, toolId ?? "", area, start, end, fp.hash]);
}

function collectLiteralMatches(
  target: SessionSearchMatch[],
  text: string,
  needleLower: string,
  meta: {
    readonly turnId: string;
    readonly turnIndex: number;
    readonly segmentId: string;
    readonly groupId: string | null;
    readonly toolId: string | null;
    readonly area: SessionSearchArea;
  },
): void {
  if (!text || !needleLower) return;
  const hayLower = text.toLowerCase();
  let pos = 0;
  let occurrence = 0;
  while (pos <= hayLower.length - needleLower.length) {
    const found = hayLower.indexOf(needleLower, pos);
    if (found < 0) break;
    const end = found + needleLower.length;
    target.push({
      key: makeMatchKey(
        meta.turnId,
        meta.segmentId,
        meta.toolId,
        meta.area,
        found,
        end,
        text,
      ),
      turnId: meta.turnId,
      turnIndex: meta.turnIndex,
      segmentId: meta.segmentId,
      groupId: meta.groupId,
      toolId: meta.toolId,
      area: meta.area,
      matchStart: found,
      matchEnd: end,
      occurrenceInSegment: occurrence,
      snippet: buildSnippet(text, found, end),
    });
    occurrence += 1;
    pos = found + Math.max(1, needleLower.length);
  }
}

/**
 * Performs literal case-insensitive search over the loaded session turn model
 * (including virtualized turns not currently mounted in the DOM).
 * Only searches display text — never raw secret payloads, invite tokens, or
 * unparsed internal protocol fields.
 */
export function searchSessionTurns(
  turns: readonly XRayTurn[],
  query: string,
  options?: SessionSearchOptions,
): SessionSearchMatch[] {
  const trimmed = query;
  if (!trimmed) return [];
  const needleLower = trimmed.toLowerCase();
  const includeTools = Boolean(options?.includeTools);
  const matches: SessionSearchMatch[] = [];

  for (let turnIndex = 0; turnIndex < turns.length; turnIndex++) {
    const turn = turns[turnIndex]!;
    for (const segment of turn.segments) {
      if (segment.kind === "user_message") {
        if (
          segment.message.origin === "schedule_analysis" ||
          segment.message.origin === "update_resume" ||
          segment.message.origin === "subagent_wake"
        ) {
          continue;
        }
        collectLiteralMatches(matches, segment.message.text, needleLower, {
          turnId: turn.id,
          turnIndex,
          segmentId: segment.id,
          groupId: null,
          toolId: null,
          area: "user",
        });
      } else if (segment.kind === "assistant_message") {
        collectLiteralMatches(matches, segment.message.text, needleLower, {
          turnId: turn.id,
          turnIndex,
          segmentId: segment.id,
          groupId: null,
          toolId: null,
          area: "assistant",
        });
      } else if (segment.kind === "action_group" && includeTools) {
        for (const action of segment.actions) {
          if (action.kind === "thinking") {
            collectLiteralMatches(matches, action.text, needleLower, {
              turnId: turn.id,
              turnIndex,
              segmentId: segment.id,
              groupId: segment.id,
              toolId: action.id,
              area: "thinking",
            });
          } else {
            const summaryText = action.summary
              ? `${action.name} ${action.summary}`
              : action.name;
            collectLiteralMatches(matches, summaryText, needleLower, {
              turnId: turn.id,
              turnIndex,
              segmentId: segment.id,
              groupId: segment.id,
              toolId: action.id,
              area: "tool_summary",
            });
            if (action.output) {
              collectLiteralMatches(matches, action.output, needleLower, {
                turnId: turn.id,
                turnIndex,
                segmentId: segment.id,
                groupId: segment.id,
                toolId: action.id,
                area: "tool_output",
              });
            }
          }
        }
      }
    }
  }

  return matches;
}

/**
 * Reconciles the active match index when loaded turns update (e.g., after
 * history paging or live event insertion above the current match), keeping
 * the exact same match selected even when its ordinal index shifts.
 */
export function reconcileActiveSearchMatch(
  matches: readonly SessionSearchMatch[],
  previousKey: string | null,
  previousIndex: number,
): { readonly index: number; readonly match: SessionSearchMatch | null } {
  if (matches.length === 0) {
    return { index: -1, match: null };
  }
  if (previousKey) {
    const preservedIdx = matches.findIndex((m) => m.key === previousKey);
    if (preservedIdx >= 0) {
      return { index: preservedIdx, match: matches[preservedIdx]! };
    }
  }
  const clamped = Math.max(0, Math.min(previousIndex, matches.length - 1));
  return { index: clamped, match: matches[clamped]! };
}

/**
 * Removes all `<mark data-zavod-search-mark>` wrappers inside `root` and
 * normalizes adjacent text nodes back together without touching other DOM.
 */
export function clearSearchHighlights(root: HTMLElement | null): void {
  if (!root) return;
  const marks = root.querySelectorAll(`mark[${MARK_ATTR}]`);
  if (marks.length === 0) return;
  const parents = new Set<Node>();
  for (const mark of marks) {
    const parent = mark.parentNode;
    if (!parent) continue;
    parents.add(parent);
    while (mark.firstChild) {
      parent.insertBefore(mark.firstChild, mark);
    }
    parent.removeChild(mark);
  }
  for (const parent of parents) {
    parent.normalize();
  }
}

interface TextSlice {
  readonly node: Text;
  readonly start: number;
  readonly end: number;
}

function collectBlockTextNodes(block: Element): { fullText: string; slices: TextSlice[] } {
  const slices: TextSlice[] = [];
  let offset = 0;
  const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT, {
    acceptNode(node) {
      const parent = node.parentElement;
      if (!parent) return NodeFilter.FILTER_REJECT;
      const tag = parent.tagName;
      if (tag === "SCRIPT" || tag === "STYLE" || tag === "TEXTAREA" || tag === "INPUT") {
        return NodeFilter.FILTER_REJECT;
      }
      return node.nodeValue && node.nodeValue.length > 0
        ? NodeFilter.FILTER_ACCEPT
        : NodeFilter.FILTER_SKIP;
    },
  });
  let current = walker.nextNode();
  let fullText = "";
  while (current) {
    const textNode = current as Text;
    const value = textNode.nodeValue ?? "";
    slices.push({ node: textNode, start: offset, end: offset + value.length });
    fullText += value;
    offset += value.length;
    current = walker.nextNode();
  }
  return { fullText, slices };
}

/**
 * Safely wraps literal matches inside a segment DOM element using Text node
 * splitting (never `innerHTML`), supporting matches that cross inline Markdown
 * tags (e.g., `**hel**lo`) while preserving links and code formatting.
 * Returns the active `<mark>` element if found.
 */
export function highlightLiteralMatchesInElement(
  container: HTMLElement,
  query: string,
  activeOccurrence: number | null,
): HTMLElement | null {
  clearSearchHighlights(container);
  if (!query) return null;

  const needleLower = query.toLowerCase();
  const { fullText, slices } = collectBlockTextNodes(container);
  if (!fullText || slices.length === 0) return null;

  const hayLower = fullText.toLowerCase();
  const ranges: Array<{ start: number; end: number; occurrence: number }> = [];
  let pos = 0;
  let occurrence = 0;
  while (pos <= hayLower.length - needleLower.length) {
    const found = hayLower.indexOf(needleLower, pos);
    if (found < 0) break;
    ranges.push({ start: found, end: found + needleLower.length, occurrence });
    occurrence += 1;
    pos = found + Math.max(1, needleLower.length);
  }
  if (ranges.length === 0) return null;

  // Apply replacements from right to left so earlier Text node offsets stay valid.
  let activeEl: HTMLElement | null = null;
  for (let sIdx = slices.length - 1; sIdx >= 0; sIdx--) {
    const slice = slices[sIdx]!;
    const overlapping = ranges.filter(
      (r) => r.end > slice.start && r.start < slice.end,
    );
    if (overlapping.length === 0) continue;

    const workingNode = slice.node;
    for (let rIdx = overlapping.length - 1; rIdx >= 0; rIdx--) {
      const range = overlapping[rIdx]!;
      const localStart = Math.max(0, range.start - slice.start);
      const localEnd = Math.min(
        workingNode.nodeValue?.length ?? 0,
        range.end - slice.start,
      );
      if (localEnd <= localStart) continue;

      const afterNode =
        localEnd < (workingNode.nodeValue?.length ?? 0)
          ? workingNode.splitText(localEnd)
          : null;
      const matchNode =
        localStart > 0 ? workingNode.splitText(localStart) : workingNode;

      const mark = document.createElement("mark");
      mark.setAttribute(MARK_ATTR, "true");
      const isActive = activeOccurrence !== null && range.occurrence === activeOccurrence;
      if (isActive) {
        mark.setAttribute(ACTIVE_MARK_ATTR, "true");
        mark.className = "rounded-xs bg-status-warning px-0.5 text-[#121212]";
        activeEl = mark;
      } else {
        mark.className = "rounded-xs bg-accent/30 px-0.5 text-text-primary";
      }

      const parent = matchNode.parentNode;
      if (parent) {
        parent.insertBefore(mark, matchNode);
        mark.appendChild(matchNode);
      }
      if (localStart === 0 && afterNode) {
        // Nothing left before localStart.
        break;
      }
    }
  }

  return activeEl;
}
