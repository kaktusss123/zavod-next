import { mount, unmount } from "svelte";
import { describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { SessionSummary, StreamEvent } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import type { ChangeRequest } from "../../lib/crq.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

const pr: ChangeRequest = {
  provider: "github", host: "github.com", repoPath: "org/repo", number: 42,
  url: "https://github.com/org/repo/pull/42",
  source: "branch", state: "open", ciState: "passed", updatedAt: "2026-12-11T10:05:00Z",
};

function render(overrides: Partial<ZavodApi> = {}, events: StreamEvent[] = []) {
  window.history.replaceState(null, "", "/");
  const stores = createTestStores(overrides);
  activateSession(stores, events);
  const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
  layout.openRight();
  const host = document.createElement("div");
  document.body.appendChild(host);
  const app = mount(App, { target: host, props: { stores, layout, autoStart: false } });
  return {
    stores,
    summary: stores.shell.getSessionSummary("node-local", "sess-1")!,
    updateSummary(item: SessionSummary) {
      stores.shell.handleFrame({
        type: "shell.snapshot", nodeId: "node-local", nodeEpoch: "epoch-1", seq: 2, items: [item],
      });
    },
    async destroy() {
      await unmount(app);
      stores.destroy();
      host.remove();
    },
  };
}

const button = (label: string) => document.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;
const submit = () => document.querySelector<HTMLButtonElement>('[role="dialog"] button[type="submit"]')!.click();
const sidebar = () => document.querySelector('[data-testid="session-crq-btn-node-local-sess-1"]');
const openLink = async (url: string) => {
  // Manual PR/MR button is no longer shown inside Projects card; open via Command Palette.
  expect(document.querySelector('[data-testid="workspace-crq-link-btn"]')).toBeNull();
  window.dispatchEvent(
    new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true, cancelable: true }),
  );
  await flushAll();
  const cmd = document.querySelector<HTMLButtonElement>(
    '[data-palette-command="link_change_request"] button[role="option"]',
  )!;
  expect(cmd).not.toBeNull();
  cmd.click();
  await flushAll();
  const input = document.querySelector<HTMLInputElement>('[role="dialog"] input[type="url"]')!;
  input.value = url;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  await flushAll();
  return input;
};

