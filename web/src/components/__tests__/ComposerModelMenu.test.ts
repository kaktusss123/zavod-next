// @vitest-environment jsdom
import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Capabilities, Dialog } from "../../gen/client.js";
import { inspectPermissionDialog } from "../../lib/permissionDialogs.js";
import ComposerAccessMenu from "../feed/ComposerAccessMenu.svelte";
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
      serviceTier: null,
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
          serviceTier: null,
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

  it("keeps the phone picker inside the visual viewport as the keyboard opens and pans", async () => {
    const viewport = Object.assign(new EventTarget(), { height: window.innerHeight, offsetTop: 0 });
    vi.stubGlobal("visualViewport", viewport);
    const cap: Capabilities = {
      harness: "pi",
      models: [{ id: "zai/glm", displayName: "GLM", thinkingLevels: ["high"] }],
      permissionModes: [],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: false,
      dialogAnswerMode: "written_to_stdin",
    };
    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        isPhone: true,
        mode: "draft",
        params: {
          capabilitiesList: [cap],
          activeCapability: cap,
          catalogKnown: true,
          harness: "pi",
          modelId: "zai/glm",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: null,
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    try {
      flushSync();
      const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
      trigger.click();
      flushSync();
      const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
      await vi.waitFor(() => expect(document.activeElement).toBe(menu));
      expect(menu.style.bottom).toBe("8px");

      menu.querySelector<HTMLInputElement>('input[type="search"]')!.focus();
      viewport.height = 320;
      viewport.dispatchEvent(new Event("resize"));
      flushSync();
      expect(menu.style.maxHeight).toBe("304px");
      viewport.offsetTop = 42;
      viewport.dispatchEvent(new Event("scroll"));
      flushSync();
      expect(menu.style.bottom).toBe(`${window.innerHeight - 320 - 42 + 8}px`);

      menu.querySelector<HTMLButtonElement>('[aria-label="Закрыть выбор модели"]')!.click();
      await vi.waitFor(() => expect(document.activeElement).toBe(trigger));
      expect(menu.isConnected).toBe(false);
    } finally {
      await unmount(comp);
      vi.unstubAllGlobals();
    }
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
          serviceTier: null,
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
          serviceTier: null,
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

  it("runs throttled 20s SWR on open regardless of availability and always exposes manual refresh", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-15T10:00:00Z"));
    try {
      const degradedCap: Capabilities = {
        harness: "agy",
        availability: "auth_required",
        models: [],
        permissionModes: [],
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
      };
      const healthyCap: Capabilities = {
        harness: "codex",
        availability: "ready",
        models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["high"] }],
        permissionModes: ["read-only", "on-request", "auto", "never"],
        supportsSteer: true,
        supportsThinking: true,
        supportsNativeResume: true,
        supportsSubagents: true,
        dialogAnswerMode: "protocol_acked",
      };

      // Healthy ready catalog still performs non-blocking SWR on open and exposes compact manual refresh button
      const onRefreshHealthy = vi.fn();
      const healthyComp = mount(ComposerModelMenu, {
        target: host,
        props: {
          open: true,
          mode: "session",
          params: {
            capabilitiesList: [healthyCap],
            activeCapability: healthyCap,
            catalogKnown: true,
            harness: "codex",
            modelId: "gpt-5.4",
            thinkingLevel: "high",
            serviceTier: null,
            permissionMode: "on-request",
            permissionModeMetadataChanged: false,
          },
          onRefreshCapabilities: onRefreshHealthy,
          onChange: vi.fn(),
        },
      });
      flushSync();
      expect(onRefreshHealthy).toHaveBeenCalledTimes(1);
      expect(onRefreshHealthy).toHaveBeenNthCalledWith(1);
      const healthyRefreshBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-model-refresh"]',
      )!;
      expect(healthyRefreshBtn).not.toBeNull();
      healthyRefreshBtn.click();
      flushSync();
      expect(onRefreshHealthy).toHaveBeenCalledTimes(2);
      expect(onRefreshHealthy).toHaveBeenNthCalledWith(2, { refresh: true });
      unmount(healthyComp);

      // Empty/degraded catalog auto-refreshes on open with 20s throttle and manual retry bypasses cooldown
      const onRefreshDegraded = vi.fn();
      const degradedParams: ComposerParamsView = {
        capabilitiesList: [degradedCap],
        activeCapability: degradedCap,
        catalogKnown: true,
        harness: "agy",
        modelId: "gemini-4-neon",
        thinkingLevel: "xhigh",
        serviceTier: null,
        permissionMode: "default",
        permissionModeMetadataChanged: false,
      };
      const degradedComp = mount(ComposerModelMenu, {
        target: host,
        props: {
          open: false,
          mode: "session",
          params: degradedParams,
          refreshingCapabilities: false,
          onRefreshCapabilities: onRefreshDegraded,
          onChange: vi.fn(),
        },
      });
      flushSync();
      expect(onRefreshDegraded).not.toHaveBeenCalled();

      const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
      trigger.click();
      flushSync();
      expect(onRefreshDegraded).toHaveBeenCalledTimes(1);
      expect(onRefreshDegraded).toHaveBeenNthCalledWith(1);

      // Reopening within 20s cooldown does NOT spam refresh
      trigger.click();
      flushSync();
      vi.advanceTimersByTime(15_000);
      trigger.click();
      flushSync();
      expect(onRefreshDegraded).toHaveBeenCalledTimes(1);

      // Manual retry button triggers explicit refresh immediately even inside cooldown
      const retryBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-model-refresh"]',
      )!;
      expect(retryBtn).not.toBeNull();
      expect(retryBtn.textContent).toContain("Обновить список");
      retryBtn.click();
      flushSync();
      expect(onRefreshDegraded).toHaveBeenCalledTimes(2);
      expect(onRefreshDegraded).toHaveBeenNthCalledWith(2, { refresh: true });

      // Reopening after 20s cooldown auto-refreshes again
      trigger.click();
      flushSync();
      vi.advanceTimersByTime(20_001);
      trigger.click();
      flushSync();
      expect(onRefreshDegraded).toHaveBeenCalledTimes(3);
      expect(onRefreshDegraded).toHaveBeenNthCalledWith(3);
      unmount(degradedComp);

      // While refreshing, button is disabled and shows progress label without duplicate auto-refresh
      const onRefreshBusy = vi.fn();
      const busyComp = mount(ComposerModelMenu, {
        target: host,
        props: {
          open: true,
          mode: "session",
          params: degradedParams,
          refreshingCapabilities: true,
          onRefreshCapabilities: onRefreshBusy,
          onChange: vi.fn(),
        },
      });
      flushSync();
      expect(onRefreshBusy).not.toHaveBeenCalled();
      const busyBtn = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-model-refresh"]',
      )!;
      expect(busyBtn.disabled).toBe(true);
      expect(busyBtn.textContent).toContain("Обновление…");

      unmount(busyComp);
    } finally {
      vi.useRealTimers();
    }
  });

  it("renders Codex 4 permission modes with honest labels, throttled SWR on open, and manual refresh in ComposerAccessMenu", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-15T10:00:00Z"));
    try {
      const onRefresh = vi.fn();
      const onChange = vi.fn();
      const comp = mount(ComposerAccessMenu, {
        target: host,
        props: {
          open: false,
          modes: ["read-only", "on-request", "auto", "never"],
          permissionModeKinds: {
            "read-only": "read_only",
            "on-request": "workspace_on_request",
            auto: "automatic",
            never: "unrestricted",
          },
          value: "on-request",
          refreshingCapabilities: false,
          onRefreshCapabilities: onRefresh,
          onChange,
        },
      });
      flushSync();
      expect(onRefresh).not.toHaveBeenCalled();

      const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!;
      expect(trigger.textContent).toContain("В проекте");

      trigger.click();
      flushSync();
      expect(onRefresh).toHaveBeenCalledTimes(1);
      expect(onRefresh).toHaveBeenNthCalledWith(1);

      const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-access-menu"]')!;
      expect(menu.textContent).toContain("Только чтение");
      expect(menu.textContent).toContain("Без записи; изменения и команды по запросу");
      expect(menu.textContent).toContain("В проекте");
      expect(menu.textContent).toContain("Авто");
      expect(menu.textContent).toContain("Полный доступ");

      // Reopening within 20s does not spam SWR
      trigger.click();
      flushSync();
      vi.advanceTimersByTime(10_000);
      trigger.click();
      flushSync();
      expect(onRefresh).toHaveBeenCalledTimes(1);

      // Background SWR only: manual refresh footer bar is omitted.
      expect(document.body.querySelector('[data-testid="composer-access-refresh"]')).toBeNull();

      // After 20s cooldown, opening triggers SWR again
      trigger.click();
      flushSync();
      vi.advanceTimersByTime(20_001);
      trigger.click();
      flushSync();
      expect(onRefresh).toHaveBeenCalledTimes(2);
      expect(onRefresh).toHaveBeenNthCalledWith(2);

      unmount(comp);

      // When modes temporarily empty in draft mode with stale value, menu opens with clear control and triggers background SWR
      const onRefreshEmpty = vi.fn();
      const emptyComp = mount(ComposerAccessMenu, {
        target: host,
        props: {
          open: false,
          modes: [],
          value: "on-request",
          canClear: true,
          refreshingCapabilities: false,
          onRefreshCapabilities: onRefreshEmpty,
          onChange: vi.fn(),
        },
      });
      flushSync();
      const emptyTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-access"]')!;
      expect(emptyTrigger.disabled).toBe(false);
      emptyTrigger.click();
      flushSync();
      expect(onRefreshEmpty).toHaveBeenCalledTimes(1);
      expect(document.body.querySelector('[data-testid="composer-access-refresh"]')).toBeNull();
      unmount(emptyComp);
    } finally {
      vi.useRealTimers();
    }
  });

  it("renders per-model speed selector only when model advertises serviceTiers and shows non-standard trigger badge", () => {
    const codexCap: Capabilities = {
      harness: "codex",
      availability: "ready",
      models: [
        {
          id: "gpt-6.2-sol",
          displayName: "GPT-6.2-Sol",
          thinkingLevels: ["medium", "high"],
          defaultServiceTier: "default",
          serviceTiers: [
            { id: "priority", name: "Fast", description: "2x speed, increased usage" },
            { id: "ultrafast", name: "Ultrafast", description: "The fastest available responses" },
          ],
        },
        {
          id: "gpt-5.3-mini",
          displayName: "GPT-5.3-Mini",
          thinkingLevels: ["low", "high"],
        },
      ],
      permissionModes: ["on-request"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };

    // 1. Model with serviceTiers shows Стандарт + advertised tiers; "default" shows no badge on trigger.
    const onChange = vi.fn();
    const standardComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "draft",
        params: {
          capabilitiesList: [codexCap],
          activeCapability: codexCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-6.2-sol",
          thinkingLevel: "high",
          serviceTier: "default",
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange,
      },
    });
    flushSync();

    expect(host.querySelector('[data-testid="composer-speed-badge"]')).toBeNull();
    const speedSection = document.body.querySelector<HTMLElement>(
      '[data-testid="composer-speed-section"]',
    )!;
    expect(speedSection).not.toBeNull();
    expect(speedSection.textContent).toContain("Скорость");
    expect(
      speedSection.querySelector('[data-testid="composer-speed-active-label"]')?.textContent?.trim(),
    ).toBe("Стандарт");
    // Compact segmented speed control uses icon-only segments with no visible cost caption beneath the rail.
    expect(speedSection.querySelector('[role="radiogroup"]')).not.toBeNull();

    const stdBtn = speedSection.querySelector<HTMLButtonElement>('[data-service-tier="default"]')!;
    const ultrafastBtn = speedSection.querySelector<HTMLButtonElement>('[data-service-tier="ultrafast"]')!;
    expect(stdBtn.textContent?.trim()).toBe("");
    expect(ultrafastBtn.textContent?.trim()).toBe("");
    expect(stdBtn.getAttribute("role")).toBe("radio");
    expect(stdBtn.getAttribute("aria-checked")).toBe("true");
    expect(ultrafastBtn.getAttribute("aria-checked")).toBe("false");
    expect(ultrafastBtn.getAttribute("aria-label")).toContain("Ultrafast");
    ultrafastBtn.click();
    flushSync();
    expect(onChange).toHaveBeenCalledWith("serviceTier", "ultrafast");
    // Selecting speed keeps the popover open for multi-parameter adjustments.
    expect(document.body.querySelector('[data-testid="composer-model-menu"]')).not.toBeNull();
    unmount(standardComp);

    // 2. Non-standard tier displays compact badge on composer trigger using tier's native name.
    const fastComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: false,
        mode: "draft",
        params: {
          capabilitiesList: [codexCap],
          activeCapability: codexCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-6.2-sol",
          thinkingLevel: "high",
          serviceTier: "priority",
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();
    expect(host.querySelector('[data-testid="composer-speed-badge"]')?.textContent?.trim()).toBe("Fast");
    unmount(fastComp);

    // 3. Model without serviceTiers hides speed section completely and shows no badge when serviceTier is null.
    const noTierComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "draft",
        params: {
          capabilitiesList: [codexCap],
          activeCapability: codexCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.3-mini",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();
    expect(document.body.querySelector('[data-testid="composer-speed-section"]')).toBeNull();
    expect(host.querySelector('[data-testid="composer-speed-badge"]')).toBeNull();
    unmount(noTierComp);

    // 4. Stale unsupported serviceTier on model without tiers flags conflict and offers clear button.
    const onClearChange = vi.fn();
    const conflictComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [codexCap],
          activeCapability: codexCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.3-mini",
          thinkingLevel: "high",
          serviceTier: "ultrafast",
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange: onClearChange,
      },
    });
    flushSync();
    expect(host.querySelector('[data-testid="composer-speed-badge"]')?.textContent?.trim()).toBe("Ultrafast");
    const clearBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="composer-speed-clear"]')!;
    expect(clearBtn).not.toBeNull();
    clearBtn.click();
    flushSync();
    expect(onClearChange).toHaveBeenCalledWith("serviceTier", null);
    unmount(conflictComp);
  });

  it("renders desktop vertical provider column, compact 2-line trigger, sticky headers, multi-token search, and filtered-to-zero CTA for multi-provider Pi catalogs", () => {
    const piCap: Capabilities = {
      harness: "pi",
      models: [
        {
          id: "openai-codex/gpt-6-astra",
          displayName: "GPT-6 Astra",
          provider: "openai-codex",
          thinkingLevels: ["low", "high"],
        },
        {
          id: "openai/gpt-6-astra",
          displayName: "GPT-6 Astra",
          provider: "openai",
          thinkingLevels: ["low", "high"],
        },
        {
          id: "openrouter/openai/gpt-6-astra",
          displayName: "GPT-6 Astra",
          provider: "openrouter",
          thinkingLevels: ["low", "high"],
        },
        {
          id: "zai/glm-5.3-flash",
          displayName: "GLM-5.3-Flash",
          provider: "zai",
          thinkingLevels: ["medium"],
        },
      ],
      permissionModes: [],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: false,
      dialogAnswerMode: "written_to_stdin",
    };

    const onChange = vi.fn();
    const comp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [piCap],
          activeCapability: piCap,
          catalogKnown: true,
          harness: "pi",
          modelId: "openai-codex/gpt-6-astra",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: null,
          permissionModeMetadataChanged: false,
        },
        onChange,
      },
    });
    flushSync();

    // Compact 2-line desktop trigger shows provider on second line and full context in aria-label
    const trigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
    expect(trigger.querySelector('[data-testid="composer-model-provider"]')?.textContent?.trim()).toBe(
      "openai-codex",
    );
    expect(trigger.textContent).toContain("GPT-6 Astra");
    expect(trigger.textContent).toContain("high");
    expect(trigger.getAttribute("aria-label")).toContain("openai-codex");

    const menu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    const providerCol = menu.querySelector<HTMLElement>('[data-testid="composer-provider-column"]')!;
    expect(providerCol).not.toBeNull();
    expect(menu.querySelector('[data-testid="composer-provider-toggle"]')).toBeNull();

    // Vertical provider list shows Все + each provider with active-model dot ONLY on openai-codex
    const providerOptions = Array.from(
      providerCol.querySelectorAll<HTMLButtonElement>('[data-testid="composer-provider-option"]'),
    );
    expect(providerOptions.map((b) => b.dataset.provider)).toEqual([
      "all",
      "openai-codex",
      "openai",
      "openrouter",
      "zai",
    ]);
    expect(providerOptions[0].getAttribute("aria-pressed")).toBe("true");
    expect(providerOptions[1].querySelector('[data-active-provider-dot="true"]')).not.toBeNull();
    expect(providerOptions[2].querySelector('[data-active-provider-dot="true"]')).toBeNull();

    // "Все" view renders sticky provider group headers
    const headersAll = Array.from(
      menu.querySelectorAll<HTMLElement>('[data-testid="composer-provider-group-header"]'),
    );
    expect(headersAll.map((h) => h.dataset.provider)).toEqual([
      "openai-codex",
      "openai",
      "openrouter",
      "zai",
    ]);

    // Selecting a single provider switches to flat list without redundant group headers
    const openrouterOpt = providerOptions.find((b) => b.dataset.provider === "openrouter")!;
    openrouterOpt.click();
    flushSync();
    expect(openrouterOpt.getAttribute("aria-pressed")).toBe("true");
    expect(menu.querySelectorAll('[data-testid="composer-provider-group-header"]').length).toBe(0);
    const visibleModels = Array.from(
      menu.querySelectorAll<HTMLButtonElement>('button[data-model-id]'),
    );
    expect(visibleModels.map((b) => b.dataset.modelId)).toEqual([
      "openrouter/openai/gpt-6-astra",
    ]);

    // Searching for "glm" while filtered to "openrouter" shows smart CTA "Показать во всех (1)"
    const search = menu.querySelector<HTMLInputElement>('[data-testid="composer-model-search"]')!;
    setSearchValue(search, "glm");
    const showAllBtn = menu.querySelector<HTMLButtonElement>(
      '[data-testid="composer-provider-show-all"]',
    )!;
    expect(showAllBtn).not.toBeNull();
    expect(showAllBtn.textContent?.trim()).toBe("Показать во всех (1)");
    showAllBtn.click();
    flushSync();

    expect(
      Array.from(menu.querySelectorAll<HTMLButtonElement>("button[data-model-id]")).map(
        (b) => b.dataset.modelId,
      ),
    ).toEqual(["zai/glm-5.3-flash"]);

    // Arrow/Home/End keyboard navigation moves focus inside the desktop provider column
    providerOptions[0].focus();
    providerOptions[0].dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    expect(document.activeElement).toBe(providerOptions[1]);
    providerOptions[1].dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
    expect(document.activeElement).toBe(providerOptions[providerOptions.length - 1]);
    providerOptions[providerOptions.length - 1].dispatchEvent(
      new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true }),
    );
    expect(document.activeElement).toBe(providerOptions[providerOptions.length - 2]);
    providerOptions[providerOptions.length - 2].dispatchEvent(
      new KeyboardEvent("keydown", { key: "Home", bubbles: true }),
    );
    expect(document.activeElement).toBe(providerOptions[0]);

    // Multi-token search matches provider + model across tokens
    setSearchValue(search, "openrouter astra");
    const matched = Array.from(
      menu.querySelectorAll<HTMLButtonElement>("button[data-model-id]"),
    );
    expect(matched.map((b) => b.dataset.modelId)).toEqual(["openrouter/openai/gpt-6-astra"]);
    matched[0].click();
    expect(onChange).toHaveBeenCalledWith("modelId", "openrouter/openai/gpt-6-astra");

    // Search matching zero models across all providers renders "Сбросить поиск" CTA and restores list
    setSearchValue(search, "nonexistent-model-xyz");
    const resetSearchBtn = menu.querySelector<HTMLButtonElement>(
      '[data-testid="composer-model-search-reset"]',
    )!;
    expect(resetSearchBtn).not.toBeNull();
    expect(resetSearchBtn.textContent?.trim()).toBe("Сбросить поиск");
    resetSearchBtn.click();
    flushSync();
    expect(search.value).toBe("");
    expect(menu.querySelectorAll("button[data-model-id]").length).toBe(4);

    // No slop saved confirmation notes exist anywhere in the menu
    expect(menu.querySelector('[data-testid="composer-model-saved-note"]')).toBeNull();
    expect(menu.querySelector('[data-testid="composer-thinking-saved-note"]')).toBeNull();
    expect(menu.querySelector('[data-testid="composer-speed-saved-note"]')).toBeNull();

    unmount(comp);
  });

  it("handles phone inline provider switcher, single-provider Pi without filter column, legacy Pi fallback, and 0-provider harnesses", () => {
    const legacyPiCap: Capabilities = {
      harness: "pi",
      models: [
        { id: "openai-codex/gpt-6-astra", displayName: "GPT-6 Astra", thinkingLevels: ["high"] },
        { id: "openrouter/openai/gpt-6-astra", displayName: "GPT-6 Astra", thinkingLevels: ["high"] },
      ],
      permissionModes: [],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: false,
      dialogAnswerMode: "written_to_stdin",
    };

    // 1. Phone layout uses inline vertical provider switcher (no desktop aside) and shows provider on trigger Line 2
    const phoneComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        isPhone: true,
        mode: "session",
        params: {
          capabilitiesList: [legacyPiCap],
          activeCapability: legacyPiCap,
          catalogKnown: true,
          harness: "pi",
          modelId: "openai-codex/gpt-6-astra",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: null,
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();

    const phoneTrigger = host.querySelector<HTMLButtonElement>('[data-testid="composer-model"]')!;
    expect(
      phoneTrigger.querySelector('[data-testid="composer-model-provider"]')?.textContent?.trim(),
    ).toBe("openai-codex");

    const phoneMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(phoneMenu.querySelector('[data-testid="composer-provider-column"]')).toBeNull();
    const toggle = phoneMenu.querySelector<HTMLButtonElement>(
      '[data-testid="composer-provider-toggle"]',
    )!;
    expect(toggle).not.toBeNull();
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    toggle.click();
    flushSync();

    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const inlineList = phoneMenu.querySelector<HTMLElement>(
      '[data-testid="composer-provider-inline-list"]',
    )!;
    expect(inlineList).not.toBeNull();
    const openrouterInline = inlineList.querySelector<HTMLButtonElement>(
      '[data-provider="openrouter"]',
    )!;
    openrouterInline.click();
    flushSync();

    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.textContent).toContain("openrouter");
    expect(
      Array.from(phoneMenu.querySelectorAll<HTMLButtonElement>("button[data-model-id]")).map(
        (b) => b.dataset.modelId,
      ),
    ).toEqual(["openrouter/openai/gpt-6-astra"]);
    unmount(phoneComp);

    // 2. Single-provider Pi shows provider in trigger without unnecessary provider filter column
    const singlePiCap: Capabilities = {
      ...legacyPiCap,
      models: [
        { id: "openai-codex/gpt-6-astra", displayName: "GPT-6 Astra", provider: "openai-codex" },
        { id: "openai-codex/gpt-5.4", displayName: "GPT-5.4", provider: "openai-codex" },
      ],
    };
    const singleComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [singlePiCap],
          activeCapability: singlePiCap,
          catalogKnown: true,
          harness: "pi",
          modelId: "openai-codex/gpt-6-astra",
          thinkingLevel: null,
          serviceTier: null,
          permissionMode: null,
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();
    expect(
      host.querySelector('[data-testid="composer-model-provider"]')?.textContent?.trim(),
    ).toBe("openai-codex");
    const singleMenu = document.body.querySelector<HTMLElement>('[data-testid="composer-model-menu"]')!;
    expect(singleMenu.querySelector('[data-testid="composer-provider-column"]')).toBeNull();
    expect(singleMenu.querySelector('[data-testid="composer-provider-group-header"]')).toBeNull();
    unmount(singleComp);

    // 3. Zero-provider harness (codex) has neither trigger provider line nor provider column
    const codexCap: Capabilities = {
      harness: "codex",
      models: [{ id: "gpt-5.4", displayName: "GPT-5.4", thinkingLevels: ["high"] }],
      permissionModes: ["on-request"],
      supportsSteer: true,
      supportsThinking: true,
      supportsNativeResume: true,
      supportsSubagents: true,
      dialogAnswerMode: "protocol_acked",
    };
    const codexComp = mount(ComposerModelMenu, {
      target: host,
      props: {
        open: true,
        mode: "session",
        params: {
          capabilitiesList: [codexCap],
          activeCapability: codexCap,
          catalogKnown: true,
          harness: "codex",
          modelId: "gpt-5.4",
          thinkingLevel: "high",
          serviceTier: null,
          permissionMode: "on-request",
          permissionModeMetadataChanged: false,
        },
        onChange: vi.fn(),
      },
    });
    flushSync();
    expect(host.querySelector('[data-testid="composer-model-provider"]')).toBeNull();
    expect(
      document.body.querySelector('[data-testid="composer-provider-column"]'),
    ).toBeNull();
    unmount(codexComp);
  });
});
