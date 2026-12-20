import { mount, unmount } from "svelte";
import { fromStore, writable } from "svelte/store";
import { expect, it, vi } from "vitest";
import type { Schemas, Session, SessionSummary } from "../../gen/client.js";
import { ApiError } from "../../lib/api.js";
import SessionSchedules from "../feed/SessionSchedules.svelte";
import { flushAll, makeSession } from "./shellFixtures.js";

const summary: SessionSummary = {
  ...makeSession(), nodeId: "work", scheduleSeq: 7, queuedCount: 0, pendingDialogsCount: 0,
};

async function open(
  online = true,
  seq: number | null = 7,
  epoch = "v1",
  hasScheduleSession?: (node: string, id: string) => boolean,
  extra?: {
    onQuote?: (node: string, session: string, text: string) => boolean;
    onOpenTurn?: (turnId: string) => boolean;
    getScheduleMessages?: (nodeId: string, sessionId: string, afterSeq: number) => Promise<Schemas["SessionMessagesResponse"]>;
  },
) {
  const view: Schemas["SessionSchedules"] = {
    nodeId: "work", sessionId: summary.id, nodeEpoch: epoch, seq: 7, enabled: false,
    archived: false, playbooks: [], rules: [], results: [], reviewTargets: [],
  };
  const source = writable({ ...summary, scheduleSeq: seq ?? undefined });
  const current = fromStore(source);
  const profileSource = writable<Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">>({
    modelId: "local/model", thinkingLevel: "off", permissionMode: "default", nativeSessionId: "hist-1",
  });
  const currentProfile = fromStore(profileSource);
  const onlineStore = writable(online);
  const currentOnline = fromStore(onlineStore);
  const api = {
    getSessionSchedules: vi.fn(async () => structuredClone(view)),
    setSessionChangeRequestLink: vi.fn(async (_nodeId: string, _sessionId: string, body: { url: string; linked: boolean }) => {
      view.reviewCandidates = view.reviewCandidates?.filter(url => url !== body.url);
      view.reviewTargets.push(body.url);
      return { changeRequests: [] };
    }),
    changeSchedule: vi.fn(async (_nodeId: string, _sessionId: string, _body: Schemas["ScheduleChange"]) => { view.enabled = true; }),
    ...(extra?.getScheduleMessages ? { getScheduleMessages: extra.getScheduleMessages } : {}),
  };
  const onScheduleLink = vi.fn();
  const component = mount(SessionSchedules, {
    target: document.body,
    props: {
      api,
      get summary() { return current.current; },
      get profile() { return currentProfile.current; },
      epoch: "v1",
      owner: "Work",
      get online() { return currentOnline.current; },
      compact: true,
      hasScheduleSession,
      onScheduleLink,
      onQuote: extra?.onQuote,
      onOpenTurn: extra?.onOpenTurn,
    },
  });
  await flushAll();
  expect(api.getSessionSchedules).not.toHaveBeenCalled();
  document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
  await flushAll();
  const dialog = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
  const refresh = async (harness = summary.harness) => {
    view.seq++;
    source.set({ ...summary, harness, scheduleSeq: view.seq });
    await flushAll();
  };
  const setSummary = async (patch: Partial<SessionSummary>) => {
    source.update((prev) => ({ ...prev, ...patch }));
    await flushAll();
  };
  const setProfile = async (patch: Partial<Pick<Session, "modelId" | "thinkingLevel" | "serviceTier" | "permissionMode" | "nativeSessionId">>) => {
    profileSource.update((prev) => ({ ...prev, ...patch }));
    await flushAll();
  };
  const setOnline = async (next: boolean) => {
    onlineStore.set(next);
    await flushAll();
  };
  const button = (name: string) => [...dialog.querySelectorAll("button")].find((b) => b.textContent?.trim() === name)!;
  return { api, dialog, component, view, refresh, setSummary, setProfile, setOnline, button, onScheduleLink };
}

it("offers branch PRs before setup and confirms only the chosen one without starting a watch", async () => {
  const { component, api, button, view, refresh } = await open();
  try {
    view.supportsWatch = view.supportsContinuation = true;
    const first = "https://github.com/acme/app/pull/24";
    const second = "https://github.com/acme/app/pull/42";
    view.reviewCandidates = [first];
    await refresh();
    expect(button("Подтвердить acme/app/pull/24")).toBeDefined();
    view.reviewCandidates.push(second);
    await refresh();
    expect(api.setSessionChangeRequestLink).not.toHaveBeenCalled();
    button("Подтвердить acme/app/pull/42").click();
    await flushAll();
    expect(api.setSessionChangeRequestLink).toHaveBeenCalledExactlyOnceWith("work", summary.id, { url: second, linked: true });
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(button("Подтвердить acme/app/pull/24")).toBeDefined();
    expect(button("Подтвердить acme/app/pull/42")).toBeUndefined();
  } finally { await unmount(component); }
});

it("keeps the working session intact on approval and withdrawal and explains the separate context", async () => {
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
    expect(dialog.textContent).toContain("отдельном разговоре");
    expect(dialog.textContent).toContain("Рабочий разговор сохранит инструменты");
    expect(dialog.textContent).toContain("без файлов и истории рабочего разговора");
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "approve_analysis", expectedSeq: 8, ruleId: "watch", plan: "approved-plan", limit: 1,
    });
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
    expect(dialog.textContent).not.toContain("Только анализ");
  } finally {
    await unmount(component);
  }
});

