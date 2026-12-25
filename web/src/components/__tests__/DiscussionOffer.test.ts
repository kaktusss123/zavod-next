import { mount, unmount } from "svelte";
import { fromStore, writable } from "svelte/store";
import { expect, it, vi } from "vitest";
import App from "../../App.svelte";
import DiscussionOffer from "../feed/DiscussionOffer.svelte";
import type { NodeInfo, Schemas } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import {
  DEFAULT_DISCUSSION_CONDITION,
  isDefaultDiscussionCondition,
  scheduleCardText,
} from "../../lib/schedulePresentation.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

const LEGACY_DEFAULT_CONDITION =
  "Substantive human review comments, change requests, or technical questions that need a decision or response. Ignore bots, CI status reports, and empty acknowledgments like LGTM or will check later.";

const PRIOR_BOT_DEFAULT_CONDITION =
  "Substantive review comments, change requests, or technical questions (from humans or review bots) that need a decision or response. Ignore CI/build status reports, automated noise without actionable findings, and empty acknowledgments like LGTM or will check later.";

interface RenderOptions {
  gitlab?: boolean;
  viewportWidth?: number;
  permissionMode?: string;
  condition?: string;
  reason?: string;
  triggerModel?: Schemas["TriggerModel"];
  nodeOverrides?: Partial<NodeInfo>;
  remoteNode?: NodeInfo;
  apiOverrides?: Partial<ZavodApi>;
  extraRules?: Schemas["SessionSchedules"]["rules"];
}

async function render(opts: RenderOptions = {}) {
  const {
    gitlab = true,
    viewportWidth,
    permissionMode,
    condition = "Есть вопросы по коду",
    reason = "Разберу новые замечания",
    triggerModel,
    nodeOverrides,
    remoteNode,
    apiOverrides,
    extraRules = [],
  } = opts;
  window.history.replaceState(null, "", "/");
  const targetNodeId = remoteNode ? remoteNode.nodeId : "node-local";
  const targetEpoch = remoteNode?.nodeEpoch ?? "epoch-1";
  const url = gitlab
    ? "https://git.example.test/team/sub/project/-/merge_requests/125"
    : "https://github.com/org/repo/pull/125";
  const view: Schemas["SessionSchedules"] = {
    nodeId: targetNodeId,
    sessionId: "sess-1",
    nodeEpoch: targetEpoch,
    seq: 7,
    enabled: true,
    archived: false,
    discussionTargets: [url],
    reviewTargets: [],
    results: [],
    rules: [{
      id: "offer",
      sessionId: "sess-1",
      revision: 7,
      state: "paused",
      spec: {
        reviewUrl: url,
        discussion: "offer",
        at: "",
        zone: "",
        daily: false,
        condition,
        reason,
      },
    }, ...extraRules],
  };
  const getSessionSchedules = vi.fn(async () => structuredClone(view));
  const changeSchedule = vi.fn(async (_node: string, _session: string, _body: Schemas["ScheduleChange"]) => {
    view.rules = [];
    view.seq++;
  });
  const stores = createTestStores({ getSessionSchedules, changeSchedule, ...apiOverrides });
  if (nodeOverrides) {
    stores.shell.nodes["node-local"] = {
      ...stores.shell.nodes["node-local"],
      ...nodeOverrides,
    };
  }
  if (remoteNode) {
    stores.shell.nodes[remoteNode.nodeId] = remoteNode;
    stores.shell.sessionsByNode[remoteNode.nodeId] = [{
      id: "sess-1",
      nodeId: remoteNode.nodeId,
      title: "Remote PR review",
      harness: "codex",
      status: "idle",
      hasUncertain: false,
      pendingDialogsCount: 0,
      queuedCount: 0,
      queuePaused: false,
      createdAt: "2026-12-06T00:00:00Z",
      updatedAt: "2026-12-06T00:00:00Z",
    }];
    stores.shell.nodeSummarySynced[remoteNode.nodeId] = true;
  }
  if (triggerModel) {
    stores.preferences.triggerModel = triggerModel;
  }
  activateSession(stores);
  if (remoteNode) {
    stores.session.activeNodeId = remoteNode.nodeId;
    stores.session.snapshotAddressKey = `${remoteNode.nodeId}:sess-1`;
  }
  if (permissionMode && stores.session.session) {
    stores.session.session.permissionMode = permissionMode;
  }
  stores.composer.setDraftText(targetNodeId, "sess-1", "А что с миграциями?");
  const summary = stores.shell.getSessionSummary(targetNodeId, "sess-1")!;
  summary.scheduleSeq = 7;
  summary.changeRequests = [{
    provider: gitlab ? "gitlab" : "github",
    host: new URL(url).host,
    repoPath: gitlab ? "team/sub/project" : "org/repo",
    number: 125,
    source: "manual",
    state: "open",
    ciState: "passed",
    url,
    updatedAt: "2026-12-11T10:05:00Z",
  }];
  const layout = new LayoutStore({ viewportWidth: viewportWidth ?? (gitlab ? 320 : 1440), storage: null });
  const host = document.createElement("div");
  document.body.appendChild(host);
  const app = mount(App, { target: host, props: { stores, layout, autoStart: false } });
  const offer = () => host.querySelector<HTMLElement>('[data-testid="discussion-offer"]');
  const details = () => document.querySelector<HTMLElement>('[data-testid="discussion-offer-details"]');
  async function press(label: string) {
    const btn = [...offer()!.querySelectorAll("button")].find(b =>
      b.textContent?.trim() === label || b.getAttribute("aria-label")?.startsWith(label));
    expect(btn, label).toBeDefined();
    btn!.click();
    await flushAll();
  }
  await flushAll();
  return {
    offer,
    details,
    host,
    press,
    url,
    changeSchedule,
    getSessionSchedules,
    summary,
    view,
    stores,
    async destroy() {
      await unmount(app);
      stores.destroy();
      host.remove();
    },
  };
}

