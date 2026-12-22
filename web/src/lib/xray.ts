import type {
  AttachmentRef,
  MessageOrigin,
  Schemas,
  Session,
  Stream,
  StreamEvent,
  ToolCallEventPayload,
} from "../gen/client.js";
import {
  normalizeScopedEvents,
  prepareStreamHistory,
  type DeliveryEvidence,
  type DeliveryState,
  type InputMode,
  type PreparedStreamHistory,
  type ProjectedUserAttempt,
  type XRayDeliveryOutcome,
  type XRayDeliveryProjection,
} from "./deliveryProjection.js";

import { isAddressedQuestionDialog } from "./dialogAnswers.js";
import {
  buildDialogHistoryEntry,
  createDialogSeriesSegment,
  type XRayDialogEntry,
  type XRayDialogSeries,
} from "./dialogHistory.js";
import {
  hasExecutionSettings,
  hasRuntimeSettings,
  selectTurnRuntimeSettings,
  type ExecutionSettings,
  type TurnRuntimeSettingsSnapshot,
} from "./executionSettings.js";
import { nonEmptyString } from "./permissionProtocol.js";

export type {
  DeliveryEvidence,
  DeliveryState,
  ExecutionSettings,
  InputMode,
  MessageOrigin,
  PreparedStreamHistory,
  TurnRuntimeSettingsSnapshot,
  XRayDeliveryOutcome,
  XRayDeliveryProjection,
  XRayDialogEntry,
  XRayDialogSeries,
};

export type ToolCallCategory = Schemas["ToolCallCategory"];
export type ToolCallStatus = Schemas["ToolCallStatus"];
export type TurnStatus = Schemas["TurnStatus"];
export type TurnOutcomeConfidence = Schemas["TurnOutcomeConfidence"];
export type TokenUsage = Schemas["TokenUsage"];
export type MessagePhase = Schemas["MessagePhase"];
export type ChildOutcome = Schemas["ChildOutcome"];
export type PlanEntryStatus = Schemas["PlanEntryStatus"];
export type SecretFileRef = Schemas["SecretFileRef"];

export interface ProjectStreamTurnsOptions {
  readonly sessionId?: string;
  readonly prepared?: PreparedStreamHistory | null;
  readonly skipSyntheticChildLaunches?: boolean;
}

export interface XRayPlanEntry {
  readonly index: number;
  readonly text: string;
  readonly status: PlanEntryStatus;
  readonly stepId?: string;
  readonly toolCallId?: string;
}

export interface XRayPlan {
  readonly streamId: string;
  readonly seq: number;
  readonly updatedAt: string;
  readonly turnId?: string;
  readonly explanation?: string;
  readonly toolCallId?: string;
  readonly entries: readonly XRayPlanEntry[];
  readonly totalCount: number;
  readonly completedCount: number;
  readonly cancelledCount: number;
  readonly closedCount: number;
  readonly inProgressEntry: XRayPlanEntry | null;
  readonly isFromPreviousTurn: boolean;
}

export interface XRayMessage {
  id: string;
  seq: number;
  role: "user" | "assistant";
  text: string;
  origin?: MessageOrigin;
  messageId?: string;
  phase?: MessagePhase;
  createdAt: string;
  attachments: AttachmentRef[];
  secretFiles?: SecretFileRef[];
  inputMode?: InputMode;
  commandId?: string;
  queueMessageId?: string;
  deliveryAttemptId?: string;
  deliveryState?: DeliveryState;
  delivery?: XRayDeliveryProjection;
  savedSettings?: ExecutionSettings;
  streaming: boolean;
}

export interface XRayThinking {
  kind: "thinking";
  id: string;
  seq: number;
  text: string;
  finished: boolean;
  createdAt: string;
}

export interface XRayToolCall {
  kind: "tool_call";
  id: string;
  seq: number;
  streamId?: string;
  turnId?: string;
  name: string;
  category: ToolCallCategory;
  status: ToolCallStatus;
  statusReason?: string;
  startedAt?: string;
  cwd?: string;
  exitCode?: number;
  lineCount?: number;
  summary?: string;
  rawArguments?: string;
  output?: string;
  outputTruncated: boolean;
  outputPruned?: boolean;
  detailsDeferred?: boolean;
  error?: string;
  childStreamId?: string;
  childOutcomes?: ChildOutcome[];
  secretFile?: SecretFileRef;
  createdAt: string;
  canonical: ToolCallEventPayload;
}

export type XRayActionItem = XRayThinking | XRayToolCall;

export interface XRayActionGroup {
  kind: "action_group";
  id: string;
  actions: XRayActionItem[];
  toolCallCount: number;
  thinkingCount: number;
  categories: ToolCallCategory[];
  actionSummary: string;
  hasRunningAction: boolean;
  hasFailedAction: boolean;
}

export interface XRayCompactionSegment {
  kind: "compaction";
  id: string;
  seq: number;
  createdAt: string;
  compactionId?: string;
  running: boolean;
  tokensBefore?: number;
  tokensAfter?: number;
  estimatedTokensAfter?: number;
  summary?: string;
}

export type XRayTurnSegment =
  | {
      kind: "user_message";
      id: string;
      message: XRayMessage;
    }
  | XRayActionGroup
  | XRayDialogSeries
  | XRayCompactionSegment
  | {
      kind: "assistant_message";
      id: string;
      message: XRayMessage;
    };

export interface XRayTurnEventMeta {
  readonly earliestEventAtMs: number | null;
  readonly completedEventAtMs: number | null;
  readonly hasOpenDialog: boolean;
}

export interface XRayTurn {
  id: string;
  turnId?: string;
  firstSeq?: number;
  startedAt: string;
  status?: TurnStatus;
  outcomeConfidence?: TurnOutcomeConfidence;
  deliveryAttemptId?: string;
  deliveryState?: DeliveryState;
  errorCode?: string;
  errorMessage?: string;
  usage?: TokenUsage;
  runtimeSettings?: TurnRuntimeSettingsSnapshot;
  segments: XRayTurnSegment[];
  userMessages: XRayMessage[];
  actions: XRayActionItem[];
  assistantMessages: XRayMessage[];
  toolCallCount: number;
  thinkingCount: number;
  categories: ToolCallCategory[];
  actionSummary: string;
  hasRunningAction: boolean;
  hasFailedAction: boolean;
  eventMeta?: XRayTurnEventMeta;
}

const ZAVOD_CONTROL_TOOL_NAMES = new Set([
  "zavod_list_nodes",
  "zavod_list_sessions",
  "zavod_get_session",
  "zavod_create_session",
  "zavod_send_message",
  "zavod_control_session",
]);

export function normalizeToolName(name: string): string {
  const lower = name.trim().toLowerCase();
  return lower
    .replace(/^mcp__[^_]+__/, "")
    .replace(/^[a-z0-9_-]+[:/]/, "");
}

function isZavodBuiltinToolName(normalizedName: string): boolean {
  return (
    ZAVOD_CONTROL_TOOL_NAMES.has(normalizedName) ||
    normalizedName === "zavod_visualize" ||
    normalizedName.startsWith("zavod_visualize_")
  );
}

function resolveToolCategory(
  name: string,
  payloadCategory: ToolCallCategory | undefined,
  childStreamId: string | undefined,
): ToolCallCategory {
  if (isZavodBuiltinToolName(normalizeToolName(name))) {
    return childStreamId ? "subagent" : "other";
  }
  return payloadCategory ?? inferToolCategory(name);
}

export function inferToolCategory(name: string): ToolCallCategory {
  const lower = normalizeToolName(name);
  if (isZavodBuiltinToolName(lower)) {
    return "other";
  }
  if (
    lower === "update_steps" ||
    lower === "update_plan" ||
    lower === "todo_write" ||
    lower === "todowrite"
  ) {
    return "plan";
  }
  if (lower.includes("subagent") || lower.includes("agent") || lower.includes("task")) {
    return "subagent";
  }
  if (lower.includes("bash") || lower.includes("shell") || lower.includes("exec") || lower.includes("command")) {
    return "bash";
  }
  if (lower.includes("edit") || lower.includes("patch") || lower.includes("replace")) {
    return "edit";
  }
  if (lower.includes("write") || lower.includes("create")) {
    return "write";
  }
  if (lower.includes("read") || lower.includes("view") || lower.includes("cat")) {
    return "read";
  }
  if (lower.includes("web") || lower.includes("fetch") || lower.includes("http") || lower.includes("url")) {
    return "web";
  }
  if (lower.includes("search") || lower.includes("grep") || lower.includes("find") || lower.includes("glob")) {
    return "search";
  }
  return "other";
}

function isTerminalTurnStatus(status?: TurnStatus): boolean {
  return status === "completed" || status === "failed" || status === "interrupted";
}

interface ActionSummaryStats {
  toolCallCount: number;
  thinkingCount: number;
  categories: ToolCallCategory[];
  actionSummary: string;
  hasRunningAction: boolean;
  hasFailedAction: boolean;
}

