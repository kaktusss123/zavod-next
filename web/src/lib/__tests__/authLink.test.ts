import { describe, expect, it, vi } from "vitest";
import {
  bootstrapOperatorApp,
  confirmOperatorLink,
  INVALID_LINK_MESSAGE,
  isOperatorAuthHash,
  UNCERTAIN_CONFIRM_MESSAGE,
  UNSUPPORTED_SERVER_MESSAGE,
  type AuthBootstrapEnv,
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

function makeBootstrapEnv(initialHash: string, fetchImpl: typeof fetch): {
  env: AuthBootstrapEnv;
  target: EventTarget;
  reload: ReturnType<typeof vi.fn>;
  replaceState: ReturnType<typeof vi.fn>;
  setHash: (nextHash: string) => void;
} {
  const target = new EventTarget();
  const reload = vi.fn();
  const replaceState = vi.fn((_state: unknown, _title: string, url?: string | URL | null) => {
    const next = typeof url === "string" ? url : "";
    const hashIdx = next.indexOf("#");
    location.hash = hashIdx >= 0 ? next.slice(hashIdx) : "";
    location.href = `https://home.example:7420/${location.hash}`;
  });
  const location = {
    hash: initialHash,
    href: `https://home.example:7420/${initialHash}`,
    pathname: "/",
    search: "",
    reload,
  };
  return {
    env: {
      location,
      history: { state: null, replaceState },
      fetch: fetchImpl,
      addEventListener: target.addEventListener.bind(target) as Window["addEventListener"],
      removeEventListener: target.removeEventListener.bind(target) as Window["removeEventListener"],
    },
    target,
    reload,
    replaceState,
    setHash(nextHash: string) {
      location.hash = nextHash;
      location.href = `https://home.example:7420/${nextHash}`;
    },
  };
}

describe("bootstrapOperatorApp hashchange reload boundary", () => {
  it.each([
    ["one-time link", "#/auth/redeem?id=sess-2&code=secret-2"],
    ["legacy link", "#/auth/redeem?token=legacy-2"],
  ])("hides running UI, stops propagation, and reloads on %s hashchange without in-place fetch", async (_label, authHash) => {
    const events: string[] = [];
    const fetchMock = vi.fn();
    const { env, target, reload, setHash } = makeBootstrapEnv("", fetchMock as unknown as typeof fetch);
    reload.mockImplementation(() => {
      events.push("reload");
    });

    const mountApp = vi.fn(() => {
      events.push("mountApp");
    });
    const hideUi = vi.fn(() => {
      events.push("hideUi");
    });
    const showError = vi.fn();

    const cleanup = bootstrapOperatorApp({ env, hideUi, mountApp, showError });
    const downstreamListener = vi.fn();
    target.addEventListener("hashchange", downstreamListener);

    try {
      await Promise.resolve();
      expect(mountApp).toHaveBeenCalledTimes(1);

      // Normal session hash does not reload or block downstream listeners.
      setHash("#/nodes/n1/sessions/s1");
      target.dispatchEvent(new Event("hashchange"));
      expect(isOperatorAuthHash(env.location.hash)).toBe(false);
      expect(hideUi).not.toHaveBeenCalled();
      expect(reload).not.toHaveBeenCalled();
      expect(downstreamListener).toHaveBeenCalledTimes(1);

      // Auth hashchange hides UI before reload and suppresses downstream listeners.
      setHash(authHash);
      target.dispatchEvent(new Event("hashchange"));
      expect(events).toEqual(["mountApp", "hideUi", "reload"]);
      expect(downstreamListener).toHaveBeenCalledTimes(1);
      expect(fetchMock).not.toHaveBeenCalled();
      expect(showError).not.toHaveBeenCalled();
    } finally {
      cleanup();
    }
  });

  it("drops late Link 1 exchange results when Link 2 arrives on hashchange before Link 1 settles", async () => {
    let resolveExchange!: (resp: Response) => void;
    const fetchMock = vi
      .fn()
      .mockImplementationOnce(() => new Promise<Response>((resolve) => { resolveExchange = resolve; }))
      .mockResolvedValueOnce(
        jsonResponse({
          authenticated: true,
          mode: "session",
          sessionId: "sess-1",
          cookieSessionId: "sess-1",
        }),
      );

    const { env, target, reload, setHash } = makeBootstrapEnv(
      "#/auth/redeem?id=sess-1&code=code-1",
      fetchMock as unknown as typeof fetch,
    );
    const hideUi = vi.fn();
    const mountApp = vi.fn();
    const showError = vi.fn();

    const cleanup = bootstrapOperatorApp({ env, hideUi, mountApp, showError });
    try {
      expect(fetchMock).toHaveBeenCalledTimes(1);

      // Link 2 arrives while Link 1's POST /api/auth/exchange is still in flight.
      setHash("#/auth/redeem?id=sess-2&code=code-2");
      target.dispatchEvent(new Event("hashchange"));
      expect(hideUi).toHaveBeenCalledTimes(1);
      expect(reload).toHaveBeenCalledTimes(1);

      // Link 1's late 200 + status must not mount App or show an error.
      resolveExchange(jsonResponse({ ok: true, sessionId: "sess-1" }));
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();

      expect(mountApp).not.toHaveBeenCalled();
      expect(showError).not.toHaveBeenCalled();
    } finally {
      cleanup();
    }
  });
});
