import {
  ApiError,
  type ApiErrorCode,
  type ValidatedSubmitInputResponse,
  type ZavodApi,
} from "./api.js";
import {
  classifySubmissionResponse,
  dispatchSessionSubmission,
  normalizeSubmissionError,
  resolveHistorySubmissionOutcome,
  shouldClearDraftAfterConfirm,
  type ClarificationResult,
  type HistoryCommandIndex,
  type PendingSubmission,
  type SubmissionResponseOutcome,
} from "./sessionSubmission.js";
import {
  getAcceptedAttachments,
  hasIncompleteSessionUploads,
  type SessionUploadItem,
} from "./sessionUploads.js";

export interface PendingHandoffDraft {
  readonly harness: string;
  readonly modelId: string | null;
  readonly thinkingLevel: string | null;
  readonly serviceTier: string | null;
  readonly permissionMode: string | null;
}

export interface SessionDraft {
  text: string;
  uploads: SessionUploadItem[];
  selectedSecretFileIds: string[];
  pendingHandoff: PendingHandoffDraft | null;
  pendingSubmission: PendingSubmission | null;
  submitting: boolean;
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
    selectedSecretFileIds: [],
    pendingHandoff: null,
    ...IDLE_SUBMISSION_FIELDS,
    stopEpoch: 0,
    draftEditSeq: 0,
  };
}

export interface ComposerSubmissionHost {
  readonly api: ZavodApi;
  readDraft(key: string): SessionDraft | undefined;
  writeDraft(key: string, next: SessionDraft): void;
  getGeneration(key: string): number;
  getRestartEpoch?(nodeId: string, sessionId: string): number;
  onClarificationSettled?(
    submission: PendingSubmission,
    result: ClarificationResult,
  ): void;
  onInputAccepted?(nodeId: string, sessionId: string): void;
}

function readMatchingPending(
  host: ComposerSubmissionHost,
  key: string,
  gen: number,
  commandId: string,
  requestSeq: number,
): SessionDraft | null {
  if (host.getGeneration(key) !== gen) return null;
  const latest = host.readDraft(key);
  if (!latest || !latest.submitting) return null;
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
  host.writeDraft(key, {
    ...draft,
    ...IDLE_SUBMISSION_FIELDS,
    text: shouldClearDraft ? "" : draft.text,
    uploads: shouldClearDraft ? [] : draft.uploads,
    selectedSecretFileIds: shouldClearDraft ? [] : draft.selectedSecretFileIds,
  });
  notifyClarificationSettled(
    host,
    submission,
    submission.mode === "queue"
      ? { kind: "queued", mode: "queue" }
      : { kind: "accepted", mode: submission.mode },
  );
  host.onInputAccepted?.(submission.nodeId, submission.sessionId);
}

function restoreDraftIfClearedOnDispatch(
  draft: SessionDraft,
  submission: PendingSubmission,
): Pick<SessionDraft, "text" | "uploads" | "selectedSecretFileIds"> {
  if (
    !submission.fromDraft ||
    draft.text !== "" ||
    draft.uploads.length > 0 ||
    draft.selectedSecretFileIds.length > 0
  ) {
    return {
      text: draft.text,
      uploads: draft.uploads,
      selectedSecretFileIds: draft.selectedSecretFileIds,
    };
  }
  if (
    submission.draftEditSeq !== undefined &&
    draft.draftEditSeq !== submission.draftEditSeq
  ) {
    return {
      text: draft.text,
      uploads: draft.uploads,
      selectedSecretFileIds: draft.selectedSecretFileIds,
    };
  }
  return {
    text: submission.text,
    uploads: submission.attachments.map((att) => ({
      localId: att.id,
      file: null,
      name: att.name,
      sizeBytes: att.sizeBytes,
      mimeType: att.mimeType,
      status: "accepted" as const,
      ref: { ...att },
      error: null,
      reconciling: false,
    })),
    selectedSecretFileIds: [...(submission.secretFileIds ?? [])],
  };
}

/**
 * Idempotently applies a submission outcome from either an HTTP acceptance
 * response or ordered WebSocket session history so both paths converge to the
 * exact same draft state regardless of event arrival order.
 */
