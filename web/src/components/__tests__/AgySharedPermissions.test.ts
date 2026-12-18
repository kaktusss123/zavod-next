import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog } from "../../gen/client.js";
import { ApiError, type AgySharedApi, type ZavodApi } from "../../lib/api.js";
import { sharedCommandChoice, type SharedPermissions } from "../../lib/agySharedPermissions.js";
import { inspectPermissionDialog } from "../../lib/permissionDialogs.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import AgySharedPermissions from "../sidebar/AgySharedPermissions.svelte";
import { activateSession, createTestStores, flushAll } from "./shellFixtures.js";

function permission(command = "git status --short --branch"): Dialog {
  return {
    kind: "confirm",
    requestId: "request-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    state: "pending",
    createdAt: "2026-01-01T00:00:00Z",
    payloadJson: {
      availableDecisions: ["approved", "denied", "cancel"],
      toolCall: { kind: "execute", rawInput: { CommandLine: command } },
    },
    schemaJson: {
      type: "object",
      required: ["decision"],
      properties: {
        decision: {
          anyOf: [
            { const: "approved", "x-zavod-option": { kind: "allow_once", nativeKind: "allow_once", optionId: "allow" } },
            { const: "denied", "x-zavod-option": { kind: "deny_once", nativeKind: "reject_once", optionId: "deny" } },
            { const: "cancel", "x-zavod-option": { kind: "cancel" } },
          ],
        },
      },
      "x-zavod-permission": { command, actionKind: "execute", answerMode: "written_to_stdin" },
    },
  };
}

function profileApi() {
  let profile: SharedPermissions = {
    version: "v1", allow: ["command(go test)"], ask: ["command(git push)"], deny: ["command(git clean)"],
  };
  const getAgySharedPermissions = vi.fn<Required<AgySharedApi>["getAgySharedPermissions"]>()
    .mockImplementation(async () => profile);
  const updateAgySharedPermissions = vi.fn<Required<AgySharedApi>["updateAgySharedPermissions"]>()
    .mockImplementation(async (_, { allow, ask, deny }) => {
      profile = { allow, ask, deny, version: "v2" };
      return profile;
    });
  const respondDialog = vi.fn<ZavodApi["respondDialog"]>()
    .mockImplementation(async (_n, _s, requestId, commandId) => ({
      commandId, requestId, replayed: false, state: "answered", deliveryState: "delivered",
    }));
  return { getAgySharedPermissions, updateAgySharedPermissions, respondDialog };
}

