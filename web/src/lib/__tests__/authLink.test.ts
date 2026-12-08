import { describe, expect, it, vi } from "vitest";
import {
  confirmOperatorLink,
  INVALID_LINK_MESSAGE,
  UNCERTAIN_CONFIRM_MESSAGE,
  UNSUPPORTED_SERVER_MESSAGE,
  type AuthLinkEnv,
} from "../authLink";

function makeEnv(hash: string, fetchImpl: typeof fetch): {
  env: AuthLinkEnv;
  replaceState: ReturnType<typeof vi.fn>;
} {
  const replaceState = vi.fn();
  return {
    env: {
      location: {
        hash,
        href: `https://home.example:7420/${hash}`,
        pathname: "/",
        search: "",
      },
      history: {
        state: null,
        replaceState,
      },
      fetch: fetchImpl,
    },
    replaceState,
  };
}

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("confirmOperatorLink", () => {
  it("passes through non-redeem routes without calling fetch or replaceState", async () => {
    const fetchMock = vi.fn();
    const { env, replaceState } = makeEnv("#/sessions/abc", fetchMock as unknown as typeof fetch);
    const result = await confirmOperatorLink(env);
    expect(result).toEqual({ ok: true });
    expect(replaceState).not.toHaveBeenCalled();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("exchanges a one-time link, clears fragment first, and confirms exact cookie via /api/auth/status", async () => {
    const events: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      events.push(`fetch:${url}`);
      if (url.endsWith("/api/auth/exchange")) {
        expect(init?.method).toBe("POST");
        expect(init?.cache).toBe("no-store");
        expect(JSON.parse(String(init?.body))).toEqual({ id: "sess-1", code: "secret-code" });
        return jsonResponse({ ok: true, sessionId: "sess-1", label: "phone" });
      }
      expect(url.endsWith("/api/auth/status")).toBe(true);
      expect(init?.cache).toBe("no-store");
      return jsonResponse({
        authenticated: true,
        mode: "session",
        sessionId: "sess-1",
        cookieSessionId: "sess-1",
      });
    });
    const { env, replaceState } = makeEnv(
      "#/auth/redeem?id=sess-1&code=secret-code",
      fetchMock as unknown as typeof fetch,
    );
    replaceState.mockImplementation(() => {
      events.push("replaceState");
    });

    const result = await confirmOperatorLink(env);
    expect(result).toEqual({ ok: true });
    expect(events).toEqual([
      "replaceState",
      "fetch:https://home.example:7420/api/auth/exchange",
      "fetch:https://home.example:7420/api/auth/status",
    ]);
    expect(replaceState).toHaveBeenCalledWith(null, "", "/");
  });

  it("rejects valid 200 JSON when browser rejected Set-Cookie (no cookie, ambient auth, or other cookie)", async () => {
    for (const statusBody of [
      { authenticated: false, mode: "required" },
      { authenticated: true, mode: "loopback", sessionId: "" },
      { authenticated: true, mode: "trusted_lan", sessionId: "" },
      { authenticated: true, mode: "session", sessionId: "old-id", cookieSessionId: "old-id" },
      { authenticated: true, mode: "trusted_lan", sessionId: "", cookieSessionId: "old-id" },
    ]) {
      const fetchMock = vi
        .fn()
        .mockResolvedValueOnce(jsonResponse({ ok: true, sessionId: "sess-1", label: "phone" }))
        .mockResolvedValueOnce(jsonResponse(statusBody));
      const { env } = makeEnv(
        "#/auth/redeem?id=sess-1&code=secret-code",
        fetchMock as unknown as typeof fetch,
      );

      const result = await confirmOperatorLink(env);
      expect(result).toEqual({ ok: false, message: UNCERTAIN_CONFIRM_MESSAGE });
      expect(fetchMock).toHaveBeenCalledTimes(2);
    }
  });

  it("never falls back to /api/auth/status on explicit 4xx rejection", async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ code: "unauthorized" }, 401));
    const { env } = makeEnv(
      "#/auth/redeem?id=sess-1&code=expired-code",
      fetchMock as unknown as typeof fetch,
    );

    const result = await confirmOperatorLink(env);
    expect(result).toEqual({ ok: false, message: INVALID_LINK_MESSAGE });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("reports unsupported server on 404 from old server without falling back to status", async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ code: "not_found" }, 404));
    const { env } = makeEnv(
      "#/auth/redeem?id=sess-1&code=secret-code",
      fetchMock as unknown as typeof fetch,
    );

    const result = await confirmOperatorLink(env);
    expect(result).toEqual({ ok: false, message: UNSUPPORTED_SERVER_MESSAGE });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("distinguishes transient 5xx from 401/404 and does not call /api/auth/status", async () => {
    const fetchMock = vi.fn(async () => jsonResponse({ code: "internal_error" }, 503));
    const { env } = makeEnv(
      "#/auth/redeem?id=sess-1&code=secret-code",
      fetchMock as unknown as typeof fetch,
    );

    const result = await confirmOperatorLink(env);
    expect(result).toEqual({ ok: false, message: UNCERTAIN_CONFIRM_MESSAGE });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("on network uncertainty or unreadable 200 body confirms ONLY on matching cookieSessionId", async () => {
    const netFetch = vi
      .fn()
      .mockRejectedValueOnce(new TypeError("network error"))
      .mockResolvedValueOnce(
        jsonResponse({
          authenticated: true,
          mode: "session",
          sessionId: "sess-1",
          cookieSessionId: "sess-1",
        }),
      );
    const { env: netEnv } = makeEnv(
      "#/auth/redeem?id=sess-1&code=secret-code",
      netFetch as unknown as typeof fetch,
    );
    expect(await confirmOperatorLink(netEnv)).toEqual({ ok: true });
    expect(netFetch).toHaveBeenCalledTimes(2);

    const badBodyFetch = vi
      .fn()
      .mockResolvedValueOnce(new Response("truncated", { status: 200 }))
      .mockResolvedValueOnce(
        jsonResponse({
          authenticated: true,
          mode: "loopback",
          cookieSessionId: "sess-1",
        }),
      );
    const { env: badBodyEnv } = makeEnv(
      "#/auth/redeem?id=sess-1&code=secret-code",
      badBodyFetch as unknown as typeof fetch,
    );
    expect(await confirmOperatorLink(badBodyEnv)).toEqual({ ok: true });
    expect(badBodyFetch).toHaveBeenCalledTimes(2);
  });

  it("on network uncertainty rejects loopback, trusted_lan, and mismatched old cookie", async () => {
    for (const statusBody of [
      { authenticated: true, mode: "loopback", sessionId: "" },
      { authenticated: true, mode: "trusted_lan", sessionId: "" },
      { authenticated: true, mode: "session", sessionId: "other-id", cookieSessionId: "other-id" },
      { authenticated: true, mode: "trusted_lan", sessionId: "", cookieSessionId: "other-id" },
      { authenticated: false, mode: "required" },
    ]) {
      const fetchMock = vi
        .fn()
        .mockRejectedValueOnce(new TypeError("network error"))
        .mockResolvedValueOnce(jsonResponse(statusBody));
      const { env } = makeEnv(
        "#/auth/redeem?id=sess-1&code=secret-code",
        fetchMock as unknown as typeof fetch,
      );

      const result = await confirmOperatorLink(env);
      expect(result).toEqual({ ok: false, message: UNCERTAIN_CONFIRM_MESSAGE });
    }
  });

  it("rejects malformed new links without calling legacy redeem", async () => {
    for (const hash of ["#/auth/redeem?id=sess-1", "#/auth/redeem?code=only-code", "#/auth/redeem?"]) {
      const fetchMock = vi.fn();
      const { env } = makeEnv(hash, fetchMock as unknown as typeof fetch);
      const result = await confirmOperatorLink(env);
      expect(result).toEqual({ ok: false, message: INVALID_LINK_MESSAGE });
      expect(fetchMock).not.toHaveBeenCalled();
    }
  });

  it("supports legacy token= links via POST api/auth/redeem and never confirms via generic status", async () => {
    const okFetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      expect(String(input)).toBe("https://home.example:7420/api/auth/redeem");
      expect(JSON.parse(String(init?.body))).toEqual({ token: "legacy-tok" });
      return jsonResponse({ ok: true, sessionId: "legacy-1" });
    });
    const { env: okEnv } = makeEnv(
      "#/auth/redeem?token=legacy-tok",
      okFetch as unknown as typeof fetch,
    );
    expect(await confirmOperatorLink(okEnv)).toEqual({ ok: true });

    // Network failure on legacy link must NOT call /api/auth/status.
    const failFetch = vi.fn().mockRejectedValueOnce(new TypeError("network error"));
    const { env: failEnv } = makeEnv(
      "#/auth/redeem?token=legacy-tok",
      failFetch as unknown as typeof fetch,
    );
    expect(await confirmOperatorLink(failEnv)).toEqual({
      ok: false,
      message: UNCERTAIN_CONFIRM_MESSAGE,
    });
    expect(failFetch).toHaveBeenCalledTimes(1);
  });
});
