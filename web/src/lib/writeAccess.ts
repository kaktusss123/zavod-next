import type { ErrorCode, NodeInfo } from "../gen/client.js";
import type { WSConnectionStatus } from "../stores/ws.svelte.js";
import type { NodeIntakeRoute } from "./commandIntakeModel.js";

/**
 * Returns a human-readable reason why session writes are currently blocked,
 * or `null` when the session is writable. Missing node metadata does not
 * imply the node is offline.
 */
export function getSessionWriteDisabledReason(input: {
  readonly nodeState?: NodeInfo["state"];
  readonly wsStatus: WSConnectionStatus;
  readonly resyncing: boolean;
  readonly subscriptionError: ErrorCode | "connection_unavailable" | null;
  readonly intakeRoute?: NodeIntakeRoute | null;
}): string | null {
  if (
    input.nodeState === "offline" ||
    input.subscriptionError === "node_offline"
  ) {
    return "Unavailable while node is offline";
  }
  if (
    input.wsStatus !== "connected" ||
    input.subscriptionError === "connection_unavailable"
  ) {
    return "Unavailable while reconnecting to the server";
  }
  if (input.resyncing) {
    return "Unavailable while resyncing session";
  }
  if (input.subscriptionError !== null) {
    return "Unavailable while session is read-only";
  }
  if (input.nodeState !== "online") {
    return "Waiting for node status";
  }
  if (input.intakeRoute?.kind === "unsupported") {
    return "Машина не поддерживает защищённый приём команд — доступен только просмотр";
  }
  return null;
}
