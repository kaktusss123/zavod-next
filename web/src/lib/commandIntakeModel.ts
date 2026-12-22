import type { Schemas } from "../gen/client.js";

export const INTAKE_STORAGE_PREFIX = "zavod.command.v1.";

export type IntakeReceipt = Schemas["CommandIntakeReceipt"];
export type IntakeRequest = Schemas["CommandRequest"];

export interface IntakeAddress {
  readonly nodeId: string;
  readonly nodeEpoch: string;
  readonly commandId: string;
}

export interface IntakeUpload {
  readonly sessionId: string;
  readonly attachmentId: string;
  readonly file: File;
}

export type FrozenCommand =
  | { readonly operation: string; readonly json: string }
  | { readonly operation: "upload_attachment"; readonly upload: IntakeUpload };

export type RecoveryStatus =
  | "sending"
  | "accepted"
  | "missing"
  | "unavailable"
  | "uncertain"
  | "stale_epoch"
  | "failed"
  | "applied";

export interface CommandDescriptor {
  readonly receiptTimeoutMs?: number | null;
  readonly operation: string;
  readonly sessionId?: string;
  readonly targetLabel: string;
  readonly isDirectInput: boolean;
  readonly expectedResultId?: string;
  readonly guardedArchiveAction?: "hide" | "restore";
}

const statusValues: ReadonlySet<string> = new Set(["accepted", "applied", "failed", "uncertain"]);
const deliveryStateValues: ReadonlySet<string> = new Set(["dispatching", "delivered", "not_sent", "uncertain"]);
const sessionScopedOperations: ReadonlySet<string> = new Set([
  "change_schedule",
  "patch_session",
  "delete_session",
  "submit_input",
  "steer_session",
  "edit_queued_message",
  "delete_queued_message",
  "resume_queue",
  "stop_session",
  "restart_session",
  "respond_dialog",
  "attach_project",
  "detach_project",
  "upload_attachment",
  "create_secret_file",
  "update_secret_file",
  "delete_secret_file",
]);

export function keyOfAddress(a: IntakeAddress): string {
  return INTAKE_STORAGE_PREFIX + JSON.stringify([a.nodeId, a.nodeEpoch, a.commandId]);
}

export function addressOfKey(key: string): IntakeAddress | null {
  if (!key.startsWith(INTAKE_STORAGE_PREFIX)) return null;
  try {
    const values: unknown = JSON.parse(key.slice(INTAKE_STORAGE_PREFIX.length));
    if (
      !Array.isArray(values) ||
      values.length !== 3 ||
      values.some((v) => typeof v !== "string" || v.length === 0 || v.length > 256)
    ) {
      return null;
    }
    const [nodeId, nodeEpoch, commandId] = values as string[];
    return { nodeId, nodeEpoch, commandId };
  } catch {
    return null;
  }
}

export type NodeIntakeRoute =
  | { readonly kind: "addressed"; readonly nodeEpoch: string }
  | { readonly kind: "unsupported" }
  | { readonly kind: "unknown" };

export class IntakeRouteError extends Error {
  constructor(
    readonly kind:
      | "unknown_node"
      | "unsupported_node"
      | "unverified_receipt"
      | "stale_epoch"
      | "command_conflict"
      | "command_uncertain",
    message: string,
  ) {
    super(message);
    this.name = "IntakeRouteError";
  }
}

export function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}

/**
 * Takes the trailing random bits of UUIDv7 (or short IDs verbatim) so two IDs
 * generated in the same millisecond remain visually distinct.
 */
export function idTail(value: string): string {
  return value.length <= 8 ? value : value.slice(-8);
}

export function isFinalCloseStatus(status: RecoveryStatus): boolean {
  return status === "applied" || status === "failed" || status === "stale_epoch" || status === "uncertain";
}

export function isLostInvite(receipt: IntakeReceipt): boolean {
  return receipt.operation === "create_peer_invite" && receipt.state === "applied" && !receipt.peerInvite;
}

export function isDirectInput(
  descriptor: CommandDescriptor | undefined,
  receipt: IntakeReceipt | undefined,
): boolean {
  if (descriptor !== undefined) return descriptor.isDirectInput;
  const op = receipt?.operation;
  if (op === "steer_session" || op === "respond_dialog") return true;
  if (op === "submit_input") return !isNonEmptyString(receipt?.resultId);
  return false;
}

