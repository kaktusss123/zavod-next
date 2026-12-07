import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog, QueuedMessage, Session, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  installReadingGeometryMock,
  type ReadingGeometryMock,
} from "./readingGeometryMock.js";
import {
  createMemoryStorage,
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-1",
    version: 1,
    text: "Paused queued prompt",
    state: "paused",
    createdAt: "2026-12-07T00:00:01Z",
    updatedAt: "2026-12-07T00:00:01Z",
    ...overrides,
  };
}

async function openWithSnapshot(
  stores: AppStores,
  opts: {
    nodeId?: string;
    session?: Partial<Session>;
    events?: StreamEvent[];
    queue?: QueuedMessage[];
    dialogs?: Dialog[];
    seq?: number;
  } = {},
): Promise<string> {
  const nodeId = opts.nodeId ?? "node-local";
  const session = makeSession(opts.session);
  const subId = stores.session.open(nodeId, session.id);
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId,
    sessionId: session.id,
    nodeEpoch: "epoch-1",
    seq: opts.seq ?? 1,
    state: {
      session,
      streams: [makeRootStream({ sessionId: session.id })],
      events: opts.events ?? [],
      queue: opts.queue ?? [],
      dialogs: opts.dialogs ?? [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
  await flushAll();
  return subId;
}

describe("Pi uncertain banner, Mac<->Linux unreachable draft/selection, retry wording, and 390x720 unified restart", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
  let geometry: ReadingGeometryMock | null = null;

  async function mountApp(stores: AppStores, viewportWidth = 1365): Promise<void> {
    const layout = new LayoutStore({ viewportWidth, storage: null });
    mounted.push(
      mount(App, { target: host, props: { stores, layout, autoStart: false } }),
    );
    await flushAll();
  }

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
    mounted = [];
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    while (mounted.length > 0) unmount(mounted.pop()!);
    host.remove();
    geometry?.restore();
    geometry = null;
    vi.restoreAllMocks();
  });

  it("hides permanent English Uncertain delivery banner for historical Pi turns and shows Russian banner only for active uncertainty", async () => {
    const stores = createTestStores();
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    // Historical uncertain turn on an idle session (e.g. after restart) must NOT pin top banner
    await openWithSnapshot(stores, {
      session: {
        id: "sess-pi",
        harness: "pi",
        status: "idle",
        hasUncertain: true,
      },
      events: [
        {
          seq: 1,
          sessionId: "sess-pi",
          streamId: "stream-root",
          turnId: "turn-old",
          createdAt: "2026-12-07T00:00:01Z",
          payload: {
            kind: "message",
            role: "user",
            text: "Historical prompt",
            deliveryAttemptId: "att-old",
            deliveryState: "uncertain",
          },
        },
        {
          seq: 2,
          sessionId: "sess-pi",
          streamId: "stream-root",
          turnId: "turn-old",
          createdAt: "2026-12-07T00:00:02Z",
          payload: {
            kind: "turn",
            status: "uncertain",
            deliveryAttemptId: "att-old",
            deliveryState: "uncertain",
          },
        },
      ],
    });

    expect(host.querySelector('[data-testid="active-uncertain-banner"]')).toBeNull();
    expect(host.textContent).not.toContain("Uncertain delivery detected");
    expect(host.textContent).not.toContain("Resync");

    // Active uncertain item still in live queue DOES show Russian banner with Сверить
    await openWithSnapshot(stores, {
      session: {
        id: "sess-pi",
        harness: "pi",
        status: "idle",
        hasUncertain: true,
      },
      queue: [
        makeQueued({
          id: "q-unc",
          sessionId: "sess-pi",
          state: "uncertain",
          text: "Active uncertain queued item",
        }),
      ],
      seq: 3,
    });

    const banner = host.querySelector<HTMLElement>(
      '[data-testid="active-uncertain-banner"]',
    )!;
    expect(banner).not.toBeNull();
    expect(banner.textContent).toContain(
      "При отправке возникла неопределённость. Сверьте последние отметки в ленте и очереди. Автоматического повтора нет.",
    );
    expect(banner.textContent).not.toContain("Uncertain delivery detected");
    expect(
      banner.querySelector('[data-testid="active-uncertain-resync-btn"]')?.textContent,
    ).toContain("Сверить");
  });

  it("preserves 630-char local draft, 17-55 selection, and scrollTop across Mac <-> unreachable Linux <-> Mac <-> reconnected Linux without stealing focus", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-linux"] = {
      ...stores.shell.nodes["node-local"],
      nodeId: "node-linux",
      name: "linux-box",
      role: "node",
      state: "online",
    };
    stores.shell.sessionsByNode["node-linux"] = [
      {
        id: "sess-linux",
        nodeId: "node-linux",
        title: "Linux work",
        harness: "codex",
        status: "idle",
        hasUncertain: false,
        pendingDialogsCount: 0,
        queuedCount: 0,
        queuePaused: false,
        createdAt: "2026-12-07T00:00:00Z",
        updatedAt: "2026-12-07T00:00:00Z",
      },
    ];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    // 1. Open Linux session, type 630-char draft, select 17-55, scroll to 120
    await openWithSnapshot(stores, {
      nodeId: "node-linux",
      session: { id: "sess-linux", status: "idle" },
    });
    const linuxDraft = "L".repeat(630);
    const ta = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    ta.value = linuxDraft;
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    ta.setSelectionRange(17, 55);
    ta.scrollTop = 120;
    ta.dispatchEvent(new Event("select", { bubbles: true }));
    ta.dispatchEvent(new Event("scroll", { bubbles: true }));
    await flushAll();

    // 2. Linux node goes offline; switch to Mac and type Mac draft
    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-linux": { ...stores.shell.nodes["node-linux"], state: "offline" },
    };
    await openWithSnapshot(stores, {
      nodeId: "node-local",
      session: { id: "sess-1", status: "idle" },
    });
    ta.value = "Mac draft text";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    expect(ta.value).toBe("Mac draft text");

    // 3. Return to unreachable Linux (NO snapshot delivered!)
    stores.session.open("node-linux", "sess-linux");
    stores.session.handleFrame({
      type: "session.subscription_error",
      subId: stores.session.activeSubId!,
      nodeId: "node-linux",
      sessionId: "sess-linux",
      code: "node_offline",
    });
    await flushAll();

    // Local draft is visible (readonly, copyable), selection 17-55 and scrollTop 120 preserved, send blocked
    expect(stores.session.session).toBeNull();
    expect(ta.value).toBe(linuxDraft);
    expect(ta.readOnly).toBe(true);
    expect(ta.selectionStart).toBe(17);
    expect(ta.selectionEnd).toBe(55);
    expect(ta.scrollTop).toBe(120);
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.disabled,
    ).toBe(true);

    // 4. Switch back to Mac, then restore Linux connection and return with snapshot
    await openWithSnapshot(stores, {
      nodeId: "node-local",
      session: { id: "sess-1", status: "idle" },
    });
    expect(ta.value).toBe("Mac draft text");

    stores.shell.nodes = {
      ...stores.shell.nodes,
      "node-linux": { ...stores.shell.nodes["node-linux"], state: "online" },
    };

    // Focus another element before returning & receiving background snapshot
    const sidebarBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="sidebar-open-btn"]',
    );
    sidebarBtn?.focus();
    const prevActive = document.activeElement;

    const subLinuxBack = stores.session.open("node-linux", "sess-linux");
    await flushAll();
    // Still shows 630-char draft + 17-55 while loading
    expect(ta.value).toBe(linuxDraft);
    expect(ta.selectionStart).toBe(17);
    expect(ta.selectionEnd).toBe(55);

    // Snapshot arrives in background -> must preserve 17-55, scrollTop 120, and NOT steal focus
    stores.session.handleFrame({
      type: "session.snapshot",
      subId: subLinuxBack,
      nodeId: "node-linux",
      sessionId: "sess-linux",
      nodeEpoch: "epoch-2",
      seq: 2,
      state: {
        session: makeSession({ id: "sess-linux", status: "idle" }),
        streams: [makeRootStream({ sessionId: "sess-linux" })],
        events: [],
        queue: [],
        dialogs: [],
        projects: [],
        sandboxRestartRequired: false,
      },
    });
    await flushAll();

    expect(ta.value).toBe(linuxDraft);
    expect(ta.readOnly).toBe(false);
    expect(ta.selectionStart).toBe(17);
    expect(ta.selectionEnd).toBe(55);
    expect(ta.scrollTop).toBe(120);
    expect(document.activeElement).toBe(prevActive);

    // 5. Confirmed deletion (not_found) clears the draft completely
    stores.session.handleFrame({
      type: "session.subscription_error",
      subId: subLinuxBack,
      nodeId: "node-linux",
      sessionId: "sess-linux",
      code: "not_found",
    });
    await flushAll();
    expect(stores.composer.getDraft("node-linux", "sess-linux").text).toBe("");
  });

  it("distinguishes POST retry wording from safe read-only check in QuestionNotices and DialogsPanel", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockRejectedValue(new ApiError(502, "peer_outcome_uncertain", "Drop"));
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const userInputDialog: Dialog = {
      requestId: "q-wording",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "user_input",
      schemaJson: {},
      payloadJson: {
        questions: [
          {
            id: "env",
            question: "Стенд?",
            options: [{ label: "staging" }],
          },
        ],
      },
      state: "pending",
      createdAt: "2026-12-07T00:00:00Z",
    };
    const permDialog: Dialog = {
      requestId: "perm-wording",
      sessionId: "sess-1",
      streamId: "stream-root",
      kind: "permissions",
      schemaJson: {},
      payloadJson: { reason: "Allow write", permissions: { fs: true } },
      state: "pending",
      createdAt: "2026-12-07T00:00:01Z",
    };

    await openWithSnapshot(stores, {
      session: { id: "sess-1", status: "waiting_input" },
      dialogs: [userInputDialog, permDialog],
    });

    // Trigger 502 on user_input question
    host
      .querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!
      .click();
    await flushAll();

    const qRetryBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="question-retry-same-key-btn"]',
    )!;
    expect(qRetryBtn.textContent).toContain("Повторить ответ тем же ключом");
    expect(qRetryBtn.textContent).not.toContain("Сверить");
    const qAlert = host.querySelector<HTMLElement>(
      '[data-testid="question-network-uncertain"]',
    )!;
    expect(qAlert.textContent).toContain("впервые");

    // Trigger 502 on permissions dialog (structured permissions requires explicit confirmation)
    const denyBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="permission-option-permissions_deny"]',
    )!;
    expect(denyBtn).not.toBeNull();
    denyBtn.click();
    await flushAll();
    expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
    host
      .querySelector<HTMLButtonElement>('[data-testid="permission-confirm-submit-btn"]')!
      .click();
    await flushAll();

    const permAlert = host.querySelector<HTMLElement>(
      '[data-testid="question-network-uncertain"][data-dialog-id="perm-wording"]',
    )!;
    expect(permAlert).not.toBeNull();
    expect(permAlert.textContent).toContain("впервые");
    const permRetryBtn = permAlert.querySelector<HTMLButtonElement>(
      '[data-testid="question-retry-same-key-btn"]',
    )!;
    expect(permRetryBtn).not.toBeNull();
    expect(permRetryBtn.textContent).toContain("Повторить ответ тем же ключом");
    expect(permRetryBtn.textContent).not.toContain("Сверить");
  });

  it("stacks alerts vertically on 390x720, shows single restart action near input, keeps alerts scrollable, and keeps primary action available in DOM", async () => {
    const restartErr = new ApiError(409, "conflict", "restart required", {
      reason: "restart_required",
    });
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(restartErr);
    const submitInput = vi.fn<ZavodApi["submitInput"]>().mockRejectedValueOnce(restartErr);
    let resolveRestart!: (res: { ok: boolean }) => void;
    const restartSession = vi.fn<ZavodApi["restartSession"]>(
      () =>
        new Promise((resolve) => {
          resolveRestart = resolve;
        }),
    );

    const stores = createTestStores(
      { resumeQueueGuarded, submitInput, restartSession },
      undefined,
      createMemoryStorage(),
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 390);

    await openWithSnapshot(stores, {
      session: { id: "sess-390", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-390", sessionId: "sess-390" })],
    });

    // Both queue/resume and normal send fail with live 409 restart_required
    host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.click();
    await flushAll();

    const ta = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    ta.value = "Draft on 390x720";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();

    // 1. Vertical stacking on 390px phone without basis-52 stretching text block vertically
    const subAlert = host.querySelector<HTMLElement>(
      '[data-testid="session-submission-alert"]',
    )!;
    expect(subAlert.className).toContain("flex-col");
    expect(subAlert.className).toContain("items-stretch");
    expect(subAlert.firstElementChild?.className).not.toContain("basis-52");
    expect(subAlert.firstElementChild?.className).toContain("w-full");

    // 2. Only ONE red restart_required alert and ONE restart button (near composer);
    // queue panel hides the duplicate restart_required alert while keeping queue-resume-btn
    const subRestartBtn = host.querySelector<HTMLButtonElement>(
      '[data-testid="submission-restart-process-btn"]',
    )!;
    expect(subRestartBtn).not.toBeNull();
    expect(subRestartBtn.className).toContain("min-h-[44px]");
    expect(subRestartBtn.className).toContain("min-w-[44px]");
    expect(host.querySelector('[data-testid="queue-resume-restart-btn"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-btn"]')).not.toBeNull();

    // 3. Alerts region is bounded and scrollable, while primary action stays outside and unduplicated
    const alertsScroll = host.querySelector<HTMLElement>(
      '[data-testid="composer-alerts-scroll"]',
    )!;
    expect(host.querySelectorAll('[data-testid="composer-alerts-scroll"]').length).toBe(1);
    expect(alertsScroll.className).toContain("zavod-composer-alerts-scroll");
    expect(alertsScroll.className).toContain("overflow-y-auto");
    expect(alertsScroll.className).toContain("overscroll-contain");
    expect(alertsScroll.contains(subAlert)).toBe(true);

    const primaryButtons = host.querySelectorAll<HTMLButtonElement>(
      '[data-testid="composer-send"]',
    );
    expect(primaryButtons.length).toBe(1);
    const primaryBtn = primaryButtons[0]!;
    expect(primaryBtn.disabled).toBe(false);
    expect(alertsScroll.contains(primaryBtn)).toBe(false);
    expect(subRestartBtn.disabled).toBe(false);

    // 4. While restarting, restart button is NOT offered again
    subRestartBtn.click();
    await flushAll();
    expect(restartSession).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="submission-restart-process-btn"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-restart-btn"]')).toBeNull();
    expect(host.querySelector('[data-testid="session-restart-status"]')).not.toBeNull();

    // 5. After restart succeeds, pause & draft are preserved and all stale prompts clear
    resolveRestart({ ok: true });
    await flushAll();
    expect(host.querySelector('[data-testid="session-restart-status"]')).toBeNull();
    expect(host.querySelector('[data-testid="session-submission-alert"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
    expect(alertsScroll.children.length).toBe(0);
    expect(ta.value).toBe("Draft on 390x720");
    expect(stores.session.session?.queuePaused).toBe(true);
  });

  it("explicitly dismisses shared restart_required without resurfacing queue duplicate, while preserving unrelated queue errors and phone layout", async () => {
    const restartErr = new ApiError(409, "conflict", "restart required", {
      reason: "restart_required",
    });
    const resumeQueueGuarded = vi
      .fn<ZavodApi["resumeQueueGuarded"]>()
      .mockRejectedValueOnce(restartErr)
      .mockRejectedValueOnce(new ApiError(403, "forbidden", "Denied"));
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockRejectedValueOnce(restartErr)
      .mockRejectedValueOnce(restartErr);

    const stores = createTestStores(
      { resumeQueueGuarded, submitInput },
      undefined,
      createMemoryStorage(),
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 390);

    await openWithSnapshot(stores, {
      session: { id: "sess-dismiss", status: "interrupted", queuePaused: true },
      queue: [makeQueued({ id: "q-dismiss", sessionId: "sess-dismiss" })],
    });

    // Queue resume fails with restart_required first -> single queue alert without vertical basis-52
    host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.click();
    await flushAll();
    const queueAlert = host.querySelector<HTMLElement>(
      '[data-testid="queue-resume-error"]',
    )!;
    expect(queueAlert).not.toBeNull();
    expect(queueAlert.firstElementChild?.className).not.toContain("basis-52");
    expect(
      host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-restart-btn"]')
        ?.className,
    ).toContain("min-h-[44px]");

    // Normal input also fails with restart_required -> unified into single composer alert
    const ta = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    ta.value = "Keep this draft";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();

    expect(host.querySelector('[data-testid="session-submission-alert"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();

    // Explicit dismiss clears the shared restart_required without resurfacing queue alert
    const dismissBtn = Array.from(
      host.querySelectorAll<HTMLButtonElement>(
        '[data-testid="session-submission-alert"] button',
      ),
    ).find((b) => b.textContent?.trim() === "Скрыть")!;
    dismissBtn.click();
    await flushAll();

    expect(host.querySelector('[data-testid="session-submission-alert"]')).toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).toBeNull();
    expect(ta.value).toBe("Keep this draft");
    expect(stores.session.session?.queuePaused).toBe(true);

    // Unrelated queue error (403) stays visible alongside submission restart_required
    host.querySelector<HTMLButtonElement>('[data-testid="queue-resume-btn"]')!.click();
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();

    expect(host.querySelector('[data-testid="session-submission-alert"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="queue-resume-error"]')).not.toBeNull();
  });

  it("shows route-specific title or neutral Сессия before snapshot on offline node without leaking home draft title, edit state, or details toggle, and uses Russian session open states", async () => {
    const stores = createTestStores();
    stores.shell.nodes["node-offline"] = {
      ...stores.shell.nodes["node-local"],
      nodeId: "node-offline",
      name: "linux-box",
      role: "node",
      state: "offline",
    };
    stores.shell.sessionsByNode["node-offline"] = [
      {
        id: "sess-known",
        nodeId: "node-offline",
        title: "Linux offline task",
        harness: "codex",
        status: "idle",
        hasUncertain: false,
        pendingDialogsCount: 0,
        queuedCount: 0,
        queuePaused: false,
        createdAt: "2026-12-07T00:00:00Z",
        updatedAt: "2026-12-07T00:00:00Z",
      },
    ];
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores, 390);

    // Prepare a home draft with custom title and open inline draft-title editor
    stores.firstSend.setTitle("Home draft task");
    stores.firstSend.setText("Home draft body");
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="draft-title"]')!.click();
    await flushAll();
    expect(
      host.querySelector<HTMLInputElement>('input[aria-label="Название новой сессии"]'),
    ).not.toBeNull();

    // Switch to known session on offline node before any snapshot arrives
    stores.session.open("node-offline", "sess-known");
    stores.session.handleFrame({
      type: "session.subscription_error",
      subId: stores.session.activeSubId!,
      nodeId: "node-offline",
      sessionId: "sess-known",
      code: "node_offline",
    });
    await flushAll();

    // Header shows activeSessionSummary title, closes draft edit input, hides details toggle
    expect(
      host.querySelector('[data-testid="pending-session-title"]')?.textContent?.trim(),
    ).toBe("Linux offline task");
    expect(host.querySelector('[data-testid="draft-title"]')).toBeNull();
    expect(host.querySelector('[data-testid="new-session-title"]')).toBeNull();
    expect(
      host.querySelector('input[aria-label="Название новой сессии"]'),
    ).toBeNull();
    expect(host.querySelector('[data-testid="session-title-menu-trigger"]')).toBeNull();
    expect(host.querySelector('[data-testid="details-toggle-btn"]')).toBeNull();
    expect(
      host.querySelector('[data-testid="session-open-state"]')?.textContent,
    ).toContain("Машина linux-box сейчас недоступна");

    // Known route without summary falls back to neutral "Сессия"
    stores.session.open("node-local", "sess-unknown-summary");
    await flushAll();
    expect(
      host.querySelector('[data-testid="pending-session-title"]')?.textContent?.trim(),
    ).toBe("Сессия");
    expect(host.querySelector('[data-testid="details-toggle-btn"]')).toBeNull();
    expect(
      host.querySelector('[data-testid="session-open-state"]')?.textContent,
    ).toContain("Загрузка снимка сессии");

    // not_found and generic error states are localized in Russian
    stores.session.handleFrame({
      type: "session.subscription_error",
      subId: stores.session.activeSubId!,
      nodeId: "node-local",
      sessionId: "sess-unknown-summary",
      code: "not_found",
    });
    await flushAll();
    expect(
      host.querySelector('[data-testid="session-open-state"]')?.textContent,
    ).toContain("больше не существует");

    // Returning home restores the home draft without reopening the draft title editor
    stores.session.close();
    await flushAll();
    expect(
      host.querySelector('[data-testid="new-session-title"]')?.textContent?.trim(),
    ).toBe("Home draft task");
    expect(
      host.querySelector('input[aria-label="Название новой сессии"]'),
    ).toBeNull();
    expect(
      host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')
        ?.value,
    ).toBe("Home draft body");
  });
});
