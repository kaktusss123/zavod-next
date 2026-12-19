import { mount, unmount } from "svelte";
import { fromStore, writable } from "svelte/store";
import { expect, it, vi } from "vitest";
import type { Schemas, SessionSummary } from "../../gen/client.js";
import SessionSchedules from "../feed/SessionSchedules.svelte";
import { flushAll, makeSession } from "./shellFixtures.js";

const summary: SessionSummary = {
  ...makeSession(), nodeId: "work", scheduleSeq: 7, queuedCount: 0, pendingDialogsCount: 0,
};

async function open(online = true, seq: number | null = 7, epoch = "v1", hasScheduleSession?: (node: string, id: string) => boolean) {
  const view: Schemas["SessionSchedules"] = {
    nodeId: "work", sessionId: summary.id, nodeEpoch: epoch, seq: 7, enabled: false,
    archived: false, playbooks: [], rules: [], results: [], reviewTargets: [],
  };
  const source = writable({ ...summary, scheduleSeq: seq ?? undefined });
  const current = fromStore(source);
  const api = {
    getSessionSchedules: vi.fn(async () => structuredClone(view)),
    changeSchedule: vi.fn(async () => { view.enabled = true; }),
  };
  const component = mount(SessionSchedules, {
    target: document.body,
    props: { api, get summary() { return current.current; }, epoch: "v1", owner: "Work", online, compact: true, hasScheduleSession },
  });
  await flushAll();
  expect(api.getSessionSchedules).not.toHaveBeenCalled();
  document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
  await flushAll();
  const dialog = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
  const refresh = async () => {
    view.seq++;
    source.set({ ...summary, scheduleSeq: view.seq });
    await flushAll();
  };
  const button = (name: string) => [...dialog.querySelectorAll("button")].find((b) => b.textContent?.trim() === name)!;
  return { api, dialog, component, view, refresh, button };
}

it("binds analysis to the offered plan, shows refusals and keeps the restriction after withdrawal", async () => {
  const { api, dialog, component, view, refresh, button } = await open();
  try {
    view.enabled = true;
    view.supportsWatch = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:1234", instruction: "Explain the change" };
    view.rules = [{ id: "watch", sessionId: summary.id, revision: 1, state: "active",
      spec: { bindingId: "project", reason: "Observe", zone: "UTC", at: "10:00", daily: false },
      watch: { initialHead: "A", head: "B", projectName: "repo", unavailable: false }, analysisPlan: "approved-plan" }];
    await refresh();
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(dialog.textContent).toContain("без инструментов");
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "approve_analysis", expectedSeq: 8, ruleId: "watch", plan: "approved-plan", limit: 1,
    });
    view.analysisOnly = true;
    view.rules[0]!.analysis = { limit: 1, remaining: 1, revoked: false };
    view.results = [{ ruleId: "watch", reason: "Observe", outcome: "changed", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      analysis: { status: "blocked", reason: "source_changed" } }];
    await refresh();
    expect(dialog.textContent).toContain("версия изменилась");
    button("Отключить разборы").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, { action: "revoke_analysis", expectedSeq: 9, ruleId: "watch" });
    view.enabled = false;
    view.rules[0]!.analysis.revoked = true;
    await refresh();
    expect(dialog.textContent).toContain("Только анализ");
  } finally {
    await unmount(component);
  }
});

it("keeps each approval limit local to its plan and shows one status for an analysed version", async () => {
  const { api, dialog, component, view, refresh, button } = await open();
  try {
    view.enabled = view.analysisOnly = view.supportsWatch = true;
    view.analysisTarget = { modelId: "pi", thinkingLevel: "high", endpoint: "local", instruction: "Observe" };
    view.rules = ["one", "two"].map((id) => ({
      id, sessionId: summary.id, revision: 1, state: "active", alert: "changed",
      spec: { bindingId: id, reason: id, zone: "UTC", at: "10:00", daily: false },
      watch: { initialHead: "A", head: "B", projectName: id, unavailable: false }, analysisPlan: "plan-" + id,
    }));
    view.results = [{ ruleId: "one", reason: "one", outcome: "changed", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      analysis: { status: "uncertain" } }];
    await refresh();
    const inputs = () => [...dialog.querySelectorAll<HTMLInputElement>('input[type="number"]')];
    const edit = async (value: string) => {
      const input = inputs()[0]!;
      input.value = value;
      input.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();
    };
    await edit("6");
    expect(inputs().map((i) => i.value)).toEqual(["6", "1"]);
    expect(dialog.textContent).not.toContain("потеряют доступ");
    expect(dialog.textContent?.match(/Новая версия/g)).toHaveLength(1);
    expect(dialog.textContent).toContain("Исход неизвестен");
    await edit("");
    expect(inputs()[0]!.value).toBe("");
    expect(dialog.textContent).not.toContain("NaN");
    await edit("6");
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "approve_analysis", expectedSeq: 8, ruleId: "two", plan: "plan-two", limit: 1,
    });
    view.rules[0]!.analysisPlan = "replacement";
    await refresh();
    expect(inputs().map((i) => i.value)).toEqual(["1", "1"]);
  } finally {
    await unmount(component);
  }
});