export function formatRussianStepCount(n: number): string {
  const mod100 = Math.abs(n) % 100;
  const mod10 = mod100 % 10;
  if (mod100 >= 11 && mod100 <= 19) return `${n} шагов`;
  if (mod10 === 1) return `${n} шаг`;
  if (mod10 >= 2 && mod10 <= 4) return `${n} шага`;
  return `${n} шагов`;
}

function formatRussianThinkingCount(n: number): string {
  const mod100 = Math.abs(n) % 100;
  const mod10 = mod100 % 10;
  if (mod100 >= 11 && mod100 <= 19) return `${n} размышлений`;
  if (mod10 === 1) return `${n} размышление`;
  if (mod10 >= 2 && mod10 <= 4) return `${n} размышления`;
  return `${n} размышлений`;
}

function summarizeActions(actions: readonly XRayActionItem[]): ActionSummaryStats {
  const categoryOrder: ToolCallCategory[] = [];
  let toolCalls = 0;
  let thinking = 0;
  let hasRunning = false;
  let hasFailed = false;

  for (const action of actions) {
    if (action.kind === "tool_call") {
      toolCalls += 1;
      if (!categoryOrder.includes(action.category)) {
        categoryOrder.push(action.category);
      }
      if (action.status === "running") {
        hasRunning = true;
      }
      if (action.status === "failed") {
        hasFailed = true;
      }
    } else {
      thinking += 1;
      if (!action.finished) {
        hasRunning = true;
      }
    }
  }

  let actionSummary = "";
  if (toolCalls > 0) {
    const label = formatRussianStepCount(actions.length);
    actionSummary =
      categoryOrder.length > 0 ? `${label} · ${categoryOrder.join(", ")}` : label;
  } else if (thinking > 0) {
    actionSummary = formatRussianThinkingCount(thinking);
  }

  return {
    toolCallCount: toolCalls,
    thinkingCount: thinking,
    categories: categoryOrder,
    actionSummary,
    hasRunningAction: hasRunning,
    hasFailedAction: hasFailed,
  };
}

function closeOpenAssistant(turn: XRayTurn): void {
  const lastSeg = turn.segments[turn.segments.length - 1];
  if (lastSeg && lastSeg.kind === "assistant_message" && lastSeg.message.streaming) {
    lastSeg.message.streaming = false;
  }
}

function closeOpenThinking(turn: XRayTurn): void {
  const lastSeg = turn.segments[turn.segments.length - 1];
  if (!lastSeg || lastSeg.kind !== "action_group") return;
  const lastAction = lastSeg.actions[lastSeg.actions.length - 1];
  if (lastAction && lastAction.kind === "thinking" && !lastAction.finished) {
    lastAction.finished = true;
  }
}

function createActionGroup(id: string, firstAction: XRayActionItem): XRayActionGroup {
  return {
    kind: "action_group",
    id,
    actions: [firstAction],
    toolCallCount: 0,
    thinkingCount: 0,
    categories: [],
    actionSummary: "",
    hasRunningAction: false,
    hasFailedAction: false,
  };
}

export function isTurnActiveInFeed(
  turn: XRayTurn,
  isLastTurn: boolean,
  sessionStatus?: Session["status"],
): boolean {
  if (!isLastTurn) return false;
  if (turn.status === "started") return true;
  if (
    turn.status === "completed" ||
    turn.status === "failed" ||
    turn.status === "interrupted" ||
    turn.status === "uncertain"
  ) {
    return false;
  }
  if (turn.deliveryState === "not_sent" || turn.deliveryState === "uncertain") {
    return false;
  }
  if (
    turn.userMessages.length > 0 &&
    turn.actions.length === 0 &&
    turn.assistantMessages.length === 0 &&
    turn.userMessages[0].delivery?.isProblem
  ) {
    return false;
  }
  return sessionStatus === "running";
}

export type SubagentControlAction = "wait" | "close" | "send" | "resume";

const SUBAGENT_NON_LAUNCH_TOOL_NAMES = new Set([
  "manage_subagents",
  "send_message",
  "define_subagent",
]);

export function classifySubagentControlTool(
  tool: { readonly name: string; readonly category?: ToolCallCategory | string; readonly childStreamId?: string },
): SubagentControlAction | null {
  if (tool.category !== "subagent" && !tool.childStreamId) {
    return null;
  }
  switch (normalizeToolName(tool.name)) {
    case "wait":
    case "waitagent":
    case "wait_agent":
      return "wait";
    case "closeagent":
    case "close_agent":
      return "close";
    case "sendinput":
    case "send_input":
      return "send";
    case "resumeagent":
    case "resume_agent":
      return "resume";
    default:
      return null;
  }
}

export function isSubagentLaunchTool(
  tool: { readonly name: string; readonly category?: ToolCallCategory | string; readonly childStreamId?: string },
): boolean {
  const normalized = normalizeToolName(tool.name);
  if (
    classifySubagentControlTool(tool) !== null ||
    SUBAGENT_NON_LAUNCH_TOOL_NAMES.has(normalized)
  ) {
    return false;
  }
  if (isZavodBuiltinToolName(normalized)) {
    return Boolean(tool.childStreamId);
  }
  return tool.category === "subagent" || Boolean(tool.childStreamId);
}

const EMPTY_LAUNCHES = new Map<number, ToolCallEventPayload>();
const EMPTY_CHILD_BY_TOOL = new Map<string, string>();

// Codex can report a child stream without a matching spawn tool call. Index
// the whole scoped history first so a delayed receipt wins over the fallback.
function childLaunches(events: readonly StreamEvent[], parentId: string) {
  const children = new Map<string, { seq: number; stream: Stream }>();
  for (const { seq, streamId, payload } of events) {
    if (payload.kind === "stream") {
      const { stream } = payload;
      if (
        stream.role === "subagent" && stream.id === streamId &&
        stream.parentStreamId === parentId && stream.parentToolCallId &&
        !children.has(stream.id)
      ) {
        children.set(stream.id, { seq, stream });
      }
    }
  }
  if (children.size === 0) {
    return { launches: EMPTY_LAUNCHES, childByTool: EMPTY_CHILD_BY_TOOL };
  }
  const tools = new Set<string>();
  const linkedChildren = new Set<string>();
  for (const { streamId, payload } of events) {
    if (payload.kind === "tool_call" && streamId === parentId) {
      tools.add(payload.toolCallId);
      if (payload.childStreamId && isSubagentLaunchTool(payload)) {
        linkedChildren.add(payload.childStreamId);
      }
    }
  }

  const launches = new Map<number, ToolCallEventPayload>();
  const childByTool = new Map<string, string>();
  for (const { seq, stream } of children.values()) {
    const toolCallId = stream.parentToolCallId!;
    if (linkedChildren.has(stream.id)) continue;
    if (tools.has(toolCallId)) {
      childByTool.set(toolCallId, stream.id);
      continue;
    }
    // The launch succeeded. The card reads the child's current status separately.
    launches.set(seq, {
      kind: "tool_call",
      toolCallId,
      category: "subagent",
      name: "spawnAgent",
      childStreamId: stream.id,
      summary: stream.title,
      status: "completed",
      startedAt: stream.startedAt,
    });
  }
  return { launches, childByTool };
}

export interface IncrementalTurnsState {
  readonly resetEpoch: number;
  readonly streamId: string;
  readonly sessionId?: string;
  readonly events: readonly StreamEvent[];
  readonly turns: XRayTurn[];
  readonly lastTurnStartIdx: number;
  readonly earlierChildToolCallIds: ReadonlySet<string> | null;
  readonly earlierChildStreamIds: ReadonlySet<string> | null;
}

function eventDeliveryAttemptId(ev: StreamEvent): string | undefined {
  if (ev.payload.kind === "message" || ev.payload.kind === "turn") {
    return ev.payload.deliveryAttemptId;
  }
  return undefined;
}

function isTurnProjectionNoop(ev: StreamEvent): boolean {
  const kind = ev.payload.kind;
  return (
    kind === "session" ||
    kind === "queue" ||
    kind === "context" ||
    kind === "handoff"
  );
}

function noopMayAffectTurnEventMeta(
  ev: StreamEvent,
  streamId: string,
  turns: readonly XRayTurn[],
): boolean {
  if (turns.length === 0 || ev.streamId !== streamId || !ev.turnId || !ev.createdAt) {
    return false;
  }
  const ms = Date.parse(ev.createdAt);
  if (!Number.isFinite(ms)) return false;
  const lastTurn = turns[turns.length - 1];
  if (lastTurn.turnId !== ev.turnId) {
    return true;
  }
  const earliest = lastTurn.eventMeta?.earliestEventAtMs ?? null;
  return earliest === null || ms < earliest;
}

interface SafeTailMeta {
  readonly startIdx: number;
  readonly earlierChildToolCallIds: ReadonlySet<string> | null;
  readonly earlierChildStreamIds: ReadonlySet<string> | null;
}

const UNSAFE_TAIL: SafeTailMeta = {
  startIdx: -1,
  earlierChildToolCallIds: null,
  earlierChildStreamIds: null,
};

