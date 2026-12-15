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

export const FLOAT_RAIL_WIDTH = 284;
export const FLOAT_RAIL_RESERVE = 308;
export const FLOAT_MIN_LEFT_GUTTER = 28;
export const FLOAT_MIN_STAGE_WIDTH =
  CENTER_MIN_WIDTH + FLOAT_RAIL_RESERVE + DESKTOP_GUTTER;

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
 * Adaptive shell geometry and panel state store.
 *
 * Rules (docs/design/visual.md):
 * - Saved widths: left 272 (210..450), right 372 (270..550).
 * - Pinning threshold = savedLeftWidth + savedRightWidth + 560, even when a side is closed.
 * - At viewportWidth >= pinThreshold: pinned left sidebar; wide desktop hosts Details as
 *   ambient floating plates (unless feedColumnWidth === "full" or stage width cannot fit the
 *   reading column + floating track), with desktopRightOpen controlling Zen mode visibility.
 * - At 961 <= viewportWidth < pinThreshold (or full-width fallback): right Details opens as
 *   a side overlay drawer; left sidebar opens as an overlay drawer when unpinned.
 * - At viewportWidth <= 960: phone mode (left drawer, right Details rises as bottom sheet).
 * - Column width reserves floating right track clearance in normal/narrow modes so toggling
 *   Zen mode re-centers smoothly without reflowing text lines.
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

  gutter = $derived(this.isPhone ? PHONE_GUTTER : DESKTOP_GUTTER);

  stageWidth = $derived.by(() => {
    if (!this.isPinned) {
      return Math.max(0, this.viewportWidth);
    }
    const leftSpace = this.leftOpen ? this.leftWidth : 0;
    return Math.max(0, this.viewportWidth - leftSpace);
  });

  canFloatDetails = $derived(
    this.isPinned &&
      this.feedColumnWidth !== "full" &&
      this.stageWidth >= FLOAT_MIN_STAGE_WIDTH,
  );

  rightOpen = $derived(
    this.canFloatDetails ? this.desktopRightOpen : this.overlayPanel === "right",
  );

  hasOpenOverlayDrawer = $derived(
    (this.overlayPanel === "left" && !this.isPinned) ||
      (this.overlayPanel === "right" && !this.canFloatDetails),
  );

  centerWidth = $derived(this.stageWidth);

  reservedCenterWidth = $derived.by(() => {
    if (!this.canFloatDetails) {
      return this.stageWidth;
    }
    return Math.max(0, this.stageWidth - FLOAT_RAIL_RESERVE);
  });

  columnWidth = $derived.by(() => {
    const symmetricAvailable =
      this.stageWidth - this.gutter * 2 - this.scrollbarWidth;
    // Reserve the floating rail track in narrow/normal modes even during Zen mode
    // so toggling floating Details shifts smoothly without reflowing text.
    const reserveFloat =
      this.canFloatDetails &&
      (this.feedColumnWidth !== "wide" || this.desktopRightOpen);
    const available = reserveFloat
      ? Math.min(
          symmetricAvailable,
          this.stageWidth - FLOAT_RAIL_RESERVE - FLOAT_MIN_LEFT_GUTTER,
        )
      : symmetricAvailable;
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

  floatingShiftPx = $derived.by(() => {
    if (!this.canFloatDetails || !this.desktopRightOpen) return 0;
    const freeSpace = Math.max(
      0,
      this.stageWidth - this.scrollbarWidth - this.gutter * 2 - this.columnWidth,
    );
    const naturalLeft = this.gutter + freeSpace / 2;
    const naturalRightFromMain =
      this.scrollbarWidth + this.gutter + freeSpace / 2;
    const deficit = Math.max(0, FLOAT_RAIL_RESERVE - naturalRightFromMain);
    if (deficit <= 0) return 0;
    // Clamp so the resulting left edge stays >= FLOAT_MIN_LEFT_GUTTER even with odd scrollbar widths.
    const maxShift = Math.max(
      0,
      Math.min(
        Math.floor(freeSpace / 2),
        Math.floor(naturalLeft - FLOAT_MIN_LEFT_GUTTER),
      ),
    );
    return Math.min(maxShift, Math.ceil(deficit));
  });

  private clearSupersededOverlay(): void {
    if (this.overlayPanel === "left" && this.isPinned) {
      this.overlayPanel = null;
    } else if (this.overlayPanel === "right" && this.canFloatDetails) {
      this.overlayPanel = null;
    }
  }

  setFeedColumnWidth(width: FeedColumnWidthPreference): void {
    this.feedColumnWidth = width;
    this.clearSupersededOverlay();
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
    this.viewportWidth = next;
    this.clearSupersededOverlay();
  }

  setScrollbarWidth(width: number): void {
    if (!Number.isFinite(width)) return;
    this.scrollbarWidth = Math.max(0, Math.round(width));
  }

  setLeftWidth(width: number): void {
    const clamped = clamp(width, LEFT_MIN_WIDTH, LEFT_MAX_WIDTH);
    if (clamped === this.leftWidth) return;
    this.leftWidth = clamped;
    this.clearSupersededOverlay();
    this.persist();
  }

  setRightWidth(width: number): void {
    const clamped = clamp(width, RIGHT_MIN_WIDTH, RIGHT_MAX_WIDTH);
    if (clamped === this.rightWidth) return;
    this.rightWidth = clamped;
    this.clearSupersededOverlay();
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
    this.leftWidth = LEFT_DEFAULT_WIDTH;
    this.rightWidth = RIGHT_DEFAULT_WIDTH;
    this.clearSupersededOverlay();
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
      this.clearSupersededOverlay();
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
    if (this.canFloatDetails) {
      this.desktopRightOpen = true;
      this.persist();
    } else {
      this.overlayPanel = "right";
    }
  }

  closeRight(): void {
    if (this.canFloatDetails) {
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