it("explains server setup once for both watches and manual playbooks without offering an unusable approval", async () => {
  const { api, dialog, component, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = view.supportsPlaybooks = true;
    await refresh();
    expect(dialog.textContent?.match(/Как настроить разборы/g)).toHaveLength(1);
    expect(dialog.textContent).not.toContain("Разбор недоступен");
    view.rules = [{
      id: "watch", sessionId: summary.id, revision: 1, state: "active",
      spec: { bindingId: "git", reason: "Look", zone: "UTC", at: "10:00", daily: false },
      watch: { initialHead: "A", head: "A", projectName: "project", unavailable: false },
    }];
    view.playbooks = [{ id: "p", name: "Daily", text: "Summarize", version: 1 }];
    view.analysisReason = "pi_installation";
    await refresh("pi");
    expect(dialog.textContent).toContain("проверьте запуск Pi");
    expect(dialog.textContent?.match(/Как настроить разборы/g)).toHaveLength(1);
    expect(button("Выполнить один раз").disabled).toBe(true);
    expect(dialog.textContent).toContain("ZAVOD_ANALYSIS_PI");
    expect(dialog.textContent).toContain("--pi-bin");
    expect(dialog.textContent).toContain("модель и уровень этого разговора");
    expect(dialog.textContent).toContain("единственная поддерживаемая внешняя модель");
    expect(dialog.textContent).not.toContain("ZAVOD_ANALYSIS_MODEL");
    expect(dialog.textContent).not.toContain("Настроить авторазбор");
    view.supportsContinuation = true;
    await refresh("codex");
    const setup = () => [...dialog.querySelectorAll("details")].find(el => el.querySelector("summary")?.textContent?.includes("Как настроить разборы"));
    expect(setup()?.open).toBe(false);
    expect(setup()?.textContent).toContain("проверьте запуск Pi");
    expect(dialog.textContent?.match(/проверьте запуск Pi/g)).toHaveLength(1);
    view.rules[0]!.analysis = { limit: 1, remaining: 1, revoked: false };
    await refresh("codex");
    expect(setup()?.textContent).not.toContain("проверьте запуск Pi");
    expect(dialog.textContent).toContain("проверьте запуск Pi");
    view.supportsContinuation = false;
    view.enabled = false;
    view.rules = [];
    for (const [reason, hint] of [
      ["pi_path_mismatch", "один и тот же абсолютный путь"],
      ["pi_launch_override", "очистите команду и переменные окружения Pi"],
    ] as const) {
      view.analysisReason = reason;
      await refresh("pi");
      expect(dialog.textContent).toContain(hint);
      expect(dialog.textContent).not.toContain(reason);
      expect(dialog.textContent?.match(/Как настроить разборы/g)).toHaveLength(1);
    }
    view.analysisReason = "configuration";
    await refresh("agy");
    expect(dialog.textContent).toContain("ZAVOD_ANALYSIS_URL");
    expect(dialog.textContent).toContain("явно задайте ZAVOD_ANALYSIS_MODEL=provider/model");
    expect(dialog.textContent).not.toContain("модель и уровень этого разговора");
    expect(dialog.textContent).toContain("без проверки ключа");
    expect(dialog.textContent).toContain("OPENCODE_API_KEY");
    expect(dialog.textContent).not.toContain("pi_installation");
    expect(api.changeSchedule).not.toHaveBeenCalled();
    view.analysisReason = undefined;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:1234", instruction: "Explain the change" };
    await refresh();
    expect(dialog.textContent).not.toContain("Как настроить разборы");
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
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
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

it("waits for the edit receipt before treating a revision change as a conflict", async () => {
  const { api, component, view, refresh, dialog, button } = await open();
  try {
    view.enabled = true;
    view.rules = [{
      id: "daily", sessionId: summary.id, revision: 7, state: "active",
      spec: { reason: "Before", zone: "UTC", at: "08:00", daily: true },
    }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    let reject!: (err: Error) => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((_, fail) => { reject = fail; }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    view.rules[0].revision++;
    await refresh();
    expect(dialog.textContent).not.toContain("Поручение изменилось");
    reject(new ApiError(409, "conflict", "Stale revision"));
    await flushAll();
    expect(button("Оставить мои правки").disabled).toBe(false);
    expect(button("Сохранить").disabled).toBe(true);
  } finally { await unmount(component); }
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

it("suggests 09:00 tomorrow on older owners requiring a deadline", async () => {
  const { component, dialog, view, refresh, button } = await open();
  try {
    vi.setSystemTime(new Date(2031, 11, 31, 23, 55));
    view.enabled = view.supportsWatch = true;
    await refresh();
    const at = () => dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!.value;
    button("Новое поручение").click();
    await flushAll();
    expect(at()).toBe("");
    button("К списку").click();
    await flushAll();
    button("Следить за изменениями").click();
    await flushAll();
    expect(at()).toBe("2032-01-01T09:00");
  } finally {
    vi.useRealTimers();
    await unmount(component);
  }
});

it("displays only the current owner's saved wait in a snoozed chat with the drawer closed", async () => {
  const { api, component, dialog, view, setOnline, setSummary } = await open();
  try {
    view.enabled = view.supportsContinuation = true;
    view.rules = [{ id: "w", sessionId: summary.id, revision: view.seq, state: "active",
      spec: { reason: "Only notify me", at: "09:00", daily: true, zone: "UTC" } }];
    dialog.querySelector<HTMLButtonElement>('button[aria-label="Закрыть"]')!.click();
    await flushAll();
    expect(component.savedWait()).toBeUndefined();
    api.getSessionSchedules.mockClear();
    await setSummary({ snoozeIndefinite: true });
    expect(component.savedWait()?.rule.spec.reason).toBe("Only notify me");
    expect(component.savedWait()?.rule.continuation).toBeUndefined();
    await setSummary({ title: "Renamed" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(1);
    await setOnline(false);
    expect(component.savedWait()).toBeUndefined();
    view.rules[0].continuation = "here";
    await setOnline(true);
    expect(component.savedWait()?.rule.continuation).toBe("here");
    await setSummary({ scheduleSeq: ++view.seq });
    expect(component.savedWait()).toBeUndefined();
    view.rules.push({ ...view.rules[0], id: "notice", revision: ++view.seq, continuation: undefined });
    await setSummary({ scheduleSeq: view.seq });
    expect(component.savedWait()).toMatchObject({ total: 2, here: 1, rule: { id: "notice" } });
    view.rules[0].revision = ++view.seq;
    view.nodeEpoch = "other";
    await setSummary({ scheduleSeq: view.seq });
    expect(component.savedWait()).toBeUndefined();
  } finally { await unmount(component); }
});

it("saves a notification without a deadline or a time zone", async () => {
  const { api, component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = view.supportsContinuation = true;
    const reviewUrl = "https://github.com/example/project/pull/11";
    view.reviewTargets = [reviewUrl];
    await refresh();
    button("Следить за изменениями").click();
    await flushAll();
    const target = dialog.querySelector("select")!;
    target.value = reviewUrl;
    target.dispatchEvent(new Event("change", { bubbles: true }));
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    reason.value = "Notify";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")).toMatchObject({ value: "", required: false });
    expect(button("Сохранить").disabled).toBe(false);
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "watch", expectedSeq: 8, spec: { reviewUrl, reason: "Notify", at: "", zone: "", daily: false },
    });
  } finally {
    await unmount(component);
  }
});

it("shows a pending continuation in this session and links directly to its turn", async () => {
  const onOpenTurn = vi.fn(() => true);
  const { component, dialog, view, refresh, setSummary, button } = await open(true, 7, "v1", undefined, { onOpenTurn, onQuote: vi.fn() });
  try {
    view.enabled = view.supportsWatch = view.supportsPlaybooks = view.supportsContinuation = true;
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "waiting",
      spec: { bindingId: "project", reason: "Run tests", zone: "", at: "", daily: false },
      watch: { initialHead: "A", head: "B", projectName: "app", unavailable: false } }];
    await refresh("codex");
    expect(dialog.textContent).toContain("Исполнитель · codex");
    expect(dialog.textContent).toContain("Событие получено");
    expect(dialog.textContent).not.toContain("Как настроить разборы");
    expect(button("Отменить")).toBeDefined();
    view.rules[0].continuation = "here";
    view.results = [{ seq: 9, ruleId: "w", reason: "Run tests", outcome: "changed", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      trigger: "continuation", projectName: "app", head: "B", targetSessionId: summary.id,
      analysis: { status: "failed", turnId: "t", reason: "history_missing" } }];
    // An earlier completed turn may have reported that the agent could not do the work.
    view.results.push({ ...view.results[0], seq: 8, head: "A", analysis: { status: "completed", turnId: "earlier" } });
    await setSummary({ scheduleAlert: "work_failed" });
    expect(dialog.textContent).toContain("Ошибка поручения");
    expect(dialog.textContent).toContain("Агент завершил ход");
    expect(button("Добавить версию в черновик")).toBeUndefined();
    button("Открыть ход").click();
    expect(onOpenTurn).toHaveBeenCalledWith("t");
  } finally {
    await unmount(component);
  }
});

it.each(["keep", "load", "spent", "renew", "cancelled"])("recovers a working watch draft after a conflict (%s)", async (mode) => {
  const onQuote = vi.fn(() => true);
  const { component, dialog, view, refresh, button, api } = await open(true, 7, "v1", undefined, { onQuote });
  try {
    view.enabled = view.supportsWatch = view.supportsContinuation = true;
    const reviewUrl = "https://github.com/acme/app/pull/42";
    view.reviewTargets = [reviewUrl];
    const at = mode === "spent" || mode === "renew" ? "2099-07-15T12:00" : "";
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "here",
      spec: { reviewUrl, reason: "Fix the review", zone: at ? "UTC" : "", at, daily: false },
      watch: { initialHead: "A", head: "A", unavailable: false }, nextAt: at ? at + ":00Z" : undefined }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    const text = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    text.value = "Fix and test. Do not push.";
    text.dispatchEvent(new Event("input", { bubbles: true }));
    const deadline = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    const next = mode === "renew" ? "2099-08-16T17:00" : "";
    if (next) {
      deadline.value = next;
      deadline.dispatchEvent(new Event("input", { bubbles: true }));
    }
    const saved = view.rules[0];
    saved.revision++;
    saved.spec.reason = "Explain only";
    delete saved.nextAt;
    if (mode === "cancelled") saved.state = "cancelled";
    await refresh();
    expect(button("Сохранить").disabled).toBe(true);
    expect(dialog.textContent?.includes("Контрольный срок уже снят")).toBe(!!at);
    if (mode === "cancelled") {
      expect(button("Создать как новое")).toBeUndefined();
      button("Вернуть текст в чат").click();
      expect(onQuote).toHaveBeenCalledWith("work", summary.id, expect.stringContaining("Fix and test. Do not push."));
      expect(api.changeSchedule).not.toHaveBeenCalled();
      return;
    }
    button(mode === "load" ? "Загрузить с машины" : "Оставить мои правки").click();
    await flushAll();
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(deadline.value).toBe(next);
    if (mode === "load") {
      expect(text.value).toBe("Explain only");
      return;
    }
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2]).toMatchObject({
      action: "edit", ruleId: "w", expectedSeq: view.seq,
      spec: { reason: "Fix and test. Do not push.", reviewUrl, at: next, zone: next ? "UTC" : "" },
    });
  } finally { await unmount(component); }
});

it("preserves a read-only watch reason when rescheduling a notification", async () => {
  const { api, component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = true;
    const reviewUrl = "https://github.com/example/project/pull/33";
    view.reviewTargets = [reviewUrl];
    const reason = "  Await approval\n";
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active",
      spec: { reviewUrl, reason, zone: "UTC", at: "2099-07-15T12:00", daily: false },
      watch: { initialHead: "A", head: "A", unavailable: false }, nextAt: "2099-07-15T12:00:00Z" }];
    await refresh();
    expect(dialog.textContent).toContain("Только уведомление");
    button("Изменить").click();
    await flushAll();
    const deadline = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    deadline.value = "2099-08-15T12:00";
    deadline.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2].spec).toMatchObject({ reason, at: deadline.value });
  } finally { await unmount(component); }
});

it("retains multiline instructions and rejects excess text instead of silently clipping it", async () => {
  const { component, dialog, view, refresh, button, api } = await open();
  try {
    view.enabled = view.supportsContinuation = true;
    const suffix = "\nDo not commit or publish.";
    const reason = "🎯".repeat(4000 - suffix.length) + suffix;
    view.rules = [{ id: "t", revision: 7, sessionId: summary.id, state: "active", continuation: "here",
      spec: { reason, zone: "UTC", daily: true, at: "09:00" } }];
    await refresh();
    expect(dialog.textContent).toContain(reason);
    button("Изменить").click();
    await flushAll();
    const field = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    expect(field.value).toBe(reason);
    expect(field.maxLength).toBe(-1);
    field.value += "!";
    field.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(dialog.textContent).toContain("4000");
    expect(button("Сохранить").disabled).toBe(true);
    expect(api.changeSchedule).not.toHaveBeenCalled();
    field.value = reason;
    field.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    api.changeSchedule.mockRejectedValueOnce(new ApiError(400, "bad_request", "expected a reason of 1 to 300 characters"));
    button("Сохранить").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[0][2].spec?.reason).toBe(reason);
    expect(dialog.textContent).toContain("300 символов");
    expect(field.value).toBe(reason);
  } finally { await unmount(component); }
});

