import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { ZavodApi } from "../../lib/api.js";
import { extractToolEditDiff, formatToolOutputText, formatToolStation, parsePlanToolSteps } from "../../lib/toolPresentation.js";
import { inferToolCategory, type XRayToolCall } from "../../lib/xray.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

describe("Worktree inspector, standardized permissions, plan tool, compact edit diff, and sticky spoiler", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("classifies plan tools and parses update_steps checklist and compact edit diffs", () => {
    expect(inferToolCategory("update_steps")).toBe("plan");
    expect(inferToolCategory("update_plan")).toBe("plan");

    const planTool: XRayToolCall = {
      kind: "tool_call",
      seq: 1,
      id: "tc-plan-1",
      name: "update_steps",
      category: "plan",
      status: "completed",
      summary: "Run update_steps",
      outputTruncated: false,
      createdAt: "2026-12-11T00:00:00Z",
      rawArguments: JSON.stringify({
        steps: [
          { title: "Add OpenAPI contracts", status: "done" },
          { title: "Implement UI", status: "in_progress" },
          { title: "Run tests", status: "pending" },
        ],
      }),
      canonical: {
        kind: "tool_call",
        toolCallId: "tc-plan-1",
        name: "update_steps",
        category: "plan",
        status: "completed",
      },
    };
    const station = formatToolStation(planTool);
    expect(station.verb).toBe("PLAN");
    expect(station.subjectParts.map((p) => p.text).join("")).toBe("План 1/3 · Implement UI");
    expect(parsePlanToolSteps(planTool.rawArguments)).toHaveLength(3);

    // Suppresses raw ACP diff JSON dump in formatToolOutputText while extracting compact diff from rawArguments
    const legacyAgyOutput = '[{"type":"diff","path":"/repo/src/a.ts","newText":"const x = 2;"}]';
    expect(formatToolOutputText(legacyAgyOutput)).toBeNull();

    const editTool: XRayToolCall = {
      kind: "tool_call",
      seq: 2,
      id: "tc-edit-1",
      name: "edit_file",
      category: "edit",
      status: "completed",
      summary: "File src/a.ts",
      outputTruncated: false,
      createdAt: "2026-12-11T00:00:01Z",
      rawArguments: JSON.stringify({
        Path: "/repo/src/a.ts",
        Edits: [{ Target: "const x = 1;", Replacement: "const x = 2;\nconst y = 3;" }],
      }),
      output: legacyAgyOutput,
      canonical: {
        kind: "tool_call",
        toolCallId: "tc-edit-1",
        name: "edit_file",
        category: "edit",
        status: "completed",
      },
    };
    const diff = extractToolEditDiff(editTool);
    expect(diff).not.toBeNull();
    expect(diff?.additions).toBe(2);
    expect(diff?.deletions).toBe(1);
    expect(diff?.patch).toContain("-const x = 1;");
    expect(diff?.patch).toContain("+const x = 2;");
  });

  it("renders Russian permission actionKind + clean target, plan checklist, edit diff, sticky spoiler, and nested session worktrees", async () => {
    const inspectWorkspace = vi.fn<ZavodApi["inspectWorkspace"]>().mockResolvedValue({
      sessionDir: "/tmp/sessions/sess-1",
      sandboxRestartRequired: false,
      projects: [
        {
          project: {
            bindingId: "bind-1",
            name: "zavod-next",
            canonicalPath: "/repos/zavod-next",
            kind: "repo",
            addedAt: "2026-12-11T00:00:00Z",
          },
          branch: "main",
          headSha: "1111111abcdef",
          dirty: false,
          stagedCount: 0,
          unstagedCount: 0,
          untrackedCount: 0,
          worktrees: [
            {
              name: "zavod-next@feat-WEB-47",
              path: "/tasks/WEB-47/zavod-next",
              branch: "feat/WEB-47",
              baseBranch: "main",
              aheadCount: 2,
              headSha: "8c12de4abcdef",
              dirty: true,
              stagedCount: 1,
              unstagedCount: 2,
              untrackedCount: 0,
              agentKitTaskRef: "WEB-47",
            },
          ],
        },
      ],
    });
    const getLocalDiff = vi.fn<ZavodApi["getLocalDiff"]>().mockResolvedValue({
      files: [
        {
          projectName: "zavod-next@feat-WEB-47",
          path: "web/src/App.svelte",
          status: "modified",
          staged: false,
          binary: false,
          additions: 4,
          deletions: 1,
          patch: "@@ -1,2 +1,5 @@\n-old\n+new",
          truncated: false,
        },
      ],
      truncated: false,
    });

    const stores = createTestStores({ inspectWorkspace, getLocalDiff });
    activateSession(
      stores,
      [
        {
          seq: 1,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-11T00:00:00Z",
          payload: { kind: "turn", status: "started" },
        },
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-11T00:00:01Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-plan",
            name: "update_steps",
            category: "plan",
            status: "completed",
            summary: "Run update_steps",
            rawArguments: JSON.stringify({
              steps: [
                { title: "Add contracts", status: "done" },
                { title: "Wire UI", status: "in_progress" },
              ],
            }),
          },
        },
        {
          seq: 3,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-11T00:00:02Z",
          payload: {
            kind: "tool_call",
            toolCallId: "tc-edit",
            name: "edit_file",
            category: "edit",
            status: "completed",
            summary: "File web/src/App.svelte",
            rawArguments: JSON.stringify({
              Path: "/tasks/WEB-47/zavod-next/web/src/App.svelte",
              Edits: [{ Target: "const a = 1;", Replacement: "const a = 2;" }],
            }),
            output: '[{"type":"diff","path":"/tasks/WEB-47/zavod-next/web/src/App.svelte","newText":"const a = 2;"}]',
          },
        },
      ],
      { status: "waiting_input" },
    );
    stores.session.projects = [
      {
        bindingId: "bind-1",
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];
    stores.session.dialogs = [
      {
        requestId: "dlg-edit-1",
        sessionId: "sess-1",
        streamId: "stream-root",
        kind: "confirm",
        state: "pending",
        createdAt: "2026-12-11T00:00:03Z",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                {
                  const: "approved",
                  "x-zavod-option": { kind: "allow_once", optionId: "allow", name: "Allow once" },
                },
                {
                  const: "denied",
                  "x-zavod-option": { kind: "deny_once", optionId: "deny", name: "Deny once" },
                },
              ],
            },
          },
          "x-zavod-permission": {
            actionKind: "edit",
            target: "/tasks/WEB-47/zavod-next/web/src/lib/firstSendState.ts",
            summary: "File ../../.agent-kit/tasks/WEB-47/zavod-next/web/src/lib/firstSendState.ts",
            turnId: "turn-1",
            toolCallId: "tc-perm",
            answerMode: "written_to_stdin",
          },
        },
        payloadJson: {
          title: "File ../../.agent-kit/tasks/WEB-47/zavod-next/web/src/lib/firstSendState.ts",
          availableDecisions: ["approved", "denied"],
        },
      },
    ];
    stores.session.session = makeSession({ id: "sess-1", status: "waiting_input" });

    const origClientHeight = Object.getOwnPropertyDescriptor(
      HTMLElement.prototype,
      "clientHeight",
    );
    Object.defineProperty(HTMLElement.prototype, "clientHeight", {
      configurable: true,
      get(this: HTMLElement) {
        return this.classList.contains("virtual-scroll-region") ? 700 : 0;
      },
    });
    const origGetRect = HTMLElement.prototype.getBoundingClientRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains("virtual-scroll-region")) {
        return {
          x: 0,
          y: 0,
          top: 0,
          left: 0,
          bottom: 700,
          right: 800,
          width: 800,
          height: 700,
          toJSON: () => ({}),
        } as DOMRect;
      }
      return origGetRect.call(this);
    });

    const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // 1. Standardized Russian permission heading + clean target path (no "File ../../...")
      const kindEl = host.querySelector('[data-testid="permission-action-kind"]');
      expect(kindEl?.textContent?.trim()).toBe("Редактирование файла");
      const targetEl = host.querySelector('[data-testid="permission-target"]');
      expect(targetEl?.textContent).toContain("firstSendState.ts");
      expect(host.querySelector('[data-testid="permission-dock"]')?.textContent).not.toContain("File ../../");

      // 2. Action group spoiler becomes sticky ONLY when expanded
      const groupToggle = host.querySelector<HTMLButtonElement>('[data-action-group-toggle="true"]')!;
      expect(groupToggle.getAttribute("data-sticky-spoiler")).toBeNull();
      groupToggle.click();
      await flushAll();
      expect(groupToggle.getAttribute("data-sticky-spoiler")).toBe("true");
      expect(groupToggle.className).toContain("sticky");

      // 3. Plan tool renders PLAN + step checklist, Edit tool renders compact diff instead of raw JSON
      const planRow = host.querySelector<HTMLElement>('[data-tool-call-id="tc-plan"]')!;
      expect(planRow.textContent).toContain("PLAN");
      expect(planRow.textContent).toContain("План 1/2");
      planRow.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-plan"]')!.click();
      await flushAll();
      expect(planRow.querySelector('[data-testid="tool-plan-steps"]')?.textContent).toContain("Add contracts");

      const editRow = host.querySelector<HTMLElement>('[data-tool-call-id="tc-edit"]')!;
      editRow.querySelector<HTMLButtonElement>('[data-focus-id="tool-more:tc-edit"]')!.click();
      await flushAll();
      const diffEl = editRow.querySelector('[data-testid="tool-edit-diff"]');
      expect(diffEl).not.toBeNull();
      expect(diffEl?.textContent).toContain("const a = 2;");
      expect(editRow.textContent).not.toContain('[{"type":"diff"');

      // 5. Right panel displays nested session worktree with branch, file count, ahead count, SHA, taskRef
      const wtCard = host.querySelector('[data-testid="workspace-linked-worktree"]');
      expect(wtCard).not.toBeNull();
      expect(wtCard?.textContent).toContain("feat/WEB-47");
      expect(wtCard?.textContent).toContain("3 файла");
      expect(wtCard?.textContent).toContain("↑2 над main");
      expect(wtCard?.textContent).toContain("8c12de4");
      expect(wtCard?.textContent).toContain("WEB-47");

      // Task ref from nested worktree propagates to inspector header badge
      expect(host.querySelector('[data-testid="inspector-task-badge"]')?.textContent).toContain("WEB-47");

      // Clicking the nested worktree opens Changes filtered to that worktree
      wtCard!.querySelector<HTMLButtonElement>('[data-testid="workspace-open-changes-btn"]')!.click();
      await flushAll();
      expect(getLocalDiff).toHaveBeenCalledWith(
        "node-local",
        "sess-1",
        expect.objectContaining({ project: "zavod-next@feat-WEB-47" }),
      );
    } finally {
      unmount(component);
      if (origClientHeight) {
        Object.defineProperty(HTMLElement.prototype, "clientHeight", origClientHeight);
      } else {
        delete (HTMLElement.prototype as { clientHeight?: number }).clientHeight;
      }
    }
  });
});