describe("session change request links", () => {
  it.each([
    ["manual_clean", "text-status-running", "ошибок нет"],
    ["manual_warning", "text-status-warning", "есть ошибки"],
    ["manual", "text-text-secondary", "результаты проверок недоступны"],
  ] as const)("shows a static gear for %s in the sidebar and pipeline link", async (ciManualState, color, detail) => {
    const view = render();
    try {
      await flushAll();
      const ciUrl = "https://git.example/org/repo/-/pipelines/42";
      view.updateSummary({ ...view.summary, changeRequests: [{
        ...pr, provider: "gitlab", host: "git.example", ciState: "pending", ciManualState, ciUrl,
      }] });
      await flushAll();
      const link = document.querySelector('a.zavod-crq-ci-link');
      expect(link?.getAttribute("href")).toBe(ciUrl);
      for (const target of [sidebar(), link]) {
        expect(target?.getAttribute("aria-label")).toContain("Ожидает ручного запуска · " + detail);
        const gear = target?.querySelector('[data-icon="settings"]');
        expect(gear?.closest("." + color)).toBeTruthy();
        expect(gear?.closest(".animate-spin")).toBeNull();
      }
    } finally {
      await view.destroy();
    }
  });

  it("anchors unlink confirmation to its button and keeps cancellation local", async () => {
    const setSessionChangeRequestLink = vi.fn().mockRejectedValueOnce(new Error("Нет доступа"))
      .mockResolvedValueOnce({ changeRequests: [] });
    const view = render({ setSessionChangeRequestLink });
    try {
      await flushAll();
      view.updateSummary({ ...view.summary, changeRequests: [pr] });
      await flushAll();
      const trigger = button("Отвязать org/repo #42 от сессии");
      trigger.click();
      await flushAll();
      const panel = document.getElementById(trigger.getAttribute("aria-controls")!)!;
      expect(panel.matches('[data-popover-content][role="dialog"]')).toBe(true);
      expect(document.querySelector("[data-dialog-overlay]")).toBeNull();
      expect(panel.textContent).toContain("Сам запрос останется без изменений");
      panel.querySelector<HTMLButtonElement>('button[type="button"]')!.click();
      await flushAll();
      expect(trigger.getAttribute("aria-expanded")).toBe("false");
      expect(setSessionChangeRequestLink).not.toHaveBeenCalled();

      trigger.click();
      await flushAll();
      submit();
      await flushAll();
      expect(document.querySelector('[data-popover-content] [role="alert"]')?.textContent).toBe("Нет доступа");
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenCalledTimes(2);
      expect(trigger.isConnected).toBe(false);
    } finally {
      await view.destroy();
    }
  });

  it("ignores a delayed unlink after another request was unlinked", async () => {
    let resolve!: (value: { changeRequests: ChangeRequest[] }) => void;
    const setSessionChangeRequestLink = vi.fn()
      .mockImplementationOnce(() => new Promise((done) => { resolve = done; }))
      .mockResolvedValueOnce({ changeRequests: [] });
    const view = render({ setSessionChangeRequestLink });
    try {
      await flushAll();
      const other = { ...pr, number: 43, url: pr.url.replace("42", "43") };
      view.updateSummary({ ...view.summary, changeRequests: [pr, other] });
      await flushAll();
      button("Отвязать org/repo #42 от сессии").click();
      await flushAll();
      submit();
      await flushAll();
      document.querySelector<HTMLButtonElement>('[data-popover-content] button[type="button"]')!.click();
      await flushAll();
      button("Отвязать org/repo #43 от сессии").click();
      await flushAll();
      submit();
      await flushAll();
      resolve({ changeRequests: [other] });
      await flushAll();
      expect(sidebar()).toBeNull();
    } finally {
      await view.destroy();
    }
  });

  it("unlinks the stored identity even if the navigation URL was redirected or normalized", async () => {
    const setSessionChangeRequestLink = vi.fn().mockResolvedValue({ changeRequests: [] });
    const view = render({ setSessionChangeRequestLink });
    try {
      await flushAll();
      const old = { ...pr, host: "github.com:443", repoPath: "old/repo" };
      view.updateSummary({ ...view.summary, changeRequests: [old] });
      await flushAll();
      button("Отвязать old/repo #42 от сессии").click();
      await flushAll();
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenCalledWith("node-local", "sess-1", {
        url: "https://" + old.host + "/" + old.repoPath + "/pull/" + old.number, linked: false,
      });
    } finally {
      await view.destroy();
    }
  });

  it("links from an empty workspace, then confirms unlink and updates both lists without waiting for a socket frame", async () => {
    const setSessionChangeRequestLink = vi.fn()
      .mockResolvedValueOnce({ changeRequests: [{ ...pr, source: "manual" }] })
      .mockResolvedValueOnce({ changeRequests: [] });
    const view = render({ setSessionChangeRequestLink });
    try {
      await flushAll();
      await openLink(pr.url);
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenCalledWith("node-local", "sess-1", { url: pr.url, linked: true });
      expect(document.querySelector('[data-testid="workspace-unmatched-crqs"]')?.textContent).toContain("#42");
      expect(sidebar()).not.toBeNull();
      const unlink = button("Отвязать org/repo #42 от сессии");
      expect(document.getElementById(unlink.getAttribute("aria-describedby")!)?.textContent).toContain("Связано вручную");
      unlink.click();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenCalledTimes(1);
      expect(document.querySelector('[role="dialog"]')?.textContent).toContain("org/repo #42");
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenLastCalledWith("node-local", "sess-1", { url: pr.url, linked: false });
      expect(document.querySelector('[data-testid="workspace-unmatched-crqs"]')).toBeNull();
      expect(sidebar()).toBeNull();
    } finally {
      await view.destroy();
    }
  });

  it("keeps failed input for retry and ignores a late response for the same session ID on another node", async () => {
    let resolve!: (value: { changeRequests: ChangeRequest[] }) => void;
    const setSessionChangeRequestLink = vi.fn()
      .mockRejectedValueOnce(new Error("Нет доступа"))
      .mockImplementationOnce(() => new Promise((done) => { resolve = done; }));
    const view = render({ setSessionChangeRequestLink });
    try {
      await flushAll();
      const input = await openLink("javascript:alert(1)");
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).not.toHaveBeenCalled();
      expect(document.querySelector('[role="dialog"] [role="alert"]')).not.toBeNull();
      view.stores.ws.status = "reconnecting";
      input.value = pr.url;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
      expect(document.querySelector<HTMLButtonElement>('[role="dialog"] button[type="submit"]')?.disabled).toBe(true);
      view.stores.ws.status = "connected";
      await flushAll();
      submit();
      await flushAll();
      expect(input.value).toBe(pr.url);
      expect(document.querySelector('[role="dialog"] [role="alert"]')?.textContent).toBe("Нет доступа");
      submit();
      await flushAll();
      expect(input.disabled).toBe(true);
      view.stores.session.open("node-other", "sess-1");
      await flushAll();
      resolve({ changeRequests: [pr] });
      await flushAll();
      expect(document.querySelector('[role="dialog"] input[type="url"]')).toBeNull();
      expect(sidebar()).toBeNull();
    } finally {
      await view.destroy();
    }
  });

  it("confirms both project and worktree links and lets a newer socket frame win over a delayed unlink", async () => {
    let resolve!: (value: { changeRequests: ChangeRequest[] }) => void;
    const setSessionChangeRequestLink = vi.fn(() => new Promise<{ changeRequests: ChangeRequest[] }>((done) => { resolve = done; }));
    const project = { name: "repo", kind: "repo" as const, canonicalPath: "/tmp/repo", addedAt: pr.updatedAt };
    const status = { dirty: false, stagedCount: 0, unstagedCount: 0, untrackedCount: 0 };
    const primary = { ...pr, projectName: "repo", branch: "fix/main" };
    const other = { ...pr, projectName: "repo", branch: "fix/work", number: 43, url: pr.url.replace("42", "43") };
    const view = render({
      inspectWorkspace: async () => ({
        sessionDir: "/tmp/session", sandboxRestartRequired: false,
        projects: [{
          project, ...status, branch: primary.branch,
          worktrees: [{ name: "wt", path: "/tmp/wt", ...status, branch: other.branch }],
        }],
        changeRequests: [primary, other],
      }),
      setSessionChangeRequestLink,
    });
    try {
      view.updateSummary({ ...view.summary, changeRequests: [primary, other] });
      await flushAll();
      const projectLink = button("Отвязать org/repo #42 от сессии");
      const worktreeLink = button("Отвязать org/repo #43 от сессии");
      expect(projectLink.closest('[data-testid="workspace-project-crqs-repo"]')).not.toBeNull();
      expect(worktreeLink.closest('[data-testid="workspace-worktree-crqs-wt"]')).not.toBeNull();
      worktreeLink.click();
      await flushAll();
      submit();
      expect(setSessionChangeRequestLink).toHaveBeenCalledWith("node-local", "sess-1", { url: other.url, linked: false });
      view.updateSummary({ ...view.summary, changeRequests: [{ ...primary, state: "merged", updatedAt: "2026-12-11T10:10:00Z" }] });
      await flushAll();
      resolve({ changeRequests: [primary] });
      await flushAll();
      expect(button("Отвязать org/repo #43 от сессии")).toBeNull();
      expect(document.querySelector('#zavod-details [aria-label*="org/repo #42 · Слит"]')).not.toBeNull();
    } finally {
      await view.destroy();
    }
  });

  it("does not render message PR/MR link buttons and strips URL parameters when linking via Command Palette", async () => {
    const mr = "https://gitlab.com/dev/tools/repo/-/merge_requests/8";
    const setSessionChangeRequestLink = vi.fn().mockResolvedValue({ changeRequests: [pr] });
    const event = (seq: number, role: "user" | "assistant", text: string): StreamEvent => ({
      seq, sessionId: "sess-1", streamId: "stream-root", turnId: "turn-1", createdAt: pr.updatedAt,
      payload: { kind: "message", role, text },
    });
    // A zero-height jsdom viewport leaves all virtualized message rows unmounted.
    const height = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(640);
    const view = render({ setSessionChangeRequestLink }, [
      event(1, "user", `Compare ${mr}.`),
      event(2, "assistant", `[First](${mr}) [PR](${pr.url}/files?tab=1#diff) ${mr} [Other](javascript:alert(1))`),
      { ...event(3, "assistant", ""), payload: { kind: "turn", status: "completed" } },
    ]);
    try {
      await flushAll();
      expect(document.querySelectorAll("[data-message-id]").length).toBeGreaterThanOrEqual(2);
      expect(document.querySelectorAll('[data-testid="message-crq-link-btn"]')).toHaveLength(0);
      const anchor = document.querySelector<HTMLAnchorElement>(`.markdown-body a[href^="${pr.url}"]`);
      expect(anchor?.getAttribute("href")).toBe(`${pr.url}/files?tab=1#diff`);
      expect(anchor?.target).toBe("_blank");
      expect(anchor?.rel).toBe("noopener noreferrer");
      await openLink(`${pr.url}/files?tab=1#diff`);
      submit();
      await flushAll();
      expect(setSessionChangeRequestLink).toHaveBeenCalledWith("node-local", "sess-1", { url: pr.url, linked: true });
    } finally {
      await view.destroy();
      height.mockRestore();
    }
  });

  it("uses workspace data until a summary arrives and clears the last link when the new summary omits the array", async () => {
    const view = render({
      inspectWorkspace: async () => ({
        sessionDir: "/tmp/session", projects: [], sandboxRestartRequired: false, changeRequests: [pr],
      }),
    });
    try {
      view.stores.shell.sessionsByNode = {};
      await flushAll();
      const badge = () => document.querySelector('#zavod-details [data-testid="crq-badge-github-42"]');
      expect(badge()).not.toBeNull();
      view.updateSummary(view.summary);
      await flushAll();
      expect(badge()).toBeNull();
    } finally {
      await view.destroy();
    }
  });
});
