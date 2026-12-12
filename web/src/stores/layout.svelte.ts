import type { FeedColumnWidthPreference } from "./preferences.svelte.js";

export const LEFT_DEFAULT_WIDTH = 272;
export const LEFT_MIN_WIDTH = 210;
export const LEFT_MAX_WIDTH = 450;

export const RIGHT_DEFAULT_WIDTH = 372;
export const RIGHT_MIN_WIDTH = 270;
export const RIGHT_MAX_WIDTH = 550;

export const CENTER_MIN_WIDTH = 560;
export const PHONE_MAX_WIDTH = 960;
export const READING_COLUMN_MAX_WIDTH = 832;
export const DESKTOP_GUTTER = 26;
export const PHONE_GUTTER = 12;

export const LAYOUT_STORAGE_KEY = "zavod.layout.v1";

export type LayoutMode = "pinned" | "overlay" | "phone";
export type OverlayPanel = "left" | "right" | null;

export interface PersistedLayout {
  leftWidth: number;
  rightWidth: number;
  desktopLeftOpen: boolean;
  desktopRightOpen: boolean;
}

export interface LayoutStoreOptions {
  viewportWidth?: number;
  scrollbarWidth?: number;
  storage?: Pick<Storage, "getItem" | "setItem"> | null;
}

export function measureSystemScrollbarWidth(): number {
  if (typeof document === "undefined" || !document.body) return 0;
  const probe = document.createElement("div");
  probe.style.position = "fixed";
  probe.style.top = "-9999px";
  probe.style.left = "-9999px";
  probe.style.width = "100px";
  probe.style.height = "100px";
  probe.style.overflowY = "scroll";
  probe.style.visibility = "hidden";
  probe.style.pointerEvents = "none";
  document.body.appendChild(probe);
  const width = Math.max(0, Math.round(probe.offsetWidth - probe.clientWidth));
  probe.remove();
  return width;
}

function clamp(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) return min;
  return Math.min(max, Math.max(min, Math.round(value)));
}

function getDefaultStorage(): Pick<Storage, "getItem" | "setItem"> | null {
  try {
    if (typeof window !== "undefined" && window.localStorage) {
      return window.localStorage;
    }
  } catch {
    // Ignore storage access errors in restricted environments.
  }
  return null;
}

function loadPersistedLayout(
  storage: Pick<Storage, "getItem" | "setItem"> | null,
): PersistedLayout {
  const defaults: PersistedLayout = {
    leftWidth: LEFT_DEFAULT_WIDTH,
    rightWidth: RIGHT_DEFAULT_WIDTH,
    desktopLeftOpen: true,
    desktopRightOpen: true,
  };
  if (!storage) return defaults;
  try {
    const raw = storage.getItem(LAYOUT_STORAGE_KEY);
    if (!raw) return defaults;
    const parsed = JSON.parse(raw) as Partial<PersistedLayout>;
    return {
      leftWidth:
        typeof parsed.leftWidth === "number"
          ? clamp(parsed.leftWidth, LEFT_MIN_WIDTH, LEFT_MAX_WIDTH)
          : defaults.leftWidth,
      rightWidth:
        typeof parsed.rightWidth === "number"
          ? clamp(parsed.rightWidth, RIGHT_MIN_WIDTH, RIGHT_MAX_WIDTH)
          : defaults.rightWidth,
      desktopLeftOpen:
        typeof parsed.desktopLeftOpen === "boolean"
          ? parsed.desktopLeftOpen
          : defaults.desktopLeftOpen,
      desktopRightOpen:
        typeof parsed.desktopRightOpen === "boolean"
          ? parsed.desktopRightOpen
          : defaults.desktopRightOpen,
    };
  } catch {
    return defaults;
  }
}

