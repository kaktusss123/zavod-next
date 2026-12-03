import { afterEach, describe, expect, it, vi } from "vitest";
import { createApiClient } from "../../gen/client.js";
import { ApiError, createZavodApi } from "../api.js";

describe("ZavodApi peer endpoints", () => {
  const originalFetch = globalThis.fetch;

  afterEach(() => {
    globalThis.fetch = originalFetch;
    vi.restoreAllMocks();
  });

  it("calls GET /api/peers, POST /api/peer/invites, POST /api/peers/connect, and DELETE /api/peers/{id}", async () => {
    const fetchMock = vi.fn<typeof fetch>();
    globalThis.fetch = fetchMock;

    const api = createZavodApi(createApiClient(), "http://localhost:7420/");

    fetchMock.mockResolvedValueOnce(
      Response.json({
        localNode: { nodeId: "node-local-1", name: "work-mac", role: "local" },
        inbound: [],
        outbound: [],
      }),
    );
    const list = await api.listPeers();
    expect(list.localNode.name).toBe("work-mac");
    expect(fetchMock).toHaveBeenLastCalledWith("http://localhost:7420/api/peers", {
      method: "GET",
    });

    fetchMock.mockResolvedValueOnce(
      Response.json(
        {
          id: "inv-1",
          name: "homelab",
          token: "tok-abc",
          expiresAt: "2026-12-04T02:00:00Z",
        },
        { status: 201 },
      ),
    );
    const invite = await api.createPeerInvite({ name: "homelab", ttlSeconds: 600 });
    expect(invite.token).toBe("tok-abc");
    expect(fetchMock).toHaveBeenLastCalledWith(
      "http://localhost:7420/api/peer/invites",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ name: "homelab", ttlSeconds: 600 }),
      },
    );

    fetchMock.mockResolvedValueOnce(
      Response.json(
        {
          id: "hub-1",
          peerId: "peer-1",
          hubNodeId: "hub-1",
          name: "homelab",
          hubUrl: "http://homelab:7420",
          online: true,
          lastError: "",
        },
        { status: 201 },
      ),
    );
    const connected = await api.connectPeer({
      hubUrl: "http://homelab:7420",
      token: "tok-abc",
      name: "work-mac",
    });
    expect(connected.id).toBe("hub-1");
    expect(connected.online).toBe(true);
    expect(fetchMock).toHaveBeenLastCalledWith(
      "http://localhost:7420/api/peers/connect",
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          hubUrl: "http://homelab:7420",
          token: "tok-abc",
          name: "work-mac",
        }),
      },
    );

    fetchMock.mockResolvedValueOnce(Response.json({ ok: true }));
    const removed = await api.removePeer("hub/1", "outbound");
    expect(removed).toEqual({ ok: true });
    expect(fetchMock).toHaveBeenLastCalledWith(
      "http://localhost:7420/api/peers/hub%2F1?direction=outbound",
      { method: "DELETE" },
    );

    fetchMock.mockResolvedValueOnce(Response.json({ ok: true }));
    await api.removePeer("peer-2");
    expect(fetchMock).toHaveBeenLastCalledWith(
      "http://localhost:7420/api/peers/peer-2",
      { method: "DELETE" },
    );
  });

  it("surfaces structured ApiError responses on failure", async () => {
    const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(
      Response.json(
        { code: "unauthorized", message: "invalid or expired invite token" },
        { status: 401 },
      ),
    );
    globalThis.fetch = fetchMock;

    const api = createZavodApi(createApiClient());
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