describe("agy Shared permissions", () => {
  let host: HTMLDivElement;
  let app: ReturnType<typeof mount> | undefined;
  beforeEach(() => {
    host = document.body.appendChild(document.createElement("div"));
    window.history.replaceState(null, "", "/");
  });
  afterEach(async () => {
    if (app) await unmount(app);
    app = undefined;
    host.remove();
    vi.restoreAllMocks();
  });

  function button(selector: string) {
    return host.querySelector<HTMLButtonElement>(selector)!;
  }
  async function click(selector: string) {
    button(selector).click();
    await flushAll();
  }
  async function type(selector: string, text: string) {
    const input = host.querySelector<HTMLInputElement>(selector)!;
    input.value = text;
    input.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
  }

  async function open(harness = "agy", supported = true) {
    const api = profileApi();
    const stores = createTestStores(api);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    stores.shell.nodes["node-local"].supportsAgySharedPermissions = supported;
    app = mount(App, {
      target: host,
      props: { stores, autoStart: false, layout: new LayoutStore({ viewportWidth: 1280, storage: null }) },
    });
    activateSession(stores, [], { harness });
    stores.session.dialogs = [permission()];
    stores.dialogs.openPermission("node-local", "sess-1", "request-1");
    await flushAll();
    return { stores, ...api };
  }

  const create = '[data-testid="permission-create-rule"]';
  const save = '[data-testid="agy-save-rule"]';

  it.each([["agy", false], ["codex", true]] as const)("requires a supported agy session (%s, %s)", async (harness, supported) => {
    const api = await open(harness, supported);
    expect(button(create)).toBeNull();
    await click('[data-testid="permission-option-allow_once"]');
    expect(api.respondDialog).toHaveBeenCalledOnce();
    expect(api.getAgySharedPermissions).not.toHaveBeenCalled();
  });

  it("rejects ambiguous, secret, MCP and compound requests", () => {
    const inspect = (dialog: Dialog) => sharedCommandChoice(inspectPermissionDialog(dialog));
    expect(inspect(permission())).toBeTruthy();
    for (const command of ["echo $HOME", "echo a; exit", "git *", "git status\nls", "git 'status'", "tool --token=abc"]) {
      expect(inspect(permission(command))).toBeNull();
    }
    const dialog = permission();
    expect(inspect({ ...dialog, payloadJson: { isSecret: true } })).toBeNull();
    expect(inspect({ ...dialog, payloadJson: { command: "other" } })).toBeNull();
    dialog.schemaJson["x-zavod-permission"] = { command: "git status", actionKind: "mcp" };
    expect(inspect(dialog)).toBeNull();
  });

  it("defaults to the full command, saves through the selected word, then approves once", async () => {
    const api = await open();
    expect(button('[data-testid="permission-option-allow_once"]').textContent).toContain("Разрешить один раз");
    await click(create);
    expect(host.textContent).toContain("command(git status --short --branch)");
    await click('input[aria-label="status"]');
    expect(host.textContent).toContain("command(git status)");
    await click(save);
    expect(api.getAgySharedPermissions).toHaveBeenCalledWith("node-local");
    expect(api.updateAgySharedPermissions).toHaveBeenCalledWith("node-local", {
      expectedVersion: "v1", allow: ["command(go test)", "command(git status)"],
      ask: ["command(git push)"], deny: ["command(git clean)"],
    });
    expect(api.respondDialog).toHaveBeenCalledWith("node-local", "sess-1", "request-1", expect.any(String), { decision: "approved" });
    expect(api.updateAgySharedPermissions.mock.invocationCallOrder[0]).toBeLessThan(api.respondDialog.mock.invocationCallOrder[0]);
  });

  it("requires literal word boundaries and preserves the draft on conflict", async () => {
    const api = await open();
    api.updateAgySharedPermissions.mockRejectedValueOnce(new ApiError(409, "conflict", "conflict"));
    await click(create);
    await click('[data-testid="agy-rule-step"] button');
    const field = 'input[aria-label="Начало команды"]';
    await type(field, "git stat");
    expect(button(save).disabled).toBe(true);
    await type(field, "git status");
    await click(save);
    expect(api.respondDialog).not.toHaveBeenCalled();
    expect(host.textContent).toContain("Правила изменились");
    expect(host.querySelector<HTMLInputElement>(field)?.value).toBe("git status");
    await click(save);
    expect(api.respondDialog).toHaveBeenCalledOnce();
  });

  it("exits with Escape without touching the profile or approving", async () => {
    const api = await open();
    await click(create);
    await click('input[aria-label="git"]');
    expect(host.textContent).toContain("с любыми аргументами");
    document.activeElement?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await flushAll();
    expect(document.activeElement).toBe(button(create));
    expect(api.getAgySharedPermissions).not.toHaveBeenCalled();
    expect(api.respondDialog).not.toHaveBeenCalled();
  });

  it("does not duplicate a saved rule and distinguishes a failed dialog answer", async () => {
    const api = await open();
    api.getAgySharedPermissions.mockResolvedValueOnce({
      version: "v2", allow: ["command(git status)"], deny: [], ask: [],
    });
    api.respondDialog.mockRejectedValueOnce(new ApiError(400, "bad_request", "invalid answer"));
    await click(create);
    await click('input[aria-label="status"]');
    await click(save);
    expect(api.updateAgySharedPermissions).not.toHaveBeenCalled();
    expect(api.respondDialog).toHaveBeenCalledOnce();
    expect(api.stores.dialogs.getOperation("node-local", "sess-1", "request-1")?.kind).toBe("failed");
    expect(host.textContent).toContain("Правило есть в Shared");
  });

  it("never answers a replacement proposal during a slow write or submits twice", async () => {
    const api = await open();
    let release!: (value: SharedPermissions) => void;
    api.updateAgySharedPermissions.mockReturnValueOnce(new Promise((resolve) => { release = resolve; }));
    await click(create);
    button(save).click();
    button(save).click();
    await flushAll();
    expect(api.updateAgySharedPermissions).toHaveBeenCalledOnce();
    api.stores.session.dialogs = [permission("git diff")];
    await flushAll();
    release({ version: "v2", allow: ["command(git status --short --branch)"], ask: [], deny: [] });
    await flushAll();
    expect(api.respondDialog).not.toHaveBeenCalled();
    expect(host.textContent).toContain("ответ не отправлен");
  });

  it("edits, removes and adds Shared rules on the addressed node, retaining unrelated lists", async () => {
    const api = profileApi();
    const onSaved = vi.fn();
    app = mount(AgySharedPermissions, { target: host, props: { nodeId: "peer", api, onSaved } });
    await flushAll();
    expect(api.getAgySharedPermissions).toHaveBeenCalledWith("peer");
    await click('[aria-label="Изменить command(go test)"]');
    await type('[aria-label="Правило Allow"]', "command(go vet)");
    await click('button[type="submit"]');
    await click('[aria-label="Удалить command(go vet)"]');
    expect(api.updateAgySharedPermissions).toHaveBeenCalledTimes(1);
    await click('[data-testid="agy-shared-confirm-remove"]');
    expect(api.updateAgySharedPermissions).toHaveBeenLastCalledWith("peer", {
      expectedVersion: "v2", allow: [], ask: ["command(git push)"], deny: ["command(git clean)"],
    });
    await click('[data-testid="agy-shared-kind-select"]');
    document
      .querySelector<HTMLButtonElement>('[data-testid="agy-shared-kind-select-opt-ask"]')!
      .click();
    await flushAll();
    await type('[aria-label="Правило Ask"]', "command(git add)");
    await click('button[type="submit"]');
    expect(onSaved).toHaveBeenCalledTimes(3);
    expect(api.updateAgySharedPermissions).toHaveBeenLastCalledWith("peer", {
      expectedVersion: "v2", allow: [], ask: ["command(git push)", "command(git add)"], deny: ["command(git clean)"],
    });
  });
});
