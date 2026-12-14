import type { Schemas } from "../gen/client.js";
import { ApiError, type AgySharedApi } from "./api.js";
import type { PermissionDialogSpec } from "./permissionDialogs.js";

export type SharedPermissions = Schemas["AgySharedPermissions"];
export const sharedKinds = ["allow", "ask", "deny"] as const;
export type SharedKind = (typeof sharedKinds)[number];

export function canEditShared(api?: AgySharedApi): api is Required<AgySharedApi> {
  return !!api?.getAgySharedPermissions && !!api.updateAgySharedPermissions;
}

// Only offer boundaries for plain words. Shell syntax, templates and
// credential-like arguments must not become persistent rules from the card.
export function sharedCommandChoice(spec: PermissionDialogSpec) {
  const { command } = spec;
  if (
    spec.mode !== "verified_confirm" || spec.secretBlocked || spec.hasDiscrepancy ||
    spec.actionKind !== "execute" || !command || command !== spec.permissionMeta?.command ||
    !/^[\w./+-]+(?: [\w./+:,=-]+)*$/.test(command) ||
    /(?:^|[\s_-])(?:password|passwd|secret|token|credential|authorization|api[_-]?key)(?=$|[\s=_-])/i.test(command)
  ) return null;

  const once = spec.options.filter((option) => option.kind === "allow_once");
  const choice = once[0];
  if (
    once.length !== 1 || !choice.verified || choice.requiresConfirmation ||
    choice.meta?.nativeKind !== "allow_once" || choice.answer.decision !== "approved"
  ) return null;
  return { command, choice };
}

export function isCommandPrefix(command: string, prefix: string): boolean {
  return prefix.length > 0 && (command === prefix || command.startsWith(prefix + " "));
}

export function sharedError(error: unknown, saving: boolean): string {
  if (error instanceof ApiError) {
    if (error.status === 409) return "Правила изменились. Проверьте Shared и повторите сохранение.";
    if (error.status === 400 && saving) return "Проверьте формат правила и повторы в списке.";
    if (error.status === 503) return "Узел недоступен. Повторите, когда он появится в сети.";
  }
  return saving
    ? "Не удалось подтвердить запись. Проверьте правила Shared перед повтором."
    : "Не удалось загрузить правила Shared. Повторите попытку.";
}

// Replace only the selected list from a particular profile revision.
export function updateSharedList(
  api: Required<AgySharedApi>,
  nodeId: string,
  current: SharedPermissions,
  kind: SharedKind,
  rules: string[],
): Promise<SharedPermissions> {
  const { version, allow, ask, deny } = current;
  return api.updateAgySharedPermissions(nodeId, {
    expectedVersion: version, allow, ask, deny, [kind]: rules,
  });
}
