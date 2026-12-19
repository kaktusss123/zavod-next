import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  formatSessionHash,
  parseSessionHash,
  syncSessionHash,
} from "../sessionRoute.js";

describe("sessionRoute", () => {
  beforeEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("formats and parses standard node/session hashes", () => {
    const hash = formatSessionHash("homelab", "sess-123");
    expect(hash).toBe("#/nodes/homelab/sessions/sess-123");
    expect(parseSessionHash(hash)).toEqual({
      nodeId: "homelab",
      sessionId: "sess-123",
    });
  });

  it("percent-encodes and decodes special characters safely", () => {
    const hash = formatSessionHash("node/prod 1", "sess:a/b");
    expect(hash).toBe("#/nodes/node%2Fprod%201/sessions/sess%3Aa%2Fb");
    expect(parseSessionHash(hash)).toEqual({
      nodeId: "node/prod 1",
      sessionId: "sess:a/b",
    });
  });

  it("returns null for empty, unrelated, or malformed hashes", () => {
    expect(parseSessionHash("")).toBeNull();
    expect(parseSessionHash("#")).toBeNull();
    expect(parseSessionHash("#/other/path")).toBeNull();
    expect(parseSessionHash("#/nodes/homelab/sessions/")).toBeNull();
    expect(parseSessionHash("#/nodes//sessions/sess-1")).toBeNull();
    expect(parseSessionHash("#/nodes/%ZZ/sessions/sess-1")).toBeNull();
  });

  it("uses replaceState by default and pushState when mode is push without duplicating identical hashes", () => {
    const pushSpy = vi.spyOn(window.history, "pushState");
    const replaceSpy = vi.spyOn(window.history, "replaceState");

    syncSessionHash("node-1", "sess-1", false, "replace");
    expect(replaceSpy).toHaveBeenCalledTimes(1);
    expect(pushSpy).toHaveBeenCalledTimes(0);
    expect(window.location.hash).toBe("#/nodes/node-1/sessions/sess-1");

    // Calling again with the same route is a no-op
    syncSessionHash("node-1", "sess-1", false, "push");
    expect(pushSpy).toHaveBeenCalledTimes(0);

    // Deliberate switch pushes one entry
    syncSessionHash("node-2", "sess-1", false, "push");
    expect(pushSpy).toHaveBeenCalledTimes(1);
    expect(window.location.hash).toBe("#/nodes/node-2/sessions/sess-1");

    // Technical not_found cleanup replaces without pushing
    syncSessionHash("node-2", "sess-1", true, "replace");
    expect(replaceSpy).toHaveBeenCalledTimes(2);
    expect(pushSpy).toHaveBeenCalledTimes(1);
    expect(window.location.hash).toBe("");
  });

  it("normalizes non-root pathnames back to '/' when syncing session or empty routes", () => {
    window.history.replaceState(
      null,
      "",
      "/mnt/data/ai-network/report.html?view=1#/nodes/node-1/sessions/sess-1",
    );

    syncSessionHash("node-1", "sess-1", false, "replace");
    expect(window.location.pathname).toBe("/");
    expect(window.location.search).toBe("?view=1");
    expect(window.location.hash).toBe("#/nodes/node-1/sessions/sess-1");

    window.history.replaceState(null, "", "/mnt/data/ai-network/report.html");
    syncSessionHash(null, null, false, "replace");
    expect(window.location.pathname).toBe("/");
    expect(window.location.hash).toBe("");
  });
});
