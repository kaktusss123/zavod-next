import type { NodeInfo } from "../gen/client.js";
import type { IconName } from "./icons.js";

export type NodeIconId =
  | "apple"
  | "server"
  | "laptop"
  | "desktop"
  | "cpu"
  | "cloud"
  | "drive"
  | "cli"
  | "home"
  | "box";

export interface NodeIconOption {
  readonly id: NodeIconId;
  readonly label: string;
  readonly lucide?: IconName;
}

export const NODE_ICON_OPTIONS: readonly NodeIconOption[] = [
  { id: "apple", label: "Apple" },
  { id: "server", label: "Сервер", lucide: "server" },
  { id: "laptop", label: "Ноутбук", lucide: "laptop" },
  { id: "desktop", label: "Компьютер", lucide: "monitor" },
  { id: "cpu", label: "GPU / Чип", lucide: "cpu" },
  { id: "cloud", label: "Облако", lucide: "cloud" },
  { id: "drive", label: "Диск / NAS", lucide: "hard-drive" },
  { id: "cli", label: "Консоль / SSH", lucide: "terminal" },
  { id: "home", label: "Дом / Мини-ПК", lucide: "house" },
  { id: "box", label: "Контейнер", lucide: "box" },
];

const NODE_ICON_SET = new Set<string>(NODE_ICON_OPTIONS.map((o) => o.id));

export function isNodeIconId(raw: unknown): raw is NodeIconId {
  return typeof raw === "string" && NODE_ICON_SET.has(raw);
}

export function normalizeNodeIconId(raw: unknown): NodeIconId | "" {
  if (typeof raw !== "string") return "";
  const trimmed = raw.trim().toLowerCase();
  return isNodeIconId(trimmed) ? trimmed : "";
}

export function defaultNodeIcon(platform?: string | null, isLocal = false): NodeIconId {
  const p = (platform ?? "").trim().toLowerCase();
  if (p.startsWith("darwin")) return "apple";
  if (p.startsWith("linux")) return "server";
  if (p.startsWith("windows") || p.startsWith("win")) return "desktop";
  return isLocal ? "laptop" : "server";
}

export function isLocalNode(
  node: Pick<NodeInfo, "nodeId" | "role"> | null | undefined,
  localNodeId: string | null | undefined,
): boolean {
  if (!node) return false;
  if (localNodeId) return node.nodeId === localNodeId;
  return node.role === "local";
}

export function resolveLocalNodeId(
  nodes: readonly Pick<NodeInfo, "nodeId" | "role">[],
  localNodeId: string | null | undefined,
): string | null {
  if (localNodeId) return localNodeId;
  return nodes.find((n) => n.role === "local")?.nodeId ?? null;
}

export function resolveNodeIcon(
  node: Pick<NodeInfo, "nodeId" | "role" | "icon" | "platform"> | null | undefined,
  localNodeId?: string | null,
): NodeIconId {
  const custom = normalizeNodeIconId(node?.icon);
  if (custom) return custom;
  return defaultNodeIcon(node?.platform, isLocalNode(node, localNodeId));
}

export function getNodeIconLabel(id: NodeIconId): string {
  return NODE_ICON_OPTIONS.find((o) => o.id === id)?.label ?? id;
}

export function getNodeLucideIcon(id: NodeIconId): IconName | null {
  return NODE_ICON_OPTIONS.find((o) => o.id === id)?.lucide ?? null;
}
