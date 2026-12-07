import type { NodeInfo } from "../gen/client.js";
import {
  ApiError,
  type ApiErrorCode,
  type ValidatedSubmitInputResponse,
  type ZavodApi,
} from "./api.js";
import {
  buildInputRecoveryRecord,
  fetchInputReceiptOutcome,
  isCommandConfirmedInHistory,
  QUEUE_PENDING_RECONCILE_NOTE,
  supportsDirectInputReceipt,
  type HistoryCommandIndex,
} from "./sessionCommandReconciliation.js";
import type { SessionCommandRecoveryLedger } from "./sessionCommandRecoveryLedger.svelte.js";
import type { SessionCommandRecoveryStatus } from "./sessionCommandRecoveryStorage.js";
import {
  classifySubmissionResponse,
  dispatchSessionSubmission,
  normalizeSubmissionError,
  shouldClearDraftAfterConfirm,
  type ClarificationResult,
  type PendingSubmission,
} from "./sessionSubmission.js";
import {
  getAcceptedAttachments,
  hasIncompleteSessionUploads,
  type SessionUploadItem,
} from "./sessionUploads.js";

export interface SessionDraft {
  text: string;
  uploads: SessionUploadItem[];
  pendingSubmission: PendingSubmission | null;
  submitting: boolean;
  reconcilingPending: boolean;
  awaitingSync: boolean;
  deliveryAttemptId: string | null;
  error: string | null;
  errorCode: ApiErrorCode | null;
  outcomeUncertain: boolean;
  ownerUncertain: boolean;
  notSent: boolean;
  restartRequired: boolean;
  stopEpoch: number;
  draftEditSeq: number;
}

export const IDLE_SUBMISSION_FIELDS = {
  pendingSubmission: null,
  submitting: false,
  reconcilingPending: false,
  awaitingSync: false,
  deliveryAttemptId: null,
  error: null,
  errorCode: null,
  outcomeUncertain: false,
  ownerUncertain: false,
  notSent: false,
  restartRequired: false,
} as const satisfies Partial<SessionDraft>;

export function defaultSessionDraft(): SessionDraft {
  return {
    text: "",
    uploads: [],
    ...IDLE_SUBMISSION_FIELDS,
    stopEpoch: 0,
    draftEditSeq: 0,
  };
}

export interface ComposerSubmissionHost {
  readonly api: ZavodApi;
  readonly ledger: SessionCommandRecoveryLedger | null;
  readDraft(key: string): SessionDraft | undefined;
  writeDraft(key: string, next: SessionDraft): void;
  getGeneration(key: string): number;
  getRestartEpoch?(nodeId: string, sessionId: string): number;
  onClarificationSettled?(
    submission: PendingSubmission,
    result: ClarificationResult,
  ): void;
}

function persistSubmission(
  ledger: SessionCommandRecoveryLedger | null,
  submission: PendingSubmission,
  status: SessionCommandRecoveryStatus,
  deliveryAttemptId?: string | null,
): void {
  ledger?.upsert(
    buildInputRecoveryRecord({
      mode: submission.mode,
      nodeId: submission.nodeId,
      sessionId: submission.sessionId,
      commandId: submission.commandId,
      expectedTurnId: submission.expectedTurnId,
      dialogRequestId: submission.dialogRequestId,
      status,
      deliveryAttemptId,
    }),
  );
}

function readMatchingPending(
  host: ComposerSubmissionHost,
  key: string,
  gen: number,
  commandId: string,
  requestSeq: number,
  requireSubmitting: boolean,
): SessionDraft | null {
  if (host.getGeneration(key) !== gen) return null;
  const latest = host.readDraft(key);
  if (!latest) return null;
  if (requireSubmitting && !latest.submitting) return null;
  if (
    latest.pendingSubmission?.commandId !== commandId ||
    latest.pendingSubmission?.requestSeq !== requestSeq
  ) {
    return null;
  }
  return latest;
}

function notifyClarificationSettled(
  host: ComposerSubmissionHost,
  submission: PendingSubmission,
  result: ClarificationResult,
): void {
  if (!submission.dialogRequestId) return;
  host.onClarificationSettled?.(submission, result);
}

