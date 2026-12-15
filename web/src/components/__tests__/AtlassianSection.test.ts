// @vitest-environment jsdom
import { flushSync, mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo, type Schemas } from "../../gen/client.js";
import { ApiError, createZavodApi, type AtlassianApi } from "../../lib/api.js";
import { findSettingsMatches } from "../../lib/settingsCatalog.js";
import { PreferencesStore } from "../../stores/preferences.svelte.js";
import SettingsModal from "../sidebar/SettingsModal.svelte";
import AtlassianSection from "../sidebar/AtlassianSection.svelte";

const configured: Schemas["AtlassianStatus"] = {
  connections: [{
    product: "jira", edition: "cloud", account: "Test reader",
    baseUrl: "https://team.atlassian.net", email: "user@example.org",
    cloudId: "site-id", scope: ["TEAM"],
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
  it("sends credentials only on explicit connect and clears them after a failed verification", async () => {
    const connect = vi.fn().mockRejectedValueOnce(new Error("server rejected the credentials"))
      .mockResolvedValueOnce(configured);
    const disconnect = vi.fn().mockResolvedValue({ connections: [] });
    await setup({ status: async () => ({ connections: [] }), connect, disconnect });
    click("Подключить");
    expect(document.body.textContent).toContain("Hub");
    fill('input[type="url"]', "https://team.atlassian.net");
    fill('input[type="email"]', "user@example.org");
    fill('input[placeholder="Необязательно"]', "site-id");
    fill('input[type="password"]', "fixture-value");
    fill('input[placeholder="TEAM, DOCS"]', "TEAM");
    expect(connect).not.toHaveBeenCalled();
    click("Проверить и сохранить");
    await settle();
    expect(connect).toHaveBeenCalledWith("work", "jira", {
      edition: "cloud", baseUrl: "https://team.atlassian.net", token: "fixture-value",
      scope: ["TEAM"], email: "user@example.org", cloudId: "site-id",
    });
    expect(field('input[type="password"]').value).toBe("");
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Не удалось войти");
    fill('input[type="password"]', "fixture-next");
    click("Проверить и сохранить");
    await settle();
    expect(document.body.textContent).toContain("Test reader");
    expect(document.querySelector('input[type="password"]')).toBeNull();
    click("Изменить");
    expect(field('input[type="password"]').value).toBe("");
    click("Отмена");
    click("Отключить");
    expect(disconnect).not.toHaveBeenCalled();
    click("Удалить токен");
    await settle();
    expect(disconnect).toHaveBeenCalledWith("work", "jira");
    expect(document.body.textContent).not.toContain("Test reader");
  });

  it.each(["jira", "confluence"])("keeps the %s scope in place and restores the draft when toggled", async product => {
    const status = async () => product === "jira" ? { connections: [] } : configured;
    await setup({ status, connect: vi.fn(), disconnect: vi.fn() });
    click("Подключить");
    const keys = field('input[placeholder="TEAM, DOCS"]');
    const all = field('input[type="checkbox"]');
    expect(keys.checkValidity()).toBe(false);
    fill('input[placeholder="TEAM, DOCS"]', "TEAM, DOCS");
    all.focus();
    all.click();
    await settle();
    expect(keys.isConnected).toBe(true);
    expect(keys.disabled).toBe(true);
    expect(keys.required).toBe(false);
    expect(document.activeElement).toBe(all);
    all.click();
    await settle();
    expect(keys.disabled).toBe(false);
    expect(keys.required).toBe(true);
    expect(keys.value).toBe("TEAM, DOCS");
  });

  it("discards Cloud credentials when switching Confluence to Data Center and requires explicit scope", async () => {
    const connect = vi.fn().mockResolvedValue(configured);
    await setup({ status: async () => configured, connect, disconnect: vi.fn() });
    click("Подключить");
    fill('input[type="email"]', "person@example.org");
    fill('input[type="password"]', "cloud-fixture");
    const select = field("select");
    select.value = "datacenter";
    select.dispatchEvent(new Event("change", { bubbles: true }));
    await settle();
    expect(document.querySelector('input[type="email"]')).toBeNull();
    expect(field('input[type="password"]').value).toBe("");
    fill('input[type="url"]', "https://team.example.org/docs");
    fill('input[type="password"]', "dc-fixture");
    fill('input[placeholder="TEAM, DOCS"]', "*");
    click("Проверить и сохранить");
    expect(connect).not.toHaveBeenCalled();
    field('input[type="checkbox"]').click();
    await settle();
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
        open: true, preferences: prefs, initialSectionId: "nodes", activeNode: home, nodes: [home, work],
        atlassian: { status, connect, disconnect: vi.fn(), lookupJiraIssues: vi.fn() }, onClose: vi.fn(),
      },
    });
    cleanup = async () => { await unmount(component); prefs.destroy(); };
    await settle();
    expect(status).toHaveBeenCalledWith("home");
    field('[data-testid="settings-node-tab-work"]').click();
    await settle();
    expect(status).toHaveBeenCalledWith("work");
    click("Подключить");
    fill('[data-setting-field="nodes.atlassian"] input[type="password"]', "work-draft");
    reply(configured);
    await settle();
    expect(document.body.textContent).not.toContain("Test reader");
    expect(field('[data-setting-field="nodes.atlassian"] input[type="password"]').value).toBe("work-draft");
    field('[data-testid="settings-node-tab-home"]').click();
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