it("requires explicit operator consent and uses the schedule revision from the owner", async () => {
  const { component, api, dialog } = await open();
  try {
    expect(api.getSessionSchedules).toHaveBeenCalledWith("work", summary.id);
    expect(dialog.textContent).not.toContain("Новое поручение");
    const grant = [...dialog.querySelectorAll("button")].find((b) => b.textContent?.includes("Включить поручения"));
    grant!.click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, { action: "enable", expectedSeq: 7 });
    expect(dialog.textContent).toContain("Новое поручение");
  } finally {
    await unmount(component);
  }
});

it.each([
  [false, 7, "Нет связи"],
  [true, null, "поручения недоступны"],
] as const)("does not read offline or unsupported sessions (%s, %s)", async (online, seq, message) => {
  const { component, api, dialog } = await open(online, seq);
  try {
    expect(dialog.textContent).toContain(message);
    expect(api.getSessionSchedules).not.toHaveBeenCalled();
  } finally {
    await unmount(component);
  }
});

it.each([false, true])("keeps input across a check and guards concurrent edits (editing = %s)", async (editing) => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = true;
    const spec = { reason: "initial", zone: "UTC", at: "08:00", daily: true };
    view.rules.push({ id: "daily", sessionId: summary.id, revision: 7, state: "active", spec });
    await refresh();
    button(editing ? "Изменить" : "Новое поручение").click();
    await flushAll();
    const reason = dialog.querySelector<HTMLInputElement>("input[maxlength]")!;
    reason.value = "local";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    await refresh();
    expect(reason.value).toBe("local");
    expect(button("Сохранить").disabled).toBe(false);
    if (editing) {
      spec.reason = "remote";
      view.rules[0].revision++;
      await refresh();
      expect(button("Сохранить").disabled).toBe(true);
      expect(dialog.textContent).toContain("remote");
      expect(reason.value).toBe("local");
      expect(api.changeSchedule).not.toHaveBeenCalled();
      button("Оставить мои правки").click();
      await flushAll();
    }
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, expect.objectContaining({
      expectedSeq: view.seq, action: editing ? "edit" : "create", spec: expect.objectContaining({ reason: "local" }),
    }));
  } finally {
    await unmount(component);
  }
});

it("shows active rules before alerts and renders a single history card for a quiet success", async () => {
  const { component, dialog, view, refresh } = await open();
  try {
    view.enabled = true;
    const spec = { reason: "source failed", at: "2099-01-01T11:00", zone: "UTC", daily: false };
    view.rules = [
      { id: "failed", revision: 6, sessionId: summary.id, state: "completed", spec, alert: "unavailable" },
      { id: "quiet", revision: 5, sessionId: summary.id, state: "completed", spec: { ...spec, reason: "quiet" } },
      { id: "active", revision: 4, sessionId: summary.id, state: "active", spec: { ...spec, reason: "pending" } },
    ];
    const stamp = "2026-01-01T10:00:00Z";
    view.results = [{ ruleId: "quiet", reason: "quiet", outcome: "reviewed", dueAt: stamp, checkedAt: stamp }];
    await refresh();
    const cards = dialog.querySelectorAll("section");
    expect(cards).toHaveLength(3);
    expect(cards[0].textContent).toContain("pending");
    expect(cards[1].textContent).toContain("Не удалось проверить ревью");
    expect(cards[1].textContent).not.toContain("Выполнено");
    expect(cards[2].textContent).toContain("Ревью получено");
  } finally {
    await unmount(component);
  }
});

it("does not offer a watch or advertise its permissions on a legacy owner", async () => {
  const { component, dialog, view, refresh, button } = await open();
  try {
    expect(dialog.textContent).not.toContain("Git HEAD");
    expect(dialog.textContent).not.toContain("HEAD присоединённых проектов");
    view.enabled = true;
    await refresh();
    expect(button("Новое поручение")).toBeDefined();
    expect(button("Следить за изменениями")).toBeUndefined();
    view.supportsWatch = true;
    await refresh();
    expect(button("Следить за изменениями")).toBeDefined();
  } finally {
    await unmount(component);
  }
});