function clearConfirmedSubmission(
  host: ComposerSubmissionHost,
  key: string,
  draft: SessionDraft,
  submission: PendingSubmission,
): void {
  const latestAttachments = getAcceptedAttachments(draft.uploads);
  const shouldClearDraft = shouldClearDraftAfterConfirm(
    submission,
    draft,
    latestAttachments,
    hasIncompleteSessionUploads(draft.uploads),
  );
  host.ledger?.remove(submission.commandId);
  host.writeDraft(key, {
    ...draft,
    ...IDLE_SUBMISSION_FIELDS,
    text: shouldClearDraft ? "" : draft.text,
    uploads: shouldClearDraft ? [] : draft.uploads,
  });
  notifyClarificationSettled(
    host,
    submission,
    submission.mode === "queue"
      ? { kind: "queued", mode: "queue" }
      : { kind: "accepted", mode: submission.mode },
  );
}

export function reconcilePendingDraftWithHistory(
  host: ComposerSubmissionHost,
  key: string,
  index: HistoryCommandIndex,
): void {
  const draft = host.readDraft(key);
  const pending = draft?.pendingSubmission;
  if (
    !draft ||
    !pending ||
    !isCommandConfirmedInHistory(index, pending.commandId, draft.deliveryAttemptId)
  ) {
    return;
  }
  clearConfirmedSubmission(host, key, draft, pending);
}

export async function executeSessionSubmission(
  host: ComposerSubmissionHost,
  key: string,
  submission: PendingSubmission,
): Promise<ValidatedSubmitInputResponse | null> {
  const gen = host.getGeneration(key);
  const startRestartEpoch =
    host.getRestartEpoch?.(submission.nodeId, submission.sessionId) ?? 0;
  const current = host.readDraft(key) ?? defaultSessionDraft();
  const wasUncertain = current.outcomeUncertain;

  // Persist minimal recovery address and key BEFORE sending the HTTP request.
  persistSubmission(host.ledger, submission, "pending");

  host.writeDraft(key, {
    ...current,
    ...IDLE_SUBMISSION_FIELDS,
    pendingSubmission: submission,
    submitting: true,
    deliveryAttemptId: current.deliveryAttemptId,
    outcomeUncertain: current.outcomeUncertain,
  });

  try {
    const res = await dispatchSessionSubmission(host.api, submission);
    const latest = readMatchingPending(
      host,
      key,
      gen,
      submission.commandId,
      submission.requestSeq,
      true,
    );
    if (!latest) return res;

    const outcome = classifySubmissionResponse(res);
    if (outcome.kind === "not_sent") {
      host.ledger?.remove(submission.commandId);
      host.writeDraft(key, {
        ...latest,
        ...IDLE_SUBMISSION_FIELDS,
        error: outcome.message,
        notSent: true,
      });
      notifyClarificationSettled(host, submission, {
        kind: "not_sent",
        mode: submission.mode,
        message: outcome.message,
      });
      return res;
    }

    if (outcome.kind === "owner_uncertain") {
      persistSubmission(
        host.ledger,
        submission,
        "owner_uncertain",
        res.deliveryAttemptId,
      );
      host.writeDraft(key, {
        ...latest,
        ...IDLE_SUBMISSION_FIELDS,
        pendingSubmission: submission,
        deliveryAttemptId: res.deliveryAttemptId ?? latest.deliveryAttemptId,
        error: outcome.message,
        outcomeUncertain: true,
        ownerUncertain: true,
      });
      return res;
    }

    clearConfirmedSubmission(host, key, latest, submission);
    return res;
  } catch (err) {
    const latest = readMatchingPending(
      host,
      key,
      gen,
      submission.commandId,
      submission.requestSeq,
      true,
    );
    if (!latest) return null;

    const parsed = normalizeSubmissionError(err);
    const isKeyConflict =
      err instanceof ApiError &&
      err.isConflict &&
      err.details?.reason === "idempotency_key_conflict";
    const outcomeUncertain = !isKeyConflict && (wasUncertain || parsed.isUncertain);

    if (outcomeUncertain) {
      persistSubmission(
        host.ledger,
        submission,
        "uncertain",
        latest.deliveryAttemptId,
      );
    } else {
      host.ledger?.remove(submission.commandId);
    }
    const staleRestartRejection =
      Boolean(parsed.restartRequired) &&
      (host.getRestartEpoch?.(submission.nodeId, submission.sessionId) ?? 0) !==
        startRestartEpoch;
    if (staleRestartRejection) {
      host.writeDraft(key, {
        ...latest,
        ...IDLE_SUBMISSION_FIELDS,
      });
      return null;
    }
    const keepPending = outcomeUncertain || parsed.code === "node_offline";
    host.writeDraft(key, {
      ...latest,
      ...IDLE_SUBMISSION_FIELDS,
      pendingSubmission: keepPending ? submission : null,
      deliveryAttemptId: latest.deliveryAttemptId,
      error: parsed.message,
      errorCode: parsed.code,
      outcomeUncertain,
      restartRequired: Boolean(parsed.restartRequired),
    });
    if (!keepPending) {
      notifyClarificationSettled(host, submission, {
        kind: "rejected",
        mode: submission.mode,
        message: parsed.message,
      });
    }
    return null;
  }
}

