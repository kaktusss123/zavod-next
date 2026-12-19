// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Capabilities, NodeInfo, Session, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { resolveComposerActions } from "../../lib/composerActions.js";
import { ComposerStore, defaultSessionDraft } from "../../stores/composer.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { PreferencesStore } from "../../stores/preferences.svelte.js";
import { SessionStore } from "../../stores/session.svelte.js";
import { FirstSendStore } from "../../stores/firstSend.svelte.js";
import Composer from "../feed/Composer.svelte";
import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
import StreamFeed from "../feed/StreamFeed.svelte";
import {
  buildSessionComposerView,
  type ComposerParamsView,
} from "../feed/composerViewModel.js";
import { installReadingGeometryMock } from "./readingFixtures.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
} from "./shellFixtures.js";

const CODEX_CAP: Capabilities = {
  harness: "codex",
  availability: "ready",
  models: [
    { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["medium", "high"] },
  ],
  defaultModelId: "gpt-5.4",
  permissionModes: ["workspace-write", "full-access"],
  permissionModeKinds: {
    "workspace-write": "workspace_on_request",
    "full-access": "unrestricted",
  },
  defaultPermissionMode: "workspace-write",
  supportsSteer: true,
  supportsThinking: true,
  supportsNativeResume: true,
  supportsSubagents: true,
  dialogAnswerMode: "protocol_acked",
};

const AGY_CAP: Capabilities = {
  harness: "agy",
  availability: "ready",
  models: [
    { id: "gemini-3-pro", displayName: "Gemini 3 Pro", thinkingLevels: ["low", "high"] },
  ],
  defaultModelId: "gemini-3-pro",
  permissionModes: ["default", "accept-edits"],
  permissionModeKinds: {
    default: "manual",
    "accept-edits": "accept_edits",
  },
  defaultPermissionMode: "default",
  supportsSteer: true,
  supportsThinking: true,
  supportsNativeResume: true,
  supportsSubagents: true,
  dialogAnswerMode: "protocol_acked",
};

const MISSING_PI_CAP: Capabilities = {
  harness: "pi",
  availability: "missing",
  models: [{ id: "sonnet", displayName: "Claude Sonnet" }],
  permissionModes: ["default"],
  supportsSteer: false,
  supportsThinking: false,
  supportsNativeResume: false,
  supportsSubagents: false,
  dialogAnswerMode: "protocol_acked",
};

function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Handoff session",
    status: "idle",
    harness: "codex",
    workspaceDir: "/tmp/ws",
    modelId: "gpt-5.4",
    thinkingLevel: "high",
    permissionMode: "workspace-write",
    sandboxRestartRequired: false,
    queuePaused: false,
    hasUncertain: false,
    createdAt: "2026-12-17T10:00:00Z",
    updatedAt: "2026-12-17T10:00:00Z",
    ...overrides,
  };
}

function makeNode(overrides: Partial<NodeInfo> = {}): NodeInfo {
  return {
    nodeId: "local",
    name: "Local",
    role: "local",
    state: "online",
    supportsSessionHandoff: true,
    capabilities: [CODEX_CAP, AGY_CAP, MISSING_PI_CAP],
    ...overrides,
  };
}