/**
 * Adaptive 3-pane shell geometry and panel state store.
 *
 * Rules (docs/design/visual.md):
 * - Saved widths: left 272 (210..450), right 372 (270..550).
 * - Pinning threshold = savedLeftWidth + savedRightWidth + 560, even when a side is closed.
 * - At viewportWidth >= pinThreshold: pinned mode.
 * - At 961 <= viewportWidth < pinThreshold: side overlay mode (one panel at a time).
 * - At viewportWidth <= 960: phone mode (left drawer, right Details rises as bottom sheet).
 * - Column width reserves open right panel width in pinned mode so toggling Details shifts
 *   the column without changing line wraps or jumping on the last frame.
 */
export class LayoutStore {
  viewportWidth = $state(1365);
  scrollbarWidth = $state(0);
  leftWidth = $state(LEFT_DEFAULT_WIDTH);
  rightWidth = $state(RIGHT_DEFAULT_WIDTH);
  desktopLeftOpen = $state(true);
  desktopRightOpen = $state(true);
  overlayPanel = $state<OverlayPanel>(null);
  isResizing = $state(false);
  feedColumnWidth = $state<FeedColumnWidthPreference>("normal");

  private readonly storage: Pick<Storage, "getItem" | "setItem"> | null;

  constructor(options: LayoutStoreOptions = {}) {
    this.storage =
      options.storage !== undefined ? options.storage : getDefaultStorage();
    const initial = loadPersistedLayout(this.storage);
    this.leftWidth = initial.leftWidth;
    this.rightWidth = initial.rightWidth;
    this.desktopLeftOpen = initial.desktopLeftOpen;
    this.desktopRightOpen = initial.desktopRightOpen;
    this.viewportWidth =
      options.viewportWidth ??
      (typeof window !== "undefined" && window.innerWidth > 0
        ? window.innerWidth
        : 1365);
    this.scrollbarWidth = Math.max(0, Math.round(options.scrollbarWidth ?? 0));
  }

  pinThreshold = $derived(
    this.leftWidth + this.rightWidth + CENTER_MIN_WIDTH,
  );

  mode = $derived.by<LayoutMode>(() => {
    if (this.viewportWidth <= PHONE_MAX_WIDTH) {
      return "phone";
    }
    if (this.viewportWidth < this.pinThreshold) {
      return "overlay";
    }
    return "pinned";
  });

  isPhone = $derived(this.mode === "phone");
  isOverlay = $derived(this.mode !== "pinned");
  isPinned = $derived(this.mode === "pinned");
  detailsAsSheet = $derived(this.mode === "phone");
  hasCustomLeftWidth = $derived(this.leftWidth !== LEFT_DEFAULT_WIDTH);
  hasCustomRightWidth = $derived(this.rightWidth !== RIGHT_DEFAULT_WIDTH);
  hasCustomWidths = $derived(
    this.hasCustomLeftWidth || this.hasCustomRightWidth,
  );

  leftOpen = $derived(
    this.isPinned ? this.desktopLeftOpen : this.overlayPanel === "left",
  );

  rightOpen = $derived(
    this.isPinned ? this.desktopRightOpen : this.overlayPanel === "right",
  );

  gutter = $derived(this.isPhone ? PHONE_GUTTER : DESKTOP_GUTTER);

  centerWidth = $derived.by(() => {
    if (!this.isPinned) {
      return Math.max(0, this.viewportWidth);
    }
    const leftSpace = this.leftOpen ? this.leftWidth : 0;
    const rightSpace = this.rightOpen ? this.rightWidth : 0;
    return Math.max(0, this.viewportWidth - leftSpace - rightSpace);
  });

  reservedCenterWidth = $derived.by(() => {
    if (!this.isPinned) {
      return Math.max(0, this.viewportWidth);
    }
    const leftSpace = this.leftOpen ? this.leftWidth : 0;
    // Always reserve rightWidth in pinned mode so toggling Details never reflows text.
    return Math.max(0, this.viewportWidth - leftSpace - this.rightWidth);
  });

