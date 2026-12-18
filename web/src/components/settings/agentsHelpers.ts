import type { Capabilities, Schemas } from "../../gen/client.js";
import {
  normalizePermissionRulesRecord,
  type HarnessPermissionRules,
} from "../../stores/preferences.svelte.js";

const BASE_HARNESSES = ["codex", "agy", "pi"] as const;

export function buildOrderedHarnessIds(input: {
  readonly capabilities?: readonly Capabilities[] | null;
  readonly modes: Readonly<Record<string, string>>;
  readonly rules: Readonly<Record<string, HarnessPermissionRules>>;
  readonly launchHarnesses: readonly string[];
}): readonly string[] {
  const ordered: string[] = [...BASE_HARNESSES];
  const extras: string[] = [];
  const addExtra = (h: string): void => {
    const key = h.toLowerCase();
    if (!ordered.includes(key) && !extras.includes(key)) extras.push(key);
  };
  for (const cap of input.capabilities ?? []) addExtra(cap.harness);
  for (const h of Object.keys(input.modes)) addExtra(h);
  for (const h of Object.keys(input.rules)) addExtra(h);
  for (const h of input.launchHarnesses) addExtra(h);
  return [...ordered, ...extras.sort()];
}

export function extractLegacyAgyRules(
  rulesMap: Readonly<Record<string, HarnessPermissionRules>>,
): readonly { readonly kind: "allow" | "deny"; readonly pattern: string }[] {
  const entry = rulesMap["agy"];
  if (!entry) return [];
  return [
    ...entry.deny.map((pattern) => ({ kind: "deny" as const, pattern })),
    ...entry.allow.map((pattern) => ({ kind: "allow" as const, pattern })),
  ];
}

export function withUpdatedRemoteMode(
  current: Schemas["NodeSettings"],
  harness: string,
  mode: string,
): Schemas["NodeSettings"] {
  return {
    ...current,
    harnessDefaultModes: { ...(current.harnessDefaultModes ?? {}), [harness]: mode },
  };
}

export function withAddedRemoteRule(
  current: Schemas["NodeSettings"],
  harness: string,
  kind: "allow" | "deny",
  pattern: string,
): Schemas["NodeSettings"] {
  const prevMap = normalizePermissionRulesRecord(current.permissionRules);
  const cur = prevMap[harness] ?? { allow: [], deny: [] };
  const nextEntry: HarnessPermissionRules = {
    allow: kind === "allow" ? [...cur.allow, pattern] : [...cur.allow],
    deny: kind === "deny" ? [...cur.deny, pattern] : [...cur.deny],
  };
  const out: Record<string, { allow: string[]; deny: string[] }> = {};
  for (const [k, v] of Object.entries({ ...prevMap, [harness]: nextEntry })) {
    out[k] = { allow: [...v.allow], deny: [...v.deny] };
  }
  return { ...current, permissionRules: out };
}

export function withRemovedRemoteRule(
  current: Schemas["NodeSettings"],
  harness: string,
  kind: "allow" | "deny",
  pattern: string,
): Schemas["NodeSettings"] {
  const prevMap = normalizePermissionRulesRecord(current.permissionRules);
  const cur = prevMap[harness] ?? { allow: [], deny: [] };
  const nextAllow = kind === "allow" ? cur.allow.filter((p) => p !== pattern) : [...cur.allow];
  const nextDeny = kind === "deny" ? cur.deny.filter((p) => p !== pattern) : [...cur.deny];
  const out: Record<string, { allow: string[]; deny: string[] }> = {};
  for (const [k, v] of Object.entries(prevMap)) {
    if (k === harness) continue;
    out[k] = { allow: [...v.allow], deny: [...v.deny] };
  }
  if (nextAllow.length > 0 || nextDeny.length > 0) {
    out[harness] = { allow: nextAllow, deny: nextDeny };
  }
  return { ...current, permissionRules: out };
}
