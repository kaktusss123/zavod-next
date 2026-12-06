import { describe, expect, it, vi } from "vitest";
import { createApiClient, type AttachmentRef } from "../../gen/client.js";
import {
  ApiError,
  createZavodApi,
  supportsFirstSendRecovery,
} from "../api.js";
import {
  validateCreateSessionResponse,
  validateSubmitInputResponse,
} from "../firstSendApi.js";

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

describe("First-send recovery API client", () => {
  it("checks supportsFirstSendRecovery strictly from explicit NodeInfo flag", () => {
    expect(supportsFirstSendRecovery({ supportsFirstSendRecovery: true })).toBe(true);
    expect(supportsFirstSendRecovery({ supportsFirstSendRecovery: false })).toBe(false);
    expect(supportsFirstSendRecovery({})).toBe(false);
    expect(supportsFirstSendRecovery(undefined)).toBe(false);
    expect(supportsFirstSendRecovery(null)).toBe(false);
  });

  it("calls the 4 GET recovery endpoints and PUT idempotent upload without altering legacy POST", async () => {
    const clientFetch = vi.fn(async (request: Request): Promise<Response> => {
      const url = new URL(request.url);
      if (url.pathname === "/api/nodes/work-mac/known-projects") {
        expect(request.method).toBe("GET");
        return Response.json({ paths: ["/srv/repo-a", "/srv/repo-b"] });
      }
      if (url.pathname === "/api/nodes/work-mac/creation-receipts/cmd-create-1") {
        expect(request.method).toBe("GET");
        return Response.json({ sessionId: "sess-1" });
      }
      if (url.pathname === "/api/nodes/work-mac/sessions/sess-1/input-receipts/cmd-in-1") {
        expect(request.method).toBe("GET");
        return Response.json({
          sessionId: "sess-1",
          deliveryAttemptId: "att-1",
          deliveryState: "dispatching",
        });
      }
      if (url.pathname === "/api/nodes/work-mac/sessions/sess-1/uploads/up-1") {
        expect(request.method).toBe("GET");
        return Response.json(makeAttachment("up-1"));
      }
      return new Response("not found", { status: 404 });
    });

    const uploadFetch = vi.fn<typeof fetch>(async (input, init) => {
      expect(String(input)).toBe(
        "https://hub.example/api/nodes/work-mac/sessions/sess-1/uploads/up-1",
      );
      expect(init?.method).toBe("PUT");
      expect(init?.body).toBeInstanceOf(FormData);
      return Response.json(makeAttachment("up-1"));
    });

    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example/",
      uploadFetch,
    );

    await expect(api.listKnownProjects("work-mac")).resolves.toEqual({
      paths: ["/srv/repo-a", "/srv/repo-b"],
    });
    await expect(
      api.getCreationReceipt("work-mac", "cmd-create-1"),
    ).resolves.toEqual({ sessionId: "sess-1" });
    await expect(
      api.getInputReceipt("work-mac", "sess-1", "cmd-in-1"),
    ).resolves.toEqual({
      sessionId: "sess-1",
      deliveryAttemptId: "att-1",
      deliveryState: "dispatching",
    });
    await expect(
      api.getSessionUpload("work-mac", "sess-1", "up-1"),
    ).resolves.toEqual(makeAttachment("up-1"));

    const file = new File(["hello"], "notes.txt", { type: "text/plain" });
    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-1", file),
    ).resolves.toEqual(makeAttachment("up-1"));

    expect(clientFetch).toHaveBeenCalledTimes(4);
    expect(uploadFetch).toHaveBeenCalledTimes(1);
  });

  it("treats network errors, proxy 502/504, and malformed 2xx responses as uncertain without auto-retry", async () => {
    const clientFetch = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValueOnce(new Response("bad gateway", { status: 502 }))
      .mockResolvedValueOnce(new Response("gateway timeout", { status: 504 }))
      .mockRejectedValueOnce(new TypeError("socket closed"))
      .mockResolvedValueOnce(Response.json({ sessionId: "" }))
      .mockResolvedValueOnce(
        Response.json({
          sessionId: "wrong-session",
          deliveryAttemptId: "att-1",
          deliveryState: "delivered",
        }),
      )
      .mockResolvedValueOnce(
        Response.json({
          commandId: "wrong-cmd",
          created: true,
          session: { id: "sess-1" },
        }),
      )
      .mockResolvedValueOnce(
        Response.json({
          commandId: "in-1",
          mode: "queue",
          accepted: true,
          replayed: false,
        }),
      );

    const uploadFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(Response.json(makeAttachment("other-id")))
      .mockResolvedValueOnce(new Response("not-json", { status: 200 }));

    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example",
      uploadFetch,
    );

    await expect(
      api.createSession("work-mac", "cmd-1", { harness: "codex" }),
    ).rejects.toMatchObject({ status: 502, isUncertain: true });

    await expect(
      api.createSession("work-mac", "cmd-1", { harness: "codex" }),
    ).rejects.toMatchObject({ status: 504, isUncertain: true });

    await expect(
      api.submitInput("work-mac", "sess-1", "in-1", { mode: "send", text: "hi" }),
    ).rejects.toMatchObject({ code: "network_error", isUncertain: true });

    await expect(
      api.getCreationReceipt("work-mac", "cmd-1"),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    await expect(
      api.getInputReceipt("work-mac", "sess-1", "in-1"),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    await expect(
      api.createSession("work-mac", "cmd-1", { harness: "codex" }),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    await expect(
      api.submitInput("work-mac", "sess-1", "in-1", { mode: "send", text: "hi" }),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    const file = new File(["hello"], "notes.txt", { type: "text/plain" });
    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-1", file),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    await expect(
      api.putSessionUpload("work-mac", "sess-1", "up-1", file),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });

    expect(clientFetch).toHaveBeenCalledTimes(7);
    expect(uploadFetch).toHaveBeenCalledTimes(2);
  });

  it("distinguishes 404, 403, and 409 as non-uncertain structured ApiError values", async () => {
    const clientFetch = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValueOnce(
        Response.json({ code: "not_found", message: "missing" }, { status: 404 }),
      )
      .mockResolvedValueOnce(
        Response.json({ code: "forbidden", message: "tampered" }, { status: 403 }),
      )
      .mockResolvedValueOnce(
        Response.json(
          {
            code: "conflict",
            message: "conflict: session is busy",
            details: { reason: "session_busy" },
          },
          { status: 409 },
        ),
      );
    const uploadFetch = vi.fn<typeof fetch>().mockResolvedValueOnce(
      Response.json({ code: "conflict", message: "different bytes" }, { status: 409 }),
    );
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example", fetch: clientFetch }),
      "https://hub.example",
      uploadFetch,
    );

    await expect(
      api.getCreationReceipt("work-mac", "cmd-1"),
    ).rejects.toMatchObject({
      status: 404,
      isNotFound: true,
      isUncertain: false,
    } satisfies Partial<ApiError>);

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

  it("returns narrow validated projections without leaking unvalidated fields and validates legacy POST upload", async () => {
    const created = validateCreateSessionResponse(
      {
        commandId: "cmd-1",
        created: true,
        session: { id: "sess-1", status: 12345, extraField: "unvalidated" },
        unexpectedRoot: true,
      },
      "cmd-1",
    );
    expect(created).toEqual({
      ok: true,
      value: { commandId: "cmd-1", created: true, session: { id: "sess-1" } },
    });

    const submitted = validateSubmitInputResponse(
      {
        commandId: "in-1",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
        seq: 7,
        queuedMessage: { corrupted: true },
      },
      "in-1",
      "send",
    );
    expect(submitted).toEqual({
      ok: true,
      value: {
        commandId: "in-1",
        mode: "send",
        accepted: true,
        replayed: false,
        deliveryAttemptId: "del-1",
        deliveryState: "delivered",
      },
    });

    const uploadFetch = vi
      .fn<typeof fetch>()
      .mockResolvedValueOnce(Response.json({ id: "up-post" }))
      .mockResolvedValueOnce(new Response("not-json", { status: 200 }));
    const api = createZavodApi(
      createApiClient({ baseUrl: "https://hub.example" }),
      "https://hub.example",
      uploadFetch,
    );
    const file = new File(["ok"], "notes.txt", { type: "text/plain" });
    await expect(
      api.uploadSessionFile("work-mac", "sess-1", file),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });
    await expect(
      api.uploadSessionFile("work-mac", "sess-1", file),
    ).rejects.toMatchObject({ code: "invalid_response", isUncertain: true });
  });
});
