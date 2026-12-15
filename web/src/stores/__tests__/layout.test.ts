import { describe, expect, it } from "vitest";
import {
  FLOAT_MIN_LEFT_GUTTER,
  LAYOUT_STORAGE_KEY,
  LEFT_DEFAULT_WIDTH,
  LEFT_MAX_WIDTH,
  LEFT_MIN_WIDTH,
  LayoutStore,
  RIGHT_DEFAULT_WIDTH,
  RIGHT_MAX_WIDTH,
  RIGHT_MIN_WIDTH,
} from "../layout.svelte.js";
import { resolveMinimapMode } from "../../lib/minimap.js";

function createMemoryStorage(): Pick<Storage, "getItem" | "setItem"> & {
  data: Map<string, string>;
} {
  const data = new Map<string, string>();
  return {
    data,
    getItem(key: string) {
      return data.get(key) ?? null;
    },
    setItem(key: string, value: string) {
      data.set(key, value);
    },
  };
}

describe("LayoutStore geometry, breakpoints, and persistence", () => {
  it("starts with desktop defaults (left 272 open, right 372 open) and persists changes", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1365, storage });

    expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(layout.leftOpen).toBe(true);
    expect(layout.rightOpen).toBe(true);
    expect(layout.mode).toBe("pinned");
    expect(layout.pinThreshold).toBe(1204);

    // Clamp widths to allowed ranges
    layout.setLeftWidth(120);
    expect(layout.leftWidth).toBe(LEFT_MIN_WIDTH);
    layout.setLeftWidth(900);
    expect(layout.leftWidth).toBe(LEFT_MAX_WIDTH);
    layout.setLeftWidth(300);
    expect(layout.leftWidth).toBe(300);

    layout.setRightWidth(100);
    expect(layout.rightWidth).toBe(RIGHT_MIN_WIDTH);
    layout.setRightWidth(900);
    expect(layout.rightWidth).toBe(RIGHT_MAX_WIDTH);
    layout.setRightWidth(420);
    expect(layout.rightWidth).toBe(420);

    layout.openRight();
    expect(layout.rightOpen).toBe(true);
    expect(storage.data.has(LAYOUT_STORAGE_KEY)).toBe(true);

    // Restores saved widths and open states on reload
    const restored = new LayoutStore({ viewportWidth: 1365, storage });
    expect(restored.leftWidth).toBe(300);
    expect(restored.rightWidth).toBe(420);
    expect(restored.leftOpen).toBe(true);
    expect(restored.rightOpen).toBe(true);

    // Resetting restores canonical defaults
    restored.resetLeftWidth();
    restored.resetRightWidth();
    expect(restored.leftWidth).toBe(272);
    expect(restored.rightWidth).toBe(372);
  });

  it("enforces exact 1203/1204 and 1381/1382 pinning thresholds using both saved widths even when closed", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1204, storage });

    // Close right panel explicitly; threshold still uses 272 + 372 + 560 = 1204
    layout.closeRight();
    expect(layout.rightOpen).toBe(false);
    expect(layout.pinThreshold).toBe(1204);
    expect(layout.mode).toBe("pinned");

    layout.setViewportWidth(1203);
    expect(layout.mode).toBe("overlay");
    expect(layout.isOverlay).toBe(true);

    // With saved rightWidth = 550 (RIGHT_MAX_WIDTH), threshold becomes 272 + 550 + 560 = 1382
    // Right panel width must not be auto-shrunk to force pinning
    layout.setRightWidth(550);
    expect(layout.rightWidth).toBe(550);
    expect(layout.pinThreshold).toBe(1382);

    layout.setViewportWidth(1381);
    expect(layout.mode).toBe("overlay");

    layout.setViewportWidth(1382);
    expect(layout.mode).toBe("pinned");
    expect(layout.rightWidth).toBe(550);
  });

  it("enforces exact 960/961 phone threshold and preserves desktop widths across round-trip", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1365, storage });
    layout.setLeftWidth(310);
    layout.setRightWidth(410);
    layout.openRight();

    // 961 -> side overlay (Details is still a side panel)
    layout.setViewportWidth(961);
    expect(layout.mode).toBe("overlay");
    expect(layout.detailsAsSheet).toBe(false);

    // Mutual exclusion in overlay mode
    layout.openLeft();
    expect(layout.leftOpen).toBe(true);
    expect(layout.rightOpen).toBe(false);
    layout.openRight();
    expect(layout.leftOpen).toBe(false);
    expect(layout.rightOpen).toBe(true);

    // 960 -> phone mode (Details becomes bottom sheet)
    layout.setViewportWidth(960);
    expect(layout.mode).toBe("phone");
    expect(layout.detailsAsSheet).toBe(true);
    expect(layout.rightOpen).toBe(true);

    // 390 -> phone mode with no horizontal overflow
    layout.setViewportWidth(390);
    expect(layout.mode).toBe("phone");
    expect(layout.columnWidth).toBe(366);

    // Return to desktop -> saved widths and pinned open states restored
    layout.setViewportWidth(1400);
    expect(layout.mode).toBe("pinned");
    expect(layout.leftWidth).toBe(310);
    expect(layout.rightWidth).toBe(410);
    expect(layout.leftOpen).toBe(true);
    expect(layout.rightOpen).toBe(true);
  });

  it("matches desktop, floating, and wide column width measurements and keeps column width constant when toggling Zen mode", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 6,
      storage,
    });
    layout.openRight();

    // 1365 x 900, left 272 pinned, floating right reserve 308 + min left gutter 28 -> stage 1093, column 757
    expect(layout.canFloatDetails).toBe(true);
    expect(layout.centerWidth).toBe(1093);
    expect(layout.columnWidth).toBe(757);
    expect(layout.floatingShiftPx).toBe(137);

    // Toggling Zen mode hides floating Details and re-centers smoothly without reflowing text width
    layout.closeRight();
    expect(layout.centerWidth).toBe(1093);
    expect(layout.columnWidth).toBe(757);
    expect(layout.floatingShiftPx).toBe(0);

    // 1440px with 272px left sidebar -> stage 1168, full 832px column shifted left keeping >=28px left gutter & >=308px right clearance
    layout.setViewportWidth(1440);
    layout.setScrollbarWidth(0);
    layout.openRight();
    expect(layout.canFloatDetails).toBe(true);
    expect(layout.stageWidth).toBe(1168);
    expect(layout.columnWidth).toBe(832);
    expect(layout.floatingShiftPx).toBe(140);
    const naturalLeft1440 = (1168 - 832) / 2;
    expect(naturalLeft1440 - layout.floatingShiftPx).toBeGreaterThanOrEqual(28);
    expect(naturalLeft1440 + layout.floatingShiftPx).toBeGreaterThanOrEqual(308);

    // 1728px with 272px left sidebar -> stage 1456, natural right margin 312 >= 308 -> zero shift (optically centered)
    layout.setViewportWidth(1728);
    expect(layout.canFloatDetails).toBe(true);
    expect(layout.stageWidth).toBe(1456);
    expect(layout.columnWidth).toBe(832);
    expect(layout.floatingShiftPx).toBe(0);

    // 1204 with scrollbar 6 -> stage 932, column 596
    layout.setViewportWidth(1204);
    layout.setScrollbarWidth(6);
    expect(layout.canFloatDetails).toBe(true);
    expect(layout.columnWidth).toBe(596);

    // 1180 -> narrow desktop overlay fallback (never floats over feed text)
    layout.setViewportWidth(1180);
    expect(layout.mode).toBe("overlay");
    expect(layout.canFloatDetails).toBe(false);
    expect(layout.floatingShiftPx).toBe(0);

    // 1440 with feedColumnWidth === "full" -> left stays pinned, right falls back to overlay drawer
    layout.setViewportWidth(1440);
    layout.setFeedColumnWidth("full");
    expect(layout.isPinned).toBe(true);
    expect(layout.isOverlay).toBe(false);
    expect(layout.canFloatDetails).toBe(false);
    expect(layout.floatingShiftPx).toBe(0);
    expect(layout.rightOpen).toBe(false);
    expect(layout.hasOpenOverlayDrawer).toBe(false);
    layout.openRight();
    expect(layout.overlayPanel).toBe("right");
    expect(layout.rightOpen).toBe(true);
    expect(layout.hasOpenOverlayDrawer).toBe(true);

    // Switching back from "full" to "normal" clears transient right overlay and resumes floating mode
    layout.setFeedColumnWidth("normal");
    expect(layout.canFloatDetails).toBe(true);
    expect(layout.overlayPanel).toBeNull();
    expect(layout.hasOpenOverlayDrawer).toBe(false);

    // 2048 wide, left 272, scrollbar 6 -> stage 1776, column capped at 832, zero shift
    layout.setViewportWidth(2048);
    layout.setScrollbarWidth(6);
    layout.openRight();
    expect(layout.centerWidth).toBe(1776);
    expect(layout.columnWidth).toBe(832);
    expect(layout.floatingShiftPx).toBe(0);
  });

  it("tracks custom widths and restores pinned mode cleanly when resetWidths is called in overlay mode", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1204, storage });

    expect(layout.hasCustomLeftWidth).toBe(false);
    expect(layout.hasCustomRightWidth).toBe(false);
    expect(layout.hasCustomWidths).toBe(false);
    expect(layout.mode).toBe("pinned");

    // Widening left panel at 1204 pushes threshold to 1212 -> overlay mode
    layout.setLeftWidth(280);
    expect(layout.hasCustomLeftWidth).toBe(true);
    expect(layout.hasCustomRightWidth).toBe(false);
    expect(layout.hasCustomWidths).toBe(true);
    expect(layout.pinThreshold).toBe(1212);
    expect(layout.mode).toBe("overlay");

    layout.openLeft();
    expect(layout.overlayPanel).toBe("left");

    // Resetting both widths restores defaults, clears transient overlay, and re-pins
    layout.resetWidths();
    expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(layout.hasCustomWidths).toBe(false);
    expect(layout.pinThreshold).toBe(1204);
    expect(layout.mode).toBe("pinned");
    expect(layout.overlayPanel).toBeNull();

    // Persistence keeps the reset defaults on reload
    const reloaded = new LayoutStore({ viewportWidth: 1204, storage });
    expect(reloaded.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(reloaded.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(reloaded.mode).toBe("pinned");
  });

  it("keeps the effective left gutter >= 28px for FeedMinimap at 1440px with odd scrollbar widths (15px, 17px)", () => {
    for (const scrollbarWidth of [15, 17]) {
      const layout = new LayoutStore({
        viewportWidth: 1440,
        scrollbarWidth,
        storage: null,
      });
      layout.openRight();

      expect(layout.canFloatDetails).toBe(true);
      expect(layout.stageWidth).toBe(1168);
      expect(layout.columnWidth).toBe(832);
      const freeSpace =
        layout.stageWidth -
        layout.scrollbarWidth -
        layout.gutter * 2 -
        layout.columnWidth;
      const effectiveLeftEdge =
        layout.gutter + Math.max(0, freeSpace / 2 - layout.floatingShiftPx);
      expect(effectiveLeftEdge).toBeGreaterThanOrEqual(FLOAT_MIN_LEFT_GUTTER);
      expect(resolveMinimapMode(effectiveLeftEdge)).not.toBe("hidden");
    }
  });
});