function computeSafeTailMeta(
  events: readonly StreamEvent[],
  streamId: string,
  turns: readonly XRayTurn[],
): SafeTailMeta {
  if (turns.length === 0) return UNSAFE_TAIL;
  const lastTurn = turns[turns.length - 1];
  const lastTurnId = lastTurn.turnId;
  if (!lastTurnId) return UNSAFE_TAIL;

  // Collect every deliveryAttemptId and user message seq associated with the last turn.
  const lastTurnAttemptIds = new Set<string>();
  const lastTurnUserMsgSeqs = new Set<number>();
  if (lastTurn.deliveryAttemptId) {
    lastTurnAttemptIds.add(lastTurn.deliveryAttemptId);
  }
  for (const msg of lastTurn.userMessages) {
    lastTurnUserMsgSeqs.add(msg.seq);
    if (msg.deliveryAttemptId) {
      lastTurnAttemptIds.add(msg.deliveryAttemptId);
    }
    if (msg.delivery?.attemptId) {
      lastTurnAttemptIds.add(msg.delivery.attemptId);
    }
  }

  // Locate the earliest event belonging to the last turn.
  let startIdx = -1;
  for (let i = 0; i < events.length; i += 1) {
    const ev = events[i];
    const matchesTurn = ev.turnId === lastTurnId;
    const attemptId = eventDeliveryAttemptId(ev);
    const matchesAttempt =
      attemptId !== undefined && lastTurnAttemptIds.has(attemptId);
    const matchesUserMsgSeq =
      ev.streamId === streamId && lastTurnUserMsgSeqs.has(ev.seq);
    if (matchesTurn || matchesAttempt || matchesUserMsgSeq) {
      startIdx = i;
      break;
    }
  }
  if (startIdx < 0) return UNSAFE_TAIL;

  // Inspect earlier history for cross-turn state that full projectStreamTurns carries into the tail:
  // 1) Earlier child stream launches for `streamId` (only hazardous if a tail tool_call references them).
  // 2) Delivery attempt IDs shared with the tail (same-stream duplicate IDs or cross-stream receipt ambiguity).
  // 3) Addressed-question dialog request IDs reused in the tail (firstSeq & in-place entry updates).
  let earlierChildToolCallIds: Set<string> | null = null;
  let earlierChildStreamIds: Set<string> | null = null;
  const earlierAttemptIds = new Set<string>();
  const earlierDialogRequestIds = new Set<string>();
  for (let i = 0; i < startIdx; i += 1) {
    const ev = events[i];
    if (i > 0 && ev.seq <= events[i - 1].seq) return UNSAFE_TAIL;
    if (ev.payload.kind === "stream") {
      const { stream } = ev.payload;
      if (
        stream.role === "subagent" &&
        stream.id === ev.streamId &&
        stream.parentStreamId === streamId &&
        stream.parentToolCallId
      ) {
        if (!earlierChildToolCallIds) earlierChildToolCallIds = new Set();
        if (!earlierChildStreamIds) earlierChildStreamIds = new Set();
        earlierChildToolCallIds.add(stream.parentToolCallId);
        earlierChildStreamIds.add(stream.id);
      }
    }
    const attemptId = eventDeliveryAttemptId(ev);
    if (attemptId !== undefined) {
      if (lastTurnAttemptIds.has(attemptId)) return UNSAFE_TAIL;
      earlierAttemptIds.add(attemptId);
    }
    if (ev.streamId === streamId && ev.payload.kind === "dialog") {
      earlierDialogRequestIds.add(ev.payload.dialog.requestId);
    }
  }

  // Ensure the tail slice is completely self-contained.
  let sawNonDeltaInlineUser = false;
  for (let i = startIdx; i < events.length; i += 1) {
    const ev = events[i];
    if (i > 0 && ev.seq <= events[i - 1].seq) return UNSAFE_TAIL;
    if (isTurnProjectionNoop(ev)) {
      continue;
    }
    const attemptId = eventDeliveryAttemptId(ev);
    if (attemptId !== undefined && earlierAttemptIds.has(attemptId)) {
      return UNSAFE_TAIL;
    }
    if (ev.streamId !== streamId) {
      // Allow streamless receipts only if they unambiguously belong to this turn's attempt.
      if (
        ev.streamId === "" &&
        ev.payload.kind === "turn" &&
        attemptId !== undefined &&
        lastTurnAttemptIds.has(attemptId)
      ) {
        continue;
      }
      return UNSAFE_TAIL;
    }
    if (ev.turnId && ev.turnId !== lastTurnId) return UNSAFE_TAIL;
    if (ev.payload.kind === "stream") return UNSAFE_TAIL;
    if (
      ev.payload.kind === "tool_call" &&
      ((earlierChildToolCallIds !== null &&
        earlierChildToolCallIds.has(ev.payload.toolCallId)) ||
        (earlierChildStreamIds !== null &&
          ev.payload.childStreamId !== undefined &&
          earlierChildStreamIds.has(ev.payload.childStreamId)))
    ) {
      return UNSAFE_TAIL;
    }
    if (
      ev.payload.kind === "dialog" &&
      earlierDialogRequestIds.has(ev.payload.dialog.requestId)
    ) {
      return UNSAFE_TAIL;
    }
    if (
      ev.payload.kind === "message" &&
      ev.payload.role === "user" &&
      !ev.payload.deliveryAttemptId
    ) {
      if (ev.payload.delta && !sawNonDeltaInlineUser) {
        return UNSAFE_TAIL;
      }
      if (!ev.payload.delta) {
        sawNonDeltaInlineUser = true;
      }
    }
  }
  return {
    startIdx,
    earlierChildToolCallIds,
    earlierChildStreamIds,
  };
}

function isSameXRayMessage(a: XRayMessage, b: XRayMessage): boolean {
  return (
    a.id === b.id &&
    a.seq === b.seq &&
    a.role === b.role &&
    a.text === b.text &&
    a.streaming === b.streaming &&
    a.phase === b.phase &&
    a.origin === b.origin &&
    a.deliveryState === b.deliveryState &&
    a.deliveryAttemptId === b.deliveryAttemptId &&
    a.attachments.length === b.attachments.length &&
    a.delivery?.outcome === b.delivery?.outcome &&
    a.delivery?.receiptState === b.delivery?.receiptState &&
    a.delivery?.firstRegisteredSeq === b.delivery?.firstRegisteredSeq
  );
}

function isSameChildOutcomes(
  a?: readonly ChildOutcome[],
  b?: readonly ChildOutcome[],
): boolean {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i += 1) {
    const oa = a[i]!;
    const ob = b[i]!;
    if (
      oa.childStreamId !== ob.childStreamId ||
      oa.status !== ob.status ||
      oa.reason !== ob.reason ||
      oa.message !== ob.message
    ) {
      return false;
    }
  }
  return true;
}

function isSameXRayAction(a: XRayActionItem, b: XRayActionItem): boolean {
  if (a.kind !== b.kind || a.id !== b.id || a.seq !== b.seq) return false;
  if (a.kind === "thinking" && b.kind === "thinking") {
    return a.finished === b.finished && a.text === b.text;
  }
  if (a.kind === "tool_call" && b.kind === "tool_call") {
    return (
      a.status === b.status &&
      a.name === b.name &&
      a.category === b.category &&
      a.statusReason === b.statusReason &&
      a.startedAt === b.startedAt &&
      a.cwd === b.cwd &&
      a.exitCode === b.exitCode &&
      a.lineCount === b.lineCount &&
      a.summary === b.summary &&
      a.rawArguments === b.rawArguments &&
      a.output === b.output &&
      a.outputTruncated === b.outputTruncated &&
      Boolean(a.outputPruned) === Boolean(b.outputPruned) &&
      Boolean(a.detailsDeferred) === Boolean(b.detailsDeferred) &&
      a.error === b.error &&
      a.childStreamId === b.childStreamId &&
      isSameChildOutcomes(a.childOutcomes, b.childOutcomes) &&
      a.secretFile?.id === b.secretFile?.id
    );
  }
  return false;
}

function isSameTurnSegment(a: XRayTurnSegment, b: XRayTurnSegment): boolean {
  if (a.kind !== b.kind || a.id !== b.id) return false;
  switch (a.kind) {
    case "user_message":
    case "assistant_message":
      return isSameXRayMessage(
        a.message,
        (b as Extract<XRayTurnSegment, { kind: typeof a.kind }>).message,
      );
    case "action_group": {
      const other = b as XRayActionGroup;
      if (
        a.actions.length !== other.actions.length ||
        a.hasRunningAction !== other.hasRunningAction ||
        a.hasFailedAction !== other.hasFailedAction ||
        a.actionSummary !== other.actionSummary
      ) {
        return false;
      }
      for (let i = 0; i < a.actions.length; i += 1) {
        if (!isSameXRayAction(a.actions[i]!, other.actions[i]!)) return false;
      }
      return true;
    }
    case "compaction": {
      const other = b as XRayCompactionSegment;
      return (
        a.running === other.running &&
        a.tokensBefore === other.tokensBefore &&
        a.tokensAfter === other.tokensAfter &&
        a.estimatedTokensAfter === other.estimatedTokensAfter &&
        a.summary === other.summary
      );
    }
    case "dialog_series": {
      const other = b as XRayDialogSeries;
      if (a.entries.length !== other.entries.length) return false;
      for (let i = 0; i < a.entries.length; i += 1) {
        const ea = a.entries[i]!;
        const eb = other.entries[i]!;
        if (ea.requestId !== eb.requestId || ea.state !== eb.state || ea.seq !== eb.seq) {
          return false;
        }
      }
      return true;
    }
  }
}