it("does not re-arm a spent deadline when editing a continuation", async () => {
  const { component, dialog, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsWatch = view.supportsContinuation = true;
    view.gitTargets = [{ bindingId: "project", name: "app" }];
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", continuation: "here",
      spec: { bindingId: "project", reason: "Run tests", zone: "UTC", at: "2099-07-15T12:00", daily: false },
      watch: { initialHead: "A", head: "B", projectName: "app", unavailable: false } }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!.value).toBe("");
  } finally {
    await unmount(component);
  }
});

it("explains a stopped conversation and a missing history on a timer card", async () => {
  const { component, dialog, view, refresh, setSummary } = await open();
  try {
    view.enabled = view.supportsContinuation = true;
    view.rules = [{ id: "timer", sessionId: summary.id, revision: 7, state: "paused", continuation: "here",
      spec: { reason: "Run tests", zone: "UTC", at: "10:00", daily: true }, alert: "changed" }];
    view.results = [{ seq: 9, ruleId: "timer", reason: "Run tests", outcome: "reminder", checkedAt: "2027-01-01", dueAt: "2027-01-01",
      trigger: "continuation", targetSessionId: summary.id, analysis: { status: "blocked", reason: "history_missing" } }];
    await refresh();
    await setSummary({ status: "interrupted" });
    const card = dialog.querySelector("section")!;
    expect(card.textContent).toContain("прежнюю историю");
    expect(card.textContent).not.toContain("Новая версия");
    expect(card.textContent).toContain("ручной ход");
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
    const analysis = { limit: 2, remaining: 1, revoked: false };
    view.rules = [{ id: "w", sessionId: summary.id, revision: 7, state: "active", spec, watch, nextAt, analysis }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    const target = dialog.querySelector("select")!;
    const warning = "Сохранение отключит авторазбор";
    expect(dialog.textContent).toContain(warning);
    analysis.revoked = true;
    await refresh();
    expect(dialog.textContent).not.toContain(warning);
    expect(target.value).toBe(git ? "repo" : reviewUrl);
    expect(dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!.value).toBe(spec.at);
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
    expect(dialog.textContent).toContain("отдельном разговоре");
    expect(dialog.textContent).toContain("без истории рабочего разговора");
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
    expect(dialog.textContent).toContain("Напоминания действуют только в этом разговоре");
    expect(dialog.textContent).toContain("Условия запуска Pi изменились");
    expect(dialog.textContent).toContain("Поручения");
    expect(button("Подтвердить новую установку Pi")).toBeUndefined();
    expect(dialog.textContent).toContain("Разговор с правилом недоступен");
    expect(button("К правилу и результату")).toBeUndefined();
    expect(button("Исходный ход")).toBeTruthy();
  } finally { await unmount(component); }
});

it("confirms only the offered replacement on a protected target, never a new automatic grant", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.analysisOnly = true;
    view.analysisReason = "analysis_target_changed";
    view.replacementPlan = "new-pi";
    view.analysisTarget = { modelId:"local/model", thinkingLevel:"high", endpoint:"local", instruction:"Explain", fresh:true };
    view.background = {ownerSessionId:"owner", ruleId:"r", resultSeq:3, turnId:"start", objectId:"", objectVersion:"", playbookVersion:0};
    await refresh();
    expect(dialog.textContent).toContain("Фон · Наблюдение");
    expect(dialog.textContent).not.toContain("инструкция v0");
    expect(dialog.textContent).toContain("Отзовём разрешения для прежней установки");
    expect(dialog.textContent).toContain("Разрешение правила для текущей установки Pi сохранится");
    expect(dialog.textContent).toContain("local/model");
    expect(api.changeSchedule).not.toHaveBeenCalled();
    button("Подтвердить новую установку Pi").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledTimes(1);
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "confirm_analysis_target", expectedSeq: 8, plan: "new-pi",
    });
  } finally { await unmount(component); }
});

it("waits for the previous target result before accepting a new budget", async () => {
  const { component, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    const book = {id:"b",version:1,name:"daily",text:"daily"};
    view.playbooks = [book];
    view.rules = [{id:"r",state:"paused",revision:1,sessionId:summary.id,
      instruction:book,analysisPlan:"next",analysis:{limit:1,remaining:0,revoked:false},
      spec:{reason:"daily",at:"14:00",zone:"UTC",daily:true,playbookId:"b",playbookVersion:1}}];
    view.results = [{ruleId:"r",reason:"daily",checkedAt:"2027-01-01",dueAt:"2027-01-01",outcome:"changed",
      playbook:book,targetSessionId:"target",analysis:{status:"delivered"}}];
    await refresh();
    expect(button("Разрешить авторазбор · лимит 2").disabled).toBe(true);
    view.results[0]!.analysis!.status = "completed";
    await refresh();
    expect(button("Разрешить авторазбор · лимит 2").disabled).toBe(false);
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
      expect(button("Открыть ход в фоне (без инструментов)")).toBeUndefined();
    }
  } finally { await unmount(component); }
});

it("identifies the deleted inbox item and separates its warning from pending updates", async () => {
  const { api, dialog, component, view, refresh, button } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    const book = { id: "p", name: "Review", version: 1, text: "Check" };
    view.rules = [{
      id: "r1", sessionId: summary.id, revision: 1, state: "active", alert: "changed",
      spec: { reason: "Inbox", zone: "UTC", at: "09:00", daily: true, bindingId: "proj", playbookId: "p", playbookVersion: 1 },
      instruction: book,
      lastCheck: { checkedAt: "2027-01-02", status: "ok", newCount: 0, duplicates: 1, updated: 0, unprocessed: 0 },
    }];
    view.problem = {
      ruleId: "r1", reason: "Inbox", seq: 4, dueAt: "2027-01-01", checkedAt: "2027-01-01", outcome: "changed",
      object: { id: "A", version: "2" }, analysis: { status: "deleted", reason: "uncertain" },
    };
    await refresh();
    expect(dialog.textContent).toContain("Заявка A · версия 2");
    expect(dialog.textContent).toContain("В истории есть обновления заявок");
    expect(button("К проблемному ходу")).toBeUndefined();
    button("Скрыть этот сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {action:"dismiss", ruleId:"r1", resultSeq:4, expectedSeq:view.seq});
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

it("prepares a pinned daily instruction in the working chat without creating a Pi rule", async () => {
  const onQuote = vi.fn((_node: string, _session: string, _text: string) => true);
  const { api, component, view, refresh, button, dialog } = await open(true, 7, "v1", undefined, { onQuote });
  try {
    view.enabled = view.supportsPlaybooks = view.supportsContinuation = true;
    view.playbooks = [{ id:"p3",name:"Inventory",version:3,text:"Count available supplies." }];
    view.analysisReason = "pi_installation";
    await refresh("codex");
    button("Ежедневно").click();
    await flushAll();
    const time = dialog.querySelector<HTMLInputElement>("input[type=time]")!;
    const zone = dialog.querySelector<HTMLInputElement>("form input:not([type]):not([maxlength])")!;
    time.value = "13:14:15";
    zone.value = "Asia/Kathmandu";
    for (const field of [time, zone]) field.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(button("Сохранить на паузе")).toBeUndefined();
    button("Подготовить в чате").click();
    await flushAll();
    expect(api.changeSchedule).not.toHaveBeenCalled();
    expect(onQuote).toHaveBeenCalledTimes(1);
    expect(onQuote).toHaveBeenCalledWith("work", summary.id, expect.stringContaining("Ежедневно"));
    for (const part of ["13:14:15", "Asia/Kathmandu", "Inventory", "p3", "v3"]) {
      expect(onQuote.mock.calls[0][2]).toContain(part);
    }
  } finally { await unmount(component); }
});

it("requests a paused working inbox and shows the harness and permissions before approval", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = view.supportsContinuation = true;
    const book = { id:"p",name:"Inventory",version:1,text:"Check each task" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId:"project",name:"Tasks" }];
    await refresh("codex");
    button("Ежедневно").click();
    await flushAll();
    const select = dialog.querySelector("select")!;
    select.value = "project";
    select.dispatchEvent(new Event("change", { bubbles: true }));
    await flushAll();
    button("Сохранить на паузе").click();
    await flushAll();
    const change = api.changeSchedule.mock.calls[0][2];
    expect(change).toMatchObject({action:"create",spec:{bindingId:"project",workingInbox:true}});
    view.rules = [{id:"r1",sessionId:summary.id,revision:1,state:"paused",spec:{...change.spec!},instruction:book,analysisPlan:"plan-1"}];
    await refresh("codex");
    const card = dialog.querySelector("#schedule-rule-r1")!;
    expect(card.textContent).toContain("codex · local/model · off · права · default");
    expect(card.textContent).not.toContain("без инструментов");
    expect(api.changeSchedule).toHaveBeenCalledTimes(1);
    button("Разрешить рабочие ходы · лимит 1").click();
    await flushAll();
    expect(api.changeSchedule.mock.calls[1][2]).toMatchObject({action:"approve_analysis",ruleId:"r1",workingInbox:true,plan:"plan-1"});
  } finally { await unmount(component); }
});

