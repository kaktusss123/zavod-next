import type { Icon as LucideIcon } from "lucide-svelte";
import AlarmClock from "lucide-svelte/icons/alarm-clock";
import Archive from "lucide-svelte/icons/archive";
import ArchiveRestore from "lucide-svelte/icons/archive-restore";
import ArrowDown from "lucide-svelte/icons/arrow-down";
import ArrowLeft from "lucide-svelte/icons/arrow-left";
import ArrowRight from "lucide-svelte/icons/arrow-right";
import ArrowUp from "lucide-svelte/icons/arrow-up";
import ArrowUpRight from "lucide-svelte/icons/arrow-up-right";
import Ban from "lucide-svelte/icons/ban";
import Bell from "lucide-svelte/icons/bell";
import Box from "lucide-svelte/icons/box";
import Check from "lucide-svelte/icons/check";
import ChevronDown from "lucide-svelte/icons/chevron-down";
import ChevronLeft from "lucide-svelte/icons/chevron-left";
import ChevronRight from "lucide-svelte/icons/chevron-right";
import ChevronsDownUp from "lucide-svelte/icons/chevrons-down-up";
import ChevronsUpDown from "lucide-svelte/icons/chevrons-up-down";
import ChevronUp from "lucide-svelte/icons/chevron-up";
import Circle from "lucide-svelte/icons/circle";
import CircleAlert from "lucide-svelte/icons/circle-alert";
import CircleArrowUp from "lucide-svelte/icons/circle-arrow-up";
import CircleCheck from "lucide-svelte/icons/circle-check";
import CircleDot from "lucide-svelte/icons/circle-dot";
import CircleHelp from "lucide-svelte/icons/circle-help";
import CircleX from "lucide-svelte/icons/circle-x";
import Clock from "lucide-svelte/icons/clock";
import Cloud from "lucide-svelte/icons/cloud";
import Copy from "lucide-svelte/icons/copy";
import CopyCheck from "lucide-svelte/icons/copy-check";
import CornerDownLeft from "lucide-svelte/icons/corner-down-left";
import CornerDownRight from "lucide-svelte/icons/corner-down-right";
import Cpu from "lucide-svelte/icons/cpu";
import Delete from "lucide-svelte/icons/delete";
import Diff from "lucide-svelte/icons/diff";
import Download from "lucide-svelte/icons/download";
import Ellipsis from "lucide-svelte/icons/ellipsis";
import ExternalLink from "lucide-svelte/icons/external-link";
import File from "lucide-svelte/icons/file";
import FileCode from "lucide-svelte/icons/file-code";
import FileText from "lucide-svelte/icons/file-text";
import Folder from "lucide-svelte/icons/folder";
import FolderPlus from "lucide-svelte/icons/folder-plus";
import Gauge from "lucide-svelte/icons/gauge";
import GitBranch from "lucide-svelte/icons/git-branch";
import GitCommitHorizontal from "lucide-svelte/icons/git-commit-horizontal";
import GitPullRequest from "lucide-svelte/icons/git-pull-request";
import HardDrive from "lucide-svelte/icons/hard-drive";
import House from "lucide-svelte/icons/house";
import Laptop from "lucide-svelte/icons/laptop";
import List from "lucide-svelte/icons/list";
import ListChecks from "lucide-svelte/icons/list-checks";
import ListTree from "lucide-svelte/icons/list-tree";
import LoaderCircle from "lucide-svelte/icons/loader-circle";
import LockKeyhole from "lucide-svelte/icons/lock-keyhole";
import Maximize2 from "lucide-svelte/icons/maximize-2";
import Menu from "lucide-svelte/icons/menu";
import Minimize2 from "lucide-svelte/icons/minimize-2";
import Minus from "lucide-svelte/icons/minus";
import Monitor from "lucide-svelte/icons/monitor";
import Network from "lucide-svelte/icons/network";
import PanelLeftClose from "lucide-svelte/icons/panel-left-close";
import PanelLeftOpen from "lucide-svelte/icons/panel-left-open";
import PanelRightClose from "lucide-svelte/icons/panel-right-close";
import PanelRightOpen from "lucide-svelte/icons/panel-right-open";
import Paperclip from "lucide-svelte/icons/paperclip";
import Pause from "lucide-svelte/icons/pause";
import Pencil from "lucide-svelte/icons/pencil";
import PencilLine from "lucide-svelte/icons/pencil-line";
import Play from "lucide-svelte/icons/play";
import Plus from "lucide-svelte/icons/plus";
import RefreshCw from "lucide-svelte/icons/refresh-cw";
import RotateCcw from "lucide-svelte/icons/rotate-ccw";
import Search from "lucide-svelte/icons/search";
import Server from "lucide-svelte/icons/server";
import Settings from "lucide-svelte/icons/settings";
import Shield from "lucide-svelte/icons/shield";
import ShieldCheck from "lucide-svelte/icons/shield-check";
import ShieldOff from "lucide-svelte/icons/shield-off";
import SlidersHorizontal from "lucide-svelte/icons/sliders-horizontal";
import Sparkles from "lucide-svelte/icons/sparkles";
import Square from "lucide-svelte/icons/square";
import Terminal from "lucide-svelte/icons/terminal";
import Trash2 from "lucide-svelte/icons/trash-2";
import TriangleAlert from "lucide-svelte/icons/triangle-alert";
import Type from "lucide-svelte/icons/type";
import Undo2 from "lucide-svelte/icons/undo-2";
import Wifi from "lucide-svelte/icons/wifi";
import WifiOff from "lucide-svelte/icons/wifi-off";
import X from "lucide-svelte/icons/x";
import Zap from "lucide-svelte/icons/zap";

