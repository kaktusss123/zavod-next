import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createApiClient, type AttachmentRef, type NodeInfo } from "../../gen/client.js";
import { ApiError, createZavodApi } from "../api.js";
import { CommandIntake } from "../commandIntake.svelte.js";

function makeAttachment(id: string): AttachmentRef {
  return {
    id,
    name: "notes.txt",
    relativePath: `uploads/${id}-notes.txt`,
    mimeType: "text/plain",
    sizeBytes: 5,
    createdAt: "2026-12-06T00:00:00Z",
  };
}

const workMacNode: NodeInfo = {
  nodeId: "work-mac",
  name: "work-mac",
  role: "node",
  state: "online",
  nodeEpoch: "epoch-1",
  supportsCommandIntake: true,
  capabilities: [],
};

describe("First-send API client via CommandIntake", () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    window.localStorage.clear();
    vi.restoreAllMocks();
  });

  it("reads a project branch catalog on the selected node without altering the path", async () => {
    const project = "/work/feature #1+api";
    const catalog = {
      kind: "repo", current: "main", upstream: "refs/remotes/team/main",
      branches: ["refs/heads/main", "refs/remotes/team/main"], truncated: false,
    };
    const clientFetch = vi.fn(async (request: Request): Promise<Response> => {
      const url = new URL(request.url);
      expect(request.method).toBe("GET");
      expect(url.pathname).toBe("/api/nodes/work-mac/projects/branches");
      expect(url.searchParams.get("path")).toBe(project);
      return Response.json(catalog);
    });
    const client = createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch });
    const api = createZavodApi(client);
    expect(await api.getProjectBranches!("work-mac", project))
      .toEqual(catalog);
  });

  it("calls GET known-projects, GET upload metadata, and addressed PUT upload via CommandIntake", async () => {
    const clientFetch = vi.fn(async (request: Request): Promise<Response> => {
      const url = new URL(request.url);
      if (url.pathname === "/api/nodes/work-mac/known-projects") {
        expect(request.method).toBe("GET");
        return Response.json({ paths: ["/srv/repo-a", "/srv/repo-b"] });
      }
      if (url.pathname === "/api/nodes/work-mac/sessions/sess-1/uploads/up-1") {
        expect(request.method).toBe("GET");
        return Response.json(makeAttachment("up-1"));
      }
      return new Response("not found", { status: 404 });
    });

    const intakeFetch = vi.fn<typeof fetch>(async (input, init) => {
      expect(String(input)).toBe(
        "https://hub.example/api/nodes/work-mac/commands/epoch-1/up-1/uploads/sess-1/up-1",
      );
      expect(init?.method).toBe("PUT");
      expect(init?.body).toBeInstanceOf(FormData);
      return Response.json({
        nodeId: "work-mac",
        nodeEpoch: "epoch-1",
        commandId: "up-1",
        operation: "upload_attachment",
        sessionId: "sess-1",
        resultId: "up-1",
        state: "applied",
        replayed: false,
      });
    });

    const intake = new CommandIntake((id) => (id === "work-mac" ? workMacNode : undefined));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example/",
      intakeFetch,
      intake,
    );

    await expect(api.listKnownProjects("work-mac")).resolves.toEqual({
      paths: ["/srv/repo-a", "/srv/repo-b"],
    });
    await expect(
      api.getSessionUpload("work-mac", "sess-1", "up-1"),
    ).resolves.toEqual(makeAttachment("up-1"));

    const file = new File(["hello"], "notes.txt", { type: "text/plain" });
    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-1", file),
    ).resolves.toEqual(makeAttachment("up-1"));

    expect(clientFetch).toHaveBeenCalledTimes(3);
    expect(intakeFetch).toHaveBeenCalledTimes(1);
  });

  it("treats network errors, proxy 502/504, and malformed 2xx responses as uncertain", async () => {
    const clientFetch = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValueOnce(Response.json(makeAttachment("other-id")))
      .mockResolvedValueOnce(new Response("not-json", { status: 200 }));

    const intakeFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(new Response("bad gateway", { status: 502 }))
      .mockResolvedValueOnce(new Response("gateway timeout", { status: 504 }))
      .mockRejectedValueOnce(new TypeError("socket closed"));

    const intake = new CommandIntake((id) => (id === "work-mac" ? workMacNode : undefined));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example",
      intakeFetch,
      intake,
    );

    await expect(
      api.createSession("work-mac", "cmd-1", { harness: "codex" }),
    ).rejects.toMatchObject({ status: 502, isUncertain: true });

    await expect(
      api.createSession("work-mac", "cmd-2", { harness: "codex" }),
    ).rejects.toMatchObject({ status: 504, isUncertain: true });

    await expect(
      api.submitInput("work-mac", "sess-1", "in-1", { mode: "send", text: "hi" }),
    ).rejects.toMatchObject({ code: "network_error", isUncertain: true });

    await expect(
      api.getSessionUpload("work-mac", "sess-1", "up-1"),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    await expect(
      api.getSessionUpload("work-mac", "sess-1", "up-2"),
    ).rejects.toMatchObject({ code: "network_error", isUncertain: true });
  });

  it("distinguishes 403 and 409 as non-uncertain structured ApiError values", async () => {
    const clientFetch = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValueOnce(
        Response.json({ code: "forbidden", message: "tampered" }, { status: 403 }),
      );
    const intakeFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(
        Response.json(
          {
            code: "conflict",
            message: "conflict: session is busy",
            details: { reason: "session_busy" },
          },
          { status: 409 },
        ),
      )
      .mockResolvedValueOnce(
        Response.json({ code: "conflict", message: "different bytes" }, { status: 409 }),
      );

    const intake = new CommandIntake((id) => (id === "work-mac" ? workMacNode : undefined));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example",
      intakeFetch,
      intake,
    );

    await expect(
      api.getSessionUpload("work-mac", "sess-1", "up-1"),
    ).rejects.toMatchObject({
      status: 403,
      isForbidden: true,
      isUncertain: false,
    } satisfies Partial<ApiError>);

    await expect(
      api.submitInput("work-mac", "sess-1", "in-1", { mode: "send", text: "hi" }),
    ).rejects.toMatchObject({
      status: 409,
      isConflict: true,
      isUncertain: false,
      details: { reason: "session_busy" },
    } satisfies Partial<ApiError>);

    const file = new File(["diff"], "notes.txt", { type: "text/plain" });
    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-1", file),
    ).rejects.toMatchObject({
      status: 409,
      isConflict: true,
      isUncertain: false,
    } satisfies Partial<ApiError>);
  });

  it("rejects mismatched attachmentId, malformed JSON, and disconnects on PUT upload without automatic retry", async () => {
    const appliedReceipt = (commandId: string) =>
      Response.json({
        nodeId: "work-mac",
        nodeEpoch: "epoch-1",
        commandId,
        operation: "upload_attachment",
        sessionId: "sess-1",
        resultId: commandId,
        state: "applied",
        replayed: false,
      });

    const clientFetch = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValueOnce(Response.json(makeAttachment("foreign-id")));

    const intakeFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(appliedReceipt("up-mismatch"))
      .mockResolvedValueOnce(new Response("{not-valid-json", { status: 200 }))
      .mockRejectedValueOnce(new TypeError("connection reset"));

    const intake = new CommandIntake((id) => (id === "work-mac" ? workMacNode : undefined));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example",
      intakeFetch,
      intake,
    );

    const file = new File(["hello"], "notes.txt", { type: "text/plain" });

    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-mismatch", file),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });
    expect(intakeFetch).toHaveBeenCalledTimes(1);
    expect(clientFetch).toHaveBeenCalledTimes(1);

    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-bad-json", file),
    ).rejects.toMatchObject({ status: 200, code: "invalid_response", isUncertain: true });
    expect(intakeFetch).toHaveBeenCalledTimes(2);

    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-disconnect", file),
    ).rejects.toMatchObject({ code: "network_error", isUncertain: true });
    expect(intakeFetch).toHaveBeenCalledTimes(3);
  });
});
