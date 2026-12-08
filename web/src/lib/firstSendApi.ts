import type { AttachmentRef, NodeInfo, Schemas } from "../gen/client.js";

export type ValidationResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly reason: string };

const DELIVERY_STATES: ReadonlySet<string> = new Set<Schemas["DeliveryState"]>([
  "dispatching",
  "delivered",
  "not_sent",
  "uncertain",
]);

const INPUT_MODES: ReadonlySet<string> = new Set<Schemas["InputMode"]>([
  "send",
  "queue",
  "steer",
]);

/**
 * Capability check for first-send recovery endpoints. Never inferred from
 * executor/harness name, network state, or error responses.
 */
export function supportsFirstSendRecovery(
  node: Pick<NodeInfo, "supportsFirstSendRecovery"> | null | undefined,
): boolean {
  return node?.supportsFirstSendRecovery === true;
}

export type ValidatedCreateSessionResponse = Readonly<
  Pick<Schemas["CreateSessionResponse"], "commandId" | "created"> & {
    readonly session: Readonly<Pick<Schemas["Session"], "id">>;
  }
>;

export type ValidatedSubmitInputResponse = Readonly<
  Pick<
    Schemas["SubmitInputResponse"],
    | "commandId"
    | "mode"
    | "accepted"
    | "replayed"
    | "deliveryAttemptId"
    | "deliveryState"
  > & { addressed?: true }
>;

export function isDeliveryState(
  value: unknown,
): value is Schemas["DeliveryState"] {
  return typeof value === "string" && DELIVERY_STATES.has(value);
}

function isInputMode(value: unknown): value is Schemas["InputMode"] {
  return typeof value === "string" && INPUT_MODES.has(value);
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

export function validateKnownProjectsResponse(
  data: unknown,
): ValidationResult<Schemas["KnownProjectsResponse"]> {
  if (!isRecord(data) || !Array.isArray(data.paths)) {
    return { ok: false, reason: "Invalid known projects payload." };
  }
  for (const entry of data.paths) {
    if (typeof entry !== "string") {
      return { ok: false, reason: "Known projects payload contains non-string path." };
    }
  }
  return { ok: true, value: { paths: [...data.paths] } };
}

export function validateCreationReceipt(
  data: unknown,
): ValidationResult<Schemas["CreationReceipt"]> {
  if (!isRecord(data) || !isNonEmptyString(data.sessionId)) {
    return { ok: false, reason: "Invalid creation receipt payload." };
  }
  return { ok: true, value: { sessionId: data.sessionId } };
}

export function validateInputReceipt(
  data: unknown,
  expectedSessionId: string,
): ValidationResult<Schemas["InputReceipt"]> {
  if (
    !isRecord(data) ||
    !isNonEmptyString(data.sessionId) ||
    data.sessionId !== expectedSessionId ||
    !isNonEmptyString(data.deliveryAttemptId) ||
    !isDeliveryState(data.deliveryState)
  ) {
    return { ok: false, reason: "Invalid input receipt payload." };
  }
  return {
    ok: true,
    value: {
      sessionId: data.sessionId,
      deliveryAttemptId: data.deliveryAttemptId,
      deliveryState: data.deliveryState,
    },
  };
}

export function validateAttachmentRef(
  data: unknown,
  expectedAttachmentId?: string,
): ValidationResult<AttachmentRef> {
  if (
    !isRecord(data) ||
    !isNonEmptyString(data.id) ||
    (expectedAttachmentId !== undefined && data.id !== expectedAttachmentId) ||
    !isNonEmptyString(data.name) ||
    !isNonEmptyString(data.relativePath) ||
    !isNonEmptyString(data.mimeType) ||
    typeof data.sizeBytes !== "number" ||
    !Number.isInteger(data.sizeBytes) ||
    data.sizeBytes < 0 ||
    !isNonEmptyString(data.createdAt)
  ) {
    return { ok: false, reason: "Invalid attachment metadata payload." };
  }
  return {
    ok: true,
    value: {
      id: data.id,
      name: data.name,
      relativePath: data.relativePath,
      mimeType: data.mimeType,
      sizeBytes: data.sizeBytes,
      createdAt: data.createdAt,
    },
  };
}

export function validateCreateSessionResponse(
  data: unknown,
  expectedCommandId?: string,
): ValidationResult<ValidatedCreateSessionResponse> {
  if (
    !isRecord(data) ||
    !isNonEmptyString(data.commandId) ||
    (expectedCommandId !== undefined && data.commandId !== expectedCommandId) ||
    typeof data.created !== "boolean" ||
    !isRecord(data.session) ||
    !isNonEmptyString(data.session.id)
  ) {
    return { ok: false, reason: "Invalid session creation response payload." };
  }
  return {
    ok: true,
    value: {
      commandId: data.commandId,
      created: data.created,
      session: { id: data.session.id },
    },
  };
}

export function validateSubmitInputResponse(
  data: unknown,
  expectedCommandId?: string,
  expectedMode?: Schemas["InputMode"],
): ValidationResult<ValidatedSubmitInputResponse> {
  if (
    !isRecord(data) ||
    !isNonEmptyString(data.commandId) ||
    (expectedCommandId !== undefined && data.commandId !== expectedCommandId) ||
    !isInputMode(data.mode) ||
    (expectedMode !== undefined && data.mode !== expectedMode) ||
    typeof data.accepted !== "boolean" ||
    typeof data.replayed !== "boolean"
  ) {
    return { ok: false, reason: "Invalid input submission response payload." };
  }
  if (data.deliveryState !== undefined && !isDeliveryState(data.deliveryState)) {
    return { ok: false, reason: "Invalid deliveryState in input response." };
  }
  if (
    data.deliveryAttemptId !== undefined &&
    !isNonEmptyString(data.deliveryAttemptId)
  ) {
    return { ok: false, reason: "Invalid deliveryAttemptId in input response." };
  }
  return {
    ok: true,
    value: {
      commandId: data.commandId,
      mode: data.mode,
      accepted: data.accepted,
      replayed: data.replayed,
      ...(data.deliveryAttemptId !== undefined
        ? { deliveryAttemptId: data.deliveryAttemptId }
        : {}),
      ...(data.deliveryState !== undefined
        ? { deliveryState: data.deliveryState }
        : {}),
    },
  };
}