  columnWidth = $derived.by(() => {
    const baseCenter =
      this.feedColumnWidth === "wide" || this.feedColumnWidth === "full"
        ? this.centerWidth
        : this.reservedCenterWidth;
    const available = baseCenter - this.gutter * 2 - this.scrollbarWidth;
    const maxCap =
      this.feedColumnWidth === "narrow"
        ? 640
        : this.feedColumnWidth === "wide"
          ? 928
          : this.feedColumnWidth === "full"
            ? Number.POSITIVE_INFINITY
            : READING_COLUMN_MAX_WIDTH;
    return Math.max(0, Math.min(maxCap, available));
  });

  setFeedColumnWidth(width: FeedColumnWidthPreference): void {
    this.feedColumnWidth = width;
  }

  private persist(): void {
    if (!this.storage) return;
    try {
      const payload: PersistedLayout = {
        leftWidth: this.leftWidth,
        rightWidth: this.rightWidth,
        desktopLeftOpen: this.desktopLeftOpen,
        desktopRightOpen: this.desktopRightOpen,
      };
      this.storage.setItem(LAYOUT_STORAGE_KEY, JSON.stringify(payload));
    } catch {
      // Ignore quota / restricted storage errors.
    }
  }

  setViewportWidth(width: number): void {
    if (!Number.isFinite(width) || width <= 0) return;
    const next = Math.round(width);
    const wasPinned = this.isPinned;
    this.viewportWidth = next;
    // Clear transient overlay when returning to pinned mode so desktop state resumes cleanly.
    if (!wasPinned && this.isPinned) {
      this.overlayPanel = null;
    }
  }

  setScrollbarWidth(width: number): void {
    if (!Number.isFinite(width)) return;
    this.scrollbarWidth = Math.max(0, Math.round(width));
  }

  setLeftWidth(width: number): void {
    const clamped = clamp(width, LEFT_MIN_WIDTH, LEFT_MAX_WIDTH);
    if (clamped === this.leftWidth) return;
    const wasPinned = this.isPinned;
    this.leftWidth = clamped;
    if (!wasPinned && this.isPinned) {
      this.overlayPanel = null;
    }
    this.persist();
  }

  setRightWidth(width: number): void {
    const clamped = clamp(width, RIGHT_MIN_WIDTH, RIGHT_MAX_WIDTH);
    if (clamped === this.rightWidth) return;
    const wasPinned = this.isPinned;
    this.rightWidth = clamped;
    if (!wasPinned && this.isPinned) {
      this.overlayPanel = null;
    }
    this.persist();
  }

  resetLeftWidth(): void {
    this.setLeftWidth(LEFT_DEFAULT_WIDTH);
  }

  resetRightWidth(): void {
    this.setRightWidth(RIGHT_DEFAULT_WIDTH);
  }

  resetWidths(): void {
    if (!this.hasCustomWidths) return;
    const wasPinned = this.isPinned;
    this.leftWidth = LEFT_DEFAULT_WIDTH;
    this.rightWidth = RIGHT_DEFAULT_WIDTH;
    if (!wasPinned && this.isPinned) {
      this.overlayPanel = null;
    }
    this.persist();
  }

  openLeft(): void {
    if (this.isPinned) {
      this.desktopLeftOpen = true;
      this.persist();
    } else {
      this.overlayPanel = "left";
    }
  }

  closeLeft(): void {
    if (this.isPinned) {
      this.desktopLeftOpen = false;
      this.persist();
    } else if (this.overlayPanel === "left") {
      this.overlayPanel = null;
    }
  }

  toggleLeft(): void {
    if (this.leftOpen) {
      this.closeLeft();
    } else {
      this.openLeft();
    }
  }

  openRight(): void {
    if (this.isPinned) {
      this.desktopRightOpen = true;
      this.persist();
    } else {
      this.overlayPanel = "right";
    }
  }

  closeRight(): void {
    if (this.isPinned) {
      this.desktopRightOpen = false;
      this.persist();
    } else if (this.overlayPanel === "right") {
      this.overlayPanel = null;
    }
  }

  toggleRight(): void {
    if (this.rightOpen) {
      this.closeRight();
    } else {
      this.openRight();
    }
  }

  closeOverlay(): boolean {
    if (this.overlayPanel !== null) {
      this.overlayPanel = null;
      return true;
    }
    return false;
  }
}
