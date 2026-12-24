import { describe, expect, it, vi } from "vitest";
import {
  loadAttachmentPreview,
  MAX_IMAGE_PREVIEW_BYTES,
  MAX_TEXT_PREVIEW_BYTES,
  revokePreviewContent,
} from "../attachmentPreview.js";
import {
  buildCommandPopupItems,
  buildMaterialPopupItems,
  buildSkillPopupItems,
  findCursorTrigger,
  formatBacktickPath,
  matchExactAppCommand,
  removeLeadingCommandToken,
  replaceTextRange,
  type ComposerPopupItem,
} from "../composerTriggers.js";
import { ComposerPopupController } from "../composerPopupController.svelte.js";
import { resolveComposerActions } from "../composerActions.js";

describe("composerTriggers", () => {
  it.each([
    { text: "@", cursor: 1, expected: { trigger: "@", start: 0, end: 1, query: "" } },
    { text: "check @app", cursor: 10, expected: { trigger: "@", start: 6, end: 10, query: "app" } },
    { text: "(@repo/src) tail", cursor: 10, expected: { trigger: "@", start: 1, end: 10, query: "repo/src" } },
    { text: "до @проект после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "до @проект, после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "до @проект. после", cursor: 7, expected: { trigger: "@", start: 3, end: 10, query: "про" } },
    { text: "(@repo/src) tail", cursor: 5, expected: { trigger: "@", start: 1, end: 10, query: "rep" } },
    { text: "user@example.com", cursor: 16, expected: null },
    { text: "hello @foo bar", cursor: 14, expected: null },
  ])("detects cursor trigger for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@"])).toEqual(expected);
  });

  it.each([
    { text: "/", cursor: 1, expected: { trigger: "/", start: 0, end: 1, query: "" } },
    { text: "  /mod", cursor: 6, expected: { trigger: "/", start: 2, end: 6, query: "mod" } },
    { text: "/модель текст", cursor: 3, expected: { trigger: "/", start: 0, end: 7, query: "мо" } },
    { text: "hello /model", cursor: 12, expected: null },
    { text: "https://example.com/model", cursor: 25, expected: null },
    { text: "/usr/local/bin", cursor: 14, expected: null },
    { text: "/usr/local/bin", cursor: 3, expected: null },
  ])("detects leading slash command only for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@", "/", "$"])).toEqual(expected);
  });

  it.each([
    { text: "$", cursor: 1, expected: { trigger: "$", start: 0, end: 1, query: "" } },
    { text: "use $sim", cursor: 8, expected: { trigger: "$", start: 4, end: 8, query: "sim" } },
    { text: "($simple-design) tail", cursor: 8, expected: { trigger: "$", start: 1, end: 15, query: "simple" } },
    { text: "проверь через $code-review, потом", cursor: 19, expected: { trigger: "$", start: 14, end: 26, query: "code" } },
    { text: "foo$bar", cursor: 7, expected: null },
    { text: "$HOME/bin", cursor: 9, expected: null },
    { text: "$HOME/bin", cursor: 4, expected: null },
    { text: "@dir/$file", cursor: 10, expected: { trigger: "@", start: 0, end: 10, query: "dir/$file" } },
  ])("detects inline $ skill trigger for $text at $cursor", ({ text, cursor, expected }) => {
    expect(findCursorTrigger(text, cursor, ["@", "/", "$"])).toEqual(expected);
  });

  it("separates / commands and prompts from $ skills with uniform $name mentions", () => {
    const harnessCommands = [
      {
        name: "plan",
        command: "/plan",
        kind: "command" as const,
        source: "builtin",
        ownerLabel: "AGY",
        actionHint: "команда среды",
        description: "Спланировать задачу",
      },
      {
        name: "pr-summary",
        command: "/pr-summary",
        kind: "prompt" as const,
        source: "user",
        ownerLabel: "Pi",
        actionHint: "шаблон промпта",
        description: "Сводка PR",
      },
      {
        name: "simple-design",
        command: "/skill:simple-design",
        kind: "skill" as const,
        source: "project",
        ownerLabel: "Pi",
        actionHint: "раскроет навык",
        description: "Простое проектирование",
      },
      {
        name: "code-review",
        command: "/code-review",
        kind: "skill" as const,
        source: "user",
        ownerLabel: "AGY",
        actionHint: "навык",
        description: "Независимое ревью диффа",
      },
    ];

    const slashItems = buildCommandPopupItems({
      mode: "session",
      query: "",
      harnessCommands,
      canOpenModel: true,
      canOpenAccess: true,
      showProjects: true,
      canOpenProjects: true,
      canPickFile: true,
    });
    expect(slashItems.map((i) => i.label)).toContain("/plan");
    expect(slashItems.map((i) => i.label)).toContain("/pr-summary");
    expect(slashItems.some((i) => i.label.includes("simple-design") || i.label.includes("code-review"))).toBe(false);

    const skillItems = buildSkillPopupItems({
      query: "",
      harnessCommands,
    });
    expect(skillItems).toMatchObject([
      {
        kind: "harness-skill",
        label: "$simple-design",
        value: "$simple-design",
        badge: "Pi · навык проекта",
      },
      {
        kind: "harness-skill",
        label: "$code-review",
        value: "$code-review",
        badge: "AGY · навык",
      },
    ]);

    const filteredSkills = buildSkillPopupItems({
      query: "review",
      harnessCommands,
    });
    expect(filteredSkills.map((i) => i.value)).toEqual(["$code-review"]);
  });

  it("matches only supported app commands and ignores paths/URLs/unknown commands", () => {
    const items = buildCommandPopupItems({
      mode: "draft",
      query: "",
      canOpenModel: true,
      canOpenAccess: true,
      showProjects: true,
      canOpenProjects: true,
      canPickFile: true,
    });
    expect(items.map((i) => i.commandId)).toEqual(["model", "access", "projects", "files"]);
    expect(items.every((i) => i.badge === "приложение" && i.detail?.includes("Приложение:"))).toBe(
      true,
    );

    expect(matchExactAppCommand("/new", items)).toBeNull();
    expect(matchExactAppCommand("/model", items)?.commandId).toBe("model");
    expect(matchExactAppCommand(" /доступ ", items)?.commandId).toBe("access");
    expect(matchExactAppCommand("/usr/local/bin", items)).toBeNull();
    expect(matchExactAppCommand("https://example.com/model", items)).toBeNull();
    expect(matchExactAppCommand("/unknown", items)).toBeNull();
    expect(matchExactAppCommand("/model extra text", items)).toBeNull();

    const itemsWithoutProjects = buildCommandPopupItems({
      mode: "session",
      query: "",
      canOpenModel: true,
      canOpenAccess: true,
      showProjects: false,
      canOpenProjects: false,
      canPickFile: true,
    });
    expect(matchExactAppCommand("/new", itemsWithoutProjects)?.commandId).toBe("new");
    expect(matchExactAppCommand("/new message", itemsWithoutProjects)).toBeNull();
    expect(matchExactAppCommand("/projects", itemsWithoutProjects)).toMatchObject({
      commandId: "projects",
      disabled: true,
      disabledReason: "Команда недоступна на этом экране.",
    });

    expect(removeLeadingCommandToken("/модель текст", 0, 7)).toEqual({
      text: "текст",
      cursor: 0,
    });
  });

  it("resolves primary, alternative, and one-shot composer actions without silent Steer fallback", () => {
    const steerOk = { ok: true as const, expectedTurnId: "turn-1" };
    const steerUnsupported = {
      ok: false as const,
      reasonCode: "harness_unsupported" as const,
      reason: "Этот исполнитель не поддерживает уточнение во время хода",
    };
    const baseSession = {
      mode: "session" as const,
      isBusySession: true,
      hasInput: true,
      preferredMode: "queue" as const,
      steerAvailability: steerOk,
      canSubmitDraft: false,
      draftBusy: false,
      canSubmitSession: true,
      sessionSubmitting: false,
      canStop: true,
      stopping: false,
    };

    const draft = resolveComposerActions({
      ...baseSession,
      mode: "draft",
      isBusySession: false,
      canSubmitDraft: true,
    });
    expect(draft.primary).toMatchObject({
      kind: "send",
      ariaLabel: "Отправить сообщение",
      disabled: false,
    });
    expect(draft.alternative).toBeNull();
    expect(draft.menuItems).toEqual([]);
    expect(draft.canOpenMenu).toBe(false);

    const busyEmpty = resolveComposerActions({
      ...baseSession,
      hasInput: false,
      canSubmitSession: false,
    });
    expect(busyEmpty.primary).toMatchObject({
      kind: "stop",
      ariaLabel: "Остановить процесс сессии",
      disabled: false,
    });
    expect(busyEmpty.alternative).toBeNull();
    expect(busyEmpty.menuItems).toEqual([]);
    expect(busyEmpty.canOpenMenu).toBe(false);

    const busyWithSteer = resolveComposerActions(baseSession);
    expect(busyWithSteer.primary.kind).toBe("queue");
    expect(busyWithSteer.primary.ariaLabel).toBe("Поставить в очередь");
    expect(busyWithSteer.alternative?.kind).toBe("steer");
    expect(busyWithSteer.menuItems.map((i) => i.kind)).toEqual(["steer", "stop"]);
    expect(busyWithSteer.canOpenMenu).toBe(true);

    const busyWithoutSteer = resolveComposerActions({
      ...baseSession,
      steerAvailability: steerUnsupported,
    });
    expect(busyWithoutSteer.primary).toMatchObject({ kind: "queue", disabled: false });
    expect(busyWithoutSteer.alternative).toBeNull();
    expect(busyWithoutSteer.menuItems.map((i) => i.kind)).toEqual(["steer", "stop"]);
    expect(busyWithoutSteer.menuItems[0]).toMatchObject({
      kind: "steer",
      disabled: true,
    });
    expect(busyWithoutSteer.menuItems[0].disabledReason).toContain("не поддерживает уточнение");
    expect(busyWithoutSteer.canOpenMenu).toBe(true);

    const unsupportedSteer = resolveComposerActions({
      ...baseSession,
      preferredMode: "steer",
      steerAvailability: steerUnsupported,
    });
    expect(unsupportedSteer.primary.kind).toBe("steer");
    expect(unsupportedSteer.primary.ariaLabel).toBe("Уточнить сейчас");
    expect(unsupportedSteer.primary.disabled).toBe(true);
    expect(unsupportedSteer.primary.disabledReason).toContain("не поддерживает уточнение");
    expect(unsupportedSteer.alternative?.kind).toBe("queue");
    expect(unsupportedSteer.menuItems.map((i) => i.kind)).toEqual(["queue", "stop"]);
    expect(unsupportedSteer.canOpenMenu).toBe(true);

    // Resyncing / offline write-block reason takes precedence over unconfirmed turn
    const resyncingSteer = resolveComposerActions({
      ...baseSession,
      preferredMode: "steer",
      steerAvailability: {
        ok: false,
        reasonCode: "turn_unconfirmed",
        reason: "Текущий ход ещё не подтверждён, уточнение пока недоступно",
      },
      canSubmitSession: false,
      sessionSubmitDisabledReason: "Unavailable while resyncing session",
    });
    expect(resyncingSteer.primary.kind).toBe("steer");
    expect(resyncingSteer.primary.disabled).toBe(true);
    expect(resyncingSteer.primary.disabledReason).toBe("Unavailable while resyncing session");

    const idleSend = resolveComposerActions({
      ...baseSession,
      isBusySession: false,
      preferredMode: "queue",
    });
    expect(idleSend.primary.kind).toBe("send");
    expect(idleSend.alternative).toBeNull();
    expect(idleSend.menuItems.map((i) => i.kind)).toEqual(["queue"]);
    expect(idleSend.canOpenMenu).toBe(true);

    const idleWithRunningSubagentEmpty = resolveComposerActions({
      ...baseSession,
      isBusySession: false,
      hasRunningSubagents: true,
      hasInput: false,
      canSubmitSession: false,
    });
    expect(idleWithRunningSubagentEmpty.primary).toMatchObject({
      kind: "stop",
      disabled: false,
    });

    const idleWithRunningSubagentInput = resolveComposerActions({
      ...baseSession,
      isBusySession: false,
      hasRunningSubagents: true,
      hasInput: true,
    });
    expect(idleWithRunningSubagentInput.primary.kind).toBe("send");
    expect(idleWithRunningSubagentInput.menuItems.map((i) => i.kind)).toEqual(["queue", "stop"]);

    const continueAfterStop = resolveComposerActions({
      ...baseSession,
      isBusySession: false,
      hasInput: false,
      canContinueAfterStop: true,
      canSubmitContinue: true,
      queuePaused: true,
    });
    expect(continueAfterStop.primary).toMatchObject({
      kind: "continue",
      label: "Продолжить",
      ariaLabel: "Продолжить",
      disabled: false,
    });
    expect(continueAfterStop.primary.detail).toBeUndefined();
    expect(continueAfterStop.canOpenMenu).toBe(false);

    const continuingAfterStop = resolveComposerActions({
      ...baseSession,
      isBusySession: false,
      hasInput: false,
      canContinueAfterStop: true,
      canSubmitContinue: false,
      sessionSubmitting: true,
      queuePaused: true,
    });
    expect(continuingAfterStop.primary).toMatchObject({
      kind: "continue",
      label: "Продолжаю…",
      ariaLabel: "Продолжаю…",
      busy: true,
    });
  });

  it("replaces only the active token and formats paths safely in backticks", () => {
    const res = replaceTextRange(
      "Look at @app please",
      8,
      12,
      formatBacktickPath("/work/my app"),
    );
    expect(res).toEqual({
      text: "Look at `/work/my app` please",
      cursor: 22,
    });
    expect(formatBacktickPath("/work/a`b")).toBe("``/work/a`b``");
  });

  it("builds 4-item + menu in draft and session modes and hides @ popup when nothing matches", () => {
    const draftItems = buildMaterialPopupItems({
      mode: "draft",
      projects: [{ path: "/work/app" }],
      query: "",
      canPickFile: true,
      openedByTrigger: false,
    });
    expect(draftItems.map((i) => i.kind)).toEqual([
      "project-submenu",
      "local-file",
      "jira-link",
      "mr-link",
    ]);
    expect(draftItems[1].detail).toContain("Прикрепить к сообщению");

    const sessionItems = buildMaterialPopupItems({
      mode: "session",
      projects: [{ path: "/srv/api", name: "api" }],
      query: "",
      canPickFile: true,
      openedByTrigger: false,
    });
    expect(sessionItems.map((i) => i.kind)).toEqual([
      "project-submenu",
      "local-file",
      "jira-link",
      "mr-link",
    ]);
    expect(sessionItems[1].detail).toContain("Прикрепить к сообщению");

    const emptyTrigger = buildMaterialPopupItems({
      mode: "draft",
      projects: [{ path: "/work/app" }],
      query: "zzz-no-match",
      canPickFile: true,
      openedByTrigger: true,
    });
    expect(emptyTrigger).toEqual([]);
  });
});

