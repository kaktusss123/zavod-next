import { describe, expect, it } from "vitest";
import type { ProjectRef } from "../../gen/client.js";
import {
  computeHunkInlineDiffs,
  computeInlineDiff,
  diffSideLabel,
  extractMeaningfulGitMeta,
  matchesDiffPathFilter,
  parseDiffHunkSections,
  parseUnifiedDiffPatch,
  resolveTargetLine,
  summarizeDiffFiles,
  type DiffFile,
} from "../diffFiles.js";
import {
  classifyMarkdownHref,
  renderMarkdown,
  resolveMarkdownFileTarget,
} from "../markdown.js";

function makeProject(
  name: string,
  canonicalPath: string,
  overrides: Partial<ProjectRef> = {},
): ProjectRef {
  return {
    name,
    canonicalPath,
    kind: "repo",
    addedAt: "2026-01-01T00:00:00Z",
    bindingId: `bind-${name}`,
    ...overrides,
  };
}

describe("parseUnifiedDiffPatch and diff summaries", () => {
  it("tracks left and right line numbers, preserves +++/--- content inside hunks, and handles no-newline markers", () => {
    const patch = [
      "diff --git a/src/doc.md b/src/doc.md",
      "index 1111111..2222222 100644",
      "--- a/src/doc.md",
      "+++ b/src/doc.md",
      "@@ -10,4 +10,5 @@",
      " heading",
      "---- old horizontal rule",
      "++++ new marker inside hunk",
      "+added line",
      " tail",
      "\\ No newline at end of file",
    ].join("\n");

    const lines = parseUnifiedDiffPatch(patch);
    const meta = lines.filter((l) => l.kind === "meta");
    expect(meta).toHaveLength(4);

    const hunk = lines.find((l) => l.kind === "hunk");
    expect(hunk?.oldLine).toBeNull();
    expect(hunk?.newLine).toBeNull();

    // Content lines starting with --- or +++ inside a hunk must stay del/add, NOT meta.
    const delRule = lines.find((l) => l.text === "---- old horizontal rule");
    expect(delRule).toMatchObject({ kind: "del", oldLine: 11, newLine: null });

    const addMarker = lines.find((l) => l.text === "++++ new marker inside hunk");
    expect(addMarker).toMatchObject({ kind: "add", oldLine: null, newLine: 11 });

    const added = lines.find((l) => l.text === "+added line");
    expect(added).toMatchObject({ kind: "add", oldLine: null, newLine: 12 });

    const tail = lines.find((l) => l.text === " tail");
    expect(tail).toMatchObject({ kind: "context", oldLine: 12, newLine: 13 });

    const noNewline = lines.find((l) => l.kind === "no_newline");
    expect(noNewline).toMatchObject({ oldLine: null, newLine: null });
  });

  it("counts unique paths separately from staged/unstaged entries and matches oldPath in path filter", () => {
    const files: DiffFile[] = [
      {
        projectName: "repo-a",
        path: "src/shared.ts",
        status: "modified",
        staged: true,
        binary: false,
        additions: 5,
        deletions: 0,
        truncated: false,
      },
      {
        projectName: "repo-a",
        path: "src/shared.ts",
        status: "modified",
        staged: false,
        binary: false,
        additions: 0,
        deletions: 5,
        truncated: false,
      },
      {
        projectName: "repo-a",
        path: "src/renamed-new.ts",
        oldPath: "src/legacy-old.ts",
        status: "renamed",
        staged: true,
        binary: false,
        additions: 1,
        deletions: 1,
        truncated: false,
      },
    ];

    expect(summarizeDiffFiles(files)).toEqual({
      uniquePaths: 2,
      stagedEntries: 2,
      unstagedEntries: 1,
      untrackedEntries: 0,
    });
    expect(diffSideLabel(files[0]!)).toBe("HEAD → индекс");
    expect(diffSideLabel(files[1]!)).toBe("Индекс → рабочее дерево");
    expect(matchesDiffPathFilter(files[2]!, "legacy-old")).toBe(true);
    expect(matchesDiffPathFilter(files[2]!, "renamed-new")).toBe(true);
  });

  it("computes bounded word-level intra-line diff ranges and skips oversized or unrelated lines", () => {
    const simple = computeInlineDiff(
      "const DIFF_PAGE_LIMIT = 50;",
      "const DIFF_PAGE_LIMIT = 200;",
    );
    expect(simple.delRanges).toEqual([{ start: 24, end: 26 }]);
    expect(simple.addRanges).toEqual([{ start: 24, end: 27 }]);

    const multiEdit = computeInlineDiff(
      "func render(oldName string, count int) error {",
      "func render(newName string, total int) error {",
    );
    expect(multiEdit.delRanges.map((r) => "func render(oldName string, count int) error {".slice(r.start, r.end))).toEqual([
      "oldName",
      "count",
    ]);
    expect(multiEdit.addRanges.map((r) => "func render(newName string, total int) error {".slice(r.start, r.end))).toEqual([
      "newName",
      "total",
    ]);

    // Lines exceeding 1000 chars are skipped for O(1) safety.
    const longA = "a".repeat(1001);
    const longB = "a".repeat(1000) + "b";
    expect(computeInlineDiff(longA, longB)).toEqual({ delRanges: [], addRanges: [] });

    // Completely unrelated non-trivial lines do not produce noisy full-line highlights.
    expect(
      computeInlineDiff(
        "return computeLegacyDigest(payload);",
        "if err := ctx.Err(); err != nil {",
      ),
    ).toEqual({ delRanges: [], addRanges: [] });

    // Paired del/add runs in a hunk map ranges by line.index.
    const parsed = parseUnifiedDiffPatch(
      [
        "@@ -1,3 +1,3 @@",
        " keep",
        "-let limit = 50;",
        "+let limit = 200;",
        " tail",
      ].join("\n"),
    );
    const hunk = parseDiffHunkSections(parsed).hunks[0]!;
    const inlineMap = computeHunkInlineDiffs(hunk.lines);
    expect(inlineMap.size).toBe(2);
    const delLine = hunk.lines.find((l) => l.kind === "del")!;
    const addLine = hunk.lines.find((l) => l.kind === "add")!;
    expect(inlineMap.get(delLine.index)).toEqual([{ start: 12, end: 14 }]);
    expect(inlineMap.get(addLine.index)).toEqual([{ start: 12, end: 15 }]);
  });

  it("extracts meaningful git metadata badges while hiding standard git plumbing", () => {
    const routine = parseDiffHunkSections(
      parseUnifiedDiffPatch(
        [
          "diff --git a/src/a.ts b/src/a.ts",
          "new file mode 100644",
          "index 0000000..1111111",
          "--- /dev/null",
          "+++ b/src/a.ts",
          "@@ -0,0 +1 @@",
          "+export const x = 1;",
        ].join("\n"),
      ),
    );
    expect(extractMeaningfulGitMeta(routine.leadingMeta)).toEqual([]);

    const meaningful = parseDiffHunkSections(
      parseUnifiedDiffPatch(
        [
          "diff --git a/scripts/run.sh b/scripts/deploy.sh",
          "old mode 100644",
          "new mode 100755",
          "similarity index 92%",
          "rename from scripts/run.sh",
          "rename to scripts/deploy.sh",
          "--- a/scripts/run.sh",
          "+++ b/scripts/deploy.sh",
          "@@ -1 +1 @@",
          "-echo old",
          "+echo new",
        ].join("\n"),
      ),
    );
    expect(extractMeaningfulGitMeta(meaningful.leadingMeta)).toEqual([
      { label: "сходство 92%", tone: "accent" },
      { label: "права: 100644 → 100755", tone: "warning" },
    ]);

    const symlink = parseDiffHunkSections(
      parseUnifiedDiffPatch(
        [
          "diff --git a/bin/link b/bin/link",
          "new file mode 120000",
          "index 0000000..2222222",
          "--- /dev/null",
          "+++ b/bin/link",
          "@@ -0,0 +1 @@",
          "+../target",
        ].join("\n"),
      ),
    );
    expect(extractMeaningfulGitMeta(symlink.leadingMeta)).toEqual([
      { label: "симлинк (120000)", tone: "accent" },
    ]);
  });
});

