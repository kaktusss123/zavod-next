import { describe, expect, it } from "vitest";
import { deduplicatePaths } from "../firstSendState.js";
import {
  buildDirectoryBreadcrumbs,
  countTrailingWhitespace,
  formatCompactProjectPath,
  formatProjectChipLabel,
  isPathCoveredBy,
  isPathInputQuery,
  matchesProjectQuery,
  matchesProjectSearch,
  normalizePathForManualAdd,
  parsePathQuery,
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
    expect(matchesProjectSearch("/Users/demo/work/zavod-next", "~/work", "/Users/demo")).toBe(true);
  });

  it("formats compact ~/ paths, breadcrumbs, path-query splits, manual normalization, and disambiguated chip labels", () => {
    expect(formatCompactProjectPath("/Users/demo", "/Users/demo")).toBe("~");
    expect(formatCompactProjectPath("/Users/demo/repos/app", "/Users/demo")).toBe("~/repos/app");
    expect(formatCompactProjectPath("/var/log", "/Users/demo")).toBe("/var/log");

    expect(isPathInputQuery("~/repos")).toBe(true);
    expect(isPathInputQuery("/tmp")).toBe(true);
    expect(isPathInputQuery("C:\\work\\app")).toBe(true);
    expect(isPathInputQuery("zavod")).toBe(false);

    expect(parsePathQuery("~/")).toEqual({ dirPath: "~", leafFilter: "", includeHidden: false });
    expect(parsePathQuery("~/repos/zav")).toEqual({
      dirPath: "~/repos",
      leafFilter: "zav",
      includeHidden: false,
    });
    expect(parsePathQuery("~/repos/")).toEqual({
      dirPath: "~/repos",
      leafFilter: "",
      includeHidden: false,
    });
    expect(parsePathQuery("~/repos/.con")).toEqual({
      dirPath: "~/repos",
      leafFilter: ".con",
      includeHidden: true,
    });

    expect(normalizePathForManualAdd("~/repos/app/", "/Users/demo")).toEqual({
      ok: true,
      path: "/Users/demo/repos/app",
    });
    expect(normalizePathForManualAdd("/tmp/../etc", "/Users/demo").ok).toBe(false);
    expect(normalizePathForManualAdd("C:\\work\\app", "/Users/demo").ok).toBe(false);

    expect(buildDirectoryBreadcrumbs("/Users/demo/repos/app", "/Users/demo")).toEqual([
      { label: "~", path: "/Users/demo" },
      { label: "repos", path: "/Users/demo/repos" },
      { label: "app", path: "/Users/demo/repos/app" },
    ]);
    expect(buildDirectoryBreadcrumbs("/var/log", "/Users/demo")).toEqual([
      { label: "/", path: "/" },
      { label: "var", path: "/var" },
      { label: "log", path: "/var/log" },
    ]);

    const visible = ["/Users/demo/repos/app", "/Users/demo/work/app", "/Users/demo/repos/fleet"];
    expect(formatProjectChipLabel("/Users/demo/repos/app", visible)).toBe("repos/app");
    expect(formatProjectChipLabel("/Users/demo/work/app", visible)).toBe("work/app");
    expect(formatProjectChipLabel("/Users/demo/repos/fleet", visible)).toBe("fleet");
  });
});