describe("ComposerPopupController keyboard rules", () => {
  const disabledAccess: ComposerPopupItem = {
    id: "cmd:access",
    kind: "command",
    commandId: "access",
    icon: "shield",
    label: "/access — Режим доступа",
    disabled: true,
    disabledReason: "Режимы доступа недоступны",
  };
  const enabledFile: ComposerPopupItem = {
    id: "action:local-file",
    kind: "local-file",
    icon: "paperclip",
    label: "Выбрать файл с устройства…",
  };

  function makeKey(
    key: string,
    init: KeyboardEventInit & { keyCode?: number } = {},
  ): KeyboardEvent {
    const ev = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init });
    if (init.keyCode !== undefined) {
      Object.defineProperty(ev, "keyCode", { value: init.keyCode });
    }
    return ev;
  }

  it("absorbs desktop Enter and repeat on disabled or empty open popups while preserving IME, Shift+Enter, phone, and empty trigger", () => {
    const ctrl = new ComposerPopupController(["@", "/"]);
    ctrl.source = "trigger";
    ctrl.triggerMatch = { trigger: "/", start: 0, end: 4, query: "acc" };
    const onSelect = vi.fn();
    const onDisabledEnter = vi.fn();

    // Disabled item absorbs Enter without selecting and invokes optional exact-command fallback
    const enterDisabled = makeKey("Enter");
    expect(
      ctrl.handleKeydown(enterDisabled, [disabledAccess], {
        isTouchPhone: false,
        onSelect,
        onDisabledEnter,
      }),
    ).toBe(true);
    expect(enterDisabled.defaultPrevented).toBe(true);
    expect(onSelect).not.toHaveBeenCalled();
    expect(onDisabledEnter).toHaveBeenCalledTimes(1);

    // Repeat Enter absorbs without invoking onSelect or onDisabledEnter
    const repeatEnter = makeKey("Enter", { repeat: true });
    expect(
      ctrl.handleKeydown(repeatEnter, [disabledAccess], {
        isTouchPhone: false,
        onSelect,
        onDisabledEnter,
      }),
    ).toBe(true);
    expect(repeatEnter.defaultPrevented).toBe(true);
    expect(onSelect).not.toHaveBeenCalled();
    expect(onDisabledEnter).toHaveBeenCalledTimes(1);

    // IME, keyCode 229, Shift+Enter, and touch phone Enter are never intercepted
    for (const ev of [
      makeKey("Enter", { isComposing: true }),
      makeKey("Enter", { keyCode: 229 }),
      makeKey("Enter", { shiftKey: true }),
    ]) {
      expect(
        ctrl.handleKeydown(ev, [disabledAccess], { isTouchPhone: false, onSelect }),
      ).toBe(false);
      expect(ev.defaultPrevented).toBe(false);
    }
    const phoneEnter = makeKey("Enter");
    expect(
      ctrl.handleKeydown(phoneEnter, [disabledAccess], { isTouchPhone: true, onSelect }),
    ).toBe(false);
    expect(phoneEnter.defaultPrevented).toBe(false);

    // Empty trigger popup is closed -> Enter is not intercepted
    const emptyTriggerEnter = makeKey("Enter");
    expect(
      ctrl.handleKeydown(emptyTriggerEnter, [], { isTouchPhone: false, onSelect }),
    ).toBe(false);

    // Open button popup with empty items still absorbs Enter
    ctrl.toggleButton();
    const emptyButtonEnter = makeKey("Enter");
    expect(
      ctrl.handleKeydown(emptyButtonEnter, [], { isTouchPhone: false, onSelect }),
    ).toBe(true);
    expect(emptyButtonEnter.defaultPrevented).toBe(true);
    expect(onSelect).not.toHaveBeenCalled();
  });

  it("lets Shift+Tab move focus backward naturally without selecting while keeping plain Tab selection", () => {
    const ctrl = new ComposerPopupController(["@", "/"]);
    const onSelect = vi.fn();

    ctrl.toggleButton();
    const shiftTab = makeKey("Tab", { shiftKey: true });
    expect(
      ctrl.handleKeydown(shiftTab, [enabledFile], { isTouchPhone: false, onSelect }),
    ).toBe(false);
    expect(shiftTab.defaultPrevented).toBe(false);
    expect(onSelect).not.toHaveBeenCalled();
    expect(ctrl.source).toBe("closed");

    // Plain Tab selects active enabled item
    ctrl.toggleButton();
    const plainTab = makeKey("Tab");
    expect(
      ctrl.handleKeydown(plainTab, [enabledFile], { isTouchPhone: false, onSelect }),
    ).toBe(true);
    expect(plainTab.defaultPrevented).toBe(true);
    expect(onSelect).toHaveBeenCalledWith(enabledFile);

    // Plain Tab on disabled-only popup closes without trapping keyboard traversal
    onSelect.mockClear();
    ctrl.source = "trigger";
    ctrl.triggerMatch = { trigger: "/", start: 0, end: 4, query: "acc" };
    const tabDisabled = makeKey("Tab");
    expect(
      ctrl.handleKeydown(tabDisabled, [disabledAccess], { isTouchPhone: false, onSelect }),
    ).toBe(false);
    expect(tabDisabled.defaultPrevented).toBe(false);
    expect(onSelect).not.toHaveBeenCalled();
    expect(ctrl.source).toBe("closed");
  });
});

