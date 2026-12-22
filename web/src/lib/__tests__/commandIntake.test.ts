import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo } from "../../gen/client.js";
import { ApiError, createZavodApi, isUncertainWriteError } from "../api.js";
import { classifyDialogSubmitError } from "../dialogAnswers.js";
import { formatQueueError } from "../queuePresentation.js";
import { CommandIntake, type IntakeAddress, type IntakeReceipt } from "../commandIntake.svelte.js";
import { classifyFirstSendError } from "../firstSendTransitions.js";
import { normalizeSubmissionError } from "../sessionSubmission.js";
import { ComposerStore } from "../../stores/composer.svelte.js";
import { ShellStore } from "../../stores/shell.svelte.js";

const address: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "0194f0ab-7c1d-7000-8000-000000006031",
};

const secondAddress: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "0194f0ab-7c1d-7000-8000-000000006032",
};

const node: NodeInfo = {
  nodeId: address.nodeId,
  nodeEpoch: address.nodeEpoch,
  supportsCommandIntake: true,
  role: "node",
  state: "online",
  name: "Work",
  capabilities: [],
};

function deliveryStateFor(state: IntakeReceipt["state"]): IntakeReceipt["deliveryState"] {
  switch (state) {
    case "accepted":
      return "dispatching";
    case "applied":
      return "delivered";
    case "failed":
      return "not_sent";
    case "uncertain":
      return "uncertain";
  }
}

function receipt(
  state: IntakeReceipt["state"],
  overrides: Partial<IntakeReceipt> = {},
): IntakeReceipt {
  const op = overrides.operation ?? "submit_input";
  const needsDelivery = op === "submit_input" || op === "steer_session" || op === "respond_dialog";
  return {
    ...address,
    operation: op,
    sessionId: "session-1",
    state,
    replayed: false,
    ...(needsDelivery ? { deliveryAttemptId: "att-1", deliveryState: deliveryStateFor(state) } : {}),
    ...overrides,
  };
}

class StatusError extends Error {
  constructor(readonly status: number, message: string) {
    super(message);
  }
}

function attachTransport(intake: CommandIntake) {
  const submit = vi.fn<(_address: IntakeAddress, _command: unknown) => Promise<IntakeReceipt>>();
  const lookup = vi.fn<(_address: IntakeAddress) => Promise<IntakeReceipt>>();
  intake.configure({
    submit,
    lookup,
    errorStatus: (error) => {
      if (error === "missing") return 404;
      if (error instanceof StatusError) return error.status;
      if (error instanceof ApiError) return error.status;
      return 0;
    },
  });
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
  vi.useRealTimers();
  if (originalStorage) Object.defineProperty(window, "localStorage", originalStorage);
  else Reflect.deleteProperty(window, "localStorage");
});

describe("addressed command recovery", () => {
  it("keeps waiting for a definite preparation rejection after a missing early receipt", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const preparation = { path: "/api", reason: "fetch_failed", message: "failed" };
    const fetchMock = vi.fn<typeof fetch>(async (_url, init) => {
      if (init?.method === "GET") return new Response(null, { status: 404 });
      await new Promise((resolve) => setTimeout(resolve, 9_000));
      return Response.json({ code: "bad_request", message: "failed", preparation }, { status: 400 });
    });
    const api = createZavodApi(createApiClient(), "", fetchMock, intake);
    const rejection = expect(api.createSession(node.nodeId, address.commandId, {
      harness: "codex", syncRepos: true, projectPaths: ["/api"],
    })).rejects.toMatchObject({ status: 400, preparation });
    await vi.advanceTimersByTimeAsync(9_000);
    await rejection;
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(intake.notices).toEqual([]);
  });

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
    lookup.mockResolvedValueOnce(receipt("uncertain", { deliveryAttemptId: "att-1" }));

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
    const invitation = {
      ...address,
      operation: "create_peer_invite",
      state: "applied",
      replayed: true,
      resultId: "invite-id",
    } as const;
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
    lookup.mockResolvedValue({
      ...address,
      operation: "create_peer_invite",
      state: "applied",
      replayed: true,
      resultId: "invite-id",
    });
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

describe("Neon F1 — active POST/PUT owns negative transitions and 4xx cleanup", () => {
  it.each([400, 409] as const)(
    "cleans up delayed primary POST %i after early 404 GET without false missing and preserves other client keys",
    async (statusCode) => {
      vi.useFakeTimers();
      const otherClientKey = `zavod.command.v1.${JSON.stringify(Object.values(secondAddress))}`;
      window.localStorage.setItem(otherClientKey, "");

      const intake = new CommandIntake(() => node);
      const { submit, lookup } = attachTransport(intake);
      let rejectPost!: (err: unknown) => void;
      submit.mockReturnValueOnce(new Promise((_resolve, reject) => { rejectPost = reject; }));
      lookup.mockRejectedValueOnce(new StatusError(404, "not found"));

      const pending = intake.submit(node.nodeId, {
        operation: "edit_queued_message",
        sessionId: "session-1",
        body: { id: "msg-1", version: 2, text: "updated" },
      }, address.commandId);
      const expectation = expect(pending).rejects.toMatchObject({ status: statusCode });

      await vi.advanceTimersByTimeAsync(500);
      expect(lookup).toHaveBeenCalledTimes(1);
      expect(intake.notices).toEqual([]);

      rejectPost(new StatusError(statusCode, `rejected ${statusCode}`));
      await expectation;

      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(1);
      expect(window.localStorage.key(0)).toBe(otherClientKey);
    },
  );

  it("cleans up delayed primary PUT 413 after early 404 GET without flashing missing", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    let rejectPut!: (err: unknown) => void;
    submit.mockReturnValueOnce(new Promise((_resolve, reject) => { rejectPut = reject; }));
    lookup.mockRejectedValueOnce(new StatusError(404, "not found"));

    const file = new File(["payload"], "big.bin", { type: "application/octet-stream" });
    const pending = intake.upload(node.nodeId, {
      sessionId: "session-1",
      attachmentId: address.commandId,
      file,
    }, address.commandId);
    const expectation = expect(pending).rejects.toMatchObject({ status: 413 });

    await vi.advanceTimersByTimeAsync(500);
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(intake.notices).toEqual([]);

    rejectPut(new StatusError(413, "payload too large"));
    await expectation;

    expect(intake.notices).toEqual([]);
    expect(window.localStorage.length).toBe(0);
  });

  it("does not flip to unavailable on early network GET failure while POST is active", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    let resolvePost!: (r: IntakeReceipt) => void;
    submit.mockReturnValueOnce(new Promise((resolve) => { resolvePost = resolve; }));
    lookup.mockRejectedValueOnce(new Error("transient network glitch"));

    const pending = intake.submit(node.nodeId, {
      operation: "stop_session",
      sessionId: "session-1",
    }, address.commandId);

    await vi.advanceTimersByTimeAsync(500);
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(intake.notices).toEqual([]);

    resolvePost(receipt("applied", { operation: "stop_session" }));
    await expect(pending).resolves.toMatchObject({ state: "applied" });
    expect(intake.notices).toEqual([]);
    expect(window.localStorage.length).toBe(0);
  });

  it("does not erase an already unclear intention when a subsequent repeat gets 409", async () => {
    const intake = new CommandIntake(() => node);
    const { submit } = attachTransport(intake);
    submit
      .mockRejectedValueOnce(new Error("network drop"))
      .mockRejectedValueOnce(new StatusError(409, "conflict on repeat"));

    await expect(intake.submit(node.nodeId, {
      operation: "stop_session",
      sessionId: "session-1",
    }, address.commandId)).rejects.toThrow("network drop");
    expect(intake.notices[0]?.status).toBe("unavailable");
    expect(window.localStorage.length).toBe(1);

    await intake.repeat(address);
    expect(intake.notices).toHaveLength(1);
    expect(intake.notices[0]?.status).toBe("unavailable");
    expect(window.localStorage.length).toBe(1);
  });
});

