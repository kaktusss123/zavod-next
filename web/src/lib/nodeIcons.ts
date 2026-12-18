import type { NodeInfo } from "../gen/client.js";
import type { IconName } from "./icons.js";

/**
 * Node icon ids persisted in `NodeSettings.nodeIcon`. Must stay in sync with
 * the Go whitelist in internal/domain/search_and_settings.go; ids are never
 * removed because stored settings are re-validated on every read.
 */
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
  | "box"
  | "server-cog"
  | "database"
  | "container"
  | "router"
  | "smartphone"
  | "tablet"
  | "tv"
  | "gamepad"
  | "rocket"
  | "flask"
  | "zap"
  | "flame"
  | "leaf"
  | "mountain"
  | "globe"
  | "building"
  | "factory"
  | "warehouse"
  | "briefcase"
  | "bot"
  | "brain"
  | "cat"
  | "dog"
  | "bird"
  | "rabbit"
  | "turtle"
  | "ghost"
  | "coffee"
  | "star"
  | "heart"
  | "anchor"
  | "ship"
  | "trees"
  | "sun"
  | "moon"
  | "snowflake"
  | "wrench"
  | "hammer"
  | "shield";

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
  { id: "server-cog", label: "Сервер с настройкой", lucide: "server-cog" },
  { id: "database", label: "База данных", lucide: "database" },
  { id: "container", label: "Docker", lucide: "container" },
  { id: "router", label: "Роутер", lucide: "router" },
  { id: "smartphone", label: "Телефон", lucide: "smartphone" },
  { id: "tablet", label: "Планшет", lucide: "tablet" },
  { id: "tv", label: "Телевизор", lucide: "tv" },
  { id: "gamepad", label: "Игровая приставка", lucide: "gamepad-2" },
  { id: "rocket", label: "Ракета", lucide: "rocket" },
  { id: "flask", label: "Колба", lucide: "flask-conical" },
  { id: "zap", label: "Молния", lucide: "zap" },
  { id: "flame", label: "Пламя", lucide: "flame" },
  { id: "leaf", label: "Лист", lucide: "leaf" },
  { id: "mountain", label: "Гора", lucide: "mountain" },
  { id: "globe", label: "Глобус", lucide: "globe" },
  { id: "building", label: "Здание", lucide: "building-2" },
  { id: "factory", label: "Завод", lucide: "factory" },
  { id: "warehouse", label: "Склад", lucide: "warehouse" },
  { id: "briefcase", label: "Портфель", lucide: "briefcase" },
  { id: "bot", label: "Робот", lucide: "bot" },
  { id: "brain", label: "Мозг", lucide: "brain" },
  { id: "cat", label: "Кот", lucide: "cat" },
  { id: "dog", label: "Собака", lucide: "dog" },
  { id: "bird", label: "Птица", lucide: "bird" },
  { id: "rabbit", label: "Кролик", lucide: "rabbit" },
  { id: "turtle", label: "Черепаха", lucide: "turtle" },
  { id: "ghost", label: "Призрак", lucide: "ghost" },
  { id: "coffee", label: "Кофе", lucide: "coffee" },
  { id: "star", label: "Звезда", lucide: "star" },
  { id: "heart", label: "Сердце", lucide: "heart" },
  { id: "anchor", label: "Якорь", lucide: "anchor" },
  { id: "ship", label: "Корабль", lucide: "ship" },
  { id: "trees", label: "Лес", lucide: "trees" },
  { id: "sun", label: "Солнце", lucide: "sun" },
  { id: "moon", label: "Луна", lucide: "moon" },
  { id: "snowflake", label: "Снежинка", lucide: "snowflake" },
  { id: "wrench", label: "Гаечный ключ", lucide: "wrench" },
  { id: "hammer", label: "Молоток", lucide: "hammer" },
  { id: "shield", label: "Щит", lucide: "shield" },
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
  return resolveNodeIconWithLocality(node, isLocalNode(node, localNodeId));
}

/** Same as resolveNodeIcon for callers that already know whether the node is local. */
export function resolveNodeIconWithLocality(
  node: Pick<NodeInfo, "icon" | "platform"> | null | undefined,
  isLocal: boolean,
): NodeIconId {
  return normalizeNodeIconId(node?.icon) || defaultNodeIcon(node?.platform, isLocal);
}

export function getNodeIconLabel(id: NodeIconId): string {
  return NODE_ICON_OPTIONS.find((o) => o.id === id)?.label ?? id;
}

export function getNodeLucideIcon(id: NodeIconId): IconName | null {
  return NODE_ICON_OPTIONS.find((o) => o.id === id)?.lucide ?? null;
}

/**
 * Node color palette persisted in `NodeSettings.nodeColor` ("" is neutral).
 * Must stay in sync with the Go whitelist in
 * internal/domain/search_and_settings.go. Each id maps to the
 * `--zavod-node-<id>` CSS variable in styles/tokens.css.
 */
export type NodeColorId =
  | "blue"
  | "cyan"
  | "green"
  | "lime"
  | "amber"
  | "orange"
  | "red"
  | "pink"
  | "violet";

export interface NodeColorOption {
  readonly id: NodeColorId;
  readonly label: string;
}

export const NODE_COLOR_OPTIONS: readonly NodeColorOption[] = [
  { id: "blue", label: "Синий" },
  { id: "cyan", label: "Бирюзовый" },
  { id: "green", label: "Зелёный" },
  { id: "lime", label: "Салатовый" },
  { id: "amber", label: "Янтарный" },
  { id: "orange", label: "Оранжевый" },
  { id: "red", label: "Красный" },
  { id: "pink", label: "Розовый" },
  { id: "violet", label: "Фиолетовый" },
];

const NODE_COLOR_SET = new Set<string>(NODE_COLOR_OPTIONS.map((o) => o.id));

export function normalizeNodeColorId(raw: unknown): NodeColorId | "" {
  if (typeof raw !== "string") return "";
  const trimmed = raw.trim().toLowerCase();
  return NODE_COLOR_SET.has(trimmed) ? (trimmed as NodeColorId) : "";
}

/** CSS color for a node color id; null for neutral (inherit current color). */
export function nodeColorCssVar(color: NodeColorId | "" | null | undefined): string | null {
  return color ? `var(--zavod-node-${color})` : null;
}
