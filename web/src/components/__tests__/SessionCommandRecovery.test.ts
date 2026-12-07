import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog, QueuedMessage, Schemas, Session, StreamEvent } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import type { KeyValueStorage } from "../../lib/firstSendRecoveryStorage.js";
import { SESSION_COMMAND_RECOVERY_STORAGE_KEY } from "../../lib/sessionCommandRecoveryStorage.js";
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

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeQueued(overrides: Partial<QueuedMessage> = {}): QueuedMessage {
  return {
    id: "q-1",
    sessionId: "sess-1",
    position: 1,
    intakeCommandId: "cmd-q-existing",
    version: 1,
    text: "Existing queued prompt",
    state: "queued",
    createdAt: "2026-12-07T00:00:01Z",
    updatedAt: "2026-12-07T00:00:01Z",
    ...overrides,
  };
}

function makeQuestionDialog(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "req-q1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "user_input",
    schemaJson: {
      type: "object",
      required: ["answers"],
      properties: { answers: { type: "object" } },
    },
    payloadJson: {
      questions: [
        {
          id: "target",
          header: "Стенд",
          question: "На какой стенд выкатить?",
          options: [
            { label: "staging", description: "Тестовый" },
            { label: "prod", description: "Боевой" },
          ],
          isOther: true,
        },
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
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

describe("App-level mid-flight reload reconciliation for addressed session commands", () => {
  let host: HTMLDivElement;
  let mounted: Array<ReturnType<typeof mount>>;
  let geometry: ReadingGeometryMock | null = null;

  async function mountApp(stores: AppStores): Promise<void> {
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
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

  it("recovers mid-flight send after reload with zero text on disk, scopes warning to address, and clears on late owner acceptance", async () => {
    const commandStorage = createMemoryStorage();
    const pendingSend = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(pendingSend.promise);
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    const stores = createTestStores(
      { submitInput, getInputReceipt },
      undefined,
      commandStorage,
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await openWithSnapshot(stores, { session: { id: "sess-1", status: "idle" } });

    const ta = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    ta.value = "TOP SECRET RELOAD PROMPT";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click();
    await flushAll();

    expect(submitInput).toHaveBeenCalledTimes(1);
    const sentKey = submitInput.mock.calls[0][2];
    const storedRaw = commandStorage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(storedRaw).toContain(sentKey);
    expect(storedRaw).not.toContain("TOP SECRET RELOAD PROMPT");

    // Simulate reload right between outgoing request and HTTP response
    unmount(mounted.pop()!);
    const reloaded = createTestStores(
      { submitInput, getInputReceipt },
      undefined,
      commandStorage,
    );
    vi.spyOn(reloaded.ws, "send").mockReturnValue(true);
    await mountApp(reloaded);

    // Opening another session must NOT leak the warning
    await openWithSnapshot(reloaded, { session: { id: "sess-other", status: "idle" } });
    expect(host.querySelector('[data-testid="recovered-input-alert"]')).toBeNull();

    // Opening original session shows prominent alert without auto-retrying
    const subId = await openWithSnapshot(reloaded, {
      session: { id: "sess-1", status: "idle" },
    });
    const alert = host.querySelector<HTMLElement>(
      '[data-testid="recovered-input-alert"]',
    )!;
    expect(alert).not.toBeNull();
    expect(alert.dataset.commandId).toBe(sentKey);
    expect(alert.textContent).toContain("дубль");
    expect(submitInput).toHaveBeenCalledTimes(1);

    // Late owner acceptance arrives via WS event -> clears warning cleanly without duplicate rows
    reloaded.session.handleFrame({
      type: "session.events",
      subId,
      nodeId: "node-local",
      sessionId: "sess-1",
      nodeEpoch: "epoch-1",
      events: [
        {
          seq: 2,
          sessionId: "sess-1",
          streamId: "stream-root",
          turnId: "turn-1",
          createdAt: "2026-12-07T00:00:02Z",
          payload: {
            kind: "message",
            role: "user",
            text: "TOP SECRET RELOAD PROMPT",
            commandId: sentKey,
            deliveryAttemptId: "att-1",
            deliveryState: "delivered",
          },
        },
      ],
    });
    await flushAll();

    expect(host.querySelector('[data-testid="recovered-input-alert"]')).toBeNull();
    expect(commandStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("recovers mid-flight dialog answer after reload, hides duplicate answer controls until dismissed, and stores no answer text on disk", async () => {
    const commandStorage = createMemoryStorage();
    const pendingDialog = deferred<Schemas["RespondDialogResponse"]>();
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockReturnValueOnce(pendingDialog.promise);

    const stores = createTestStores(
      { respondDialog },
      undefined,
      commandStorage,
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);

    const q1 = makeQuestionDialog({ requestId: "req-q1" });
    await openWithSnapshot(stores, {
      session: { id: "sess-1", status: "waiting_input" },
      dialogs: [q1],
    });

    host
      .querySelector<HTMLButtonElement>('button[data-question-option="staging"]')!
      .click();
    await flushAll();
    expect(respondDialog).toHaveBeenCalledTimes(1);
    const dlgKey = respondDialog.mock.calls[0][3];
    const storedRaw = commandStorage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)!;
    expect(storedRaw).toContain(dlgKey);
    expect(storedRaw).not.toContain("staging");

    // Simulate reload mid-flight
    unmount(mounted.pop()!);
    const reloaded = createTestStores(
      { respondDialog },
      undefined,
      commandStorage,
    );
    vi.spyOn(reloaded.ws, "send").mockReturnValue(true);
    await mountApp(reloaded);
    await openWithSnapshot(reloaded, {
      session: { id: "sess-1", status: "waiting_input" },
      dialogs: [q1],
    });

    // Protected: QuestionDock does NOT re-offer blind click, recovered alert is visible
    expect(host.querySelector('[data-testid="question-dock"]')).toBeNull();
    const dlgAlert = host.querySelector<HTMLElement>(
      '[data-testid="question-recovered-uncertain"]',
    )!;
    expect(dlgAlert).not.toBeNull();
    expect(dlgAlert.dataset.commandId).toBe(dlgKey);
    expect(dlgAlert.textContent).toContain("дубль");
    expect(respondDialog).toHaveBeenCalledTimes(1);

    // Explicit dismiss lifts temporary protection and allows answering again
    host
      .querySelector<HTMLButtonElement>(
        '[data-testid="question-recovered-dismiss-btn"]',
      )!
      .click();
    await flushAll();
    expect(
      host.querySelector('[data-testid="question-recovered-uncertain"]'),
    ).toBeNull();
    expect(host.querySelector('[data-testid="question-dock"]')).not.toBeNull();
    expect(commandStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });

  it("shows honest storage warning when sessionStorage fails on write while continuing in memory", async () => {
    const failingStorage: KeyValueStorage = {
      getItem: () => null,
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
      removeItem: () => {},
    };
    const submitInput = vi.fn<ZavodApi["submitInput"]>().mockResolvedValueOnce({
      commandId: "cmd-ok",
      mode: "queue",
      accepted: true,
      replayed: false,
      deliveryAttemptId: "att-q",
      deliveryState: "delivered",
    });

    const stores = createTestStores({ submitInput }, undefined, failingStorage);
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await openWithSnapshot(stores, {
      session: { id: "sess-1", status: "running" },
      queue: [makeQueued()],
    });

    const ta = host.querySelector<HTMLTextAreaElement>(
      'textarea[aria-label="Message to agent"]',
    )!;
    ta.value = "In-memory message";
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    await flushAll();
    void stores.composer.submitInput("node-local", "sess-1", "queue");
    await flushAll();

    // Local operation still executed, AND honest storage warning is visible
    expect(submitInput).toHaveBeenCalledTimes(1);
    const warning = host.querySelector<HTMLElement>(
      '[data-testid="command-recovery-storage-warning"]',
    )!;
    expect(warning).not.toBeNull();
    expect(warning.textContent).toContain("Хранилище вкладки недоступно");
  });

  it("clicking Сверить on a recovered queue command does not request /input-receipts and keeps warning until queue confirms intakeCommandId", async () => {
    const commandStorage = createMemoryStorage();
    const pendingQueue = deferred<Awaited<ReturnType<ZavodApi["submitInput"]>>>();
    const submitInput = vi
      .fn<ZavodApi["submitInput"]>()
      .mockReturnValueOnce(pendingQueue.promise);
    const getInputReceipt = vi.fn<ZavodApi["getInputReceipt"]>();

    const stores = createTestStores(
      { submitInput, getInputReceipt },
      undefined,
      commandStorage,
    );
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    await mountApp(stores);
    await openWithSnapshot(stores, {
      session: { id: "sess-1", status: "running" },
    });

    stores.composer.setDraftText("node-local", "sess-1", "Queued across reload");
    void stores.composer.submitInput("node-local", "sess-1", "queue");
    await flushAll();

    const sentKey = submitInput.mock.calls[0][2];

    // Simulate reload mid-flight
    unmount(mounted.pop()!);
    const reloaded = createTestStores(
      { submitInput, getInputReceipt },
      undefined,
      commandStorage,
    );
    vi.spyOn(reloaded.ws, "send").mockReturnValue(true);
    await mountApp(reloaded);
    await openWithSnapshot(reloaded, {
      session: { id: "sess-1", status: "running" },
    });

    const alertBefore = host.querySelector<HTMLElement>(
      '[data-testid="recovered-input-alert"]',
    )!;
    expect(alertBefore).not.toBeNull();
    expect(alertBefore.dataset.recoveryMode).toBe("queue");

    host
      .querySelector<HTMLButtonElement>('[data-testid="recovered-input-reconcile-btn"]')!
      .click();
    await flushAll();

    expect(getInputReceipt).not.toHaveBeenCalled();
    const alertAfter = host.querySelector<HTMLElement>(
      '[data-testid="recovered-input-alert"]',
    )!;
    expect(alertAfter).not.toBeNull();
    expect(alertAfter.textContent?.toLowerCase()).not.toContain("квитанц");
    expect(commandStorage.data.get(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toContain(
      sentKey,
    );

    // Resynced snapshot includes queued item with matching intakeCommandId -> clears warning & storage
    await openWithSnapshot(reloaded, {
      session: { id: "sess-1", status: "running" },
      queue: [makeQueued({ id: "q-new", intakeCommandId: sentKey })],
      seq: 2,
    });
    expect(host.querySelector('[data-testid="recovered-input-alert"]')).toBeNull();
    expect(commandStorage.data.has(SESSION_COMMAND_RECOVERY_STORAGE_KEY)).toBe(false);
  });
});
