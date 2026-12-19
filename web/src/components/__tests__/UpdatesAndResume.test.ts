import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type {
  NodeInfo,
  NodeUpdateStatus,
  StreamEvent,
} from "../../gen/client.js";
import { buildMinimapMarks } from "../../lib/minimap.js";
import { buildSearchPaletteResults } from "../../lib/searchPalette.js";
import { searchSessionTurns } from "../../lib/sessionSearch.js";
import { projectStreamTurns } from "../../lib/xray.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { UpdatesStore } from "../../stores/updates.svelte.js";
import SessionHeader from "../feed/SessionHeader.svelte";
import TurnCard from "../feed/TurnCard.svelte";
import CommandPalette from "../search/CommandPalette.svelte";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import UpdatesModal from "../sidebar/UpdatesModal.svelte";
import {
  activateSession,
  createMockApi,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function makeUpdateStatus(
  overrides: Partial<NodeUpdateStatus> = {},
): NodeUpdateStatus {
  return {
    channel: "edge",
    state: "idle",
    canSelfUpdate: true,
    current: {
      version: "edge",
      commit: "abc1234000000000000000000000000000000000",
      os: "darwin",
      arch: "arm64",
    },
    activity: {
      runningSessions: 0,
      waitingInputSessions: 0,
      otherBlockingSessions: 0,
    },
    lastCheckedAt: "2026-12-14T14:00:00Z",
    nextCheckAt: "2026-12-14T14:30:00Z",
    ...overrides,
  };
}

describe("In-app updates UI, Settings force-check, Command Palette, and Auto-Resume feed divider", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("always renders the compact icon-only sidebar updates button (gray when idle/downgrade, blue when available or busy) and opens UpdatesModal", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"]!,
      supportsUpdates: true,
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();

      // Always rendered next to Settings as icon-only gray button while idle
      expect(host.querySelector('[data-testid="sidebar-settings-btn"]')).not.toBeNull();
      const btn = host.querySelector<HTMLButtonElement>(
        '[data-testid="sidebar-updates-btn"]',
      )!;
      expect(btn).not.toBeNull();
      expect(btn.textContent?.trim()).toBe("");
      expect(btn.getAttribute("data-has-update")).toBe("false");
      expect(btn.getAttribute("data-busy")).toBe("false");
      expect(btn.getAttribute("aria-label")).toBe("Обновления");
      expect(btn.querySelector("svg")?.getAttribute("class")).toContain("text-text-muted");

      // Idle frame and downgrade-only candidate both keep the icon calm gray
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeUpdateStatus({
          channel: "stable",
          state: "idle",
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "3333333000000000000000000000000000000000",
            isDowngrade: true,
          },
        }),
      });
      await flushAll();
      expect(btn.getAttribute("data-has-update")).toBe("false");
      expect(btn.getAttribute("data-busy")).toBe("false");
      expect(btn.getAttribute("aria-label")).toBe("Обновления");
      expect(btn.querySelector("svg")?.getAttribute("class")).toContain("text-text-muted");

      // Normal available update highlights icon in blue (text-accent)
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeUpdateStatus({
          state: "available",
          available: {
            tag: "edge",
            version: "edge",
            commit: "def5678000000000000000000000000000000000",
            htmlUrl: "https://github.com/example/zavod/releases/tag/edge",
          },
        }),
      });
      await flushAll();
      expect(btn.textContent?.trim()).toBe("");
      expect(btn.getAttribute("data-has-update")).toBe("true");
      expect(btn.getAttribute("aria-label")).toBe("Доступно обновление");
      expect(btn.querySelector("svg")?.getAttribute("class")).toContain("text-accent");

      // Second node with update updates accessible tooltip label to count
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeUpdateStatus({
          state: "available",
          available: {
            tag: "edge",
            version: "edge",
            commit: "def5678000000000000000000000000000000000",
          },
        }),
      });
      await flushAll();
      expect(btn.getAttribute("aria-label")).toBe("Обновления · 2");

      // Busy state shows spinning blue loader icon
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: "node-local",
        status: makeUpdateStatus({ state: "downloading" }),
      });
      await flushAll();
      expect(btn.getAttribute("data-busy")).toBe("true");
      expect(btn.getAttribute("aria-label")).toBe("Обновление…");
      expect(btn.querySelector("svg")?.getAttribute("class")).toContain("animate-spin");
      expect(btn.querySelector("svg")?.getAttribute("class")).toContain("text-accent");

      // Clicking opens UpdatesModal
      btn.click();
      await flushAll();
      const modal = document.body.querySelector('[data-testid="updates-modal"]');
      expect(modal).not.toBeNull();
      expect(modal?.textContent).toContain("Обновления");
      expect(modal?.textContent).toContain("Завод");
    } finally {
      unmount(component);
    }
  });

  it("renders UpdatesModal sections, saved aliases, activity warnings, progress bar, disabled reasons, and Hub-last applyAll", async () => {
    const applyOrder: string[] = [];
    const applyNodeUpdate = vi.fn(async (nodeId: string) => {
      applyOrder.push(nodeId);
      return makeUpdateStatus({
        state: "downloading",
        progress: { phase: "download", bytesDownloaded: 42, bytesTotal: 100 },
      });
    });
    const checkNodeUpdate = vi.fn(async () => makeUpdateStatus({ state: "idle" }));
    const api = createMockApi({ applyNodeUpdate, checkNodeUpdate });
    const updates = new UpdatesStore(api, {
      getLocalNodeId: () => "node-hub",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });
    const stores = createTestStores();
    stores.preferences.setNodeAlias("node-hub", "Мой Mac", "work-mac");

    const nodes: NodeInfo[] = [
      {
        nodeId: "node-peer",
        name: "homelab",
        role: "node",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-hub",
        name: "work-mac",
        role: "local",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-dev",
        name: "dev-box",
        role: "node",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
    ];

    const availableRelease = {
      tag: "edge",
      version: "edge",
      commit: "def5678999999999999999999999999999999999",
      htmlUrl: "https://github.com/example/zavod/releases/tag/edge",
    };

    updates.handleFrame({
      type: "node.update",
      nodeId: "node-hub",
      status: makeUpdateStatus({
        state: "available",
        available: availableRelease,
        activity: {
          runningSessions: 2,
          waitingInputSessions: 1,
          otherBlockingSessions: 0,
          resumableSessions: 2,
        },
      }),
    });
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-peer",
      status: makeUpdateStatus({
        channel: "stable",
        state: "available",
        current: { version: "v1.2.0", commit: "1111111", os: "linux", arch: "amd64" },
        available: {
          tag: "v1.3.0",
          version: "v1.3.0",
          commit: "2222222",
          htmlUrl: "javascript:alert(1)",
        },
      }),
    });
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-dev",
      status: makeUpdateStatus({
        channel: "dev",
        state: "idle",
        canSelfUpdate: false,
        disabledReason: "dev_build",
        current: { version: "dev", commit: "unknown", os: "darwin", arch: "arm64" },
      }),
    });

    const onClose = vi.fn();
    const component = mount(UpdatesModal, {
      target: host,
      props: {
        open: true,
        updates,
        nodes,
        localNodeId: "node-hub",
        preferences: stores.preferences,
        onClose,
      },
    });

    try {
      await flushAll();

      const modal = document.body.querySelector<HTMLElement>(
        '[data-testid="updates-modal"]',
      )!;
      expect(modal).not.toBeNull();

      // Local node is rendered first with its saved alias
      const rows = Array.from(
        modal.querySelectorAll<HTMLElement>('[data-testid^="update-node-row-"]'),
      );
      expect(rows.map((r) => r.dataset.testid)).toEqual([
        "update-node-row-node-hub",
        "update-node-row-node-dev",
        "update-node-row-node-peer",
      ]);
      expect(rows[0]!.textContent).toContain("Мой Mac");
      expect(rows[0]!.textContent).toContain("этот узел");
      expect(rows[0]!.textContent).toContain("edge · abc1234");
      expect(rows[0]!.textContent).toContain("edge · def5678");

      // Safe https link rendered for node-hub; unsafe javascript: link omitted for node-peer
      const safeLink = modal.querySelector<HTMLAnchorElement>(
        '[data-testid="update-release-link-node-hub"]',
      );
      expect(safeLink?.href).toBe("https://github.com/example/zavod/releases/tag/edge");
      expect(
        modal.querySelector('[data-testid="update-release-link-node-peer"]'),
      ).toBeNull();

      // Active sessions notice displayed honestly ("попытаются продолжить работу")
      const activityNotice = modal.querySelector(
        '[data-testid="update-activity-notice-node-hub"]',
      )!;
      expect(activityNotice.textContent).toContain(
        "Активных ходов: 2 — попытаются продолжить работу после перезапуска",
      );
      expect(activityNotice.textContent).toContain(
        "Ждут ответа: 1 — диалоги сбросятся при перезапуске",
      );

      // Dev node displays disabled reason
      expect(
        modal.querySelector('[data-testid="update-disabled-reason-node-dev"]')?.textContent,
      ).toContain("dev-сборка");

      // "Обновить все" shown when >1 node is ready and dispatches remote peer BEFORE local Hub
      const applyAllBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="updates-apply-all-btn"]',
      )!;
      expect(applyAllBtn).not.toBeNull();
      applyAllBtn.click();
      await flushAll();
      expect(applyOrder).toEqual(["node-peer", "node-hub"]);

      // Progress bar renders while downloading
      const progressBar = modal.querySelector<HTMLElement>(
        '[data-testid="update-progress-bar-node-hub"]',
      )!;
      expect(progressBar).not.toBeNull();
      expect(progressBar.getAttribute("aria-valuenow")).toBe("42");
      expect(rows[0]!.textContent).toContain("Скачивание 42%");

      // Verifying, restarting, and inline error with retry render cleanly
      updates.handleFrame({
        type: "node.update",
        nodeId: "node-hub",
        status: makeUpdateStatus({ state: "verifying" }),
      });
      await flushAll();
      expect(rows[0]!.textContent).toContain("Проверка…");

      updates.handleFrame({
        type: "node.update",
        nodeId: "node-hub",
        status: makeUpdateStatus({ state: "restarting" }),
      });
      await flushAll();
      expect(rows[0]!.textContent).toContain("Перезапуск…");
      expect(rows[0]!.textContent).toContain("обновится автоматически");

      updates.handleFrame({
        type: "node.update",
        nodeId: "node-peer",
        status: makeUpdateStatus({
          state: "error",
          lastError: "GitHub API rate limit exceeded",
        }),
      });
      await flushAll();
      const errBox = modal.querySelector<HTMLElement>(
        '[data-testid="update-node-error-node-peer"]',
      )!;
      expect(errBox.textContent).toContain("GitHub API rate limit exceeded");
      // Error state without available release must NOT display green "Актуальная версия"
      expect(rows[2]!.textContent).not.toContain("Актуальная версия");
      expect(
        modal.querySelector('[data-testid="update-error-badge-node-peer"]')?.textContent,
      ).toContain("Ошибка проверки");
      errBox
        .querySelector<HTMLButtonElement>('[data-testid="update-retry-btn-node-peer"]')!
        .click();
      await flushAll();
      expect(checkNodeUpdate).toHaveBeenCalledWith("node-peer");
    } finally {
      updates.destroy();
      unmount(component);
    }
  });

  it("refreshes live activity counts on UpdatesModal open and handles legacy peers with omitted supportsUpdates", async () => {
    const getNodeUpdate = vi.fn(async () =>
      makeUpdateStatus({
        state: "available",
        available: {
          tag: "edge",
          version: "edge",
          commit: "def5678000000000000000000000000000000000",
        },
        activity: {
          runningSessions: 3,
          waitingInputSessions: 2,
          otherBlockingSessions: 0,
        },
      }),
    );

    const updates = new UpdatesStore(createMockApi({ getNodeUpdate }), {
      getLocalNodeId: () => "node-hub",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });
    // Pre-populate stale status (0 active sessions from an earlier :00/:30 push)
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-hub",
      status: makeUpdateStatus({
        state: "available",
        available: {
          tag: "edge",
          version: "edge",
          commit: "def5678000000000000000000000000000000000",
        },
        activity: {
          runningSessions: 0,
          waitingInputSessions: 0,
          otherBlockingSessions: 0,
        },
      }),
    });

    const nodes: NodeInfo[] = [
      {
        nodeId: "node-hub",
        name: "MacBook",
        role: "local",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        // Real wire format for legacy peer: supportsUpdates omitted (undefined)
        nodeId: "node-old",
        name: "OldNode",
        role: "node",
        state: "online",
        capabilities: [],
      },
    ];

    const component = mount(UpdatesModal, {
      target: host,
      props: {
        open: true,
        updates,
        nodes,
        localNodeId: "node-hub",
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();

      // Modal open re-fetches GET /update even when statusByNode was already populated
      expect(getNodeUpdate).toHaveBeenCalledTimes(1);
      expect(getNodeUpdate).toHaveBeenCalledWith("node-hub");

      const notice = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-notice-node-hub"]',
      )!;
      expect(notice).not.toBeNull();
      expect(notice.textContent).toContain("Активных ходов: 3");
      expect(notice.textContent).toContain("Ждут ответа: 2");

      const legacyRow = document.body.querySelector<HTMLElement>(
        '[data-testid="update-node-row-node-old"]',
      )!;
      expect(legacyRow.textContent).toContain("Обновление не поддерживается");
      expect(legacyRow.textContent).not.toContain("Проверить");
    } finally {
      updates.destroy();
      unmount(component);
    }
  });

  it("shows update status in Settings -> Node detail and closes Settings before opening UpdatesModal (no nested modals)", async () => {
    const checkNodeUpdate = vi.fn(async () =>
      makeUpdateStatus({
        state: "idle",
        lastCheckedAt: "2026-12-14T14:20:00Z",
      }),
    );
    const stores = createTestStores({ checkNodeUpdate });
    const node: NodeInfo = {
      ...stores.shell.nodes["node-local"]!,
      supportsUpdates: true,
    };
    stores.updates.handleFrame({
      type: "node.update",
      nodeId: node.nodeId,
      status: makeUpdateStatus({ state: "idle" }),
    });

    const onClose = vi.fn();
    const onOpenUpdates = vi.fn();
    const component = mount(SettingsModal, {
      target: host,
      props: {
        open: true,
        preferences: stores.preferences,
        initialSectionId: "nodes",
        activeNode: node,
        localNodeId: node.nodeId,
        nodes: [node],
        updates: stores.updates,
        onOpenUpdates,
        onClose,
      },
    });

    try {
      await flushAll();

      const card = document.body.querySelector<HTMLElement>(
        '[data-testid="settings-node-state-card"]',
      )!;
      expect(card).not.toBeNull();
      expect(card.textContent).toContain("Актуальная версия");
      expect(card.textContent).toContain("edge · abc1234");

      // Error state in Settings card must NOT claim "Актуальная версия"
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: node.nodeId,
        status: makeUpdateStatus({
          state: "error",
          lastError: "GitHub timeout",
        }),
      });
      await flushAll();
      expect(card.textContent).toContain("Ошибка проверки обновлений");
      expect(card.textContent).not.toContain("Актуальная версия");

      // Re-checking while lastError is still present must show "Проверка обновлений…" instead of stale error
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: node.nodeId,
        status: makeUpdateStatus({
          state: "checking",
          lastError: "GitHub timeout",
        }),
      });
      await flushAll();
      expect(card.textContent).toContain("Проверка обновлений…");
      expect(card.textContent).not.toContain("Ошибка проверки обновлений");

      // Restore idle state and click "Центр обновлений →": closes Settings then opens UpdatesModal cleanly
      stores.updates.handleFrame({
        type: "node.update",
        nodeId: node.nodeId,
        status: makeUpdateStatus({ state: "idle" }),
      });
      await flushAll();

      const openBtn = card.querySelector<HTMLButtonElement>(
        '[data-testid="settings-open-updates-btn"]',
      )!;
      expect(openBtn).not.toBeNull();
      openBtn.click();
      await flushAll();
      expect(onClose).toHaveBeenCalledTimes(1);
      expect(onOpenUpdates).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("matches 'Проверить обновления' in Command Palette across Russian/English queries and opens UpdatesModal while checking online nodes", async () => {
    const nodes: NodeInfo[] = [
      {
        nodeId: "node-local",
        name: "work-mac",
        role: "local",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
    ];
    for (const q of ["обновления", "проверить", "update"]) {
      const res = buildSearchPaletteResults({
        query: q,
        nodeFilter: "all",
        nodes,
        sessionsByNode: {},
        wsConnected: true,
        nodeSummarySynced: { "node-local": true },
        recentSessionKeys: [],
        activeSession: null,
      });
      expect(
        res.items.some(
          (item) =>
            item.kind === "command" &&
            item.commandId === "check_updates" &&
            item.label === "Проверить обновления",
        ),
      ).toBe(true);
    }

    const checkNodeUpdate = vi.fn(async () => makeUpdateStatus({ state: "idle" }));
    const stores = createTestStores({ checkNodeUpdate });
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"]!,
      supportsUpdates: true,
    };
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await flushAll();
      // Open Command Palette via sidebar search trigger
      host
        .querySelector<HTMLButtonElement>('[data-testid="sidebar-search-btn"]')!
        .click();
      await flushAll();

      const input = document.body.querySelector<HTMLInputElement>(
        '[data-testid="command-palette-input"]',
      )!;
      input.value = "update";
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      const cmdOption = document.body.querySelector<HTMLButtonElement>(
        '[data-palette-command="check_updates"] button[role="option"]',
      )!;
      expect(cmdOption).not.toBeNull();
      cmdOption.click();
      await flushAll();

      expect(checkNodeUpdate).toHaveBeenCalledWith("node-local");
      expect(
        document.body.querySelector('[data-testid="updates-modal"]'),
      ).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("renders UpdateResumeDivider instead of UserMessageBubble, surfaces delivery failures only when broken, excludes from search/auto-title, and labels minimap cleanly", async () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-resume-ok",
        createdAt: "2026-12-14T10:00:00Z",
        payload: {
          kind: "message",
          role: "user",
          origin: "update_resume",
          text: "INTERNAL_UPDATE_RESUME_PROMPT_SECRET_MARKER",
          deliveryAttemptId: "att-resume-1",
          deliveryState: "delivered",
          inputMode: "send",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-resume-ok",
        createdAt: "2026-12-14T10:00:02Z",
        payload: {
          kind: "message",
          role: "assistant",
          text: "Продолжил работу после обновления.",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-resume-ok",
        createdAt: "2026-12-14T10:00:03Z",
        payload: { kind: "turn", status: "completed" },
      },
      {
        seq: 4,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-real",
        createdAt: "2026-12-14T10:01:00Z",
        payload: {
          kind: "message",
          role: "user",
          text: "Настоящий запрос пользователя",
        },
      },
      {
        seq: 5,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-resume-uncertain",
        createdAt: "2026-12-14T10:02:00Z",
        payload: {
          kind: "message",
          role: "user",
          origin: "update_resume",
          text: "INTERNAL_UPDATE_RESUME_UNCERTAIN",
          deliveryAttemptId: "att-resume-2",
          deliveryState: "uncertain",
          inputMode: "send",
        },
      },
    ];

    const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-1" });
    expect(turns).toHaveLength(3);
    expect(turns[0]!.userMessages[0]?.origin).toBe("update_resume");
    expect(turns[1]!.userMessages[0]?.origin).toBeUndefined();
    expect(turns[2]!.userMessages[0]?.origin).toBe("update_resume");

    // Inline user messages without deliveryAttemptId also propagate origin="update_resume"
    const inlineTurns = projectStreamTurns(
      [
        {
          seq: 10,
          sessionId: "sess-inline",
          streamId: "stream-root",
          turnId: "turn-inline",
          createdAt: "2026-12-14T10:05:00Z",
          payload: {
            kind: "message",
            role: "user",
            origin: "update_resume",
            text: "Inline resume prompt",
          },
        },
      ],
      "stream-root",
      { sessionId: "sess-inline" },
    );
    expect(inlineTurns[0]?.userMessages[0]?.origin).toBe("update_resume");

    // Local search ignores hidden synthetic update_resume prompt text
    expect(
      searchSessionTurns(turns, "INTERNAL_UPDATE_RESUME_PROMPT_SECRET_MARKER"),
    ).toHaveLength(0);
    expect(searchSessionTurns(turns, "Настоящий запрос")).toHaveLength(1);

    // Minimap labels update_resume turns cleanly without exposing raw prompt
    const marks = buildMinimapMarks(turns);
    expect(marks[0]?.question).toBe("Автопродолжение после обновления");
    expect(marks[1]?.question).toBe("Настоящий запрос пользователя");

    // TurnCard renders UpdateResumeDivider (no user bubble, no delivery error when delivered)
    const okCard = mount(TurnCard, {
      target: host,
      props: { turn: turns[0]!, streams: [], allEvents: events },
    });
    try {
      await flushAll();
      const divider = host.querySelector('[data-testid="update-resume-divider"]');
      expect(divider).not.toBeNull();
      expect(divider?.getAttribute("role")).toBe("separator");
      expect(divider?.textContent).toContain("Автопродолжение после обновления");
      expect(host.querySelector('[data-user-bubble="true"]')).toBeNull();
      expect(host.textContent).not.toContain("INTERNAL_UPDATE_RESUME_PROMPT_SECRET_MARKER");
      expect(host.querySelector('[data-testid="update-resume-delivery-note"]')).toBeNull();
    } finally {
      unmount(okCard);
    }

    // TurnCard shows compact delivery note ONLY when update_resume delivery failed/uncertain
    const uncertainCard = mount(TurnCard, {
      target: host,
      props: { turn: turns[2]!, streams: [], allEvents: events },
    });
    try {
      await flushAll();
      expect(host.querySelector('[data-testid="update-resume-divider"]')).not.toBeNull();
      expect(host.querySelector('[data-user-bubble="true"]')).toBeNull();
      const note = host.querySelector('[data-testid="update-resume-delivery-note"]');
      expect(note).not.toBeNull();
      expect(note?.getAttribute("data-delivery-tone")).toBe("uncertain");
    } finally {
      unmount(uncertainCard);
    }

    // SessionHeader regenerateTitle is hidden unless node.autoRenameEnabled === true,
    // and delegates title regeneration to the owning node's backend endpoint.
    const regenerateSessionTitle = vi
      .fn()
      .mockResolvedValue(makeSession({ title: "Настоящий запрос пользователя" }));
    const stores = createTestStores({ regenerateSessionTitle });
    activateSession(stores, events);
    const localNode = stores.shell.getNode("node-local")!;
    const headerDisabled = mount(SessionHeader, {
      target: host,
      props: {
        session: makeSession({ title: "Old title" }),
        sessionStore: stores.session,
        archive: stores.archive,
        node: { ...localNode, autoRenameEnabled: false },
        wsConnected: true,
        summarySynced: true,
        writeEnabled: true,
      },
    });
    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="session-header-regenerate-title-btn"]'),
      ).toBeNull();
    } finally {
      unmount(headerDisabled);
    }

    const header = mount(SessionHeader, {
      target: host,
      props: {
        session: makeSession({ title: "Old title" }),
        sessionStore: stores.session,
        archive: stores.archive,
        node: { ...localNode, autoRenameEnabled: true },
        wsConnected: true,
        summarySynced: true,
        writeEnabled: true,
      },
    });
    try {
      await flushAll();
      host
        .querySelector<HTMLButtonElement>('[data-testid="session-title-menu-trigger"]')!
        .click();
      await flushAll();
      document.body
        .querySelector<HTMLButtonElement>(
          '[data-testid="session-header-regenerate-title-btn"]',
        )!
        .click();
      await flushAll();
      expect(regenerateSessionTitle).toHaveBeenCalledWith("node-local", "sess-1");
    } finally {
      unmount(header);
    }
  });

  it("supports per-node channel switching, noStableReleases, explicit downgrade rollback, and mixed-channel compatibility warning in UpdatesModal", async () => {
    const setNodeUpdateChannel = vi.fn(async (_nodeId: string, channel: "edge" | "stable") =>
      makeUpdateStatus({
        channel,
        state: "idle",
        noStableReleases: channel === "stable",
      }),
    );
    const applyNodeUpdate = vi.fn(async () =>
      makeUpdateStatus({ channel: "stable", state: "downloading" }),
    );
    const checkNodeUpdate = vi.fn(async () =>
      makeUpdateStatus({ channel: "stable", state: "idle" }),
    );
    const api = createMockApi({
      setNodeUpdateChannel,
      applyNodeUpdate,
      checkNodeUpdate,
    });
    const updates = new UpdatesStore(api, {
      getLocalNodeId: () => "node-hub",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });

    const nodes: NodeInfo[] = [
      {
        nodeId: "node-hub",
        name: "work-mac",
        role: "local",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-peer",
        name: "agent-dev",
        role: "node",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
    ];

    updates.handleFrame({
      type: "node.update",
      nodeId: "node-hub",
      status: makeUpdateStatus({
        channel: "stable",
        state: "idle",
        current: {
          version: "edge",
          commit: "abc1234000000000000000000000000000000000",
          os: "darwin",
          arch: "arm64",
        },
        available: {
          tag: "v1.0.0",
          version: "v1.0.0",
          commit: "9999999000000000000000000000000000000000",
          isDowngrade: true,
        },
      }),
    });
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-peer",
      status: makeUpdateStatus({
        channel: "edge",
        state: "idle",
        current: {
          version: "edge",
          commit: "abc1234000000000000000000000000000000000",
          os: "linux",
          arch: "amd64",
        },
      }),
    });

    const component = mount(UpdatesModal, {
      target: host,
      props: {
        open: true,
        updates,
        nodes,
        localNodeId: "node-hub",
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();

      const modal = document.body.querySelector<HTMLElement>(
        '[data-testid="updates-modal"]',
      )!;
      expect(modal).not.toBeNull();

      // Hub on stable + remote peer on edge surfaces specific Hub-behind warning
      const mixedNotice = modal.querySelector<HTMLElement>(
        '[data-testid="updates-mixed-channels-notice"]',
      )!;
      expect(mixedNotice).not.toBeNull();
      expect(mixedNotice.textContent).toContain("Hub на stable");

      // Downgrade-only candidate does NOT count toward "Доступно" or render "Обновить все"
      expect(modal.textContent).not.toContain("Доступно:");
      expect(modal.querySelector('[data-testid="updates-apply-all-btn"]')).toBeNull();

      // Hub row still shows its real running build label (edge · abc1234) and explicit rollback control + notice
      const hubRow = modal.querySelector<HTMLElement>(
        '[data-testid="update-node-row-node-hub"]',
      )!;
      expect(hubRow.textContent).toContain("edge · abc1234");
      expect(hubRow.textContent).toContain("v1.0.0");
      expect(
        modal.querySelector('[data-testid="update-downgrade-notice-node-hub"]')?.textContent,
      ).toContain("схемы БД");

      // Generic error retry button while downgrade candidate exists must NEVER silently trigger rollback
      updates.handleFrame({
        type: "node.update",
        nodeId: "node-hub",
        status: makeUpdateStatus({
          channel: "stable",
          state: "error",
          lastError: "temporary GitHub error",
          current: {
            version: "edge",
            commit: "abc1234000000000000000000000000000000000",
            os: "darwin",
            arch: "arm64",
          },
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "9999999000000000000000000000000000000000",
            isDowngrade: true,
          },
        }),
      });
      await flushAll();
      modal
        .querySelector<HTMLButtonElement>('[data-testid="update-retry-btn-node-hub"]')!
        .click();
      await flushAll();
      expect(checkNodeUpdate).toHaveBeenCalledWith("node-hub");
      expect(applyNodeUpdate).not.toHaveBeenCalled();

      // Restore idle downgrade status and click explicit rollback control
      updates.handleFrame({
        type: "node.update",
        nodeId: "node-hub",
        status: makeUpdateStatus({
          channel: "stable",
          state: "idle",
          current: {
            version: "edge",
            commit: "abc1234000000000000000000000000000000000",
            os: "darwin",
            arch: "arm64",
          },
          available: {
            tag: "v1.0.0",
            version: "v1.0.0",
            commit: "9999999000000000000000000000000000000000",
            isDowngrade: true,
          },
        }),
      });
      await flushAll();

      const rollbackBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="update-rollback-btn-node-hub"]',
      )!;
      expect(rollbackBtn).not.toBeNull();
      expect(rollbackBtn.textContent).toContain("Откатить на v1.0.0");
      rollbackBtn.click();
      await flushAll();
      expect(applyNodeUpdate).toHaveBeenCalledWith("node-hub", {
        allowDowngrade: true,
      });

      // Switching remote peer from edge -> stable calls API and displays calm noStableReleases message
      const peerStableBtn = modal.querySelector<HTMLButtonElement>(
        '[data-testid="update-channel-btn-node-peer-stable"]',
      )!;
      peerStableBtn.click();
      await flushAll();
      expect(setNodeUpdateChannel).toHaveBeenCalledWith("node-peer", "stable");
      expect(
        modal.querySelector('[data-testid="update-no-stable-node-peer"]')?.textContent,
      ).toContain("Стабильных релизов пока нет");
      // Mixed-channel warning disappears once both nodes are on stable
      expect(modal.querySelector('[data-testid="updates-mixed-channels-notice"]')).toBeNull();
    } finally {
      updates.destroy();
      unmount(component);
    }
  });

  it("explains launch_unavailable delivery failure on UpdateResumeDivider instead of showing a blank reason", async () => {
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "turn-resume-launch-fail",
        createdAt: "2026-12-14T10:00:00Z",
        payload: {
          kind: "message",
          role: "user",
          origin: "update_resume",
          text: "INTERNAL_RESUME",
          deliveryAttemptId: "att-launch-1",
          deliveryState: "dispatching",
          inputMode: "send",
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "",
        turnId: "turn-resume-launch-fail",
        createdAt: "2026-12-14T10:00:01Z",
        payload: {
          kind: "turn",
          status: "failed",
          deliveryAttemptId: "att-launch-1",
          deliveryState: "not_sent",
          errorCode: "launch_unavailable",
        },
      },
    ];
    const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-1" });
    const card = mount(TurnCard, {
      target: host,
      props: { turn: turns[0]!, streams: [], allEvents: events },
    });
    try {
      await flushAll();
      const note = host.querySelector<HTMLElement>(
        '[data-testid="update-resume-delivery-note"]',
      )!;
      expect(note).not.toBeNull();
      expect(note.textContent).toContain("Сообщение не принято");
      expect(note.textContent).toContain("Не удалось запустить исполнителя.");
    } finally {
      unmount(card);
    }
  });

  it("displays honest auto-resume eligibility breakdown with Russian reasons and neutral fallback for legacy nodes", async () => {
    const api = createMockApi();
    const updates = new UpdatesStore(api, {
      getLocalNodeId: () => "node-modern",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });
    const nodes: NodeInfo[] = [
      {
        nodeId: "node-modern",
        name: "modern-node",
        role: "local",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-zero",
        name: "zero-resumable-node",
        role: "node",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-legacy",
        name: "legacy-node",
        role: "node",
        state: "online",
        supportsUpdates: true,
        capabilities: [],
      },
    ];
    const available = {
      tag: "edge",
      version: "edge",
      commit: "def5678999999999999999999999999999999999",
    };

    updates.handleFrame({
      type: "node.update",
      nodeId: "node-modern",
      status: makeUpdateStatus({
        state: "available",
        available,
        activity: {
          runningSessions: 2,
          waitingInputSessions: 0,
          otherBlockingSessions: 0,
          resumableSessions: 1,
          nonResumableReasons: {
            empty_native_session_id: 1,
          },
        },
      }),
    });
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-zero",
      status: makeUpdateStatus({
        state: "available",
        available,
        activity: {
          runningSessions: 2,
          waitingInputSessions: 0,
          otherBlockingSessions: 0,
          resumableSessions: 0,
          nonResumableReasons: {
            pending_or_uncertain_delivery: 1,
            no_active_runtime: 1,
          },
        },
      }),
    });
    updates.handleFrame({
      type: "node.update",
      nodeId: "node-legacy",
      status: makeUpdateStatus({
        state: "available",
        available,
        activity: {
          runningSessions: 2,
          waitingInputSessions: 0,
          otherBlockingSessions: 0,
          // resumableSessions intentionally omitted to simulate legacy node
        },
      }),
    });

    const component = mount(UpdatesModal, {
      target: host,
      props: {
        open: true,
        updates,
        nodes,
        localNodeId: "node-modern",
        onClose: vi.fn(),
      },
    });

    try {
      await flushAll();

      const modernNotice = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-notice-node-modern"]',
      )!;
      expect(modernNotice.textContent).toContain(
        "Активных ходов: 2 — попытаются продолжить работу: 1, без автопродолжения: 1",
      );
      const modernReasons = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-reasons-node-modern"]',
      )!;
      expect(modernReasons.textContent).toContain(
        "нет идентификатора сессии исполнителя: 1",
      );

      const zeroNotice = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-notice-node-zero"]',
      )!;
      expect(zeroNotice.textContent).toContain(
        "Активных ходов: 2 — без автопродолжения: 2",
      );
      expect(zeroNotice.textContent).not.toContain("попытаются продолжить работу");
      const zeroReasons = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-reasons-node-zero"]',
      )!;
      expect(zeroReasons.textContent).toContain(
        "незавершённая или неподтверждённая доставка: 1",
      );
      expect(zeroReasons.textContent).toContain(
        "нет активного процесса исполнителя: 1",
      );

      const legacyNotice = document.body.querySelector<HTMLElement>(
        '[data-testid="update-activity-notice-node-legacy"]',
      )!;
      expect(legacyNotice.textContent).toContain("Активных ходов: 2");
      expect(legacyNotice.textContent).toContain(
        "узел не передаёт состав автопродолжения",
      );
      expect(legacyNotice.textContent).not.toContain(
        "продолжат работу после перезапуска",
      );
    } finally {
      updates.destroy();
      unmount(component);
    }
  });

  it("propagates nodeColor to NodeIcon in UpdatesModal and CommandPalette while dimming offline nodes", async () => {
    const api = createMockApi();
    const updates = new UpdatesStore(api, {
      getLocalNodeId: () => "node-on",
      fetchHealth: vi.fn(),
      reload: vi.fn(),
    });
    const nodes: NodeInfo[] = [
      {
        nodeId: "node-on",
        name: "Online Box",
        role: "local",
        state: "online",
        icon: "rocket",
        color: "cyan",
        supportsUpdates: true,
        capabilities: [],
      },
      {
        nodeId: "node-off",
        name: "Offline Box",
        role: "node",
        state: "offline",
        icon: "cpu",
        color: "violet",
        supportsUpdates: true,
        capabilities: [],
      },
    ];

    const updComp = mount(UpdatesModal, {
      target: host,
      props: {
        open: true,
        updates,
        nodes,
        localNodeId: "node-on",
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();
      const onlineIcon = document.body.querySelector<SVGElement>(
        '[data-testid="update-node-row-node-on"] svg[data-icon="rocket"]',
      )!;
      expect(onlineIcon).not.toBeNull();
      expect(onlineIcon.getAttribute("stroke")).toBe("var(--zavod-node-cyan)");
      expect(onlineIcon.getAttribute("class")).not.toContain("opacity-50");

      const offlineIcon = document.body.querySelector<SVGElement>(
        '[data-testid="update-node-row-node-off"] svg[data-icon="cpu"]',
      )!;
      expect(offlineIcon).not.toBeNull();
      expect(offlineIcon.getAttribute("stroke")).toBe("currentColor");
      expect(offlineIcon.getAttribute("class")).toContain("opacity-50");
    } finally {
      updates.destroy();
      unmount(updComp);
    }

    const paletteResult = buildSearchPaletteResults({
      query: "",
      nodeFilter: "all",
      nodes,
      localNodeId: "node-on",
      sessionsByNode: {
        "node-on": [
          {
            id: "sess-on",
            nodeId: "node-on",
            title: "Online session",
            harness: "codex",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            createdAt: "2026-01-01T00:00:00Z",
            updatedAt: "2026-01-02T00:00:00Z",
          },
        ],
        "node-off": [
          {
            id: "sess-off",
            nodeId: "node-off",
            title: "Offline session",
            harness: "codex",
            status: "idle",
            queuePaused: false,
            hasUncertain: false,
            pendingDialogsCount: 0,
            queuedCount: 0,
            createdAt: "2026-01-01T00:00:00Z",
            updatedAt: "2026-01-01T00:00:00Z",
          },
        ],
      },
      wsConnected: true,
      nodeSummarySynced: { "node-on": true, "node-off": false },
      recentSessionKeys: [],
      activeSession: null,
    });

    const palComp = mount(CommandPalette, {
      target: host,
      props: {
        open: true,
        query: "",
        selectedIndex: 0,
        result: paletteResult,
        onQueryChange: vi.fn(),
        onSelectedIndexChange: vi.fn(),
        onClearNodeFilter: vi.fn(),
        onSelectItem: vi.fn(),
        onJumpToPhrase: vi.fn(),
        onClose: vi.fn(),
      },
    });
    try {
      await flushAll();

      // Session rows: online gets cyan stroke; offline falls back to currentColor + opacity-50.
      const sessOnlineIcon = document.body.querySelector<SVGElement>(
        '[data-palette-kind="session"] svg[data-icon="rocket"]',
      )!;
      expect(sessOnlineIcon).not.toBeNull();
      expect(sessOnlineIcon.getAttribute("stroke")).toBe("var(--zavod-node-cyan)");
      expect(sessOnlineIcon.getAttribute("class")).not.toContain("opacity-50");

      const sessOfflineIcon = document.body.querySelector<SVGElement>(
        '[data-palette-kind="session"] svg[data-icon="cpu"]',
      )!;
      expect(sessOfflineIcon).not.toBeNull();
      expect(sessOfflineIcon.getAttribute("stroke")).toBe("currentColor");
      expect(sessOfflineIcon.getAttribute("class")).toContain("opacity-50");

      // Setting node rows: online gets cyan stroke; offline falls back to currentColor + opacity-50.
      const setOnlineIcon = document.body.querySelector<SVGElement>(
        '[data-palette-kind="setting"] svg[data-icon="rocket"]',
      )!;
      expect(setOnlineIcon).not.toBeNull();
      expect(setOnlineIcon.getAttribute("stroke")).toBe("var(--zavod-node-cyan)");
      expect(setOnlineIcon.getAttribute("class")).not.toContain("opacity-50");

      const setOfflineIcon = document.body.querySelector<SVGElement>(
        '[data-palette-kind="setting"] svg[data-icon="cpu"]',
      )!;
      expect(setOfflineIcon).not.toBeNull();
      expect(setOfflineIcon.getAttribute("stroke")).toBe("currentColor");
      expect(setOfflineIcon.getAttribute("class")).toContain("opacity-50");
    } finally {
      unmount(palComp);
    }
  });

  it("localizes all playbook trigger labels on UpdateResumeDivider including inbox_retry and inbox_update", async () => {
    const cases = [
      { trigger: "inbox", label: "Новые задачи" },
      { trigger: "manual", label: "Вручную" },
      { trigger: "timer", label: "По расписанию" },
      { trigger: "inbox_retry", label: "Повтор разбора" },
      { trigger: "inbox_update", label: "Разбор обновления" },
    ];
    for (const [idx, tc] of cases.entries()) {
      const events: StreamEvent[] = [
        {
          seq: idx * 2 + 1,
          sessionId: "sess-bg",
          streamId: "stream-root",
          turnId: `turn-${tc.trigger}`,
          createdAt: "2026-12-19T10:00:00Z",
          payload: {
            kind: "message",
            role: "user",
            origin: "schedule_analysis",
            text: `Playbook Разбор задач v2 (${tc.trigger})\nПроверить детали\nT-1 · v2 · Заголовок`,
            deliveryAttemptId: `att-${tc.trigger}`,
            deliveryState: "delivered",
            inputMode: "send",
          },
        },
        {
          seq: idx * 2 + 2,
          sessionId: "sess-bg",
          streamId: "",
          turnId: `turn-${tc.trigger}`,
          createdAt: "2026-12-19T10:00:01Z",
          payload: {
            kind: "turn",
            status: "completed",
            deliveryAttemptId: `att-${tc.trigger}`,
            deliveryState: "delivered",
          },
        },
      ];
      const turns = projectStreamTurns(events, "stream-root", { sessionId: "sess-bg" });
      const card = mount(TurnCard, {
        target: host,
        props: { turn: turns[0]!, streams: [], allEvents: events },
      });
      try {
        await flushAll();
        const summaryEl = host.querySelector<HTMLElement>("details summary")!;
        expect(summaryEl.textContent?.trim()).toBe(`Разбор задач v2 · ${tc.label}`);
      } finally {
        unmount(card);
      }
    }
  });
});
