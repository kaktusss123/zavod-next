// @vitest-environment jsdom
import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ZavodApi } from "../../lib/api.js";
import Composer from "../feed/Composer.svelte";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeSession,
} from "./shellFixtures.js";

function typeInTextarea(el: HTMLTextAreaElement, value: string, cursor = value.length): void {
  el.focus();
  el.value = value;
  el.setSelectionRange(cursor, cursor);
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("ComposerFileAndSlashCatalog", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("autocompletes project files on @, harness commands/prompts on /, and uniform $skill mentions anywhere in text", async () => {
    const searchSessionFiles = vi
      .fn<NonNullable<ZavodApi["searchSessionFiles"]>>()
      .mockResolvedValue({
        files: [
          {
            projectName: "zavod-next",
            path: "internal/workspace/diff.go",
            fullPath: "/repos/zavod-next/internal/workspace/diff.go",
          },
          {
            projectName: "zavod-next",
            path: "web/src/components/inspector/ChangesTab.svelte",
            fullPath: "/repos/zavod-next/web/src/components/inspector/ChangesTab.svelte",
          },
        ],
        truncated: false,
      });

    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockResolvedValue({
        harness: "pi",
        commands: [
          {
            name: "compact",
            command: "/compact",
            kind: "command",
            source: "builtin",
            ownerLabel: "Pi",
            actionHint: "команда среды",
            description: "Сжать историю диалога",
          },
          {
            name: "simple-design",
            command: "/skill:simple-design",
            kind: "skill",
            source: "user",
            ownerLabel: "Pi",
            actionHint: "раскроет навык",
            description: "Простое проектирование",
          },
        ],
      });

    const stores = createTestStores({ searchSessionFiles, listHarnessCommands });
    const sess = makeSession({ id: "sess-cat", harness: "pi" });
    activateSession(stores, [], sess);
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
      expect(textarea).not.toBeNull();
      expect(textarea.placeholder).toBe("Сообщение агенту · / команды, @ файлы, $ навыки");

      // 1. Type `@diff` -> calls searchSessionFiles and shows diff.go in popup.
      typeInTextarea(textarea, "Проверь @diff");
      await vi.waitFor(() => {
        expect(searchSessionFiles).toHaveBeenCalledWith("node-local", "sess-cat", {
          q: "diff",
          limit: 25,
        });
      });
      await flushAll();

      const fileOption = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="project-file"]',
      );
      expect(fileOption).not.toBeNull();
      expect(fileOption!.textContent).toContain("diff.go");
      expect(fileOption!.textContent).toContain("internal/workspace");

      fileOption!.click();
      await flushAll();
      expect(textarea.value).toBe("Проверь `internal/workspace/diff.go` ");

      // 2. Leading `/` shows harness commands, NOT skills.
      typeInTextarea(textarea, "/");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledWith("node-local", {
          harness: "pi",
          sessionId: "sess-cat",
        });
      });
      await flushAll();

      const slashOptions = Array.from(
        document.body.querySelectorAll<HTMLButtonElement>('[data-testid="composer-popup-item"]'),
      );
      expect(slashOptions.some((el) => el.textContent?.includes("/compact"))).toBe(true);
      expect(slashOptions.some((el) => el.textContent?.includes("simple-design"))).toBe(false);

      // 3. Inline `$sim` anywhere in text reuses cached catalog and inserts uniform `$simple-design`.
      typeInTextarea(textarea, "Проверь по $sim, пожалуйста", 15);
      await flushAll();
      expect(listHarnessCommands).toHaveBeenCalledTimes(1);

      const skillOption = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="harness-skill"]',
      );
      expect(skillOption).not.toBeNull();
      expect(skillOption!.textContent).toContain("$simple-design");
      expect(skillOption!.textContent).toContain("Pi · навык");
      expect(skillOption!.textContent).not.toContain("раскроет навык");

      skillOption!.click();
      await flushAll();
      expect(textarea.value).toBe("Проверь по $simple-design, пожалуйста");
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });

  it("keeps @ trigger active across path slashes, blocks Enter while loading, ranks / prefix matches before owner labels, and supports keyboard selection in + -> Файл из проекта", async () => {
    let resolvePendingSearch: ((value: { files: Array<{ projectName: string; path: string; fullPath: string }>; truncated: boolean }) => void) | null = null;
    const searchSessionFiles = vi
      .fn<NonNullable<ZavodApi["searchSessionFiles"]>>()
      .mockImplementation((_nodeId, _sessionId, opts) => {
        if (opts?.q === "internal/workspace/diff") {
          return new Promise((resolve) => {
            resolvePendingSearch = resolve;
          });
        }
        return Promise.resolve({
          files: [
            {
              projectName: "zavod-next",
              path: "internal/workspace/diff.go",
              fullPath: "/repos/zavod-next/internal/workspace/diff.go",
            },
            {
              projectName: "zavod-next",
              path: "internal/workspace/files_search.go",
              fullPath: "/repos/zavod-next/internal/workspace/files_search.go",
            },
          ],
          truncated: false,
        });
      });

    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockResolvedValue({
        harness: "agy",
        commands: [
          {
            name: "plan",
            command: "/plan",
            kind: "command",
            source: "builtin",
            ownerLabel: "AGY",
            actionHint: "команда среды",
            description: "Спланировать задачу",
          },
          {
            name: "agy-customizations",
            command: "/agy-customizations",
            kind: "skill",
            source: "user",
            ownerLabel: "AGY",
            actionHint: "навык",
            description: "Настройки и кастомизации",
          },
        ],
      });

    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stores = createTestStores({ searchSessionFiles, listHarnessCommands, submitInput });
    const sess = makeSession({ id: "sess-cat-2", harness: "agy" });
    activateSession(stores, [], sess);
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;

      // 1. `@internal/workspace/diff` keeps trigger active past `/` and blocks Enter while loading.
      typeInTextarea(textarea, "Открой @internal/workspace/diff");
      await vi.waitFor(() => {
        expect(searchSessionFiles).toHaveBeenCalledWith("node-local", "sess-cat-2", {
          q: "internal/workspace/diff",
          limit: 25,
        });
      });
      await flushAll();

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).not.toHaveBeenCalled();

      resolvePendingSearch!({
        files: [
          {
            projectName: "zavod-next",
            path: "internal/workspace/diff.go",
            fullPath: "/repos/zavod-next/internal/workspace/diff.go",
          },
        ],
        truncated: false,
      });
      await flushAll();

      // 2. `/pla` matches AGY `/plan` command; `/agy` does NOT match `/plan` via ownerLabel nor include skills.
      typeInTextarea(textarea, "/pla");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledTimes(1);
      });
      await flushAll();

      const slashItems = Array.from(
        document.body.querySelectorAll<HTMLButtonElement>('[data-testid="composer-popup-item"]'),
      );
      expect(slashItems.length).toBeGreaterThan(0);
      expect(slashItems[0]!.textContent).toContain("/plan");
      expect(slashItems.some((el) => el.textContent?.includes("agy-customizations"))).toBe(false);

      typeInTextarea(textarea, "/agy");
      await flushAll();
      const agySlashItems = Array.from(
        document.body.querySelectorAll<HTMLButtonElement>('[data-testid="composer-popup-item"]'),
      );
      expect(agySlashItems.some((el) => el.textContent?.includes("/plan"))).toBe(false);

      // 2b. `$agy` mid-phrase matches AGY skill and inserts uniform `$agy-customizations `.
      typeInTextarea(textarea, "Используй $agy");
      await flushAll();
      const skillItems = Array.from(
        document.body.querySelectorAll<HTMLButtonElement>(
          '[data-testid="composer-popup-item"][data-item-kind="harness-skill"]',
        ),
      );
      expect(skillItems.length).toBe(1);
      expect(skillItems[0]!.textContent).toContain("$agy-customizations");
      skillItems[0]!.click();
      await flushAll();
      expect(textarea.value).toBe("Используй $agy-customizations ");

      // 3. `+ -> Файл из проекта` supports ArrowDown + Enter keyboard selection.
      typeInTextarea(textarea, "");
      await flushAll();
      const plusBtn = host.querySelector<HTMLButtonElement>('[data-testid="composer-add"]')!;
      expect(plusBtn).not.toBeNull();
      plusBtn.click();
      await flushAll();

      const projectMenuBtn = Array.from(
        document.body.querySelectorAll<HTMLButtonElement>('[data-testid="composer-popup-item"]'),
      ).find((el) => el.textContent?.includes("Файл из проекта"));
      expect(projectMenuBtn).toBeDefined();
      projectMenuBtn!.click();
      await flushAll();

      const searchInput = document.body.querySelector<HTMLInputElement>('[aria-label="Поиск файла в проекте"]');
      expect(searchInput).not.toBeNull();
      await vi.waitFor(() => {
        expect(document.body.querySelectorAll('[data-testid="composer-project-file-item"]').length).toBeGreaterThan(1);
      });
      searchInput!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
      await flushAll();
      searchInput!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();

      expect(textarea.value).toContain("`internal/workspace/files_search.go`");
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });

  it("does not loop infinitely when listHarnessCommands rejects", async () => {
    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockRejectedValue(new Error("rpc failed"));
    const stores = createTestStores({ listHarnessCommands });
    const sess = makeSession({ id: "sess-cat-err", harness: "pi" });
    activateSession(stores, [], sess);
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
      typeInTextarea(textarea, "/");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledTimes(1);
      });
      await new Promise((r) => setTimeout(r, 80));
      expect(listHarnessCommands).toHaveBeenCalledTimes(1);
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });

  it("clears stale @ matches before a new query resolves so Enter never inserts previous files, and matches Codex $skills via $", async () => {
    const searchSessionFiles = vi
      .fn<NonNullable<ZavodApi["searchSessionFiles"]>>()
      .mockImplementation((_nodeId, _sessionId, opts) => {
        if (opts?.q === "totally-new") {
          return new Promise(() => {});
        }
        return Promise.resolve({
          files: [
            {
              projectName: "zavod-next",
              path: "src/diff.go",
              fullPath: "/repos/zavod-next/src/diff.go",
            },
          ],
          truncated: false,
        });
      });

    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockResolvedValue({
        harness: "codex",
        commands: [
          {
            name: "simple-design",
            command: "$simple-design",
            kind: "skill",
            source: "user",
            ownerLabel: "Codex",
            actionHint: "навык",
            description: "Simple software design",
          },
        ],
      });

    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stores = createTestStores({ searchSessionFiles, listHarnessCommands, submitInput });
    const sess = makeSession({ id: "sess-cat-stale", harness: "codex" });
    activateSession(stores, [], sess);
    stores.session.projects = [
      {
        name: "zavod-next",
        canonicalPath: "/repos/zavod-next",
        kind: "repo",
        addedAt: "2026-12-11T00:00:00Z",
      },
    ];
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;

      // 1. Load `@diff` results first.
      typeInTextarea(textarea, "Open @diff");
      await vi.waitFor(() => {
        expect(document.body.querySelector('[data-item-kind="project-file"]')).not.toBeNull();
      });

      // 2. Edit to `@totally-new` and press Enter immediately while search is pending:
      // must NOT insert stale `src/diff.go` and must NOT submit.
      typeInTextarea(textarea, "Open @totally-new");
      await flushAll();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("Open @totally-new");
      expect(submitInput).not.toHaveBeenCalled();

      // 3. Typing `$simple` mid-phrase in Codex matches `$simple-design` and inserts `$simple-design `.
      typeInTextarea(textarea, "Сделай через $simple");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledTimes(1);
      });
      await flushAll();
      const codexSkill = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="harness-skill"]',
      );
      expect(codexSkill).not.toBeNull();
      expect(codexSkill!.textContent).toContain("$simple-design");
      codexSkill!.click();
      await flushAll();
      expect(textarea.value).toBe("Сделай через $simple-design ");

      // 4. Non-matching `$100` does not keep popup open and allows Enter submission.
      typeInTextarea(textarea, "Цена $100");
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledWith(
        "node-local",
        "sess-cat-stale",
        expect.any(String),
        expect.objectContaining({ text: "Цена $100" }),
      );
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });

  it("keeps $skill popup dismissed after keyboard Enter/Tab insertion before punctuation or space so subsequent Enter submits", async () => {
    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockResolvedValue({
        harness: "agy",
        commands: [
          {
            name: "simple-design",
            command: "/simple-design",
            kind: "skill",
            source: "user",
            ownerLabel: "AGY",
            actionHint: "навык",
            description: "Simple software design",
          },
        ],
      });
    const submitInput = vi.fn<ZavodApi["submitInput"]>(async (_n, _s, commandId, body) => ({
      commandId,
      mode: body.mode,
      accepted: true,
      replayed: false,
      deliveryState: "delivered",
    }));
    const stores = createTestStores({ listHarnessCommands, submitInput });
    const sess = makeSession({ id: "sess-cat-kbd", harness: "agy" });
    activateSession(stores, [], sess);
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;

      // Insert `$simple-design` before a comma using Enter, then release Enter (keyup).
      typeInTextarea(textarea, "Проверь по $sim, пожалуйста", 15);
      await vi.waitFor(() => {
        expect(
          document.body.querySelector('[data-testid="composer-popup-item"][data-item-kind="harness-skill"]'),
        ).not.toBeNull();
      });
      await flushAll();

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("Проверь по $simple-design, пожалуйста");
      expect(submitInput).not.toHaveBeenCalled();

      // Releasing Enter must NOT re-open the popup on the newly inserted `$simple-design` token.
      textarea.setSelectionRange(25, 25);
      textarea.dispatchEvent(new KeyboardEvent("keyup", { key: "Enter", bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      // Editing the token re-enables suggestions, and Tab before an existing space also stays dismissed.
      typeInTextarea(textarea, "Проверь $sim потом", 12);
      await flushAll();
      expect(
        document.body.querySelector('[data-testid="composer-popup-item"][data-item-kind="harness-skill"]'),
      ).not.toBeNull();

      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", bubbles: true, cancelable: true }));
      await flushAll();
      expect(textarea.value).toBe("Проверь $simple-design потом");
      textarea.setSelectionRange(22, 22);
      textarea.dispatchEvent(new KeyboardEvent("keyup", { key: "Tab", bubbles: true }));
      await flushAll();
      expect(document.body.querySelector('[data-testid="composer-suggestion-popup"]')).toBeNull();

      // Pressing Enter now submits the message instead of looping on the popup.
      textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
      await flushAll();
      expect(submitInput).toHaveBeenCalledWith(
        "node-local",
        "sess-cat-kbd",
        expect.any(String),
        expect.objectContaining({ text: "Проверь $simple-design потом" }),
      );
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });

  it("deduplicates concurrent listHarnessCommands calls when reopening / while loading", async () => {
    let resolveCatalog: ((value: { harness: string; commands: [] }) => void) | null = null;
    const listHarnessCommands = vi
      .fn<NonNullable<ZavodApi["listHarnessCommands"]>>()
      .mockImplementation(
        () =>
          new Promise((resolve) => {
            resolveCatalog = resolve;
          }),
      );
    const stores = createTestStores({ listHarnessCommands });
    const sess = makeSession({ id: "sess-cat-dedup", harness: "pi" });
    activateSession(stores, [], sess);
    const nodeList = Object.values(stores.shell.nodes);

    const comp = mount(Composer, {
      target: host,
      props: {
        mode: "session",
        nodeId: "node-local",
        session: sess,
        sessionStore: stores.session,
        composer: stores.composer,
        firstSend: stores.firstSend,
        preferences: stores.preferences,
        nodes: nodeList,
        capabilities: nodeList[0]?.capabilities[0],
        wsConnected: true,
        onOpenPeers: () => {},
      },
    });

    try {
      await flushAll();
      const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
      typeInTextarea(textarea, "/");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledTimes(1);
      });
      // Close and reopen `/` while the first request is still in-flight.
      typeInTextarea(textarea, "");
      await flushAll();
      typeInTextarea(textarea, "/");
      await flushAll();
      expect(listHarnessCommands).toHaveBeenCalledTimes(1);

      resolveCatalog!({ harness: "pi", commands: [] });
      await flushAll();
      expect(listHarnessCommands).toHaveBeenCalledTimes(1);
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });
});
