import type { Capabilities, Schemas } from "../gen/client.js";

export type PermissionModeKind = Schemas["PermissionModeKind"];
export type PermissionModeKindsMap = Capabilities["permissionModeKinds"];

export type PermissionModeIconName =
  | "shield-off"
  | "shield-check"
  | "shield"
  | "list-checks"
  | "zap";

export interface PermissionModeMeta {
  readonly label: string;
  readonly description: string;
  readonly icon: PermissionModeIconName;
  readonly elevated: boolean;
}

interface PermissionModeKindSpec {
  readonly label: string;
  readonly description: string;
  readonly icon: PermissionModeIconName;
  readonly defaultEligible: boolean;
  readonly elevated: boolean;
}

const PERMISSION_MODE_KINDS: Readonly<Record<PermissionModeKind, PermissionModeKindSpec>> = {
  workspace_on_request: {
    label: "По запросу",
    description:
      "Запись в выбранных каталогах, подтверждение запрашивается по решению исполнителя",
    icon: "shield-check",
    defaultEligible: true,
    elevated: false,
  },
  workspace_untrusted: {
    label: "С проверкой",
    description:
      "Запись в выбранных каталогах, подтверждение для команд вне списка доверенных",
    icon: "shield",
    defaultEligible: true,
    elevated: false,
  },
  unrestricted: {
    label: "Полный доступ",
    description: "Полный доступ без подтверждений и ограничений песочницы",
    icon: "shield-off",
    defaultEligible: false,
    elevated: true,
  },
  manual: {
    label: "По умолчанию",
    description: "Обычный режим среды, часть действий требует подтверждения",
    icon: "shield-check",
    defaultEligible: true,
    elevated: false,
  },
  automatic: {
    label: "Авто",
    description:
      "Автоматическое выполнение действий без предварительного вопроса в рамках среды",
    icon: "zap",
    defaultEligible: false,
    elevated: true,
  },
  plan: {
    label: "План",
    description: "Режим планирования",
    icon: "list-checks",
    defaultEligible: false,
    elevated: false,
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
    };
  }
  const spec = PERMISSION_MODE_KINDS[kind];
  return {
    label: spec.label,
    description: `${spec.description} (${mode}).`,
    icon: spec.icon,
    elevated: spec.elevated,
  };
}
