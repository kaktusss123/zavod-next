import type {
  AttachmentRef,
  Schemas,
  StreamEvent,
  ToolCallEventPayload,
} from "../gen/client.js";

export type ToolCallCategory = Schemas["ToolCallCategory"];
export type ToolCallStatus = Schemas["ToolCallStatus"];
export type TurnStatus = Schemas["TurnStatus"];
export type DeliveryState = Schemas["DeliveryState"];
export type TokenUsage = Schemas["TokenUsage"];

export interface XRayMessage {
  id: string;
  seq: number;
  role: "user" | "assistant";
  text: string;
  createdAt: string;
  attachments: AttachmentRef[];
  deliveryAttemptId?: string;
  deliveryState?: DeliveryState;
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
  name: string;
  category: ToolCallCategory;
  status: ToolCallStatus;
  cwd?: string;
  exitCode?: number;
  lineCount?: number;
  summary?: string;
  rawArguments?: string;
  output?: string;
  outputTruncated: boolean;
  error?: string;
  childStreamId?: string;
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

export type XRayTurnSegment =
  | {
      kind: "user_message";
      id: string;
      message: XRayMessage;
    }
  | XRayActionGroup
  | {
      kind: "assistant_message";
      id: string;
      message: XRayMessage;
    };

export interface XRayTurn {
  id: string;
  turnId?: string;
  startedAt: string;
  status?: TurnStatus;
  deliveryAttemptId?: string;
  deliveryState?: DeliveryState;
  errorCode?: string;
  errorMessage?: string;
  usage?: TokenUsage;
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
}

export function inferToolCategory(name: string): ToolCallCategory {
  const lower = name.toLowerCase();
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
    const label = `${toolCalls} ${toolCalls === 1 ? "action" : "actions"}`;
    actionSummary =
      categoryOrder.length > 0 ? `${label} · ${categoryOrder.join(", ")}` : label;
  } else if (thinking > 0) {
    actionSummary = thinking === 1 ? "1 thinking block" : `${thinking} thinking blocks`;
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

export function projectStreamTurns(
  events: readonly StreamEvent[],
  streamId: string,
): XRayTurn[] {
  // Pass 1: Identify delivery attempts and turns finalized as `not_sent`
  // (cancelled before stdin write) so they are never projected as confirmed turns.
  const notSentAttemptIds = new Set<string>();
  const notSentTurnIds = new Set<string>();
  for (const ev of events) {
    if (ev.streamId !== streamId && ev.streamId !== "") {
      continue;
    }
    const payload = ev.payload;
    if (payload.kind === "turn" && payload.deliveryState === "not_sent") {
      if (payload.deliveryAttemptId) {
        notSentAttemptIds.add(payload.deliveryAttemptId);
      } else if (ev.turnId) {
        notSentTurnIds.add(ev.turnId);
      }
    } else if (
      payload.kind === "message" &&
      payload.deliveryState === "not_sent" &&
      payload.deliveryAttemptId
    ) {
      notSentAttemptIds.add(payload.deliveryAttemptId);
    }
  }

  const turns: XRayTurn[] = [];
  const turnById = new Map<string, XRayTurn>();
  const turnByAttemptId = new Map<string, XRayTurn>();
  const toolByIdByTurn = new WeakMap<XRayTurn, Map<string, XRayToolCall>>();
  let currentTurn: XRayTurn | null = null;
  let syntheticCounter = 0;

  const getTurnTools = (turn: XRayTurn): Map<string, XRayToolCall> => {
    let map = toolByIdByTurn.get(turn);
    if (!map) {
      map = new Map<string, XRayToolCall>();
      toolByIdByTurn.set(turn, map);
    }
    return map;
  };

  const createTurn = (turnId: string | undefined, startedAt: string): XRayTurn => {
    const id = turnId ?? `synthetic-turn-${++syntheticCounter}`;
    const turn: XRayTurn = {
      id,
      turnId,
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

  const resolveTurn = (ev: StreamEvent, startNewIfSynthetic = false): XRayTurn => {
    if (ev.turnId) {
      const existing = turnById.get(ev.turnId);
      if (existing) {
        currentTurn = existing;
        return existing;
      }
      return createTurn(ev.turnId, ev.createdAt);
    }
    if (!currentTurn || startNewIfSynthetic) {
      return createTurn(undefined, ev.createdAt);
    }
    return currentTurn;
  };

  const hasTurnContent = (): boolean =>
    currentTurn !== null &&
    (currentTurn.userMessages.length > 0 ||
      currentTurn.actions.length > 0 ||
      currentTurn.assistantMessages.length > 0);

  for (const ev of events) {
    const payload = ev.payload;
    if (ev.streamId !== streamId) {
      // Allow delivery finalization turn events emitted without streamId
      // when they explicitly match a deliveryAttemptId belonging to this stream.
      const isMatchingCrossStreamDelivery =
        payload.kind === "turn" &&
        ev.streamId === "" &&
        Boolean(payload.deliveryAttemptId && turnByAttemptId.has(payload.deliveryAttemptId));
      if (!isMatchingCrossStreamDelivery) {
        continue;
      }
    }

    switch (payload.kind) {
      case "message": {
        if (
          payload.deliveryState === "not_sent" ||
          (payload.deliveryAttemptId && notSentAttemptIds.has(payload.deliveryAttemptId)) ||
          (payload.role === "user" && ev.turnId && notSentTurnIds.has(ev.turnId))
        ) {
          break;
        }

        const shouldStartNew =
          payload.role === "user" && !payload.delta && hasTurnContent();
        const turn = resolveTurn(ev, shouldStartNew);
        if (payload.role === "user" && payload.deliveryAttemptId) {
          turnByAttemptId.set(payload.deliveryAttemptId, turn);
          turn.deliveryAttemptId ??= payload.deliveryAttemptId;
        }

        if (payload.role === "user") {
          const existingAttemptMsg =
            !payload.delta && payload.deliveryAttemptId
              ? turn.userMessages.find(
                  (m) => m.deliveryAttemptId === payload.deliveryAttemptId,
                )
              : undefined;

          if (existingAttemptMsg) {
            existingAttemptMsg.text = payload.text;
            if (payload.attachments?.length) {
              existingAttemptMsg.attachments = [...payload.attachments];
            }
            if (payload.deliveryState) {
              existingAttemptMsg.deliveryState = payload.deliveryState;
            }
          } else {
            const lastSeg = turn.segments[turn.segments.length - 1];
            if (
              payload.delta &&
              lastSeg &&
              lastSeg.kind === "user_message" &&
              lastSeg.message.streaming
            ) {
              lastSeg.message.text += payload.text;
              lastSeg.message.streaming = true;
              if (payload.deliveryState) {
                lastSeg.message.deliveryState = payload.deliveryState;
              }
              if (payload.deliveryAttemptId) {
                lastSeg.message.deliveryAttemptId = payload.deliveryAttemptId;
              }
            } else {
              closeOpenAssistant(turn);
              const msg: XRayMessage = {
                id: `msg-${ev.seq}`,
                seq: ev.seq,
                role: "user",
                text: payload.text,
                createdAt: ev.createdAt,
                attachments: payload.attachments ? [...payload.attachments] : [],
                deliveryAttemptId: payload.deliveryAttemptId,
                deliveryState: payload.deliveryState,
                streaming: Boolean(payload.delta),
              };
              turn.userMessages.push(msg);
              turn.segments.push({
                kind: "user_message",
                id: msg.id,
                message: msg,
              });
            }
          }
        } else {
          const lastSeg = turn.segments[turn.segments.length - 1];
          if (payload.delta) {
            if (
              lastSeg &&
              lastSeg.kind === "assistant_message" &&
              lastSeg.message.streaming
            ) {
              lastSeg.message.text += payload.text;
              lastSeg.message.streaming = true;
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
                createdAt: ev.createdAt,
                attachments: payload.attachments ? [...payload.attachments] : [],
                deliveryAttemptId: payload.deliveryAttemptId,
                deliveryState: payload.deliveryState,
                streaming: true,
              };
              turn.assistantMessages.push(msg);
              turn.segments.push({
                kind: "assistant_message",
                id: msg.id,
                message: msg,
              });
            }
          } else if (
            lastSeg &&
            lastSeg.kind === "assistant_message" &&
            lastSeg.message.streaming
          ) {
            if (payload.text || !lastSeg.message.text) {
              lastSeg.message.text = payload.text;
            }
            lastSeg.message.streaming = false;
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
              createdAt: ev.createdAt,
              attachments: payload.attachments ? [...payload.attachments] : [],
              deliveryAttemptId: payload.deliveryAttemptId,
              deliveryState: payload.deliveryState,
              streaming: false,
            };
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
        closeOpenAssistant(turn);
        const lastSeg = turn.segments[turn.segments.length - 1];
        const lastGroupAction =
          lastSeg && lastSeg.kind === "action_group"
            ? lastSeg.actions[lastSeg.actions.length - 1]
            : undefined;
        if (
          lastGroupAction &&
          lastGroupAction.kind === "thinking" &&
          !lastGroupAction.finished
        ) {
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
        const turn = resolveTurn(ev);
        const turnTools = getTurnTools(turn);
        const existing = turnTools.get(payload.toolCallId);
        const category = payload.category ?? inferToolCategory(payload.name);

        if (existing) {
          existing.name = payload.name || existing.name;
          existing.category = payload.category ?? existing.category;
          existing.status = payload.status;
          if (payload.cwd !== undefined) existing.cwd = payload.cwd;
          if (payload.exitCode !== undefined) existing.exitCode = payload.exitCode;
          if (payload.lineCount !== undefined) existing.lineCount = payload.lineCount;
          if (payload.summary !== undefined) existing.summary = payload.summary;
          if (payload.rawArguments !== undefined) existing.rawArguments = payload.rawArguments;
          if (payload.output !== undefined) existing.output = payload.output;
          if (payload.outputTruncated !== undefined) {
            existing.outputTruncated = payload.outputTruncated;
          }
          if (payload.error !== undefined) existing.error = payload.error;
          if (payload.childStreamId !== undefined) {
            existing.childStreamId = payload.childStreamId;
          }
          existing.canonical = {
            ...existing.canonical,
            ...payload,
            category: existing.category,
          };
        } else {
          closeOpenAssistant(turn);
          const toolItem: XRayToolCall = {
            kind: "tool_call",
            id: payload.toolCallId,
            seq: ev.seq,
            name: payload.name,
            category,
            status: payload.status,
            cwd: payload.cwd,
            exitCode: payload.exitCode,
            lineCount: payload.lineCount,
            summary: payload.summary,
            rawArguments: payload.rawArguments,
            output: payload.output,
            outputTruncated: Boolean(payload.outputTruncated),
            error: payload.error,
            childStreamId: payload.childStreamId,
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
        if (
          payload.deliveryState === "not_sent" ||
          (payload.deliveryAttemptId && notSentAttemptIds.has(payload.deliveryAttemptId))
        ) {
          break;
        }

        const matchedByTurnId = ev.turnId ? turnById.get(ev.turnId) : undefined;
        const candidateByAttempt = payload.deliveryAttemptId
          ? turnByAttemptId.get(payload.deliveryAttemptId)
          : undefined;
        const matchedByAttempt =
          candidateByAttempt && (!ev.turnId || !candidateByAttempt.turnId)
            ? candidateByAttempt
            : undefined;
        const turn = matchedByTurnId ?? matchedByAttempt ?? resolveTurn(ev);
        if (ev.turnId && !turn.turnId) {
          turn.turnId = ev.turnId;
          turn.id = ev.turnId;
          turnById.set(ev.turnId, turn);
        }

        if (payload.deliveryAttemptId) {
          turnByAttemptId.set(payload.deliveryAttemptId, turn);
          if (payload.deliveryState !== undefined) {
            for (const msg of turn.userMessages) {
              if (msg.deliveryAttemptId === payload.deliveryAttemptId) {
                msg.deliveryState = payload.deliveryState;
              }
            }
          }
          // Later deliveries to the same turn describe individual steer messages.
          if (turn.deliveryAttemptId && turn.deliveryAttemptId !== payload.deliveryAttemptId) {
            break;
          }
          turn.deliveryAttemptId = payload.deliveryAttemptId;
        }
        if (payload.deliveryState !== undefined) {
          turn.deliveryState = payload.deliveryState;
        }
        if (payload.deliveryAttemptId) {
          break;
        }
        if (
          !(payload.status === "started" && isTerminalTurnStatus(turn.status))
        ) {
          turn.status = payload.status;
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

      case "stream":
      case "dialog":
      case "queue":
      case "session":
        // Non-timeline state events are folded directly by SessionStore.
        break;
    }
  }

  const visibleTurns = turns.filter((turn) => {
    if (turn.deliveryState === "not_sent") {
      return false;
    }
    if (
      turn.deliveryAttemptId &&
      notSentAttemptIds.has(turn.deliveryAttemptId) &&
      turn.userMessages.length === 0 &&
      turn.actions.length === 0 &&
      turn.assistantMessages.length === 0
    ) {
      return false;
    }
    if (
      turn.turnId &&
      notSentTurnIds.has(turn.turnId) &&
      turn.actions.length === 0 &&
      turn.assistantMessages.length === 0
    ) {
      return false;
    }
    return true;
  });

  for (const turn of visibleTurns) {
    Object.assign(turn, summarizeActions(turn.actions));
    for (const segment of turn.segments) {
      if (segment.kind === "action_group") {
        Object.assign(segment, summarizeActions(segment.actions));
      }
    }
  }

  return visibleTurns;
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

function collapseSummaryWhitespace(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}

export function formatToolSummary(
  tool: Pick<XRayToolCall, "category" | "name" | "summary">,
): string {
  const raw = tool.summary?.trim();
  if (!raw) return tool.name;
  if (tool.category !== "bash") return raw;

  const match = SHELL_WRAPPER_RE.exec(raw);
  if (!match) {
    return collapseSummaryWhitespace(stripLeadingExports(raw) || raw);
  }

  const unwrapped = unwrapOuterQuotes(match[1].trim()).trim();
  if (!unwrapped) return collapseSummaryWhitespace(raw);

  return collapseSummaryWhitespace(stripLeadingExports(unwrapped) || unwrapped);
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
