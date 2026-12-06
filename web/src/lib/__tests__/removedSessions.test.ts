import { describe, expect, it } from "vitest";
import { makeReadingStreamKey } from "../../stores/readingState.svelte.js";
import {
  createRemovedSessionMatcher,
  findRemovedSessionIds,
} from "../removedSessions.js";

describe("removedSessions", () => {
  it("computes removed session IDs preserving previous order", () => {
    expect(findRemovedSessionIds([], [{ id: "s1" }])).toEqual([]);
    expect(
      findRemovedSessionIds(
        [{ id: "s1" }, { id: "s2" }, { id: "s3" }],
        [{ id: "s2" }, { id: "s4" }],
      ),
    ).toEqual(["s1", "s3"]);
    expect(
      findRemovedSessionIds([{ id: "s1" }], [{ id: "s1" }]),
    ).toEqual([]);
  });

  it("matches stream keys strictly by node prefix and session ID segment", () => {
    const matcher = createRemovedSessionMatcher(
      ["sess-1", "sess-2"],
      "node-a\u0000",
      "\u0000",
    );

    expect(
      matcher.matchesStreamKey(
        makeReadingStreamKey({
          nodeId: "node-a",
          sessionId: "sess-1",
          streamId: "stream-root",
        }),
      ),
    ).toBe(true);
    expect(
      matcher.matchesStreamKey(
        makeReadingStreamKey({
          nodeId: "node-a",
          sessionId: "sess-2",
          streamId: "stream-sub-1",
        }),
      ),
    ).toBe(true);
    expect(
      matcher.matchesStreamKey(
        makeReadingStreamKey({
          nodeId: "node-a",
          sessionId: "sess-3",
          streamId: "stream-root",
        }),
      ),
    ).toBe(false);
    expect(
      matcher.matchesStreamKey(
        makeReadingStreamKey({
          nodeId: "node-b",
          sessionId: "sess-1",
          streamId: "stream-root",
        }),
      ),
    ).toBe(false);
    expect(
      matcher.matchesStreamKey(
        makeReadingStreamKey({
          nodeId: "node-a2",
          sessionId: "sess-1",
          streamId: "stream-root",
        }),
      ),
    ).toBe(false);
    expect(matcher.matchesStreamKey("node-a\u0000sess-1")).toBe(false);

    expect(matcher.hasSessionId("sess-1")).toBe(true);
    expect(matcher.hasSessionId("sess-3")).toBe(false);
  });
});