export async function reconcileLivePendingSubmission(
  host: ComposerSubmissionHost,
  key: string,
  nodeId: string,
  sessionId: string,
  opts: {
    readonly node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined;
    readonly onRequestResync?: () => void;
  },
): Promise<void> {
  const current = host.readDraft(key);
  const pending = current?.pendingSubmission;
  if (!current || !pending || current.submitting || current.reconcilingPending) {
    return;
  }
  const gen = host.getGeneration(key);
  const { commandId, requestSeq } = pending;

  if (!supportsDirectInputReceipt(pending.mode)) {
    // Queue intake has no `/input-receipts/{commandId}` record; re-request
    // authoritative session history/queue and keep the key + warning intact.
    opts.onRequestResync?.();
    const latest = readMatchingPending(host, key, gen, commandId, requestSeq, false);
    if (!latest) return;
    host.writeDraft(key, {
      ...latest,
      reconcilingPending: false,
      error: latest.ownerUncertain ? latest.error : QUEUE_PENDING_RECONCILE_NOTE,
    });
    return;
  }

  host.writeDraft(key, { ...current, reconcilingPending: true });
  opts.onRequestResync?.();

  const outcome = await fetchInputReceiptOutcome(
    host.api,
    nodeId,
    sessionId,
    commandId,
    opts.node,
  );
  const latest = readMatchingPending(host, key, gen, commandId, requestSeq, false);
  if (!latest) return;

  if (outcome.kind !== "receipt") {
    host.writeDraft(key, {
      ...latest,
      reconcilingPending: false,
      error: outcome.message,
    });
    return;
  }

  const { classified } = outcome;
  if (classified.persistedStatus) {
    persistSubmission(
      host.ledger,
      pending,
      classified.persistedStatus,
      classified.deliveryAttemptId,
    );
  } else {
    host.ledger?.remove(commandId);
  }

  if (classified.status === "not_sent") {
    host.writeDraft(key, {
      ...latest,
      ...IDLE_SUBMISSION_FIELDS,
      error: classified.message,
      notSent: true,
    });
    notifyClarificationSettled(host, pending, {
      kind: "not_sent",
      mode: pending.mode,
      message: classified.message,
    });
    return;
  }

  host.writeDraft(key, {
    ...latest,
    ...IDLE_SUBMISSION_FIELDS,
    pendingSubmission: pending,
    awaitingSync: classified.status === "awaiting_sync",
    deliveryAttemptId: classified.deliveryAttemptId,
    error: classified.message,
    outcomeUncertain: true,
    ownerUncertain: classified.status === "owner_uncertain",
  });
  if (classified.status === "awaiting_sync") {
    opts.onRequestResync?.();
  }
}