function reuseUnchangedTurnSegments(prevTurn: XRayTurn, nextTurn: XRayTurn): XRayTurn {
  const limit = Math.min(prevTurn.segments.length, nextTurn.segments.length);
  for (let i = 0; i < limit; i += 1) {
    const prevSeg = prevTurn.segments[i]!;
    const nextSeg = nextTurn.segments[i]!;
    if (isSameTurnSegment(prevSeg, nextSeg)) {
      nextTurn.segments[i] = prevSeg;
    }
  }
  return nextTurn;
}

/**
 * Projects stream turns incrementally when newly appended events only extend
 * the active tail turn on `streamId`. Preserves exact `XRayTurn` object
 * references for all preceding turns so UI virtualizers and cards skip
 * unchanged turns. Falls back to full `projectStreamTurns` on any structural
 * change, cross-turn event, dialog update, delivery receipt, or reset.
 */
export function projectStreamTurnsIncremental(
  prev: IncrementalTurnsState | null,
  events: readonly StreamEvent[],
  streamId: string,
  resetEpoch: number,
  options?: ProjectStreamTurnsOptions,
): IncrementalTurnsState {
  const sessionId = options?.sessionId || undefined;
  const matchesPrevBase =
    prev !== null &&
    prev.resetEpoch === resetEpoch &&
    prev.streamId === streamId &&
    prev.sessionId === sessionId &&
    events.length >= prev.events.length &&
    (prev.events.length === 0 ||
      events[prev.events.length - 1] === prev.events[prev.events.length - 1]);

  if (matchesPrevBase) {
    if (events.length === prev.events.length) {
      return prev;
    }

    let monotonic = true;
    let prevSeq =
      prev.events.length > 0 ? prev.events[prev.events.length - 1].seq : -Infinity;
    let allNoops = true;
    for (let i = prev.events.length; i < events.length; i += 1) {
      const ev = events[i];
      if (ev.seq <= prevSeq) {
        monotonic = false;
        allNoops = false;
        break;
      }
      prevSeq = ev.seq;
      if (sessionId !== undefined && ev.sessionId !== sessionId) {
        continue;
      }
      if (
        !isTurnProjectionNoop(ev) ||
        noopMayAffectTurnEventMeta(ev, streamId, prev.turns)
      ) {
        allNoops = false;
      }
    }
    if (allNoops) {
      return {
        ...prev,
        events,
      };
    }

    if (monotonic && prev.lastTurnStartIdx >= 0 && prev.turns.length > 0) {
      const lastTurn = prev.turns[prev.turns.length - 1];
      const lastTurnId = lastTurn.turnId;
      let canUseTailFastPath = lastTurnId !== undefined;
      if (canUseTailFastPath) {
        for (let i = prev.events.length; i < events.length; i += 1) {
          const ev = events[i];
          if (sessionId !== undefined && ev.sessionId !== sessionId) {
            continue;
          }
          if (isTurnProjectionNoop(ev)) {
            if (ev.streamId === streamId && ev.turnId && ev.turnId !== lastTurnId) {
              canUseTailFastPath = false;
              break;
            }
            continue;
          }
          if (
            ev.streamId !== streamId ||
            ev.turnId !== lastTurnId ||
            ev.payload.kind === "stream" ||
            ev.payload.kind === "dialog" ||
            (ev.payload.kind === "message" && ev.payload.role === "user") ||
            (ev.payload.kind === "turn" && ev.payload.deliveryAttemptId !== undefined) ||
            (ev.payload.kind === "tool_call" &&
              ((prev.earlierChildToolCallIds !== null &&
                prev.earlierChildToolCallIds.has(ev.payload.toolCallId)) ||
                (prev.earlierChildStreamIds !== null &&
                  ev.payload.childStreamId !== undefined &&
                  prev.earlierChildStreamIds.has(ev.payload.childStreamId))))
          ) {
            canUseTailFastPath = false;
            break;
          }
        }
      }

      if (canUseTailFastPath) {
        const tailEvents = events.slice(prev.lastTurnStartIdx);
        const tailTurns = projectStreamTurns(tailEvents, streamId, {
          ...(sessionId !== undefined ? { sessionId } : {}),
          ...(options?.skipSyntheticChildLaunches
            ? { skipSyntheticChildLaunches: true }
            : {}),
        });
        if (tailTurns.length === 1 && tailTurns[0].id === lastTurn.id) {
          const nextTurns = prev.turns.slice(0, -1);
          nextTurns.push(reuseUnchangedTurnSegments(lastTurn, tailTurns[0]));
          return {
            resetEpoch,
            streamId,
            ...(sessionId !== undefined ? { sessionId } : {}),
            events,
            turns: nextTurns,
            lastTurnStartIdx: prev.lastTurnStartIdx,
            earlierChildToolCallIds: prev.earlierChildToolCallIds,
            earlierChildStreamIds: prev.earlierChildStreamIds,
          };
        }
      }
    }
  }

  const turns = projectStreamTurns(events, streamId, options);
  const tailMeta = computeSafeTailMeta(events, streamId, turns);
  return {
    resetEpoch,
    streamId,
    ...(sessionId !== undefined ? { sessionId } : {}),
    events,
    turns,
    lastTurnStartIdx: tailMeta.startIdx,
    earlierChildToolCallIds: tailMeta.earlierChildToolCallIds,
    earlierChildStreamIds: tailMeta.earlierChildStreamIds,
  };
}

