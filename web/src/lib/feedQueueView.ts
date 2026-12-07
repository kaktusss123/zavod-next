import type {
  Capabilities,
  NodeCursor,
  NodeInfo,
  QueuedMessage,
  Session,
  Stream,
  StreamEvent,
} from "../gen/client.js";
import { supportsGuardedDelivery, supportsGuardedResume } from "./api.js";
import {
  canOfferProcessRestart,
  deduplicateVisibleQueue,
  isValidResumeCursor,
  type ProcessRestartAvailability,
  type VisibleQueueItem,
} from "./queuePresentation.js";
import { sessionAddressKey } from "./sessionList.js";
import { resolveSteerAvailability } from "./steerTarget.js";
import type { XRayTurn } from "./xray.js";
import type {
  PendingQueuePromote,
  QueueEditEntry,
  QueueMutationRisk,
  QueueStore,
  SessionQueueState,
} from "../stores/queue.svelte.js";

export type FeedQueueRowEntry =
  | { readonly kind: "queue_header"; readonly id: string }
  | {
      readonly kind: "queue_item";
      readonly id: string;
      readonly item: VisibleQueueItem;
    }
  | { readonly kind: "queue_resume"; readonly id: string }
  | { readonly kind: "queue_notices"; readonly id: string };

export interface FeedQueueView {
  readonly nodeId: string;
  readonly sessionId: string;
  readonly addressKey: string;
  readonly node: NodeInfo | null | undefined;
  readonly queueStore: QueueStore;
  readonly queueState: SessionQueueState;
  readonly promotes: readonly PendingQueuePromote[];
  readonly orphanedEdits: readonly QueueEditEntry[];
  readonly mutationRisksByMessage: Readonly<
    Record<string, readonly QueueMutationRisk[]>
  >;
  readonly orphanedMutationRisks: readonly QueueMutationRisk[];
  readonly rows: readonly FeedQueueRowEntry[];
  readonly showPausedQueueChrome: boolean;
  readonly showOldNodeLimitation: boolean;
  readonly showOldNodeResumeLimitation: boolean;
  readonly supportsGuarded: boolean;
  readonly supportsGuardedResume: boolean;
  readonly resumeCursor: NodeCursor | null;
  readonly canWrite: boolean;
  readonly writeDisabledReason: string | null;
  readonly canPromote: boolean;
  readonly promoteDisabledReason: string | null;
  readonly activeRootTurnId: string | null;
  readonly restartAvailability: ProcessRestartAvailability;
  readonly restarting: boolean;
  readonly suppressRestartButton?: boolean;
  readonly resyncing: boolean;
  readonly isPhone: boolean;
  readonly onRestart?: () => void;
  readonly onResync?: () => void;
}

export interface BuildFeedQueueViewInput {
  readonly isSessionRoute: boolean;
  readonly nodeId: string | null;
  readonly session: Session | null;
  readonly node: NodeInfo | undefined;
  readonly cursor?: NodeCursor | null;
  readonly capabilities: Capabilities | undefined;
  readonly streams: readonly Stream[];
  readonly events: readonly StreamEvent[];
  readonly queue: readonly QueuedMessage[];
  readonly rootTurns: readonly XRayTurn[];
  readonly queueStore: QueueStore;
  readonly activeRootTurnId: string | null;
  readonly stopPending: boolean;
  readonly restarting: boolean;
  readonly restartUncertain: boolean;
  readonly resyncing: boolean;
  readonly hasPrimaryRestartAction: boolean;
  readonly writeDisabledReason: string | null;
  readonly sessionWritable: boolean;
  readonly isPhone: boolean;
  readonly onRestart?: () => void;
  readonly onResync: () => void;
}

/**
 * Pure projection assembling the feed-integrated queue rows and action
 * availability without copying queue data or storing parallel state.
 */