describe("resolveTargetLine (shifted/missing line 146 verification)", () => {
  it("resolves an exact line when content matches", () => {
    const lines = Array.from({ length: 150 }, (_, i) => `line-${i + 1}`);
    const res = resolveTargetLine(
      lines,
      {
        line: 146,
        expectedText: "line-146",
        contextBefore: "line-145",
        contextAfter: "line-147",
      },
      false,
    );
    expect(res).toEqual({ status: "exact", line: 146, warning: null });
  });

  it("warns and points to confirmed shifted line 145 when edits shifted original line 146", () => {
    const lines = Array.from({ length: 150 }, (_, i) => `line-${i + 1}`);
    // Delete line 10 so original line 146 shifts to 145.
    lines.splice(9, 1);
    const res = resolveTargetLine(
      lines,
      {
        line: 146,
        expectedText: "line-146",
        contextBefore: "line-145",
        contextAfter: "line-147",
      },
      false,
    );
    expect(res.status).toBe("shifted");
    if (res.status === "shifted") {
      expect(res.requestedLine).toBe(146);
      expect(res.resolvedLine).toBe(145);
      expect(res.warning).toContain("146");
      expect(res.warning).toContain("145");
    }
  });

  it("refuses to silently pick an unverified duplicate line when context is ambiguous", () => {
    const lines = ["return true;", "x = 1;", "return true;", "y = 2;"];
    const res = resolveTargetLine(
      lines,
      {
        line: 4,
        expectedText: "return true;",
        contextBefore: "nonexistent",
      },
      false,
    );
    expect(res.status).toBe("missing");
    if (res.status === "missing") {
      expect(res.warning).toContain("несколько раз");
    }
  });

  it("reports missing line when file shrank below line 146 and reports truncation when file was truncated", () => {
    const shortLines = ["a", "b", "c"];
    const missing = resolveTargetLine(shortLines, { line: 146 }, false);
    expect(missing.status).toBe("missing");
    expect(missing.warning).toContain("146");

    const truncated = resolveTargetLine(shortLines, { line: 146 }, true);
    expect(truncated.status).toBe("truncated");
    expect(truncated.warning).toContain("обрезан");
  });
});

