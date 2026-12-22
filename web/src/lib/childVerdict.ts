import type { Stream, StreamEvent } from "../gen/client.js";
import { normalizeScopedEvents } from "./deliveryProjection.js";
import { sanitizeSessionPreview } from "./sessionList.js";
import {
  formatActiveActionCaption,
  formatActiveThinkingCaption,
} from "./toolPresentation.js";
import {
  projectStreamTurns,
  type ChildOutcome,
  type XRayMessage,
  type XRayTurn,
} from "./xray.js";

/**
 * Exact case-sensitive verdict prefix rule applied to raw source text BEFORE
 * markdown/display formatting. Matches `**PASS**`, `**FAIL — reason**`, etc.
 * Rejects lowercase `**pass**`, extended words `**PASSING**`, bare `PASS`,
 * and mid-paragraph occurrences.
 */
export const VERDICT_PREFIX_RE = /^\s*\*\*\s*(PASS|FAIL)\b([^*]*)\*\*/;

export type ChildVerdict = "PASS" | "FAIL";

export interface ExtractedVerdict {
  readonly verdict: ChildVerdict;
  readonly detail: string;
  readonly remainder: string;
}

export type ChildOutcomeState =
  | "running"
  | "completed"
  | "failed"
  | "interrupted"
  | "uncertain"
  | "observed"
  | "partial"
  | "unavailable";

export interface ChildOutcomeRecord {
  readonly childStreamId: string;
  readonly seq: number;
  readonly turnId?: string;
  readonly toolCallId: string;
  readonly outcome: ChildOutcome;
}

export interface ChildTurnOutcome {
  readonly turnId: string;
  readonly turnIndex: number;
  readonly state: ChildOutcomeState;
  readonly label: string;
  readonly shortLabel: string;
  readonly reason?: string;
  readonly verdict: ChildVerdict | null;
  readonly verdictDetail?: string;
  readonly fullReport?: string;
  readonly snippet?: string;
  readonly isStale: boolean;
}

export interface ChildRunSummary {
  readonly stream: Stream;
  readonly shortId: string;
  readonly parentStreamId?: string;
  readonly parentLabel?: string;
  readonly turns: readonly XRayTurn[];
  readonly turnOutcomes: readonly ChildTurnOutcome[];
  readonly latestOutcome: ChildTurnOutcome;
  readonly activeActionId?: string;
  readonly activeActionLabel?: string;
  readonly isConfirmedActive: boolean;
}

export interface UnavailableChildSummary {
  readonly requestedStreamId: string;
  readonly shortId: string;
  readonly knownOutcome: ChildOutcomeRecord | null;
  readonly state: ChildOutcomeState;
  readonly label: string;
  readonly reason: string;
  readonly verdict: ChildVerdict | null;
  readonly verdictDetail?: string;
  readonly fullReport?: string;
}

const ADVERSE_REASON_PARTIAL_RE = /\b(partial|incomplete|truncated)\b/i;
const ADVERSE_REASON_UNAVAILABLE_RE =
  /\b(unavailable|not_found|notfound|missing|lost|journal_unavailable)\b/i;
const ADVERSE_REASON_INTERRUPTED_RE =
  /\b(cancel|cancelled|canceled|interrupt|interrupted|shutdown|stopped|aborted|declined)\b/i;
const ADVERSE_REASON_WAITING_RE = /\b(waiting|blocked|pending|paused|timeout)\b/i;
const ADVERSE_REASON_ERROR_RE = /\b(error|failed|fail|crash|panic|denied)\b/i;

export function formatShortStreamId(streamId: string): string {
  const colonIdx = streamId.lastIndexOf(":");
  const tail = colonIdx >= 0 ? streamId.slice(colonIdx + 1) : streamId;
  if (tail.length <= 8) return tail;
  return tail.slice(-8);
}

export function hasAncestorCycle(
  ancestorStreamIds: ReadonlySet<string>,
  candidateStreamId: string,
): boolean {
  return ancestorStreamIds.has(candidateStreamId);
}

export function withAncestorStreamId(
  ancestorStreamIds: ReadonlySet<string> | undefined,
  streamId?: string | null,
): ReadonlySet<string> {
  const next = new Set(ancestorStreamIds ?? []);
  if (streamId) {
    next.add(streamId);
  }
  return next;
}

