export type AuthLinkResult =
  | { ok: true }
  | { ok: false; message: string };

export interface AuthLinkEnv {
  location: Pick<Location, "hash" | "href" | "pathname" | "search">;
  history: Pick<History, "state" | "replaceState">;
  fetch: typeof fetch;
}

export interface AuthBootstrapEnv extends AuthLinkEnv {
  location: Pick<Location, "hash" | "href" | "pathname" | "search" | "reload">;
  addEventListener: Window["addEventListener"];
  removeEventListener: Window["removeEventListener"];
}

export interface AuthBootstrapOptions {
  env?: AuthBootstrapEnv;
  hideUi: () => void;
  mountApp: () => void;
  showError: (message: string) => void;
}

const REDEEM_ROUTE = "#/auth/redeem?";

export function isOperatorAuthHash(hash: string): boolean {
  return hash.startsWith(REDEEM_ROUTE);
}

export function bootstrapOperatorApp(options: AuthBootstrapOptions): () => void {
  const env = options.env ?? window;
  let reloading = false;

  const handleHashChange = (event: Event): void => {
    if (!isOperatorAuthHash(env.location.hash)) {
      return;
    }
    event.stopImmediatePropagation?.();
    if (reloading) {
      return;
    }
    reloading = true;
    options.hideUi();
    env.location.reload();
  };

  env.addEventListener("hashchange", handleHashChange);

  void confirmOperatorLink(env).then((result) => {
    if (reloading || isOperatorAuthHash(env.location.hash)) {
      return;
    }
    if (result.ok) {
      options.mountApp();
    } else {
      options.showError(result.message);
    }
  });

  return () => {
    env.removeEventListener("hashchange", handleHashChange);
  };
}

export const INVALID_LINK_MESSAGE =
  "Ссылка для входа недействительна, просрочена, отозвана или уже использована. Откройте новую действующую ссылку для входа.";

export const UNCERTAIN_CONFIRM_MESSAGE =
  "Не удалось подтвердить вход по этой ссылке. Откройте действующую ссылку для входа.";

export const UNSUPPORTED_SERVER_MESSAGE =
  "Сервер не поддерживает одноразовые ссылки входа. Обновите сервер или откройте совместимую ссылку.";

interface ExchangeResponseBody {
  ok?: boolean;
  sessionId?: string;
}

interface AuthStatusBody {
  authenticated?: boolean;
  mode?: string;
  sessionId?: string;
  cookieSessionId?: string;
}

export async function confirmOperatorLink(env: AuthLinkEnv = window): Promise<AuthLinkResult> {
  if (!isOperatorAuthHash(env.location.hash)) {
    return { ok: true };
  }

  const params = new URLSearchParams(env.location.hash.slice(REDEEM_ROUTE.length));
  // Clear the fragment immediately before any network call. Note that Chromium may
  // still have recorded the initial navigation URL in browser history before JS runs.
  env.history.replaceState(env.history.state, "", env.location.pathname + env.location.search);

  if (params.has("id") || params.has("code")) {
    const id = (params.get("id") ?? "").trim();
    const code = (params.get("code") ?? "").trim();
    if (!id || !code) {
      return { ok: false, message: INVALID_LINK_MESSAGE };
    }
    return exchangeOneTimeLink(env, id, code);
  }

  const token = (params.get("token") ?? "").trim();
  if (!token) {
    return { ok: false, message: INVALID_LINK_MESSAGE };
  }
  return redeemLegacyLink(env, token);
}

async function exchangeOneTimeLink(
  env: AuthLinkEnv,
  expectedSessionId: string,
  code: string,
): Promise<AuthLinkResult> {
  let response: Response;
  try {
    response = await env.fetch(new URL("api/auth/exchange", env.location.href), {
      method: "POST",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id: expectedSessionId, code }),
      signal: AbortSignal.timeout(5000),
    });
  } catch {
    // Network uncertainty: confirm only if the server verifies an active cookie
    // matching this exact link session ID (never loopback, trusted_lan, or another cookie).
    return verifyExactSessionCookie(env, expectedSessionId);
  }

  if (!response.ok) {
    if (response.status === 404) {
      return { ok: false, message: UNSUPPORTED_SERVER_MESSAGE };
    }
    if (response.status >= 500) {
      return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
    }
    return { ok: false, message: INVALID_LINK_MESSAGE };
  }

  try {
    const body = (await response.json()) as ExchangeResponseBody;
    if (body?.ok !== true || body.sessionId !== expectedSessionId) {
      return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
    }
  } catch {
    // Response body unreadable after 200: still require exact active cookie confirmation.
    return verifyExactSessionCookie(env, expectedSessionId);
  }

  // Even a valid 200 JSON body does not prove the browser accepted Set-Cookie;
  // confirm the live session cookie with the exact link session ID via /api/auth/status.
  return verifyExactSessionCookie(env, expectedSessionId);
}

async function verifyExactSessionCookie(
  env: AuthLinkEnv,
  expectedSessionId: string,
): Promise<AuthLinkResult> {
  try {
    const response = await env.fetch(new URL("api/auth/status", env.location.href), {
      cache: "no-store",
      signal: AbortSignal.timeout(3500),
    });
    if (!response.ok) {
      return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
    }
    const status = (await response.json()) as AuthStatusBody;
    if (
      status?.authenticated === true &&
      typeof status.cookieSessionId === "string" &&
      status.cookieSessionId === expectedSessionId
    ) {
      return { ok: true };
    }
  } catch {
    // Fall through to explicit failure message.
  }
  return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
}

async function redeemLegacyLink(env: AuthLinkEnv, token: string): Promise<AuthLinkResult> {
  try {
    const response = await env.fetch(new URL("api/auth/redeem", env.location.href), {
      method: "POST",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token }),
      signal: AbortSignal.timeout(5000),
    });
    if (!response.ok) {
      if (response.status >= 500) {
        return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
      }
      return { ok: false, message: INVALID_LINK_MESSAGE };
    }
    const body = (await response.json()) as ExchangeResponseBody;
    if (body?.ok === true) {
      return { ok: true };
    }
    return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
  } catch {
    // Legacy links carry no expected session ID, so generic /api/auth/status must not
    // be used to confirm them (it could reflect loopback, trusted_lan, or another cookie).
    return { ok: false, message: UNCERTAIN_CONFIRM_MESSAGE };
  }
}