it("accepts GitLab watch in one click with upward details popover without touching composer draft", async () => {
  const { offer, details, host, press, url, changeSchedule, getSessionSchedules, destroy } = await render();
  try {
    expect(offer()?.textContent).toContain("MR !125");
    expect(offer()?.querySelector('[title="git.example.test/team/sub/project"]')).not.toBeNull();
    expect(offer()?.textContent).toContain("Разберу новые замечания");
    expect(offer()?.querySelector('[role="radiogroup"]')).toBeNull();
    expect(details()).toBeNull();

    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    const popover = details();
    expect(popover).not.toBeNull();
    // Popover renders in a portal rather than expanding the inline strip height.
    expect(offer()?.contains(popover!)).toBe(false);
    expect(popover?.textContent).toContain("MR !125 · наблюдение");
    expect(popover?.textContent).toContain("Комментарии, ревью и падения CI");
    expect(popover?.textContent).toContain("GPT-5.4");
    expect(popover?.textContent).toContain("(модель чата)");
    expect(popover?.textContent).not.toContain("(или модель чата)");
    expect(popover?.textContent).toContain("без правок кода");
    expect(popover?.querySelector('[data-testid="discussion-offer-condition"]')?.textContent?.trim()).toBe("Есть вопросы по коду");
    expect(getSessionSchedules).toHaveBeenCalledTimes(1);
    expect(changeSchedule).not.toHaveBeenCalled();

    // Closing via close button removes the popover cleanly.
    popover?.querySelector<HTMLButtonElement>('button[aria-label="Закрыть подсказку"]')?.click();
    await flushAll();
    expect(details()).toBeNull();

    await press("Следить");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "accept_discussion",
      ruleId: "offer",
      expectedSeq: 7,
      spec: {
        at: "",
        zone: "",
        daily: false,
        discussion: "work",
        reviewUrl: url,
        condition: "Есть вопросы по коду",
        reason: "Разберу новые замечания",
      },
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it.each([
  ["legacy default", LEGACY_DEFAULT_CONDITION],
  ["prior bot-inclusive default", PRIOR_BOT_DEFAULT_CONDITION],
  ["new approval+bot default", DEFAULT_DISCUSSION_CONDITION],
  ["empty", ""],
] as const)("omits Условие row in popover for %s condition", async (_label, condition) => {
  expect(isDefaultDiscussionCondition(condition)).toBe(true);
  const { offer, details, destroy } = await render({ gitlab: false, condition });
  try {
    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    const popover = details();
    expect(popover).not.toBeNull();
    expect(popover?.querySelector('[data-testid="discussion-offer-condition"]')).toBeNull();
    expect(popover?.textContent).not.toContain("Условие");
  } finally { await destroy(); }
});

it("shows custom trigger model, unavailable warning, and deep-links to agents/nodes.triggerModel", async () => {
  const { offer, details, stores, destroy } = await render({
    gitlab: false,
    condition: DEFAULT_DISCUSSION_CONDITION,
    nodeOverrides: {
      supportsNodeSettings: true,
      capabilities: [
        {
          harness: "codex",
          models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "medium", "high"] }],
          supportsThinking: true,
          supportsSteer: true,
          supportsNativeResume: false,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["workspace-write", "full-access"],
          permissionModeKinds: {
            "workspace-write": "workspace_on_request",
            "full-access": "unrestricted",
          },
        },
        {
          harness: "pi",
          models: [{ id: "example/luna", displayName: "GPT-6-Luna", thinkingLevels: ["low", "medium"] }],
          supportsThinking: true,
          supportsSteer: true,
          supportsNativeResume: true,
          supportsSubagents: false,
          dialogAnswerMode: "protocol_acked",
          permissionModes: [],
        },
      ],
    },
    triggerModel: { harness: "pi", modelId: "example/luna", thinkingLevel: "medium" },
  });
  try {
    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent?.trim()).toBe("GPT-6-Luna medium");
    const settingsLink = details()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-trigger-settings"]');
    expect(settingsLink?.textContent?.trim()).toBe("Изменить →");

    // Deep-link closes popover and opens SettingsModal on nodes.triggerModel.
    settingsLink!.click();
    await flushAll();
    expect(details()).toBeNull();
    expect(document.querySelector('[data-setting-field="nodes.triggerModel"]')).not.toBeNull();

    // Close settings modal and switch trigger model to an unavailable harness.
    document.querySelector<HTMLButtonElement>('[data-testid="settings-close-btn"]')?.click();
    await flushAll();
    stores.preferences.triggerModel = { harness: "missing-cli", modelId: "foo-1" };
    await flushAll();

    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(details()?.textContent).toContain("обычные уведомления без автозапуска");
    expect(details()?.querySelector('[data-testid="discussion-offer-trigger-settings"]')?.textContent?.trim()).toBe("Исправить в настройках →");
  } finally { await destroy(); }
});