it("does not silently change a detached inbox into a timed instruction", async () => {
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

it("treats lost approve_analysis receipts as uncertain instead of denying an active grant", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    const book = { id: "p", name: "Inbox", version: 1, text: "Check tasks" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "proj", name: "Tasks" }];
    view.rules = [{
      id: "r1", sessionId: summary.id, revision: 1, state: "paused",
      spec: { reason: "Daily", zone: "UTC", at: "09:00", daily: true, bindingId: "proj", playbookId: "p", playbookVersion: 1 },
      instruction: book, analysisPlan: "plan-1",
    }];
    await refresh();

    // Lost receipt (502 peer_outcome_uncertain), but server applied the approval and list read succeeds.
    api.changeSchedule.mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost receipt"));
    api.getSessionSchedules.mockImplementationOnce(async () => {
      view.seq++;
      view.rules[0]!.state = "active";
      view.rules[0]!.analysis = { limit: 1, remaining: 1, revoked: false };
      view.rules[0]!.analysisPlan = undefined;
      return structuredClone(view);
    });
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledTimes(1);
    expect(dialog.textContent).toContain("Исход команды неизвестен");
    expect(dialog.textContent).not.toContain("Разрешение не выдано");
    expect(dialog.textContent).toContain("Включено");
    expect(button("Пауза")).toBeDefined();

    // Lost receipt AND failed list reload -> ask operator to refresh without claiming refusal.
    view.rules[0]!.state = "paused";
    view.rules[0]!.analysis = undefined;
    view.rules[0]!.analysisPlan = "plan-2";
    await refresh();
    api.changeSchedule.mockRejectedValueOnce(new ApiError(502, "peer_outcome_uncertain", "Lost receipt"));
    api.getSessionSchedules.mockRejectedValueOnce(new Error("offline"));
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(dialog.textContent).toContain("Не удалось получить состояние");
    expect(dialog.textContent).not.toContain("Разрешение не выдано");
    expect(button("Обновить список")).toBeDefined();

    // Explicit 409 conflict refusal -> show clear denial.
    await refresh();
    api.changeSchedule.mockRejectedValueOnce(new ApiError(409, "conflict", "Stale conditions"));
    button("Разрешить авторазбор · лимит 1").click();
    await flushAll();
    expect(dialog.textContent).toContain("Разрешение не выдано");
  } finally { await unmount(component); }
});

it("preserves playbook instruction and schedule drafts across reconnect, resets one-shot consent and clears on close", async () => {
  const { component, view, refresh, setOnline, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    const book = { id: "p", name: "Original", version: 1, text: "First version", runPlan: "plan-once" };
    view.playbooks = [book];
    await refresh();

    // 1. Instruction draft survives disconnect/reconnect and detects concurrent remote edit.
    button("Изменить текст").click();
    await flushAll();
    const nameInput = dialog.querySelector<HTMLInputElement>("input[maxlength='100']")!;
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    nameInput.value = "Работа";
    nameInput.dispatchEvent(new Event("input", { bubbles: true }));
    textArea.value = "Не потерять меня";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    await setOnline(false);
    expect(dialog.textContent).toContain("Нет связи");
    view.playbooks = [{ ...book, version: 2, name: "Remote v2", text: "Changed on server" }];
    view.seq++;
    await setOnline(true);

    expect(dialog.querySelector<HTMLInputElement>("input[maxlength='100']")?.value).toBe("Работа");
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Не потерять меня");
    expect(dialog.textContent).toContain("Сравнить с v2");
    button("Закрыть форму").click();
    await flushAll();

    // 2. Playbook schedule form survives disconnect/reconnect.
    button("Ежедневно").click();
    await flushAll();
    const ruleName = dialog.querySelector<HTMLInputElement>("input[maxlength='300']")!;
    ruleName.value = "Утренний обзор";
    ruleName.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    await setOnline(false);
    await setOnline(true);
    expect(dialog.querySelector<HTMLInputElement>("input[maxlength='300']")?.value).toBe("Утренний обзор");
    button("Назад").click();
    await flushAll();

    // 3. One-shot confirmation is never carried across reconnect.
    button("Выполнить один раз").click();
    await flushAll();
    expect(button("Подтвердить один ход")).toBeDefined();
    await setOnline(false);
    await setOnline(true);
    expect(button("Подтвердить один ход")).toBeUndefined();

    // 4. Closing dialog clears preserved drafts.
    button("Новая инструкция").click();
    await flushAll();
    const freshName = dialog.querySelector<HTMLInputElement>("input[maxlength='100']")!;
    freshName.value = "Временный черновик";
    freshName.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    dialog.querySelector<HTMLButtonElement>('button[aria-label="Закрыть"]')!.click();
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    expect(document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!.querySelector("textarea")).toBeNull();
  } finally { await unmount(component); }
});

it("keeps open playbook editor intact when checking, pausing, or dismissing a rule and lets the user save v2", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    const book = { id: "p", name: "Review", version: 1, text: "Old v1" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "proj", name: "Tasks" }];
    view.rules = [{
      id: "r1", sessionId: summary.id, revision: 1, state: "active", alert: "unavailable",
      spec: { reason: "Inbox rule", zone: "UTC", at: "09:00", daily: true, bindingId: "proj", playbookId: "p", playbookVersion: 1 },
      instruction: book,
      lastCheck: { checkedAt: "2027-01-01T00:00:00Z", status: "unavailable", newCount: 0, duplicates: 0, updated: 0, unprocessed: 0 },
    }];
    await refresh();

    button("Изменить текст").click();
    await flushAll();
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Подготовленный новый текст";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    api.changeSchedule.mockImplementation(async (_n, _s, body) => {
      view.seq++;
      if (body.action === "pause") {
        view.rules[0]!.state = "paused";
        view.rules[0]!.revision++;
      } else if (body.action === "dismiss") {
        view.rules[0]!.alert = undefined;
      } else if (body.action === "save_playbook" && body.playbook) {
        view.playbooks = [{ ...body.playbook, id: "p", version: 2 }];
      }
    });

    button("Проверить сейчас").click();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Подготовленный новый текст");

    button("Скрыть сигнал").click();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Подготовленный новый текст");

    button("Пауза").click();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Подготовленный новый текст");

    button("Сохранить инструкцию").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      expectedSeq: view.seq - 1,
      action: "save_playbook",
      playbook: { id: "p", version: 1, name: "Review", text: "Подготовленный новый текст" },
    });
    expect(dialog.querySelector("textarea")).toBeNull();
  } finally { await unmount(component); }
});

it("locks form fields while a submission is in flight and restores editing on conflict or rule action", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    const book = { id: "p", name: "Review", version: 1, text: "Old v1" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "proj", name: "Tasks" }];
    view.rules = [{
      id: "r1", sessionId: summary.id, revision: 1, state: "active", alert: "unavailable",
      spec: { reason: "Inbox rule", zone: "UTC", at: "09:00", daily: true, bindingId: "proj", playbookId: "p", playbookVersion: 1 },
      instruction: book,
    }];
    await refresh();

    // 1. Playbook instruction draft: disabled while save_playbook is pending, editable again after 409 conflict.
    button("Изменить текст").click();
    await flushAll();
    const nameInput = dialog.querySelector<HTMLInputElement>("input[maxlength='100']")!;
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Локальная правка v2";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    let rejectSave!: (err: unknown) => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((_res, rej) => { rejectSave = rej; }));
    button("Сохранить инструкцию").click();
    await flushAll();

    const bookFieldset = dialog.querySelector<HTMLFieldSetElement>("form fieldset");
    expect(bookFieldset?.disabled).toBe(true);
    expect(nameInput.matches(":disabled")).toBe(true);
    expect(textArea.matches(":disabled")).toBe(true);
    expect(button("Закрыть форму").matches(":disabled")).toBe(true);

    view.playbooks = [{ ...book, version: 2, text: "Удалённая v2" }];
    view.seq++;
    rejectSave(new ApiError(409, "conflict", "Stale version"));
    await flushAll();

    expect(bookFieldset?.disabled).toBe(false);
    expect(nameInput.matches(":disabled")).toBe(false);
    expect(textArea.matches(":disabled")).toBe(false);
    expect(textArea.value).toBe("Локальная правка v2");
    expect(button("Править поверх v2").matches(":disabled")).toBe(false);
    expect(button("Как новую").matches(":disabled")).toBe(false);

    // Clicking rule actions while instruction editor is open disables the editor during flight and keeps it editable after.
    button("Править поверх v2").click();
    await flushAll();
    let resolveCheck!: () => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((res) => { resolveCheck = res; }));
    button("Проверить сейчас").click();
    await flushAll();
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(true);
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.matches(":disabled")).toBe(true);
    view.seq++;
    resolveCheck();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.matches(":disabled")).toBe(false);
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Локальная правка v2");

    api.changeSchedule.mockImplementation(async (_n, _s, body) => {
      view.seq++;
      if (body.action === "pause") {
        view.rules[0]!.state = "paused";
        view.rules[0]!.revision++;
      } else if (body.action === "dismiss") {
        view.rules[0]!.alert = undefined;
      } else if (body.action === "save_playbook" && body.playbook) {
        view.playbooks = [{ ...body.playbook, id: "p", version: 3 }];
      }
    });
    button("Скрыть сигнал").click();
    await flushAll();
    button("Пауза").click();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Локальная правка v2");
    button("Сохранить инструкцию").click();
    await flushAll();
    expect(dialog.querySelector("textarea")).toBeNull();

    // 2. Playbook schedule form: inputs and select are disabled while create is pending.
    button("Ежедневно").click();
    await flushAll();
    let resolvePlaySchedule!: () => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((res) => { resolvePlaySchedule = res; }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(true);
    expect(dialog.querySelector<HTMLInputElement>("input[maxlength='300']")?.matches(":disabled")).toBe(true);
    expect(dialog.querySelector<HTMLSelectElement>("select")?.matches(":disabled")).toBe(true);
    view.seq++;
    resolvePlaySchedule();
    await flushAll();
    expect(dialog.querySelector("form")).toBeNull();

    // 3. Ordinary schedule form: fields are disabled while pending and restored with text on 409.
    button("Новое поручение").click();
    await flushAll();
    const reason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    reason.value = "Проверить релиз";
    reason.dispatchEvent(new Event("input", { bubbles: true }));
    const at = dialog.querySelector<HTMLInputElement>("input[type='datetime-local']")!;
    at.value = "2099-01-01T10:00";
    at.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    let rejectRule!: (err: unknown) => void;
    api.changeSchedule.mockImplementationOnce(() => new Promise<void>((_res, rej) => { rejectRule = rej; }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(true);
    expect(reason.matches(":disabled")).toBe(true);
    expect(dialog.querySelector<HTMLSelectElement>("select")?.matches(":disabled")).toBe(true);

    rejectRule(new ApiError(409, "conflict", "Stale seq"));
    await flushAll();
    expect(dialog.textContent).toContain("Данные изменились");
    expect(dialog.textContent).not.toContain("32 поручения");
    expect(dialog.querySelector<HTMLFieldSetElement>("form fieldset")?.disabled).toBe(false);
    expect(reason.matches(":disabled")).toBe(false);
    expect(reason.value).toBe("Проверить релиз");

    api.changeSchedule.mockRejectedValueOnce(new ApiError(409, "conflict", "Full", { reason: "schedule_limit" }));
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(dialog.textContent).toContain("32 поручения");
    expect(dialog.textContent).not.toContain("Данные изменились");
    expect(reason.value).toBe("Проверить релиз");
  } finally { await unmount(component); }
});

