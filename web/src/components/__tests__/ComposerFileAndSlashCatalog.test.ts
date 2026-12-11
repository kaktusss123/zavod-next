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

  it("autocompletes project files on @ trigger and inserts backtick path, and loads live harness / commands & skills", async () => {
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

      // 2. Type `/skill` at start -> loads live harness commands & skills and shows badge.
      typeInTextarea(textarea, "/skill");
      await vi.waitFor(() => {
        expect(listHarnessCommands).toHaveBeenCalledWith("node-local", {
          harness: "pi",
          sessionId: "sess-cat",
        });
      });
      await flushAll();

      const skillOption = document.body.querySelector<HTMLButtonElement>(
        '[data-testid="composer-popup-item"][data-item-kind="harness-command"]',
      );
      expect(skillOption).not.toBeNull();
      expect(skillOption!.textContent).toContain("/skill:simple-design");
      expect(skillOption!.textContent).toContain("Pi · раскроет навык");

      skillOption!.click();
      await flushAll();
      expect(textarea.value).toBe("/skill:simple-design ");
    } finally {
      unmount(comp);
      stores.destroy();
    }
  });
});