describe("Neon F2 & Sol F7 — uncertain trajectories and stale nodeEpoch lifecycle", () => {
  it("recovers an old-epoch receipt when owner GET returns 200 (Sol F7 positive control)", async () => {
    const currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-2" };
    const intake = new CommandIntake(() => currentNode);
    const { lookup } = attachTransport(intake);
    window.localStorage.setItem(`zavod.command.v1.${JSON.stringify(Object.values(address))}`, "");
    lookup.mockResolvedValueOnce(receipt("applied", { nodeEpoch: "epoch-1" }));

    intake.start();
    try {
      await vi.waitFor(() => expect(intake.notices[0]?.status).toBe("applied"));
      expect(window.localStorage.length).toBe(0);
    } finally {
      intake.destroy();
    }
  });

  it("stops polling and disables repeat when owner epoch changed and GET returns 404", async () => {
    vi.useFakeTimers();
    let currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-1" };
    const intake = new CommandIntake(() => currentNode);
    const { submit, lookup } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("network drop"));

    await expect(intake.submit(node.nodeId, {
      operation: "stop_session",
      sessionId: "session-1",
    }, address.commandId)).rejects.toThrow("network drop");

    currentNode = { ...node, nodeEpoch: "epoch-2" };
    lookup.mockRejectedValue(new StatusError(404, "not found"));

    intake.start();
    try {
      await Promise.resolve();
      await Promise.resolve();
      expect(intake.notices[0]).toMatchObject({
        status: "stale_epoch",
        hadPriorReceipt: false,
        canRepeat: false,
        canCheck: false,
        isFinalClose: true,
      });

      await intake.repeat(address);
      expect(submit).toHaveBeenCalledTimes(1);

      const callsBefore = lookup.mock.calls.length;
      await vi.advanceTimersByTimeAsync(10_000);
      intake.refresh();
      await Promise.resolve();
      expect(lookup).toHaveBeenCalledTimes(callsBefore);

      expect(window.localStorage.length).toBe(1);
      intake.dismiss(address);
      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);
    } finally {
      intake.destroy();
    }
  });

  it.each([404, 409] as const)(
    "stops polling on stale-epoch %i even when a prior accepted receipt was already observed",
    async (statusCode) => {
      vi.useFakeTimers();
      let currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-1" };
      const intake = new CommandIntake(() => currentNode);
      const { submit, lookup } = attachTransport(intake);
      submit.mockResolvedValueOnce(receipt("accepted"));

      await intake.submit(node.nodeId, {
        operation: "submit_input",
        sessionId: "session-1",
        body: { mode: "send", text: "hello" },
      }, address.commandId);

      const beforeSessionId = intake.notices[0]?.sessionId;
      const beforeTargetLabel = intake.notices[0]?.targetLabel;
      expect(beforeSessionId).toBe("session-1");
      expect(beforeTargetLabel).toBeTruthy();

      currentNode = { ...node, nodeEpoch: "epoch-2" };
      lookup.mockRejectedValue(new StatusError(statusCode, "not found in current generation"));

      intake.start();
      try {
        await Promise.resolve();
        await Promise.resolve();
        expect(intake.notices[0]).toMatchObject({
          status: "stale_epoch",
          operation: "submit_input",
          sessionId: beforeSessionId,
          targetLabel: beforeTargetLabel,
          hadPriorReceipt: true,
          canRepeat: false,
          canCheck: false,
          isFinalClose: true,
        });

        await intake.repeat(address);
        expect(submit).toHaveBeenCalledTimes(1);

        const callsBefore = lookup.mock.calls.length;
        await vi.advanceTimersByTimeAsync(10_000);
        intake.refresh();
        await Promise.resolve();
        expect(lookup).toHaveBeenCalledTimes(callsBefore);

        // Known lost-invite receipt also keeps its receipt and narrow revoke right if reconcile sees 409.
        if (statusCode === 409) {
          submit.mockRejectedValueOnce(new Error("disconnected"));
          lookup.mockResolvedValueOnce({
            ...secondAddress,
            nodeEpoch: "epoch-2",
            operation: "create_peer_invite",
            state: "applied",
            replayed: true,
            resultId: "invite-stale-1",
          });
          await expect(intake.submit(node.nodeId, {
            operation: "create_peer_invite",
            body: { name: "Work" },
          }, secondAddress.commandId)).rejects.toThrow("disconnected");
          await Promise.resolve();
          await Promise.resolve();
          const inviteAddr: IntakeAddress = { ...secondAddress, nodeEpoch: "epoch-2" };
          expect(intake.notices.find((n) => n.address.commandId === secondAddress.commandId)?.lostInviteId).toBe("invite-stale-1");

          lookup.mockRejectedValueOnce(new StatusError(409, "different node generation"));
          await intake.reconcile(inviteAddr);
          expect(intake.notices.find((n) => n.address.commandId === secondAddress.commandId)).toMatchObject({
            status: "stale_epoch",
            operation: "create_peer_invite",
            hadPriorReceipt: true,
            lostInviteId: "invite-stale-1",
            canRepeat: false,
            canCheck: false,
            isFinalClose: true,
          });
        }
      } finally {
        intake.destroy();
      }
    },
  );

  it("treats stale-epoch 409 on GET without a prior receipt as stale_epoch and stops polling", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    window.localStorage.setItem(`zavod.command.v1.${JSON.stringify(Object.values(address))}`, "");
    lookup.mockRejectedValue(new StatusError(409, "different node generation"));

    intake.start();
    try {
      await Promise.resolve();
      await Promise.resolve();
      expect(intake.notices[0]).toMatchObject({
        status: "stale_epoch",
        hadPriorReceipt: false,
        canCheck: false,
        canRepeat: false,
        isFinalClose: true,
      });

      await intake.repeat(address);
      expect(submit).not.toHaveBeenCalled();

      const callsBefore = lookup.mock.calls.length;
      await vi.advanceTimersByTimeAsync(10_000);
      intake.refresh();
      await Promise.resolve();
      expect(lookup).toHaveBeenCalledTimes(callsBefore);

      intake.dismiss(address);
      expect(window.localStorage.length).toBe(0);
    } finally {
      intake.destroy();
    }
  });

  it("distinguishes temporary 503 unavailability on old epoch from missing receipt while forbidding repeat", async () => {
    let currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-1" };
    const intake = new CommandIntake(() => currentNode);
    const { submit, lookup } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("drop"));

    await expect(intake.submit(node.nodeId, {
      operation: "stop_session",
      sessionId: "session-1",
    }, address.commandId)).rejects.toThrow("drop");

    currentNode = { ...node, nodeEpoch: "epoch-2" };
    lookup
      .mockRejectedValueOnce(new StatusError(503, "node offline"))
      .mockResolvedValueOnce(receipt("applied", { operation: "stop_session", nodeEpoch: "epoch-1" }));

    await intake.reconcile(address);
    expect(intake.notices[0]?.status).toBe("unavailable");
    expect(intake.notices[0]?.canRepeat).toBe(false);
    expect(intake.notices[0]?.canCheck).toBe(true);

    await intake.reconcile(address);
    expect(intake.notices[0]?.status).toBe("applied");
    expect(window.localStorage.length).toBe(0);
  });

  it("stops polling for terminal standalone uncertain and clears key on explicit close", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    submit.mockResolvedValueOnce(receipt("uncertain", {
      operation: "connect_peer",
      sessionId: undefined,
      deliveryAttemptId: undefined,
      deliveryState: undefined,
    }));

    await intake.submit(node.nodeId, {
      operation: "connect_peer",
      body: { hubUrl: "https://hub.example", token: "tok", name: "Home" },
    }, address.commandId);

    intake.start();
    try {
      expect(intake.notices[0]).toMatchObject({
        status: "uncertain",
        canCheck: false,
        isFinalClose: true,
      });

      await vi.advanceTimersByTimeAsync(10_000);
      intake.refresh();
      await Promise.resolve();
      expect(lookup).not.toHaveBeenCalled();

      expect(window.localStorage.length).toBe(1);
      intake.dismiss(address);
      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);
    } finally {
      intake.destroy();
    }
  });

  it("stops automatic polling for delivery-attempt uncertain while allowing manual reconcile to observe FinishDelivery", async () => {
    vi.useFakeTimers();
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);
    submit.mockResolvedValueOnce(receipt("uncertain", { deliveryAttemptId: "att-42" }));

    await intake.submit(node.nodeId, {
      operation: "submit_input",
      sessionId: "session-1",
      body: { mode: "send", text: "hello" },
    }, address.commandId);

    intake.start();
    try {
      expect(intake.notices[0]).toMatchObject({
        status: "uncertain",
        canCheck: true,
        isFinalClose: true,
      });

      // Neither periodic 2.5s timer nor automatic refresh() polls uncertain.
      await vi.advanceTimersByTimeAsync(10_000);
      intake.refresh();
      await Promise.resolve();
      expect(lookup).not.toHaveBeenCalled();

      // Explicit manual reconcile observes FinishDelivery -> applied and clears persisted key.
      lookup.mockResolvedValueOnce(receipt("applied", { deliveryAttemptId: "att-42", deliveryState: "delivered" }));
      await intake.reconcile(address);
      expect(lookup).toHaveBeenCalledTimes(1);
      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);
    } finally {
      intake.destroy();
    }
  });
});