export function buildFeedQueueView(
  input: BuildFeedQueueViewInput,
): FeedQueueView | null {
  const { isSessionRoute, nodeId, session } = input;
  if (!isSessionRoute || !nodeId || !session) return null;

  const sessionId = session.id;
  const addressKey = sessionAddressKey(nodeId, sessionId);
  const queueState = input.queueStore.getState(nodeId, sessionId);
  const promotes = input.queueStore.promote.getPromotes(nodeId, sessionId);
  const visibleQueue = deduplicateVisibleQueue(input.queue, input.rootTurns);

  const visibleIds: Record<string, true> = Object.create(null);
  for (const item of visibleQueue) {
    visibleIds[item.message.id] = true;
  }
  const orphanedEdits = Object.values(queueState.edits).filter(
    (edit) => !(edit.msgId in visibleIds),
  );
  const mutationRisksByMessage: Record<string, QueueMutationRisk[]> =
    Object.create(null);
  const orphanedMutationRisks: QueueMutationRisk[] = [];
  for (const risk of input.queueStore.getMutationRisks(nodeId, sessionId)) {
    if (risk.msgId in visibleIds) {
      (mutationRisksByMessage[risk.msgId] ??= []).push(risk);
    } else {
      orphanedMutationRisks.push(risk);
    }
  }

  const canWrite = input.writeDisabledReason === null;
  const supportsGuarded = supportsGuardedDelivery(input.node);
  const supportsGuardedResumeFlag = supportsGuardedResume(input.node);
  const resumeCursor = isValidResumeCursor(input.cursor) ? input.cursor : null;
  const steerAvailability =
    visibleQueue.length > 0
      ? resolveSteerAvailability({
          session,
          streams: input.streams,
          events: input.events,
          node: input.node,
          capabilities: input.capabilities,
          restarting: input.restarting,
          activeRootTurnId: input.activeRootTurnId,
        })
      : { ok: false as const, reasonCode: "not_busy" as const, reason: "" };
  const canPromote = canWrite && !input.stopPending && steerAvailability.ok;
  const restartAvailability = input.restartUncertain
    ? {
        allowed: false,
        reason:
          "Сначала сверьте состояние сессии или откажитесь от проверки прошлого перезапуска.",
      }
    : canOfferProcessRestart(
        session,
        input.restarting,
        canWrite,
        input.writeDisabledReason,
      );
  const showOldNodeLimitation = visibleQueue.length > 0 && !supportsGuarded;
  const showPausedQueueChrome =
    Boolean(session.queuePaused) && visibleQueue.length > 0;
  const showOldNodeResumeLimitation =
    showPausedQueueChrome && input.node !== undefined && !supportsGuardedResumeFlag;
  const suppressResumeRestartAlert =
    input.hasPrimaryRestartAction &&
    queueState.resume.restartRequired &&
    !queueState.resume.uncertain;
  const hasResumeAlert =
    !suppressResumeRestartAlert &&
    (queueState.resume.error !== null ||
      queueState.resume.uncertain ||
      queueState.resume.restartRequired);
  const hasDeleteAlerts = Object.values(queueState.deleting).some(
    (d) => d.phase === "error",
  );
  const hasNotices =
    showOldNodeLimitation ||
    orphanedEdits.length > 0 ||
    orphanedMutationRisks.length > 0 ||
    promotes.length > 0 ||
    hasDeleteAlerts;

  const rows: FeedQueueRowEntry[] = [];
  if (showPausedQueueChrome) {
    rows.push({ kind: "queue_header", id: "__feed-queue-header__" });
  }
  for (const item of visibleQueue) {
    rows.push({
      kind: "queue_item",
      id: `__feed-queue-item-${item.message.id}`,
      item,
    });
  }
  if (showPausedQueueChrome || hasResumeAlert) {
    rows.push({ kind: "queue_resume", id: "__feed-queue-resume__" });
  }
  if (hasNotices) {
    rows.push({ kind: "queue_notices", id: "__feed-queue-notices__" });
  }

  return {
    nodeId,
    sessionId,
    addressKey,
    node: input.node,
    queueStore: input.queueStore,
    queueState,
    promotes,
    orphanedEdits,
    mutationRisksByMessage,
    orphanedMutationRisks,
    rows,
    showPausedQueueChrome,
    showOldNodeLimitation,
    showOldNodeResumeLimitation,
    supportsGuarded,
    supportsGuardedResume: supportsGuardedResumeFlag,
    resumeCursor,
    canWrite,
    writeDisabledReason: input.writeDisabledReason,
    canPromote,
    promoteDisabledReason: steerAvailability.ok ? null : steerAvailability.reason,
    activeRootTurnId: input.activeRootTurnId,
    restartAvailability,
    restarting: input.restarting,
    suppressRestartButton: input.hasPrimaryRestartAction,
    resyncing: input.resyncing,
    isPhone: input.isPhone,
    onRestart: input.sessionWritable ? input.onRestart : undefined,
    onResync: input.onResync,
  };
}
