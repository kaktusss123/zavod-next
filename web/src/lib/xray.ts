import type {
  AttachmentRef,
  Schemas,
  Session,
  StreamEvent,
  ToolCallEventPayload,
} from "../gen/client.js";
import {
  indexStreamDeliveries,
  normalizeScopedEvents,
  type DeliveryEvidence,
  type DeliveryState,
  type InputMode,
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
import { isPermissionDialog } from "./permissionDialogs.js";
import {
  buildPermissionHistoryEntry,
  buildPermissionToolExecution,
  createPermissionHistorySegment,
  type BuiltPermissionHistory,
  type PermissionDecisionSummary,
  type PermissionToolExecution,
  type XRayPermissionHistory,
  type XRayPermissionHistoryEntry,
} from "./permissionHistory.js";
import { nonEmptyString } from "./permissionProtocol.js";

export type {
  DeliveryEvidence,
  DeliveryState,
  ExecutionSettings,
  InputMode,
  PermissionDecisionSummary,
  PermissionToolExecution,
  TurnRuntimeSettingsSnapshot,
  XRayDeliveryOutcome,
  XRayDeliveryProjection,
  XRayDialogEntry,
  XRayDialogSeries,
  XRayPermissionHistory,
  XRayPermissionHistoryEntry,
};

export type ToolCallCategory = Schemas["ToolCallCategory"];
export type ToolCallStatus = Schemas["ToolCallStatus"];
export type TurnStatus = Schemas["TurnStatus"];
export type TokenUsage = Schemas["TokenUsage"];

export interface ProjectStreamTurnsOptions {
  readonly sessionId?: string;
}

export interface XRayMessage {
  id: string;
  seq: number;
  role: "user" | "assistant";
  text: string;
  createdAt: string;
  attachments: AttachmentRef[];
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
  | XRayDialogSeries
  | XRayPermissionHistory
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

export function projectStreamTurns(
  events: readonly StreamEvent[],
  streamId: string,
  options?: ProjectStreamTurnsOptions,
): XRayTurn[] {
  const scopedEvents = normalizeScopedEvents(events, options?.sessionId);
  const deliveries = indexStreamDeliveries(scopedEvents, streamId);

  const turns: XRayTurn[] = [];
  const turnById = new Map<string, XRayTurn>();
  const attemptEntries = new Map<
    string,
    { turn: XRayTurn; msg: XRayMessage; emitted: boolean }
  >();
  const inlineMessagesByInitialSeq = new Map<number, XRayMessage>();
  const pendingSteersByTurn = new WeakMap<XRayTurn, XRayMessage[]>();
  const toolByIdByTurn = new WeakMap<
    XRayTurn,
    Map<
      string,
      {
        readonly tool: XRayToolCall;
        provenSessionId: string | null;
      }
    >
  >();
  const dialogFirstSeq = new Map<string, number>();
  const dialogEntryById = new Map<
    string,
    { series: XRayDialogSeries; index: number }
  >();
  const permissionRecordById = new Map<
    string,
    {
      segment: XRayPermissionHistory;
      sessionId: string;
      provenAddress?: BuiltPermissionHistory["provenAddress"];
    }
  >();
  let currentTurn: XRayTurn | null = null;
  let syntheticCounter = 0;

  const getTurnTools = (turn: XRayTurn) => {
    let map = toolByIdByTurn.get(turn);
    if (!map) {
      map = new Map();
      toolByIdByTurn.set(turn, map);
    }
    return map;
  };

  const isProvenToolEvent = (
    ev: StreamEvent,
    turn: XRayTurn,
    toolCallId: string,
  ): boolean =>
    nonEmptyString(turn.turnId) !== null &&
    ev.turnId === turn.turnId &&
    ev.streamId === streamId &&
    nonEmptyString(ev.sessionId) !== null &&
    nonEmptyString(toolCallId) !== null;

  const createTurn = (
    turnId: string | undefined,
    startedAt: string,
    fallbackId?: string,
  ): XRayTurn => {
    const id = turnId ?? fallbackId ?? `synthetic-turn-${++syntheticCounter}`;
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

  const resolveTurn = (
    ev: StreamEvent,
    startNewIfSynthetic = false,
    fallbackTurnId?: string,
  ): XRayTurn => {
    if (ev.turnId) {
      const existing = turnById.get(ev.turnId);
      if (existing) {
        currentTurn = existing;
        return existing;
      }
      return createTurn(ev.turnId, ev.createdAt);
    }
    if (!currentTurn || startNewIfSynthetic) {
      return createTurn(undefined, ev.createdAt, fallbackTurnId);
    }
    return currentTurn;
  };

  const resolvePermissionTurn = (
    ev: StreamEvent,
    provenTurnId?: string,
  ): XRayTurn => {
    const targetTurnId = nonEmptyString(ev.turnId) ?? provenTurnId;
    if (targetTurnId) {
      const existing = turnById.get(targetTurnId);
      if (existing) {
        return existing;
      }
      const prevCurrentTurn = currentTurn;
      const created = createTurn(targetTurnId, ev.createdAt);
      if (prevCurrentTurn) {
        currentTurn = prevCurrentTurn;
      }
      return created;
    }
    return resolveTurn(ev);
  };

  const hasTurnContent = (): boolean =>
    currentTurn !== null &&
    (currentTurn.userMessages.length > 0 ||
      currentTurn.actions.length > 0 ||
      currentTurn.assistantMessages.length > 0);

  const resolveTurnForAttempt = (
    attempt: ProjectedUserAttempt,
    startNewIfSynthetic: boolean,
  ): XRayTurn => {
    if (attempt.turnId) {
      const existing = turnById.get(attempt.turnId);
      if (existing) {
        currentTurn = existing;
        return existing;
      }
      return createTurn(attempt.turnId, attempt.createdAt);
    }
    if (!currentTurn || startNewIfSynthetic) {
      return createTurn(
        undefined,
        attempt.createdAt,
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
      createdAt: attempt.createdAt,
      attachments: [...attempt.attachments],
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
    entry.turn.segments.push({
      kind: "user_message",
      id: entry.msg.id,
      message: entry.msg,
    });
    entry.emitted = true;
  };

  for (const ev of scopedEvents) {
    const payload = ev.payload;
    if (ev.streamId !== streamId && !deliveries.registeredAtSeq.has(ev.seq)) {
      continue;
    }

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
            }
            break;
          }

          const shouldStartNew = !payload.delta && hasTurnContent();
          const turn = resolveTurn(ev, shouldStartNew);
          closeOpenAssistant(turn);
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
            createdAt: ev.createdAt,
            attachments: payload.attachments ? [...payload.attachments] : [],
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
          const tool = existing.tool;
          tool.name = payload.name || tool.name;
          tool.category = payload.category ?? tool.category;
          tool.status = payload.status;
          if (payload.cwd !== undefined) tool.cwd = payload.cwd;
          if (payload.exitCode !== undefined) tool.exitCode = payload.exitCode;
          if (payload.lineCount !== undefined) tool.lineCount = payload.lineCount;
          if (payload.summary !== undefined) tool.summary = payload.summary;
          if (payload.rawArguments !== undefined) tool.rawArguments = payload.rawArguments;
          if (payload.output !== undefined) tool.output = payload.output;
          if (payload.outputTruncated !== undefined) {
            tool.outputTruncated = payload.outputTruncated;
          }
          if (payload.error !== undefined) tool.error = payload.error;
          if (payload.childStreamId !== undefined) {
            tool.childStreamId = payload.childStreamId;
          }
          tool.canonical = {
            ...tool.canonical,
            ...payload,
            category: tool.category,
          };
          if (
            existing.provenSessionId !== null &&
            (!isProvenToolEvent(ev, turn, payload.toolCallId) ||
              existing.provenSessionId !== ev.sessionId)
          ) {
            existing.provenSessionId = null;
          }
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
          const evProven = isProvenToolEvent(ev, turn, payload.toolCallId);
          turnTools.set(payload.toolCallId, {
            tool: toolItem,
            provenSessionId: evProven ? ev.sessionId : null,
          });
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
          break;
        }

        if (
          !isPermissionDialog(dialog) ||
          dialog.sessionId !== ev.sessionId ||
          dialog.streamId !== streamId
        ) {
          break;
        }

        const firstSeq = dialogFirstSeq.get(dialog.requestId) ?? ev.seq;
        if (!dialogFirstSeq.has(dialog.requestId)) {
          dialogFirstSeq.set(dialog.requestId, ev.seq);
        }
        if (dialog.state === "pending") {
          break;
        }

        const built = buildPermissionHistoryEntry(dialog, ev.seq, {
          firstSeq,
          eventTurnId: ev.turnId,
        });
        const existingPerm = permissionRecordById.get(dialog.requestId);
        if (existingPerm) {
          existingPerm.segment.entry = built.entry;
          existingPerm.provenAddress = built.provenAddress;
          break;
        }

        const turn = resolvePermissionTurn(ev, built.provenAddress?.turnId);
        closeOpenAssistant(turn);
        const seg = createPermissionHistorySegment(built.entry);
        turn.segments.push(seg);
        permissionRecordById.set(dialog.requestId, {
          segment: seg,
          sessionId: dialog.sessionId,
          provenAddress: built.provenAddress,
        });
        break;
      }

      case "stream":
      case "queue":
      case "session":
        // Non-timeline state events are folded directly by SessionStore.
        break;
    }
  }

  for (const turn of turns) {
    const pendingSteers = pendingSteersByTurn.get(turn);
    if (pendingSteers) {
      for (const msg of pendingSteers) {
        turn.segments.push({
          kind: "user_message",
          id: msg.id,
          message: msg,
        });
      }
    }

    if (turn.runtimeSettings && !hasRuntimeSettings(turn.runtimeSettings.settings)) {
      delete turn.runtimeSettings;
    }

    Object.assign(turn, summarizeActions(turn.actions));
    const turnTools = turn.turnId ? toolByIdByTurn.get(turn) : undefined;
    for (const segment of turn.segments) {
      if (segment.kind === "action_group") {
        Object.assign(segment, summarizeActions(segment.actions));
      } else if (segment.kind === "permission_history") {
        const permRecord = permissionRecordById.get(segment.entry.requestId);
        const addr = permRecord?.provenAddress;
        if (turn.turnId && addr && addr.turnId === turn.turnId && turnTools) {
          const toolRecord = turnTools.get(addr.toolCallId);
          if (toolRecord && toolRecord.provenSessionId === permRecord.sessionId) {
            segment.entry = {
              ...segment.entry,
              toolExecution: buildPermissionToolExecution(
                toolRecord.tool,
                segment.entry.seq,
              ),
            };
          }
        }
      }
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
