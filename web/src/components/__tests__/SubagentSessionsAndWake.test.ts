import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Dialog, QueuedMessage, Stream, StreamEvent } from "../../gen/client.js";
import { buildMinimapMarks } from "../../lib/minimap.js";
import { searchSessionTurns } from "../../lib/sessionSearch.js";
import {
  inferToolCategory,
  isSubagentLaunchTool,
  normalizeToolName,
  projectStreamTurns,
} from "../../lib/xray.js";
import FeedQueueRow from "../feed/FeedQueueRow.svelte";
import StatusBanners from "../feed/StatusBanners.svelte";
import ToolCallRow from "../feed/ToolCallRow.svelte";
import TurnCard from "../feed/TurnCard.svelte";
import SubagentTab from "../inspector/SubagentTab.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

describe("Hidden subagent sessions, external inspector dialogs, and subagent_wake UI", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("normalizes MCP tool names and prevents zavod_* tools from misclassifying as read/write/subagent", () => {
    expect(normalizeToolName("mcp__zavod__zavod_create_session")).toBe("zavod_create_session");
    expect(normalizeToolName("zavod:zavod_get_session")).toBe("zavod_get_session");
    expect(normalizeToolName("zavod/zavod_list_nodes")).toBe("zavod_list_nodes");

    for (const name of [
      "zavod_list_nodes",
      "mcp__zavod__zavod_list_sessions",
      "zavod:zavod_get_session",
      "mcp__zavod__zavod_create_session",
      "zavod/zavod_send_message",
      "zavod_control_session",
      "zavod_visualize",
      "mcp__zavod__zavod_visualize_guide",
    ]) {
      expect(inferToolCategory(name)).toBe("other");
      expect(isSubagentLaunchTool({ name, category: "subagent" })).toBe(false);
    }

    // Linked external subagent tool call with childStreamId IS recognized as a launch card.
    expect(
      isSubagentLaunchTool({
        name: "mcp__zavod__zavod_create_session",
        category: "other",
        childStreamId: "ext:child-1",
      }),
    ).toBe(true);

    // Even if driver emits category:"write" for zavod_create_session without childStreamId, projection keeps "other".
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-1",
        createdAt: "2026-12-17T10:00:00Z",
        payload: {
          kind: "tool_call",
          toolCallId: "tc-create-1",
          name: "mcp__zavod__zavod_create_session",
          category: "write",
          status: "completed",
        },
      },
    ];
    const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-1" });
    const action = turns[0]?.actions[0];
    expect(action?.kind).toBe("tool_call");
    if (action?.kind === "tool_call") {
      expect(action.category).toBe("other");
    }
  });

  it("renders subagent_wake divider in TurnCard, hides wake text from search, labels minimap, and badges queued wakes", async () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-wake-1",
        createdAt: "2026-12-17T10:01:00Z",
        payload: {
          kind: "message",
          role: "user",
          origin: "subagent_wake",
          text: "[Subagent completed] \"Audit\"\n\nSecret wake details token-xyz",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-wake-1",
        createdAt: "2026-12-17T10:01:02Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Synthesized parent response after audit.",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-wake-1",
        createdAt: "2026-12-17T10:01:03Z",
        payload: {
          kind: "turn",
          status: "completed",
        },
      },
    ];

    const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-1" });
    expect(turns).toHaveLength(1);
    expect(turns[0]!.userMessages[0]?.origin).toBe("subagent_wake");

    // Local search skips subagent_wake synthetic prompt text, but still finds assistant reply.
    expect(searchSessionTurns(turns, "token-xyz")).toHaveLength(0);
    expect(searchSessionTurns(turns, "Synthesized parent")).toHaveLength(1);

    // Minimap labels subagent_wake turns calmly.
    const marks = buildMinimapMarks(turns);
    expect(marks).toHaveLength(1);
    expect(marks[0]!.question).toBe("Ответ субагента");

    // TurnCard renders calm SubagentWakeDivider with expandable preview.
    const turnComp = mount(TurnCard, {
      target: host,
      props: {
        turn: turns[0]!,
        allEvents: events,
        streams: [makeRootStream()],
        isLastTurn: true,
      },
    });
    try {
      await flushAll();
      const divider = host.querySelector('[data-testid="subagent-wake-divider"]');
      expect(divider).not.toBeNull();
      expect(host.querySelector('[data-message-origin="subagent_wake"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="subagent-wake-body"]')).toBeNull();

      const toggle = host.querySelector<HTMLButtonElement>('[data-testid="subagent-wake-toggle"]');
      expect(toggle).not.toBeNull();
      toggle!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="subagent-wake-body"]')?.textContent).toContain(
        "Secret wake details token-xyz",
      );
    } finally {
      unmount(turnComp);
    }

    // FeedQueueRow displays calm badge for queued subagent_wake messages.
    const queuedWake: QueuedMessage = {
      id: "q-wake-1",
      sessionId: "sess-1",
      position: 1,
      intakeCommandId: "cmd-wake-1",
      version: 1,
      state: "queued",
      origin: "subagent_wake",
      text: "[Subagent completed] \"Worker\"",
      createdAt: "2026-12-17T10:02:00Z",
      updatedAt: "2026-12-17T10:02:00Z",
    };
    const qHost = document.createElement("div");
    host.appendChild(qHost);
    const qComp = mount(FeedQueueRow, {
      target: qHost,
      props: {
        addressKey: "node-local:sess-1",
        activeRootTurnId: "turn-active",
        message: queuedWake,
        canWrite: true,
        writeDisabledReason: null,
        canPromote: false,
        onStartEdit: vi.fn(),
        onChangeEditText: vi.fn(),
        onSaveEdit: vi.fn(),
        onCancelEdit: vi.fn(),
        onRebaseEdit: vi.fn(),
        onDelete: vi.fn(),
        onPromote: vi.fn(),
      },
    });
    try {
      await flushAll();
      expect(qHost.querySelector('[data-testid="queue-subagent-wake-badge"]')?.textContent?.trim()).toBe(
        "Ответ субагента",
      );
      expect(qHost.querySelector('[data-queue-origin="subagent_wake"]')).not.toBeNull();
    } finally {
      unmount(qComp);
    }
  });

  it("subscribes subagentSession in SubagentTab, renders live DialogsPanel + deferred restore, and shows pending-dialog badge", async () => {
    const stores = createTestStores();
    const externalStream: Stream = {
      id: "ext:sub-child-1",
      sessionId: "sess-parent",
      parentStreamId: "sess-parent:root",
      parentToolCallId: "ext:sub-child-1",
      role: "subagent",
      title: "Security Reviewer",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-17T10:00:00Z",
      targetNodeId: "node-local",
      targetSessionId: "sub-child-1",
      hasPendingDialog: true,
    };

    activateSession(stores, [], { id: "sess-parent", title: "Parent Session" });
    stores.session.streams = [
      makeRootStream({ id: "sess-parent:root", sessionId: "sess-parent" }),
      externalStream,
    ];

    expect(stores.session.pendingSubagentDialogStreams).toHaveLength(1);
    expect(stores.session.pendingSubagentDialogStreams[0]!.id).toBe("ext:sub-child-1");

    const openSpy = vi.spyOn(stores.subagentSession, "open");
    const closeSpy = vi.spyOn(stores.subagentSession, "close");

    const comp = mount(SubagentTab, {
      target: host,
      props: {
        session: stores.session,
        subagentSession: stores.subagentSession,
        dialogStore: stores.dialogs,
        composer: stores.composer,
        api: stores.api,
        getNode: (id: string) => stores.shell.getNode(id),
        active: true,
      },
    });

    try {
      await flushAll();

      // List view displays amber pending-dialog badge on active external subagent row.
      const rowBadge = host.querySelector('[data-testid="agent-row-pending-dialog"]');
      expect(rowBadge?.textContent?.trim()).toBe("ждёт подтверждения");

      // Clicking the row selects it and subscribes subagentSession to targetSessionId.
      const rowBtn = host.querySelector<HTMLButtonElement>('[data-testid="agent-row"]');
      expect(rowBtn).not.toBeNull();
      rowBtn!.click();
      await flushAll();

      expect(openSpy).toHaveBeenCalledWith("node-local", "sub-child-1");
      expect(stores.subagentSession.activeSessionId).toBe("sub-child-1");
      const activeSubId = openSpy.mock.results[0]?.value as string;

      // Push live session.snapshot for the external subagent with a pending addressed question dialog.
      const subQuestion: Dialog = {
        requestId: "req-sub-q1",
        sessionId: "sub-child-1",
        streamId: "sub-child-1:root",
        kind: "user_input",
        state: "pending",
        schemaJson: {},
        payloadJson: {
          questions: [
            {
              id: "q1",
              header: "Scope",
              question: "Check integration tests too?",
              options: [
                { label: "Yes", description: "Include integration tests" },
                { label: "No", description: "Unit tests only" },
              ],
            },
          ],
        },
        createdAt: "2026-12-17T10:00:05Z",
      };
      stores.subagentSession.handleFrame({
        type: "session.snapshot",
        subId: activeSubId,
        nodeId: "node-local",
        sessionId: "sub-child-1",
        nodeEpoch: "epoch-local",
        seq: 2,
        state: {
          session: makeSession({
            id: "sub-child-1",
            title: "Security Reviewer",
            kind: "subagent",
            parentNodeId: "node-local",
            parentSessionId: "sess-parent",
            subagentDepth: 1,
            status: "waiting_input",
          }),
          streams: [
            makeRootStream({
              id: "sub-child-1:root",
              sessionId: "sub-child-1",
              status: "running",
            }),
          ],
          events: [
            {
              seq: 1,
              sessionId: "sub-child-1",
              streamId: "sub-child-1:root",
              turnId: "sub-turn-1",
              createdAt: "2026-12-17T10:00:01Z",
              payload: {
                kind: "message",
                role: "user",
                text: "Audit authentication flow",
              },
            },
          ],
          queue: [],
          dialogs: [subQuestion],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      // Live external feed and constrained DialogsPanel are rendered inside SubagentTab.
      const dialogsRegion = host.querySelector('[data-testid="subagent-dialogs-region"]');
      expect(dialogsRegion).not.toBeNull();
      expect(dialogsRegion?.textContent).toContain("Check integration tests too?");

      // Deferring the question reveals the compact restore button; clicking it un-defers.
      stores.dialogs.setDeferred("node-local", "sub-child-1", true);
      await flushAll();
      const restoreBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="subagent-restore-deferred-question"]',
      );
      expect(restoreBtn).not.toBeNull();
      expect(restoreBtn?.textContent?.trim()).toBe("Показать отложенный вопрос");
      restoreBtn!.click();
      await flushAll();
      expect(stores.dialogs.isDeferred("node-local", "sub-child-1")).toBe(false);

      // Navigating back closes the external subagent subscription.
      const backBtn = host.querySelector<HTMLButtonElement>('[data-testid="subagent-back-btn"]');
      expect(backBtn).not.toBeNull();
      backBtn!.click();
      await flushAll();
      expect(closeSpy).toHaveBeenCalled();
      expect(stores.subagentSession.activeSessionId).toBeNull();
    } finally {
      unmount(comp);
    }
  });

  it("reconciles DialogStore immediately on live session.events dialog frames without snapshotRevision change", async () => {
    const stores = createTestStores();
    const externalStream: Stream = {
      id: "ext:sub-live-dlg",
      sessionId: "sess-parent",
      parentStreamId: "sess-parent:root",
      parentToolCallId: "ext:sub-live-dlg",
      role: "subagent",
      title: "Live Dialog Worker",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-17T10:00:00Z",
      targetNodeId: "node-local",
      targetSessionId: "sub-live-dlg",
      hasPendingDialog: true,
    };

    activateSession(stores, [], { id: "sess-parent", title: "Parent Session" });
    stores.session.streams = [
      makeRootStream({ id: "sess-parent:root", sessionId: "sess-parent" }),
      externalStream,
    ];

    const openSpy = vi.spyOn(stores.subagentSession, "open");
    // Hold respondDialog pending so DialogStore stays in "submitting" until live WS event resolves it.
    vi.spyOn(stores.api, "respondDialog").mockImplementation(() => new Promise(() => {}));

    const comp = mount(SubagentTab, {
      target: host,
      props: {
        session: stores.session,
        subagentSession: stores.subagentSession,
        dialogStore: stores.dialogs,
        composer: stores.composer,
        api: stores.api,
        getNode: (id: string) => stores.shell.getNode(id),
        active: true,
      },
    });

    try {
      await flushAll();
      const rowBtn = host.querySelector<HTMLButtonElement>('[data-testid="agent-row"]');
      expect(rowBtn).not.toBeNull();
      rowBtn!.click();
      await flushAll();

      const activeSubId = openSpy.mock.results[0]?.value as string;
      const pendingDialog: Dialog = {
        requestId: "req-live-1",
        sessionId: "sub-live-dlg",
        streamId: "sub-live-dlg:root",
        kind: "approval",
        state: "pending",
        schemaJson: {},
        payloadJson: { title: "Allow command?" },
        createdAt: "2026-12-17T10:00:05Z",
      };

      stores.subagentSession.handleFrame({
        type: "session.snapshot",
        subId: activeSubId,
        nodeId: "node-local",
        sessionId: "sub-live-dlg",
        nodeEpoch: "epoch-local",
        seq: 2,
        state: {
          session: makeSession({
            id: "sub-live-dlg",
            title: "Live Dialog Worker",
            kind: "subagent",
            parentNodeId: "node-local",
            parentSessionId: "sess-parent",
            subagentDepth: 1,
            status: "waiting_input",
          }),
          streams: [
            makeRootStream({
              id: "sub-live-dlg:root",
              sessionId: "sub-live-dlg",
              status: "running",
            }),
          ],
          events: [],
          queue: [],
          dialogs: [pendingDialog],
          projects: [],
          sandboxRestartRequired: false,
        },
      });
      await flushAll();

      // Seed an in-flight dialog operation for the external subagent.
      void stores.dialogs.submitDialogAnswer("node-local", "sub-live-dlg", "req-live-1", {
        decision: "accept",
      });
      await flushAll();

      const inFlight = stores.dialogs.getOperation("node-local", "sub-live-dlg", "req-live-1");
      expect(inFlight?.kind).toBe("submitting");
      const commandId = inFlight && "attempt" in inFlight ? inFlight.attempt.commandId : "";
      expect(commandId).not.toBe("");

      const prevSnapRev = stores.subagentSession.snapshotRevision;

      // Deliver a live session.events frame resolving the dialog without changing snapshotRevision.
      stores.subagentSession.handleFrame({
        type: "session.events",
        subId: activeSubId,
        nodeId: "node-local",
        sessionId: "sub-live-dlg",
        nodeEpoch: "epoch-local",
        events: [
          {
            seq: 3,
            sessionId: "sub-live-dlg",
            streamId: "sub-live-dlg:root",
            turnId: "turn-1",
            createdAt: "2026-12-17T10:00:06Z",
            payload: {
              kind: "dialog",
              commandId,
              dialog: {
                ...pendingDialog,
                state: "answered",
                answerJson: { decision: "accept" },
              },
            },
          },
        ],
      });
      await flushAll();

      expect(stores.subagentSession.snapshotRevision).toBe(prevSnapRev);
      expect(stores.dialogs.getOperation("node-local", "sub-live-dlg", "req-live-1")).toBeNull();
    } finally {
      unmount(comp);
    }
  });

  it("renders parent StatusBanners pending-dialog alert and opens target subagent on click", async () => {
    const onOpen = vi.fn();
    const pendingStream: Stream = {
      id: "ext:sub-2",
      sessionId: "sess-1",
      parentStreamId: "sess-1:root",
      role: "subagent",
      title: "DB Migrator",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-17T10:00:00Z",
      targetNodeId: "node-local",
      targetSessionId: "sub-2",
      hasPendingDialog: true,
    };

    const comp = mount(StatusBanners, {
      target: host,
      props: {
        nodeName: "Local",
        nodeOnline: true,
        hasUncertain: false,
        resyncing: false,
        lastResyncReason: null,
        sandboxRestartRequired: false,
        restarting: false,
        restartError: null,
        pendingSubagentDialogs: [pendingStream],
        onOpenSubagentDialog: onOpen,
      },
    });
    try {
      await flushAll();
      const banner = host.querySelector('[data-testid="subagent-pending-dialog-banner"]');
      expect(banner).not.toBeNull();
      expect(banner?.textContent).toContain("Субагент «DB Migrator» ждёт подтверждения");
      const openBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="subagent-pending-dialog-open-btn"]',
      );
      expect(openBtn).not.toBeNull();
      openBtn!.click();
      expect(onOpen).toHaveBeenCalledWith("ext:sub-2");
    } finally {
      unmount(comp);
    }
  });

  it("routes external subagent ToolCallRow pill click directly to onInspectSubagent", async () => {
    const onInspect = vi.fn();
    const extStream: Stream = {
      id: "ext:sub-3",
      sessionId: "sess-1",
      parentStreamId: "sess-1:root",
      role: "subagent",
      title: "Remote Runner",
      harness: "codex",
      status: "running",
      startedAt: "2026-12-17T10:00:00Z",
      targetNodeId: "remote-1",
      targetSessionId: "sub-3",
      hasPendingDialog: true,
    };

    const comp = mount(ToolCallRow, {
      target: host,
      props: {
        tool: {
          kind: "tool_call",
          id: "tc-ext-3",
          seq: 1,
          name: "zavod_create_session",
          category: "subagent",
          status: "completed",
          outputTruncated: false,
          childStreamId: "ext:sub-3",
          createdAt: "2026-12-17T10:00:00Z",
          canonical: {
            kind: "tool_call",
            toolCallId: "tc-ext-3",
            name: "zavod_create_session",
            category: "subagent",
            status: "completed",
            childStreamId: "ext:sub-3",
          },
        },
        childStream: extStream,
        onInspectSubagent: onInspect,
      },
    });
    try {
      await flushAll();
      const pill = host.querySelector<HTMLButtonElement>('[data-focus-id="tool-subagent:tc-ext-3"]');
      expect(pill).not.toBeNull();
      pill!.click();
      expect(onInspect).toHaveBeenCalledWith("ext:sub-3");
    } finally {
      unmount(comp);
    }
  });
});
