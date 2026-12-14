import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo } from "../../../gen/client.js";
import { createZavodApi } from "../../../lib/api.js";
import { CommandIntake, type IntakeAddress, type IntakeReceipt } from "../../../lib/commandIntake.svelte.js";
import { ShellStore } from "../../../stores/shell.svelte.js";
import { flushAll } from "../../__tests__/shellFixtures.js";
import CommandIntakeStatus from "../CommandIntakeStatus.svelte";

const node: NodeInfo = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  supportsCommandIntake: true,
  role: "node",
  state: "online",
  name: "Work",
  capabilities: [],
};

const addr1: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6031",
};

const addr2: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6032",
};

const originalStorage = Object.getOwnPropertyDescriptor(window, "localStorage");

beforeEach(() => {
  const stored = new Map<string, string>();
  Object.defineProperty(window, "localStorage", {
    configurable: true,
    value: {
      get length() { return stored.size; },
      key: (index: number) => [...stored.keys()][index] ?? null,
      getItem: (key: string) => stored.get(key) ?? null,
      setItem: (key: string, value: string) => { stored.set(key, value); },
      removeItem: (key: string) => { stored.delete(key); },
    },
  });
});

afterEach(() => {
  if (originalStorage) Object.defineProperty(window, "localStorage", originalStorage);
  else Reflect.deleteProperty(window, "localStorage");
});

