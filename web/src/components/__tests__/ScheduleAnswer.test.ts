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

async function setup(
  page: Schemas["SessionMessagesResponse"],
  patch?: (view: Schemas["SessionSchedules"]) => void,
) {
  const summary = { ...makeSession(), nodeId: "work", scheduleSeq: 10, queuedCount: 0, pendingDialogsCount: 0 };
  const view: Schemas["SessionSchedules"] = {
    nodeId: "work", sessionId: summary.id, nodeEpoch: "epoch", seq: 10, enabled: false,
    archived: false, playbooks: [], rules: [], reviewTargets: [],
    results: [{
      ruleId: "watch", reason: "Release", outcome: "changed", seq: 10, targetSessionId: "analysis",
      dueAt: "2027-01-01", checkedAt: "2027-01-01", analysis: {status: "completed", turnId: "turn"},
    }],
  };
  patch?.(view);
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
    expect(dialog.isConnected).toBe(true);
    expect(dialog.textContent).toContain("Не удалось добавить текст в черновик");
    button("Добавить в черновик")!.click();
    await flushAll();
    expect(add).toHaveBeenCalledTimes(2);
    expect(add.mock.calls[1]).toEqual(add.mock.calls[0]);
    expect(add).toHaveBeenLastCalledWith(
      "work",
      summary.id,
      "Цитата из фонового разбора\n> Первая\n> Вторая\n\n",
    );
  } finally { await unmount(component); }
});

