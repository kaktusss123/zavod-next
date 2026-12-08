import { describe, expect, it } from "vitest";
import { deduplicatePaths } from "../firstSendState.js";
import {
  countTrailingWhitespace,
  isPathCoveredBy,
  matchesProjectQuery,
  reduceCoveredProjectPaths,
  validateManualProjectPath,
} from "../projectPaths.js";

describe("projectPaths Unix validation, verbatim preservation, and parent coverage", () => {
  it.each([
    "/Users/dev/zavod-next",
    "/Users/dev/my repo",
    "/a ",
    "/a  ",
    "/A",
    "/",
  ])("accepts valid absolute Unix path %j verbatim without mutating bytes", (input) => {
    const res = validateManualProjectPath(input);
    expect(res).toEqual({ ok: true, path: input });
  });

  it.each([
    "",
    "   ",
    " /leading/space",
    "relative/path",
    "./relative",
    "~/repo",
    "/a/",
    "/Users//dev/zavod-next",
    "/a/../b",
    "/a/link/..",
    "/a/./b",
    "//server/share",
    "\\\\server\\share",
    "/mixed\\path",
    "C:\\work\\app",
    "C:\\",
    "C:/mixed/windows",
    "C:relative",
    "/bad\u0000path",
  ])("rejects unsupported, ambiguous, or non-absolute path %j", (input) => {
    const res = validateManualProjectPath(input);
    expect(res.ok).toBe(false);
  });

  it("enforces exact segment boundaries and case sensitivity for parent-child coverage", () => {
    expect(isPathCoveredBy("/a/b", "/a")).toBe(true);
    expect(isPathCoveredBy("/a/b/c", "/a")).toBe(true);
    expect(isPathCoveredBy("/a", "/a")).toBe(true);
    expect(isPathCoveredBy("/a /b", "/a ")).toBe(true);

    // Prefix without segment boundary, trailing space, or different case must never match
    expect(isPathCoveredBy("/ab", "/a")).toBe(false);
    expect(isPathCoveredBy("/a ", "/a")).toBe(false);
    expect(isPathCoveredBy("/a/b", "/a ")).toBe(false);
    expect(isPathCoveredBy("/A/b", "/a")).toBe(false);
    expect(isPathCoveredBy("/a-other/x", "/a")).toBe(false);
    expect(isPathCoveredBy("C:\\work\\app", "C:\\work")).toBe(false);
    expect(isPathCoveredBy("/a/../b", "/a")).toBe(false);
  });

  it("reduces covered children while preserving distinct trailing-space and sibling paths verbatim", () => {
    const reduced = reduceCoveredProjectPaths([
      "/work/a/sub",
      "/work/a",
      "/work/a ",
      "/work/ab",
      "/work/a",
    ]);
    expect(reduced.effective).toEqual(["/work/a", "/work/a ", "/work/ab"]);
    expect(reduced.covered).toEqual([
      { path: "/work/a/sub", coveredBy: "/work/a" },
    ]);
    expect(deduplicatePaths(["/a", "/a ", "/a", "/a  "])).toEqual([
      "/a",
      "/a ",
      "/a  ",
    ]);
    expect(countTrailingWhitespace("/a")).toBe(0);
    expect(countTrailingWhitespace("/a ")).toBe(1);
    expect(countTrailingWhitespace("/a  ")).toBe(2);
  });

  it("matches project paths by basename or full path case-insensitively", () => {
    expect(matchesProjectQuery("/Users/demo/work/zavod-next", "ZAVOD")).toBe(true);
    expect(matchesProjectQuery("/Users/demo/work/zavod-next", "demo/work")).toBe(true);
    expect(matchesProjectQuery("/Users/demo/work/zavod-next", "other")).toBe(false);
  });
});
