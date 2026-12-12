// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Capabilities, Dialog } from "../../gen/client.js";
import { inspectPermissionDialog } from "../../lib/permissionDialogs.js";
import ComposerModelMenu from "../feed/ComposerModelMenu.svelte";
import PermissionCard from "../feed/PermissionCard.svelte";
import type { ComposerParamsView } from "../feed/composerViewModel.js";

function setSearchValue(input: HTMLInputElement, value: string): void {
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

describe("ComposerModelMenu 3-column layout and PermissionCard heading deduplication", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders draft 3-column picker with executor rail, live model search, empty state, and depth column", () => {
    const capabilitiesList: Capabilities[] = [
      {
        harness: "codex",
        availability: "unverified",
        models: [
          { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "medium", "high", "xhigh"] },
          { id: "gpt-5-mini", displayName: "GPT-5 mini", thinkingLevels: ["low", "high"] },
        ],
        permissionModes: ["workspace-write", "full-access"],
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
      },
      {
        harness: "pi",
        availability: "auth_required",
        models: [{ id: "sonnet", displayName: "Claude Sonnet" }],
        permissionModes: ["workspace-write"],
        supportsSteer: false,
        supportsThinking: false,
        supportsNativeResume: false,
        supportsSubagents: false,
        dialogAnswerMode: "protocol_acked",
      },
    ];

    const params: ComposerParamsView = {
      capabilitiesList,
      activeCapability: capabilitiesList[0],
      catalogKnown: true,
      harness: "codex",
      modelId: "gpt-5.4",
      thinkingLevel: "xhigh",
      permissionMode: "workspace-write",
      permissionModeMetadataChanged: false,
    };

    const onSelectHarness = vi.fn();
    const onChange = vi.fn();

    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "draft",
        params,
        onSelectHarness,
        onChange,
      },
    });
    flushSync();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(menu).not.toBeNull();

    // Executor rail uses icon-only full-color buttons with accessible harness labels
    const rail = menu.querySelector('aside[aria-label="Среда"]')!;
    expect(rail).not.toBeNull();
    const codexBtn = rail.querySelector<HTMLButtonElement>('button[aria-label^="codex"]')!;
    const piBtn = rail.querySelector<HTMLButtonElement>('button[aria-label^="pi"]')!;
    expect(menu.textContent).toContain("подтвердить вход не удалось");
    expect(piBtn.getAttribute("aria-label")).toContain("Требуется вход");
    expect(codexBtn.getAttribute("aria-pressed")).toBe("true");
    expect(piBtn.getAttribute("aria-pressed")).toBe("false");
    expect(codexBtn.querySelector('[data-executor-variant="color"]')).not.toBeNull();

    // Search filters models and displays Russian empty state when nothing matches
    const search = menu.querySelector<HTMLInputElement>('[data-testid="composer-model-search"]')!;
    expect(search).not.toBeNull();
    expect(menu.textContent).toContain("GPT-5.4");
    expect(menu.textContent).toContain("GPT-5 mini");

    setSearchValue(search, "mini");
    expect(menu.textContent).not.toContain("GPT-5.4");
    expect(menu.textContent).toContain("GPT-5 mini");

    setSearchValue(search, "nonexistent-model");
    expect(menu.querySelector('[data-testid="composer-model-empty"]')?.textContent?.trim()).toBe(
      "Модель не найдена",
    );

    // Depth column renders heading and vertical thinking levels
    const depthCol = menu.querySelector('section[aria-label="Глубина"]')!;
    expect(depthCol).not.toBeNull();
    expect(depthCol.textContent).toContain("Глубина");
    const highBtn = Array.from(depthCol.querySelectorAll<HTMLButtonElement>("button")).find(
      (b) => b.textContent?.trim() === "high",
    )!;
    highBtn.click();
    expect(onChange).toHaveBeenCalledWith("thinkingLevel", "high");

    piBtn.click();
    expect(onSelectHarness).toHaveBeenCalledWith("pi");

    unmount(comp);
  });

  it("omits the executor rail in session mode and renders 2-column model + depth layout", () => {
    const cap: Capabilities = {
      harness: "codex",
      models: [
        { id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["low", "high"] },
      ],
      permissionModes: ["workspace-write"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [cap],
          activeCapability: cap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.4",
          thinkingLevel: "high",
          permissionMode: "workspace-write",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(menu.querySelector('aside[aria-label="Среда"]')).toBeNull();
    expect(menu.querySelector('[data-testid="composer-model-search"]')).not.toBeNull();
    expect(menu.querySelector('section[aria-label="Глубина"]')).not.toBeNull();

    unmount(comp);
  });

  it("shows summary as PermissionCard heading without duplicating the one-time scope note", () => {
    const dialog: Dialog = {
      requestId: "perm-dedup-1",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "confirm",
      state: "pending",
      createdAt: "2026-12-08T10:00:00Z",
      payloadJson: {
        command: "git status --short",
        cwd: "Без проекта",
        reason: "Решение действует только для этой команды.",
        availableDecisions: ["accept", "decline"],
      },
      schemaJson: {
        type: "object",
        required: ["decision"],
        properties: {
          decision: {
            anyOf: [
              { const: "accept", "x-zavod-option": { kind: "allow_once" } },
              { const: "decline", "x-zavod-option": { kind: "deny_once" } },
            ],
          },
        },
        "x-zavod-permission": {
          summary: "Разрешить чтение состояния проекта?",
          command: "git status --short",
          cwd: "Без проекта",
          reason: "Решение действует только для этой команды.",
        },
      },
    };

    const spec = inspectPermissionDialog(dialog);
    const comp = mount(PermissionCard, {
      target: host,
      props: {
        active: {
          dialog,
          spec,
          dialogKey: "node-local:sess-1:perm-dedup-1",
          remainingCount: 0,
          pendingConfirmation: null,
          isJsonMode: false,
          rawText: "",
          inlineError: null,
        },
        actions: {
          onCollapseToGate: vi.fn(),
          onToggleJsonMode: vi.fn(),
          onRawInput: vi.fn(),
          onReviewRawJson: vi.fn(),
          onOptionClick: vi.fn(),
          onConfirmSubmit: vi.fn(),
          onConfirmCancel: vi.fn(),
        },
        canWrite: true,
        writeDisabledReason: null,
        touchBtnClass: "",
        onCloseFocus: vi.fn(),
      },
    });
    flushSync();

    const heading = host.querySelector("h2")!.textContent?.trim();
    expect(heading).toBe("Разрешить чтение состояния проекта?");
    expect(host.querySelector('[data-testid="permission-description"]')).toBeNull();
    expect(host.querySelector('[data-testid="permission-scope-note"]')).toBeNull();
    const fullText = host.textContent ?? "";
    expect(fullText).not.toContain("Решение действует только для этой команды.");

    unmount(comp);
  });

  it("keeps model trigger calm and shows quiet empty-catalog note when capability has zero models", () => {
    const emptyModelsCap: Capabilities = {
      harness: "codex",
      models: [],
      permissionModes: ["workspace-write"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [emptyModelsCap],
          activeCapability: emptyModelsCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.4",
          thinkingLevel: "high",
          permissionMode: "workspace-write",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
    expect(trigger.className).not.toContain("ring-[#efb17e]");
    expect(trigger.getAttribute("aria-label")).not.toContain("требуется выбор");

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(menu.querySelector('[role="alert"]')).toBeNull();
    expect(menu.textContent).toContain("Список моделей временно не загружен");
    expect(menu.textContent).not.toContain("больше не предлагается узлом");

    unmount(comp);
  });

  it("uses activeCapability.defaultModelId as fallback label when modelId is null", () => {
    const cap: Capabilities = {
      harness: "codex",
      models: [
        { id: "gpt-5.3", displayName: "GPT 5.3", thinkingLevels: ["low", "high"] },
        { id: "gpt-6.2-sol", displayName: "GPT 6.2 Sol", thinkingLevels: ["medium", "high"] },
      ],
      defaultModelId: "gpt-6.2-sol",
      permissionModes: ["on-request"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: false,
        mode: "session",
        params: {
          capabilitiesList: [cap],
          activeCapability: cap,
          catalogKnown: true,
          harness: "codex",
          modelId: null,
          thinkingLevel: "medium",
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();

    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
    expect(trigger.textContent).toContain("GPT 6.2 Sol");
    expect(trigger.textContent).not.toContain("GPT 5.3");

    unmount(comp);
  });
});