describe("attachmentPreview", () => {
  it("renders SVG and HTML strictly as plain text and bounds text reads to MAX_TEXT_PREVIEW_BYTES", async () => {
    const svg = new File(['<svg onload="alert(1)"></svg>'], "icon.svg", {
      type: "image/svg+xml",
    });
    const svgPreview = await loadAttachmentPreview({ name: svg.name, file: svg });
    expect(svgPreview.kind).toBe("text");
    if (svgPreview.kind === "text") {
      expect(svgPreview.text).toContain("<svg");
      expect(svgPreview.truncated).toBe(false);
    }

    const html = new File(["<script>alert(1)</script>"], "page.html", {
      type: "text/html",
    });
    const htmlPreview = await loadAttachmentPreview({ name: html.name, file: html });
    expect(htmlPreview.kind).toBe("text");

    const oversized = new File(["a".repeat(MAX_TEXT_PREVIEW_BYTES + 2048)], "big.log", {
      type: "text/plain",
    });
    const bigPreview = await loadAttachmentPreview({ name: oversized.name, file: oversized });
    expect(bigPreview.kind).toBe("text");
    if (bigPreview.kind === "text") {
      expect(bigPreview.truncated).toBe(true);
      expect(bigPreview.previewBytes).toBe(MAX_TEXT_PREVIEW_BYTES);
      expect(bigPreview.totalBytes).toBe(MAX_TEXT_PREVIEW_BYTES + 2048);
    }
  });

  it("handles safe raster images with object URL revocation, binary files, size limits, and missing files", async () => {
    const urlObj = URL as unknown as Record<string, unknown>;
    const hasCreate = Object.prototype.hasOwnProperty.call(URL, "createObjectURL");
    const hasRevoke = Object.prototype.hasOwnProperty.call(URL, "revokeObjectURL");
    const origCreate = urlObj.createObjectURL;
    const origRevoke = urlObj.revokeObjectURL;
    const createStub = vi.fn(() => "blob:preview-1");
    const revokeStub = vi.fn();
    Object.defineProperty(URL, "createObjectURL", {
      configurable: true,
      writable: true,
      value: createStub,
    });
    Object.defineProperty(URL, "revokeObjectURL", {
      configurable: true,
      writable: true,
      value: revokeStub,
    });

    try {
      const png = new File([new Uint8Array([137, 80, 78, 71])], "shot.png", {
        type: "image/png",
      });
      const imgPreview = await loadAttachmentPreview({ name: png.name, file: png });
      expect(imgPreview).toMatchObject({ kind: "image", objectUrl: "blob:preview-1" });
      expect(createStub).toHaveBeenCalledTimes(1);
      revokePreviewContent(imgPreview);
      expect(revokeStub).toHaveBeenCalledWith("blob:preview-1");

      const hugePng = new File(["x"], "huge.png", { type: "image/png" });
      Object.defineProperty(hugePng, "size", { value: MAX_IMAGE_PREVIEW_BYTES + 1 });
      const hugeRes = await loadAttachmentPreview({ name: hugePng.name, file: hugePng });
      expect(hugeRes.kind).toBe("unsupported");

      const bin = new File([new Uint8Array([0x00, 0x01, 0x02])], "blob.bin", {
        type: "application/octet-stream",
      });
      expect((await loadAttachmentPreview({ name: bin.name, file: bin })).kind).toBe("unsupported");

      const missing = await loadAttachmentPreview({
        name: "lost.txt",
        file: null,
        unavailableReason: "Недоступно после перезагрузки",
      });
      expect(missing).toEqual({
        kind: "unavailable",
        reason: "Недоступно после перезагрузки",
      });
    } finally {
      if (hasCreate) {
        Object.defineProperty(URL, "createObjectURL", {
          configurable: true,
          writable: true,
          value: origCreate,
        });
      } else {
        delete urlObj.createObjectURL;
      }
      if (hasRevoke) {
        Object.defineProperty(URL, "revokeObjectURL", {
          configurable: true,
          writable: true,
          value: origRevoke,
        });
      } else {
        delete urlObj.revokeObjectURL;
      }
    }
  });
});