it("lazily loads remote node triggerModel only when the popover opens and falls back neutrally without supportsNodeSettings", async () => {
  const getNodeSettings = vi.fn(async (): Promise<Schemas["NodeSettingsResponse"]> => ({
    version: 3,
    settings: {
      triggerModel: { harness: "pi", modelId: "example/luna", thinkingLevel: "low" },
    },
  }));
  const remoteNode: NodeInfo = {
    nodeId: "node-remote",
    name: "gpu-box",
    role: "node",
    state: "online",
    nodeEpoch: "epoch-r1",
    supportsCommandIntake: true,
    supportsNodeSettings: true,
    capabilities: [
      {
        harness: "codex",
        models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["medium"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: false,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["workspace-write"],
      },
      {
        harness: "pi",
        models: [{ id: "example/luna", displayName: "GPT-6-Luna", thinkingLevels: ["low", "medium"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
  };

  const { offer, details, destroy } = await render({
    gitlab: false,
    remoteNode,
    apiOverrides: { getNodeSettings },
  });
  try {
    // 0 remote settings fetches before the user opens the popover.
    expect(getNodeSettings).not.toHaveBeenCalledWith("node-remote");

    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(getNodeSettings).toHaveBeenCalledWith("node-remote");
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent?.trim()).toBe("GPT-6-Luna low");

    // Opening SettingsModal from the remote popover and closing it invalidates the remote cache
    // so reopening the popover picks up updated remote triggerModel settings.
    getNodeSettings.mockResolvedValue({
      version: 4,
      settings: {},
    });
    details()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-trigger-settings"]')?.click();
    await flushAll();
    expect(details()).toBeNull();
    document.querySelector<HTMLButtonElement>('[data-testid="settings-close-btn"]')?.click();
    await flushAll();

    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent).toContain("GPT-5.4");
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent).toContain("(модель чата)");
  } finally { await destroy(); }

  const getLegacySettings = vi.fn(async () => ({ version: 1, settings: {} }));
  const legacyRemote: NodeInfo = { ...remoteNode, nodeId: "node-legacy", supportsNodeSettings: false };
  const legacy = await render({
    gitlab: false,
    remoteNode: legacyRemote,
    apiOverrides: { getNodeSettings: getLegacySettings },
  });
  try {
    legacy.offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(getLegacySettings).not.toHaveBeenCalledWith("node-legacy");
    expect(legacy.details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent?.trim()).toBe("Модель триггеров узла");
    expect(legacy.details()?.textContent).not.toContain("(модель чата)");
  } finally { await legacy.destroy(); }
});

it("opens schedules from a snoozed card bell without unsnoozing the session", async () => {
  window.history.replaceState(null, "", "/");
  const getSessionSchedules = vi.fn(async (): Promise<Schemas["SessionSchedules"]> => ({
    nodeId: "node-local", sessionId: "sess-1", nodeEpoch: "epoch-1", seq: 3, enabled: true,
    archived: false, discussionTargets: [], reviewTargets: [], results: [],
    rules: [{
      id: "r1", sessionId: "sess-1", revision: 3, state: "active",
      spec: { at: "2027-01-01T10:00", zone: "UTC", daily: false, reason: "Напомни" },
      nextAt: "2027-01-01T10:00:00Z",
    }],
  }));
  const stores = createTestStores({ getSessionSchedules });
  activateSession(stores);
  const summary = stores.shell.getSessionSummary("node-local", "sess-1")!;
  summary.scheduleSeq = 3;
  summary.schedule = { ruleId: "r1", count: 1, automatic: 0, waiting: true, kind: "timer", nextAt: "2027-01-01T10:00:00Z" };
  stores.snooze.snoozeTimed("node-local", "sess-1", Date.now() + 86_400_000, { silent: true });
  const layout = new LayoutStore({ viewportWidth: 1440, storage: null });
  const appHost = document.createElement("div");
  document.body.appendChild(appHost);
  const app = mount(App, { target: appHost, props: { stores, layout, autoStart: false } });
  try {
    await flushAll();
    const timedToggle = appHost.querySelector<HTMLButtonElement>('[data-testid="snoozed-timed-section"] button');
    expect(timedToggle).not.toBeNull();
    timedToggle!.click();
    await flushAll();
    const bell = appHost.querySelector<HTMLButtonElement>('[data-testid="session-card-node-local-sess-1"] [data-testid="card-schedule"]');
    expect(bell).not.toBeNull();
    bell!.click();
    await flushAll();
    expect(stores.snooze.get("node-local", "sess-1")).not.toBeNull();
    expect(document.querySelector('[data-testid="schedule-dialog"]')).not.toBeNull();
    // Selecting the card body itself still wakes the snoozed session as before.
    const cardBtn = appHost.querySelector<HTMLButtonElement>('[data-testid="session-card-node-local-sess-1"] [data-session-select-btn]');
    expect(cardBtn).not.toBeNull();
    cardBtn!.click();
    await flushAll();
    expect(stores.snooze.get("node-local", "sess-1")).toBeNull();
  } finally {
    await unmount(app);
    stores.destroy();
    appHost.remove();
  }
});

it("rejects silently without touching draft and never presents the offer as a resumable paused schedule", async () => {
  const { offer, host, press, changeSchedule, destroy } = await render();
  try {
    host.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    expect(document.getElementById("schedule-rule-offer")).toBeNull();
    document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
    await press("Не следить");
    expect(changeSchedule).toHaveBeenCalledWith("node-local", "sess-1", {
      action: "cancel", ruleId: "offer", expectedSeq: 7,
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("keeps offer open on server error, surfaces elevated permission mode, and allows retry", async () => {
  const { offer, host, press, url, changeSchedule, destroy } = await render({
    gitlab: false,
    permissionMode: "full-access",
  });
  try {
    expect(offer()?.textContent).toContain("PR #125");
    expect(offer()?.querySelector('[data-testid="discussion-offer-permission"]')?.textContent).toContain("Полный доступ");
    expect(offer()?.getAttribute("data-elevated")).toBe("true");

    changeSchedule.mockRejectedValueOnce(new ApiError(400, "bad_request", "unavailable"));
    await press("Следить");
    expect(offer()?.textContent).toContain("Не удалось включить отбор");
    expect(offer()).not.toBeNull();

    await press("Следить");
    expect(changeSchedule).toHaveBeenCalledTimes(2);
    expect(changeSchedule.mock.calls[1][2].spec).toEqual({
      reviewUrl: url, at: "", zone: "", daily: false,
      condition: "Есть вопросы по коду", discussion: "work", reason: "Разберу новые замечания",
    });
    expect(offer()).toBeNull();
    expect(host.querySelector<HTMLTextAreaElement>(".composer-textarea")?.value).toBe("А что с миграциями?");
  } finally { await destroy(); }
});

it("can dismiss a pending offer after its project is unlinked without showing watch CTA", async () => {
  const { summary, view, offer, changeSchedule, press, destroy } = await render();
  try {
    view.discussionTargets = [];
    summary.changeRequests = [];
    await flushAll();
    expect(offer()?.textContent).toContain("наблюдение недоступно");
    expect(offer()?.querySelector('[data-testid="discussion-offer-submit"]')).toBeNull();
    await press("Скрыть");
    expect(changeSchedule.mock.calls[0][2].action).toBe("cancel");
  } finally { await destroy(); }
});

it("does not transfer consent to stale or foreign snapshots", async () => {
  const { summary, view, offer, changeSchedule, destroy } = await render();
  try {
    expect(offer()).not.toBeNull();
    view.nodeEpoch = "another";
    view.seq = summary.scheduleSeq = 8;
    await flushAll();
    expect(offer()).toBeNull();
    expect(changeSchedule).not.toHaveBeenCalled();
  } finally { await destroy(); }
});

it("distinguishes discussion watches from existing review-only waits", () => {
  const review = { count: 1, automatic: 0, waiting: true, kind: "review" };
  expect(scheduleCardText({ ...review, target: "!125" })).toBe("Ждёт ответа в MR !125");
  expect(scheduleCardText({ ...review, target: "#125" })).toBe("Ждёт ответа в PR #125");
  expect(scheduleCardText({ ...review, target: "125" })).toBe("Ждёт ревью PR #125");
});

it("does not retry-loop on failed remote getNodeSettings while popover stays open, and retries once on reopen", async () => {
  const getNodeSettings = vi.fn(async (): Promise<Schemas["NodeSettingsResponse"]> => {
    throw new Error("remote unreachable");
  });
  const remoteNode: NodeInfo = {
    nodeId: "node-remote-err",
    name: "gpu-err",
    role: "node",
    state: "online",
    nodeEpoch: "epoch-err-1",
    supportsCommandIntake: true,
    supportsNodeSettings: true,
    capabilities: [
      {
        harness: "codex",
        models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["medium"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: false,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
        permissionModes: ["workspace-write"],
      },
      {
        harness: "pi",
        models: [{ id: "example/luna", displayName: "GPT-6-Luna", thinkingLevels: ["low"] }],
        supportsThinking: true,
        supportsSteer: true,
        supportsNativeResume: true,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
        permissionModes: [],
      },
    ],
  };

  const { offer, details, destroy } = await render({
    gitlab: false,
    remoteNode,
    apiOverrides: { getNodeSettings },
  });
  try {
    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    await flushAll();
    expect(getNodeSettings).toHaveBeenCalledTimes(1);
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent?.trim()).toBe("Модель триггеров узла");

    // Closing and reopening retries once cleanly.
    details()?.querySelector<HTMLButtonElement>('button[aria-label="Закрыть подсказку"]')?.click();
    await flushAll();
    expect(details()).toBeNull();

    getNodeSettings.mockResolvedValueOnce({
      version: 2,
      settings: {
        triggerModel: { harness: "pi", modelId: "example/luna", thinkingLevel: "low" },
      },
    });
    offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')?.click();
    await flushAll();
    expect(getNodeSettings).toHaveBeenCalledTimes(2);
    expect(details()?.querySelector('[data-testid="discussion-offer-filter-model"]')?.textContent?.trim()).toBe("GPT-6-Luna low");
  } finally {
    await destroy();
  }
});

it("closes popover when hidden flips true, layers at --zavod-z-menu, bounds tall content with vertical scroll, and re-runs trigger settings on epoch change", async () => {
  const hiddenStore = writable(false);
  const currentHidden = fromStore(hiddenStore);
  const epochStore = writable("epoch-1");
  const currentEpoch = fromStore(epochStore);
  const onEnsureTriggerSettings = vi.fn();
  const longSummary = "A".repeat(4000);
  const longCondition = "B".repeat(1000);
  const host = document.createElement("div");
  document.body.appendChild(host);
  const component = mount(DiscussionOffer, {
    target: host,
    props: {
      rule: {
        id: "offer-long",
        sessionId: "sess-1",
        revision: 1,
        state: "paused",
        spec: {
          reviewUrl: "https://github.com/org/repo/pull/77",
          discussion: "offer",
          at: "",
          zone: "",
          daily: false,
          reason: longSummary,
          condition: longCondition,
        },
      },
      seq: 1,
      get epoch() { return currentEpoch.current; },
      busy: false,
      send: vi.fn(async () => ""),
      get hidden() { return currentHidden.current; },
      available: true,
      filterModel: { kind: "chat", label: "GPT-5.4", available: true },
      onEnsureTriggerSettings,
    },
  });
  try {
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]')!.click();
    await flushAll();
    const popover = document.querySelector<HTMLElement>('[data-testid="discussion-offer-details"]');
    expect(popover).not.toBeNull();
    expect(popover?.getAttribute("style")).toContain("var(--zavod-z-menu)");
    expect(popover?.getAttribute("style")).not.toContain("--zavod-z-popover-top");
    expect(popover?.parentElement?.getAttribute("style")).toContain("var(--zavod-z-menu)");
    expect(popover?.className).toContain("overflow-y-auto");
    expect(popover?.className).toContain("max-h-[min(24rem,calc(100dvh-6rem))]");
    expect(popover?.textContent).toContain(longSummary);
    expect(popover?.querySelector('[data-testid="discussion-offer-condition"]')?.textContent?.trim()).toBe(longCondition);
    expect(onEnsureTriggerSettings).toHaveBeenCalledTimes(1);

    // Epoch change while popover stays open re-triggers settings load once.
    epochStore.set("epoch-2");
    await flushAll();
    expect(onEnsureTriggerSettings).toHaveBeenCalledTimes(2);

    // Flipping hidden to true closes the portaled popover immediately.
    hiddenStore.set(true);
    await flushAll();
    expect(document.querySelector('[data-testid="discussion-offer-details"]')).toBeNull();
  } finally {
    await unmount(component);
    host.remove();
  }
});

it("restores focus to canvas triggers instead of sidebar toggle after closing SettingsModal on 390px overlay layout", async () => {
  const mrUrl = "https://git.example.test/team/sub/project/-/merge_requests/125";
  const { offer, details, host, destroy } = await render({
    gitlab: true,
    viewportWidth: 390,
    extraRules: [{
      id: "disc-active",
      sessionId: "sess-1",
      revision: 7,
      state: "active",
      continuation: "here",
      watch: { initialHead: "aaaa", head: "aaaa", unavailable: false },
      spec: {
        reviewUrl: mrUrl,
        discussion: "work",
        at: "",
        zone: "",
        daily: false,
        condition: DEFAULT_DISCUSSION_CONDITION,
        reason: "Разберу замечания и CI",
      },
    }],
  });
  try {
    // 1) DiscussionOffer (?) deep-link restores focus to (?) button on close.
    const infoBtn = offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-info"]');
    expect(infoBtn).not.toBeNull();
    infoBtn!.click();
    await flushAll();
    const offerSettingsLink = details()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-trigger-settings"]');
    expect(offerSettingsLink).not.toBeNull();
    offerSettingsLink!.click();
    await flushAll();
    expect(document.querySelector('[data-setting-field="nodes.triggerModel"]')).not.toBeNull();
    document.querySelector<HTMLButtonElement>('[data-testid="settings-close-btn"]')?.click();
    await flushAll();
    expect(document.activeElement).toBe(infoBtn);

    // 2) SessionSchedules deep-link restores focus to "Поручения" header button on close.
    const schedulesBtn = host.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]');
    expect(schedulesBtn).not.toBeNull();
    schedulesBtn!.click();
    await flushAll();
    const scheduleSettingsLink = document.querySelector<HTMLButtonElement>('[data-testid="schedule-trigger-settings-btn"]');
    expect(scheduleSettingsLink).not.toBeNull();
    scheduleSettingsLink!.click();
    await flushAll();
    expect(document.querySelector('[data-setting-field="nodes.triggerModel"]')).not.toBeNull();
    document.querySelector<HTMLButtonElement>('[data-testid="settings-close-btn"]')?.click();
    await flushAll();
    expect(document.activeElement).toBe(schedulesBtn);
  } finally {
    await destroy();
  }
});

it("reloads closed-drawer offer targets when a linked MR transitions to merged", async () => {
  const mrUrl = "https://git.example.test/team/sub/project/-/merge_requests/125";
  const currentTargets = [mrUrl];
  const getSessionSchedules = vi.fn(async () => ({
    nodeId: "node-local",
    sessionId: "sess-1",
    nodeEpoch: "epoch-1",
    seq: 7,
    enabled: true,
    archived: false,
    discussionTargets: [...currentTargets],
    reviewTargets: [],
    results: [],
    rules: [{
      id: "offer",
      sessionId: "sess-1",
      revision: 7,
      state: "paused" as const,
      spec: {
        reviewUrl: mrUrl,
        discussion: "offer" as const,
        at: "",
        zone: "",
        daily: false,
        condition: DEFAULT_DISCUSSION_CONDITION,
        reason: "Разберу замечания и CI",
      },
    }],
  }));
  const { offer, stores, destroy } = await render({
    gitlab: true,
    apiOverrides: { getSessionSchedules },
  });
  try {
    stores.shell.sessionsByNode["node-local"] = [{
      ...stores.shell.sessionsByNode["node-local"]![0]!,
      changeRequests: [{
        provider: "gitlab",
        host: "git.example.test",
        repoPath: "team/sub/project",
        number: 125,
        url: mrUrl,
        state: "open",
        ciState: "passed",
        source: "branch",
        updatedAt: "2026-12-25T10:00:00Z",
      }],
    }];
    await flushAll();
    const callsBeforeMerge = getSessionSchedules.mock.calls.length;
    expect(offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-accept"]')?.disabled).toBe(false);

    currentTargets.length = 0;
    stores.shell.sessionsByNode["node-local"] = [{
      ...stores.shell.sessionsByNode["node-local"]![0]!,
      changeRequests: [{
        provider: "gitlab",
        host: "git.example.test",
        repoPath: "team/sub/project",
        number: 125,
        url: mrUrl,
        state: "merged",
        ciState: "passed",
        source: "branch",
        updatedAt: "2026-12-25T10:05:00Z",
      }],
    }];
    await flushAll();
    expect(getSessionSchedules.mock.calls.length).toBeGreaterThan(callsBeforeMerge);
    expect(offer()?.querySelector<HTMLButtonElement>('[data-testid="discussion-offer-accept"]')?.disabled).toBe(true);
  } finally {
    await destroy();
  }
});