export function projectStreamTurns(
  events: readonly StreamEvent[],
  streamId: string,
  options?: ProjectStreamTurnsOptions,
): XRayTurn[] {
  const prepared = options?.prepared;
  const history =
    prepared &&
    prepared.streamId === streamId &&
    prepared.sessionId === options?.sessionId
      ? prepared
      : prepareStreamHistory(events, streamId, options?.sessionId);
  const scopedEvents = history.scopedEvents;
  const deliveries = history.deliveries;

  const turns: XRayTurn[] = [];
  const turnById = new Map<string, XRayTurn>();
  const attemptEntries = new Map<
    string,
    { turn: XRayTurn; msg: XRayMessage; emitted: boolean }
  >();
  const inlineMessagesByInitialSeq = new Map<number, XRayMessage>();
  const pendingSteersByTurn = new WeakMap<XRayTurn, XRayMessage[]>();
  const assistantByMessageIdByTurn = new WeakMap<
    XRayTurn,
    Map<string, XRayMessage>
  >();
  const toolByIdByTurn = new WeakMap<XRayTurn, Map<string, XRayToolCall>>();
  const dialogFirstSeq = new Map<string, number>();
  const dialogEntryById = new Map<
    string,
    { series: XRayDialogSeries; index: number }
  >();
  let currentTurn: XRayTurn | null = null;
  let syntheticCounter = 0;

  const getTurnAssistantMessages = (turn: XRayTurn) => {
    let map = assistantByMessageIdByTurn.get(turn);
    if (!map) {
      map = new Map();
      assistantByMessageIdByTurn.set(turn, map);
    }
    return map;
  };

  const getTurnTools = (turn: XRayTurn) => {
    let map = toolByIdByTurn.get(turn);
    if (!map) {
      map = new Map();
      toolByIdByTurn.set(turn, map);
    }
    return map;
  };

  const createTurn = (
    turnId: string | undefined,
    startedAt: string,
    firstSeq?: number,
    fallbackId?: string,
  ): XRayTurn => {
    const id = turnId ?? fallbackId ?? `synthetic-turn-${++syntheticCounter}`;
    const turn: XRayTurn = {
      id,
      turnId,
      ...(firstSeq !== undefined ? { firstSeq } : {}),
      startedAt,
      segments: [],
      userMessages: [],
      actions: [],
      assistantMessages: [],
      toolCallCount: 0,
      thinkingCount: 0,
      categories: [],
      actionSummary: "",
      hasRunningAction: false,
      hasFailedAction: false,
    };
    turns.push(turn);
    if (turnId) {
      turnById.set(turnId, turn);
    }
    currentTurn = turn;
    return turn;
  };

  const resolveTurn = (
    ev: StreamEvent,
    startNewIfSynthetic = false,
    fallbackTurnId?: string,
  ): XRayTurn => {
    if (ev.turnId) {
      const existing = turnById.get(ev.turnId);
      if (existing) {
        if (existing.firstSeq === undefined || ev.seq < existing.firstSeq) {
          existing.firstSeq = ev.seq;
        }
        currentTurn = existing;
        return existing;
      }
      return createTurn(ev.turnId, ev.createdAt, ev.seq);
    }
    if (!currentTurn || startNewIfSynthetic) {
      return createTurn(undefined, ev.createdAt, ev.seq, fallbackTurnId);
    }
    return currentTurn;
  };

  const hasTurnContent = (): boolean =>
    currentTurn !== null &&
    (currentTurn.userMessages.length > 0 ||
      currentTurn.actions.length > 0 ||
      currentTurn.assistantMessages.length > 0 ||
      currentTurn.segments.length > 0);

  const resolveTurnForAttempt = (
    attempt: ProjectedUserAttempt,
    startNewIfSynthetic: boolean,
  ): XRayTurn => {
    if (attempt.turnId) {
      const existing = turnById.get(attempt.turnId);
      if (existing) {
        if (existing.firstSeq === undefined || attempt.initialSeq < existing.firstSeq) {
          existing.firstSeq = attempt.initialSeq;
        }
        currentTurn = existing;
        return existing;
      }
      return createTurn(attempt.turnId, attempt.createdAt, attempt.initialSeq);
    }
    if (!currentTurn || startNewIfSynthetic) {
      return createTurn(
        undefined,
        attempt.createdAt,
        attempt.initialSeq,
        `attempt-turn-${attempt.attemptId}`,
      );
    }
    return currentTurn;
  };

  const createAttemptMessage = (attempt: ProjectedUserAttempt): XRayMessage => {
    const { delivery } = attempt;
    const savedSettings = hasExecutionSettings(attempt.savedSettings)
      ? attempt.savedSettings
      : undefined;
    return {
      id: attempt.id,
      seq: attempt.initialSeq,
      role: "user",
      text: attempt.text,
      ...(attempt.origin ? { origin: attempt.origin } : {}),
      createdAt: attempt.createdAt,
      attachments: [...attempt.attachments],
      ...(attempt.secretFiles.length > 0
        ? { secretFiles: [...attempt.secretFiles] }
        : {}),
      ...(delivery.inputMode ? { inputMode: delivery.inputMode } : {}),
      ...(delivery.commandId ? { commandId: delivery.commandId } : {}),
      ...(delivery.queueMessageId
        ? { queueMessageId: delivery.queueMessageId }
        : {}),
      deliveryAttemptId: attempt.attemptId,
      ...(delivery.receiptState ? { deliveryState: delivery.receiptState } : {}),
      delivery,
      ...(savedSettings ? { savedSettings } : {}),
      streaming: attempt.streaming,
    };
  };

  const emitAttempt = (entry: {
    turn: XRayTurn;
    msg: XRayMessage;
    emitted: boolean;
  }): void => {
    if (entry.emitted) return;
    closeOpenAssistant(entry.turn);
    closeOpenThinking(entry.turn);
    entry.turn.segments.push({
      kind: "user_message",
      id: entry.msg.id,
      message: entry.msg,
    });
    entry.emitted = true;
  };

  const OPEN_DIALOG_STATES = new Set(["pending", "answering", "uncertain"]);
  const turnEventMetaAcc = new Map<
    string,
    {
      earliestEventAtMs: number | null;
      completedEventAtMs: number | null;
      dialogStates: Record<string, string> | null;
    }
  >();

  const { launches, childByTool } = options?.skipSyntheticChildLaunches
    ? { launches: EMPTY_LAUNCHES, childByTool: EMPTY_CHILD_BY_TOOL }
    : childLaunches(scopedEvents, streamId);
  for (const ev of scopedEvents) {
    if (ev.streamId === streamId && ev.turnId) {
      let acc = turnEventMetaAcc.get(ev.turnId);
      if (!acc) {
        acc = {
          earliestEventAtMs: null,
          completedEventAtMs: null,
          dialogStates: null,
        };
        turnEventMetaAcc.set(ev.turnId, acc);
      }
      if (ev.createdAt) {
        const ms = Date.parse(ev.createdAt);
        if (Number.isFinite(ms)) {
          if (acc.earliestEventAtMs === null || ms < acc.earliestEventAtMs) {
            acc.earliestEventAtMs = ms;
          }
          if (
            ev.payload.kind === "turn" &&
            ev.payload.status === "completed" &&
            !ev.payload.deliveryAttemptId &&
            (acc.completedEventAtMs === null || ms > acc.completedEventAtMs)
          ) {
            acc.completedEventAtMs = ms;
          }
        }
      }
      if (ev.payload.kind === "dialog") {
        if (!acc.dialogStates) {
          acc.dialogStates = Object.create(null) as Record<string, string>;
        }
        acc.dialogStates[ev.payload.dialog.requestId] = ev.payload.dialog.state;
      }
    }

    const launch = ev.payload.kind === "stream" ? launches.get(ev.seq) : undefined;
    if (!launch && ev.streamId !== streamId && !deliveries.registeredAtSeq.has(ev.seq)) {
      continue;
    }

    const payload = launch ?? ev.payload;
    switch (payload.kind) {
      case "message": {
        if (payload.role === "user") {
          if (payload.deliveryAttemptId) {
            const attempt = deliveries.byInitialSeq.get(ev.seq);
            if (!attempt) break;
            const isSteer = attempt.delivery.inputMode === "steer";
            const shouldStartNew = !isSteer && !payload.delta && hasTurnContent();
            const turn = resolveTurnForAttempt(attempt, shouldStartNew);
            const msg = createAttemptMessage(attempt);
            turn.userMessages.push(msg);
            if (!turn.deliveryAttemptId) {
              turn.deliveryAttemptId = attempt.attemptId;
              if (attempt.delivery.receiptState) {
                turn.deliveryState = attempt.delivery.receiptState;
              }
            }
            if (
              !isSteer &&
              turn.turnId &&
              turn.deliveryAttemptId === attempt.attemptId &&
              attempt.receiptRuntimeSettings
            ) {
              turn.runtimeSettings = selectTurnRuntimeSettings(
                turn.runtimeSettings,
                attempt.receiptRuntimeSettings.runtimeSettings,
                false,
                attempt.receiptRuntimeSettings.seq,
              );
            }
            const entry = { turn, msg, emitted: false };
            attemptEntries.set(attempt.key, entry);

            if (!isSteer) {
              emitAttempt(entry);
            } else if (attempt.delivery.firstRegisteredSeq !== undefined) {
              if (attempt.delivery.firstRegisteredSeq <= ev.seq) {
                emitAttempt(entry);
              }
            } else {
              let list = pendingSteersByTurn.get(turn);
              if (!list) {
                list = [];
                pendingSteersByTurn.set(turn, list);
              }
              list.push(msg);
            }
            break;
          }

          // Legacy or child-stream user message without deliveryAttemptId.
          const mergedIntoSeq = deliveries.mergedInlineTargetBySeq.get(ev.seq);
          if (mergedIntoSeq !== undefined) {
            const targetMsg = inlineMessagesByInitialSeq.get(mergedIntoSeq);
            if (targetMsg) {
              targetMsg.text += payload.text;
              targetMsg.streaming = true;
              if (!targetMsg.savedSettings && hasExecutionSettings(payload.savedSettings)) {
                targetMsg.savedSettings = payload.savedSettings;
              }
              if (!targetMsg.origin && payload.origin) {
                targetMsg.origin = payload.origin;
              }
              if (payload.secretFiles?.length) {
                targetMsg.secretFiles = [...payload.secretFiles];
              }
            }
            break;
          }

          const shouldStartNew = !payload.delta && hasTurnContent();
          const turn = resolveTurn(ev, shouldStartNew);
          closeOpenAssistant(turn);
          closeOpenThinking(turn);
          const legacyDelivery = deliveries.inlineByInitialSeq.get(ev.seq);
          const inputMode = legacyDelivery?.inputMode ?? payload.inputMode;
          const commandId = legacyDelivery?.commandId ?? payload.commandId;
          const queueMessageId =
            legacyDelivery?.queueMessageId ?? payload.queueMessageId;
          const deliveryState =
            legacyDelivery?.receiptState ?? payload.deliveryState;
          const savedSettings = hasExecutionSettings(payload.savedSettings)
            ? payload.savedSettings
            : undefined;
          const msg: XRayMessage = {
            id: `msg-${ev.seq}`,
            seq: ev.seq,
            role: "user",
            text: payload.text,
            ...(payload.origin ? { origin: payload.origin } : {}),
            createdAt: ev.createdAt,
            attachments: payload.attachments ? [...payload.attachments] : [],
            ...(payload.secretFiles?.length
              ? { secretFiles: [...payload.secretFiles] }
              : {}),
            ...(inputMode ? { inputMode } : {}),
            ...(commandId ? { commandId } : {}),
            ...(queueMessageId ? { queueMessageId } : {}),
            ...(deliveryState ? { deliveryState } : {}),
            ...(legacyDelivery ? { delivery: legacyDelivery } : {}),
            ...(savedSettings ? { savedSettings } : {}),
            streaming: Boolean(payload.delta),
          };
          inlineMessagesByInitialSeq.set(ev.seq, msg);
          turn.userMessages.push(msg);
          turn.segments.push({
            kind: "user_message",
            id: msg.id,
            message: msg,
          });
        } else {
          const turn = resolveTurn(ev, false);
          closeOpenThinking(turn);
          const messageId = nonEmptyString(payload.messageId);
          const byId = getTurnAssistantMessages(turn);
          const matchedById = messageId ? byId.get(messageId) : undefined;

          if (matchedById) {
            if (payload.delta) {
              matchedById.text += payload.text;
              matchedById.streaming = true;
            } else {
              if (payload.text || !matchedById.text) {
                matchedById.text = payload.text;
              }
              matchedById.streaming = false;
              if (payload.attachments?.length) {
                matchedById.attachments = [...payload.attachments];
              }
            }
            if (payload.phase) {
              matchedById.phase = payload.phase;
            }
            if (payload.deliveryState) {
              matchedById.deliveryState = payload.deliveryState;
            }
            if (payload.deliveryAttemptId) {
              matchedById.deliveryAttemptId = payload.deliveryAttemptId;
            }
            break;
          }

          const lastSeg = turn.segments[turn.segments.length - 1];
          const canMergeAdjacentStreaming =
            !messageId &&
            lastSeg &&
            lastSeg.kind === "assistant_message" &&
            lastSeg.message.streaming &&
            !lastSeg.message.messageId &&
            (!payload.phase ||
              !lastSeg.message.phase ||
              lastSeg.message.phase === payload.phase);

          if (payload.delta) {
            if (canMergeAdjacentStreaming) {
              lastSeg.message.text += payload.text;
              lastSeg.message.streaming = true;
              if (payload.phase) {
                lastSeg.message.phase = payload.phase;
              }
              if (payload.deliveryState) {
                lastSeg.message.deliveryState = payload.deliveryState;
              }
              if (payload.deliveryAttemptId) {
                lastSeg.message.deliveryAttemptId = payload.deliveryAttemptId;
              }
            } else {
              const msg: XRayMessage = {
                id: `msg-${ev.seq}`,
                seq: ev.seq,
                role: "assistant",
                text: payload.text,
                ...(messageId ? { messageId } : {}),
                ...(payload.phase ? { phase: payload.phase } : {}),
                createdAt: ev.createdAt,
                attachments: payload.attachments ? [...payload.attachments] : [],
                deliveryAttemptId: payload.deliveryAttemptId,
                deliveryState: payload.deliveryState,
                streaming: true,
              };
              if (messageId) {
                byId.set(messageId, msg);
              }
              turn.assistantMessages.push(msg);
              turn.segments.push({
                kind: "assistant_message",
                id: msg.id,
                message: msg,
              });
            }
          } else if (canMergeAdjacentStreaming) {
            if (payload.text || !lastSeg.message.text) {
              lastSeg.message.text = payload.text;
            }
            lastSeg.message.streaming = false;
            if (payload.phase) {
              lastSeg.message.phase = payload.phase;
            }
            if (payload.attachments?.length) {
              lastSeg.message.attachments = [...payload.attachments];
            }
            if (payload.deliveryState) {
              lastSeg.message.deliveryState = payload.deliveryState;
            }
            if (payload.deliveryAttemptId) {
              lastSeg.message.deliveryAttemptId = payload.deliveryAttemptId;
            }
          } else if (
            !messageId &&
            lastSeg &&
            lastSeg.kind === "assistant_message" &&
            !lastSeg.message.messageId &&
            payload.text.trim().length > 0 &&
            lastSeg.message.text.trim() === payload.text.trim()
          ) {
            lastSeg.message.text = payload.text;
            lastSeg.message.streaming = false;
            if (payload.phase) {
              lastSeg.message.phase = payload.phase;
            }
            if (payload.attachments?.length) {
              lastSeg.message.attachments = [...payload.attachments];
            }
            if (payload.deliveryState) {
              lastSeg.message.deliveryState = payload.deliveryState;
            }
            if (payload.deliveryAttemptId) {
              lastSeg.message.deliveryAttemptId = payload.deliveryAttemptId;
            }
          } else {
            const msg: XRayMessage = {
              id: `msg-${ev.seq}`,
              seq: ev.seq,
              role: "assistant",
              text: payload.text,
              ...(messageId ? { messageId } : {}),
              ...(payload.phase ? { phase: payload.phase } : {}),
              createdAt: ev.createdAt,
              attachments: payload.attachments ? [...payload.attachments] : [],
              deliveryAttemptId: payload.deliveryAttemptId,
              deliveryState: payload.deliveryState,
              streaming: false,
            };
            if (messageId) {
              byId.set(messageId, msg);
            }
            turn.assistantMessages.push(msg);
            turn.segments.push({
              kind: "assistant_message",
              id: msg.id,
              message: msg,
            });
          }
        }
        break;
      }

      case "thinking": {
        const turn = resolveTurn(ev);
        const lastSeg = turn.segments[turn.segments.length - 1];
        const lastGroupAction =
          lastSeg && lastSeg.kind === "action_group"
            ? lastSeg.actions[lastSeg.actions.length - 1]
            : undefined;
        const canFinishOpenThinking =
          lastGroupAction !== undefined &&
          lastGroupAction.kind === "thinking" &&
          !lastGroupAction.finished;
        const trimmedThinking = payload.text.trim();
        if (
          !canFinishOpenThinking &&
          payload.finished &&
          !payload.delta &&
          trimmedThinking.length > 0 &&
          turn.actions.some(
            (act) =>
              act.kind === "thinking" &&
              act.finished &&
              act.text.trim() === trimmedThinking,
          )
        ) {
          break;
        }
        closeOpenAssistant(turn);
        if (canFinishOpenThinking) {
          if (payload.delta) {
            lastGroupAction.text += payload.text;
          } else if (payload.text) {
            lastGroupAction.text = payload.text;
          }
          if (payload.finished) {
            lastGroupAction.finished = true;
          }
        } else {
          const thinkingItem: XRayThinking = {
            kind: "thinking",
            id: `think-${ev.seq}`,
            seq: ev.seq,
            text: payload.text,
            finished: Boolean(payload.finished),
            createdAt: ev.createdAt,
          };
          turn.actions.push(thinkingItem);
          if (lastSeg && lastSeg.kind === "action_group") {
            lastSeg.actions.push(thinkingItem);
          } else {
            turn.segments.push(createActionGroup(`grp-${ev.seq}`, thinkingItem));
          }
        }
        break;
      }

      case "tool_call": {
        // A lifecycle event belongs to the child, never use its turn ID for the parent.
        const turn = resolveTurn(launch ? { ...ev, turnId: undefined } : ev);
        const turnTools = getTurnTools(turn);
        const existing = turnTools.get(payload.toolCallId);
        const linkedChildStreamId =
          payload.childStreamId ?? childByTool.get(payload.toolCallId);
        const category = resolveToolCategory(
          payload.name,
          payload.category,
          linkedChildStreamId ?? existing?.childStreamId,
        );

        if (existing) {
          const tool = existing;
          tool.name = payload.name || tool.name;
          if (payload.childStreamId !== undefined) {
            tool.childStreamId = payload.childStreamId;
          } else if (linkedChildStreamId && !tool.childStreamId) {
            tool.childStreamId = linkedChildStreamId;
          }
          tool.category = resolveToolCategory(
            tool.name,
            payload.category ?? tool.category,
            tool.childStreamId,
          );
          tool.status = payload.status;
          if (payload.statusReason !== undefined) {
            tool.statusReason = payload.statusReason;
          }
          if (payload.startedAt !== undefined) {
            tool.startedAt = payload.startedAt;
          }
          if (payload.cwd !== undefined) tool.cwd = payload.cwd;
          if (payload.exitCode !== undefined) tool.exitCode = payload.exitCode;
          if (payload.lineCount !== undefined) tool.lineCount = payload.lineCount;
          if (payload.summary !== undefined) tool.summary = payload.summary;
          if (payload.rawArguments !== undefined) tool.rawArguments = payload.rawArguments;
          if (payload.output !== undefined) tool.output = payload.output;
          if (payload.outputTruncated !== undefined) {
            tool.outputTruncated = payload.outputTruncated;
          }
          if (payload.detailsDeferred !== undefined) {
            tool.detailsDeferred = payload.detailsDeferred;
          }
          if (payload.error !== undefined) tool.error = payload.error;
          if (payload.childStreamId !== undefined) {
            tool.childStreamId = payload.childStreamId;
          }
          if (payload.childOutcomes !== undefined) {
            tool.childOutcomes = [...payload.childOutcomes];
          }
          if (payload.secretFile !== undefined) {
            tool.secretFile = payload.secretFile;
          }
          tool.canonical = {
            ...tool.canonical,
            ...payload,
            ...(tool.startedAt !== undefined ? { startedAt: tool.startedAt } : {}),
            ...(tool.secretFile !== undefined ? { secretFile: tool.secretFile } : {}),
            category: tool.category,
          };
        } else {
          closeOpenAssistant(turn);
          closeOpenThinking(turn);
          const toolItem: XRayToolCall = {
            kind: "tool_call",
            id: payload.toolCallId,
            seq: ev.seq,
            streamId: ev.streamId,
            turnId: ev.turnId ?? "",
            name: payload.name,
            category,
            status: payload.status,
            statusReason: payload.statusReason,
            startedAt: payload.startedAt,
            cwd: payload.cwd,
            exitCode: payload.exitCode,
            lineCount: payload.lineCount,
            summary: payload.summary,
            rawArguments: payload.rawArguments,
            output: payload.output,
            outputTruncated: Boolean(payload.outputTruncated),
            ...(payload.detailsDeferred ? { detailsDeferred: true } : {}),
            error: payload.error,
            childStreamId: payload.childStreamId ?? childByTool.get(payload.toolCallId),
            ...(payload.childOutcomes
              ? { childOutcomes: [...payload.childOutcomes] }
              : {}),
            ...(payload.secretFile ? { secretFile: payload.secretFile } : {}),
            createdAt: ev.createdAt,
            canonical: { ...payload, category },
          };
          turnTools.set(payload.toolCallId, toolItem);
          turn.actions.push(toolItem);
          const lastSeg = turn.segments[turn.segments.length - 1];
          if (lastSeg && lastSeg.kind === "action_group") {
            lastSeg.actions.push(toolItem);
          } else {
            turn.segments.push(createActionGroup(`grp-${ev.seq}`, toolItem));
          }
        }
        break;
      }

      case "turn": {
        if (payload.deliveryAttemptId) {
          const toRegister = deliveries.registeredAtSeq.get(ev.seq);
          if (toRegister) {
            for (const attempt of toRegister) {
              const entry = attemptEntries.get(attempt.key);
              if (entry) {
                emitAttempt(entry);
              }
            }
          }
          // Delivery receipt/evidence events never finalize or overwrite the main turn status.
          break;
        }

        const turn = resolveTurn(ev);
        if (ev.turnId && !turn.turnId) {
          turn.turnId = ev.turnId;
          turn.id = ev.turnId;
          turnById.set(ev.turnId, turn);
        }
        if (
          !(payload.status === "started" && isTerminalTurnStatus(turn.status))
        ) {
          turn.status = payload.status;
          if (payload.status !== "started") {
            turn.segments = turn.segments.filter((seg) => seg.kind !== "compaction" || !seg.running);
          }
          if (payload.outcomeConfidence !== undefined) {
            turn.outcomeConfidence = payload.outcomeConfidence;
          } else if (payload.status === "started") {
            delete turn.outcomeConfidence;
          }
        }
        if (payload.errorCode !== undefined) {
          turn.errorCode = payload.errorCode;
        }
        if (payload.errorMessage !== undefined) {
          turn.errorMessage = payload.errorMessage;
        }
        if (payload.usage !== undefined) {
          turn.usage = payload.usage;
        }
        const evTurnId = nonEmptyString(ev.turnId);
        if (payload.runtimeSettings && evTurnId !== null && turn.turnId === evTurnId) {
          turn.runtimeSettings = selectTurnRuntimeSettings(
            turn.runtimeSettings,
            payload.runtimeSettings,
            isTerminalTurnStatus(payload.status),
            ev.seq,
          );
        }
        if (payload.status !== "started") {
          for (const msg of turn.assistantMessages) {
            msg.streaming = false;
          }
          for (const act of turn.actions) {
            if (act.kind === "thinking") {
              act.finished = true;
            }
          }
        }
        break;
      }

      case "dialog": {
        const dialog = payload.dialog;
        if (isAddressedQuestionDialog(dialog)) {
          const firstSeq = dialogFirstSeq.get(dialog.requestId) ?? ev.seq;
          if (!dialogFirstSeq.has(dialog.requestId)) {
            dialogFirstSeq.set(dialog.requestId, ev.seq);
          }
          if (dialog.state === "pending") {
            break;
          }
          const entry = buildDialogHistoryEntry(dialog, ev.seq, {
            commandId: payload.commandId,
            deliveryAttemptId: payload.deliveryAttemptId,
            firstSeq,
          });
          const existing = dialogEntryById.get(dialog.requestId);
          if (existing) {
            existing.series.entries[existing.index] = entry;
            break;
          }
          const turn = resolveTurn(ev);
          closeOpenAssistant(turn);
          closeOpenThinking(turn);
          const lastSeg = turn.segments[turn.segments.length - 1];
          if (lastSeg && lastSeg.kind === "dialog_series") {
            const nextIndex = lastSeg.entries.length;
            lastSeg.entries.push(entry);
            dialogEntryById.set(dialog.requestId, {
              series: lastSeg,
              index: nextIndex,
            });
          } else {
            const series = createDialogSeriesSegment(`dlg-${ev.seq}`, entry);
            turn.segments.push(series);
            dialogEntryById.set(dialog.requestId, { series, index: 0 });
          }
        }
        break;
      }

      case "compaction": {
        const turn = resolveTurn(ev);
        const { compactionId, phase, tokensBefore, tokensAfter, estimatedTokensAfter, summary } = payload;
        const existing = turn.segments.find(
          (seg): seg is XRayCompactionSegment =>
            seg.kind === "compaction" &&
            (compactionId ? seg.compactionId === compactionId : seg.running),
        );
        if (phase === "cancelled") {
          if (existing?.running) turn.segments.splice(turn.segments.indexOf(existing), 1);
          break;
        }
        closeOpenAssistant(turn);
        closeOpenThinking(turn);
        const last = turn.segments[turn.segments.length - 1];
        // Older Codex histories can contain a bare marker followed by its details.
        const legacy = !phase && !compactionId && last?.kind === "compaction" &&
          !last.compactionId && last.tokensBefore === undefined &&
          last.tokensAfter === undefined && last.estimatedTokensAfter === undefined && !last.summary &&
          (tokensBefore !== undefined || tokensAfter !== undefined || summary)
            ? last : undefined;
        let segment = existing ?? legacy;
        if (!segment) {
          segment = {
            kind: "compaction",
            id: `cmp-${ev.seq}`,
            seq: ev.seq,
            createdAt: ev.createdAt,
            compactionId,
            running: phase === "started",
          };
          turn.segments.push(segment);
        }
        if (phase !== "started") segment.running = false;
        if (tokensBefore !== undefined) segment.tokensBefore = tokensBefore;
        if (tokensAfter !== undefined) segment.tokensAfter = tokensAfter;
        if (estimatedTokensAfter !== undefined) segment.estimatedTokensAfter = estimatedTokensAfter;
        if (summary) segment.summary = summary;
        break;
      }

      case "plan":
      case "context":
      case "stream":
      case "queue":
      case "session":
      case "handoff":
        // Plan/context/handoff events are projected via dedicated projections; state events are folded by SessionStore.
        break;
    }
  }

  for (const turn of turns) {
    const pendingSteers = pendingSteersByTurn.get(turn);
    if (pendingSteers) {
      const terminal =
        turn.status === "completed" ||
        turn.status === "failed" ||
        turn.status === "interrupted" ||
        turn.status === "uncertain";
      for (const msg of pendingSteers) {
        const seg = {
          kind: "user_message" as const,
          id: msg.id,
          message: msg,
        };
        if (terminal) {
          const insertIdx = turn.segments.findIndex((existing) => {
            const existingSeq =
              existing.kind === "user_message" ||
              existing.kind === "assistant_message"
                ? existing.message.seq
                : existing.kind === "action_group"
                  ? existing.actions[0]?.seq
                  : existing.kind === "compaction"
                    ? existing.seq
                    : existing.entries[0]?.seq;
            return existingSeq !== undefined && existingSeq > msg.seq;
          });
          if (insertIdx >= 0) {
            turn.segments.splice(insertIdx, 0, seg);
            continue;
          }
        }
        turn.segments.push(seg);
      }
    }

    if (turn.runtimeSettings && !hasRuntimeSettings(turn.runtimeSettings.settings)) {
      delete turn.runtimeSettings;
    }

    Object.assign(turn, summarizeActions(turn.actions));
    for (const segment of turn.segments) {
      if (segment.kind === "action_group") {
        Object.assign(segment, summarizeActions(segment.actions));
      }
    }

    const metaAcc = turn.turnId ? turnEventMetaAcc.get(turn.turnId) : undefined;
    if (metaAcc) {
      let hasOpenDialog = false;
      if (metaAcc.dialogStates) {
        for (const state of Object.values(metaAcc.dialogStates)) {
          if (OPEN_DIALOG_STATES.has(state)) {
            hasOpenDialog = true;
            break;
          }
        }
      }
      turn.eventMeta = {
        earliestEventAtMs: metaAcc.earliestEventAtMs,
        completedEventAtMs: metaAcc.completedEventAtMs,
        hasOpenDialog,
      };
    } else {
      turn.eventMeta = {
        earliestEventAtMs: null,
        completedEventAtMs: null,
        hasOpenDialog: false,
      };
    }
  }

  return turns;
}

