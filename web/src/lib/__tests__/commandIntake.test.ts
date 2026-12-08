import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo } from "../../gen/client.js";
import { CommandIntake, type IntakeAddress, type IntakeReceipt } from "../commandIntake.svelte.js";

const address = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6031",
};

const node: NodeInfo = {
  nodeId: address.nodeId, nodeEpoch: address.nodeEpoch, supportsCommandIntake: true,
  role: "node", state: "online", name: "Work", capabilities: [],
};

function receipt(state: IntakeReceipt["state"]): IntakeReceipt {
  return { ...address, operation: "submit_input", sessionId: "session-1", state, replayed: false };
}

function attachTransport(intake: CommandIntake) {
  const submit = vi.fn<(_address: IntakeAddress, _command: unknown) => Promise<IntakeReceipt>>();
  const lookup = vi.fn<(_address: IntakeAddress) => Promise<IntakeReceipt>>();
  intake.configure({ submit, lookup, errorStatus: (error) => error === "missing" ? 404 : 0 });
  return { submit, lookup };
}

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

describe("addressed command recovery", () => {
  it("keeps only identifiers across tabs and does not replay without the original body", async () => {
    const original = new CommandIntake(() => node);
    const { submit } = attachTransport(original);
    submit.mockRejectedValueOnce(new Error("lost before confirmation")).mockResolvedValueOnce(receipt("applied"));

    await expect(original.submit(node.nodeId, {
      operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "private content" },
    }, address.commandId)).rejects.toThrow("lost before confirmation");

    const key = window.localStorage.key(0)!;
    expect(JSON.parse(key.slice("zavod.command.v1.".length))).toEqual(Object.values(address));
    expect(window.localStorage.getItem(key)).toBe("");
    expect(window.localStorage.length).toBe(1);

    const restored = new CommandIntake(() => node);
    const second = attachTransport(restored);
    second.lookup.mockRejectedValueOnce("missing").mockResolvedValueOnce(receipt("applied"));
    restored.start();
    try {
      await vi.waitFor(() => expect(restored.notices[0]?.status).toBe("missing"));
      expect(restored.notices[0]?.canRepeat).toBe(false);
      await restored.repeat(address);
      expect(second.submit).not.toHaveBeenCalled();

      await original.repeat(address);
      expect(submit).toHaveBeenCalledTimes(2);
      expect(submit.mock.calls[0].slice(0, 2)).toEqual(submit.mock.calls[1].slice(0, 2));

      await restored.reconcile(address);
      expect(restored.notices[0]?.status).toBe("applied");
      expect(restored.notices[0]?.sessionId).toBe("session-1");
      expect(window.localStorage.length).toBe(0);
    } finally {
      restored.destroy();
    }
  });

  it("treats acceptance as an owner responsibility while a later result is pending", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    submit.mockResolvedValueOnce(receipt("accepted"));
    lookup.mockResolvedValueOnce(receipt("uncertain"));

    const result = await intake.submit(node.nodeId, {
      operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "message" },
    }, address.commandId);
    expect(result?.state).toBe("accepted");
    expect(window.localStorage.length).toBe(1);
    await intake.repeat(address);
    expect(submit).toHaveBeenCalledTimes(1);
    await intake.reconcile(address);
    expect(intake.notices[0]?.status).toBe("uncertain");
    expect(window.localStorage.length).toBe(1);
  });

  it("settles a held POST from the owner GET and ignores its older response", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    let deliverPost!: (receipt: IntakeReceipt) => void;
    submit.mockReturnValueOnce(new Promise((resolve) => { deliverPost = resolve; }));
    lookup.mockResolvedValueOnce(receipt("applied"));
    const submission = intake.submit(node.nodeId, {
      operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "message" },
    }, address.commandId);
    await intake.reconcile(address);
    await expect(submission).resolves.toMatchObject({ state: "applied" });
    deliverPost(receipt("accepted"));
    await Promise.resolve();
    expect(intake.notices).toEqual([]);
    expect(window.localStorage.length).toBe(0);
  });

  it("keeps the original POST available for the one-time invitation token", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    const invitation = { ...address, operation: "create_peer_invite", state: "applied", replayed: true, resultId: "invite-id" } as const;
    let deliverPost!: (receipt: IntakeReceipt) => void;
    submit.mockReturnValueOnce(new Promise((resolve) => { deliverPost = resolve; }));
    lookup.mockResolvedValueOnce(invitation);

    const pending = intake.submit(node.nodeId, {
      operation: "create_peer_invite", body: { name: "Work" },
    }, address.commandId);
    await intake.reconcile(address);
    expect(window.localStorage.length).toBe(1);
    expect(intake.notices).toEqual([]);
    deliverPost({
      ...invitation, replayed: false,
      peerInvite: { id: "invite-id", name: "Work", token: "one-time", expiresAt: "2026-12-08T12:30:00Z" },
    });
    await expect(pending).resolves.toMatchObject({ peerInvite: { token: "one-time" } });
    expect(window.localStorage.length).toBe(0);
  });

  it("keeps a recovered lost invitation revocable across another reload", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("disconnected"));
    lookup.mockResolvedValue({ ...address, operation: "create_peer_invite", state: "applied", replayed: true, resultId: "invite-id" });
    await expect(intake.submit(node.nodeId, {
      operation: "create_peer_invite", body: { name: "Work" },
    }, address.commandId)).rejects.toThrow("disconnected");
    await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("invite-id"));
    expect(window.localStorage.length).toBe(1);
    intake.dismiss(address);
    expect(window.localStorage.length).toBe(0);
  });

  it("dismisses unresolved status in one tab without removing the durable ID", async () => {
    const intake = new CommandIntake(() => node);
    const { submit } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("disconnected"));
    await expect(intake.submit(node.nodeId, {
      operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "message" },
    }, address.commandId)).rejects.toThrow("disconnected");
    expect(intake.notices).toHaveLength(1);
    intake.dismiss(address);
    expect(intake.notices).toHaveLength(0);
    expect(window.localStorage.length).toBe(1);
  });

  it("does not substitute an edited payload when retrying a known ID", async () => {
    const intake = new CommandIntake(() => node);
    const { submit } = attachTransport(intake);
    submit.mockRejectedValue(new Error("disconnected"));
    const message = {
      operation: "submit_input" as const, sessionId: "session-1",
      body: { mode: "send" as const, text: "original" },
    };
    await expect(intake.submit(node.nodeId, message, address.commandId)).rejects.toThrow("disconnected");
    await expect(intake.submit(node.nodeId, {
      ...message, body: { ...message.body, text: "edited" },
    }, address.commandId)).rejects.toThrow("нового идентификатора");
    expect(submit).toHaveBeenCalledTimes(1);
  });
});