describe("Session handoff UX components and draft submit flow", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders committed handoff through unified TurnSettingsDivider with model displayName and thinkingLevel, and never shows a premature preview divider", async () => {
    const geometry = installReadingGeometryMock();
    const rootStream = makeRootStream({ id: "root", sessionId: "sess-1", harness: "codex" });
    const events: StreamEvent[] = [
      {
        seq: 1,
        sessionId: "sess-1",
        streamId: "root",
        turnId: "t1",
        createdAt: "2026-12-17T10:01:00Z",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "gemini-3-pro", thinkingLevel: "low" },
            observed: { modelId: "gemini-3-pro", thinkingLevel: "low" },
            scope: "session",
          },
        },
      },
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-12-17T10:02:00Z",
        payload: {
          kind: "handoff",
          fromHarness: "agy",
          toHarness: "codex",
          fromModelId: "gemini-3-pro",
          fromThinkingLevel: "low",
          toModelId: "gpt-5.4",
          toThinkingLevel: "high",
          strategy: "full",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "root",
        turnId: "t2",
        createdAt: "2026-12-17T10:03:00Z",
        payload: {
          kind: "turn",
          status: "started",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
            sent: { modelId: "gpt-5.4", thinkingLevel: "high" },
          },
        },
      },
    ];

    const feedComp = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "root",
        sessionId: "sess-1",
        events,
        streams: [rootStream],
        capabilities: [CODEX_CAP, AGY_CAP],
      },
    });
    try {
      flushSync();

      const dividers = host.querySelectorAll<HTMLElement>('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(1);
      const el = dividers[0];
      expect(el.getAttribute("data-handoff-strategy")).toBe("full");
      const fromLabel = el.querySelector<HTMLElement>('[data-transition-label="from"]');
      const toLabel = el.querySelector<HTMLElement>('[data-transition-label="to"]');
      expect(fromLabel?.textContent?.trim()).toBe("Gemini 3 Pro · low");
      expect(toLabel?.textContent?.trim()).toBe("GPT-5.4 · high");
      // No harness text label next to icons (executor names remain tooltip-only),
      // no context-transfer suffix, no preview/cancel controls.
      expect(fromLabel?.textContent).not.toContain("agy");
      expect(toLabel?.textContent).not.toContain("Codex");
      expect(el.textContent).not.toContain("Передача контекста");
      expect(el.textContent).not.toContain("Переход при отправке");
      expect(el.textContent).not.toContain("Отменить");
      expect(el.querySelectorAll('[role="img"][aria-label="agy"]')).toHaveLength(1);
      expect(el.querySelectorAll('[role="img"][aria-label="codex"]')).toHaveLength(1);
    } finally {
      unmount(feedComp);
    }

    // Handoff omitting toThinkingLevel followed by a target turn running with a runtime default
    // thinkingLevel must still render ONE divider (not a duplicate Model -> Model · high divider).
    const omittedThinkingEvents: StreamEvent[] = [
      events[0],
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-12-17T10:02:00Z",
        payload: {
          kind: "handoff",
          fromHarness: "agy",
          toHarness: "codex",
          fromModelId: "gemini-3-pro",
          fromThinkingLevel: "low",
          toModelId: "gpt-5.4",
          strategy: "full",
        },
      },
      events[2],
    ];
    const omittedComp = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "root",
        sessionId: "sess-1",
        events: omittedThinkingEvents,
        streams: [rootStream],
        capabilities: [CODEX_CAP, AGY_CAP],
      },
    });
    try {
      flushSync();
      const dividers = host.querySelectorAll<HTMLElement>('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(1);
      expect(dividers[0].querySelector('[data-transition-label="from"]')?.textContent?.trim()).toBe(
        "Gemini 3 Pro · low",
      );
      expect(dividers[0].querySelector('[data-transition-label="to"]')?.textContent?.trim()).toBe(
        "GPT-5.4",
      );
    } finally {
      unmount(omittedComp);
    }

    // Handoff with toThinkingLevel followed by a target turn whose observation omits thinkingLevel
    // (e.g. old Pi node or agy without thought_level) must also render ONE divider, and an unexecuted
    // PATCH recorded in payload.from* must not override the previous actually executed turn.
    const targetOmitsThinkingEvents: StreamEvent[] = [
      events[0],
      {
        seq: 2,
        sessionId: "sess-1",
        streamId: "root",
        createdAt: "2026-12-17T10:02:00Z",
        payload: {
          kind: "handoff",
          fromHarness: "agy",
          toHarness: "codex",
          fromModelId: "patched-unexecuted-model",
          fromThinkingLevel: "high",
          toModelId: "gpt-5.4",
          toThinkingLevel: "high",
          strategy: "full",
        },
      },
      {
        seq: 3,
        sessionId: "sess-1",
        streamId: "root",
        turnId: "t2",
        createdAt: "2026-12-17T10:03:00Z",
        payload: {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            launch: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
            observed: { modelId: "gpt-5.4" },
            scope: "thread",
          },
        },
      },
    ];
    const targetOmitsComp = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "root",
        sessionId: "sess-1",
        events: targetOmitsThinkingEvents,
        streams: [rootStream],
        capabilities: [CODEX_CAP, AGY_CAP],
      },
    });
    try {
      flushSync();
      const dividers = host.querySelectorAll<HTMLElement>('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(1);
      expect(dividers[0].querySelector('[data-transition-label="from"]')?.textContent?.trim()).toBe(
        "Gemini 3 Pro · low",
      );
      expect(dividers[0].querySelector('[data-transition-label="to"]')?.textContent?.trim()).toBe(
        "GPT-5.4 · high",
      );
    } finally {
      unmount(targetOmitsComp);
    }

    // Setting draft.pendingHandoff before sending must NOT render any divider in App's feed,
    // even when rootTurns already has a completed turn (the old preview trigger).
    const stores = createTestStores();
    const initialEvents: StreamEvent[] = [
      { ...events[0], streamId: "sess-1:root" },
    ];
    activateSession(stores, initialEvents);
    stores.session.streams = [makeRootStream({ id: "sess-1:root", sessionId: "sess-1", harness: "agy" })];
    stores.session.session = makeSession({ harness: "agy", modelId: "gemini-3-pro", thinkingLevel: "low" });
    stores.shell.nodes = { local: makeNode() };
    stores.composer.setPendingHandoff("local", "sess-1", {
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "high",
      serviceTier: null,
      permissionMode: "workspace-write",
    });

    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    const appComp = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });
    try {
      await flushAll();
      // Positive control: the completed turn actually rendered in the feed.
      expect(host.querySelector('[data-turn-id="t1"]')).not.toBeNull();
      expect(host.querySelectorAll('[data-testid="turn-settings-divider"]')).toHaveLength(0);
      expect(host.querySelector('[data-testid="handoff-preview-divider"]')).toBeNull();
      expect(host.querySelector('[data-testid="handoff-preview-cancel"]')).toBeNull();
      expect(host.textContent).not.toContain("Переход при отправке");
    } finally {
      unmount(appComp);
      geometry.restore();
      window.history.replaceState(null, "", "/");
    }
  });

  it("shows executor rail in ComposerModelMenu session mode when >1 ready harnesses are available", () => {
    const view = buildSessionComposerView(
      makeSession(),
      defaultSessionDraft(),
      CODEX_CAP,
      {
        rawWriteDisabledReason: null,
        isBusySession: false,
        hasInput: true,
        hasWorkspaceHandler: true,
        sessionNode: makeNode(),
      },
    );

    // Only ready harnesses (codex + agy) appear; missing pi is filtered out.
    expect(view.params.capabilitiesList.map((c) => c.harness)).toEqual(["codex", "agy"]);

    const onSelectHarness = vi.fn();
    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: view.params,
        onSelectHarness,
        onChange: vi.fn(),
      },
    });
    flushSync();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    const rail = menu.querySelector('aside[aria-label="Среда"]')!;
    expect(rail).not.toBeNull();
    const agyBtn = rail.querySelector<HTMLButtonElement>('button[aria-label^="agy"]')!;
    expect(agyBtn).not.toBeNull();
    agyBtn.click();
    expect(onSelectHarness).toHaveBeenCalledWith("agy");
    unmount(comp);

    // When node does not support session handoff, only the active harness is listed and rail is hidden.
    const legacyView = buildSessionComposerView(
      makeSession(),
      defaultSessionDraft(),
      CODEX_CAP,
      {
        rawWriteDisabledReason: null,
        isBusySession: false,
        hasInput: true,
        hasWorkspaceHandler: true,
        sessionNode: makeNode({ supportsSessionHandoff: false }),
      },
    );
    expect(legacyView.params.capabilitiesList.map((c) => c.harness)).toEqual(["codex"]);

    const singleParams: ComposerParamsView = legacyView.params;
    const legacyComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: singleParams,
        onSelectHarness,
        onChange: vi.fn(),
      },
    });
    flushSync();
    const legacyMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(legacyMenu.querySelector('aside[aria-label="Среда"]')).toBeNull();
    unmount(legacyComp);
  });

  it("executes handoff before send in ComposerStore and preserves draft on handoff error", async () => {
    const callOrder: string[] = [];
    const handoffSession = vi.fn(async () => {
      callOrder.push("handoff");
      return {
        session: makeSession({ harness: "agy", modelId: "gemini-3-pro" }),
        strategy: "full" as const,
        transcriptPath: "handoffs/h1-transcript.md",
        includedMessages: 2,
        omittedMessages: 0,
      };
    });
    const submitInput = vi.fn(async () => {
      callOrder.push("submit");
      return {
        commandId: "cmd-1",
        mode: "send" as const,
        deliveryState: "delivered" as const,
        deliveryAttemptId: "att-1",
      };
    });

    const api = {
      handoffSession,
      submitInput,
    } as unknown as ZavodApi;

    const store = new ComposerStore(api, () => "cmd-1");
    store.setDraftText("local", "sess-1", "Continue implementation");
    store.setPendingHandoff("local", "sess-1", {
      harness: "agy",
      modelId: "gemini-3-pro",
      thinkingLevel: "high",
      serviceTier: null,
      permissionMode: "accept-edits",
    });

    // First verify failure preserves draft text + pendingHandoff and never calls submitInput.
    handoffSession.mockRejectedValueOnce(new ApiError(409, "conflict", "Previous process still exiting"));
    const failedRes = await store.submitInput("local", "sess-1", "send");
    expect(failedRes).toBeNull();
    expect(submitInput).not.toHaveBeenCalled();

    const afterErr = store.getDraft("local", "sess-1");
    expect(afterErr.text).toBe("Continue implementation");
    expect(afterErr.pendingHandoff?.harness).toBe("agy");
    expect(afterErr.error).toBe("Previous process still exiting");
    expect(afterErr.submitting).toBe(false);

    // Retry succeeds: handoff runs before submit with pauseQueue: true, pendingHandoff clears, and submit delivers.
    callOrder.length = 0;
    const okRes = await store.submitInput("local", "sess-1", "send");
    expect(okRes?.deliveryState).toBe("delivered");
    expect(callOrder).toEqual(["handoff", "submit"]);
    expect(handoffSession).toHaveBeenLastCalledWith("local", "sess-1", {
      harness: "agy",
      modelId: "gemini-3-pro",
      thinkingLevel: "high",
      permissionMode: "accept-edits",
      pauseQueue: true,
    });
    expect(store.getDraft("local", "sess-1").pendingHandoff).toBeNull();
  });

  it.each(["queue", "steer"] as const)(
    "blocks submission with pendingHandoff on a busy session when preferredMode is %s without killing the active turn",
    async (preferredMode) => {
      const handoffSession = vi.fn(async () => ({
        session: makeSession({ harness: "agy", modelId: "gemini-3-pro" }),
        strategy: "full" as const,
        transcriptPath: "handoffs/h1-transcript.md",
        includedMessages: 1,
        omittedMessages: 0,
      }));
      const submitInput = vi.fn(async () => ({
        commandId: "cmd-busy",
        mode: "send" as const,
        deliveryState: "delivered" as const,
        deliveryAttemptId: "att-busy",
      }));
      const api = {
        handoffSession,
        submitInput,
      } as unknown as ZavodApi;

      const composer = new ComposerStore(api, () => "cmd-busy");
      const sessionStore = new SessionStore({ send: () => true }, api);
      const firstSend = new FirstSendStore({ api, getNode: () => makeNode() });
      const preferences = new PreferencesStore();
      preferences.setBusySubmitMode(preferredMode);

      const busySession = makeSession({ status: "running" });
      composer.setDraftText("local", busySession.id, "Follow-up after handoff");
      composer.setPendingHandoff("local", busySession.id, {
        harness: "agy",
        modelId: "gemini-3-pro",
        thinkingLevel: "high",
        serviceTier: null,
        permissionMode: "accept-edits",
      });

      // Store-level guard: neither queue, steer, nor busy send may commit handoff or submit.
      expect(await composer.submitInput("local", busySession.id, "queue", { isBusySession: true })).toBeNull();
      expect(
        await composer.submitInput("local", busySession.id, "steer", {
          expectedTurnId: "turn-1",
          isBusySession: true,
        }),
      ).toBeNull();
      expect(await composer.submitInput("local", busySession.id, "send", { isBusySession: true })).toBeNull();
      expect(handoffSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();
      expect(composer.getDraft("local", busySession.id).pendingHandoff?.harness).toBe("agy");

      // View-model + action resolution: submission disabled with clear wait/Stop notice.
      const view = buildSessionComposerView(
        busySession,
        composer.getDraft("local", busySession.id),
        CODEX_CAP,
        {
          rawWriteDisabledReason: null,
          isBusySession: true,
          hasInput: true,
          hasWorkspaceHandler: true,
          sessionNode: makeNode(),
        },
      );
      expect(view.submitDisabledReason).toContain("Дождитесь завершения хода или нажмите Stop");
      expect(view.submitDisabledReason).toContain("agy");

      const actions = resolveComposerActions({
        mode: "session",
        isBusySession: true,
        hasPendingHandoff: true,
        hasInput: true,
        preferredMode,
        steerAvailability: {
          ok: false,
          reasonCode: "harness_unsupported",
          reason: "Переключение агента выполняется обычной отправкой",
        },
        canSubmitDraft: false,
        draftBusy: false,
        canSubmitSession: false,
        sessionSubmitting: false,
        sessionSubmitDisabledReason: view.submitDisabledReason,
        canStop: true,
        stopping: false,
      });
      expect(actions.primary.disabled).toBe(true);
      expect(actions.primary.disabledReason).toContain("Дождитесь завершения хода или нажмите Stop");
      expect(actions.alternative).toBeNull();
      expect(actions.menuItems.map((item) => item.kind)).toEqual(["stop"]);

      // Rendered Composer: shows explicit busy handoff notice with cancel button,
      // never shows misleading steer-to-queue banner, and keeps primary submit disabled.
      const comp = mount(Composer, {
        target: host,
        props: {
          mode: "session",
          nodeId: "local",
          session: busySession,
          sessionStore,
          composer,
          firstSend,
          preferences,
          nodes: [makeNode()],
          capabilities: CODEX_CAP,
          wsConnected: true,
          onOpenPeers: vi.fn(),
        },
      });
      flushSync();

      const busyBanner = host.querySelector<HTMLElement>('[data-testid="pending-handoff-busy-banner"]');
      expect(busyBanner).not.toBeNull();
      expect(busyBanner?.textContent).toContain("Дождитесь завершения хода или нажмите Stop");
      expect(busyBanner?.textContent).toContain("agy");
      expect(host.querySelector('[data-testid="steer-unavailable-banner"]')).toBeNull();

      const primaryBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
      expect(primaryBtn).not.toBeNull();
      expect(primaryBtn?.getAttribute("aria-disabled")).toBe("true");
      primaryBtn?.click();
      flushSync();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      flushSync();
      expect(handoffSession).not.toHaveBeenCalled();
      expect(submitInput).not.toHaveBeenCalled();

      // One-click cancel clears pendingHandoff and dismisses the notice.
      const cancelBtn = host.querySelector<HTMLButtonElement>('[data-testid="pending-handoff-busy-cancel-btn"]')!;
      expect(cancelBtn).not.toBeNull();
      cancelBtn.click();
      flushSync();

      expect(composer.getDraft("local", busySession.id).pendingHandoff).toBeNull();
      expect(host.querySelector('[data-testid="pending-handoff-busy-banner"]')).toBeNull();
      unmount(comp);
    },
  );
});
