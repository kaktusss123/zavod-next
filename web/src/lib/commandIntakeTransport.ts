import type { Schemas } from "../gen/client.js";
import type {
  CommandIntake,
  FrozenCommand,
  IntakeAddress,
  IntakeReceipt,
} from "./commandIntake.svelte.js";
import type { ValidatedSubmitInputResponse } from "./firstSendApi.js";

export interface IntakeHttpDeps {
  readonly requestJson: <T>(path: string, init?: RequestInit) => Promise<T>;
  readonly errorStatus: (error: unknown) => number;
  readonly createConflictError: (message: string) => Error;
  readonly createUncertainError: (message: string) => Error;
}

export interface IntakeApiAdapter {
  applied(
    receipt: IntakeReceipt,
    options?: { readonly maxWaitMs?: number },
  ): Promise<IntakeReceipt>;
  submissionReceipt(
    receipt: IntakeReceipt,
    mode: Schemas["InputMode"],
  ): ValidatedSubmitInputResponse;
}

export function commandIntakePath({ nodeId, nodeEpoch, commandId }: IntakeAddress): string {
  return `/api/nodes/${encodeURIComponent(nodeId)}/commands/${encodeURIComponent(nodeEpoch)}/${encodeURIComponent(commandId)}`;
}

/**
 * Wires a CommandIntake instance onto the caller's single JSON transport and
 * exposes receipt waiting without duplicating fetch/error handling.
 */
export function createIntakeApiAdapter(
  intake: CommandIntake,
  deps: IntakeHttpDeps,
): IntakeApiAdapter {
  intake.configure({
    async submit(address: IntakeAddress, command: FrozenCommand, signal: AbortSignal) {
      const path = commandIntakePath(address);
      if ("json" in command) {
        return deps.requestJson<IntakeReceipt>(path, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: command.json,
          signal,
          cache: "no-store",
        });
      }
      const { sessionId, attachmentId, file } = command.upload;
      const form = new FormData();
      form.append("file", file);
      return deps.requestJson<IntakeReceipt>(
        `${path}/uploads/${encodeURIComponent(sessionId)}/${encodeURIComponent(attachmentId)}`,
        { method: "PUT", body: form, signal, cache: "no-store" },
      );
    },
    lookup(address: IntakeAddress) {
      return deps.requestJson<IntakeReceipt>(commandIntakePath(address), {
        method: "GET",
        cache: "no-store",
        signal: AbortSignal.timeout(3500),
      });
    },
    errorStatus: deps.errorStatus,
  });

  return {
    async applied(
      receipt: IntakeReceipt,
      options?: { readonly maxWaitMs?: number },
    ): Promise<IntakeReceipt> {
      const current =
        receipt.state === "accepted"
          ? await intake.waitForResult(receipt, options)
          : receipt;
      if (current.state === "applied") return current;
      if (current.state === "failed") {
        if (current.operation === "connect_peer") {
          switch (current.reason) {
            case "peer_key_mismatch":
              throw deps.createConflictError("Ключ узла не совпадает с приглашением. Проверьте адрес и получите новое приглашение на нужной машине.");
            case "peer_unreachable":
              throw deps.createConflictError("Узел недоступен. Проверьте адрес и порт, а также доступ к сети удалённой машины.");
            case "invitation_rejected":
              throw deps.createConflictError("Узел отклонил приглашение. Проверьте адрес и срок действия приглашения.");
          }
        }
        throw deps.createConflictError("Владелец подтвердил, что действие не выполнено.");
      }
      throw deps.createUncertainError("Команда принята. Результат пока не подтверждён.");
    },
    submissionReceipt(
      receipt: IntakeReceipt,
      mode: Schemas["InputMode"],
    ): ValidatedSubmitInputResponse {
      return {
        commandId: receipt.commandId,
        mode,
        accepted: true,
        replayed: receipt.replayed,
        deliveryAttemptId: receipt.deliveryAttemptId,
        deliveryState: receipt.deliveryState,
      };
    },
  };
}
