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
  let currentTurn: XRayTurn | null = null;
  let syntheticCounter = 0;

  const createTurn = (turnId: string | undefined, startedAt: string): XRayTurn => {
    const id = turnId ?? `synthetic-turn-${++syntheticCounter}`;
    const turn: XRayTurn = {
      id,
      turnId,
      startedAt,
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

        const list =
          payload.role === "user" ? turn.userMessages : turn.assistantMessages;
        const last = list[list.length - 1];
        const existingAttemptMsg =
          payload.role === "user" && !payload.delta && payload.deliveryAttemptId
            ? list.find((m) => m.deliveryAttemptId === payload.deliveryAttemptId)
            : undefined;

        if (existingAttemptMsg) {
          existingAttemptMsg.text = payload.text;
          if (payload.attachments?.length) {
            existingAttemptMsg.attachments = [...payload.attachments];
          }
          if (payload.deliveryState) {
            existingAttemptMsg.deliveryState = payload.deliveryState;
          }
        } else if (payload.delta && last && last.role === payload.role) {
          last.text += payload.text;
          last.streaming = true;
          if (payload.deliveryState) {
            last.deliveryState = payload.deliveryState;
          }
          if (payload.deliveryAttemptId) {
            last.deliveryAttemptId = payload.deliveryAttemptId;
          }
        } else if (
          !payload.delta &&
          payload.role === "assistant" &&
          last &&
          last.streaming &&
          payload.text.startsWith(last.text)
        ) {
          last.text = payload.text;
          last.streaming = false;
          if (payload.attachments?.length) {
            last.attachments = payload.attachments;
          }
        } else {
          list.push({
            id: `msg-${ev.seq}`,
            seq: ev.seq,
            role: payload.role,
            text: payload.text,
            createdAt: ev.createdAt,
            attachments: payload.attachments ? [...payload.attachments] : [],
            deliveryAttemptId: payload.deliveryAttemptId,
            deliveryState: payload.deliveryState,
            streaming: Boolean(payload.delta),
          });
        }
        break;
      }

      case "thinking": {
        const turn = resolveTurn(ev);
        const lastAction = turn.actions[turn.actions.length - 1];
        if (lastAction && lastAction.kind === "thinking" && !lastAction.finished) {
          if (payload.delta) {
            lastAction.text += payload.text;
          } else if (payload.text) {
            lastAction.text = payload.text;
          }
          if (payload.finished) {
            lastAction.finished = true;
          }
        } else {
          turn.actions.push({
            kind: "thinking",
            id: `think-${ev.seq}`,
            seq: ev.seq,
            text: payload.text,
            finished: Boolean(payload.finished),
            createdAt: ev.createdAt,
          });
        }
        break;
      }

      case "tool_call": {
        const turn = resolveTurn(ev);
        const existing = turn.actions.find(
          (item): item is XRayToolCall =>
            item.kind === "tool_call" && item.id === payload.toolCallId,
        );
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
          turn.actions.push({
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
          });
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
    const categoryOrder: ToolCallCategory[] = [];
    let toolCalls = 0;
    let thinking = 0;
    let hasRunning = false;
    let hasFailed = false;

    for (const action of turn.actions) {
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

    turn.toolCallCount = toolCalls;
    turn.thinkingCount = thinking;
    turn.categories = categoryOrder;
    turn.hasRunningAction = hasRunning;
    turn.hasFailedAction = hasFailed;

    if (toolCalls > 0) {
      const label = `${toolCalls} ${toolCalls === 1 ? "action" : "actions"}`;
      turn.actionSummary =
        categoryOrder.length > 0 ? `${label} · ${categoryOrder.join(", ")}` : label;
    } else if (thinking > 0) {
      turn.actionSummary = thinking === 1 ? "1 thinking block" : `${thinking} thinking blocks`;
    } else {
      turn.actionSummary = "";
    }
  }

  return visibleTurns;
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
