import type { Capabilities } from "../gen/client.js";

export type CatalogModel = Capabilities["models"][number];

export interface ProviderModelGroup {
  readonly provider: string | null;
  readonly models: readonly CatalogModel[];
}

/**
 * Extracts a model's provider identifier.
 * Prefers the explicit `provider` field returned by the node; falls back to the
 * leading `provider/` segment of `id` only for legacy Pi nodes that omit `provider`.
 */
export function resolveModelProvider(
  modelOrId: Pick<CatalogModel, "id" | "provider"> | string | null | undefined,
  harness: string | null | undefined,
): string | null {
  if (!modelOrId) return null;

  if (typeof modelOrId !== "string") {
    const explicit = modelOrId.provider?.trim();
    if (explicit) return explicit;
  }

  if (harness !== "pi") return null;

  const id = typeof modelOrId === "string" ? modelOrId.trim() : modelOrId.id.trim();
  const slash = id.indexOf("/");
  if (slash <= 0 || slash === id.length - 1) return null;
  return id.slice(0, slash);
}

/**
 * Returns unique non-empty providers in their first-seen catalog order.
 */
export function extractProviderOrder(
  models: readonly CatalogModel[],
  harness: string | null | undefined,
): readonly string[] {
  const seen = new Set<string>();
  const order: string[] = [];
  for (const model of models) {
    const provider = resolveModelProvider(model, harness);
    if (provider && !seen.has(provider)) {
      seen.add(provider);
      order.push(provider);
    }
  }
  return order;
}

/**
 * Multi-token case-insensitive search matching across provider, displayName, and exact model id.
 */
export function matchesModelSearch(
  model: CatalogModel,
  query: string,
  harness: string | null | undefined,
): boolean {
  const trimmed = query.trim().toLowerCase();
  if (!trimmed) return true;
  const tokens = trimmed.split(/\s+/);
  const provider = resolveModelProvider(model, harness)?.toLowerCase() ?? "";
  const displayName = model.displayName.toLowerCase();
  const id = model.id.toLowerCase();
  return tokens.every(
    (token) =>
      provider.includes(token) || displayName.includes(token) || id.includes(token),
  );
}

/**
 * Counts how many models belong to each provider in the given list.
 */
export function countModelsByProvider(
  models: readonly CatalogModel[],
  harness: string | null | undefined,
): Readonly<Record<string, number>> {
  const counts: Record<string, number> = Object.create(null);
  for (const model of models) {
    const provider = resolveModelProvider(model, harness);
    if (provider) {
      counts[provider] = (counts[provider] ?? 0) + 1;
    }
  }
  return counts;
}

/**
 * Groups models by provider while preserving first-seen provider and per-provider model order.
 */
export function groupModelsByProvider(
  models: readonly CatalogModel[],
  harness: string | null | undefined,
): readonly ProviderModelGroup[] {
  const byProvider = new Map<string, CatalogModel[]>();
  const order: string[] = [];
  const ungrouped: CatalogModel[] = [];

  for (const model of models) {
    const provider = resolveModelProvider(model, harness);
    if (!provider) {
      ungrouped.push(model);
      continue;
    }
    let bucket = byProvider.get(provider);
    if (!bucket) {
      bucket = [];
      byProvider.set(provider, bucket);
      order.push(provider);
    }
    bucket.push(model);
  }

  const groups: ProviderModelGroup[] = order.map((provider) => ({
    provider,
    models: byProvider.get(provider) ?? [],
  }));
  if (ungrouped.length > 0) {
    groups.push({ provider: null, models: ungrouped });
  }
  return groups;
}
