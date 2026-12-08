import { mount } from "svelte";
import "./app.css";
import App from "./App.svelte";

const target = document.getElementById("app");
if (!target) {
  throw new Error("Missing #app mount container");
}

async function confirmOperatorLink(): Promise<boolean> {
  const route = "#/auth/redeem?";
  if (!location.hash.startsWith(route)) return true;
  const token = new URLSearchParams(location.hash.slice(route.length)).get("token");
  history.replaceState(history.state, "", location.pathname + location.search);
  if (!token) return false;

  try {
    const response = await fetch(new URL("api/auth/redeem", location.href), {
      method: "POST",
      cache: "no-store",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ token }),
      signal: AbortSignal.timeout(5000),
    });
    if (response.ok) return true;
  } catch {
    // The cookie may already be set even if the response was unavailable.
  }
  try {
    const response = await fetch(new URL("api/auth/status", location.href), { cache: "no-store", signal: AbortSignal.timeout(3500) });
    if (!response.ok) return false;
    const status = await response.json() as { authenticated?: boolean };
    return status.authenticated === true;
  } catch {
    return false;
  }
}

void confirmOperatorLink().then((authenticated) => {
  if (authenticated) {
    mount(App, { target });
  } else {
    target.textContent = "Вход не подтверждён. Откройте действующую ссылку для входа.";
  }
});