export function targetLabelFor(
  address: IntakeAddress,
  descriptor: CommandDescriptor | undefined,
  receipt: IntakeReceipt | undefined,
): string {
  const cmdTag = `#${idTail(address.commandId)}`;
  if (descriptor) {
    return descriptor.targetLabel.includes(cmdTag)
      ? descriptor.targetLabel
      : `${descriptor.targetLabel} · ${cmdTag}`;
  }
  if (receipt?.sessionId) return `задача ${idTail(receipt.sessionId)} · ${cmdTag}`;
  if (receipt?.resultId) return `#${idTail(receipt.resultId)} · ${cmdTag}`;
  return `команда ${cmdTag}`;
}

export function sameFrozenCommand(left: FrozenCommand, right: FrozenCommand): boolean {
  if ("json" in left && "json" in right) return left.json === right.json;
  return (
    "upload" in left &&
    "upload" in right &&
    left.upload.sessionId === right.upload.sessionId &&
    left.upload.attachmentId === right.upload.attachmentId &&
    left.upload.file === right.upload.file
  );
}

export function describeIntakeUpload(
  upload: IntakeUpload,
  sessionLabel: string,
): CommandDescriptor {
  return {
    operation: "upload_attachment",
    receiptTimeoutMs: null,
    sessionId: upload.sessionId,
    targetLabel: `${sessionLabel} · #${idTail(upload.attachmentId)}`,
    isDirectInput: false,
    expectedResultId: upload.attachmentId,
  };
}

export function describeIntakeRequest(
  request: IntakeRequest,
  getSessionLabel: (sessionId: string) => string,
): CommandDescriptor {
  switch (request.operation) {
    case "create_session":
      return {
        operation: request.operation,
        // Git preparation precedes the first receipt, including the peer hop.
        receiptTimeoutMs:
          request.body.syncRepos || Object.keys(request.body.baseByProject ?? {}).length
            ? 135_000
            : undefined,
        targetLabel: request.body.title?.trim() || "новая задача",
        isDirectInput: false,
      };
    case "patch_session":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: getSessionLabel(request.sessionId),
        isDirectInput: false,
        guardedArchiveAction: request.body.guardedArchive?.action,
      };
    case "submit_input":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: getSessionLabel(request.sessionId),
        isDirectInput: request.body.mode !== "queue",
      };
    case "steer_session":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: getSessionLabel(request.sessionId),
        isDirectInput: true,
      };
    case "respond_dialog":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: `${getSessionLabel(request.sessionId)} · #${idTail(request.body.requestId)}`,
        isDirectInput: true,
      };
    case "edit_queued_message":
    case "delete_queued_message":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: `${getSessionLabel(request.sessionId)} · #${idTail(request.body.id)}`,
        isDirectInput: false,
      };
    case "detach_project":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: `${getSessionLabel(request.sessionId)} · #${idTail(request.body.bindingId)}`,
        isDirectInput: false,
      };
    case "create_secret_file":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: `${getSessionLabel(request.sessionId)} · ${request.body.name.trim() || "секретный файл"}`,
        isDirectInput: false,
        expectedResultId: request.body.secretId,
      };
    case "update_secret_file":
    case "delete_secret_file":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: `${getSessionLabel(request.sessionId)} · #${idTail(request.body.secretId)}`,
        isDirectInput: false,
        expectedResultId: request.body.secretId,
      };
    case "change_schedule":
    case "delete_session":
    case "resume_queue":
    case "stop_session":
    case "restart_session":
    case "attach_project":
      return {
        operation: request.operation,
        sessionId: request.sessionId,
        targetLabel: getSessionLabel(request.sessionId),
        isDirectInput: false,
      };
    case "create_peer_invite":
      return {
        operation: request.operation,
        targetLabel: request.body.name.trim() || "новое приглашение",
        isDirectInput: false,
      };
    case "revoke_peer_invite":
      return {
        operation: request.operation,
        targetLabel: `приглашение #${idTail(request.body.inviteId)}`,
        isDirectInput: false,
      };
    case "connect_peer":
      return {
        operation: request.operation,
        targetLabel: request.body.name?.trim() || "подключение узла",
        isDirectInput: false,
      };
    case "disconnect_peer":
      return {
        operation: request.operation,
        targetLabel: `узел ${request.body.peerId}`,
        isDirectInput: false,
      };
  }
}

function isValidPeerInvite(invite: NonNullable<IntakeReceipt["peerInvite"]>, expectedId?: string): boolean {
  return (
    typeof invite === "object" &&
    invite !== null &&
    isNonEmptyString(invite.id) &&
    (expectedId === undefined || invite.id === expectedId) &&
    isNonEmptyString(invite.name) &&
    isNonEmptyString(invite.token) &&
    isNonEmptyString(invite.expiresAt)
  );
}

/**
 * Validates receipt shape and operation-required fields before observing
 * the outcome or clearing the persisted command address.
 */
