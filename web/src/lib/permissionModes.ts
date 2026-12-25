import type { Capabilities, Schemas } from "../gen/client.js";

export type PermissionModeKind = Schemas["PermissionModeKind"];
export type PermissionModeKindsMap = Capabilities["permissionModeKinds"];

export type PermissionModeIconName =
  | "pencil-line"
  | "shield-off"
  | "sparkles"
  | "list-checks"
  | "lock-keyhole"
  | "shield";

export interface PermissionModeMeta {
  readonly label: string;
  readonly description: string;
  readonly icon: PermissionModeIconName;
  readonly elevated: boolean;
  readonly warmAccent: boolean;
}

interface PermissionModeKindSpec {
  readonly label: string;
  readonly description: string;
  readonly icon: PermissionModeIconName;
  readonly defaultEligible: boolean;
  readonly elevated: boolean;
  readonly warmAccent: boolean;
}

const PERMISSION_MODE_KINDS: Readonly<Record<PermissionModeKind, PermissionModeKindSpec>> = {
  read_only: {
    label: "Только чтение",
    description: "Без записи; изменения и команды по запросу",
    icon: "lock-keyhole",
    defaultEligible: false,
    elevated: false,
    warmAccent: false,
  },
  workspace_on_request: {
    label: "В проекте",
    description: "Правки и команды в песочнице проекта; выход наружу с запросом",
    icon: "pencil-line",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  workspace_untrusted: {
    label: "С проверкой",
    description: "Запись в проекте, команды с запросом",
    icon: "lock-keyhole",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  unrestricted: {
    label: "Полный доступ",
    description: "Команды и запись без песочницы и подтверждений",
    icon: "shield-off",
    defaultEligible: false,
    elevated: true,
    warmAccent: true,
  },
  manual: {
    label: "По умолчанию",
    description: "Запрашивает разрешение на действия",
    icon: "lock-keyhole",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  accept_edits: {
    label: "Автоправки",
    description: "Правки без запроса, если разрешены политикой. Команды с подтверждением",
    icon: "pencil-line",
    defaultEligible: false,
    elevated: false,
    warmAccent: false,
  },
  automatic: {
    label: "Авто",
    description: "Агент оценивает риск действий. Политика может потребовать подтверждение или запретить действие",
    icon: "sparkles",
    defaultEligible: false,
    elevated: true,
    warmAccent: false,
  },
  zavod_auto_approve: {
    label: "Автоподтверждение",
    description: "Завод отвечает «Разрешить один раз» даже на запросы Ask. Запреты agy сохраняются.",
    icon: "shield-off",
    defaultEligible: false,
    elevated: true,
    warmAccent: true,
  },
  plan: {
    label: "План",
    description: "Без выполнения команд и правок",
    icon: "list-checks",
    defaultEligible: false,
    elevated: false,
    warmAccent: false,
  },
};

export function isPermissionModeKind(value: unknown): value is PermissionModeKind {
  return typeof value === "string" && Object.hasOwn(PERMISSION_MODE_KINDS, value);
}

export function getPermissionModeKind(
  kinds: PermissionModeKindsMap,
  mode: string | null | undefined,
): PermissionModeKind | null {
  if (!kinds || !mode || !Object.hasOwn(kinds, mode)) return null;
  const raw = kinds[mode];
  return isPermissionModeKind(raw) ? raw : null;
}

export function pickDefaultPermissionMode(
  cap: Capabilities | null | undefined,
  preferredPermissionModes?: Readonly<Record<string, string>>,
): { readonly mode: string; readonly kind: PermissionModeKind } | null {
  if (!cap) return null;
  const preferred = preferredPermissionModes?.[cap.harness]?.trim();
  if (preferred && cap.permissionModes.includes(preferred)) {
    const kind = getPermissionModeKind(cap.permissionModeKinds, preferred);
    if (kind !== null) {
      return { mode: preferred, kind };
    }
  }
  const nativeDefault = cap.defaultPermissionMode;
  if (nativeDefault && cap.permissionModes.includes(nativeDefault)) {
    const kind = getPermissionModeKind(cap.permissionModeKinds, nativeDefault);
    if (kind !== null && kind !== "zavod_auto_approve") {
      return { mode: nativeDefault, kind };
    }
  }
  for (const mode of cap.permissionModes) {
    const kind = getPermissionModeKind(cap.permissionModeKinds, mode);
    if (kind !== null && PERMISSION_MODE_KINDS[kind].defaultEligible) {
      return { mode, kind };
    }
  }
  return null;
}

export function canCarryOverPermissionMode(
  mode: string | null,
  expectedKind: PermissionModeKind | null,
  nextCap: Capabilities,
): boolean {
  if (!mode || expectedKind === null || !nextCap.permissionModes.includes(mode)) {
    return false;
  }
  if (PERMISSION_MODE_KINDS[expectedKind].elevated) return false;
  return getPermissionModeKind(nextCap.permissionModeKinds, mode) === expectedKind;
}

export function hasPermissionModeMetadataConflict(
  mode: string | null,
  expectedKind: PermissionModeKind | null,
  cap: Capabilities | null | undefined,
): boolean {
  if (!mode || !cap || !cap.permissionModes.includes(mode)) return false;
  return getPermissionModeKind(cap.permissionModeKinds, mode) !== expectedKind;
}

export function getPermissionModeMeta(
  mode: string,
  kinds?: PermissionModeKindsMap,
): PermissionModeMeta {
  const kind = getPermissionModeKind(kinds, mode);
  if (kind === null) {
    return {
      label: mode,
      description: "Режим среды",
      icon: "shield",
      elevated: false,
      warmAccent: false,
    };
  }
  const spec = PERMISSION_MODE_KINDS[kind];
  return {
    label: spec.label,
    description: spec.description,
    icon: spec.icon,
    elevated: spec.elevated,
    warmAccent: spec.warmAccent,
  };
}

const PERMISSION_MODE_STRICTNESS_RANK: Readonly<Record<PermissionModeKind, number>> = {
  plan: 0,
  read_only: 0,
  manual: 1,
  workspace_untrusted: 2,
  accept_edits: 2,
  workspace_on_request: 3,
  automatic: 4,
  zavod_auto_approve: 5,
  unrestricted: 6,
};

/**
 * Selects a permission mode supported by targetCap without silently escalating
 * privileges relative to sourceMode on sourceCap. Mirrors backend handoff
 * permission-mode resolution so the draft preview matches what the server commits.
 */
export function resolveHandoffPermissionMode(
  sourceMode: string | null | undefined,
  sourceCap: Capabilities | null | undefined,
  targetCap: Capabilities | null | undefined,
): string | null {
  if (!targetCap) return null;
  if (targetCap.permissionModes.length === 0) {
    return targetCap.defaultPermissionMode ?? null;
  }

  const sourceKind = getPermissionModeKind(sourceCap?.permissionModeKinds, sourceMode);
  if (sourceKind !== null) {
    const sourceRank = PERMISSION_MODE_STRICTNESS_RANK[sourceKind];
    // 1. Exact PermissionModeKind match on target.
    for (const mode of targetCap.permissionModes) {
      if (getPermissionModeKind(targetCap.permissionModeKinds, mode) === sourceKind) {
        return mode;
      }
    }
    // 2. Least-restrictive mode on target that does not exceed sourceRank
    //    (never auto-opting into zavod_auto_approve unless source was zavod_auto_approve),
    //    falling back to the strictest available ranked mode when all target modes
    //    exceed sourceRank.
    let bestMode: string | null = null;
    let bestRank = -1;
    let strictestMode: string | null = null;
    let strictestRank = Infinity;
    for (const mode of targetCap.permissionModes) {
      const kind = getPermissionModeKind(targetCap.permissionModeKinds, mode);
      if (kind === null) continue;
      if (kind === "zavod_auto_approve" && sourceKind !== "zavod_auto_approve") {
        continue;
      }
      const rank = PERMISSION_MODE_STRICTNESS_RANK[kind];
      if (rank < strictestRank) {
        strictestRank = rank;
        strictestMode = mode;
      }
      if (rank > sourceRank) continue;
      if (rank > bestRank) {
        bestRank = rank;
        bestMode = mode;
      }
    }
    if (bestMode !== null) {
      return bestMode;
    }
    if (strictestMode !== null) {
      return strictestMode;
    }
  }

  if (
    targetCap.defaultPermissionMode &&
    targetCap.permissionModes.includes(targetCap.defaultPermissionMode)
  ) {
    return targetCap.defaultPermissionMode;
  }
  return pickDefaultPermissionMode(targetCap)?.mode ?? targetCap.defaultPermissionMode ?? null;
}
