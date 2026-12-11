import { mount, unmount } from "svelte";
import { afterEach, expect, it, vi } from "vitest";
import OperatorApp from "../../OperatorApp.svelte";
import { ApiError } from "../../lib/api.js";
import * as app from "../../stores/app.svelte.js";
import { createTestStores, flushAll } from "./shellFixtures.js";

afterEach(() => {
  vi.restoreAllMocks();
});

it("replaces the workspace with pairing instructions and stops reconnects on 401", async () => {
  const stores = createTestStores({
    listNodes: vi.fn().mockRejectedValue(new ApiError(401, "unauthorized", "Unauthorized")),
  });
  vi.spyOn(stores.ws, "connect").mockImplementation(() => {});
  const destroy = vi.spyOn(stores, "destroy");
  vi.spyOn(app, "createAppStores").mockReturnValue(stores);
  const target = document.createElement("div");
  document.body.appendChild(target);
  const view = mount(OperatorApp, { target });
  try {
    await flushAll();
    expect(target.textContent).toContain("Вход в Завод");
    expect(target.textContent).toContain("QR-код");
    expect(target.querySelector('[data-testid="app-shell"]')).toBeNull();
    expect(destroy).toHaveBeenCalledTimes(1);
  } finally {
    await unmount(view);
    target.remove();
  }
});