const SHELL_WRAPPER_RE =
  /^(?:\/usr\/bin\/|\/bin\/)?(?:zsh|bash|sh)\s+-(?:l?c|cl)\s+([\s\S]+)$/;
const LEADING_EXPORT_RE = /^export\s+[A-Za-z_][A-Za-z0-9_]*=/;

function unwrapOuterQuotes(raw: string): string {
  if (raw.length < 2) return raw;
  const first = raw[0];
  const last = raw[raw.length - 1];
  const isFirstQuote = first === "'" || first === '"';
  const isLastQuote = last === "'" || last === '"';
  if (!isFirstQuote || !isLastQuote) return raw;

  if (first === "'" && last === "'") {
    if (raw.indexOf("'", 1) === raw.length - 1) {
      return raw.slice(1, -1);
    }
    if (LEADING_EXPORT_RE.test(raw.slice(1).trimStart())) {
      return raw.slice(1, -1);
    }
    return raw;
  }

  if (first === '"' && last === '"') {
    let hasUnescapedInnerDoubleQuote = false;
    for (let i = 1; i < raw.length - 1; i += 1) {
      if (raw[i] === "\\") {
        i += 1;
        continue;
      }
      if (raw[i] === '"') {
        hasUnescapedInnerDoubleQuote = true;
        break;
      }
    }
    if (!hasUnescapedInnerDoubleQuote) {
      return raw.slice(1, -1).replace(/\\"/g, '"');
    }
    if (LEADING_EXPORT_RE.test(raw.slice(1).trimStart())) {
      return raw.slice(1, -1);
    }
    return raw;
  }

  // Mixed outer quotes (e.g. leading `"` + trailing `'` or vice-versa) produced
  // by shell-quoting artifacts when formatting `-lc` arguments.
  return raw.slice(1, -1);
}

function stripLeadingExports(command: string): string {
  const original = command.trim();
  let remaining = original;

  while (LEADING_EXPORT_RE.test(remaining)) {
    let quote: "'" | '"' | null = null;
    let sepEnd = -1;

    for (let i = 0; i < remaining.length; i += 1) {
      const ch = remaining[i];
      if (quote === "'") {
        if (ch === "'") quote = null;
        continue;
      }
      if (quote === '"') {
        if (ch === "\\") {
          i += 1;
          continue;
        }
        if (ch === '"') quote = null;
        continue;
      }
      if (ch === "\\") {
        i += 1;
        continue;
      }
      if (ch === "'" || ch === '"') {
        quote = ch;
        continue;
      }
      if (ch === ";" || ch === "\n" || ch === "\r") {
        sepEnd = i + 1;
        break;
      }
      if (ch === "&" && remaining[i + 1] === "&") {
        sepEnd = i + 2;
        break;
      }
      if (ch === "|") {
        return original;
      }
    }

    if (sepEnd < 0) {
      // Pure export-only command (no command follows).
      return original;
    }

    const after = remaining.slice(sepEnd).trim();
    if (!after) {
      return original;
    }
    remaining = after;
  }

  return remaining;
}

/**
 * Projects the latest structured plan for a single stream from `plan` events.
 * - Full replacement semantics per event in seq order.
 * - Explicit empty `entries: []` clears any prior plan and returns `null`.
 * - Never infers step status from markdown text (e.g. strikethrough).
 * - Closed count includes both `completed` and `cancelled`.
 */
export function projectStreamPlan(
  events: readonly StreamEvent[],
  streamId: string,
  options?: ProjectStreamTurnsOptions,
): XRayPlan | null {
  if (!streamId) return null;
  const prepared = options?.prepared;
  const scopedEvents =
    prepared && prepared.sessionId === options?.sessionId
      ? prepared.scopedEvents
      : normalizeScopedEvents(events, options?.sessionId);

  let latestTurnId: string | undefined;
  let latestPlanEvent: {
    readonly seq: number;
    readonly updatedAt: string;
    readonly turnId?: string;
    readonly payload: Extract<StreamEvent["payload"], { kind: "plan" }>;
  } | null = null;

  for (const ev of scopedEvents) {
    if (ev.streamId !== streamId) continue;

    const evTurnId = nonEmptyString(ev.turnId) ?? undefined;
    const isReceiptTurn =
      ev.payload.kind === "turn" &&
      (ev.payload.deliveryAttemptId !== undefined ||
        ev.payload.deliveryState !== undefined ||
        ev.payload.deliveryEvidence !== undefined);
    if (evTurnId && !isReceiptTurn) {
      latestTurnId = evTurnId;
    }

    if (ev.payload.kind !== "plan") continue;
    if (ev.payload.entries.length === 0) {
      latestPlanEvent = null;
      continue;
    }
    latestPlanEvent = {
      seq: ev.seq,
      updatedAt: ev.createdAt,
      turnId: evTurnId,
      payload: ev.payload,
    };
  }

  if (!latestPlanEvent) return null;

  const entries: XRayPlanEntry[] = latestPlanEvent.payload.entries.map(
    (entry, index) => ({
      index,
      text: entry.text,
      status: entry.status,
      ...(entry.stepId ? { stepId: entry.stepId } : {}),
      ...(entry.toolCallId ? { toolCallId: entry.toolCallId } : {}),
    }),
  );

  let completedCount = 0;
  let cancelledCount = 0;
  let inProgressEntry: XRayPlanEntry | null = null;
  for (const entry of entries) {
    if (entry.status === "completed") {
      completedCount += 1;
    } else if (entry.status === "cancelled") {
      cancelledCount += 1;
    } else if (entry.status === "in_progress" && inProgressEntry === null) {
      inProgressEntry = entry;
    }
  }

  const isFromPreviousTurn = Boolean(
    latestPlanEvent.turnId &&
      latestTurnId &&
      latestPlanEvent.turnId !== latestTurnId,
  );

  return {
    streamId,
    seq: latestPlanEvent.seq,
    updatedAt: latestPlanEvent.updatedAt,
    ...(latestPlanEvent.turnId ? { turnId: latestPlanEvent.turnId } : {}),
    ...(latestPlanEvent.payload.explanation
      ? { explanation: latestPlanEvent.payload.explanation }
      : {}),
    ...(latestPlanEvent.payload.toolCallId
      ? { toolCallId: latestPlanEvent.payload.toolCallId }
      : {}),
    entries,
    totalCount: entries.length,
    completedCount,
    cancelledCount,
    closedCount: completedCount + cancelledCount,
    inProgressEntry,
    isFromPreviousTurn,
  };
}

const URL_CREDENTIALS_RE = /([a-z][a-z0-9+.-]*:\/\/)([^/\s@:]+:[^/\s@]+)(@)/gi;
const QUERY_SECRET_RE =
  /([?&](?:access_token|api_key|apikey|token|secret|password|passwd|auth|key|signature|sig|jwt)=)([^&\s'"]+)/gi;
const AUTH_SCHEME_RE = /\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}/gi;
const ENV_SECRET_ASSIGN_RE =
  /\b((?:[A-Za-z_][A-Za-z0-9_]*)?(?:TOKEN|SECRET|PASSWORD|PASSWD|API_?KEY|PRIVATE_KEY|CREDENTIAL|AUTH|COOKIE|BEARER)[A-Za-z0-9_]*)=("[^"]*"|'[^']*'|[^\s;&|]+)/gi;
const CLI_SECRET_FLAG_RE =
  /(--(?:token|api-key|apikey|password|passwd|secret|access-token|auth-token|bearer))(\s+|=)("[^"]*"|'[^']*'|[^\s;&|]+)/gi;
const KNOWN_SECRET_TOKEN_RE =
  /\b(?:sk-[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[baprs]-[A-Za-z0-9-]{16,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})\b/g;

export function redactSecretsInSummary(text: string): string {
  return text
    .replace(URL_CREDENTIALS_RE, "$1[REDACTED]$3")
    .replace(QUERY_SECRET_RE, "$1[REDACTED]")
    .replace(AUTH_SCHEME_RE, "$1 [REDACTED]")
    .replace(ENV_SECRET_ASSIGN_RE, "$1=[REDACTED]")
    .replace(CLI_SECRET_FLAG_RE, "$1$2[REDACTED]")
    .replace(KNOWN_SECRET_TOKEN_RE, "[REDACTED]");
}

function collapseSummaryWhitespace(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

export function formatToolSummary(
  tool: Pick<XRayToolCall, "category" | "name" | "summary">,
): string {
  const raw = tool.summary?.trim();
  if (!raw) return tool.name;
  if (tool.category !== "bash") {
    return collapseSummaryWhitespace(redactSecretsInSummary(raw));
  }

  const match = SHELL_WRAPPER_RE.exec(raw);
  if (!match) {
    const cleaned = stripLeadingExports(raw) || raw;
    return collapseSummaryWhitespace(redactSecretsInSummary(cleaned));
  }

  const unwrapped = unwrapOuterQuotes(match[1].trim()).trim();
  if (!unwrapped) {
    return collapseSummaryWhitespace(redactSecretsInSummary(raw));
  }

  const cleaned = stripLeadingExports(unwrapped) || unwrapped;
  return collapseSummaryWhitespace(redactSecretsInSummary(cleaned));
}

export function formatJsonSafe(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
}

export function formatRawArguments(raw?: string): string {
  if (!raw) return "";
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    return raw;
  }
}
