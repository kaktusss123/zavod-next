import type { AttachmentRef, Schemas } from "../gen/client.js";

export type ValidationResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly reason: string };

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
  >
>;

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
