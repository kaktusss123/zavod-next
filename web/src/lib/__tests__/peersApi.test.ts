import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type NodeInfo } from "../../gen/client.js";
import { ApiError, createZavodApi } from "../api.js";
import { CommandIntake } from "../commandIntake.svelte.js";

const localNode: NodeInfo = {
  nodeId: "node-local-1",
  name: "work-mac",
  role: "local",
  state: "online",
  nodeEpoch: "epoch-1",
  supportsCommandIntake: true,
  capabilities: [],
};

describe("ZavodApi peer endpoints via CommandIntake", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    window.localStorage.clear();
    vi.restoreAllMocks();
  });

  it("lists peers via GET /api/peers and routes createPeerInvite, connectPeer, and removePeer through CommandIntake", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (url === "http://localhost:7420/api/peers" && method === "GET") {
        return Response.json({
          localNode: { nodeId: "node-local-1", name: "work-mac", role: "local" },
          inbound: [],
          outbound: [
            {
              id: "hub-1",
              peerId: "peer-1",
              hubNodeId: "hub-1",
              name: "homelab",
              hubUrl: "http://homelab:7420",
              online: true,
              lastError: "",
              bindingId: "bind-1",
            },
          ],
        });
      }
      if (url.startsWith("http://localhost:7420/api/nodes/node-local-1/commands/epoch-1/") && method === "POST") {
        const commandId = url.split("/").pop()!;
        const body = JSON.parse(String(init?.body)) as { operation: string };
        if (body.operation === "create_peer_invite") {
          return Response.json({
            nodeId: "node-local-1",
            nodeEpoch: "epoch-1",
            commandId,
            operation: "create_peer_invite",
            resultId: "inv-1",
            state: "applied",
            replayed: false,
            peerInvite: {
              id: "inv-1",
              name: "homelab",
              token: "tok-abc",
              expiresAt: "2026-12-04T02:00:00Z",
            },
          });
        }
        if (body.operation === "connect_peer") {
          return Response.json({
            nodeId: "node-local-1",
            nodeEpoch: "epoch-1",
            commandId,
            operation: "connect_peer",
            resultId: "hub-1",
            state: "applied",
            replayed: false,
          });
        }
        if (body.operation === "disconnect_peer") {
          return Response.json({
            nodeId: "node-local-1",
            nodeEpoch: "epoch-1",
            commandId,
            operation: "disconnect_peer",
            state: "applied",
            replayed: false,
          });
        }
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    });

    const intake = new CommandIntake((id) => (id === "node-local-1" ? localNode : undefined));
    const api = createZavodApi(createApiClient(), "http://localhost:7420/", fetchMock, intake);

    const list = await api.listPeers();
    expect(list.localNode.name).toBe("work-mac");

    const invite = await api.createPeerInvite({ name: "homelab", ttlSeconds: 600 });
    expect(invite.token).toBe("tok-abc");

    const connected = await api.connectPeer({
      hubUrl: "http://homelab:7420",
      token: "tok-abc",
      name: "work-mac",
    });
    expect(connected.id).toBe("hub-1");
    expect(connected.online).toBe(true);

    const removed = await api.removePeer("hub/1", "outbound", "bind-1");
    expect(removed).toEqual({ ok: true });

    await expect(api.removePeer("peer-2")).rejects.toMatchObject({
      status: 409,
      code: "conflict",
    });
  });

  it.each([
    ["peer_key_mismatch", "Ключ узла"],
    ["peer_unreachable", "адрес и порт"],
    ["invitation_rejected", "приглашение"],
  ])("submits the peer key and explains a %s receipt", async (reason, hint) => {
    vi.useFakeTimers();
    const started = Date.now();
    const body = { hubUrl: "https://node:7444", token: "once", pin: "cd".repeat(32) };
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input);
      if (url.endsWith("/api/peers")) return Response.json({ localNode, inbound: [], outbound: [] });
      if (init?.method === "POST") {
        expect(JSON.parse(String(init.body))).toEqual({ operation: "connect_peer", body });
      }
      return Response.json({
        nodeId: localNode.nodeId,
        nodeEpoch: localNode.nodeEpoch,
        commandId: url.split("/").pop(),
        operation: "connect_peer",
        state: Date.now() - started < 5_000 ? "accepted" : "failed",
        reason,
        replayed: false,
      });
    });
    const api = createZavodApi(createApiClient(), "", fetchMock, new CommandIntake(() => localNode));
    await api.listPeers();
    try {
      const feedback = expect(api.connectPeer(body)).rejects.toThrow(hint);
      await vi.advanceTimersByTimeAsync(7_000);
      await feedback;
    } finally {
      vi.useRealTimers();
    }
  });

  it("surfaces structured ApiError responses on failure", async () => {
    const fetchMock = vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input);
      const method = (init?.method ?? "GET").toUpperCase();
      if (url.endsWith("/api/peers") && method === "GET") {
        return Response.json({
          localNode: { nodeId: "node-local-1", name: "work-mac", role: "local" },
          inbound: [],
          outbound: [],
        });
      }
      return Response.json(
        { code: "unauthorized", message: "invalid or expired invite token" },
        { status: 401 },
      );
    });

    const intake = new CommandIntake((id) => (id === "node-local-1" ? localNode : undefined));
    const api = createZavodApi(createApiClient(), "", fetchMock, intake);
    await api.listPeers();
    await expect(
      api.connectPeer({ hubUrl: "http://homelab:7420", token: "bad" }),
    ).rejects.toMatchObject({
      name: "ApiError",
      status: 401,
      code: "unauthorized",
      message: "invalid or expired invite token",
    } satisfies Partial<ApiError>);
  });
});