describe("CommandIntakeStatus (Neon F3, F4, Sol F6, F7)", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("enforces >=44px mobile touch target classes, live region outside collapsed body, and single-notice count (Neon F3)", async () => {
    const intake = new CommandIntake(() => node, () => "Alpha task");
    const submit = vi.fn().mockRejectedValueOnce(new Error("offline"));
    const lookup = vi.fn();
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "stop_session",
      sessionId: "sess-alpha",
    }, addr1.commandId)).rejects.toThrow("offline");

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        onOpenSession: vi.fn(),
        isPhone: true,
      },
    });
    try {
      await flushAll();
      const root = host.querySelector('[data-testid="command-intake-status"]')!;
      expect(root).not.toBeNull();

      const toggle = root.querySelector("button[aria-expanded]") as HTMLButtonElement;
      expect(toggle).not.toBeNull();
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(toggle.className).toContain("intake-toggle-phone");

      // Single notice has a visible count signal and live region outside collapsed panel.
      const live = toggle.querySelector('[aria-live="polite"]');
      expect(live).not.toBeNull();
      expect(live?.textContent).toContain("Остановка задачи");
      expect(live?.textContent).toContain("1");
      expect(root.querySelector("#command-intake-panel")).toBeNull();

      // Expand panel: all action buttons have 44x44 mobile classes.
      toggle.click();
      await flushAll();
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      const panel = root.querySelector("#command-intake-panel")!;
      expect(panel).not.toBeNull();
      const actionButtons = Array.from(panel.querySelectorAll("button"));
      expect(actionButtons.length).toBeGreaterThanOrEqual(3);
      for (const btn of actionButtons) {
        expect(btn.className).toContain("min-h-[44px]");
        expect(btn.className).toContain("min-w-[44px]");
      }
    } finally {
      unmount(component);
    }
  });

  it("distinguishes two repeat targets, hides prompt/secret content, and states CLI write honestly for direct input (Sol F6)", async () => {
    const titles: Record<string, string> = { "sess-a": "Deploy API" };
    const intake = new CommandIntake(() => node, (_n, sid) => titles[sid]);
    const submit = vi.fn()
      .mockRejectedValueOnce(new Error("offline"))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce({
        ...addr1,
        operation: "submit_input",
        sessionId: "sess-a",
        state: "applied",
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "delivered",
      } satisfies IntakeReceipt);
    const lookup = vi.fn();
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "submit_input",
      sessionId: "sess-a",
      body: { mode: "send", text: "TOP_SECRET_PROMPT_VALUE" },
    }, addr1.commandId)).rejects.toThrow("offline");

    // Rename after freeze must not change the frozen label.
    titles["sess-a"] = "Late Renamed Title";

    await expect(intake.submit("work", {
      operation: "stop_session",
      sessionId: "sess-b-1234567890",
    }, addr2.commandId)).rejects.toThrow("offline");

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: { intake, onOpenSession: vi.fn() },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();

      const text = host.textContent ?? "";
      expect(text).not.toContain("TOP_SECRET_PROMPT_VALUE");
      expect(text).not.toContain("Late Renamed Title");

      const repeatButtons = Array.from(host.querySelectorAll("button")).filter((b) =>
        b.textContent?.includes("Повторить:"),
      );
      expect(repeatButtons).toHaveLength(2);
      expect(repeatButtons[0].textContent).toContain("Отправка сообщения");
      expect(repeatButtons[0].textContent).toContain("Deploy API");
      expect(repeatButtons[1].textContent).toContain("Остановка задачи");
      expect(repeatButtons[1].textContent).toContain("задача 34567890");

      // Repeating first command settles as applied direct input -> honest agent-delivery message.
      repeatButtons[0].click();
      await vi.waitFor(() => {
        expect(host.textContent).toContain("Сообщение передано агенту");
        expect(host.textContent).toContain("фактическое исполнение зависит от него");
      });
    } finally {
      unmount(component);
    }
  });

  it("passes notice.address owner to revokeInvite for lost invitations (Neon F4)", async () => {
    const intake = new CommandIntake(() => node);
    const submit = vi.fn().mockRejectedValueOnce(new Error("offline"));
    const lookup = vi.fn().mockResolvedValueOnce({
      ...addr1,
      operation: "create_peer_invite",
      state: "applied",
      replayed: true,
      resultId: "inv-777",
    } satisfies IntakeReceipt);
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "create_peer_invite",
      body: { name: "Laptop" },
    }, addr1.commandId)).rejects.toThrow("offline");
    await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("inv-777"));

    const revokeInvite = vi.fn().mockResolvedValue(undefined);
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: { intake, onOpenSession: vi.fn(), revokeInvite },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const revokeBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Отозвать недоставленное приглашение"),
      )!;
      revokeBtn.click();
      await vi.waitFor(() => expect(revokeInvite).toHaveBeenCalledWith("inv-777", addr1));
    } finally {
      unmount(component);
    }
  });

  it.each([404, 409] as const)(
    "renders honest stale_epoch on GET %i without prior receipt and without repeat (Neon F2, Sol F7)",
    async (statusCode) => {
      const currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-2" };
      const intake = new CommandIntake(() => currentNode);
      const submit = vi.fn().mockRejectedValueOnce(new Error("drop"));
      const lookup = vi.fn().mockRejectedValueOnce({ status: statusCode });
      intake.configure({
        submit,
        lookup,
        errorStatus: (err) => (typeof err === "object" && err && "status" in err ? Number(err.status) : 0),
      });

      window.localStorage.setItem(`zavod.command.v1.${JSON.stringify(Object.values(addr1))}`, "");
      intake.start();
      await vi.waitFor(() => expect(intake.notices[0]?.status).toBe("stale_epoch"));
      expect(intake.notices[0]?.hadPriorReceipt).toBe(false);

      const component = mount(CommandIntakeStatus, {
        target: host,
        props: { intake, onOpenSession: vi.fn() },
      });
      try {
        await flushAll();
        (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
        await flushAll();

        const text = host.textContent ?? "";
        expect(text).toContain("Машина перезапустилась во время отправки — проверить статус нельзя.");
        expect(text).toContain("не отменяет работу на машине");
        const buttons = Array.from(host.querySelectorAll("#command-intake-panel button")).map(
          (b) => b.textContent?.trim(),
        );
        expect(buttons).toEqual(["Закрыть"]);

        // Clicking Закрыть removes the notice and clears localStorage.
        (host.querySelector("#command-intake-panel button") as HTMLButtonElement).click();
        await flushAll();
        expect(intake.notices).toEqual([]);
        expect(window.localStorage.length).toBe(0);
      } finally {
        unmount(component);
        intake.destroy();
      }
    },
  );

  it("revokes a recovered lost invite through real ShellStore + REST while GET /api/nodes is held and shell.snapshot inserted a placeholder (A5b Neon F4)", async () => {
    const ownerAddr: IntakeAddress = {
      nodeId: "owner-node",
      nodeEpoch: "epoch-1",
      commandId: "0194f0ab-7c1d-7000-8000-000000009041",
    };
    window.localStorage.setItem(
      `zavod.command.v1.${JSON.stringify([ownerAddr.nodeId, ownerAddr.nodeEpoch, ownerAddr.commandId])}`,
      "",
    );

    const catalogResolvers: Array<(response: Response) => void> = [];
    const revokeCalls: Array<{ url: string; method: string; body: unknown }> = [];
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();

      if (url.endsWith("/api/nodes") && method === "GET") {
        return new Promise<Response>((resolve) => {
          catalogResolvers.push(resolve);
        });
      }
      if (url.endsWith(`/api/nodes/${ownerAddr.nodeId}/commands/${ownerAddr.nodeEpoch}/${ownerAddr.commandId}`) && method === "GET") {
        return new Response(JSON.stringify({
          ...ownerAddr,
          operation: "create_peer_invite",
          state: "applied",
          replayed: true,
          resultId: "inv-recovered-42",
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes(`/api/nodes/${ownerAddr.nodeId}/commands/`) && method === "POST") {
        const bodyText = typeof init?.body === "string" ? init.body : "";
        const parsed = JSON.parse(bodyText) as { operation: string; body?: { inviteId?: string } };
        revokeCalls.push({ url, method, body: parsed });
        const parts = url.split("/");
        const commandId = parts[parts.length - 1]!;
        const nodeEpoch = parts[parts.length - 2]!;
        return new Response(JSON.stringify({
          nodeId: ownerAddr.nodeId,
          nodeEpoch,
          commandId,
          operation: parsed.operation,
          state: "applied",
          replayed: false,
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const intake = new CommandIntake(
      (id) => shell.getNode(id),
      undefined,
      (id) => shell.isNodeCatalogConfirmed(id),
    );
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchMock }),
      "https://hub.example",
      fetchMock,
      intake,
    );
    const shell: ShellStore = new ShellStore({ send: () => true }, api);

    const pendingCatalog = shell.loadNodes();
    await vi.waitFor(() => expect(catalogResolvers).toHaveLength(1));
    // Real shell.snapshot inserts a placeholder NodeInfo with nodeEpoch and no supportsCommandIntake.
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: ownerAddr.nodeId,
      nodeEpoch: ownerAddr.nodeEpoch,
      seq: 1,
      items: [],
    });
    expect(shell.getNode(ownerAddr.nodeId)?.nodeEpoch).toBe(ownerAddr.nodeEpoch);
    expect(shell.getNode(ownerAddr.nodeId)?.supportsCommandIntake).toBeUndefined();

    intake.start();
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        onOpenSession: vi.fn(),
        revokeInvite: api.revokePeerInvite,
      },
    });
    try {
      await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("inv-recovered-42"));
      await flushAll();

      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const revokeBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Отозвать недоставленное приглашение"),
      ) as HTMLButtonElement;
      expect(revokeBtn).toBeDefined();

      revokeBtn.click();
      await vi.waitFor(() => expect(revokeCalls).toHaveLength(1));
      expect(revokeCalls[0]?.url).toContain(`/api/nodes/${ownerAddr.nodeId}/commands/${ownerAddr.nodeEpoch}/`);
      expect(revokeCalls[0]?.body).toEqual({
        operation: "revoke_peer_invite",
        body: { inviteId: "inv-recovered-42" },
      });
      await vi.waitFor(() => expect(intake.notices).toEqual([]));
      expect(host.querySelector('[role="alert"]')).toBeNull();
    } finally {
      catalogResolvers.shift()?.(new Response(JSON.stringify({ localNodeId: "other-local", nodes: [] }), {
        status: 200,
        headers: { "Content-Type": "application/json" },
      }));
      await pendingCatalog;
      unmount(component);
      intake.destroy();
    }
  });

  it("keeps receipt epoch instead of newer snapshot epoch, surfaces 409 error, and succeeds after catalog loads (A5b Neon F4)", async () => {
    const ownerAddr: IntakeAddress = {
      nodeId: "owner-node",
      nodeEpoch: "epoch-1",
      commandId: "0194f0ab-7c1d-7000-8000-000000009042",
    };
    window.localStorage.setItem(
      `zavod.command.v1.${JSON.stringify([ownerAddr.nodeId, ownerAddr.nodeEpoch, ownerAddr.commandId])}`,
      "",
    );

    const catalogResolvers: Array<(response: Response) => void> = [];
    const postUrls: string[] = [];
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();

      if (url.endsWith("/api/nodes") && method === "GET") {
        return new Promise<Response>((resolve) => {
          catalogResolvers.push(resolve);
        });
      }
      if (url.endsWith(`/api/nodes/${ownerAddr.nodeId}/commands/${ownerAddr.nodeEpoch}/${ownerAddr.commandId}`) && method === "GET") {
        return new Response(JSON.stringify({
          ...ownerAddr,
          operation: "create_peer_invite",
          state: "applied",
          replayed: true,
          resultId: "inv-epoch-check",
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes(`/api/nodes/${ownerAddr.nodeId}/commands/`) && method === "POST") {
        postUrls.push(url);
        const parts = url.split("/");
        const commandId = parts[parts.length - 1]!;
        const nodeEpoch = parts[parts.length - 2]!;
        if (nodeEpoch === "epoch-1") {
          return new Response(JSON.stringify({
            code: "conflict",
            message: "node epoch mismatch",
          }), { status: 409, headers: { "Content-Type": "application/json" } });
        }
        return new Response(JSON.stringify({
          nodeId: ownerAddr.nodeId,
          nodeEpoch,
          commandId,
          operation: "revoke_peer_invite",
          state: "applied",
          replayed: false,
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const intake = new CommandIntake(
      (id) => shell.getNode(id),
      undefined,
      (id) => shell.isNodeCatalogConfirmed(id),
    );
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchMock }),
      "https://hub.example",
      fetchMock,
      intake,
    );
    const shell: ShellStore = new ShellStore({ send: () => true }, api);

    const pendingCatalog = shell.loadNodes();
    await vi.waitFor(() => expect(catalogResolvers).toHaveLength(1));
    // Snapshot announces a newer epoch-2 before catalog returns.
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: ownerAddr.nodeId,
      nodeEpoch: "epoch-2",
      seq: 1,
      items: [],
    });

    intake.start();
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        onOpenSession: vi.fn(),
        revokeInvite: api.revokePeerInvite,
      },
    });
    try {
      await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("inv-epoch-check"));
      await flushAll();

      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const getRevokeBtn = () =>
        Array.from(host.querySelectorAll("button")).find((b) =>
          b.textContent?.includes("Отозвать недоставленное приглашение"),
        ) as HTMLButtonElement;

      // First click before catalog: must use receipt's epoch-1, NOT snapshot's epoch-2.
      getRevokeBtn().click();
      await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).not.toBeNull());
      expect(postUrls).toHaveLength(1);
      expect(postUrls[0]).toContain("/api/nodes/owner-node/commands/epoch-1/");
      expect(host.querySelector('[role="alert"]')?.textContent).toContain("Машина перезапустилась");
      // Lost-invite notice stays visible for retry after catalog loads.
      expect(intake.notices[0]?.lostInviteId).toBe("inv-epoch-check");

      // Catalog loads with confirmed epoch-2 and supportsCommandIntake: true.
      catalogResolvers.shift()!(new Response(JSON.stringify({
        localNodeId: "other-local",
        nodes: [{
          nodeId: "owner-node",
          name: "Owner",
          role: "node",
          state: "online",
          nodeEpoch: "epoch-2",
          supportsCommandIntake: true,
          capabilities: [],
        }],
      }), { status: 200, headers: { "Content-Type": "application/json" } }));
      await pendingCatalog;

      // Retry after catalog: uses confirmed epoch-2, succeeds, clears alert and notice.
      getRevokeBtn().click();
      await vi.waitFor(() => expect(intake.notices).toEqual([]));
      expect(postUrls).toHaveLength(2);
      expect(postUrls[1]).toContain("/api/nodes/owner-node/commands/epoch-2/");
      expect(host.querySelector('[role="alert"]')).toBeNull();
    } finally {
      unmount(component);
      intake.destroy();
    }
  });

  it("does not misreport an arbitrary HTTP 409 as a stale-epoch error when nodeEpoch did not change", async () => {
    const ownerAddr: IntakeAddress = {
      nodeId: "owner-node",
      nodeEpoch: "epoch-1",
      commandId: "0194f0ab-7c1d-7000-8000-000000009043",
    };
    window.localStorage.setItem(
      `zavod.command.v1.${JSON.stringify([ownerAddr.nodeId, ownerAddr.nodeEpoch, ownerAddr.commandId])}`,
      "",
    );

    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      if (url.endsWith(`/api/nodes/${ownerAddr.nodeId}/commands/${ownerAddr.nodeEpoch}/${ownerAddr.commandId}`) && method === "GET") {
        return new Response(JSON.stringify({
          ...ownerAddr,
          operation: "create_peer_invite",
          state: "applied",
          replayed: true,
          resultId: "inv-conflict-409",
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (url.includes(`/api/nodes/${ownerAddr.nodeId}/commands/epoch-1/`) && method === "POST") {
        return new Response(JSON.stringify({
          code: "conflict",
          message: "invite already consumed",
        }), { status: 409, headers: { "Content-Type": "application/json" } });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const intake = new CommandIntake(() => ({
      ...node,
      nodeId: "owner-node",
      nodeEpoch: "epoch-1",
    }));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchMock }),
      "https://hub.example",
      fetchMock,
      intake,
    );

    intake.start();
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        onOpenSession: vi.fn(),
        revokeInvite: api.revokePeerInvite,
      },
    });
    try {
      await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("inv-conflict-409"));
      expect(intake.notices[0]?.staleEpoch).toBe(false);
      await flushAll();

      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const revokeBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Отозвать недоставленное приглашение"),
      ) as HTMLButtonElement;
      revokeBtn.click();

      await vi.waitFor(() => expect(host.querySelector('[role="alert"]')).not.toBeNull());
      const alertText = host.querySelector('[role="alert"]')?.textContent ?? "";
      expect(alertText).not.toContain("Машина перезапустилась");
      expect(alertText).toContain("Не удалось отозвать приглашение");
      expect(intake.notices[0]?.lostInviteId).toBe("inv-conflict-409");
    } finally {
      unmount(component);
      intake.destroy();
    }
  });

  it("auto-dismisses delivered direct input for the currently open live session and hides Open Task for the active session", async () => {
    const intake = new CommandIntake(() => node, () => "Current task");
    const submit = vi.fn()
      .mockRejectedValueOnce(new Error("timeout"))
      .mockRejectedValueOnce(new Error("offline"));
    const lookup = vi.fn().mockResolvedValueOnce({
      ...addr1,
      operation: "steer_session",
      sessionId: "sess-open",
      state: "applied",
      replayed: false,
      deliveryAttemptId: "att-steer-1",
      deliveryState: "delivered",
    } satisfies IntakeReceipt);
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "steer_session",
      sessionId: "sess-open",
      body: { expectedTurnId: "turn-1", text: "followup" },
    }, addr1.commandId)).rejects.toThrow("timeout");

    await expect(intake.submit("work", {
      operation: "stop_session",
      sessionId: "sess-open",
    }, addr2.commandId)).rejects.toThrow("offline");

    // Reconcile steer_session -> settles as applied + delivered.
    await intake.reconcile(addr1);
    expect(intake.notices.some((n) => n.address.commandId === addr1.commandId)).toBe(true);

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        activeNodeId: "work",
        activeSessionId: "sess-open",
        activeSessionOnline: true,
        onOpenSession: vi.fn(),
      },
    });
    try {
      await flushAll();
      // Delivered direct input for the currently viewed live session was auto-cleared.
      expect(intake.notices.some((n) => n.address.commandId === addr1.commandId)).toBe(false);
      // Unresolved stop_session remains visible, without redundant "Открыть задачу" button or raw UUID tail.
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const text = host.textContent ?? "";
      expect(text).toContain("Остановка задачи");
      expect(text).not.toContain("Открыть задачу");
      expect(text).not.toContain("#745b6032");
    } finally {
      unmount(component);
    }
  });

  it("keeps uncertain/offline direct input notices visible, restores focus on live auto-dismiss, and disambiguates duplicate targets with #id", async () => {
    const fallbackBtn = document.createElement("button");
    fallbackBtn.textContent = "Fallback";
    host.appendChild(fallbackBtn);

    const intake = new CommandIntake(() => node, () => "Shared task");
    const submit = vi.fn()
      .mockRejectedValueOnce(new Error("timeout"))
      .mockRejectedValueOnce(new Error("timeout"));
    const lookup = vi.fn()
      .mockResolvedValueOnce({
        ...addr1,
        operation: "steer_session",
        sessionId: "sess-dup",
        state: "applied",
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "uncertain",
      } satisfies IntakeReceipt)
      .mockResolvedValueOnce({
        ...addr2,
        operation: "steer_session",
        sessionId: "sess-dup",
        state: "applied",
        replayed: false,
        deliveryAttemptId: "att-2",
        deliveryState: "delivered",
      } satisfies IntakeReceipt);
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "steer_session",
      sessionId: "sess-dup",
      body: { expectedTurnId: "t1", text: "first" },
    }, addr1.commandId)).rejects.toThrow("timeout");
    await expect(intake.submit("work", {
      operation: "steer_session",
      sessionId: "sess-dup",
      body: { expectedTurnId: "t1", text: "second" },
    }, addr2.commandId)).rejects.toThrow("timeout");

    // Reconcile addr1 -> applied + uncertain (must NOT auto-dismiss even on active online session).
    await intake.reconcile(addr1);
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        activeNodeId: "work",
        activeSessionId: "sess-dup",
        activeSessionOnline: false,
        onOpenSession: vi.fn(),
        onFocusFallback: () => fallbackBtn,
      },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      // Duplicate operation + same session title -> both show their short #id suffix for disambiguation.
      expect(host.textContent).toContain("#745b6031");
      expect(host.textContent).toContain("#745b6032");
      expect(host.textContent).toContain("доставка агенту не подтверждена");
      // While offline, reconciling addr2 as delivered must NOT auto-dismiss.
      await intake.reconcile(addr2);
      await flushAll();
      expect(intake.notices.some((n) => n.address.commandId === addr2.commandId)).toBe(true);
    } finally {
      unmount(component);
    }

    // Re-mount online with ONLY addr2 (delivered) and verify focus restores cleanly when auto-dismissed.
    intake.dismiss(addr1);
    const intake2 = new CommandIntake(() => node, () => "Focus task");
    const submit2 = vi.fn().mockRejectedValueOnce(new Error("offline"));
    const lookup2 = vi.fn().mockResolvedValueOnce({
      ...addr2,
      operation: "steer_session",
      sessionId: "sess-focus",
      state: "applied",
      replayed: false,
      deliveryAttemptId: "att-f",
      deliveryState: "delivered",
    } satisfies IntakeReceipt);
    intake2.configure({ submit: submit2, lookup: lookup2, errorStatus: () => 0 });
    await expect(intake2.submit("work", {
      operation: "steer_session",
      sessionId: "sess-focus",
      body: { expectedTurnId: "t1", text: "focus" },
    }, addr2.commandId)).rejects.toThrow("offline");

    const liveComp = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake: intake2,
        activeNodeId: "work",
        activeSessionId: "sess-focus",
        activeSessionOnline: true,
        onOpenSession: vi.fn(),
        onFocusFallback: () => fallbackBtn,
      },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const checkBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.trim() === "Проверить",
      ) as HTMLButtonElement;
      checkBtn.focus();
      checkBtn.click();
      await vi.waitFor(() => {
        expect(host.querySelector('[data-testid="command-intake-status"]')).toBeNull();
      });
      await flushAll();
      expect(document.activeElement).toBe(fallbackBtn);
    } finally {
      unmount(liveComp);
    }
  });
});
