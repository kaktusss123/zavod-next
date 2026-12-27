// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo, type Schemas } from "../../gen/client.js";
import { ApiError, createZavodApi, type AtlassianApi } from "../../lib/api.js";
import { findSettingsMatches } from "../../lib/settingsCatalog.js";
import { PreferencesStore } from "../../stores/preferences.svelte.js";
import SettingsModal from "../settings/SettingsModal.svelte";
import AtlassianSection from "../sidebar/AtlassianSection.svelte";

const configured: Schemas["AtlassianStatus"] = {
  connections: [{
    product: "jira", edition: "cloud", account: "Test reader",
    baseUrl: "https://team.atlassian.net", email: "user@example.org",
    cloudId: "site-id", scope: ["TEAM"], accessMode: "read_only",
  }],
};

async function settle() {
  flushSync();
  await tick();
  await Promise.resolve();
  flushSync();
}

function field(selector: string) {
  const input = document.querySelector<HTMLInputElement>(selector);
  if (!input) throw new Error("Missing field: " + selector);
  return input;
}

function fill(selector: string, value: string) {
  const input = field(selector);
  input.value = value;
  input.dispatchEvent(new Event("input", { bubbles: true }));
  flushSync();
}

function click(name: string) {
  const btn = [...document.querySelectorAll("button")].find(b => b.textContent.trim() === name);
  if (!btn) throw new Error("Missing button: " + name);
  btn.click();
  flushSync();
}

let cleanup: (() => Promise<void>) | undefined;
async function setup(api: Omit<AtlassianApi, "lookupJiraIssues">) {
  const component = mount(AtlassianSection, {
    target: document.body,
    props: { api: { ...api, lookupJiraIssues: vi.fn() }, nodeId: "work", remote: true, online: true, highlighted: false },
  });
  cleanup = () => unmount(component);
  await settle();
}
afterEach(async () => {
  await cleanup?.();
  cleanup = undefined;
  document.body.replaceChildren();
});