it("resets watch analysis limits on reconnect while preserving ordinary and playbook drafts", async () => {
  const { component, view, refresh, setOnline, button, dialog } = await open();
  try {
    view.enabled = view.supportsWatch = view.supportsPlaybooks = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Explain" };
    const book = { id: "p", name: "Daily", version: 1, text: "Summarize" };
    view.playbooks = [book];
    view.rules = [{
      id: "w1", sessionId: summary.id, revision: 1, state: "active",
      spec: { bindingId: "repo", reason: "Watch HEAD", zone: "UTC", at: "10:00", daily: false },
      watch: { initialHead: "A", head: "A", projectName: "repo", unavailable: false },
      analysisPlan: "watch-plan-1",
    }];
    await refresh();

    const limitInput = () => dialog.querySelector<HTMLInputElement>('input[type="number"]')!;
    limitInput().value = "6";
    limitInput().dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(limitInput().value).toBe("6");

    // Open playbook instruction draft alongside the watch card, then disconnect/reconnect.
    button("Новая инструкция").click();
    await flushAll();
    const bookName = dialog.querySelector<HTMLInputElement>("input[maxlength='100']")!;
    bookName.value = "Черновик инструкции";
    bookName.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    await setOnline(false);
    await setOnline(true);

    expect(limitInput().value).toBe("1");
    expect(dialog.querySelector<HTMLInputElement>("input[maxlength='100']")?.value).toBe("Черновик инструкции");
    button("Закрыть форму").click();
    await flushAll();

    // Playbook schedule draft survives reconnect.
    button("Ежедневно").click();
    await flushAll();
    const playRuleReason = dialog.querySelector<HTMLInputElement>("input[maxlength='300']")!;
    playRuleReason.value = "Утренний разбор";
    playRuleReason.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    await setOnline(false);
    await setOnline(true);
    expect(dialog.querySelector<HTMLInputElement>("input[maxlength='300']")?.value).toBe("Утренний разбор");
    button("Назад").click();
    await flushAll();

    // Ordinary schedule draft survives reconnect.
    button("Новое поручение").click();
    await flushAll();
    const ordinaryReason = dialog.querySelector<HTMLTextAreaElement>("form textarea")!;
    ordinaryReason.value = "Проверить деплой";
    ordinaryReason.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    await setOnline(false);
    await setOnline(true);
    expect(dialog.querySelector<HTMLTextAreaElement>("form textarea")?.value).toBe("Проверить деплой");
  } finally { await unmount(component); }
});

it("routes both kinds of reused history to the affected conversation for recovery", async () => {
  const { api, component, view, refresh, dialog, onScheduleLink } = await open();
  try {
    view.enabled = view.supportsWatch = view.supportsPlaybooks = true;
    const book = { id: "p", name: "Daily", version: 1, text: "Summarize" };
    view.playbooks = [book];
    view.rules = [
      { id: "w", sessionId: summary.id, revision: 3, state: "active",
        spec: { bindingId: "project", reason: "Observe", zone: "UTC", at: "10:00", daily: false },
        watch: { initialHead: "A", head: "B", projectName: "repo", unavailable: false },
        analysis: { limit: 2, remaining: 1, revoked: false },
        analysisIssue: { reason: "analysis_target_changed", targetSessionId: "first" } },
      { id: "p1", sessionId: summary.id, revision: 2, state: "paused",
        spec: { reason: "Daily", zone: "UTC", at: "10:00", daily: true, playbookId: "p", playbookVersion: 1 },
        instruction: book, analysis: { limit: 2, remaining: 1, revoked: true },
        analysisIssue: { reason: "analysis_target_changed", targetSessionId: "second" } },
    ];
    await refresh();
    const links = [...dialog.querySelectorAll("button")].filter(b => b.textContent?.includes("Проверить установку Pi"));
    expect(links).toHaveLength(2);
    expect(dialog.textContent).not.toContain("Разрешить авторазбор");
    view.rules[0]!.analysisIssue!.reason = "analysis_profile_changed";
    await refresh();
    const watch = [...dialog.querySelectorAll("section")].find(s => s.querySelector("h3")?.textContent === "Observe")!;
    expect(watch.textContent).not.toContain("Проверить установку Pi");
    expect(watch.textContent).toContain("прежние настройки");
    expect(watch.textContent).toContain("новое наблюдение");
    expect(watch.textContent).toContain("Параметры разбора");
    links.find(b => b.closest("#schedule-rule-p1"))!.click();
    await flushAll();
    expect(onScheduleLink).toHaveBeenCalledWith("work", "second");
    expect(api.changeSchedule).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});

it("inserts the current instruction for manual work and keeps the earlier version on a watch", async () => {
  const onQuote = vi.fn(() => true);
  const { component, view, refresh, dialog, button, api } = await open(true, 7, "v1", undefined, { onQuote });
  try {
    view.enabled = view.supportsPlaybooks = view.supportsContinuation = view.supportsWatch = true;
    const book = { id: "b", name: "Review", version: 2, text: "New instruction" };
    view.playbooks = [book];
    view.rules = [{ id: "event", sessionId: summary.id, revision: 9, state: "active", continuation: "here",
      spec: { bindingId: "repo", reason: "Check the code", zone: "", at: "", daily: false, playbookId: "b", playbookVersion: 1 },
      instruction: { ...book, version: 1, text: "Initial instruction" },
      watch: { initialHead: "A", head: "A", projectName: "app", unavailable: false },
    }];
    await refresh("codex");
    const cards = dialog.querySelectorAll("#schedule-rule-event");
    expect(cards).toHaveLength(1);
    expect(cards[0].textContent).toContain("Initial instruction");
    expect(cards[0].textContent).toContain("Исполнитель · codex");
    expect(cards[0].textContent).not.toContain("zavod-inbox.json");
    button("Вставить в чат").click();
    expect(onQuote).toHaveBeenCalledWith("work", summary.id, "Выполни инструкцию «Review» · v2\nNew instruction\n\n");
    expect(api.changeSchedule).not.toHaveBeenCalled();
  } finally { await unmount(component); }
});

it("renews the existing inbox after ten items, with at most ten more deliveries", async () => {
  const { api, component, view, refresh, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = view.supportsContinuation = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    const book = { id: "b", name: "Daily", version: 1, text: "Explain" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "repo", name: "Inbox" }];
    view.rules = [{ id: "stream", sessionId: summary.id, revision: 10, state: "paused", alert: "analysis_limit",
      spec: { reason: "Daily", zone: "UTC", at: "09:00", daily: true, playbookId: "b", playbookVersion: 1, bindingId: "repo" },
      instruction: book, analysisPlan: "renew", analysis: { limit: 10, remaining: 0, created: 10, revoked: false },
    }];
    await refresh();
    const card = dialog.querySelector("#schedule-rule-stream")!;
    expect(card.textContent).not.toContain("Создать новое правило");
    const input = card.querySelector<HTMLInputElement>('input[type="number"]')!;
    expect([input.min, input.max, input.value]).toEqual(["11", "20", "11"]);
    const approve = [...card.querySelectorAll("button")].find(b => b.textContent?.includes("Разрешить авторазбор"))!;
    approve.click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenCalledWith("work", summary.id, {
      action: "approve_analysis", ruleId: "stream", limit: 11, expectedSeq: view.seq, plan: "renew",
    });
  } finally { await unmount(component); }
});