function dispatchStorage(init: {
  key: string | null;
  oldValue?: string | null;
  newValue?: string | null;
  storageArea?: Storage | null;
}): void {
  const event = new StorageEvent("storage", {
    key: init.key,
    oldValue: init.oldValue ?? null,
    newValue: init.newValue ?? null,
  });
  if ("storageArea" in init) {
    Object.defineProperty(event, "storageArea", { value: init.storageArea });
  }
  window.dispatchEvent(event);
}

describe("Sol F4 & storage boundaries — cross-tab key removal, key===null, and storageArea", () => {
  it("cancels an in-flight GET and removes stale lost-invite notice when another tab deletes the key", async () => {
    const key = `zavod.command.v1.${JSON.stringify(Object.values(address))}`;
    window.localStorage.setItem(key, "");

    const tab2 = new CommandIntake(() => node);
    const { lookup } = attachTransport(tab2);
    let resolveLookup!: (r: IntakeReceipt) => void;
    lookup.mockReturnValueOnce(new Promise((resolve) => { resolveLookup = resolve; }));

    tab2.start();
    try {
      expect(lookup).toHaveBeenCalledTimes(1);

      window.localStorage.removeItem(key);
      dispatchStorage({ key, oldValue: "", newValue: null, storageArea: window.localStorage });

      resolveLookup({
        ...address,
        operation: "create_peer_invite",
        state: "applied",
        replayed: true,
        resultId: "invite-id",
      });
      await Promise.resolve();
      await Promise.resolve();

      expect(tab2.notices).toEqual([]);
    } finally {
      tab2.destroy();
    }
  });

  it("ignores external localStorage.clear() (key===null), sessionStorage events, and preserves own frozen body", async () => {
    const intake = new CommandIntake(() => node);
    const { submit } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("drop")).mockResolvedValueOnce(receipt("applied"));

    await expect(intake.submit(node.nodeId, {
      operation: "submit_input",
      sessionId: "session-1",
      body: { mode: "send", text: "keep me" },
    }, address.commandId)).rejects.toThrow("drop");

    const key = `zavod.command.v1.${JSON.stringify(Object.values(address))}`;
    intake.start();
    try {
      // External localStorage.clear() must not wipe in-memory body.
      dispatchStorage({ key: null, storageArea: window.localStorage });
      expect(intake.notices).toHaveLength(1);
      expect(intake.notices[0]?.canRepeat).toBe(true);

      // sessionStorage event must be ignored completely.
      dispatchStorage({ key, oldValue: "", newValue: null, storageArea: window.sessionStorage });
      expect(intake.notices).toHaveLength(1);

      // External deletion of a specific key must not erase an unconfirmed frozen body owned by this tab.
      dispatchStorage({ key, oldValue: "", newValue: null, storageArea: window.localStorage });
      expect(intake.notices).toHaveLength(1);
      expect(intake.notices[0]?.canRepeat).toBe(true);

      await intake.repeat(address);
      expect(submit).toHaveBeenCalledTimes(2);
    } finally {
      intake.destroy();
    }
  });
});

describe("Sol receipt validation — malformed receipts do not clear persisted keys", () => {
  it.each([
    [
      "create_session missing sessionId",
      { operation: "create_session" as const, body: { harness: "codex" } },
      { ...address, operation: "create_session", state: "applied" as const, replayed: false },
    ],
    [
      "create_peer_invite missing resultId",
      { operation: "create_peer_invite" as const, body: { name: "Work" } },
      { ...address, operation: "create_peer_invite", state: "applied" as const, replayed: false },
    ],
    [
      "create_peer_invite mismatched peerInvite.id",
      { operation: "create_peer_invite" as const, body: { name: "Work" } },
      {
        ...address,
        operation: "create_peer_invite",
        state: "applied" as const,
        replayed: false,
        resultId: "inv-1",
        peerInvite: { id: "inv-other", name: "Work", token: "tok", expiresAt: "2026-12-08T12:00:00Z" },
      },
    ],
    [
      "connect_peer missing resultId",
      { operation: "connect_peer" as const, body: { hubUrl: "https://h", token: "t" } },
      { ...address, operation: "connect_peer", state: "applied" as const, replayed: false },
    ],
    [
      "delete_session targetDeleted=false",
      { operation: "delete_session" as const, sessionId: "session-1" },
      {
        ...address,
        operation: "delete_session",
        sessionId: "session-1",
        state: "applied" as const,
        replayed: false,
        targetDeleted: false,
      },
    ],
    [
      "direct submit_input missing deliveryAttemptId",
      { operation: "submit_input" as const, sessionId: "session-1", body: { mode: "send" as const, text: "hi" } },
      { ...address, operation: "submit_input", sessionId: "session-1", state: "applied" as const, replayed: false },
    ],
    [
      "change_schedule missing seq",
      { operation: "change_schedule" as const, sessionId: "session-1", body: { action: "enable" as const, expectedSeq: 0 } },
      { ...address, operation: "change_schedule", sessionId: "session-1", state: "applied" as const, replayed: false },
    ],
    [
      "patch_session guardedArchive missing seq",
      {
        operation: "patch_session" as const,
        sessionId: "session-1",
        body: { guardedArchive: { action: "hide" as const, expectedRevision: 3 } },
      },
      { ...address, operation: "patch_session", sessionId: "session-1", state: "applied" as const, replayed: false },
    ],
  ])("rejects malformed %s before clearing localStorage", async (_label, request, badReceipt) => {
    const intake = new CommandIntake(() => node);
    const { submit } = attachTransport(intake);
    submit.mockResolvedValueOnce(badReceipt as IntakeReceipt);

    await expect(intake.submit(node.nodeId, request, address.commandId)).rejects.toThrow(
      "Unexpected command receipt",
    );
    expect(window.localStorage.length).toBe(1);
  });

  it("rejects peerInvite returned on GET lookup", async () => {
    const key = `zavod.command.v1.${JSON.stringify(Object.values(address))}`;
    window.localStorage.setItem(key, "");
    const intake = new CommandIntake(() => node);
    const { lookup } = attachTransport(intake);
    lookup.mockResolvedValueOnce({
      ...address,
      operation: "create_peer_invite",
      state: "applied",
      replayed: true,
      resultId: "inv-1",
      peerInvite: { id: "inv-1", name: "Work", token: "forged-on-get", expiresAt: "2026-12-08T12:00:00Z" },
    });

    await expect(intake.lookup(address)).rejects.toThrow("Unexpected command receipt");
    expect(window.localStorage.length).toBe(1);
  });
});

describe("Sol F6 — UUIDv7 tail distinction, frozen titles, and direct input distinction", () => {
  it("keeps same-millisecond UUIDv7 IDs and identical task titles distinguishable without persisting text", async () => {
    let title = "Release pipeline";
    const intake = new CommandIntake(() => node, () => title);
    const { submit } = attachTransport(intake);
    submit.mockRejectedValueOnce(new Error("drop")).mockRejectedValueOnce(new Error("drop"));

    await expect(intake.submit(node.nodeId, {
      operation: "submit_input",
      sessionId: "session-1",
      body: { mode: "send", text: "secret prompt text" },
    }, address.commandId)).rejects.toThrow("drop");

    // Same task title and same UUIDv7 time prefix, different trailing random bits.
    await expect(intake.submit(node.nodeId, {
      operation: "submit_input",
      sessionId: "session-1",
      body: { mode: "queue", text: "queued text" },
    }, secondAddress.commandId)).rejects.toThrow("drop");

    // Late projection rename must not mutate frozen labels.
    title = "Renamed later";

    expect(intake.notices).toHaveLength(2);
    expect(intake.notices[0]).toMatchObject({
      targetLabel: "Release pipeline · #00006031",
      isDirectInput: true,
    });
    expect(intake.notices[1]).toMatchObject({
      targetLabel: "Release pipeline · #00006032",
      isDirectInput: false,
    });
    expect(intake.notices[0]?.targetLabel).not.toBe(intake.notices[1]?.targetLabel);

    for (let i = 0; i < window.localStorage.length; i++) {
      const k = window.localStorage.key(i)!;
      expect(k).not.toContain("secret");
      expect(k).not.toContain("Release");
      expect(window.localStorage.getItem(k)).toBe("");
    }
  });
});

