import { describe, expect, it } from "vitest";
import { formatSessionHash, parseSessionHash } from "../sessionRoute.js";

describe("sessionRoute", () => {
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
});
