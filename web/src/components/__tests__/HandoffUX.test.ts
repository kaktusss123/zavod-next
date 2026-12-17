// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import { ComposerStore, defaultSessionDraft } from "../../stores/composer.svelte.js";
import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
import HandoffDivider from "../feed/HandoffDivider.svelte";
import {
  buildSessionComposerView,
  type ComposerParamsView,
} from "../feed/composerViewModel.js";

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

  it("renders HandoffDivider for committed (full & delta) and preview with cancel action", () => {
    const fullComp = mount(HandoffDivider, {
      target: host,
      props: {
        handoff: {
          mode: "committed",
          payload: {
            kind: "handoff",
            fromHarness: "codex",
            toHarness: "agy",
            strategy: "full",
          },
        },
      },
    });
    flushSync();

    const fullEl = host.querySelector<HTMLElement>('[data-testid="handoff-divider"]')!;
    expect(fullEl).not.toBeNull();
    expect(fullEl.getAttribute("data-handoff-strategy")).toBe("full");
    expect(fullEl.textContent).toContain("Codex");
    expect(fullEl.textContent).toContain("agy");
    expect(fullEl.textContent).toContain("Передача контекста (полный)");
    unmount(fullComp);

    const deltaComp = mount(HandoffDivider, {
      target: host,
      props: {
        handoff: {
          mode: "committed",
          payload: {
            kind: "handoff",
            fromHarness: "agy",
            toHarness: "codex",
            strategy: "delta",
          },
        },
      },
    });
    flushSync();
    expect(host.textContent).toContain("Передача контекста (дельта)");
    unmount(deltaComp);

    const onCancel = vi.fn();
    const previewComp = mount(HandoffDivider, {
      target: host,
      props: {
        handoff: {
          mode: "preview",
          fromHarness: "codex",
          fromModelLabel: "GPT-5.4",
          toHarness: "agy",
          toModelLabel: "Gemini 3 Pro",
        },
        onCancel,
      },
    });
    flushSync();

    const previewEl = host.querySelector<HTMLElement>('[data-testid="handoff-preview-divider"]')!;
    expect(previewEl).not.toBeNull();
    expect(previewEl.textContent).toContain("Codex · GPT-5.4");
    expect(previewEl.textContent).toContain("agy · Gemini 3 Pro");
    expect(previewEl.textContent).toContain("Переход при отправке");

    const cancelBtn = previewEl.querySelector<HTMLButtonElement>('[data-testid="handoff-preview-cancel"]')!;
    expect(cancelBtn).not.toBeNull();
    cancelBtn.click();
    expect(onCancel).toHaveBeenCalledTimes(1);
    unmount(previewComp);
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

    // Retry succeeds: handoff runs before submit, pendingHandoff clears, and submit delivers.
    callOrder.length = 0;
    const okRes = await store.submitInput("local", "sess-1", "send");
    expect(okRes?.deliveryState).toBe("delivered");
    expect(callOrder).toEqual(["handoff", "submit"]);
    expect(handoffSession).toHaveBeenLastCalledWith("local", "sess-1", {
      harness: "agy",
      modelId: "gemini-3-pro",
      thinkingLevel: "high",
      permissionMode: "accept-edits",
    });
    expect(store.getDraft("local", "sess-1").pendingHandoff).toBeNull();
  });
});
