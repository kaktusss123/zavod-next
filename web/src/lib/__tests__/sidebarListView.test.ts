import { afterEach, beforeEach, describe, expect, it } from "vitest";
import type { NodeInfo, SessionSummary } from "../../gen/client.js";
import type { ScopedArchiveError } from "../../stores/archive.svelte.js";
import { filterArchiveItems, groupArchiveByDay } from "../archiveList.js";
import { isDisabledControl } from "../focus.js";
import {
  buildSidebarSessionLists,
  filterSidebarSessions,
  findDetachedArchiveErrors,
} from "../sidebarListView.js";

function makeSummary(overrides: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "sess-1",
    nodeId: "node-a",
    title: "Task title",
    harness: "codex",
    status: "idle",
    queuePaused: false,
    hasUncertain: false,
    pendingDialogsCount: 0,
    queuedCount: 0,
    createdAt: "2026-12-06T00:00:00Z",
    updatedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

function makeError(nodeId: string, sessionId: string): ScopedArchiveError {
  return {
    nodeId,
    sessionId,
    title: sessionId,
    message: "Conflict",
    kind: "conflict",
    requiresResync: true,
  };
}

describe("sidebarListView and archiveList", () => {
  const nodes: NodeInfo[] = [
    { nodeId: "node-a", name: "work-mac", role: "local", state: "online", capabilities: [] },
    { nodeId: "node-b", name: "home-vm", role: "node", state: "online", capabilities: [] },
  ];
  const nodesById: Record<string, NodeInfo> = {
    "node-a": nodes[0],
    "node-b": nodes[1],
  };

  it("splits sidebar sorting, node scoping, filtering, and detached error detection", () => {
    const activeA = makeSummary({
      id: "a-1",
      nodeId: "node-a",
      title: "Alpha older",
      updatedAt: "2026-12-06T01:00:00Z",
    });
    const activeB = makeSummary({
      id: "b-1",
      nodeId: "node-b",
      title: "Beta newer",
      status: "running",
      updatedAt: "2026-12-06T04:00:00Z",
    });
    const arch1 = makeSummary({
      id: "arch-1",
      nodeId: "node-a",
      title: "Archived newer",
      archivedAt: "2026-12-06T10:00:00Z",
    });
    const arch2 = makeSummary({
      id: "arch-2",
      nodeId: "node-b",
      title: "Archived older",
      archivedAt: "2026-12-05T10:00:00Z",
    });

    const sessionsByNode: Record<string, SessionSummary[]> = {
      "node-a": [activeA, arch1],
      "node-b": [activeB, arch2],
    };

    const lists = buildSidebarSessionLists(nodes, sessionsByNode, "all");
    expect(lists.activeSessions.map((s) => s.id)).toEqual(["b-1", "a-1"]);
    expect(lists.archivedSessions.map((s) => s.id)).toEqual(["arch-1", "arch-2"]);

    const nodeOnly = buildSidebarSessionLists(nodes, sessionsByNode, "node-a");
    expect(nodeOnly.activeSessions.map((s) => s.id)).toEqual(["a-1"]);
    expect(nodeOnly.archivedSessions.map((s) => s.id)).toEqual(["arch-1"]);

    // Blank query and statusFilter="all" returns original sorted arrays unchanged
    const unfiltered = filterSidebarSessions(
      lists.activeSessions,
      lists.archivedSessions,
      nodesById,
      "   ",
      "all",
    );
    expect(unfiltered.filteredActiveSessions).toBe(lists.activeSessions);
    expect(unfiltered.filteredArchivedSessions).toBe(lists.archivedSessions);

    // Empty error list returns empty immediately
    expect(
      findDetachedArchiveErrors({
        archiveErrors: [],
        isGlobalFiltering: false,
        activeSessions: lists.activeSessions,
        archivedSessions: lists.archivedSessions,
        filteredActiveSessions: lists.activeSessions,
        filteredArchivedSessions: lists.archivedSessions,
        nodesById,
        archiveOpen: false,
        archiveExpanded: false,
        archiveQuery: "",
        archiveVisibleLimit: 40,
        archiveFilterVisibleLimit: 40,
      }),
    ).toEqual([]);

    const errors = [
      makeError("node-a", "a-1"),
      makeError("node-b", "b-1"),
      makeError("node-a", "arch-1"),
      makeError("node-b", "arch-2"),
    ];

    // Archive open with visible limit 1 -> a-1, b-1, arch-1 rendered, arch-2 unpaginated -> detached
    const detachedUnpaginated = findDetachedArchiveErrors({
      archiveErrors: errors,
      isGlobalFiltering: false,
      activeSessions: lists.activeSessions,
      archivedSessions: lists.archivedSessions,
      filteredActiveSessions: lists.activeSessions,
      filteredArchivedSessions: lists.archivedSessions,
      nodesById,
      archiveOpen: true,
      archiveExpanded: false,
      archiveQuery: "",
      archiveVisibleLimit: 1,
      archiveFilterVisibleLimit: 40,
    });
    expect(detachedUnpaginated.map((e) => e.sessionId)).toEqual(["arch-2"]);

    // Global filter hides non-matching cards and marks their errors detached
    const filtered = filterSidebarSessions(
      lists.activeSessions,
      lists.archivedSessions,
      nodesById,
      "newer",
      "all",
    );
    expect(filtered.filteredActiveSessions.map((s) => s.id)).toEqual(["b-1"]);
    expect(filtered.filteredArchivedSessions.map((s) => s.id)).toEqual(["arch-1"]);

    const detachedFiltered = findDetachedArchiveErrors({
      archiveErrors: errors,
      isGlobalFiltering: true,
      activeSessions: lists.activeSessions,
      archivedSessions: lists.archivedSessions,
      filteredActiveSessions: filtered.filteredActiveSessions,
      filteredArchivedSessions: filtered.filteredArchivedSessions,
      nodesById,
      archiveOpen: false,
      archiveExpanded: false,
      archiveQuery: "",
      archiveVisibleLimit: 40,
      archiveFilterVisibleLimit: 40,
    });
    expect(detachedFiltered.map((e) => e.sessionId)).toEqual(["a-1", "arch-2"]);

    expect(
      filterArchiveItems([arch1, arch2], nodesById, "home-vm").map((s) => s.id),
    ).toEqual(["arch-2"]);
    expect(
      groupArchiveByDay([arch2, arch1], new Date("2026-12-06T12:00:00")).map(
        (g) => g.label,
      ),
    ).toEqual(["Сегодня", "Вчера"]);
  });

  it("sorts active sessions by status priority (error > attention > result > running > calm) then updatedAt", () => {
    const calmNewest = makeSummary({
      id: "s-calm",
      status: "idle",
      updatedAt: "2026-12-06T10:00:00Z",
    });
    const runningNewer = makeSummary({
      id: "s-running",
      status: "running",
      updatedAt: "2026-12-06T09:00:00Z",
    });
    const resultOlder = makeSummary({
      id: "s-result",
      status: "idle",
      updatedAt: "2026-12-06T08:00:00Z",
      result: {
        turnId: "t-1",
        status: "completed",
        text: "Done",
      },
    });
    const attentionOlder = makeSummary({
      id: "s-attention",
      status: "waiting_input",
      pendingDialogsCount: 1,
      updatedAt: "2026-12-06T07:00:00Z",
    });
    const errorOldest = makeSummary({
      id: "s-error",
      status: "error",
      updatedAt: "2026-12-06T06:00:00Z",
    });
    const resultNewer = makeSummary({
      id: "s-result-newer",
      status: "idle",
      updatedAt: "2026-12-06T08:30:00Z",
      result: {
        turnId: "t-2",
        status: "completed",
        text: "Newer done",
      },
    });

    const lists = buildSidebarSessionLists(
      nodes,
      {
        "node-a": [calmNewest, runningNewer, resultOlder, attentionOlder, errorOldest, resultNewer],
      },
      "all",
    );
    expect(lists.activeSessions.map((s) => s.id)).toEqual([
      "s-error",
      "s-attention",
      "s-result-newer",
      "s-result",
      "s-running",
      "s-calm",
    ]);
  });
});

describe("isDisabledControl", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("detects native disabled, fieldset-disabled, and aria-disabled controls without type assertions", () => {
    const enabledBtn = document.createElement("button");
    const disabledBtn = document.createElement("button");
    disabledBtn.disabled = true;

    const fieldset = document.createElement("fieldset");
    fieldset.disabled = true;
    const nestedBtn = document.createElement("button");
    fieldset.appendChild(nestedBtn);

    const ariaDisabled = document.createElement("div");
    ariaDisabled.setAttribute("aria-disabled", "true");

    host.append(enabledBtn, disabledBtn, fieldset, ariaDisabled);

    expect(isDisabledControl(null)).toBe(false);
    expect(isDisabledControl(enabledBtn)).toBe(false);
    expect(isDisabledControl(disabledBtn)).toBe(true);
    expect(isDisabledControl(nestedBtn)).toBe(true);
    expect(isDisabledControl(ariaDisabled)).toBe(true);
  });
});