it.each(["git", "review"])("explains a lost %s target while editing a watch", async (kind) => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = true;
    const reviewUrl = "https://github.com/example/project/pull/11";
    const git = kind === "git";
    view.gitTargets = [{ bindingId: "repo", name: "app" }];
    view.reviewTargets = [reviewUrl];
    const nextAt = "2099-01-01T11:00:00Z";
    const spec = {
      reason: "release", at: "2099-01-01T11:00", zone: "UTC", daily: false,
      ...(git ? { bindingId: "repo" } : { reviewUrl }),
    };
    const watch = { initialHead: "A", head: "A", projectName: git ? "app" : undefined, unavailable: false };
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", spec, watch, nextAt }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    const target = dialog.querySelector("select")!;
    expect(target.value).toBe(git ? "repo" : reviewUrl);
    view.gitTargets = [];
    view.reviewTargets = [];
    await refresh();
    expect(target.disabled).toBe(true);
    expect(target.selectedOptions[0]?.textContent).toContain(git ? "app" : "project/pull/11");
    expect(target.selectedOptions[0]?.disabled).toBe(true);
    expect(button("Сохранить").disabled).toBe(true);
    expect(dialog.querySelector('[role="alert"]')?.textContent).toContain("новое наблюдение");
    expect(dialog.textContent).not.toContain("Выберите другой объект");
    expect(api.changeSchedule).not.toHaveBeenCalled();
  } finally {
    await unmount(component);
  }
});

it("addresses a hidden version after cancellation independently of a newer signal", async () => {
  const { component, dialog, api, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = true;
    const spec = { reason: "release", at: "2099-01-01T11:00", zone: "UTC", daily: false, bindingId: "project" };
    const watch = { initialHead: "A", head: "C", projectName: "app", unavailable: false };
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "cancelled", spec, watch, alert: "changed" }];
    const stamp = "2026-01-01T10:00:00Z";
    const result = { ruleId: "w", reason: "release", dueAt: stamp, startedAt: stamp, checkedAt: stamp, outcome: "changed" } as const;
    view.results = [
      { ...result, seq: 6, versions: [{ id: "C" }] },
      { ...result, seq: 5, versions: [{ id: "B" }], hidden: true },
    ];
    await refresh();
    expect(button("Проверить сейчас")).toBeUndefined();
    const actions = [...dialog.querySelectorAll("button")];
    expect(actions.filter((b) => b.textContent?.trim() === "Скрыть сигнал")).toHaveLength(1);
    actions.filter((b) => b.textContent?.trim() === "Отметить проверенной")[1].click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "ack", expectedSeq: view.seq, ruleId: "w", resultSeq: 5, versionId: "B",
    });
    button("Скрыть сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", expectedSeq: view.seq, ruleId: "w", resultSeq: 6,
    });
  } finally {
    await unmount(component);
  }
});

it("rejects a stale owner even when the session ID matches", async () => {
  const { component, dialog } = await open(true, 7, "old-epoch");
  try {
    expect(dialog.textContent).toContain("Не удалось получить состояние");
    expect(dialog.textContent).not.toContain("Включить поручения");
  } finally {
    await unmount(component);
  }
});

it("keeps the local instruction through successive conflicts and requires a separate save", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.supportsPlaybooks = true;
    const book = { id: "p", name: "Daily", text: "Summarize", version: 1 };
    view.playbooks = [book];
    await refresh();
    button("Изменить текст").click();
    await flushAll();
    const input = dialog.querySelector("textarea")!;
    input.value = "My changes";
    input.dispatchEvent(new Event("input", { bubbles: true }));
    for (const version of [2, 3]) {
      view.playbooks = [{ ...book, version, text: `Other changes ${version}` }];
      await refresh();
      expect(button("Сохранить инструкцию")).toBeUndefined();
      expect(button("Как новую")).toBeDefined();
      expect(dialog.textContent).toContain(`Other changes ${version}`);
      button(`Править поверх v${version}`).click();
      await flushAll();
      expect(input.value).toBe("My changes");
      expect(api.changeSchedule).not.toHaveBeenCalled();
    }
    button("Сохранить инструкцию").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      expectedSeq: 10, action: "save_playbook", playbook: { ...book, version: 3, text: "My changes" },
    });
  } finally { await unmount(component); }
});