describe("Atlassian connections", () => {
  it("links directly to Jira Data Center tokens once the site URL is known", async () => {
    await setup({ status: async () => ({ connections: [] }), connect: vi.fn(), disconnect: vi.fn() });
    click("Подключить");
    const tokenLink = () => document.querySelector<HTMLAnchorElement>("form a.atlHelpLink")!;
    expect(tokenLink().href).toBe("https://id.atlassian.com/manage-profile/security/api-tokens");

    field('input[type="radio"][value="datacenter"]').click();
    await settle();
    expect(tokenLink().textContent).toContain("Как создать токен");
    fill("#atl-url-jira", "https://tools.example.org/jira/");
    expect(tokenLink().href).toBe(
      "https://tools.example.org/jira/secure/ViewProfile.jspa?selectedTab=com.atlassian.pats.pats-plugin:jira-user-personal-access-tokens",
    );
    expect(tokenLink().textContent).toContain("Управление токенами на tools.example.org");
  });

  it("sends credentials only on explicit connect, preserves token on failure, and clears it on success", async () => {
    const connect = vi.fn().mockRejectedValueOnce(new Error("server rejected the credentials"))
      .mockResolvedValueOnce(configured);
    const disconnect = vi.fn().mockResolvedValue({ connections: [] });
    await setup({ status: async () => ({ connections: [] }), connect, disconnect });
    click("Подключить");
    expect(document.body.textContent).toContain("Hub");
    fill('input[type="url"]', "https://team.atlassian.net");
    fill('input[type="email"]', "user@example.org");
    click("Ограниченный токен (Cloud ID)");
    fill('input[placeholder="Необязательно"]', "site-id");
    fill('input[type="password"]', "fixture-value");
    fill('input[aria-label="Ключи проектов Jira"]', "TEAM");
    expect(connect).not.toHaveBeenCalled();
    click("Проверить и сохранить");
    await settle();
    expect(connect).toHaveBeenCalledWith("work", "jira", {
      edition: "cloud", baseUrl: "https://team.atlassian.net", token: "fixture-value",
      scope: ["TEAM"], email: "user@example.org", cloudId: "site-id", accessMode: "read_only",
    });
    expect(field('input[type="password"]').value).toBe("fixture-value");
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Не удалось войти");
    fill('input[type="password"]', "fixture-next");
    click("Проверить и сохранить");
    await settle();
    expect(document.body.textContent).toContain("Test reader");
    expect(document.querySelector('input[type="password"]')).toBeNull();
    click("Изменить");
    expect(field('input[type="password"]').value).toBe("");
    expect(field('input[placeholder="Необязательно"]').value).toBe("site-id");
    click("Отмена");
    click("Отключить");
    expect(disconnect).not.toHaveBeenCalled();
    click("Удалить токен");
    await settle();
    expect(disconnect).toHaveBeenCalledWith("work", "jira");
    expect(document.body.textContent).not.toContain("Test reader");
  });

  it("surfaces HTTP 301 redirect target, keeps token in field, and retries with the redirected URL in one click", async () => {
    const connect = vi.fn()
      .mockRejectedValueOnce(new ApiError(400, "bad_request", "bad request: server redirected (HTTP 301) to https://jira.example.org"))
      .mockResolvedValueOnce({
        connections: [{
          product: "jira",
          edition: "datacenter",
          baseUrl: "https://jira.example.org",
          scope: ["*"],
          account: "Reader",
          email: "",
          cloudId: "",
        }],
      });
    const onConnectionChanged = vi.fn();
    const component = mount(AtlassianSection, {
      target: document.body,
      props: {
        api: { status: async () => ({ connections: [] }), connect, disconnect: vi.fn(), lookupJiraIssues: vi.fn() },
        nodeId: "work", remote: true, online: true, highlighted: true, loginRequested: true,
        onConnectionChanged,
      },
    });
    cleanup = () => unmount(component);
    await settle();

    // loginRequested auto-expands the Jira form immediately without an extra click.
    expect(document.querySelector("form")).not.toBeNull();
    field('input[type="radio"][value="datacenter"]').click();
    await settle();
    fill('input[type="url"]', "https://old-jira.example.org");
    fill('input[type="password"]', "pat-secret-1");
    click("Проверить и сохранить");
    await settle();

    // Token stays intact and the 301 diagnostic offers a one-click apply + retry button.
    expect(field('input[type="password"]').value).toBe("pat-secret-1");
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("HTTP 301");
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("https://jira.example.org");

    const applyBtn = document.querySelector<HTMLButtonElement>('[data-testid="atlassian-apply-redirect"]')!;
    expect(applyBtn).not.toBeNull();
    applyBtn.click();
    await settle();

    expect(connect).toHaveBeenNthCalledWith(2, "work", "jira", {
      edition: "datacenter",
      baseUrl: "https://jira.example.org",
      scope: ["*"],
      accessMode: "read_only",
      token: "pat-secret-1",
    });
    expect(onConnectionChanged).toHaveBeenCalledWith("work", "jira", true);
  });

  it("updates scope on an existing connection without re-entering the token and requires a token when target changes", async () => {
    const updated: Schemas["AtlassianStatus"] = {
      connections: [{ ...configured.connections[0]!, scope: ["TEAM", "DOCS"] }],
    };
    const connect = vi.fn().mockResolvedValue(updated);
    await setup({ status: async () => configured, connect, disconnect: vi.fn() });
    click("Изменить");
    fill('input[aria-label="Ключи проектов Jira"]', "TEAM, DOCS");
    click("Сохранить");
    await settle();
    expect(connect).toHaveBeenCalledWith("work", "jira", {
      edition: "cloud", baseUrl: "https://team.atlassian.net",
      scope: ["TEAM", "DOCS"], email: "user@example.org", cloudId: "site-id", accessMode: "read_only",
    });
    expect(document.body.textContent).toContain("DOCS");

    // Switching Jira accessMode to read_write also reuses the stored token and displays the write badge.
    const writeUpdated: Schemas["AtlassianStatus"] = {
      connections: [{ ...configured.connections[0]!, scope: ["TEAM", "DOCS"], accessMode: "read_write" }],
    };
    connect.mockResolvedValueOnce(writeUpdated);
    click("Изменить");
    field('input[type="radio"][value="read_write"]').click();
    await settle();
    expect(document.body.textContent).toContain("write:jira-work");
    click("Сохранить");
    await settle();
    expect(connect).toHaveBeenLastCalledWith("work", "jira", {
      edition: "cloud", baseUrl: "https://team.atlassian.net",
      scope: ["TEAM", "DOCS"], email: "user@example.org", cloudId: "site-id", accessMode: "read_write",
    });
    expect(document.body.textContent).toContain("Чтение и запись");

    // Changing the site URL forces token re-entry before submit is enabled.
    click("Изменить");
    fill('input[type="url"]', "https://other.atlassian.net");
    const submit = document.querySelector<HTMLButtonElement>('button[type="submit"]')!;
    expect(submit.textContent?.trim()).toBe("Проверить и сохранить");
    expect(submit.disabled).toBe(true);
    expect(document.body.textContent).toContain("Введите токен");
  });

  it.each(["jira", "confluence"])("treats an empty %s scope field as all accessible without a toggle or duplicate chips", async product => {
    const status = async () => product === "jira" ? { connections: [] } : configured;
    const connect = vi.fn().mockResolvedValue(configured);
    await setup({ status, connect, disconnect: vi.fn() });
    click("Подключить");
    // No scope mode radio toggle and no duplicate chip strip under the scope input.
    expect(document.querySelector('input[type="radio"][value="all"]')).toBeNull();
    expect(document.querySelector('[aria-label="Выбранные ключи"]')).toBeNull();
    const keysSelector = product === "jira"
      ? 'input[aria-label="Ключи проектов Jira"]'
      : 'input[aria-label="Ключи пространств Confluence"]';
    const keys = field(keysSelector);
    expect(keys.required).toBe(false);
    expect(document.body.textContent).toContain("Пусто — агент получит доступ ко всем");
    fill('input[type="url"]', "https://team.atlassian.net");
    fill('input[type="email"]', "user@example.org");
    fill('input[type="password"]', "fixture-token");
    click("Проверить и сохранить");
    await settle();
    expect(connect).toHaveBeenCalledWith("work", product, {
      edition: "cloud",
      baseUrl: "https://team.atlassian.net",
      email: "user@example.org",
      cloudId: "",
      scope: ["*"],
      ...(product === "jira" ? { accessMode: "read_only" } : {}),
      token: "fixture-token",
    });
    if (product === "confluence") {
      expect(document.querySelector('input[type="radio"][value="read_write"]')).toBeNull();
    }
  });

  it("preserves reauth state and open edit draft across read-only status refresh and tolerates duplicate scope keys", async () => {
    const dupScope: Schemas["AtlassianStatus"] = {
      connections: [{ ...configured.connections[0]!, scope: ["TEAM", "TEAM"] }],
    };
    const status = vi.fn().mockResolvedValue(dupScope);
    const component = mount(AtlassianSection, {
      target: document.body,
      props: {
        api: { status, connect: vi.fn(), disconnect: vi.fn(), lookupJiraIssues: vi.fn() },
        nodeId: "work", remote: true, online: true, highlighted: true, loginRequested: true,
      },
    });
    cleanup = () => unmount(component);
    await settle();
    // loginRequested auto-expands the Jira form with the reauth warning already visible.
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("актуальный токен");
    fill('input[aria-label="Ключи проектов Jira"]', "TEAM, NEW");
    field('[data-testid="atlassian-refresh-btn"]').click();
    await settle();
    // Refresh must neither wipe the active form draft nor clear reauth token requirement.
    expect(field('input[aria-label="Ключи проектов Jira"]').value).toBe("TEAM, NEW");
    expect(field('input[type="password"]').required).toBe(true);
    // Token label must remain separate from the external help link.
    const tokenInput = field('input[type="password"]');
    const tokenLabel = document.querySelector(`label[for="${tokenInput.id}"]`);
    expect(tokenLabel?.textContent?.trim()).toBe("API-токен");
    expect(tokenLabel?.querySelector("a")).toBeNull();
  });

  it("discards Cloud credentials when switching Confluence to Data Center and allows empty scope as wildcard", async () => {
    const connect = vi.fn().mockResolvedValue(configured);
    await setup({ status: async () => configured, connect, disconnect: vi.fn() });
    click("Подключить");
    fill('input[type="email"]', "person@example.org");
    fill('input[type="password"]', "cloud-fixture");
    field('input[type="radio"][value="datacenter"]').click();
    await settle();
    expect(document.querySelector('input[type="email"]')).toBeNull();
    expect(field('input[type="password"]').value).toBe("");
    fill('input[type="url"]', "https://team.example.org/docs");
    fill('input[type="password"]', "dc-fixture");
    fill('input[aria-label="Ключи пространств Confluence"]', "BAD KEY!");
    click("Проверить и сохранить");
    expect(connect).not.toHaveBeenCalled();
    fill('input[aria-label="Ключи пространств Confluence"]', "");
    click("Проверить и сохранить");
    await settle();
    expect(connect).toHaveBeenCalledWith("work", "confluence", {
      baseUrl: "https://team.example.org/docs", edition: "datacenter", scope: ["*"], token: "dc-fixture",
    });
  });

  it.each([
    new ApiError(404, "not_found", "not found"),
    new ApiError(400, "bad_request", 'unknown peer method "atlassian_settings"'),
  ])("explains a missing settings API and recovers after upgrade (%s)", async (reason) => {
    const status = vi.fn().mockRejectedValueOnce(reason).mockResolvedValueOnce(configured);
    await setup({ status, connect: vi.fn(), disconnect: vi.fn() });
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("версию Завода");
    expect(document.querySelector("form")).toBeNull();
    click("Обновить статус");
    await settle();
    expect(document.body.textContent).toContain("Test reader");
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });

  it("can remove a broken connection without losing access to the other product", async () => {
    const disconnect = vi.fn().mockResolvedValue(configured);
    await setup({ status: async () => ({ ...configured, unavailable: ["confluence"] }), connect: vi.fn(), disconnect });
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Не удалось прочитать");
    expect(document.body.textContent).toContain("Test reader");
    click("Подключить заново");
    expect(field('input[type="password"]').value).toBe("");
    click("Отмена");
    const buttons = document.querySelectorAll<HTMLButtonElement>('section[aria-label="Confluence"] button');
    Array.from(buttons).find(b => b.textContent.trim() === "Отключить")!.click();
    await settle();
    click("Удалить токен");
    await settle();
    expect(disconnect).toHaveBeenCalledWith("work", "confluence");
    expect(document.querySelector('[role="alert"]')).toBeNull();
    expect(document.body.textContent).toContain("Test reader");
  });

  it("ignores a late status from the previous node and drops a draft when switching back", async () => {
    const prefs = new PreferencesStore({ storage: { getItem: () => null, setItem: () => {} } });
    const home: NodeInfo = { nodeId: "home", name: "home", role: "local", state: "online", capabilities: [] };
    const work: NodeInfo = { ...home, nodeId: "work", name: "work", role: "node" };
    let reply!: (status: Schemas["AtlassianStatus"]) => void;
    const pending = new Promise<Schemas["AtlassianStatus"]>(resolve => { reply = resolve; });
    const status = vi.fn((id: string) => id === "home" ? pending : Promise.resolve({ connections: [] }));
    const connect = vi.fn();
    const component = mount(SettingsModal, {
      target: document.body,
      props: {
        open: true, preferences: prefs, initialSectionId: "nodes", initialFieldId: "nodes.atlassian", activeNode: home, nodes: [home, work],
        atlassian: { status, connect, disconnect: vi.fn(), lookupJiraIssues: vi.fn() }, onClose: vi.fn(),
      },
    });
    cleanup = async () => { await unmount(component); prefs.destroy(); };
    await settle();
    expect(status).toHaveBeenCalledWith("home");
    field('[data-testid="settings-node-scope-work"]').click();
    await settle();
    expect(status).toHaveBeenCalledWith("work");
    click("Подключить");
    fill('[data-setting-field="nodes.atlassian"] input[type="password"]', "work-draft");
    reply(configured);
    await settle();
    expect(document.body.textContent).not.toContain("Test reader");
    expect(field('[data-setting-field="nodes.atlassian"] input[type="password"]').value).toBe("work-draft");
    field('[data-testid="settings-node-scope-home"]').click();
    await settle();
    expect(document.body.textContent).toContain("Test reader");
    expect(document.querySelector('[data-setting-field="nodes.atlassian"] input[type="password"]')).toBeNull();
    expect(connect).not.toHaveBeenCalled();
  });

  it("routes all settings requests to the selected node and keeps secrets out of URLs", async () => {
    const calls: string[] = [];
    const mockFetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const req = new Request(input, init);
      calls.push(req.method + " " + req.url);
      if (req.method === "PUT") expect((await req.json()).token).toBe("test-token");
      return Response.json(configured);
    });
    const api = createZavodApi(createApiClient({ baseUrl: "https://hub.test", fetch: mockFetch })).atlassian!;
    await api.status("work");
    await api.connect("work", "jira", { baseUrl: "https://jira.test", edition: "datacenter", scope: ["TEAM"], token: "test-token" });
    await api.lookupJiraIssues("work", { site: "https://jira.test", cloudId: "", query: "TEAM-42" });
    await api.disconnect("work", "jira");
    expect(calls).toEqual([
      "GET https://hub.test/api/nodes/work/atlassian",
      "PUT https://hub.test/api/nodes/work/atlassian/jira",
      "POST https://hub.test/api/nodes/work/atlassian/jira/issues",
      "DELETE https://hub.test/api/nodes/work/atlassian/jira",
    ]);
    for (const term of ["Jira", "Confluence", "Atlassian"]) {
      expect(findSettingsMatches(term, false).some(m => m.id === "nodes.atlassian")).toBe(true);
    }
  });
});