it.each([undefined, "proj"])("offers a new rule on an older owner at 10/10 (binding %s)", async bindingId => {
  const { api, component, view, refresh, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    const book = { id: "p", name: "Daily", version: 2, text: "Summarize" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "proj", name: "Tasks" }];
    view.rules = [
      {
        id: "r10", sessionId: summary.id, revision: 10, state: "paused", alert: "analysis_limit",
        spec: { reason: "Daily 10", zone: "UTC", at: "09:00", daily: true, playbookId: "p", playbookVersion: 1, bindingId },
        instruction: { ...book, version: 1 },
        analysis: { limit: 10, remaining: 0, revoked: false },
      },
      {
        id: "r-res", sessionId: summary.id, revision: 3, state: "paused",
        spec: { reason: "Inbox reserved", zone: "UTC", at: "10:00", daily: true, bindingId: "proj", playbookId: "p", playbookVersion: 2 },
        instruction: book,
        analysisPlan: "plan-res",
        analysis: { limit: 2, remaining: 1, reserved: 1, created: 2, revoked: false },
      },
    ];
    await refresh();

    const r10Card = dialog.querySelector("#schedule-rule-r10")!;
    expect(r10Card.textContent).toContain("На паузе · лимит исчерпан");
    expect(r10Card.textContent).toContain("Передано 10 из 10");
    expect(r10Card.textContent).toContain("Для продолжения создайте новое правило.");
    expect(r10Card.textContent?.includes("правило. Оно заново проверит все входящие")).toBe(!!bindingId);
    expect(r10Card.querySelector('input[type="number"]')).toBeNull();
    expect(r10Card.textContent).not.toContain("Условия и разрешение");

    const dismissBtn = [...r10Card.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Скрыть сигнал")!;
    expect(dismissBtn).toBeDefined();
    dismissBtn.click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", ruleId: "r10", expectedSeq: view.seq,
    });

    const rResCard = dialog.querySelector("#schedule-rule-r-res")!;
    expect(rResCard.textContent).toContain("Передано 1 из 2 · резерв 1");
    expect(rResCard.textContent).toContain("Создано разговоров 2 из 2 · лимит разговоров достигнут");
    expect(rResCard.textContent).toContain("Ожидаем завершения текущей передачи (резерв 1)");
    const limitInput = rResCard.querySelector<HTMLInputElement>('input[type="number"]')!;
    expect(limitInput.min).toBe("2");
    expect(limitInput.max).toBe("10");
    const approveBtn = [...rResCard.querySelectorAll("button")].find((b) => b.textContent?.includes("Разрешить авторазбор"))!;
    expect(approveBtn.disabled).toBe(true);

    view.rules[1]!.analysis = { limit: 3, remaining: 3, reserved: 0, created: 3, revoked: true };
    await refresh();
    expect(limitInput.min).toBe("3");
    limitInput.value = "2";
    limitInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(approveBtn.disabled).toBe(true);
    limitInput.value = "3";
    limitInput.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(approveBtn.disabled).toBe(false);

    // Clicking "Создать новое правило" from 10/10 opens create form (no ruleId) with latest book version.
    const newRuleBtn = [...r10Card.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Создать новое правило · v2")!;
    newRuleBtn.click();
    await flushAll();
    dialog.querySelector("form")!.dispatchEvent(new Event("submit", { cancelable: true }));
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, expect.objectContaining({
      action: "create",
      ruleId: undefined,
      spec: expect.objectContaining({ reason: "Daily 10", playbookId: "p", playbookVersion: 2 }),
    }));
  } finally { await unmount(component); }
});

it("supports explicit retry after proven not_sent, explicit update analysis, stale guard, and drift guidance", async () => {
  const { api, component, view, refresh, setOnline, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    view.analysisTarget = { modelId: "local/model", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    const book = { id: "p", name: "Inbox", version: 1, text: "Check task" };
    view.playbooks = [book];
    const stamp = "2027-01-01T00:00:00Z";
    view.results = [
      {
        seq: 12, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-retry",
        projectName: "Tasks", object: { id: "A1", version: "1" }, playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "blocked", deliveryState: "not_sent", reason: "source_changed", attemptId: "a1", turnId: "t1" },
        followUp: { mode: "retry", version: "2", playbookVersion: 1, plan: "retry-plan-1" },
      },
      {
        seq: 11, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-upd",
        projectName: "Tasks", object: { id: "B1", version: "1" }, updatedVersion: "2", playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "completed", deliveryState: "delivered", attemptId: "a2", turnId: "t2" },
        followUp: { mode: "update", version: "2", playbookVersion: 1, plan: "upd-plan-1" },
      },
      {
        seq: 10, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-unc",
        projectName: "Tasks", object: { id: "C1", version: "1" }, playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "uncertain", deliveryState: "uncertain", attemptId: "a3", turnId: "t3" },
      },
    ];
    await refresh();

    const retryCard = dialog.querySelector("#schedule-result-12")!;
    expect(retryCard.textContent).toContain("Передача не состоялась · ход не списан");
    const uncCard = dialog.querySelector("#schedule-result-10")!;
    expect(uncCard.textContent).toContain("Исход неизвестен");
    expect(uncCard.textContent).not.toContain("Повторить разбор");

    // 1. Proven not_sent explicit retry confirmation submits rerun_playbook.
    button("Повторить разбор").click();
    await flushAll();
    expect(retryCard.textContent).toContain("Повторить разбор в прежнем разговоре");
    expect(retryCard.textContent).toContain("версия 2 (после #12)");
    button("Подтвердить повтор · v2").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "rerun_playbook", expectedSeq: view.seq, ruleId: "r1", resultSeq: 12, versionId: "2", plan: "retry-plan-1",
    });

    // 2. Update analysis preserves completed status of v1, detects stale plan, and resets on reconnect.
    const updCard = dialog.querySelector("#schedule-result-11")!;
    expect(updCard.textContent).toContain("Разбор завершён");
    expect(updCard.textContent).toContain("Обнаружена новая версия · 2");
    expect(updCard.textContent).toContain("Скрыть сигнал разбора");
    button("Разобрать обновление").click();
    await flushAll();
    expect(button("Подтвердить разбор обновления · v2")).toBeDefined();
    view.results[1]!.followUp = { mode: "update", version: "3", playbookVersion: 1, plan: "upd-plan-2" };
    await refresh();
    expect(updCard.textContent).toContain("Условия или снимок изменились");
    expect(button("Подтвердить разбор обновления · v2")).toBeUndefined();
    await setOnline(false);
    await setOnline(true);
    expect(button("Разобрать обновление")).toBeDefined();

    // 3. Drift conflict guides operator to run "Проверить сейчас".
    button("Разобрать обновление").click();
    await flushAll();
    api.changeSchedule.mockRejectedValueOnce(new ApiError(409, "conflict", "inbox snapshot changed; run check first"));
    button("Подтвердить разбор обновления · v3").click();
    await flushAll();
    expect(dialog.textContent).toContain("нажмите «Проверить сейчас»");
  } finally { await unmount(component); }
});

it("refreshes pending isolated analysis from scheduleSeq updates without background polling", async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  try {
    const { api, component, view, refresh, dialog, button } = await open();
    try {
      const stamp = "2027-01-01T10:00:00Z";
      view.results = [{
        seq: 7, ruleId: "w1", reason: "Watch", outcome: "changed", targetSessionId: "bg-child",
        dueAt: stamp, checkedAt: stamp, startedAt: stamp,
        analysis: { status: "delivered", deliveryState: "delivered", attemptId: "a1", turnId: "t1" },
      }];
      await refresh();
      const callsAfterOpen = api.getSessionSchedules.mock.calls.length;
      expect(dialog.textContent).toContain("Pi принял команду");
      expect(button("Скрыть сигнал")).toBeUndefined();

      // Waiting well past the old 1.5s interval must not trigger any polling fetch.
      await vi.advanceTimersByTimeAsync(5000);
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(callsAfterOpen);

      // A shell delta bumping owner's scheduleSeq refreshes the dialog immediately.
      view.results[0]!.analysis = { status: "completed", deliveryState: "delivered", attemptId: "a1", turnId: "t1" };
      await refresh();
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(callsAfterOpen + 1);
      expect(dialog.textContent).toContain("Разбор завершён");
      expect(button("Скрыть сигнал").disabled).toBe(false);
    } finally { await unmount(component); }
  } finally {
    vi.useRealTimers();
  }
});

it("offers «Проверить установку Pi» on follow-up analysis_target_changed for a live target only", async () => {
  let missingTarget = false;
  const { component, view, refresh, dialog, onScheduleLink } = await open(true, 7, "v1", (_node, id) => !(missingTarget && id === "bg-b"));
  try {
    const book = { id: "p", name: "Inbox", version: 1, text: "Check" };
    const stamp = "2027-01-01T10:00:00Z";
    view.enabled = view.supportsPlaybooks = true;
    view.playbooks = [book];
    view.results = [
      {
        seq: 21, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-b",
        projectName: "Tasks", object: { id: "B", version: "1" }, updatedVersion: "2", playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "completed", deliveryState: "delivered", attemptId: "a2", turnId: "t2" },
        followUp: { mode: "update", version: "2", playbookVersion: 1, reason: "analysis_target_changed" },
      },
      {
        seq: 20, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-c",
        projectName: "Tasks", object: { id: "C", version: "1" }, updatedVersion: "2", playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "completed", deliveryState: "delivered", attemptId: "a3", turnId: "t3" },
        followUp: { mode: "update", version: "2", playbookVersion: 1, reason: "analysis_profile_changed" },
      },
    ];
    await refresh();

    const cardB = dialog.querySelector("#schedule-result-21")!;
    const cardC = dialog.querySelector("#schedule-result-20")!;
    expect(cardB.textContent).toContain("Разбор обновления недоступен · условия запуска Pi изменились");
    const btnB = [...cardB.querySelectorAll("button")].find(b => b.textContent?.trim() === "Проверить установку Pi");
    expect(btnB).toBeDefined();
    expect([...cardC.querySelectorAll("button")].find(b => b.textContent?.trim() === "Проверить установку Pi")).toBeUndefined();

    btnB!.click();
    await flushAll();
    expect(onScheduleLink).toHaveBeenCalledWith("work", "bg-b");

    // Reopen with missing target: button must not appear.
    missingTarget = true;
    document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    const reopenedB = document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!.querySelector("#schedule-result-21")!;
    expect(reopenedB.textContent).toContain("Фоновый разговор недоступен");
    expect([...reopenedB.querySelectorAll("button")].find(b => b.textContent?.trim() === "Проверить установку Pi")).toBeUndefined();
  } finally { await unmount(component); }
});