/**
 * Extracts a `PASS` or `FAIL` verdict strictly from the raw start of a report
 * BEFORE formatting. Strips leading punctuation separators from the detail
 * capture while preserving the remaining report text.
 */
export function extractVerdictFromText(rawText?: string | null): ExtractedVerdict | null {
  if (!rawText) return null;
  const match = VERDICT_PREFIX_RE.exec(rawText);
  if (!match) return null;
  const verdict = match[1] as ChildVerdict;
  const rawDetail = (match[2] ?? "").replace(/^[\s—–\-:·]+/, "").trim();
  const remainder = rawText
    .slice(match[0].length)
    .replace(/^[\s—–\-:·]+/, "")
    .trim();
  return {
    verdict,
    detail: rawDetail,
    remainder,
  };
}

function buildSnippet(rawText?: string | null, verdict?: ExtractedVerdict | null): string | undefined {
  const source = verdict
    ? [verdict.detail, verdict.remainder].filter(Boolean).join(" — ")
    : rawText?.trim();
  if (!source) return undefined;
  const singleLine = sanitizeSessionPreview(source);
  if (!singleLine) return undefined;
  if (singleLine.length <= 180) return singleLine;
  return `${singleLine.slice(0, 179)}…`;
}

function classifyReasonState(reason?: string): ChildOutcomeState | null {
  const trimmed = reason?.trim();
  if (!trimmed) return null;
  if (ADVERSE_REASON_PARTIAL_RE.test(trimmed)) return "partial";
  if (ADVERSE_REASON_UNAVAILABLE_RE.test(trimmed)) return "unavailable";
  if (ADVERSE_REASON_INTERRUPTED_RE.test(trimmed)) return "interrupted";
  if (ADVERSE_REASON_WAITING_RE.test(trimmed)) return "uncertain";
  if (ADVERSE_REASON_ERROR_RE.test(trimmed)) return "failed";
  return null;
}

function stateLabel(state: ChildOutcomeState, isStale: boolean): string {
  switch (state) {
    case "running":
      return isStale ? "Последнее состояние: выполнялся" : "Выполняется";
    case "completed":
      return "Завершено";
    case "failed":
      return "Ошибка исполнения";
    case "interrupted":
      return "Прервано";
    case "uncertain":
      return "Исход не подтверждён";
    case "observed":
      return "Итог";
    case "partial":
      return "Выполнено частично";
    case "unavailable":
      return "История недоступна";
  }
}

export function compactStateLabel(state: ChildOutcomeState, isStale: boolean): string {
  switch (state) {
    case "running":
      return isStale ? "выполнялся" : "в работе";
    case "completed":
      return "готово";
    case "failed":
      return "ошибка";
    case "interrupted":
      return "прервано";
    case "uncertain":
      return "неясно";
    case "observed":
      return "по истории";
    case "partial":
      return "частично";
    case "unavailable":
      return "недоступен";
  }
}

function pickFinalPublicAssistantMessage(turn: XRayTurn): XRayMessage | null {
  if (turn.assistantMessages.length === 0) return null;
  for (let i = turn.assistantMessages.length - 1; i >= 0; i -= 1) {
    const msg = turn.assistantMessages[i];
    if (msg.phase === "final_answer" && msg.text.trim()) {
      return msg;
    }
  }
  for (let i = turn.assistantMessages.length - 1; i >= 0; i -= 1) {
    const msg = turn.assistantMessages[i];
    if (msg.phase !== "commentary" && msg.text.trim()) {
      return msg;
    }
  }
  return null;
}

/**
 * Collects the latest structured `ChildOutcome` reported by parent tool calls
 * for each `childStreamId`.
 */
export function collectChildOutcomes(
  events: readonly StreamEvent[],
  sessionId?: string,
): Map<string, ChildOutcomeRecord> {
  const scoped = normalizeScopedEvents(events, sessionId);
  const byChild = new Map<string, ChildOutcomeRecord>();
  for (const ev of scoped) {
    if (ev.payload.kind !== "tool_call" || !ev.payload.childOutcomes?.length) {
      continue;
    }
    for (const outcome of ev.payload.childOutcomes) {
      if (!outcome.childStreamId) continue;
      byChild.set(outcome.childStreamId, {
        childStreamId: outcome.childStreamId,
        seq: ev.seq,
        turnId: ev.turnId,
        toolCallId: ev.payload.toolCallId,
        outcome,
      });
    }
  }
  return byChild;
}

