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
  workspace_on_request: {
    label: "По запросу",
    description: "Запись в проекте. Выход за границы требует согласия",
    icon: "pencil-line",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  workspace_untrusted: {
    label: "С проверкой",
    description: "Запись в проекте. Подтверждение для неизвестных команд",
    icon: "lock-keyhole",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  unrestricted: {
    label: "Полный доступ",
    description: "Команды и запись вне проекта без подтверждения",
    icon: "shield-off",
    defaultEligible: false,
    elevated: true,
    warmAccent: true,
  },
  manual: {
    label: "По умолчанию",
    description: "Среда может запросить разрешение на конкретное действие",
    icon: "pencil-line",
    defaultEligible: true,
    elevated: false,
    warmAccent: false,
  },
  automatic: {
    label: "Авто",
    description: "Среда сама разрешает часть операций",
    icon: "sparkles",
    defaultEligible: false,
    elevated: true,
    warmAccent: false,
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

export function getPermissionModeKind(
  kinds: PermissionModeKindsMap,
  mode: string | null | undefined,
): PermissionModeKind | null {
  if (!kinds || !mode || !Object.hasOwn(kinds, mode)) return null;
  const raw = kinds[mode];
  return typeof raw === "string" && Object.hasOwn(PERMISSION_MODE_KINDS, raw)
    ? (raw as PermissionModeKind)
    : null;
}

export function pickDefaultPermissionMode(
  cap: Capabilities | null | undefined,
): { readonly mode: string; readonly kind: PermissionModeKind } | null {
  if (!cap) return null;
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
      description: "Сведения о правах этого режима не переданы узлом.",
      icon: "shield",
      elevated: false,
      warmAccent: false,
    };
  }
  const spec = PERMISSION_MODE_KINDS[kind];
  return {
    label: spec.label,
    description: `${spec.description}.`,
    icon: spec.icon,
    elevated: spec.elevated,
    warmAccent: spec.warmAccent,
  };
}