it("disables draft-discarding playbook buttons while editing and re-enables them after closing", async () => {
  const { component, view, refresh, button, dialog } = await open();
  try {
    view.enabled = view.supportsPlaybooks = true;
    const book = { id: "p1", name: "Daily", version: 2, text: "Check items" };
    view.playbooks = [book];
    view.inboxTargets = [{ bindingId: "proj", name: "Tasks" }];
    view.rules = [
      {
        id: "r-act", sessionId: summary.id, revision: 2, state: "active", alert: "changed",
        spec: { reason: "Active rule", zone: "UTC", at: "09:00", daily: true, bindingId: "proj", playbookId: "p1", playbookVersion: 2 },
        instruction: book, analysis: { limit: 2, remaining: 2, created: 0, revoked: false },
      },
      {
        id: "r-10", sessionId: summary.id, revision: 3, state: "paused",
        spec: { reason: "Done 10", zone: "UTC", at: "10:00", daily: true, playbookId: "p1", playbookVersion: 2 },
        instruction: book, analysis: { limit: 10, remaining: 0, revoked: false },
      },
    ];
    await refresh();

    // 1. Open instruction draft form: destructive transitions disabled, non-destructive actions & regular schedule stay enabled.
    button("Изменить текст").click();
    await flushAll();
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Мой черновик инструкции";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    expect(button("Новая инструкция").disabled).toBe(true);
    expect(button("Изменить правило · v2").disabled).toBe(true);
    expect(button("Создать новое правило · v2").disabled).toBe(true);
    expect(button("Пауза").disabled).toBe(false);
    expect(button("Проверить сейчас").disabled).toBe(false);
    expect(button("Отменить").disabled).toBe(false);
    expect(button("Скрыть сигнал об обновлениях").disabled).toBe(false);
    expect(button("Новое поручение").disabled).toBe(false);

    // Regular schedule open -> back keeps instruction draft intact.
    button("Новое поручение").click();
    await flushAll();
    button("К списку").click();
    await flushAll();
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Мой черновик инструкции");

    // Closing editor re-enables playbook transitions.
    button("Закрыть форму").click();
    await flushAll();
    expect(button("Новая инструкция").disabled).toBe(false);
    expect(button("Изменить правило · v2").disabled).toBe(false);
    expect(button("Создать новое правило · v2").disabled).toBe(false);

    // 2. Open schedule form: transitions disabled until exiting with Назад.
    button("Ежедневно").click();
    await flushAll();
    expect(button("Новая инструкция").disabled).toBe(true);
    expect(button("Изменить правило · v2").disabled).toBe(true);
    expect(button("Создать новое правило · v2").disabled).toBe(true);
    button("Назад").click();
    await flushAll();
    expect(button("Новая инструкция").disabled).toBe(false);
    expect(button("Изменить правило · v2").disabled).toBe(false);
  } finally { await unmount(component); }
});

it("surfaces manual problem dismiss without ruleId and item_removed guidance without dead follow-up button", async () => {
  const { api, component, view, refresh, button, dialog } = await open();
  try {
    const book = { id: "p1", name: "Manual", version: 1, text: "Check" };
    const stamp = "2027-01-01T10:00:00Z";
    view.supportsPlaybooks = true;
    view.playbooks = [book];
    view.problem = {
      seq: 31, ruleId: "", reason: "Manual", trigger: "manual", targetSessionId: "bg-fail",
      playbook: book, dueAt: stamp, checkedAt: stamp, outcome: "playbook",
      analysis: { status: "failed", reason: "pi_turn_failed", turnId: "t-fail" },
    };
    view.results = [
      view.problem,
      {
        seq: 20, ruleId: "r1", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-rem",
        projectName: "Tasks", object: { id: "A1", version: "1" }, playbook: book,
        dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "completed", deliveryState: "delivered", attemptId: "a1", turnId: "t1" },
        followUp: { mode: "update", version: "2", playbookVersion: 1, reason: "item_removed" },
      },
    ];
    await refresh();

    expect(button("К проблемному ходу")).toBeDefined();
    button("Скрыть этот сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", expectedSeq: view.seq, ruleId: undefined, resultSeq: 31,
    });

    const remCard = dialog.querySelector("#schedule-result-20")!;
    expect(remCard.textContent).toContain("Разбор обновления недоступен · записи нет в zavod-inbox.json");
    expect([...remCard.querySelectorAll("button")].find(b => b.textContent?.trim() === "Разобрать обновление")).toBeUndefined();
  } finally { await unmount(component); }
});

it("refreshes follow-up offers only when owner work starts or clears", async () => {
  const { component, api, setSummary } = await open();
  try {
    for (const field of ["queuedCount", "pendingDialogsCount", "runningSubagentCount"] as const) {
      const before = api.getSessionSchedules.mock.calls.length;
      await setSummary({ [field]: 1 });
      await setSummary({ [field]: 2 });
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(before + 1);
      await setSummary({ [field]: 0 });
      expect(api.getSessionSchedules).toHaveBeenCalledTimes(before + 2);
    }
  } finally { await unmount(component); }
});