describe("classifyMarkdownHref and resolveMarkdownFileTarget", () => {
  it("distinguishes external URLs, anchors, mailto, and safe file+line links while preserving spaces, Unicode, and colons", () => {
    expect(classifyMarkdownHref("https://example.com/a")).toEqual({
      kind: "external",
      href: "https://example.com/a",
    });
    expect(classifyMarkdownHref("#heading-1")).toEqual({
      kind: "anchor",
      hash: "#heading-1",
    });
    expect(classifyMarkdownHref("mailto:dev@example.com")).toEqual({
      kind: "mailto",
      href: "mailto:dev@example.com",
    });

    expect(classifyMarkdownHref("src/main.ts:146:12")).toEqual({
      kind: "file",
      rawHref: "src/main.ts:146:12",
      path: "src/main.ts",
      line: 146,
      column: 12,
      isAbsolute: false,
    });

    expect(classifyMarkdownHref("docs/%D0%BE%D1%82%D1%87%D1%91%D1%82%202026:v1.md#L42")).toEqual({
      kind: "file",
      rawHref: "docs/%D0%BE%D1%82%D1%87%D1%91%D1%82%202026:v1.md#L42",
      path: "docs/отчёт 2026:v1.md",
      line: 42,
      column: null,
      isAbsolute: false,
    });

    expect(classifyMarkdownHref("docs/2026:notes.md")).toMatchObject({
      kind: "file",
      path: "docs/2026:notes.md",
      line: null,
    });

    // Rejects dangerous schemes, UNC paths, traversal, and double-encoded traversal.
    for (const bad of [
      "javascript:alert(1)",
      "file:///etc/passwd",
      "data:text/plain,hi",
      "//evil.example/file.ts",
      "\\\\server\\share\\file.ts",
      "../outside.ts",
      "src/../../etc/passwd",
      "src/%252e%252e/secret.txt",
    ]) {
      expect(classifyMarkdownHref(bad), bad).toEqual({ kind: "unsafe" });
    }

    // Rendered markdown strips unsafe traversal hrefs while marking safe file links.
    const html = renderMarkdown(
      "[ok](src/main.ts:146) [bad](../secret.txt) [file](file:///etc/passwd)",
    );
    expect(html).toContain('data-zavod-file-href="src/main.ts:146"');
    expect(html).not.toContain("secret.txt");
    expect(html).not.toContain("file:///etc/passwd");
  });

  it("selects the narrowest root for absolute paths and returns explicit candidates for ambiguous relative paths", () => {
    const projects = [
      makeProject("outer", "/work"),
      makeProject("inner", "/work/sub"),
    ];

    const absParsed = classifyMarkdownHref("/work/sub/src/app.ts#L146");
    expect(absParsed.kind).toBe("file");
    if (absParsed.kind === "file") {
      const resolved = resolveMarkdownFileTarget(absParsed, projects, "/tmp/session");
      expect(resolved.status).toBe("resolved");
      if (resolved.status === "resolved") {
        expect(resolved.candidate.projectName).toBe("inner");
        expect(resolved.candidate.relativePath).toBe("src/app.ts");
        expect(resolved.candidate.line).toBe(146);
      }
    }

    const outsideParsed = classifyMarkdownHref("/etc/hosts#L12");
    if (outsideParsed.kind === "file") {
      expect(
        resolveMarkdownFileTarget(outsideParsed, projects, "/tmp/session"),
      ).toEqual({
        status: "resolved",
        candidate: {
          rootKind: "host",
          projectName: null,
          bindingId: null,
          canonicalPath: "/",
          addedAt: null,
          fullPath: "/etc/hosts",
          relativePath: "/etc/hosts",
          line: 12,
        },
      });
    }

    const relParsed = classifyMarkdownHref("src/app.ts:10");
    if (relParsed.kind === "file") {
      const ambiguous = resolveMarkdownFileTarget(relParsed, projects, "/tmp/session");
      expect(ambiguous.status).toBe("ambiguous");
      if (ambiguous.status === "ambiguous") {
        expect(ambiguous.candidates.map((c) => c.fullPath)).toEqual([
          "/work/src/app.ts",
          "/work/sub/src/app.ts",
          "/tmp/session/src/app.ts",
        ]);
      }
    }
  });
});
