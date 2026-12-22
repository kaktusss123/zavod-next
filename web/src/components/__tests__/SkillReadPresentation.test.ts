// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { Stream, StreamEvent } from "../../gen/client.js";
import { projectStreamTurns } from "../../lib/xray.js";
import TurnCard from "../feed/TurnCard.svelte";

function makeStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "sess-1:root",
    sessionId: "sess-1",
    role: "root",
    title: "root",
    harness: "agy",
    status: "completed",
    startedAt: "2026-12-22T10:00:00.000Z",
    ...overrides,
  };
}

function makeEvent(
  seq: number,
  payload: StreamEvent["payload"],
  overrides: Partial<StreamEvent> = {},
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId: "sess-1:root",
    turnId: "turn-1",
    createdAt: "2026-12-22T10:00:00.000Z",
    payload,
    ...overrides,
  };
}

describe("Skill read presentation in TurnCard", () => {
  let target: HTMLDivElement;

  beforeEach(() => {
    target = document.createElement("div");
    document.body.appendChild(target);
  });

  afterEach(() => {
    target.remove();
  });

  it("renders inline skill names in collapsed strip, dedicated SKILL batch, and SKILL rows while keeping reference files as READ", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Check design" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-s1",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/system-understanding/SKILL.md",
        output: "# System Understanding",
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-s2",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/simple-design/SKILL.md",
        output: "# Simple Design",
      }),
      makeEvent(4, {
        kind: "tool_call",
        toolCallId: "tc-s3",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/interface-design/SKILL.md",
        output: "# Interface Design",
      }),
      makeEvent(5, {
        kind: "tool_call",
        toolCallId: "tc-ref",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/git-task/references/antigravity/workflow.md",
        output: "# Workflow",
      }),
      makeEvent(6, {
        kind: "tool_call",
        toolCallId: "tc-rg",
        name: "run_command",
        category: "bash",
        status: "completed",
        summary: "rg -n foo web/src",
        exitCode: 0,
      }),
    ];

    const [turn] = projectStreamTurns(events, "sess-1:root", {
      sessionId: "sess-1",
    });

    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: false,
      },
    });
    flushSync();

    // Collapsed action group shows loaded skill names inline.
    const stripLabel = target.querySelector<HTMLElement>(".zavod-strip-label");
    expect(stripLabel?.textContent?.trim()).toBe(
      "5 шагов · skill (system-understanding, simple-design, interface-design), read, search",
    );

    // Expand action group -> skills form a dedicated SKILL batch separate from reference READ.
    const groupToggle = target.querySelector<HTMLButtonElement>("[data-action-group-toggle]");
    expect(groupToggle).not.toBeNull();
    groupToggle!.click();
    flushSync();

    const skillBatch = target.querySelector<HTMLElement>('[data-testid="skill-batch-row"]');
    expect(skillBatch).not.toBeNull();
    expect(skillBatch!.textContent).toContain("SKILL");
    expect(skillBatch!.textContent).toContain("3 скилла");
    expect(skillBatch!.textContent).toContain(
      "system-understanding, simple-design, interface-design",
    );
    expect(skillBatch!.textContent).not.toContain("SKILL.md");

    // Reference file stays an ordinary READ row outside the skill batch.
    const refRow = target.querySelector<HTMLElement>('[data-tool-call-id="tc-ref"]');
    expect(refRow).not.toBeNull();
    expect(refRow!.textContent).toContain("READ");
    expect(refRow!.textContent).toContain("workflow.md");

    // Expand skill batch -> individual rows show SKILL + skill name (not SKILL.md).
    const batchMoreBtn = skillBatch!.querySelector<HTMLButtonElement>("button");
    expect(batchMoreBtn?.textContent?.trim()).toBe("more");
    batchMoreBtn!.click();
    flushSync();

    for (const [id, name] of [
      ["tc-s1", "system-understanding"],
      ["tc-s2", "simple-design"],
      ["tc-s3", "interface-design"],
    ] as const) {
      const row = skillBatch!.querySelector<HTMLElement>(`[data-tool-call-id="${id}"]`);
      expect(row).not.toBeNull();
      const head = row!.querySelector<HTMLElement>(".zavod-st-head");
      expect(head).not.toBeNull();
      // Verb is SKILL and visible subject shows only the skill name, while sr-only tooltip carries the full path.
      const visibleSubject = head!.querySelector<HTMLElement>("span.text-\\[\\#e5e4de\\]");
      expect(visibleSubject?.textContent?.trim()).toBe(name);
      expect(head!.textContent).toContain("SKILL");
      const srDesc = head!.querySelector<HTMLElement>(".sr-only");
      expect(srDesc?.textContent?.trim()).toBe(`.agents/skills/${name}/SKILL.md`);
    }

    unmount(comp);
  });

  it("deduplicates repeated reads of the same skill inside a skill batch header while expanding all calls", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Read large skill" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-chunk-1",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/simple-design/SKILL.md",
        rawArguments: JSON.stringify({ Path: "/Users/dev/.agents/skills/simple-design/SKILL.md", StartLine: 1, EndLine: 200 }),
        output: "part 1",
      }),
      makeEvent(3, {
        kind: "tool_call",
        toolCallId: "tc-chunk-2",
        name: "read_file",
        category: "read",
        status: "completed",
        summary: "File ../../../.agents/skills/simple-design/SKILL.md",
        rawArguments: JSON.stringify({ Path: "/Users/dev/.agents/skills/simple-design/SKILL.md", StartLine: 201, EndLine: 400 }),
        output: "part 2",
      }),
    ];

    const [turn] = projectStreamTurns(events, "sess-1:root", {
      sessionId: "sess-1",
    });

    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream()],
        allEvents: events,
        isActiveTurn: false,
      },
    });
    flushSync();

    expect(target.querySelector<HTMLElement>(".zavod-strip-label")?.textContent?.trim()).toBe(
      "2 шага · skill (simple-design)",
    );

    target.querySelector<HTMLButtonElement>("[data-action-group-toggle]")!.click();
    flushSync();

    const skillBatch = target.querySelector<HTMLElement>('[data-testid="skill-batch-row"]');
    expect(skillBatch).not.toBeNull();
    expect(skillBatch!.textContent).toContain("1 скилл");
    expect(skillBatch!.textContent).toContain("· simple-design");

    skillBatch!.querySelector<HTMLButtonElement>("button")!.click();
    flushSync();
    expect(skillBatch!.querySelectorAll("[data-tool-call-id]")).toHaveLength(2);

    unmount(comp);
  });

  it("shows live Russian skill caption while reading a SKILL.md", () => {
    const events: StreamEvent[] = [
      makeEvent(1, { kind: "message", role: "user", text: "Start" }),
      makeEvent(2, {
        kind: "tool_call",
        toolCallId: "tc-live-skill",
        name: "read_file",
        category: "read",
        status: "running",
        summary: "File ../../../.agents/skills/simple-design/SKILL.md",
      }),
    ];

    const [turn] = projectStreamTurns(events, "sess-1:root", {
      sessionId: "sess-1",
    });

    const comp = mount(TurnCard, {
      target,
      props: {
        turn,
        streams: [makeStream({ status: "running" })],
        allEvents: events,
        isActiveTurn: true,
      },
    });
    flushSync();

    const activeLabel = target.querySelector<HTMLElement>('[data-testid="active-series-label"]');
    expect(activeLabel?.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "Читаю скилл simple-design",
    );

    unmount(comp);
  });
});