/**
 * Canonical icon registry backed by Lucide 0.487.0 (matching docs/design/symbols.md).
 * Decorative SVGs rendered through Icon.svelte are hidden from screen readers;
 * accessible names belong on the interactive control.
 */
export const ICON_REGISTRY = {
  "alarm-clock": AlarmClock,
  archive: Archive,
  "archive-restore": ArchiveRestore,
  "arrow-down": ArrowDown,
  "arrow-left": ArrowLeft,
  "arrow-right": ArrowRight,
  "arrow-up": ArrowUp,
  "arrow-up-right": ArrowUpRight,
  ban: Ban,
  bell: Bell,
  box: Box,
  check: Check,
  "chevron-down": ChevronDown,
  "chevron-left": ChevronLeft,
  "chevron-right": ChevronRight,
  "chevron-up": ChevronUp,
  "chevrons-down-up": ChevronsDownUp,
  "chevrons-up-down": ChevronsUpDown,
  circle: Circle,
  "circle-alert": CircleAlert,
  "circle-arrow-up": CircleArrowUp,
  "circle-check": CircleCheck,
  "circle-dot": CircleDot,
  "circle-help": CircleHelp,
  "circle-x": CircleX,
  clock: Clock,
  cloud: Cloud,
  copy: Copy,
  "copy-check": CopyCheck,
  "corner-down-left": CornerDownLeft,
  "corner-down-right": CornerDownRight,
  cpu: Cpu,
  delete: Delete,
  diff: Diff,
  download: Download,
  ellipsis: Ellipsis,
  "external-link": ExternalLink,
  file: File,
  "file-code": FileCode,
  "file-text": FileText,
  folder: Folder,
  "folder-plus": FolderPlus,
  gauge: Gauge,
  "git-branch": GitBranch,
  "git-commit-horizontal": GitCommitHorizontal,
  "git-pull-request": GitPullRequest,
  "hard-drive": HardDrive,
  house: House,
  laptop: Laptop,
  list: List,
  "list-checks": ListChecks,
  "list-tree": ListTree,
  "loader-circle": LoaderCircle,
  "lock-keyhole": LockKeyhole,
  "maximize-2": Maximize2,
  menu: Menu,
  "minimize-2": Minimize2,
  minus: Minus,
  monitor: Monitor,
  network: Network,
  "panel-left-close": PanelLeftClose,
  "panel-left-open": PanelLeftOpen,
  "panel-right-close": PanelRightClose,
  "panel-right-open": PanelRightOpen,
  paperclip: Paperclip,
  pause: Pause,
  pencil: Pencil,
  "pencil-line": PencilLine,
  play: Play,
  plus: Plus,
  "refresh-cw": RefreshCw,
  "rotate-ccw": RotateCcw,
  search: Search,
  server: Server,
  settings: Settings,
  shield: Shield,
  "shield-check": ShieldCheck,
  "shield-off": ShieldOff,
  "sliders-horizontal": SlidersHorizontal,
  sparkles: Sparkles,
  square: Square,
  terminal: Terminal,
  "trash-2": Trash2,
  "triangle-alert": TriangleAlert,
  type: Type,
  "undo-2": Undo2,
  wifi: Wifi,
  "wifi-off": WifiOff,
  x: X,
  zap: Zap,
} as const satisfies Record<string, typeof LucideIcon>;

export type IconName = keyof typeof ICON_REGISTRY;

export function getIconComponent(name: IconName): typeof LucideIcon {
  return ICON_REGISTRY[name];
}
