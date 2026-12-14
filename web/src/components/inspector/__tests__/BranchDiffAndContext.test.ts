// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceDiff } from "../../../gen/client.js";
import type { ZavodApi } from "../../../lib/api.js";
import {
  diffFileKey,
  parseDiffHunkSections,
  parseUnifiedDiffPatch,
} from "../../../lib/diffFiles.js";
import { createTestStores } from "../../__tests__/shellFixtures.js";
import ChangesTab from "../ChangesTab.svelte";
import FileViewerModal from "../FileViewerModal.svelte";
import RightInspector from "../RightInspector.svelte";

async function flushAll(): Promise<void> {
  flushSync();
  await tick();
  await Promise.resolve();
  flushSync();
  await tick();
}

describe("BranchDiffAndContext", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("parses unified diff hunk sections with accurate old/new inclusive bounds", () => {
    const patch = [
      "diff --git a/src/a.ts b/src/a.ts",
      "--- a/src/a.ts",
      "+++ b/src/a.ts",
      "@@ -10,4 +10,5 @@ function alpha()",
      " line10",
      "+inserted",
      " line11",
      " line12",
      " line13",
      "@@ -40,3 +41,3 @@ function beta()",
      " line40",
      "-old41",
      "+new42",
      " line42",
    ].join("\n");

    const parsed = parseUnifiedDiffPatch(patch);
    const sections = parseDiffHunkSections(parsed);
    expect(sections.leadingMeta).toHaveLength(3);
    expect(sections.hunks).toHaveLength(2);
    expect(sections.hunks[0]!.oldStart).toBe(10);
    expect(sections.hunks[0]!.oldEnd).toBe(13);
    expect(sections.hunks[0]!.newStart).toBe(10);
    expect(sections.hunks[0]!.newEnd).toBe(14);
    expect(sections.hunks[1]!.oldStart).toBe(40);
    expect(sections.hunks[1]!.oldEnd).toBe(42);
    expect(sections.hunks[1]!.newStart).toBe(41);
    expect(sections.hunks[1]!.newEnd).toBe(43);

    // Deleted and recreated untracked entries for the same path must not collide in mode=branch.
    const delKey = diffFileKey(
      { projectName: "repo-a", path: "src/foo.ts", staged: false, status: "deleted" },
      "root-1",
    );
    const untrackedKey = diffFileKey(
      { projectName: "repo-a", path: "src/foo.ts", staged: false, status: "untracked" },
      "root-1",
    );
    expect(delKey).not.toBe(untrackedKey);
  });

  it("auto-switches clean working tree with commits ahead, supports mode & commit picker, expands hunk context, and opens deleted files at leftRef", async () => {
    const fullFileLines = Array.from({ length: 45 }, (_, idx) => `const line${idx + 1} = ${idx + 1};`);
    const baseSha = "1111111111111111111111111111111111111111";
    const headSha = "2222222222222222222222222222222222222222";
    const commit1Sha = "3333333333333333333333333333333333333333";

    const commitsList = [
      {
        sha: headSha,
        shortSha: "2222222",
        subject: "chore: delete legacy helper",
        authorName: "Dev",
        authoredAt: "2026-12-11T10:00:00Z",
      },
      {
        sha: commit1Sha,
        shortSha: "3333333",
        subject: "feat: update app.ts",
        authorName: "Dev",
        authoredAt: "2026-12-11T09:00:00Z",
      },
    ];

    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockImplementation(async (_node, _sess, opts) => {
      if (!opts?.mode || opts.mode === "working") {
        return {
          files: [],
          truncated: false,
          mode: "working",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          leftRef: headSha,
          aheadCount: 2,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      if (opts.mode === "commits") {
        return {
          files: [
            {
              projectName: "repo-a",
              path: "src/app.ts",
              status: "modified",
              staged: false,
              additions: 1,
              deletions: 1,
              binary: false,
              truncated: false,
              leftRef: baseSha,
              rightRef: headSha,
              patch: [
                "diff --git a/src/app.ts b/src/app.ts",
                "--- a/src/app.ts",
                "+++ b/src/app.ts",
                "@@ -8,3 +8,3 @@",
                " const line8 = 8;",
                "-const line9 = 0;",
                "+const line9 = 9;",
                " const line10 = 10;",
                "@@ -35,3 +35,3 @@",
                " const line35 = 35;",
                "-const line36 = 0;",
                "+const line36 = 36;",
                " const line37 = 37;",
              ].join("\n"),
            },
            {
              projectName: "repo-a",
              path: "src/legacy.ts",
              status: "deleted",
              staged: false,
              additions: 0,
              deletions: 2,
              binary: false,
              truncated: false,
              leftRef: baseSha,
              patch: "@@ -1,2 +0,0 @@\n-old1\n-old2",
            },
          ],
          truncated: false,
          mode: "commits",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          leftRef: baseSha,
          rightRef: headSha,
          aheadCount: 2,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      if (opts.mode === "commit") {
        return {
          files: [
            {
              projectName: "repo-a",
              path: "src/legacy.ts",
              status: "deleted",
              staged: false,
              additions: 0,
              deletions: 2,
              binary: false,
              truncated: false,
              leftRef: commit1Sha,
              patch: "@@ -1,2 +0,0 @@\n-old1\n-old2",
            },
          ],
          truncated: false,
          mode: "commit",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          leftRef: commit1Sha,
          rightRef: headSha,
          aheadCount: 2,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      return {
        files: [],
        truncated: false,
        mode: opts.mode,
        baseRef: "main",
        mergeBaseSha: baseSha,
        headSha,
        aheadCount: 2,
        commits: commitsList,
      } satisfies WorkspaceDiff;
    });

    const readSessionFile = vi
      .fn<ZavodApi["readSessionFile"]>()
      .mockImplementation(async (_node, _sess, reqPath, ref) => {
        if (reqPath.endsWith("src/legacy.ts")) {
          return {
            path: reqPath,
            ref,
            sizeBytes: 10,
            binary: false,
            truncated: false,
            content: "old1\nold2\n",
          };
        }
        return {
          path: reqPath,
          ref,
          sizeBytes: fullFileLines.join("\n").length,
          binary: false,
          truncated: false,
          content: fullFileLines.join("\n") + "\n",
        };
      });

    const stores = createTestStores({ getLocalDiff, readSessionFile });
    stores.session.activeNodeId = "node-local";
    stores.session.activeSessionId = "sess-1";
    stores.session.session = {
      id: "sess-1",
      title: "Branch diff test",
      harness: "pi",
      status: "idle",
      workspaceDir: "/tmp/sess-1",
      createdAt: "2026-12-11T00:00:00Z",
      updatedAt: "2026-12-11T00:00:00Z",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
    };
    stores.session.projects = [
      {
        name: "repo-a",
        canonicalPath: "/repo/a",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      await flushAll();

      // Auto-switched from clean working tree to commits mode!
      expect(getLocalDiff).toHaveBeenCalledWith("node-local", "sess-1", { limit: 200 });
      expect(getLocalDiff).toHaveBeenCalledWith("node-local", "sess-1", {
        mode: "commits",
        limit: 200,
      });
      expect(host.querySelector('[data-testid="changes-ahead-count"]')?.textContent?.trim()).toBe("2");
      expect(host.querySelector('[data-testid="changes-commit-select"]')).not.toBeNull();

      // Expand src/app.ts card and expand the top gap (lines 1..7 <= 20 -> single button).
      const appCard = host.querySelector<HTMLElement>('[data-diff-card-key*="src/app.ts"]')!;
      appCard.querySelector<HTMLButtonElement>('button[data-testid="changes-card-toggle-btn"]')!.click();
      await flushAll();

      const expandAllGapBtn = appCard.querySelector<HTMLButtonElement>(
        '[data-testid="diff-expand-all-gap-btn"]',
      );
      expect(expandAllGapBtn).not.toBeNull();
      expandAllGapBtn!.click();
      await flushAll();

      await vi.waitFor(() => {
        expect(readSessionFile).toHaveBeenCalledWith(
          "node-local",
          "sess-1",
          "/repo/a/src/app.ts",
          headSha,
        );
        const expandedLines = appCard.querySelectorAll('[data-testid="diff-expanded-context-line"]');
        expect(expandedLines.length).toBe(7);
        expect(expandedLines[0]!.textContent).toContain("const line1 = 1;");
      });

      // Clicking Open file on deleted src/legacy.ts opens its historical version at baseSha!
      host
        .querySelector<HTMLButtonElement>('button[aria-label="Открыть файл src/legacy.ts"]')!
        .click();
      await flushAll();
      expect(readSessionFile).toHaveBeenCalledWith(
        "node-local",
        "sess-1",
        "/repo/a/src/legacy.ts",
        baseSha,
      );
      expect(stores.inspector.viewer.open).toBe(true);
      expect(stores.inspector.viewer.requestedRef).toBe(baseSha);

      // Select a single commit from the commit picker.
      const commitSelect = host.querySelector<HTMLSelectElement>(
        '[data-testid="changes-commit-select"]',
      )!;
      commitSelect.value = headSha;
      commitSelect.dispatchEvent(new Event("change", { bubbles: true }));
      await flushAll();
      expect(getLocalDiff).toHaveBeenLastCalledWith("node-local", "sess-1", {
        mode: "commit",
        commit: headSha,
        limit: 200,
      });

      // Explicitly switch back to working tree -> stays on working tree with 1-click button!
      host.querySelector<HTMLButtonElement>('[data-testid="changes-mode-working"]')!.click();
      await flushAll();
      await flushAll();
      expect(
        host.querySelector('[data-testid="changes-empty-switch-commits-btn"]')?.textContent,
      ).toContain("Показать коммиты ветки (2)");
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("displays short git ref badge in FileViewerModal when viewing a historical file revision", async () => {
    const sha = "abcdef1234567890abcdef1234567890abcdef12";
    const modal = mount(FileViewerModal, {
      target: host,
      props: {
        open: true,
        loading: false,
        error: null,
        requestedPath: "/repo/a/src/legacy.ts",
        requestedRef: sha,
        file: {
          path: "/repo/a/src/legacy.ts",
          ref: sha,
          sizeBytes: 10,
          binary: false,
          truncated: false,
          content: "old1\nold2\n",
        },
        onClose: () => {},
      },
    });

    try {
      await flushAll();
      const refBadge = document.body.querySelector('[data-testid="file-viewer-ref-badge"]');
      expect(refBadge).not.toBeNull();
      expect(refBadge?.textContent?.trim()).toBe("@ abcdef1");
    } finally {
      unmount(modal);
    }
  });

  it("steps through commits with prev/next buttons, suppresses pagination shift note on immutable commits mode, and shows cached commit immediately on return", async () => {
    const baseSha = "1111111111111111111111111111111111111111";
    const headSha = "2222222222222222222222222222222222222222";
    const olderSha = "3333333333333333333333333333333333333333";

    const commitsList = [
      {
        sha: headSha,
        shortSha: "2222222",
        subject: "feat: second commit",
        authorName: "Dev",
        authoredAt: "2026-12-11T10:00:00Z",
      },
      {
        sha: olderSha,
        shortSha: "3333333",
        subject: "feat: first commit",
        authorName: "Dev",
        authoredAt: "2026-12-11T09:00:00Z",
      },
    ];

    let holdNextHeadResolve: ((diff: WorkspaceDiff) => void) | null = null;
    let headFetches = 0;

    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockImplementation(async (_node, _sess, opts) => {
      if (!opts?.mode || opts.mode === "working") {
        return {
          files: [],
          truncated: false,
          mode: "working",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          aheadCount: 2,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      if (opts.mode === "commits") {
        return {
          files: [
            {
              projectName: "repo-a",
              path: "src/all.ts",
              status: "modified",
              staged: false,
              additions: 1,
              deletions: 0,
              binary: false,
              truncated: false,
              patch: "@@ -1 +1 @@\n+all",
            },
          ],
          nextCursor: "200",
          truncated: false,
          mode: "commits",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          aheadCount: 2,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      if (opts.mode === "commit" && opts.commit === headSha) {
        headFetches += 1;
        const payload: WorkspaceDiff = {
          files: [
            {
              projectName: "repo-a",
              path: "src/head-commit.ts",
              status: "modified",
              staged: false,
              additions: 1,
              deletions: 0,
              binary: false,
              truncated: false,
              patch: "@@ -1 +1 @@\n+head",
            },
          ],
          truncated: false,
          mode: "commit",
          baseRef: "main",
          mergeBaseSha: baseSha,
          headSha,
          aheadCount: 2,
          commits: commitsList,
        };
        if (headFetches >= 2) {
          return new Promise<WorkspaceDiff>((resolve) => {
            holdNextHeadResolve = resolve;
          });
        }
        return payload;
      }
      return {
        files: [
          {
            projectName: "repo-a",
            path: "src/older-commit.ts",
            status: "modified",
            staged: false,
            additions: 1,
            deletions: 0,
            binary: false,
            truncated: false,
            patch: "@@ -1 +1 @@\n+older",
          },
        ],
        truncated: false,
        mode: "commit",
        baseRef: "main",
        mergeBaseSha: baseSha,
        headSha,
        aheadCount: 2,
        commits: commitsList,
      } satisfies WorkspaceDiff;
    });

    const stores = createTestStores({ getLocalDiff });
    stores.session.activeNodeId = "node-local";
    stores.session.activeSessionId = "sess-1";
    stores.session.session = {
      id: "sess-1",
      title: "Commit step test",
      harness: "pi",
      status: "idle",
      workspaceDir: "/tmp/sess-1",
      createdAt: "2026-12-11T00:00:00Z",
      updatedAt: "2026-12-11T00:00:00Z",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
    };
    stores.session.projects = [
      {
        name: "repo-a",
        canonicalPath: "/repo/a",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      await flushAll();

      // Auto-switched to commits mode with nextCursor: pagination button shows Russian label,
      // and mutable-disk pagination warning is suppressed for immutable commits mode.
      expect(host.querySelector('[data-testid="changes-load-more-btn"]')?.textContent?.trim()).toBe(
        "Загрузить ещё изменения",
      );
      expect(host.querySelector('[data-testid="changes-pagination-note"]')).toBeNull();

      const prevBtn = host.querySelector<HTMLButtonElement>('[data-testid="changes-commit-prev-btn"]')!;
      const nextBtn = host.querySelector<HTMLButtonElement>('[data-testid="changes-commit-next-btn"]')!;
      expect(prevBtn.disabled).toBe(false);
      expect(nextBtn.disabled).toBe(true);

      // Step prev -> headSha (index 0).
      prevBtn.click();
      await flushAll();
      expect(host.textContent).toContain("src/head-commit.ts");
      expect(prevBtn.disabled).toBe(false);
      expect(nextBtn.disabled).toBe(true);

      // Step prev again -> olderSha (index 1).
      prevBtn.click();
      await flushAll();
      expect(host.textContent).toContain("src/older-commit.ts");
      expect(prevBtn.disabled).toBe(true);
      expect(nextBtn.disabled).toBe(false);

      // Step next -> returns to headSha; cached file renders IMMEDIATELY while refresh is pending.
      nextBtn.click();
      await flushAll();
      expect(host.textContent).toContain("src/head-commit.ts");
      expect(host.querySelector('[data-testid="changes-loading-state"]')).toBeNull();
      expect(holdNextHeadResolve).not.toBeNull();
      holdNextHeadResolve!({
        files: [
          {
            projectName: "repo-a",
            path: "src/head-commit.ts",
            status: "modified",
            staged: false,
            additions: 1,
            deletions: 0,
            binary: false,
            truncated: false,
            patch: "@@ -1 +1 @@\n+head",
          },
        ],
        truncated: false,
        mode: "commit",
        baseRef: "main",
        mergeBaseSha: baseSha,
        headSha,
        aheadCount: 2,
        commits: commitsList,
      });
      await flushAll();
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("never jumps back from auto-switched commits tab to empty working tree when workspaceRevision advances", async () => {
    const baseSha = "1111111111111111111111111111111111111111";
    const headSha = "2222222222222222222222222222222222222222";
    const commitsList = [
      {
        sha: headSha,
        shortSha: "2222222",
        subject: "feat: branch commit",
        authorName: "Dev",
        authoredAt: "2026-12-14T10:00:00Z",
      },
    ];
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockImplementation(async (_n, _s, opts) => {
      if (opts?.mode === "commits") {
        return {
          files: [
            {
              projectName: "repo-a",
              path: "src/feature.ts",
              status: "modified",
              staged: false,
              additions: 4,
              deletions: 1,
              binary: false,
              truncated: false,
              patch: "@@ -1 +1 @@\n+feature",
            },
          ],
          truncated: false,
          mode: "commits",
          baseRef: "origin/main",
          mergeBaseSha: baseSha,
          headSha,
          aheadCount: 1,
          commits: commitsList,
        } satisfies WorkspaceDiff;
      }
      return {
        files: [],
        truncated: false,
        mode: "working",
        baseRef: "origin/main",
        mergeBaseSha: baseSha,
        headSha,
        aheadCount: 1,
        commits: commitsList,
      } satisfies WorkspaceDiff;
    });

    const stores = createTestStores({ getLocalDiff });
    stores.session.activeNodeId = "node-local";
    stores.session.activeSessionId = "sess-1";
    stores.session.session = {
      id: "sess-1",
      title: "No tab jump test",
      harness: "agy",
      status: "running",
      workspaceDir: "/tmp/sess-1",
      createdAt: "2026-12-14T00:00:00Z",
      updatedAt: "2026-12-14T00:00:00Z",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
    };
    stores.session.projects = [
      {
        name: "repo-a",
        canonicalPath: "/repo/a",
        kind: "repo",
        addedAt: "2026-12-14T00:00:00Z",
      },
    ];

    const activeMount = mount(ChangesTab, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        active: true,
      },
    });

    try {
      await flushAll();
      await flushAll();

      // Auto-switched to commits on clean working tree.
      expect(stores.inspector.changes.getDiffMode("node-local", "sess-1")).toBe("commits");
      expect(host.textContent).toContain("src/feature.ts");

      // Advance workspaceRevision (e.g. read-only tool_call, turn completion, or WS resync):
      // MUST remain on commits tab and MUST NOT jump back to working tree.
      stores.session.workspaceRevision += 1;
      await flushAll();
      stores.session.workspaceRevision += 1;
      await flushAll();

      expect(stores.inspector.changes.getDiffMode("node-local", "sess-1")).toBe("commits");
      expect(
        host.querySelector('[data-testid="changes-mode-commits"]')?.getAttribute("aria-pressed"),
      ).toBe("true");
      expect(
        host.querySelector('[data-testid="changes-mode-working"]')?.getAttribute("aria-pressed"),
      ).toBe("false");
      expect(host.querySelector('[data-testid="changes-empty-clean"]')).toBeNull();
      expect(host.textContent).toContain("src/feature.ts");
    } finally {
      unmount(activeMount);
      stores.destroy();
    }
  });

  it("prefetches on hover and opens clean worktree with commits directly in commits mode without a working round-trip", async () => {
    const baseSha = "1111111111111111111111111111111111111111";
    const headSha = "2222222222222222222222222222222222222222";
    const inspectWorkspace = vi.fn<ZavodApi["inspectWorkspace"]>().mockResolvedValue({
      sessionDir: "/tmp/sess-1",
      sandboxRestartRequired: false,
      projects: [
        {
          project: {
            name: "zavod-next",
            canonicalPath: "/repos/zavod-next",
            kind: "repo",
            addedAt: "2026-12-14T00:00:00Z",
          },
          branch: "main",
          headSha: baseSha,
          dirty: false,
          stagedCount: 0,
          unstagedCount: 0,
          untrackedCount: 0,
          worktrees: [
            {
              name: "zavod-next@feat-fast",
              path: "/tasks/feat-fast/zavod-next",
              branch: "feat/fast",
              baseBranch: "main",
              aheadCount: 4,
              headSha,
              dirty: false,
              stagedCount: 0,
              unstagedCount: 0,
              untrackedCount: 0,
            },
          ],
        },
      ],
    });
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockResolvedValue({
      files: [
        {
          projectName: "zavod-next@feat-fast",
          path: "src/fast.ts",
          status: "modified",
          staged: false,
          additions: 10,
          deletions: 2,
          binary: false,
          truncated: false,
          patch: "@@ -1 +1 @@\n+fast",
        },
      ],
      truncated: false,
      mode: "commits",
      baseRef: "origin/main",
      mergeBaseSha: baseSha,
      headSha,
      aheadCount: 4,
      commits: [
        {
          sha: headSha,
          shortSha: "2222222",
          subject: "feat: fast diff",
          authorName: "Dev",
          authoredAt: "2026-12-14T10:00:00Z",
        },
      ],
    } satisfies WorkspaceDiff);

    const stores = createTestStores({ inspectWorkspace, getLocalDiff });
    stores.session.activeNodeId = "node-local";
    stores.session.activeSessionId = "sess-1";
    stores.session.session = {
      id: "sess-1",
      title: "Direct commits open",
      harness: "agy",
      status: "idle",
      workspaceDir: "/tmp/sess-1",
      createdAt: "2026-12-14T00:00:00Z",
      updatedAt: "2026-12-14T00:00:00Z",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
    };
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-14T00:00:00Z",
      },
    ];

    const onTabChange = vi.fn();
    const inspectorMount = mount(RightInspector, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        writeDisabledReason: null,
        activeTab: "workspace",
        hasActiveSession: true,
        onTabChange,
        onClose: () => {},
      },
    });
    let changesMount: ReturnType<typeof mount> | null = null;

    try {
      await flushAll();
      await flushAll();

      const wtBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="workspace-linked-worktree"] [data-testid="workspace-open-changes-btn"]',
      )!;
      expect(wtBtn).not.toBeNull();

      // Hover prefetches mode=commits directly (zero working-tree requests).
      wtBtn.dispatchEvent(new Event("pointerenter", { bubbles: false }));
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledTimes(1);
      expect(getLocalDiff).toHaveBeenCalledWith("node-local", "sess-1", {
        project: "zavod-next@feat-fast",
        mode: "commits",
        limit: 200,
      });

      // Clicking opens Changes directly in commits mode and reuses the fresh prefetched diff immediately (0 extra calls).
      wtBtn.click();
      expect(onTabChange).toHaveBeenCalledWith("changes");
      expect(stores.inspector.changes.getDiffMode("node-local", "sess-1")).toBe("commits");

      const changesHost = document.createElement("div");
      host.appendChild(changesHost);
      changesMount = mount(ChangesTab, {
        target: changesHost,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
          overlayMode: true,
        },
      });
      await flushAll();

      expect(getLocalDiff).toHaveBeenCalledTimes(1);
      expect(changesHost.querySelector('[data-testid="changes-loading-state"]')).toBeNull();
      expect(changesHost.textContent).toContain("src/fast.ts");
    } finally {
      if (changesMount) unmount(changesMount);
      unmount(inspectorMount);
      stores.destroy();
    }
  });

  it("coalesces an in-flight hover prefetch when clicking before it resolves", async () => {
    const baseSha = "1111111111111111111111111111111111111111";
    const headSha = "2222222222222222222222222222222222222222";
    let resolveDiff!: (value: WorkspaceDiff) => void;
    const pendingDiff = new Promise<WorkspaceDiff>((resolve) => {
      resolveDiff = resolve;
    });

    const inspectWorkspace = vi.fn<ZavodApi["inspectWorkspace"]>().mockResolvedValue({
      sessionDir: "/tmp/sess-1",
      sandboxRestartRequired: false,
      projects: [
        {
          project: {
            name: "zavod-next",
            canonicalPath: "/repos/zavod-next",
            kind: "repo",
            addedAt: "2026-12-14T00:00:00Z",
          },
          branch: "main",
          headSha: baseSha,
          dirty: false,
          stagedCount: 0,
          unstagedCount: 0,
          untrackedCount: 0,
          worktrees: [
            {
              name: "zavod-next@feat-inflight",
              path: "/tasks/feat-inflight/zavod-next",
              branch: "feat/inflight",
              baseBranch: "main",
              aheadCount: 2,
              headSha,
              dirty: false,
              stagedCount: 0,
              unstagedCount: 0,
              untrackedCount: 0,
            },
          ],
        },
      ],
    });
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockReturnValue(pendingDiff);

    const stores = createTestStores({ inspectWorkspace, getLocalDiff });
    stores.session.activeNodeId = "node-local";
    stores.session.activeSessionId = "sess-1";
    stores.session.session = {
      id: "sess-1",
      title: "In-flight prefetch",
      harness: "agy",
      status: "idle",
      workspaceDir: "/tmp/sess-1",
      createdAt: "2026-12-14T00:00:00Z",
      updatedAt: "2026-12-14T00:00:00Z",
      queuePaused: false,
      hasUncertain: false,
      sandboxRestartRequired: false,
    };
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-14T00:00:00Z",
      },
    ];

    const onTabChange = vi.fn();
    const inspectorMount = mount(RightInspector, {
      target: host,
      props: {
        session: stores.session,
        inspector: stores.inspector,
        writeDisabledReason: null,
        activeTab: "workspace",
        hasActiveSession: true,
        onTabChange,
        onClose: () => {},
      },
    });
    let changesMount: ReturnType<typeof mount> | null = null;

    try {
      await flushAll();
      await flushAll();

      const wtBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="workspace-linked-worktree"] [data-testid="workspace-open-changes-btn"]',
      )!;
      expect(wtBtn).not.toBeNull();

      // Start background hover prefetch, then immediately click and mount ChangesTab BEFORE it resolves.
      wtBtn.dispatchEvent(new Event("pointerenter", { bubbles: false }));
      expect(getLocalDiff).toHaveBeenCalledTimes(1);

      wtBtn.click();
      expect(onTabChange).toHaveBeenCalledWith("changes");

      const changesHost = document.createElement("div");
      host.appendChild(changesHost);
      changesMount = mount(ChangesTab, {
        target: changesHost,
        props: {
          session: stores.session,
          inspector: stores.inspector,
          active: true,
          overlayMode: true,
        },
      });
      await flushAll();

      // Mounting ChangesTab must coalesce with the already in-flight prefetch (still 1 HTTP call total).
      expect(getLocalDiff).toHaveBeenCalledTimes(1);

      resolveDiff({
        mode: "commits",
        baseRef: "origin/main",
        mergeBaseSha: baseSha,
        headSha,
        aheadCount: 2,
        commits: [
          {
            sha: headSha,
            shortSha: headSha.slice(0, 7),
            subject: "feat: coalesce prefetch",
            authorName: "Dev",
            authoredAt: "2026-12-14T00:00:00Z",
          },
        ],
        files: [
          {
            projectName: "zavod-next@feat-inflight",
            path: "src/coalesced.ts",
            status: "modified",
            staged: false,
            binary: false,
            additions: 5,
            deletions: 1,
            patch: "@@ -1 +1 @@\n-old\n+new",
            truncated: false,
          },
        ],
        truncated: false,
      });
      await flushAll();

      expect(getLocalDiff).toHaveBeenCalledTimes(1);
      expect(changesHost.textContent).toContain("src/coalesced.ts");
    } finally {
      if (changesMount) unmount(changesMount);
      unmount(inspectorMount);
      stores.destroy();
    }
  });
});
