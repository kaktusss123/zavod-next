import { mount, unmount } from "svelte";
import { expect, it, vi } from "vitest";
import type { Schemas } from "../../gen/client.js";
import SessionSchedules from "../feed/SessionSchedules.svelte";
import { flushAll, makeSession } from "./shellFixtures.js";

const reply = {
  sessionId: "analysis", nodeEpoch: "epoch", lastSeq: 15, nextAfterSeq: 15, hasMore: false,
  messages: [
    { seq: 11, kind: "message", role: "user", turnId: "turn", text: "PRIVATE INPUT", createdAt: "2027-01-01" },
    { seq: 15, kind: "message", role: "assistant", turnId: "turn", text: "Первая\nВторая", createdAt: "2027-01-01" },
  ],
} satisfies Schemas["SessionMessagesResponse"];

async function setup(page: Schemas["SessionMessagesResponse"]) {
  const summary = { ...makeSession(), nodeId: "work", scheduleSeq: 10, queuedCount: 0, pendingDialogsCount: 0 };
  const view: Schemas["SessionSchedules"] = {
    nodeId: "work", sessionId: summary.id, nodeEpoch: "epoch", seq: 10, enabled: false,
    archived: false, playbooks: [], rules: [], reviewTargets: [],
    results: [{
      ruleId: "watch", reason: "Release", outcome: "changed", seq: 10, targetSessionId: "analysis",
      dueAt: "2027-01-01", checkedAt: "2027-01-01", analysis: {status: "completed", turnId: "turn"},
    }],
  };
  const add = vi.fn(() => true);
  const read = vi.fn(async () => page);
  const component = mount(SessionSchedules, {target: document.body, props: {
    api: { getSessionSchedules: async () => view, getScheduleMessages: read },
    summary, epoch: "epoch", owner: "Work", online: true, compact: false, onQuote: add,
  }});
  await flushAll();
  document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
  await flushAll();
  const dialog = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
  const button = (name: string) => [...dialog.querySelectorAll("button")].find(b => b.textContent?.trim() === name);
  return { component, add, button, dialog, read, summary };
}

it("previews only the selected answer and inserts a quotation only after an explicit choice", async () => {
  const { component, add, button, dialog, read, summary } = await setup(reply);
  try {
    expect(read).not.toHaveBeenCalled();
    button("Показать разбор")!.click();
    await flushAll();
    expect(read).toHaveBeenCalledWith("work", "analysis", 10);
    expect(dialog.textContent).toContain("Первая");
    expect(dialog.textContent).not.toContain("PRIVATE INPUT");
    expect(dialog.textContent).toContain("другим агентам");
    expect(add).not.toHaveBeenCalled();
    add.mockReturnValueOnce(false);
    button("Добавить в черновик")!.click();
    await flushAll();
    expect(dialog.textContent).toContain("Не удалось добавить цитату");
    button("Добавить в черновик")!.click();
    await flushAll();
    expect(add).toHaveBeenLastCalledWith("work", summary.id, expect.stringContaining("> Первая\n> Вторая"));
  } finally { await unmount(component); }
});

it.each([
  { ...reply, nodeEpoch: "new" },
  { ...reply, sessionId: "sibling" },
  { ...reply, messages: [{ ...reply.messages[1]!, turnId: "later" }] },
  { ...reply, messages: [{ ...reply.messages[1]!, textTruncated: true }] },
])("refuses a stale, mismatched or incomplete reply", async (page) => {
  const { component, add, button, dialog } = await setup(page);
  try {
    button("Показать разбор")!.click();
    await flushAll();
    expect(dialog.textContent).not.toContain("Первая");
    expect(button("Добавить в черновик")).toBeUndefined();
    expect(dialog.textContent).toContain("Откройте ход");
    expect(add).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});