export function validateIntakeReceipt(
  address: IntakeAddress,
  receipt: IntakeReceipt,
  options: {
    operation?: string;
    descriptor?: CommandDescriptor;
    fromLookup?: boolean;
  } = {},
): IntakeReceipt {
  const { operation, descriptor, fromLookup = false } = options;
  if (
    !receipt ||
    typeof receipt !== "object" ||
    receipt.nodeId !== address.nodeId ||
    receipt.nodeEpoch !== address.nodeEpoch ||
    receipt.commandId !== address.commandId ||
    !isNonEmptyString(receipt.operation) ||
    (operation !== undefined && operation !== receipt.operation) ||
    !statusValues.has(receipt.state) ||
    typeof receipt.replayed !== "boolean"
  ) {
    throw new Error("Unexpected command receipt");
  }
  if (
    (receipt.sessionId !== undefined && !isNonEmptyString(receipt.sessionId)) ||
    (receipt.resultId !== undefined && !isNonEmptyString(receipt.resultId)) ||
    (receipt.deliveryAttemptId !== undefined && !isNonEmptyString(receipt.deliveryAttemptId)) ||
    (receipt.deliveryState !== undefined && !deliveryStateValues.has(receipt.deliveryState)) ||
    (receipt.seq !== undefined &&
      (typeof receipt.seq !== "number" || !Number.isSafeInteger(receipt.seq) || receipt.seq < 0)) ||
    (receipt.targetDeleted !== undefined && typeof receipt.targetDeleted !== "boolean")
  ) {
    throw new Error("Unexpected command receipt");
  }
  // A GET lookup must never be trusted as carrying a one-time invitation token.
  if (fromLookup && receipt.peerInvite !== undefined) {
    throw new Error("Unexpected command receipt");
  }
  if (descriptor?.sessionId !== undefined && receipt.sessionId !== descriptor.sessionId) {
    throw new Error("Unexpected command receipt");
  }
  if (sessionScopedOperations.has(receipt.operation) && !isNonEmptyString(receipt.sessionId)) {
    throw new Error("Unexpected command receipt");
  }

  const applied = receipt.state === "applied";
  const alive = receipt.targetDeleted !== true;

  switch (receipt.operation) {
    case "create_session":
      if (applied && !isNonEmptyString(receipt.sessionId)) {
        throw new Error("Unexpected command receipt");
      }
      break;
    case "patch_session":
      if (applied && alive && descriptor?.guardedArchiveAction !== undefined) {
        if (typeof receipt.seq !== "number" || !Number.isSafeInteger(receipt.seq) || receipt.seq <= 0) {
          throw new Error("Unexpected command receipt");
        }
        if (descriptor.guardedArchiveAction === "hide" && !isNonEmptyString(receipt.acceptedAt)) {
          throw new Error("Unexpected command receipt");
        }
      }
      break;
    case "change_schedule":
      if (applied && alive && (typeof receipt.seq !== "number" || !Number.isSafeInteger(receipt.seq) || receipt.seq <= 0)) {
        throw new Error("Unexpected command receipt");
      }
      break;
    case "delete_session":
      if (applied && receipt.targetDeleted !== true) {
        throw new Error("Unexpected command receipt");
      }
      break;
    case "submit_input":
      if (descriptor?.isDirectInput === false) {
        if (applied && alive && !isNonEmptyString(receipt.resultId)) {
          throw new Error("Unexpected command receipt");
        }
      } else if (alive && isDirectInput(descriptor, receipt)) {
        if (!isNonEmptyString(receipt.deliveryAttemptId) || receipt.deliveryState === undefined) {
          throw new Error("Unexpected command receipt");
        }
      }
      break;
    case "steer_session":
    case "respond_dialog":
      if (alive && (!isNonEmptyString(receipt.deliveryAttemptId) || receipt.deliveryState === undefined)) {
        throw new Error("Unexpected command receipt");
      }
      break;
    case "upload_attachment":
      if (applied && alive) {
        if (!isNonEmptyString(receipt.resultId)) throw new Error("Unexpected command receipt");
        if (descriptor?.expectedResultId !== undefined && receipt.resultId !== descriptor.expectedResultId) {
          throw new Error("Unexpected command receipt");
        }
      }
      break;
    case "create_peer_invite":
      if (applied && !isNonEmptyString(receipt.resultId)) {
        throw new Error("Unexpected command receipt");
      }
      if (receipt.peerInvite !== undefined && !isValidPeerInvite(receipt.peerInvite, receipt.resultId)) {
        throw new Error("Unexpected command receipt");
      }
      break;
    case "connect_peer":
      if (applied && !isNonEmptyString(receipt.resultId)) {
        throw new Error("Unexpected command receipt");
      }
      break;
  }
  return receipt;
}