it("refreshes open dialog on first turn and profile change without timers, unrelated fetches, or draft loss", async () => {
  const { api, component, view, setSummary, setProfile, button, dialog } = await open();
  try {
    view.supportsPlaybooks = true;
    view.analysisReason = "history_required";
    view.playbooks = [{ id: "p1", name: "Check", version: 1, text: "Inspect" }];
    await setProfile({ nativeSessionId: undefined, modelId: "lab/fixture" });
    expect(dialog.textContent).toContain("сначала отправьте сообщение");
    expect(button("Выполнить один раз").disabled).toBe(true);

    // Unrelated summary updates must not re-fetch schedules.
    const readsBeforeNoise = api.getSessionSchedules.mock.calls.length;
    await setSummary({ title: "Renamed", updatedAt: "2027-01-02T00:00:00Z" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(readsBeforeNoise);

    // First turn records nativeSessionId without bumping scheduleSeq -> enables one-shot run.
    view.analysisReason = undefined;
    view.analysisTarget = { modelId: "lab/fixture", thinkingLevel: "off", endpoint: "http://127.0.0.1:9180/v1", instruction: "Analyze" };
    view.playbooks = [{ id: "p1", name: "Check", version: 1, text: "Inspect", runPlan: "plan-fixture" }];
    await setProfile({ nativeSessionId: "/tmp/s1.jsonl" });
    expect(api.getSessionSchedules).toHaveBeenCalledTimes(readsBeforeNoise + 1);
    expect(dialog.textContent).not.toContain("сначала отправьте сообщение");
    expect(button("Выполнить один раз").disabled).toBe(false);

    // Open one-shot confirmation, then change model -> shows new model and hides stale confirm button.
    button("Выполнить один раз").click();
    await flushAll();
    expect(dialog.textContent).toContain("lab/fixture");
    expect(button("Подтвердить один ход")).toBeDefined();
    view.analysisTarget = { ...view.analysisTarget, modelId: "lab/second" };
    view.playbooks = [{ id: "p1", name: "Check", version: 1, text: "Inspect", runPlan: "plan-second" }];
    await setProfile({ modelId: "lab/second" });
    expect(dialog.textContent).toContain("lab/second");
    expect(dialog.textContent).not.toContain("lab/fixture");
    expect(dialog.textContent).toContain("Условия изменились");
    expect(button("Подтвердить один ход")).toBeUndefined();
    button("Назад").click();
    await flushAll();

    // Open instruction draft survives a live profile/readiness refresh.
    button("Изменить текст").click();
    await flushAll();
    const textArea = dialog.querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Несброшенный черновик";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await setProfile({ thinkingLevel: "high" });
    expect(dialog.querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Несброшенный черновик");
  } finally { await unmount(component); }
});

it("shows a late git init re-attach hint on watch creation only when attached non-Git folders exist", async () => {
  const { component, view, refresh, button, dialog } = await open();
  try {
    const hint = "Если Git появился в папке позже, отсоедините проект и присоедините его снова.";
    const dir = { bindingId: "dir-1", name: "folder" };
    const repo = { bindingId: "repo-1", name: "app" };
    view.enabled = view.supportsWatch = true;
    await refresh();
    button("Следить за изменениями").click();
    await flushAll();
    expect(dialog.textContent).not.toContain(hint);

    for (const [inbox, git, want] of [
      [[dir], [], true],
      [[dir, repo], [repo], true],
      [[repo], [repo], false],
    ] as const) {
      view.inboxTargets = [...inbox];
      view.gitTargets = [...git];
      await refresh();
      expect(dialog.textContent?.includes(hint)).toBe(want);
    }

    // Editing an existing watch hides the creation hint even with a non-Git folder attached.
    button("К списку").click();
    await flushAll();
    view.inboxTargets = [dir, repo];
    view.rules = [{
      id: "w1", sessionId: summary.id, revision: 1, state: "active", nextAt: "2099-01-01T10:00:00Z",
      spec: { bindingId: "repo-1", reason: "Watch", zone: "UTC", at: "2099-01-01T10:00", daily: false },
      watch: { initialHead: "A", head: "A", projectName: "app", unavailable: false },
    }];
    await refresh();
    button("Изменить").click();
    await flushAll();
    expect(dialog.textContent).not.toContain(hint);
  } finally { await unmount(component); }
});

it("blocks dialog-closing links and draft inserts while editing a playbook or schedule without breaking reading or intentional close", async () => {
  const stamp = "2027-01-01T10:00:00Z";
  const head = "a".repeat(40);
  const book = { id: "p1", name: "Daily", version: 1, text: "Original text" };
  const onQuote = vi.fn(() => true);
  const onOpenTurn = vi.fn(() => true);
  const { component, view, refresh, setOnline, onScheduleLink } = await open(true, 7, "v1", undefined, {
    onQuote,
    onOpenTurn,
    getScheduleMessages: vi.fn(async () => ({
      sessionId: "bg-watch", nodeEpoch: "v1", lastSeq: 26, nextAfterSeq: 26, hasMore: false,
      messages: [{ seq: 26, kind: "message" as const, role: "assistant" as const, turnId: "t-ok", text: "Итог разбора", createdAt: stamp }],
    })),
  });
  try {
    Object.assign(view, {
      enabled: true, supportsWatch: true, supportsPlaybooks: true,
      playbooks: [book], inboxTargets: [{ bindingId: "proj", name: "Tasks" }], gitTargets: [{ bindingId: "proj", name: "Tasks" }],
      problem: {
        seq: 30, ruleId: "", reason: "Manual fail", trigger: "manual", targetSessionId: "bg-fail",
        playbook: book, dueAt: stamp, checkedAt: stamp, outcome: "playbook",
        analysis: { status: "failed", reason: "pi_turn_failed", turnId: "t-fail" },
      },
      rules: [{
        id: "w1", sessionId: summary.id, revision: 2, state: "active", alert: "changed",
        spec: { bindingId: "proj", reason: "Watch repo", zone: "UTC", at: "2099-01-01T10:00", daily: false },
        watch: { initialHead: "0".repeat(40), head, projectName: "Tasks", unavailable: false },
        analysis: { limit: 2, remaining: 1, revoked: false },
        analysisIssue: { reason: "analysis_target_changed", targetSessionId: "bg-watch" },
      }],
      results: [
        {
          seq: 25, ruleId: "w1", reason: "Watch repo", outcome: "changed", targetSessionId: "bg-watch",
          projectName: "Tasks", head, startedAt: stamp, dueAt: stamp, checkedAt: stamp,
          versions: [{ id: head }], analysis: { status: "completed", deliveryState: "delivered", turnId: "t-ok" },
        },
        {
          seq: 20, ruleId: "w1", reason: "Watch repo", outcome: "changed", targetSessionId: "bg-watch",
          projectName: "Tasks", head: "b".repeat(40), startedAt: stamp, dueAt: stamp, checkedAt: stamp,
          analysis: { status: "blocked", reason: "busy" },
        },
        {
          seq: 18, ruleId: "r-pb", reason: "Inbox", trigger: "inbox", targetSessionId: "bg-inbox",
          projectName: "Tasks", object: { id: "A1", version: "1" }, playbook: book,
          dueAt: stamp, checkedAt: stamp, outcome: "playbook",
          analysis: { status: "completed", deliveryState: "delivered", turnId: "t-in" },
          followUp: { mode: "update", version: "2", playbookVersion: 1, reason: "analysis_target_changed" },
        },
      ],
    });
    await refresh();
    const dialog = () => document.querySelector<HTMLElement>('[data-testid="schedule-dialog"]')!;
    const buttons = (name: string) => [...dialog().querySelectorAll("button")].filter((b) => b.textContent?.trim() === name);
    const btn = (name: string) => buttons(name)[0];
    const openBackground = "Открыть ход в фоне (без инструментов)";
    const navNames = ["К проблемному ходу", openBackground, "Продолжить вручную"];
    expect(buttons(openBackground)).toHaveLength(3);
    const preview = btn("Показать разбор")!;
    expect(preview.classList.contains("primary")).toBe(true);
    expect(preview.compareDocumentPosition(btn(openBackground)!)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    const expectLocked = (locked: boolean) => {
      for (const name of navNames) {
        const entries = buttons(name);
        expect(entries.length).toBeGreaterThan(0);
        expect(entries.every(b => b.disabled === locked)).toBe(true);
      }
      expect(buttons("Проверить установку Pi").every((b) => b.disabled === locked)).toBe(true);
      expect(Boolean(btn("Добавить версию в черновик"))).toBe(!locked);
    };

    expectLocked(false);

    // 1. Instruction form: locks indirect closing/insert actions, keeps reading & safe actions, survives reconnect.
    btn("Изменить текст")!.click();
    await flushAll();
    const textArea = dialog().querySelector<HTMLTextAreaElement>("textarea")!;
    textArea.value = "Несохранённая правка";
    textArea.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();

    expect(dialog().textContent).toContain("сохраните или закройте форму");
    expectLocked(true);
    btn("Показать разбор")!.click();
    await flushAll();
    expect(dialog().textContent).toContain("Итог разбора");
    expect(btn("Добавить в черновик")).toBeUndefined();
    expect(btn("Проверить сейчас")?.disabled).toBe(false);
    expect(btn("Отметить проверенной")?.disabled).toBe(false);
    expect(btn("Скрыть этот сигнал")?.disabled).toBe(false);
    btn("Проверить сейчас")!.click();
    await flushAll();
    await setOnline(false);
    await setOnline(true);
    expect(dialog().querySelector<HTMLTextAreaElement>("textarea")?.value).toBe("Несохранённая правка");
    expectLocked(true);

    btn("Закрыть форму")!.click();
    await flushAll();
    expectLocked(false);

    // 2. Schedule form: locks indirect actions; intentional close via X still discards draft and restores inserts.
    btn("Ежедневно")!.click();
    await flushAll();
    expect(dialog().textContent).toContain("сохраните правило или нажмите «Назад»");
    expectLocked(true);
    expect(onQuote).not.toHaveBeenCalled();
    expect(onScheduleLink).not.toHaveBeenCalled();

    dialog().querySelector<HTMLButtonElement>('button[aria-label="Закрыть"]')!.click();
    await flushAll();
    document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!.click();
    await flushAll();
    expect(dialog().querySelector<HTMLInputElement>("input[maxlength='300']")).toBeNull();
    btn("Добавить версию в черновик")!.click();
    await flushAll();
    expect(onQuote).toHaveBeenCalledTimes(1);
  } finally { await unmount(component); }
});

it("renders distinct alerts and targeted dismiss for manual deleted-uncertain and not_sent while keeping completed/cancelled-before-write quiet", async () => {
  const { api, component, view, setSummary, button, dialog } = await open();
  try {
    const book = { id: "p1", name: "Manual", version: 1, text: "Check" };
    const stamp = "2027-01-01T10:00:00Z";
    const bell = () => document.querySelector<HTMLButtonElement>('[data-testid="session-schedules"]')!;
    const hasDismiss = (seq: number) =>
      [...dialog.querySelector(`#schedule-result-${seq}`)!.querySelectorAll("button")].some((b) => b.textContent?.trim() === "Скрыть сигнал");
    view.supportsPlaybooks = true;
    view.playbooks = [book];

    // 1. Deleted uncertain -> red bell, no dead turn link, dismiss in problem & history; controls stay quiet.
    view.problem = {
      seq: 14, ruleId: "", reason: "Manual", trigger: "manual", targetSessionId: "bg-lost",
      playbook: book, dueAt: stamp, checkedAt: stamp, outcome: "playbook",
      analysis: { status: "deleted", reason: "uncertain", deliveryState: "uncertain" },
    };
    view.results = [
      view.problem,
      { ...view.problem, seq: 12, targetSessionId: "bg-ok", analysis: { status: "deleted", reason: "delivered", deliveryState: "delivered" } },
      { ...view.problem, seq: 11, targetSessionId: "bg-before", analysis: { status: "deleted", reason: "not_sent", deliveryState: "not_sent" } },
    ];
    view.seq = 8;
    await setSummary({ scheduleAlert: "analysis_uncertain", scheduleSeq: 8 });
    expect(bell().getAttribute("aria-label")).toBe("Поручения. Проверьте исход разбора");
    expect(bell().classList.contains("text-status-danger")).toBe(true);
    expect(dialog.textContent).toContain("Разговор удалён · передача не подтверждена · учтён 1 ход без повтора");
    expect(button("К проблемному ходу")).toBeUndefined();
    expect([hasDismiss(14), hasDismiss(12), hasDismiss(11)]).toEqual([true, false, false]);
    button("Скрыть этот сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", expectedSeq: 8, ruleId: undefined, resultSeq: 14,
    });

    // 2. Proven not_sent on live target -> non-red "Разбор не запущен", exact reason, targeted dismiss.
    view.problem = {
      ...view.problem, seq: 20, targetSessionId: "bg-early",
      analysis: { status: "blocked", deliveryState: "not_sent", reason: "launch_unavailable", turnId: "t-early" },
    };
    view.results = [view.problem];
    view.seq = 9;
    await setSummary({ scheduleAlert: "analysis_blocked", scheduleSeq: 9 });
    expect(bell().getAttribute("aria-label")).toBe("Поручения. Разбор не запущен");
    expect(bell().classList.contains("text-status-danger")).toBe(false);
    expect(bell().classList.contains("text-accent")).toBe(true);
    expect(dialog.textContent).toContain("Передача не состоялась · ход не списан · Pi не готов к безопасному запуску");
    expect(hasDismiss(20)).toBe(true);
    button("Скрыть сигнал").click();
    await flushAll();
    expect(api.changeSchedule).toHaveBeenLastCalledWith("work", summary.id, {
      action: "dismiss", expectedSeq: 9, ruleId: undefined, resultSeq: 20,
    });
  } finally { await unmount(component); }
});
