import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo } from "../../gen/client.js";
import { PreferencesStore } from "../../stores/preferences.svelte.js";
import SettingsModal from "../settings/SettingsModal.svelte";
import { deviceApi } from "../../lib/devices.js";

const local: NodeInfo = { nodeId: "mac", name: "Mac", role: "local", state: "online", capabilities: [] };
const remote: NodeInfo = { ...local, nodeId: "vm", name: "VM", role: "hub" };
const origin = "https://example.test";
const fixture = origin + "/#/auth/redeem?id=one&code=example";
const request = vi.fn<typeof fetch>();
let target: HTMLElement;
let component: ReturnType<typeof mount> | undefined;
let preferences: PreferencesStore;

function button(text: string) {
  const match = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.trim() === text);
  if (!match) throw new Error("Missing button: " + text);
  return match;
}

async function settle() {
  flushSync();
  await vi.advanceTimersByTimeAsync(0);
  flushSync();
}

function mountSettings() {
  component = mount(SettingsModal, {
    target,
    props: { open: true, preferences, nodes: [local, remote], initialSectionId: "devices", onClose: vi.fn() },
  });
}

function selectNode(id: string) {
  document.querySelector<HTMLButtonElement>('[data-testid="settings-node-scope-' + id + '"]')!.click();
}

function listed(pending: boolean) {
  return Response.json({ publicUrl: origin, devices: [
    { id: "one", label: "Phone", pending, current: false, createdAt: new Date().toISOString() },
  ] });
}

function issue() {
  return Response.json({ id: "one", url: fixture, expiresAt: new Date(Date.now() + 300000).toISOString() }, { status: 201 });
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", request);
  target = document.createElement("div");
  document.body.appendChild(target);
  preferences = new PreferencesStore({ storage: null });
});

afterEach(async () => {
  if (component) await unmount(component);
  component = undefined;
  preferences.destroy();
  target.remove();
  request.mockReset();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("Browser devices in node settings", () => {
  it("uses the chosen machine, clears the QR after exchange, and confirms revocation", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    request
      .mockResolvedValueOnce(Response.json({ publicUrl: "", devices: [] }))
      .mockResolvedValueOnce(Response.json({ publicUrl: origin, devices: [] }))
      .mockResolvedValueOnce(issue())
      .mockResolvedValueOnce(listed(true))
      .mockResolvedValueOnce(listed(false))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
      .mockResolvedValueOnce(Response.json({ publicUrl: origin, devices: [] }));
    mountSettings();
    await settle();
    expect(document.body.textContent).toContain("выберите узел");
    selectNode("vm");
    await settle();
    button("Создать QR-код").click();
    await settle();
    expect(request).toHaveBeenNthCalledWith(3, "/api/auth/devices/vm", expect.objectContaining({
      method: "POST",
      body: JSON.stringify({ label: "Телефон" }),
      cache: "no-store",
      headers: expect.objectContaining({ "X-Zavod-Devices": "1" }),
    }));
    expect(document.querySelector<HTMLImageElement>('img[alt*="QR"]')?.src).toMatch(/^data:image\/svg\+xml,/);
    expect(writeText).not.toHaveBeenCalled();
    button("Скопировать ссылку").click();
    await settle();
    expect(writeText).toHaveBeenCalledWith(fixture);
    expect(document.body.textContent).toContain("Ссылка скопирована");
    expect(document.body.innerHTML).not.toContain(fixture);
    await vi.advanceTimersByTimeAsync(3500);
    await settle();
    expect(document.querySelector('img[alt*="QR"]')).toBeNull();
    expect(document.body.textContent).toContain("Устройство подключено");
    expect(document.body.textContent).not.toContain("Скопировать ссылку");
    button("Отозвать").click();
    await settle();
    expect(request).toHaveBeenCalledTimes(5);
    button("Подтвердить отзыв").click();
    await settle();
    expect(request).toHaveBeenNthCalledWith(6, "/api/auth/devices/vm/one", expect.objectContaining({ method: "DELETE" }));
    expect(document.body.textContent).not.toContain("Phone");
  });

  it("keeps the same QR available if copying fails and removes both on revoke", async () => {
    vi.stubGlobal("navigator", { clipboard: { writeText: vi.fn().mockRejectedValue(new Error(fixture)) } });
    request.mockResolvedValueOnce(listed(true)).mockResolvedValueOnce(issue()).mockResolvedValueOnce(listed(true))
      .mockResolvedValueOnce(new Response(null, { status: 204 }))
      .mockResolvedValueOnce(Response.json({ publicUrl: origin, devices: [] }));
    mountSettings();
    await settle();
    button("Создать QR-код").click();
    await settle();
    button("Скопировать ссылку").click();
    await settle();
    expect(document.body.textContent).toContain("Не удалось скопировать ссылку");
    expect(document.body.innerHTML).not.toContain(fixture);
    expect(document.querySelector('img[alt*="QR"]')).not.toBeNull();
    button("Отозвать доступ").click();
    await settle();
    expect(document.body.textContent).not.toContain("Скопировать ссылку");
    expect(document.querySelector('img[alt*="QR"]')).toBeNull();
    expect(request).toHaveBeenCalledTimes(5);
  });

  it("cancels a pending link request when switching nodes", async () => {
    let finish!: (value: Response) => void;
    request.mockResolvedValueOnce(listed(false))
      .mockReturnValueOnce(new Promise((resolve) => (finish = resolve)))
      .mockResolvedValueOnce(Response.json({ publicUrl: "", devices: [] }));
    mountSettings();
    await settle();
    button("Создать QR-код").click();
    await settle();
    selectNode("vm");
    await settle();
    expect(request.mock.calls[1][1]?.signal?.aborted).toBe(true);
    finish(issue());
    await settle();
    expect(document.querySelector('img[alt*="QR"]')).toBeNull();
  });

  it("hides an expired code even when device updates fail", async () => {
    request.mockResolvedValueOnce(listed(true)).mockResolvedValueOnce(issue())
      .mockRejectedValue(new TypeError("fetch failed"));
    mountSettings();
    await settle();
    button("Создать QR-код").click();
    await settle();
    expect(document.querySelector('img[alt*="QR"]')).not.toBeNull();
    await vi.advanceTimersByTimeAsync(300001);
    await settle();
    expect(document.querySelector('img[alt*="QR"]')).toBeNull();
    expect(document.body.textContent).not.toContain("Скопировать ссылку");
    expect(document.body.textContent).toContain("Время входа истекло");
  });

  it.each(["http://example.test", "https://other.example.test"])("rejects links from %s", async (host) => {
    request.mockResolvedValueOnce(Response.json({ id: "one", url: fixture.replace(origin, host),
      expiresAt: new Date(Date.now() + 300000).toISOString() }));
    await expect(deviceApi("vm", new AbortController().signal).create("Phone", origin)).rejects.toThrow();
  });
});