export function applySubmissionOutcome(
  host: ComposerSubmissionHost,
  key: string,
  draft: SessionDraft,
  submission: PendingSubmission,
  outcome: SubmissionResponseOutcome,
  options: { readonly fromHttp?: boolean } = {},
): void {
  const fromHttp = options.fromHttp === true;
  const nextAttemptId = outcome.deliveryAttemptId ?? draft.deliveryAttemptId;

  if (outcome.kind === "dispatching") {
    // Phase 1 accepted while Phase 2 is still in flight: never downgrade a
    // terminal owner_uncertain state, and clear an unmodified draft once
    // queued into the feed (preserving the payload on pendingSubmission for
    // recovery if Phase 2 ends in not_sent or uncertain).
    if (draft.ownerUncertain) {
      if (nextAttemptId !== draft.deliveryAttemptId) {
        host.writeDraft(key, {
          ...draft,
          deliveryAttemptId: nextAttemptId,
        });
      }
      return;
    }
    const latestAttachments = getAcceptedAttachments(draft.uploads);
    const shouldClearDraft = shouldClearDraftAfterConfirm(
      submission,
      draft,
      latestAttachments,
      hasIncompleteSessionUploads(draft.uploads),
    );
    const nextSubmitting = fromHttp ? false : draft.submitting;
    if (
      !shouldClearDraft &&
      draft.pendingSubmission?.commandId === submission.commandId &&
      draft.pendingSubmission?.requestSeq === submission.requestSeq &&
      draft.deliveryAttemptId === nextAttemptId &&
      draft.submitting === nextSubmitting &&
      draft.error === null &&
      draft.errorCode === null &&
      !draft.outcomeUncertain &&
      !draft.ownerUncertain &&
      !draft.notSent &&
      !draft.restartRequired
    ) {
      return;
    }
    host.writeDraft(key, {
      ...draft,
      ...IDLE_SUBMISSION_FIELDS,
      text: shouldClearDraft ? "" : draft.text,
      uploads: shouldClearDraft ? [] : draft.uploads,
      selectedSecretFileIds: shouldClearDraft ? [] : draft.selectedSecretFileIds,
      pendingSubmission: submission,
      submitting: nextSubmitting,
      deliveryAttemptId: nextAttemptId,
    });
    return;
  }

  if (outcome.kind === "not_sent") {
    const restored = restoreDraftIfClearedOnDispatch(draft, submission);
    host.writeDraft(key, {
      ...draft,
      ...IDLE_SUBMISSION_FIELDS,
      ...restored,
      error: outcome.message,
      notSent: true,
    });
    notifyClarificationSettled(host, submission, {
      kind: "not_sent",
      mode: submission.mode,
      message: outcome.message,
    });
    return;
  }

  if (outcome.kind === "owner_uncertain") {
    const restored = restoreDraftIfClearedOnDispatch(draft, submission);
    if (
      draft.pendingSubmission?.commandId === submission.commandId &&
      draft.pendingSubmission?.requestSeq === submission.requestSeq &&
      draft.deliveryAttemptId === nextAttemptId &&
      draft.submitting === false &&
      draft.ownerUncertain &&
      draft.outcomeUncertain &&
      draft.error === outcome.message &&
      draft.text === restored.text &&
      draft.uploads === restored.uploads &&
      draft.selectedSecretFileIds === restored.selectedSecretFileIds
    ) {
      return;
    }
    host.writeDraft(key, {
      ...draft,
      ...IDLE_SUBMISSION_FIELDS,
      ...restored,
      pendingSubmission: submission,
      deliveryAttemptId: nextAttemptId,
      error: outcome.message,
      outcomeUncertain: true,
      ownerUncertain: true,
    });
    return;
  }

  clearConfirmedSubmission(host, key, draft, submission);
}

export function reconcilePendingDraftWithHistory(
  host: ComposerSubmissionHost,
  key: string,
  index: HistoryCommandIndex,
): void {
  const draft = host.readDraft(key);
  const pending = draft?.pendingSubmission;
  if (!draft || !pending) {
    return;
  }
  const outcome = resolveHistorySubmissionOutcome(
    index,
    pending,
    draft.deliveryAttemptId,
  );
  if (!outcome) {
    return;
  }
  applySubmissionOutcome(host, key, draft, pending, outcome, { fromHttp: false });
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
  const sameCommand = current.pendingSubmission?.commandId === submission.commandId;
  const wasUncertain = sameCommand && current.outcomeUncertain;

  host.writeDraft(key, {
    ...current,
    ...IDLE_SUBMISSION_FIELDS,
    pendingSubmission: submission,
    submitting: true,
    deliveryAttemptId: sameCommand ? current.deliveryAttemptId : null,
    outcomeUncertain: wasUncertain,
  });

  try {
    const res = await dispatchSessionSubmission(host.api, submission);
    const latest = readMatchingPending(
      host,
      key,
      gen,
      submission.commandId,
      submission.requestSeq,
    );
    if (!latest) return res;

    const outcome = classifySubmissionResponse(res, submission.mode);
    applySubmissionOutcome(host, key, latest, submission, outcome, { fromHttp: true });
    return res;
  } catch (err) {
    const latest = readMatchingPending(
      host,
      key,
      gen,
      submission.commandId,
      submission.requestSeq,
    );
    if (!latest) return null;

    const parsed = normalizeSubmissionError(err);
    const isKeyConflict =
      err instanceof ApiError &&
      err.isConflict &&
      err.details?.reason === "idempotency_key_conflict";
    const outcomeUncertain = !isKeyConflict && (wasUncertain || parsed.isUncertain);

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