function earliestTurnSeq(
  turn: XRayTurn,
  turnStartSeqById: ReadonlyMap<string, number>,
): number {
  let minSeq = turn.turnId
    ? (turnStartSeqById.get(turn.turnId) ?? Infinity)
    : Infinity;
  for (const m of turn.userMessages) if (m.seq < minSeq) minSeq = m.seq;
  for (const a of turn.actions) if (a.seq < minSeq) minSeq = a.seq;
  for (const m of turn.assistantMessages) if (m.seq < minSeq) minSeq = m.seq;
  return minSeq;
}

function evaluateOutcome(input: {
  readonly turnId: string;
  readonly turnIndex: number;
  readonly ownerOutcome?: ChildOutcome | null;
  readonly streamStatus?: Stream["status"];
  readonly turnStatus?: XRayTurn["status"];
  readonly outcomeConfidence?: XRayTurn["outcomeConfidence"];
  readonly turnError?: string;
  readonly finalAssistantText?: string;
  readonly isStale: boolean;
}): ChildTurnOutcome {
  const owner = input.ownerOutcome ?? undefined;
  const ownerMessage = owner?.message?.trim() ? owner.message : undefined;
  const assistantText = input.finalAssistantText?.trim()
    ? input.finalAssistantText
    : undefined;
  const fullReport = ownerMessage ?? assistantText;
  const reason = owner?.reason?.trim() || input.turnError?.trim() || undefined;

  // 1. Check structured adverse / incomplete / uncertain states FIRST.
  // Any adverse or uncertain fact ALWAYS takes priority over text (even `**PASS**`).
  const reasonState = classifyReasonState(reason);
  if (reasonState) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: reasonState,
      label: stateLabel(reasonState, input.isStale),
      shortLabel: compactStateLabel(reasonState, input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  if (
    owner?.status === "failed" ||
    input.turnStatus === "failed" ||
    input.streamStatus === "failed"
  ) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "failed",
      label: stateLabel("failed", input.isStale),
      shortLabel: compactStateLabel("failed", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  if (
    owner?.status === "interrupted" ||
    input.turnStatus === "interrupted" ||
    input.streamStatus === "interrupted"
  ) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "interrupted",
      label: stateLabel("interrupted", input.isStale),
      shortLabel: compactStateLabel("interrupted", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  if (input.turnStatus === "uncertain") {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "uncertain",
      label: stateLabel("uncertain", input.isStale),
      shortLabel: compactStateLabel("uncertain", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  const isRunning =
    input.turnStatus === "started" ||
    owner?.status === "running" ||
    (input.turnStatus === undefined && input.streamStatus === "running");
  if (isRunning) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "running",
      label: stateLabel("running", input.isStale),
      shortLabel: compactStateLabel("running", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  // Heuristic external observation without confirmed owner completion cannot
  // produce an authoritative PASS/FAIL verdict.
  const ownerConfirmedCompleted = owner?.status === "completed";
  if (input.outcomeConfidence === "observed" && !ownerConfirmedCompleted) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "observed",
      label: stateLabel("observed", input.isStale),
      shortLabel: compactStateLabel("observed", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  const confirmedCompleted =
    ownerConfirmedCompleted ||
    input.turnStatus === "completed" ||
    input.streamStatus === "completed";

  if (!confirmedCompleted) {
    return {
      turnId: input.turnId,
      turnIndex: input.turnIndex,
      state: "uncertain",
      label: stateLabel("uncertain", input.isStale),
      shortLabel: compactStateLabel("uncertain", input.isStale),
      reason,
      verdict: null,
      fullReport,
      snippet: buildSnippet(fullReport),
      isStale: input.isStale,
    };
  }

  // 2. Confirmed normal completion: apply exact verdict regex to raw source
  // (preferring owner's structured report, then proven final public answer).
  const extracted = extractVerdictFromText(fullReport);
  return {
    turnId: input.turnId,
    turnIndex: input.turnIndex,
    state: "completed",
    label: stateLabel("completed", input.isStale),
    shortLabel: compactStateLabel("completed", input.isStale),
    reason,
    verdict: extracted?.verdict ?? null,
    ...(extracted?.detail ? { verdictDetail: extracted.detail } : {}),
    fullReport,
    snippet: buildSnippet(fullReport, extracted),
    isStale: input.isStale,
  };
}

export function formatStreamActiveActivity(
  stream: Stream,
): { readonly id: string; readonly label: string } | null {
  const act = stream.activeActivity;
  if (!act || !act.id) return null;
  if (act.kind === "thinking") {
    const cap = formatActiveThinkingCaption({
      kind: "thinking",
      id: act.id,
      seq: 0,
      text: act.summary ?? "",
      finished: false,
      createdAt: act.startedAt ?? stream.startedAt,
    });
    const label = cap.detail ? `${cap.verb} ${cap.detail}` : cap.verb;
    return { id: act.id, label };
  }
  const name = act.name?.trim() || "tool";
  const category = act.category ?? "other";
  const summary = act.summary?.trim();
  const cap = formatActiveActionCaption({
    kind: "tool_call",
    id: act.id,
    seq: 0,
    name,
    category,
    status: "running",
    ...(act.startedAt ? { startedAt: act.startedAt } : {}),
    ...(summary ? { summary } : {}),
    outputTruncated: false,
    createdAt: act.startedAt ?? stream.startedAt,
    canonical: {
      kind: "tool_call",
      toolCallId: act.id,
      name,
      category,
      status: "running",
      ...(summary ? { summary } : {}),
    },
  });
  const label = cap.detail ? `${cap.verb} ${cap.detail}` : cap.verb;
  return { id: act.id, label };
}

/**
 * Resolves full run summary, per-turn outcomes, parent distinction, and
 * honest PASS/FAIL verdict for a known subagent stream.
 */
export function resolveChildRunSummary(
  stream: Stream,
  events: readonly StreamEvent[],
  allStreams: readonly Stream[],
  options?: {
    readonly sessionId?: string;
    readonly isStale?: boolean;
    readonly childOutcomes?: ReadonlyMap<string, ChildOutcomeRecord>;
    readonly projectedTurns?: readonly XRayTurn[];
  },
): ChildRunSummary {
  const isStale = Boolean(options?.isStale);
  const scopedEvents = normalizeScopedEvents(events, options?.sessionId);
  const outcomesMap =
    options?.childOutcomes ?? collectChildOutcomes(scopedEvents, options?.sessionId);
  const ownerRecord = outcomesMap.get(stream.id) ?? null;
  const turns =
    options?.projectedTurns ??
    projectStreamTurns(scopedEvents, stream.id, {
      ...(options?.sessionId ? { sessionId: options.sessionId } : {}),
    });

  const turnStartSeqById = new Map<string, number>();
  for (const ev of scopedEvents) {
    if (ev.streamId !== stream.id || !ev.turnId) continue;
    const prev = turnStartSeqById.get(ev.turnId);
    if (prev === undefined || ev.seq < prev) {
      turnStartSeqById.set(ev.turnId, ev.seq);
    }
  }
  const turnStartSeqs = turns.map((turn) =>
    earliestTurnSeq(turn, turnStartSeqById),
  );

  const parentStream = stream.parentStreamId
    ? allStreams.find((s) => s.id === stream.parentStreamId)
    : undefined;
  const parentLabel = parentStream
    ? parentStream.role === "root"
      ? "основной поток"
      : `${parentStream.title || formatShortStreamId(parentStream.id)} (${formatShortStreamId(parentStream.id)})`
    : stream.parentStreamId
      ? formatShortStreamId(stream.parentStreamId)
      : undefined;

  const turnOutcomes: ChildTurnOutcome[] = turns.map((turn, index) => {
    const isLastTurn = index === turns.length - 1;
    // Bind a parent ChildOutcome strictly to the turn active at ownerRecord.seq
    // so an older turn's outcome (e.g. turn-1 PASS) can never override a newer
    // turn's verdict (e.g. turn-2 FAIL) that started after that parent report.
    const startSeq = turnStartSeqs[index];
    const nextStartSeq =
      index + 1 < turnStartSeqs.length ? turnStartSeqs[index + 1] : Infinity;
    const ownerApplies =
      ownerRecord !== null &&
      ownerRecord.seq >= startSeq &&
      ownerRecord.seq < nextStartSeq;
    const finalMsg = pickFinalPublicAssistantMessage(turn);
    const turnError =
      turn.errorMessage || (turn.errorCode ? `Код: ${turn.errorCode}` : undefined);

    return evaluateOutcome({
      turnId: turn.id,
      turnIndex: index,
      ownerOutcome: ownerApplies ? ownerRecord.outcome : null,
      streamStatus: isLastTurn ? stream.status : undefined,
      turnStatus: turn.status,
      outcomeConfidence: turn.outcomeConfidence,
      turnError,
      finalAssistantText: finalMsg?.text,
      isStale,
    });
  });

  const latestOutcome: ChildTurnOutcome =
    turnOutcomes.length > 0
      ? turnOutcomes[turnOutcomes.length - 1]
      : evaluateOutcome({
          turnId: stream.id,
          turnIndex: 0,
          ownerOutcome: ownerRecord?.outcome ?? null,
          streamStatus: stream.status,
          isStale,
        });

  let activeActionId: string | undefined;
  let activeActionLabel: string | undefined;
  if (!isStale && stream.status === "running" && turns.length > 0) {
    const lastTurn = turns[turns.length - 1];
    for (let i = lastTurn.actions.length - 1; i >= 0; i -= 1) {
      const act = lastTurn.actions[i];
      if (act.kind === "tool_call" && act.status === "running") {
        activeActionId = act.id;
        const caption = formatActiveActionCaption(act);
        activeActionLabel = caption.detail
          ? `${caption.verb} ${caption.detail}`
          : caption.verb;
        break;
      }
    }
    if (!activeActionLabel && lastTurn.actions.length > 0) {
      const lastAct = lastTurn.actions[lastTurn.actions.length - 1];
      activeActionId = lastAct.id;
      if (lastAct.kind === "thinking") {
        const cap = formatActiveThinkingCaption(lastAct);
        activeActionLabel = cap.detail ? `${cap.verb} ${cap.detail}` : cap.verb;
      } else {
        const cap = formatActiveActionCaption(lastAct);
        activeActionLabel = cap.detail ? `${cap.verb} ${cap.detail}` : cap.verb;
      }
    }
  }
  if (!isStale && stream.status === "running" && !activeActionLabel) {
    const mirrored = formatStreamActiveActivity(stream);
    if (mirrored) {
      activeActionId = mirrored.id;
      activeActionLabel = mirrored.label;
    }
  }

  return {
    stream,
    shortId: formatShortStreamId(stream.id),
    ...(stream.parentStreamId ? { parentStreamId: stream.parentStreamId } : {}),
    ...(parentLabel ? { parentLabel } : {}),
    turns,
    turnOutcomes,
    latestOutcome,
    ...(activeActionId ? { activeActionId } : {}),
    ...(activeActionLabel ? { activeActionLabel } : {}),
    isConfirmedActive: !isStale && stream.status === "running",
  };
}

/**
 * Builds an honest fallback summary when an explicit subagent stream ID was
 * requested (e.g. from a tool call link) but the stream is missing or
 * unavailable in `streams`. Never substitutes another subagent stream.
 */
export function resolveUnavailableChildSummary(
  requestedStreamId: string,
  events: readonly StreamEvent[],
  sessionId?: string,
  childOutcomes?: ReadonlyMap<string, ChildOutcomeRecord>,
): UnavailableChildSummary {
  const outcomesMap = childOutcomes ?? collectChildOutcomes(events, sessionId);
  const known = outcomesMap.get(requestedStreamId) ?? null;

  if (!known) {
    return {
      requestedStreamId,
      shortId: formatShortStreamId(requestedStreamId),
      knownOutcome: null,
      state: "unavailable",
      label: "История запуска недоступна",
      reason:
        "Запрошенный дочерний поток отсутствует в снимке сессии или его история недоступна.",
      verdict: null,
    };
  }

  const evaluated = evaluateOutcome({
    turnId: known.turnId ?? requestedStreamId,
    turnIndex: 0,
    ownerOutcome: known.outcome,
    isStale: false,
  });

  return {
    requestedStreamId,
    shortId: formatShortStreamId(requestedStreamId),
    knownOutcome: known,
    state: evaluated.state,
    label: evaluated.label,
    reason:
      evaluated.reason ??
      "Полная история этого запуска недоступна; показан последний известный итог от родителя.",
    verdict: evaluated.verdict,
    ...(evaluated.verdictDetail ? { verdictDetail: evaluated.verdictDetail } : {}),
    ...(evaluated.fullReport ? { fullReport: evaluated.fullReport } : {}),
  };
}
