import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NodeInfo } from "../../../gen/client.js";
import { CommandIntake, type IntakeAddress, type IntakeReceipt } from "../../../lib/commandIntake.svelte.js";
import { flushAll } from "../../__tests__/shellFixtures.js";
import CommandIntakeStatus from "../CommandIntakeStatus.svelte";

const node: NodeInfo = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  supportsCommandIntake: true,
  role: "node",
  state: "online",
  name: "Work",
  capabilities: [],
};

const addr1: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6031",
};

const addr2: IntakeAddress = {
  nodeId: "work",
  nodeEpoch: "epoch-1",
  commandId: "d8177e29-4f67-4bd7-aef8-0e9a745b6032",
};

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
  if (originalStorage) Object.defineProperty(window, "localStorage", originalStorage);
  else Reflect.deleteProperty(window, "localStorage");
});

describe("CommandIntakeStatus (Neon F3, F4, Sol F6, F7)", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
  });

  it("enforces >=44px mobile touch target classes, live region outside collapsed body, and single-notice count (Neon F3)", async () => {
    const intake = new CommandIntake(() => node, () => "Alpha task");
    const submit = vi.fn().mockRejectedValueOnce(new Error("offline"));
    const lookup = vi.fn();
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "stop_session",
      sessionId: "sess-alpha",
    }, addr1.commandId)).rejects.toThrow("offline");

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: {
        intake,
        onOpenSession: vi.fn(),
        isPhone: true,
      },
    });
    try {
      await flushAll();
      const root = host.querySelector('[data-testid="command-intake-status"]')!;
      expect(root).not.toBeNull();

      const toggle = root.querySelector("button[aria-expanded]") as HTMLButtonElement;
      expect(toggle).not.toBeNull();
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(toggle.className).toContain("intake-toggle-phone");

      // Single notice has a visible count signal and live region outside collapsed panel.
      const live = toggle.querySelector('[aria-live="polite"]');
      expect(live).not.toBeNull();
      expect(live?.textContent).toContain("Сверка команд");
      expect(live?.textContent).toContain("1");
      expect(root.querySelector("#command-intake-panel")).toBeNull();

      // Expand panel: all action buttons have 44x44 mobile classes.
      toggle.click();
      await flushAll();
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      const panel = root.querySelector("#command-intake-panel")!;
      expect(panel).not.toBeNull();
      const actionButtons = Array.from(panel.querySelectorAll("button"));
      expect(actionButtons.length).toBeGreaterThanOrEqual(3);
      for (const btn of actionButtons) {
        expect(btn.className).toContain("min-h-[44px]");
        expect(btn.className).toContain("min-w-[44px]");
      }
    } finally {
      unmount(component);
    }
  });

  it("distinguishes two repeat targets, hides prompt/secret content, and states CLI write honestly for direct input (Sol F6)", async () => {
    const titles: Record<string, string> = { "sess-a": "Deploy API" };
    const intake = new CommandIntake(() => node, (_n, sid) => titles[sid]);
    const submit = vi.fn()
      .mockRejectedValueOnce(new Error("offline"))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce({
        ...addr1,
        operation: "submit_input",
        sessionId: "sess-a",
        state: "applied",
        replayed: false,
        deliveryAttemptId: "att-1",
        deliveryState: "delivered",
      } satisfies IntakeReceipt);
    const lookup = vi.fn();
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "submit_input",
      sessionId: "sess-a",
      body: { mode: "send", text: "TOP_SECRET_PROMPT_VALUE" },
    }, addr1.commandId)).rejects.toThrow("offline");

    // Rename after freeze must not change the frozen label.
    titles["sess-a"] = "Late Renamed Title";

    await expect(intake.submit("work", {
      operation: "stop_session",
      sessionId: "sess-b-1234567890",
    }, addr2.commandId)).rejects.toThrow("offline");

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: { intake, onOpenSession: vi.fn() },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();

      const text = host.textContent ?? "";
      expect(text).not.toContain("TOP_SECRET_PROMPT_VALUE");
      expect(text).not.toContain("Late Renamed Title");

      const repeatButtons = Array.from(host.querySelectorAll("button")).filter((b) =>
        b.textContent?.includes("Повторить:"),
      );
      expect(repeatButtons).toHaveLength(2);
      expect(repeatButtons[0].textContent).toContain("Отправка ввода");
      expect(repeatButtons[0].textContent).toContain("Deploy API");
      expect(repeatButtons[1].textContent).toContain("Остановка задачи");
      expect(repeatButtons[1].textContent).toContain("задача 34567890");

      // Repeating first command settles as applied direct input -> honest CLI write message.
      repeatButtons[0].click();
      await vi.waitFor(() => {
        expect(host.textContent).toContain("запись ввода в CLI");
      });
    } finally {
      unmount(component);
    }
  });

  it("passes notice.address owner to revokeInvite for lost invitations (Neon F4)", async () => {
    const intake = new CommandIntake(() => node);
    const submit = vi.fn().mockRejectedValueOnce(new Error("offline"));
    const lookup = vi.fn().mockResolvedValueOnce({
      ...addr1,
      operation: "create_peer_invite",
      state: "applied",
      replayed: true,
      resultId: "inv-777",
    } satisfies IntakeReceipt);
    intake.configure({ submit, lookup, errorStatus: () => 0 });

    await expect(intake.submit("work", {
      operation: "create_peer_invite",
      body: { name: "Laptop" },
    }, addr1.commandId)).rejects.toThrow("offline");
    await vi.waitFor(() => expect(intake.notices[0]?.lostInviteId).toBe("inv-777"));

    const revokeInvite = vi.fn().mockResolvedValue(undefined);
    const component = mount(CommandIntakeStatus, {
      target: host,
      props: { intake, onOpenSession: vi.fn(), revokeInvite },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();
      const revokeBtn = Array.from(host.querySelectorAll("button")).find((b) =>
        b.textContent?.includes("Отозвать недоставленное приглашение"),
      )!;
      revokeBtn.click();
      await vi.waitFor(() => expect(revokeInvite).toHaveBeenCalledWith("inv-777", addr1));
    } finally {
      unmount(component);
    }
  });

  it("renders honest stale_epoch and terminal vs resolvable uncertain actions without repeat (Neon F2, Sol F7)", async () => {
    const currentNode: NodeInfo = { ...node, nodeEpoch: "epoch-2" };
    const intake = new CommandIntake(() => currentNode);
    const submit = vi.fn().mockRejectedValueOnce(new Error("drop"));
    const lookup = vi.fn().mockRejectedValueOnce({ status: 404 });
    intake.configure({
      submit,
      lookup,
      errorStatus: (err) => (typeof err === "object" && err && "status" in err ? Number(err.status) : 0),
    });

    window.localStorage.setItem(`zavod.command.v1.${JSON.stringify(Object.values(addr1))}`, "");
    intake.start();
    await vi.waitFor(() => expect(intake.notices[0]?.status).toBe("stale_epoch"));

    const component = mount(CommandIntakeStatus, {
      target: host,
      props: { intake, onOpenSession: vi.fn() },
    });
    try {
      await flushAll();
      (host.querySelector("button[aria-expanded]") as HTMLButtonElement).click();
      await flushAll();

      const text = host.textContent ?? "";
      expect(text).toContain("Поколение владельца изменилось");
      expect(text).toContain("не отменяет работу у владельца");
      const buttons = Array.from(host.querySelectorAll("#command-intake-panel button")).map(
        (b) => b.textContent?.trim(),
      );
      expect(buttons).toEqual(["Закрыть"]);

      // Clicking Закрыть removes the notice and clears localStorage.
      (host.querySelector("#command-intake-panel button") as HTMLButtonElement).click();
      await flushAll();
      expect(intake.notices).toEqual([]);
      expect(window.localStorage.length).toBe(0);
    } finally {
      unmount(component);
      intake.destroy();
    }
  });
});
