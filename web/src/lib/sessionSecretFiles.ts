import type { Schemas } from "../gen/client.js";

export type SecretFile = Schemas["SecretFile"];
export type SecretFileRef = Schemas["SecretFileRef"];

export const MAX_SECRET_NAME_LEN = 120;

export function isSecretFileExpired(
  item: Pick<SecretFile, "keepUntilDeleted" | "expiresAt">,
  nowMs: number = Date.now(),
): boolean {
  if (item.keepUntilDeleted || !item.expiresAt) return false;
  const expiresMs = Date.parse(item.expiresAt);
  if (Number.isNaN(expiresMs)) return false;
  return nowMs >= expiresMs;
}

export function formatSecretRetention(
  item: Pick<SecretFile, "keepUntilDeleted" | "expiresAt">,
  nowMs: number = Date.now(),
): string {
  if (item.keepUntilDeleted || !item.expiresAt) {
    return "До удаления";
  }
  const expiresMs = Date.parse(item.expiresAt);
  if (Number.isNaN(expiresMs)) {
    return "Срок неизвестен";
  }
  const remainingMs = expiresMs - nowMs;
  if (remainingMs <= 0) {
    return "Истёк";
  }
  const totalMinutes = Math.ceil(remainingMs / 60_000);
  if (totalMinutes < 60) {
    return `Осталось ${totalMinutes} мин`;
  }
  const hours = Math.floor(totalMinutes / 60);
  const minutes = totalMinutes % 60;
  if (minutes === 0) {
    return `Осталось ${hours} ч`;
  }
  return `Осталось ${hours} ч ${minutes} мин`;
}

export function validateSecretDraft(
  rawName: string,
  value: string,
): { readonly ok: true; readonly name: string } | { readonly ok: false; readonly error: string } {
  const name = rawName.trim();
  if (!name) {
    return { ok: false, error: "Укажите открытое название ключа." };
  }
  if (name.length > MAX_SECRET_NAME_LEN) {
    return {
      ok: false,
      error: `Название не должно превышать ${MAX_SECRET_NAME_LEN} символов.`,
    };
  }
  if (value.length === 0) {
    return { ok: false, error: "Введите значение секрета." };
  }
  return { ok: true, name };
}

export function pruneSelectedSecretIds(
  selectedIds: readonly string[],
  activeItems: readonly SecretFile[],
  nowMs: number = Date.now(),
): string[] {
  if (selectedIds.length === 0) return [];
  const active = new Set(
    activeItems
      .filter((item) => !isSecretFileExpired(item, nowMs))
      .map((item) => item.id),
  );
  return selectedIds.filter((id) => active.has(id));
}

export function formatSecretSourceLabel(item: Pick<SecretFile, "sourceKind" | "sourceRef">): string | null {
  if (item.sourceKind !== "tool_output") return null;
  return item.sourceRef ? `Из результата инструмента (${item.sourceRef})` : "Из результата инструмента";
}