it("puts the selected Git version into the working draft without reading or starting an analysis", async () => {
  const head = "1".repeat(40);
  const { component, add, dialog, read, summary } = await setup(reply, (view) => {
    view.results = [11, 10].map((seq) => ({
      ruleId: "watch", reason: "Release", outcome: "changed", seq, projectName: "One\nRepo",
      head: seq === 10 ? head : "9".repeat(40), dueAt: "2027-01-01", checkedAt: "2027-01-01",
    }));
  });
  try {
    const card = dialog.querySelector("#schedule-result-10")!;
    const insert = [...card.querySelectorAll("button")].find(b => b.textContent?.trim() === "Добавить версию в черновик");
    expect(add).not.toHaveBeenCalled();
    insert!.click();
    await flushAll();
    expect(add).toHaveBeenCalledWith("work", summary.id, `Версия из наблюдения\n> Git HEAD · One Repo · ${head} · #10\n\n`);
    expect(read).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});

it("adds exact selected Git project, full SHA and #seq to preview and quote even when reply omits SHA and rule HEAD moved on", async () => {
  const oldHead = "1111111111111111111111111111111111111111";
  const currentRuleHead = "9999999999999999999999999999999999999999";
  const replyWithoutSha: Schemas["SessionMessagesResponse"] = {
    ...reply,
    messages: [
      { seq: 15, kind: "message", role: "assistant", turnId: "turn-old", text: "Появился новый коммит.\nНужно проверить ветку.", createdAt: "2027-01-01" },
    ],
  };
  const { component, add, dialog, summary } = await setup(replyWithoutSha, (view) => {
    view.enabled = true;
    view.rules = [{
      id: "watch", sessionId: view.sessionId, revision: 5, state: "active",
      spec: { bindingId: "proj-1", reason: "Release", zone: "UTC", at: "2027-01-01T10:00", daily: false },
      watch: { initialHead: "0000000000000000000000000000000000000000", head: currentRuleHead, projectName: "CurrentRuleName", unavailable: false },
    }];
    view.results = [{
      ruleId: "watch", reason: "Release", outcome: "changed", seq: 12, targetSessionId: "analysis",
      projectName: "Untrusted\nRepo\u2028Name", head: oldHead,
      dueAt: "2027-01-01", checkedAt: "2027-01-01", analysis: { status: "completed", turnId: "turn-old" },
    }];
  });
  try {
    const historyCard = dialog.querySelector("#schedule-result-12")!;
    const cardButton = (name: string) => [...historyCard.querySelectorAll("button")].find(b => b.textContent?.trim() === name)!;
    expect(add).not.toHaveBeenCalled();

    cardButton("Показать разбор").click();
    await flushAll();

    // Preview shows exact selected result's sanitized project, FULL SHA, #seq, and no-code disclaimer, never current rule HEAD.
    expect(historyCard.textContent).toContain("Git HEAD · Untrusted Repo Name");
    expect(historyCard.textContent).toContain(oldHead);
    expect(historyCard.textContent).toContain("#12");
    expect(historyCard.textContent).not.toContain(currentRuleHead);
    expect(historyCard.textContent).not.toContain("CurrentRuleName");
    expect(historyCard.textContent).toContain("Pi видит название проекта и версии без кода. Проверьте изменения в рабочем разговоре.");
    expect(historyCard.textContent).toContain("другим агентам");
    expect(add).not.toHaveBeenCalled();

    cardButton("Добавить в черновик").click();
    await flushAll();
    expect(add).toHaveBeenLastCalledWith(
      "work",
      summary.id,
      `Цитата из фонового разбора\n> Git HEAD · Untrusted Repo Name · ${oldHead} · #12\n> Появился новый коммит.\n> Нужно проверить ветку.\n\n`,
    );
  } finally { await unmount(component); }
});

it("adds the selected inbox revision only on request, even after a newer version arrives", async () => {
  const { component, add, summary, dialog, button } = await setup(reply, view => {
    Object.assign(view.results[0]!, {
      playbook: { id: "p", version: 1, name: "Inbox", text: "Check" },
      object: { id: "T-1", version: "old\u2028version" }, updatedVersion: "latest",
    });
  });
  try {
    button("Показать разбор")!.click();
    await flushAll();
    const opt = dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    const source = "Заявка T-1 · версия old version · #10";
    expect(opt?.checked).toBe(false);
    expect(opt.labels?.[0]?.textContent).toContain(source);
    opt.click();
    await flushAll();
    button("Свернуть разбор")!.click();
    await flushAll();
    button("Показать разбор")!.click();
    await flushAll();
    const reopened = dialog.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
    expect(reopened.checked).toBe(false);
    reopened.click();
    await flushAll();
    expect(add).not.toHaveBeenCalled();
    button("Добавить в черновик")!.click();
    await flushAll();
    expect(add).toHaveBeenCalledWith("work", summary.id,
      "Цитата из фонового разбора\n> " + source + "\n> Первая\n> Вторая\n\n");
  } finally { await unmount(component); }
});

it("does not add Git metadata or no-code note for GitHub PR or inbox playbook results", async () => {
  const { component, add, summary } = await setup(reply, (view) => {
    view.results = [
      {
        ruleId: "pr-watch", reason: "PR", outcome: "changed", seq: 10, targetSessionId: "analysis",
        reviewUrl: "https://github.com/org/repo/pull/7",
        head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        dueAt: "2027-01-01", checkedAt: "2027-01-01", analysis: { status: "completed", turnId: "turn" },
      },
      {
        ruleId: "pb-rule", reason: "Inbox", outcome: "playbook", trigger: "inbox", seq: 11, targetSessionId: "analysis",
        projectName: "TasksProject",
        playbook: { id: "b1", name: "Triage", version: 1, text: "Check" },
        object: { id: "T-1", version: "1" },
        dueAt: "2027-01-01", checkedAt: "2027-01-01", analysis: { status: "completed", turnId: "turn" },
      },
    ];
  });
  try {
    for (const seq of [10, 11]) {
      const activeDialog = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
      const card = activeDialog.querySelector(`#schedule-result-${seq}`)!;
      const btn = (name: string) => [...card.querySelectorAll("button")].find(b => b.textContent?.trim() === name)!;
      btn("Показать разбор").click();
      await flushAll();
      expect(card.textContent).not.toContain("Pi видит название проекта и версии без кода");
      expect(btn("Добавить версию в черновик")).toBeUndefined();
      btn("Добавить в черновик").click();
      await flushAll();
      expect(add).toHaveBeenLastCalledWith(
        "work",
        summary.id,
        "Цитата из фонового разбора\n> Первая\n> Вторая\n\n",
      );
      document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
      await flushAll();
    }
  } finally { await unmount(component); }
});

it.each([
  { ...reply, nodeEpoch: "new" },
  { ...reply, sessionId: "sibling" },
  { ...reply, messages: [{ ...reply.messages[1]!, turnId: "later" }] },
  { ...reply, messages: [{ ...reply.messages[1]!, textTruncated: true }] },
  { ...reply, hasMore: true },
  {
    ...reply,
    messages: [
      reply.messages[0]!,
      { ...reply.messages[1]!, seq: 13, text: "Учтён срок." },
      { ...reply.messages[1]!, seq: 15, text: "Учтён срок. Сумма верна." },
    ],
  },
])("refuses a stale, mismatched, incomplete or ambiguous multi-block reply", async (page) => {
  const { component, add, button, dialog } = await setup(page);
  try {
    button("Показать разбор")!.click();
    await flushAll();
    expect(dialog.textContent).not.toContain("Первая");
    expect(dialog.textContent).not.toContain("Учтён срок.");
    expect(button("Добавить в черновик")).toBeUndefined();
    expect(dialog.textContent).toContain("Откройте ход");
    expect(add).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});

it("accepts a single authoritative reply (including legitimate repetition) when a later turn proves the turn boundary", async () => {
  const pageWithLaterTurn: Schemas["SessionMessagesResponse"] = {
    sessionId: "analysis", nodeEpoch: "epoch", lastSeq: 30, nextAfterSeq: 20, hasMore: true,
    messages: [
      { seq: 11, kind: "message", role: "user", turnId: "turn", text: "PRIVATE INPUT", createdAt: "2027-01-01" },
      { seq: 15, kind: "message", role: "assistant", turnId: "turn", text: "Товар АТовар А", createdAt: "2027-01-01" },
      { seq: 20, kind: "message", role: "user", turnId: "later", text: "IGNORE_LATER_REPLY", createdAt: "2027-01-01" },
    ],
  };
  const { component, add, button, dialog, summary } = await setup(pageWithLaterTurn);
  try {
    button("Показать разбор")!.click();
    await flushAll();
    expect(dialog.querySelector("blockquote")?.textContent).toBe("Товар АТовар А");
    expect(dialog.textContent).not.toContain("IGNORE_LATER_REPLY");
    button("Добавить в черновик")!.click();
    await flushAll();
    expect(add).toHaveBeenLastCalledWith("work", summary.id, "Цитата из фонового разбора\n> Товар АТовар А\n\n");
  } finally { await unmount(component); }
});