it("requires a separate manual confirmation and rejects a stale plan even while disabled", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.supportsPlaybooks = true;
    view.playbooks = [{ id: "p", name: "Daily", text: "Summarize", version: 1, runPlan: "first" }];
    await refresh();
    button("Выполнить один раз").click();
    await flushAll();
    expect(dialog.textContent).toContain("Только анализ");
    expect(api.changeSchedule).not.toHaveBeenCalled();
    view.playbooks[0]!.runPlan = "second";
    await refresh();
    expect(button("Подтвердить один ход")).toBeUndefined();
    button("Назад").click();
    await flushAll();
    button("Выполнить один раз").click();
    await flushAll();
    button("Подтвердить один ход").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work",summary.id,{
      expectedSeq:9,action:"run_playbook",playbookId:"p",playbookVersion:1,plan:"second",
    });
  } finally { await unmount(component); }
});

it("offers recovery when the approved Pi installation changes, including a background session", async () => {
  const { component, view, refresh, button, dialog } = await open(true, 7, "v1", () => false);
  try {
    view.analysisOnly = true;
    view.analysisReason = "analysis_target_changed";
    view.background = {ownerSessionId:"owner", ruleId:"r", resultSeq:3, turnId:"start", objectId:"A", objectVersion:"1", playbookVersion:1};
    await refresh();
    expect(dialog.textContent).toContain("Условия запуска Pi изменились");
    expect(dialog.textContent).toContain("нажмите на её название");
    expect(dialog.textContent).toContain("Перезапустить процесс");
    expect(dialog.textContent).toContain("Разговор с правилом недоступен");
    expect(button("К правилу и результату")).toBeUndefined();
    expect(button("Исходный ход")).toBeTruthy();
  } finally { await unmount(component); }
});

it("explains the charge for a removed target without inviting continuation in the owner", async () => {
  const { component, view, refresh, button, dialog } = await open();
  try {
    for (const [reason, text] of [["not_sent", "ход не списан"], ["delivered", "команда передана"], ["uncertain", "передача не подтверждена"]] as const) {
      view.results = [{ruleId:"r", targetSessionId:"target", reason:"Task", seq:3, dueAt:"2027-01-01", checkedAt:"2027-01-01", outcome:"changed", analysis:{status:"deleted",reason}}];
      await refresh();
      expect(dialog.textContent).toContain("Разговор удалён");
      expect(dialog.textContent).toContain(text);
      expect(button("Продолжить вручную")).toBeUndefined();
      expect(button("Открыть ход")).toBeUndefined();
    }
  } finally { await unmount(component); }
});

it("keeps the previous problem reachable past the latest success", async () => {
  const { api, component, view, refresh, button } = await open();
  try {
    view.problem = { ruleId:"old", reason:"Previous", seq:3, dueAt:"2027-01-01",checkedAt:"2027-01-01",outcome:"changed",analysis:{turnId:"bad",status:"failed"} };
    view.results = [{ ...view.problem,seq:5,analysis:{turnId:"new",status:"completed"} }];
    await refresh();
    expect(button("К проблемному ходу")).toBeTruthy();
    button("Скрыть этот сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work",summary.id,{action:"dismiss",ruleId:"old",resultSeq:3,expectedSeq:8});
  } finally { await unmount(component); }
});

it("does not silently change a detached inbox into a same-session rule", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    view.playbooks = [{ id:"p",name:"Summarize",version:1,text:"Summarize each task" }];
    view.inboxTargets = [{bindingId:"project",name:"Tasks"}];
    await refresh();
    button("Ежедневно").click();
    await flushAll();
    let select=dialog.querySelector<HTMLSelectElement>("select")!;
    select.value="project";
    select.dispatchEvent(new Event("change", { bubbles: true }));
    await flushAll();
    view.inboxTargets=[];
    await refresh();
    select=dialog.querySelector<HTMLSelectElement>("select")!;
    expect(select.selectedOptions[0]?.disabled).toBe(true);
    expect(select.value).toBe("project");
    expect(button("Сохранить на паузе").disabled).toBe(true);
    expect(dialog.textContent).toContain("Проект отсоединён");
    expect(api.changeSchedule).not.toHaveBeenCalled();
    select.value="";
    select.dispatchEvent(new Event("change", { bubbles: true }));
    await flushAll();
    expect(button("Сохранить на паузе").disabled).toBe(false);
  } finally { await unmount(component); }
});
