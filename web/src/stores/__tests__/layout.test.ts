import { describe, expect, it } from "vitest";
import {
  LAYOUT_STORAGE_KEY,
  LEFT_DEFAULT_WIDTH,
  LEFT_MAX_WIDTH,
  LEFT_MIN_WIDTH,
  LayoutStore,
  RIGHT_DEFAULT_WIDTH,
  RIGHT_MAX_WIDTH,
  RIGHT_MIN_WIDTH,
} from "../layout.svelte.js";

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
  it("starts with desktop defaults (left 248 open, right 340 open) and persists changes", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1365, storage });

    expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(layout.leftOpen).toBe(true);
    expect(layout.rightOpen).toBe(true);
    expect(layout.mode).toBe("pinned");
    expect(layout.pinThreshold).toBe(1148);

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
    expect(restored.leftWidth).toBe(248);
    expect(restored.rightWidth).toBe(340);
  });

  it("enforces exact 1147/1148 and 1327/1328 pinning thresholds using both saved widths even when closed", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1148, storage });

    // Close right panel explicitly; threshold still uses 248 + 340 + 560 = 1148
    layout.closeRight();
    expect(layout.rightOpen).toBe(false);
    expect(layout.pinThreshold).toBe(1148);
    expect(layout.mode).toBe("pinned");

    layout.setViewportWidth(1147);
    expect(layout.mode).toBe("overlay");
    expect(layout.isOverlay).toBe(true);

    // With saved rightWidth = 520, threshold becomes 248 + 520 + 560 = 1328
    // Right panel width must not be auto-shrunk to force pinning
    layout.setRightWidth(520);
    expect(layout.rightWidth).toBe(520);
    expect(layout.pinThreshold).toBe(1328);

    layout.setViewportWidth(1327);
    expect(layout.mode).toBe("overlay");

    layout.setViewportWidth(1328);
    expect(layout.mode).toBe("pinned");
    expect(layout.rightWidth).toBe(520);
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

  it("matches desktop and wide column width measurements (docs/design/visual.md) and keeps column width constant when toggling pinned Details", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({
      viewportWidth: 1365,
      scrollbarWidth: 6,
      storage,
    });
    layout.openRight();

    // 1365 x 900, both panels (248 + 340), scrollbar 6 -> center 777, column 723
    expect(layout.centerWidth).toBe(777);
    expect(layout.columnWidth).toBe(723);

    // Toggling pinned Details closed shifts the column without changing its width
    layout.closeRight();
    expect(layout.centerWidth).toBe(1117);
    expect(layout.columnWidth).toBe(723);

    // 1148 with scrollbar 6 -> column 506
    layout.setViewportWidth(1148);
    expect(layout.columnWidth).toBe(506);

    // 1360 with scrollbar 6 -> 718; without scrollbar -> 724
    layout.setViewportWidth(1360);
    layout.setScrollbarWidth(6);
    expect(layout.columnWidth).toBe(718);
    layout.setScrollbarWidth(0);
    expect(layout.columnWidth).toBe(724);

    // T14: 2048 wide, both panels (248 + 340), scrollbar 6 -> center 1460, column 740
    layout.setViewportWidth(2048);
    layout.setScrollbarWidth(6);
    layout.openRight();
    expect(layout.centerWidth).toBe(1460);
    expect(layout.columnWidth).toBe(740);
  });

  it("tracks custom widths and restores pinned mode cleanly when resetWidths is called in overlay mode", () => {
    const storage = createMemoryStorage();
    const layout = new LayoutStore({ viewportWidth: 1148, storage });

    expect(layout.hasCustomLeftWidth).toBe(false);
    expect(layout.hasCustomRightWidth).toBe(false);
    expect(layout.hasCustomWidths).toBe(false);
    expect(layout.mode).toBe("pinned");

    // Widening left panel at 1148 pushes threshold to 1156 -> overlay mode
    layout.setLeftWidth(256);
    expect(layout.hasCustomLeftWidth).toBe(true);
    expect(layout.hasCustomRightWidth).toBe(false);
    expect(layout.hasCustomWidths).toBe(true);
    expect(layout.pinThreshold).toBe(1156);
    expect(layout.mode).toBe("overlay");

    layout.openLeft();
    expect(layout.overlayPanel).toBe("left");

    // Resetting both widths restores defaults, clears transient overlay, and re-pins
    layout.resetWidths();
    expect(layout.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(layout.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(layout.hasCustomWidths).toBe(false);
    expect(layout.pinThreshold).toBe(1148);
    expect(layout.mode).toBe("pinned");
    expect(layout.overlayPanel).toBeNull();

    // Persistence keeps the reset defaults on reload
    const reloaded = new LayoutStore({ viewportWidth: 1148, storage });
    expect(reloaded.leftWidth).toBe(LEFT_DEFAULT_WIDTH);
    expect(reloaded.rightWidth).toBe(RIGHT_DEFAULT_WIDTH);
    expect(reloaded.mode).toBe("pinned");
  });
});