describe("Neon F4 — narrow verified lost-invite revoke and catalog provenance routing", () => {
  it("revokes only a verified lost-invite receipt before catalog, refuses unverified/other-node/ordinary bypasses, and uses confirmed epoch once catalog loads", async () => {
    const ownerAddr: IntakeAddress = {
      nodeId: "owner-node",
      nodeEpoch: "epoch-1",
      commandId: "0194f0ab-7c1d-7000-8000-000000008001",
    };
    window.localStorage.setItem(
      `zavod.command.v1.${JSON.stringify([ownerAddr.nodeId, ownerAddr.nodeEpoch, ownerAddr.commandId])}`,
      "",
    );

    const nodeState: { current?: NodeInfo; confirmed: boolean } = { confirmed: false };
    const intake = new CommandIntake(
      (id) => (id === nodeState.current?.nodeId ? nodeState.current : undefined),
      undefined,
      (id) => nodeState.confirmed && id === nodeState.current?.nodeId,
    );
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      if (method === "GET" && url.endsWith(`/api/nodes/${ownerAddr.nodeId}/commands/${ownerAddr.nodeEpoch}/${ownerAddr.commandId}`)) {
        return new Response(JSON.stringify({
          ...ownerAddr,
          operation: "create_peer_invite",
          state: "applied",
          replayed: true,
          resultId: "invite-123",
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      if (method === "POST" && url.includes("/api/nodes/owner-node/commands/")) {
        const parts = url.split("/");
        const commandId = parts[parts.length - 1]!;
        const nodeEpoch = parts[parts.length - 2]!;
        return new Response(JSON.stringify({
          nodeId: "owner-node",
          nodeEpoch,
          commandId,
          operation: "revoke_peer_invite",
          state: "applied",
          replayed: false,
        } satisfies IntakeReceipt), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const api = createZavodApi(createApiClient({ fetch: fetchMock }), "", fetchMock, intake);
    intake.start();
    try {
      await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("invite-123"));

      // Negative controls before catalog: wrong inviteId, another node, wrong epoch, wrong commandId, and ordinary mutation.
      await expect(
        api.revokePeerInvite!("invite-wrong", ownerAddr),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.revokePeerInvite!("invite-123", { ...ownerAddr, nodeId: "other-node" }),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.revokePeerInvite!("invite-123", { ...ownerAddr, nodeEpoch: "epoch-2" }),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.revokePeerInvite!("invite-123", { ...ownerAddr, commandId: "0194f0ab-7c1d-7000-8000-000000009999" }),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.stopSession("owner-node", "sess-1"),
      ).rejects.toMatchObject({ code: "node_catalog_pending", isUncertain: false, isNodeOffline: false });
      expect(fetchMock).toHaveBeenCalledTimes(1); // Only the initial GET lookup.

      // Positive: verified lost-invite receipt revokes on its exact (owner-node, epoch-1) before catalog.
      await api.revokePeerInvite!("invite-123", ownerAddr);
      expect(fetchMock).toHaveBeenCalledTimes(2);
      expect(String(fetchMock.mock.calls[1]?.[0])).toContain("/api/nodes/owner-node/commands/epoch-1/");

      // Once catalog loads with confirmed epoch-2, unverified inviteId/address MUST still be rejected.
      nodeState.current = {
        ...node,
        nodeId: "owner-node",
        nodeEpoch: "epoch-2",
      };
      nodeState.confirmed = true;
      await expect(
        api.revokePeerInvite!("invite-456", ownerAddr),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.revokePeerInvite!("invite-123", { ...ownerAddr, nodeId: "other-node" }),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      await expect(
        api.revokePeerInvite!("invite-123", { ...ownerAddr, commandId: "0194f0ab-7c1d-7000-8000-000000009999" }),
      ).rejects.toMatchObject({ status: 400, isUncertain: false });
      expect(fetchMock).toHaveBeenCalledTimes(2);

      // Exact verified receipt + exact inviteId uses the owner's confirmed current epoch-2 once catalog is ready.
      await api.revokePeerInvite!("invite-123", ownerAddr);
      expect(fetchMock).toHaveBeenCalledTimes(3);
      expect(String(fetchMock.mock.calls[2]?.[0])).toContain("/api/nodes/owner-node/commands/epoch-2/");
    } finally {
      intake.destroy();
    }
  });

  it("blocks legacy fallback while catalog is unknown (including WS placeholder and pre-listPeers) and routes confirmed old/new catalogs cleanly", async () => {
    const requests: Array<{ method: string; url: string }> = [];
    const heldCatalogResolvers: Array<(res: Response) => void> = [];

    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      requests.push({ method, url });

      if (url.endsWith("/api/nodes") && method === "GET") {
        return new Promise<Response>((resolve) => {
          heldCatalogResolvers.push(resolve);
        });
      }
      if (url.endsWith("/api/peers") && method === "GET") {
        return Response.json({
          localNode: { nodeId: "local-1", name: "Local", role: "local" },
          inbound: [],
          outbound: [{
            id: "out-1",
            peerId: "peer-1",
            hubNodeId: "hub-1",
            name: "Hub",
            hubUrl: "https://hub.example",
            online: true,
            lastError: "",
          }],
        });
      }
      if (url.includes("/api/nodes/local-1/commands/") && method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as { operation: string };
        const parts = url.split("/");
        const commandId = parts[parts.length - 1]!;
        const nodeEpoch = parts[parts.length - 2]!;
        return Response.json({
          nodeId: "local-1",
          nodeEpoch,
          commandId,
          operation: body.operation,
          sessionId: body.operation === "stop_session" || body.operation === "detach_project" ? "sess-1" : undefined,
          resultId: body.operation === "create_peer_invite" ? "inv-new" : body.operation === "connect_peer" ? "out-1" : undefined,
          peerInvite: body.operation === "create_peer_invite"
            ? { id: "inv-new", name: "Laptop", token: "tok-new", expiresAt: "2026-12-09T00:00:00Z" }
            : undefined,
          state: "applied",
          replayed: false,
        } satisfies IntakeReceipt);
      }
      if (url.endsWith("/api/nodes/local-1/sessions/sess-1/stop") && method === "POST") {
        return Response.json({ ok: true });
      }
      if (url.includes("/api/nodes/local-1/sessions/sess-1/projects") && method === "DELETE") {
        return Response.json({ projectName: "repo-a", sandboxRestartRequired: false });
      }
      if (url.endsWith("/api/peer/invites") && method === "POST") {
        return Response.json({ id: "inv-old", name: "Laptop", token: "tok-old", expiresAt: "2026-12-09T00:00:00Z" });
      }
      if (url.endsWith("/api/peers/connect") && method === "POST") {
        return Response.json({
          id: "out-old",
          peerId: "peer-1",
          hubNodeId: "hub-1",
          name: "Hub",
          hubUrl: "https://hub.example",
          online: true,
          lastError: "",
        });
      }
      if (url.includes("/api/peers/peer-1") && method === "DELETE") {
        return Response.json({ ok: true });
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

    // 1. Before listNodes and listPeers: no legacy mutation may fire.
    const catalogPendingErr = { code: "node_catalog_pending", isUncertain: false, isNodeOffline: false };
    await expect(api.stopSession("local-1", "sess-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.detachProject("local-1", "sess-1", "repo-a", "bind-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.createPeerInvite({ name: "Laptop" })).rejects.toMatchObject(catalogPendingErr);
    await expect(api.connectPeer({ hubUrl: "https://hub.example", token: "t" })).rejects.toMatchObject(catalogPendingErr);
    await expect(api.removePeer("peer-1", "outbound", "bind-p1")).rejects.toMatchObject(catalogPendingErr);
    expect(requests).toEqual([]);

    // 2. listPeers sets localNodeId and shell.snapshot inserts placeholder while GET /api/nodes is held:
    //    still unknown -> still blocked!
    await api.listPeers();
    const pendingCatalog = shell.loadNodes();
    await vi.waitFor(() => expect(heldCatalogResolvers).toHaveLength(1));
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "local-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      items: [],
    });
    expect(shell.getNode("local-1")?.nodeEpoch).toBe("epoch-1");
    expect(shell.isNodeCatalogConfirmed("local-1")).toBe(false);

    const beforeBlocked = requests.length;
    await expect(api.stopSession("local-1", "sess-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.detachProject("local-1", "sess-1", "repo-a", "bind-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.createPeerInvite({ name: "Laptop" })).rejects.toMatchObject(catalogPendingErr);
    await expect(api.connectPeer({ hubUrl: "https://hub.example", token: "t" })).rejects.toMatchObject(catalogPendingErr);
    await expect(api.removePeer("peer-1", "outbound", "bind-p1")).rejects.toMatchObject(catalogPendingErr);
    expect(requests.length).toBe(beforeBlocked);

    // 3. Confirmed catalog on epoch-1 with supportsCommandIntake omitted stays unsupported and blocks mutations.
    heldCatalogResolvers.shift()!(Response.json({
      localNodeId: "local-1",
      nodes: [{
        nodeId: "local-1",
        name: "Local",
        role: "local",
        state: "online",
        nodeEpoch: "epoch-1",
        capabilities: [],
      }],
    }));
    await pendingCatalog;
    expect(shell.isNodeCatalogConfirmed("local-1")).toBe(true);
    expect(intake.routeFor("local-1")).toEqual({ kind: "unsupported" });
    const unsupportedErr = {
      code: "node_intake_unsupported",
      isUncertain: false,
      isNodeOffline: false,
    };
    const beforeUnsupported = requests.length;
    await expect(api.stopSession("local-1", "sess-1")).rejects.toMatchObject(unsupportedErr);
    await expect(api.detachProject("local-1", "sess-1", "repo-a", "bind-1")).rejects.toMatchObject(unsupportedErr);
    await expect(api.createPeerInvite({ name: "Laptop" })).rejects.toMatchObject(unsupportedErr);
    expect(requests.length).toBe(beforeUnsupported);

    // 4. Epoch change via shell.snapshot invalidates prior catalog confirmation until refreshed catalog returns.
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "local-1",
      nodeEpoch: "epoch-2",
      seq: 1,
      items: [],
    });
    expect(shell.isNodeCatalogConfirmed("local-1")).toBe(false);
    await vi.waitFor(() => expect(heldCatalogResolvers).toHaveLength(1));
    await expect(api.stopSession("local-1", "sess-1")).rejects.toMatchObject(catalogPendingErr);

    // 5. Refreshed catalog confirms epoch-2: addressed routes succeed.
    heldCatalogResolvers.shift()!(Response.json({
      localNodeId: "local-1",
      nodes: [{
        nodeId: "local-1",
        name: "New Local",
        role: "local",
        state: "online",
        nodeEpoch: "epoch-2",
        supportsCommandIntake: true,
        capabilities: [],
      }],
    }));
    await vi.waitFor(() => expect(shell.isNodeCatalogConfirmed("local-1")).toBe(true));

    await expect(api.stopSession("local-1", "sess-1")).resolves.toEqual({ ok: true });
    await expect(api.detachProject("local-1", "sess-1", "repo-a", "bind-1")).resolves.toMatchObject({ state: "applied" });
    await expect(api.createPeerInvite({ name: "Laptop" })).resolves.toMatchObject({ id: "inv-new" });
    await expect(api.connectPeer({ hubUrl: "https://hub.example", token: "t" })).resolves.toMatchObject({ id: "out-1" });
    await expect(api.removePeer("peer-1", "outbound", "bind-p1")).resolves.toEqual({ ok: true });
    const addressedPosts = requests.filter((r) => r.method === "POST" && r.url.includes("/api/nodes/local-1/commands/epoch-2/"));
    expect(addressedPosts).toHaveLength(5);
  });

  it("treats missing or empty nodeEpoch as unknown and blocks mutations", async () => {
    const legacyCalls: string[] = [];
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      if (url.endsWith("/api/nodes") && method === "GET") {
        return Response.json({
          localNodeId: "local-1",
          nodes: [
            {
              nodeId: "local-1",
              name: "Missing Epoch",
              role: "local",
              state: "online",
              supportsCommandIntake: true,
              capabilities: [],
            },
            {
              nodeId: "empty-epoch",
              name: "Empty Epoch",
              role: "node",
              state: "online",
              nodeEpoch: "",
              supportsCommandIntake: true,
              capabilities: [],
            },
          ],
        });
      }
      legacyCalls.push(`${method} ${url}`);
      return Response.json({ ok: true });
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
    await shell.loadNodes();

    expect(shell.isNodeCatalogConfirmed("local-1")).toBe(true);
    expect(shell.isNodeCatalogConfirmed("empty-epoch")).toBe(true);
    expect(intake.routeFor("local-1")).toEqual({ kind: "unknown" });
    expect(intake.routeFor("empty-epoch")).toEqual({ kind: "unknown" });

    const catalogPendingErr = { code: "node_catalog_pending", isUncertain: false, isNodeOffline: false };
    await expect(api.stopSession("local-1", "sess-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.detachProject("empty-epoch", "sess-1", "repo-a", "bind-1")).rejects.toMatchObject(catalogPendingErr);
    await expect(api.createPeerInvite({ name: "Laptop" })).rejects.toMatchObject(catalogPendingErr);
    await expect(api.removePeer("peer-1", "outbound", "bind-p1")).rejects.toMatchObject(catalogPendingErr);
    expect(legacyCalls).toEqual([]);
  });

  it("classifies node_catalog_pending distinctly from node_offline in submission/first-send and preserves draft without auto-retry", async () => {
    const pendingErr = new ApiError(0, "node_catalog_pending", "Сведения о выбранной машине ещё не получены.");
    const offlineErr = new ApiError(503, "node_offline", "Target node is offline.");

    expect(normalizeSubmissionError(pendingErr)).toEqual({
      code: "node_catalog_pending",
      isUncertain: false,
      message: "Сведения о выбранной машине ещё не получены. Сообщение не отправлено.",
    });
    expect(normalizeSubmissionError(offlineErr)).toEqual({
      code: "node_offline",
      isUncertain: false,
      message: "Машина не в сети. Сообщение не отправлено.",
    });

    const freshCreate = classifyFirstSendError(pendingErr, "create", false);
    expect(freshCreate.isUncertain).toBe(false);
    expect(freshCreate.issue.message).toBe("Сведения о выбранной машине ещё не получены. Сообщение не отправлено.");

    const priorUncertainInput = classifyFirstSendError(pendingErr, "input", true);
    expect(priorUncertainInput.isUncertain).toBe(false);
    expect(priorUncertainInput.issue.message).toContain("Исход прежней отправки остаётся неизвестным");

    const offlineWrite = classifyFirstSendError(offlineErr, "create", false);
    expect(offlineWrite.isUncertain).toBe(true);
    expect(offlineWrite.issue.message).toContain("Машина пропала из сети");

    const catalogResolvers: Array<(res: Response) => void> = [];
    const postUrls: string[] = [];
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      if (url.endsWith("/api/nodes") && method === "GET") {
        return new Promise<Response>((resolve) => {
          catalogResolvers.push(resolve);
        });
      }
      if (url.includes("/api/nodes/local-1/commands/epoch-1/") && method === "POST") {
        postUrls.push(url);
        const commandId = url.split("/").pop()!;
        return Response.json({
          nodeId: "local-1",
          nodeEpoch: "epoch-1",
          commandId,
          operation: "submit_input",
          sessionId: "sess-1",
          state: "applied",
          replayed: false,
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        } satisfies IntakeReceipt);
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
    const composer = new ComposerStore(api);

    const pendingCatalog = shell.loadNodes();
    await vi.waitFor(() => expect(catalogResolvers).toHaveLength(1));
    shell.handleFrame({
      type: "shell.snapshot",
      nodeId: "local-1",
      nodeEpoch: "epoch-1",
      seq: 1,
      items: [],
    });

    composer.setDraftText("local-1", "sess-1", "keep my draft");
    const blocked = await composer.submitInput("local-1", "sess-1", "send");
    expect(blocked).toBeNull();
    expect(postUrls).toEqual([]);

    const draftAfterBlock = composer.getDraft("local-1", "sess-1");
    expect(draftAfterBlock.text).toBe("keep my draft");
    expect(draftAfterBlock.errorCode).toBe("node_catalog_pending");
    expect(draftAfterBlock.error).toBe("Сведения о выбранной машине ещё не получены. Сообщение не отправлено.");
    expect(draftAfterBlock.outcomeUncertain).toBe(false);

    // Catalog resolves: no automatic retry occurs.
    catalogResolvers.shift()!(Response.json({
      localNodeId: "local-1",
      nodes: [{
        nodeId: "local-1",
        name: "Local",
        role: "local",
        state: "online",
        nodeEpoch: "epoch-1",
        supportsCommandIntake: true,
        capabilities: [],
      }],
    }));
    await pendingCatalog;
    expect(postUrls).toEqual([]);

    // Manual retry sends exactly 1 addressed POST and clears draft.
    const sent = await composer.submitInput("local-1", "sess-1", "send");
    expect(sent?.accepted).toBe(true);
    expect(postUrls).toHaveLength(1);
    expect(composer.getDraft("local-1", "sess-1").text).toBe("");
  });
});

describe("CommandIntake active reconcile token and waitForResult stale-close guard", () => {
  it("ignores a stale GET from an earlier entry generation so the active GET resolves the in-flight repeat POST", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);

    submit.mockRejectedValueOnce(new Error("initial drop"));
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "hello" } },
        address.commandId,
      ),
    ).rejects.toThrow("initial drop");

    // Confirm missing (404) first so repeat() sends the next POST directly without pre-reconciling.
    lookup.mockRejectedValueOnce(new StatusError(404, "missing"));
    await intake.reconcile(address);
    expect(intake.notices[0]?.status).toBe("missing");

    let resolveG1!: (r: IntakeReceipt) => void;
    let resolveG2!: (r: IntakeReceipt) => void;
    lookup
      .mockReturnValueOnce(new Promise((resolve) => { resolveG1 = resolve; }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveG2 = resolve; }));

    // G1 starts against the first entry generation.
    const g1Done = intake.reconcile(address);
    expect(lookup).toHaveBeenCalledTimes(2);

    // Entry is replaced by repeat() with a new in-flight POST that stays pending.
    let settlePost!: (r: IntakeReceipt) => void;
    submit.mockReturnValueOnce(new Promise((resolve) => { settlePost = resolve; }));
    let repeatSettled = false;
    const repeatPromise = intake.repeat(address).then(() => {
      repeatSettled = true;
    });

    // G2 starts against the new entry generation.
    const g2Done = intake.reconcile(address);
    expect(lookup).toHaveBeenCalledTimes(3);

    // Stale G1 finishes first with an earlier "accepted" receipt: must NOT observe,
    // must NOT release repeat's POST, and must NOT clear G2's active token.
    resolveG1(receipt("accepted"));
    await g1Done;
    await Promise.resolve();
    expect(repeatSettled).toBe(false);
    expect(intake.notices).toEqual([]);

    // Active G2 finishes with "applied": must reach observe() and release repeat's POST.
    resolveG2(receipt("applied"));
    await g2Done;
    await repeatPromise;

    expect(repeatSettled).toBe(true);
    expect(intake.notices).toHaveLength(1);
    expect(intake.notices[0]?.status).toBe("applied");
    expect(window.localStorage.length).toBe(0);

    // Silence unused resolver reference.
    settlePost(receipt("applied"));
  });

  it("negative control: a stale GET settling after an already-proven outcome does not degrade it, and a stale GET rejection does not clear G2", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);

    submit.mockRejectedValueOnce(new Error("initial drop"));
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "hello" } },
        address.commandId,
      ),
    ).rejects.toThrow("initial drop");

    // Confirm missing (404) first so repeat() sends the next POST directly without pre-reconciling.
    lookup.mockRejectedValueOnce(new StatusError(404, "missing"));
    await intake.reconcile(address);

    let rejectG1!: (err: unknown) => void;
    let resolveG2!: (r: IntakeReceipt) => void;
    lookup
      .mockReturnValueOnce(new Promise((_resolve, reject) => { rejectG1 = reject; }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveG2 = resolve; }));

    const g1Done = intake.reconcile(address);

    submit.mockReturnValueOnce(new Promise(() => {}));
    const repeatPromise = intake.repeat(address);
    const g2Done = intake.reconcile(address);

    // Stale G1 fails first: must NOT clear G2's active token.
    rejectG1(new Error("stale network error"));
    await g1Done;

    // Active G2 succeeds with "applied" and releases repeat.
    resolveG2(receipt("applied"));
    await g2Done;
    await repeatPromise;
    expect(intake.notices[0]?.status).toBe("applied");

    // Another stale GET resolving late after entry is already settled must not degrade it.
    let resolveG3!: (r: IntakeReceipt) => void;
    const intake2 = new CommandIntake(() => node);
    const t2 = attachTransport(intake2);
    t2.submit.mockRejectedValueOnce(new Error("drop"));
    await expect(
      intake2.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "second" } },
        address.commandId,
      ),
    ).rejects.toThrow("drop");
    t2.lookup.mockRejectedValueOnce(new StatusError(404, "missing"));
    await intake2.reconcile(address);
    t2.lookup
      .mockReturnValueOnce(new Promise((resolve) => { resolveG3 = resolve; }))
      .mockResolvedValueOnce(receipt("applied"));
    const staleBeforeReplace = intake2.reconcile(address);
    t2.submit.mockReturnValueOnce(new Promise(() => {}));
    const rep2 = intake2.repeat(address);
    await intake2.reconcile(address);
    await rep2;
    expect(intake2.notices[0]?.status).toBe("applied");

    resolveG3(receipt("accepted"));
    await staleBeforeReplace;
    expect(intake2.notices[0]?.status).toBe("applied");
  });

  it("waitForResult shares single-flight reconcile, honors settled finality, and stops on 409 stale_epoch", async () => {
    vi.useFakeTimers();
    try {
      // 1. Concurrent reconcile joins waitForResult's in-flight GET instead of issuing a second lookup.
      const intake = new CommandIntake(() => node);
      const { submit, lookup } = attachTransport(intake);

      submit.mockResolvedValueOnce(receipt("accepted"));
      const first = await intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "hello" } },
        address.commandId,
      );
      expect(first?.state).toBe("accepted");
      expect(intake.notices).toHaveLength(1);

      let resolveLookup!: (r: IntakeReceipt) => void;
      lookup.mockReturnValueOnce(new Promise((resolve) => { resolveLookup = resolve; }));

      const waitPromise = intake.waitForResult(first!);
      await vi.advanceTimersByTimeAsync(50);
      expect(lookup).toHaveBeenCalledTimes(1);

      const reconcilePromise = intake.reconcile(address);
      expect(lookup).toHaveBeenCalledTimes(1);

      resolveLookup(receipt("applied"));
      await reconcilePromise;
      await expect(waitPromise).resolves.toMatchObject({ state: "applied" });
      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);

      // 2. If reconcile settles and closes the entry during waitForResult's sleep,
      //    waitForResult returns the applied receipt without extra GETs or reopening.
      const intake2 = new CommandIntake(() => node);
      const t2 = attachTransport(intake2);
      t2.submit.mockResolvedValueOnce(receipt("accepted"));
      const second = await intake2.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "world" } },
        address.commandId,
      );
      t2.lookup.mockResolvedValueOnce(receipt("applied"));
      const wait2 = intake2.waitForResult(second!);
      await intake2.reconcile(address);
      expect(intake2.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);

      await vi.runAllTimersAsync();
      await expect(wait2).resolves.toMatchObject({ state: "applied" });
      expect(t2.lookup).toHaveBeenCalledTimes(1);
      expect(intake2.notices).toEqual([]);

      // 3. 409 stale_epoch during waitForResult transitions to stale_epoch and stops polling immediately.
      const intake3 = new CommandIntake(() => node);
      const t3 = attachTransport(intake3);
      t3.submit.mockResolvedValueOnce(receipt("accepted"));
      const third = await intake3.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "stale" } },
        address.commandId,
      );
      t3.lookup.mockRejectedValue(new StatusError(409, "stale epoch"));
      const wait3 = intake3.waitForResult(third!);
      await vi.runAllTimersAsync();
      await expect(wait3).resolves.toMatchObject({ state: "accepted" });
      expect(t3.lookup).toHaveBeenCalledTimes(1);
      expect(intake3.notices[0]?.status).toBe("stale_epoch");

      // 4. Slow operations (like restart_session) can specify maxWaitMs beyond the default 3.15s budget.
      const intake4 = new CommandIntake(() => node);
      const t4 = attachTransport(intake4);
      const restartAddr = { ...address, commandId: "cmd-restart-slow" };
      const restartReceipt = (state: "accepted" | "applied"): IntakeReceipt => ({
        ...restartAddr,
        operation: "restart_session",
        state,
        replayed: false,
        sessionId: "session-1",
      });
      t4.submit.mockResolvedValueOnce(restartReceipt("accepted"));
      const submittedRestart = await intake4.submit(
        node.nodeId,
        { operation: "restart_session", sessionId: "session-1" },
        restartAddr.commandId,
      );
      let lookupCount = 0;
      t4.lookup.mockImplementation(async () => {
        lookupCount += 1;
        return restartReceipt(lookupCount >= 8 ? "applied" : "accepted");
      });
      const wait4 = intake4.waitForResult(submittedRestart!, { maxWaitMs: 35_000 });
      await vi.runAllTimersAsync();
      await expect(wait4).resolves.toMatchObject({ state: "applied" });
      expect(lookupCount).toBe(8);
      expect(intake4.notices).toEqual([]);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe("CommandIntake write uncertainty, pre-reconcile, repeat prohibition, unsupported nodes, and long uploads", () => {
  it("classifies uncertain write errors distinctly from GET uncertainty and offline/catalog errors", () => {
    for (const err of [
      new ApiError(500, "internal_error", "boom"),
      new ApiError(502, "peer_outcome_uncertain", "drop"),
      new ApiError(504, "peer_outcome_uncertain", "timeout"),
      new ApiError(408, "internal_error", "request timeout"),
      new ApiError(429, "internal_error", "rate limited"),
      new ApiError(0, "network_error", "disconnected"),
      new ApiError(503, "internal_error", "db locked"),
    ]) {
      expect(isUncertainWriteError(err)).toBe(true);
    }

    // GET uncertainty semantics remain unchanged for 500/408/429.
    expect(new ApiError(500, "internal_error", "boom").isUncertain).toBe(false);
    expect(new ApiError(408, "internal_error", "timeout").isUncertain).toBe(false);
    expect(new ApiError(429, "internal_error", "rate limit").isUncertain).toBe(false);

    for (const err of [
      new ApiError(503, "node_offline", "offline"),
      new ApiError(0, "node_catalog_pending", "pending"),
      new ApiError(400, "node_intake_unsupported", "unsupported"),
      new ApiError(400, "bad_request", "invalid"),
      new ApiError(403, "forbidden", "denied"),
      new ApiError(404, "not_found", "missing"),
      new ApiError(409, "conflict", "conflict"),
      new ApiError(413, "payload_too_large", "too big"),
    ]) {
      expect(isUncertainWriteError(err)).toBe(false);
    }

    // Both session submission and first-send treat HTTP 500 writes as uncertain.
    const err500 = new ApiError(500, "internal_error", "db write failed after dispatch");
    expect(normalizeSubmissionError(err500).isUncertain).toBe(true);
    expect(classifyFirstSendError(err500, "create", false).isUncertain).toBe(true);
    expect(classifyFirstSendError(err500, "input", false).isUncertain).toBe(true);
  });

  it("reconciles before retrying an unavailable command and returns settled receipts with zero duplicate POST", async () => {
    const intake = new CommandIntake(() => node);
    const { submit, lookup } = attachTransport(intake);

    submit.mockRejectedValueOnce(new ApiError(500, "internal_error", "server error"));
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "once" } },
        address.commandId,
      ),
    ).rejects.toThrow("server error");
    expect(submit).toHaveBeenCalledTimes(1);

    // Retry while status is "unavailable" checks GET first; when GET returns applied receipt, zero second POST is sent.
    lookup.mockResolvedValueOnce(receipt("applied"));
    const settled = await intake.submit(
      node.nodeId,
      { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "once" } },
      address.commandId,
    );
    expect(settled.state).toBe("applied");
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(submit).toHaveBeenCalledTimes(1);

    // Subsequent call for the already-settled completed address returns immediately without POST or GET.
    const cached = await intake.submit(
      node.nodeId,
      { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "once" } },
      address.commandId,
    );
    expect(cached.state).toBe("applied");
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(submit).toHaveBeenCalledTimes(1);

    // A new deliberate command gets a fresh key and submits normally.
    submit.mockResolvedValueOnce(receipt("applied", { commandId: secondAddress.commandId }));
    const fresh = await intake.submit(
      node.nodeId,
      { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "twice" } },
      secondAddress.commandId,
    );
    expect(fresh.commandId).toBe(secondAddress.commandId);
    expect(submit).toHaveBeenCalledTimes(2);
  });

  it("keeps stale_epoch and body-conflict repeat prohibition across dismiss and blocks Composer retry without substituting a new epoch", async () => {
    let currentEpoch = "epoch-1";
    const dynamicNode = (): NodeInfo => ({
      ...node,
      nodeEpoch: currentEpoch,
    });
    const postUrls: string[] = [];
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase();
      if (method === "POST") {
        postUrls.push(url);
        if (postUrls.length === 1) {
          return new Response(
            JSON.stringify({ code: "conflict", message: "node_epoch mismatch" }),
            { status: 409, headers: { "Content-Type": "application/json" } },
          );
        }
      }
      if (method === "GET") {
        return new Response(
          JSON.stringify({ code: "conflict", message: "node_epoch mismatch" }),
          { status: 409, headers: { "Content-Type": "application/json" } },
        );
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const intake = new CommandIntake(dynamicNode, undefined, () => true);
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: fetchMock }),
      "https://hub.example",
      fetchMock,
      intake,
    );
    const composer = new ComposerStore(api, () => address.commandId, {
      canRepeatCommand: (nId, cmdId) => intake.canRepeatCommand(nId, cmdId),
    });

    // Initial HTTP 500 creates an uncertain pending submission in Composer.
    fetchMock.mockImplementationOnce(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      const method = (init?.method ?? "POST").toUpperCase();
      postUrls.push(`${method} ${url}`);
      return new Response(
        JSON.stringify({ code: "internal_error", message: "db error" }),
        { status: 500, headers: { "Content-Type": "application/json" } },
      );
    });
    composer.setDraftText(node.nodeId, "session-1", "do not replay across epoch");
    expect(await composer.submitInput(node.nodeId, "session-1", "send")).toBeNull();
    expect(composer.getDraft(node.nodeId, "session-1").outcomeUncertain).toBe(true);
    expect(intake.canRepeatCommand(node.nodeId, address.commandId)).toBe(true);
    expect(composer.canRepeatPending(node.nodeId, "session-1")).toBe(true);

    // Node restarts into epoch-2 and GET returns 409 stale epoch.
    currentEpoch = "epoch-2";
    await intake.reconcile(address);
    expect(intake.notices[0]?.status).toBe("stale_epoch");
    expect(intake.notices[0]?.canRepeat).toBe(false);
    expect(intake.canRepeatCommand(node.nodeId, address.commandId)).toBe(false);
    expect(composer.canRepeatPending(node.nodeId, "session-1")).toBe(false);

    // Dismissing the stale_epoch notice MUST NOT unlock repeat or substitute epoch-2.
    intake.dismiss(address);
    expect(intake.notices).toEqual([]);
    expect(intake.canRepeatCommand(node.nodeId, address.commandId)).toBe(false);
    expect(composer.canRepeatPending(node.nodeId, "session-1")).toBe(false);

    const postsBeforeBlockedRetry = postUrls.length;
    expect(await composer.retryInput(node.nodeId, "session-1")).toBeNull();
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "do not replay across epoch" } },
        address.commandId,
      ),
    ).rejects.toMatchObject({ kind: "stale_epoch" });
    await intake.repeat(address);
    expect(postUrls.length).toBe(postsBeforeBlockedRetry);

    // Body conflict (409 idempotency_key_conflict) blocks repeat and refuses binding to a foreign receipt.
    const intake2 = new CommandIntake(() => node);
    const t2 = attachTransport(intake2);
    t2.submit.mockRejectedValueOnce(
      new ApiError(409, "conflict", "different body", { reason: "idempotency_key_conflict" }),
    );
    await expect(
      intake2.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "conflict" } },
        secondAddress.commandId,
      ),
    ).rejects.toBeInstanceOf(ApiError);
    expect(intake2.canRepeatCommand(node.nodeId, secondAddress.commandId)).toBe(false);
    t2.lookup.mockResolvedValueOnce(receipt("applied", { commandId: secondAddress.commandId }));
    expect(await intake2.reconcile(secondAddress)).toBeUndefined();
    expect(t2.lookup).not.toHaveBeenCalled();
  });

  it("gates unsupported nodes reactively and blocks revokeRecoveredInvite on unsupported nodes", async () => {
    let supported: boolean | undefined = false;
    const intake = new CommandIntake(
      () => ({
        ...node,
        supportsCommandIntake: supported,
      }),
      undefined,
      () => true,
    );
    const { submit, lookup } = attachTransport(intake);

    expect(intake.routeFor(node.nodeId)).toEqual({ kind: "unsupported" });
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "stop_session", sessionId: "session-1" },
        address.commandId,
      ),
    ).rejects.toMatchObject({ kind: "unsupported_node" });
    expect(submit).not.toHaveBeenCalled();

    // Flip catalog to supported=true -> route immediately becomes addressed.
    supported = true;
    expect(intake.routeFor(node.nodeId)).toEqual({ kind: "addressed", nodeEpoch: node.nodeEpoch });

    // Recover a lost invite receipt, then flip node back to unsupported -> revoke must be rejected.
    submit.mockRejectedValueOnce(new Error("drop invite"));
    await expect(
      intake.submit(
        node.nodeId,
        { operation: "create_peer_invite", body: { name: "Mac" } },
        secondAddress.commandId,
      ),
    ).rejects.toThrow("drop invite");
    lookup.mockResolvedValueOnce({
      ...secondAddress,
      operation: "create_peer_invite",
      state: "applied",
      replayed: false,
      resultId: "inv-lost-1",
    });
    await intake.reconcile(secondAddress);

    supported = false;
    await expect(intake.revokeRecoveredInvite("inv-lost-1", secondAddress)).rejects.toMatchObject({
      kind: "unsupported_node",
    });
  });

  it("allows uploads longer than 7.5s without timing out, supports cancellation with reconcile preservation, and observes late 200 OK receipts", async () => {
    vi.useFakeTimers();
    try {
      const intake = new CommandIntake(() => node);
      const submitCalls: Array<{ signal: AbortSignal; resolve: (r: IntakeReceipt) => void; reject: (e: unknown) => void }> = [];
      const lookup = vi.fn<(_address: IntakeAddress) => Promise<IntakeReceipt>>();
      intake.configure({
        submit: (_addr, _cmd, signal) =>
          new Promise<IntakeReceipt>((resolve, reject) => {
            submitCalls.push({ signal, resolve, reject });
          }),
        lookup,
        errorStatus: (err) => (err instanceof ApiError ? err.status : 0),
      });

      const file = new File(["big-data"], "large.bin", { type: "application/octet-stream" });
      lookup.mockRejectedValue(new ApiError(404, "not_found", "uploading"));

      // 1. Upload running for 9s does NOT hit the 7.5s command timeout.
      const uploadPromise = intake.upload(
        node.nodeId,
        { sessionId: "session-1", attachmentId: "att-long", file },
        "att-long",
      );
      await vi.advanceTimersByTimeAsync(9000);
      expect(submitCalls[0]?.signal.aborted).toBe(false);
      const uploadReceipt: IntakeReceipt = {
        nodeId: node.nodeId,
        nodeEpoch: node.nodeEpoch!,
        commandId: "att-long",
        operation: "upload_attachment",
        sessionId: "session-1",
        state: "applied",
        replayed: false,
        resultId: "att-long",
      };
      submitCalls[0].resolve(uploadReceipt);
      await expect(uploadPromise).resolves.toMatchObject({ state: "applied", resultId: "att-long" });

      // 2. Normal command still hits the 7.5s waiter timeout, AND a late 200 OK receipt still settles the open entry.
      const slowCmdPromise = intake.submit(
        node.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "slow" } },
        address.commandId,
      );
      // Attach rejection handler before advancing timers to avoid unhandled rejection warning.
      const slowCmdRejection = slowCmdPromise.catch((err) => err);
      await vi.advanceTimersByTimeAsync(7500);
      const timeoutErr = await slowCmdRejection;
      expect(timeoutErr).toBeInstanceOf(Error);
      expect(intake.notices).toHaveLength(1);
      // Late 200 OK arrives for the exact address while entry is open without terminal receipt.
      submitCalls[1].resolve(receipt("applied"));
      await Promise.resolve();
      await Promise.resolve();
      expect(intake.notices[0]?.status).toBe("applied");

      // 3. Canceling an in-flight upload aborts the PUT signal and keeps persisted entry for reconcile.
      const cancelController = new AbortController();
      const canceledPromise = intake.upload(
        node.nodeId,
        { sessionId: "session-1", attachmentId: "att-cancel", file },
        "att-cancel",
        cancelController.signal,
      );
      const cancelRejection = canceledPromise.catch((err) => err);
      expect(submitCalls[2]?.signal.aborted).toBe(false);
      cancelController.abort();
      expect(submitCalls[2]?.signal.aborted).toBe(true);
      await cancelRejection;
      expect(window.localStorage.length).toBeGreaterThan(0);
      expect(intake.notices.some((n) => n.address.commandId === "att-cancel")).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("retains repeat prohibition after dismissing an uncertain notice and blocks cross-epoch substitution", async () => {
    let currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-a" };
    const intake = new CommandIntake(() => currentNode);
    const { submit } = attachTransport(intake);

    const uncertainAddr: IntakeAddress = {
      nodeId: currentNode.nodeId,
      nodeEpoch: "epoch-a",
      commandId: "cmd-uncertain-dismiss",
    };
    submit.mockResolvedValueOnce({
      ...uncertainAddr,
      operation: "submit_input",
      sessionId: "session-1",
      state: "uncertain",
      replayed: false,
      deliveryAttemptId: "att-unc-1",
      deliveryState: "uncertain",
    });

    await intake.submit(
      currentNode.nodeId,
      { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "maybe ran" } },
      uncertainAddr.commandId,
    );
    expect(intake.notices[0]?.status).toBe("uncertain");
    expect(intake.canRepeatCommand(currentNode.nodeId, uncertainAddr.commandId)).toBe(false);

    // Dismissing the uncertain notice must NOT unlock repeat or allow substituting a new epoch.
    intake.dismiss(uncertainAddr);
    expect(intake.notices).toEqual([]);
    expect(intake.canRepeatCommand(currentNode.nodeId, uncertainAddr.commandId)).toBe(false);

    currentNode = { ...node, nodeEpoch: "epoch-b" };
    expect(intake.canRepeatCommand(currentNode.nodeId, uncertainAddr.commandId)).toBe(false);

    await expect(
      intake.submit(
        currentNode.nodeId,
        { operation: "submit_input", sessionId: "session-1", body: { mode: "send", text: "maybe ran" } },
        uncertainAddr.commandId,
      ),
    ).rejects.toMatchObject({ kind: "command_uncertain" });
    expect(submit).toHaveBeenCalledTimes(1);

    // Dialog and queue write error classifiers also treat HTTP 500/408/429 as uncertain.
    const err500 = new ApiError(500, "internal_error", "post-commit read failure");
    expect(classifyDialogSubmitError(err500).isUncertain).toBe(true);
    expect(formatQueueError(err500, "edit").isUncertain).toBe(true);
    const offlineErr = new ApiError(503, "node_offline", "offline");
    expect(classifyDialogSubmitError(offlineErr).isUncertain).toBe(false);
    expect(formatQueueError(offlineErr, "edit").isUncertain).toBe(false);
  });
});
