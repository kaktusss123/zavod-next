import { describe, expect, it } from "vitest";
import {
  buildMinimapMarks,
  computeMarkPercent,
  computeMinimapScale,
  computeSmoothScrollDurationMs,
  MINIMAP_MAX_DURATION_MS,
  MINIMAP_PITCH_PX,
  resolveMinimapMode,
  resolveMinimapWidthPx,
  resolvePointerMarkIndex,
  sliceVisibleMinimapWindow,
} from "../minimap.js";
import { projectStreamTurns } from "../xray.js";
import type { StreamEvent } from "../../gen/client.js";

function makeEvent(seq: number, turnId: string, payload: StreamEvent["payload"]): StreamEvent {
  return {
    seq,
    sessionId: "s1",
    streamId: "root",
    turnId,
    createdAt: "2026-12-10T10:00:00Z",
    payload,
  };
}

describe("minimap math, clipping, and smooth scroll duration", () => {
  it("resolves minimap mode, width, fisheye scale, and pointer hit indices", () => {
    expect(resolveMinimapMode(20)).toBe("hidden");
    expect(resolveMinimapMode(28)).toBe("reveal");
    expect(resolveMinimapMode(47)).toBe("reveal");
    expect(resolveMinimapMode(48)).toBe("persistent");

    expect(resolveMinimapWidthPx(18)).toBe(20);
    expect(resolveMinimapWidthPx(36)).toBe(34);
    expect(resolveMinimapWidthPx(80)).toBe(40);

    expect(computeMinimapScale(null)).toBe(0.333);
    expect(computeMinimapScale(0)).toBe(1);
    expect(computeMinimapScale(1)).toBe(0.667);
    expect(computeMinimapScale(2)).toBe(0.417);
    expect(computeMinimapScale(3)).toBe(0.333);

    expect(computeMarkPercent(0, 1)).toBe(50);
    expect(computeMarkPercent(0, 3)).toBe(0);
    expect(computeMarkPercent(1, 3)).toBe(50);
    expect(computeMarkPercent(2, 3)).toBe(100);

    expect(
      resolvePointerMarkIndex({ count: 3, railTop: 100, railHeight: 16, pointerY: 100 }),
    ).toBe(0);
    expect(
      resolvePointerMarkIndex({ count: 3, railTop: 100, railHeight: 16, pointerY: 108 }),
    ).toBe(1);
    expect(
      resolvePointerMarkIndex({ count: 3, railTop: 100, railHeight: 16, pointerY: 116 }),
    ).toBe(2);
  });

  it("builds marks with redacted previews, slices long histories keeping 8px pitch, and caps smooth scroll at 520ms", () => {
    expect(MINIMAP_PITCH_PX).toBe(8);
    const events: StreamEvent[] = [
      makeEvent(1, "t1", { kind: "message", role: "user", text: "Check API_TOKEN=secret123" }),
      makeEvent(2, "t1", { kind: "message", role: "assistant", text: "Verified safely." }),
      makeEvent(3, "t2", { kind: "message", role: "user", text: "Second question" }),
    ];
    const turns = projectStreamTurns(events, "root");
    const marks = buildMinimapMarks(turns);
    expect(marks).toHaveLength(2);
    expect(marks[0]?.question).toContain("API_TOKEN=[REDACTED]");
    expect(marks[0]?.question).not.toContain("secret123");
    expect(marks[0]?.answer).toBe("Verified safely.");
    expect(marks[1]?.answer).toBeNull();

    const longMarks = Array.from({ length: 60 }, (_, idx) => ({
      turnId: `t-${idx}`,
      turnIndex: idx,
      question: `Q ${idx}`,
      answer: null,
    }));
    const win = sliceVisibleMinimapWindow(longMarks, 30, 20);
    expect(win.visible).toHaveLength(20);
    expect(win.before).toBe(20);
    expect(win.after).toBe(20);

    expect(computeSmoothScrollDurationMs(500, true)).toBe(0);
    expect(computeSmoothScrollDurationMs(0, false)).toBe(0);
    expect(computeSmoothScrollDurationMs(100, false)).toBe(250);
    expect(computeSmoothScrollDurationMs(100_000, false)).toBe(MINIMAP_MAX_DURATION_MS);
  });
});
