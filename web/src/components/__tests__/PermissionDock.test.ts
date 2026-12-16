import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../../App.svelte";
import type { Dialog, Schemas, Session, StreamEvent } from "../../gen/client.js";
import { ApiError, type ZavodApi } from "../../lib/api.js";
import type { AppStores } from "../../stores/app.svelte.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import {
  createTestStores,
  flushAll,
  makeRootStream,
  makeSession,
} from "./shellFixtures.js";

function makeVerifiedPermission(overrides: Partial<Dialog> = {}): Dialog {
  return {
    requestId: "perm-1",
    sessionId: "sess-1",
    streamId: "stream-root",
    kind: "confirm",
    schemaJson: {
      type: "object",
      required: ["decision"],
      properties: {
        decision: {
          anyOf: [
            { const: "accept", "x-zavod-option": { kind: "allow_once" } },
            { const: "acceptForSession", "x-zavod-option": { kind: "allow_session" } },
            {
              const: { acceptWithExecpolicyAmendment: { execpolicy_amendment: ["git", "status"] } },
              "x-zavod-option": {
                kind: "allow_rule",
                optionId: "rule-git",
                prefix: ["git", "status"],
              },
            },
            { const: "decline", "x-zavod-option": { kind: "deny_once" } },
            { const: "cancel", "x-zavod-option": { kind: "cancel" } },
          ],
        },
      },
      "x-zavod-permission": {
        command: "git status --short",
        cwd: "/repo/app",
        reason: "Check modified files",
        summary: "Разрешить чтение состояния проекта?",
      },
    },
    payloadJson: {
      availableDecisions: [
        "accept",
        "acceptForSession",
        { acceptWithExecpolicyAmendment: { execpolicy_amendment: ["git", "status"] } },
        "decline",
        "cancel",
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
    ...overrides,
  };
}

function makeQuestion(requestId = "q-1"): Dialog {
  return {
    requestId,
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
          id: "env",
          question: "Выберите стенд",
          options: [{ label: "staging" }],
        },
      ],
    },
    state: "pending",
    createdAt: "2026-12-07T00:00:00Z",
  };
}

async function openSnapshot(
  stores: AppStores,
  opts: {
    session?: Partial<Session>;
    dialogs?: Dialog[];
    events?: StreamEvent[];
    seq?: number;
  } = {},
): Promise<string> {
  const session = makeSession(opts.session);
  const subId = stores.session.open("node-local", session.id);
  stores.session.handleFrame({
    type: "session.snapshot",
    subId,
    nodeId: "node-local",
    sessionId: session.id,
    nodeEpoch: "epoch-1",
    seq: opts.seq ?? 1,
    state: {
      session,
      streams: [makeRootStream({ sessionId: session.id })],
      events: opts.events ?? [],
      queue: [],
      dialogs: opts.dialogs ?? [],
      projects: [],
      sandboxRestartRequired: false,
    },
  });
  await flushAll();
  return subId;
}

describe("PermissionDock sequencing, confirmation, gestures, and recovery", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    window.history.replaceState(null, "", "/");
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("auto-opens only the first sole permission without stealing composer focus, and requires explicit open for subsequent, batch, reload-after-history, or return cases", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    try {
      const subId = await openSnapshot(stores, { dialogs: [] });
      const composer = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      composer.focus();
      expect(document.activeElement).toBe(composer);

      // First live permission after clean baseline auto-opens without stealing focus and has no "Позже"
      const p1 = makeVerifiedPermission({ requestId: "perm-1" });
      stores.session.handleFrame({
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
            createdAt: "2026-12-07T00:00:02Z",
            payload: { kind: "dialog", dialog: p1 },
          },
        ],
      });
      await flushAll();

      expect(document.activeElement).toBe(composer);
      const dock = host.querySelector<HTMLElement>('[data-testid="permission-dock"]');
      expect(dock?.dataset.dialogId).toBe("perm-1");
      expect(dock?.textContent).not.toContain("Позже");
      expect(host.querySelector('[data-testid="permission-cwd"]')?.textContent).toContain("/repo/app");

      // Second permission arrives while first is open; after approving first, second must NOT auto-open
      const p2 = makeVerifiedPermission({ requestId: "perm-2" });
      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 3,
            sessionId: "sess-1",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:03Z",
            payload: { kind: "dialog", dialog: p2 },
          },
        ],
      });
      await flushAll();
      expect(host.querySelector('[data-testid="permission-remaining-btn"]')?.textContent).toContain("Ещё 1");

      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][2]).toBe("perm-1");
      expect(respondDialog.mock.calls[0][4]).toEqual({ decision: "accept" });

      // Gate bar is shown for p2 instead of auto-opening
      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).not.toBeNull();

      // Selecting a task with an already-waiting sole first permission opens it immediately
      await openSnapshot(stores, {
        session: { id: "sess-2" },
        dialogs: [makeVerifiedPermission({ requestId: "perm-first", sessionId: "sess-2" })],
      });
      expect(
        host.querySelector<HTMLElement>('[data-testid="permission-dock"]')?.dataset.dialogId,
      ).toBe("perm-first");
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).toBeNull();

      // Reloading a session with earlier answered permissions and a single pending permission opens it directly in 1 click
      await openSnapshot(stores, {
        session: { id: "sess-3" },
        dialogs: [
          makeVerifiedPermission({ requestId: "perm-prev", sessionId: "sess-3", state: "answered" }),
          makeVerifiedPermission({ requestId: "perm-after-reload", sessionId: "sess-3" }),
        ],
      });
      expect(
        host.querySelector<HTMLElement>('[data-testid="permission-dock"]')?.dataset.dialogId,
      ).toBe("perm-after-reload");
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).toBeNull();

      // Returning to sess-2 after switching away keeps its collapsed gate while the same permission stays pending
      await openSnapshot(stores, {
        session: { id: "sess-2" },
        dialogs: [makeVerifiedPermission({ requestId: "perm-first", sessionId: "sess-2" })],
      });
      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).not.toBeNull();

      // End-to-end single-session flow: P1 auto-opens -> submit -> settles -> later standalone P2 auto-opens in 1 click
      const subId4 = await openSnapshot(stores, {
        session: { id: "sess-4" },
        dialogs: [makeVerifiedPermission({ requestId: "perm-s4-1", sessionId: "sess-4" })],
      });
      expect(
        host.querySelector<HTMLElement>('[data-testid="permission-dock"]')?.dataset.dialogId,
      ).toBe("perm-s4-1");
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!.click();
      await flushAll();

      // P1 settles via WS -> burst clears
      stores.session.handleFrame({
        type: "session.events",
        subId: subId4,
        nodeId: "node-local",
        sessionId: "sess-4",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-4",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: makeVerifiedPermission({
                requestId: "perm-s4-1",
                sessionId: "sess-4",
                state: "answered",
              }),
            },
          },
        ],
      });
      await flushAll();

      // Later standalone P2 arrives -> auto-opens directly without gate bar
      stores.session.handleFrame({
        type: "session.events",
        subId: subId4,
        nodeId: "node-local",
        sessionId: "sess-4",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 3,
            sessionId: "sess-4",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:03Z",
            payload: {
              kind: "dialog",
              dialog: makeVerifiedPermission({
                requestId: "perm-s4-2",
                sessionId: "sess-4",
              }),
            },
          },
        ],
      });
      await flushAll();
      expect(
        host.querySelector<HTMLElement>('[data-testid="permission-dock"]')?.dataset.dialogId,
      ).toBe("perm-s4-2");
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("requires explicit confirmation for extended options and raw JSON, resets on content change, restores focus on cancel, and keeps questions accessible simultaneously", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));

    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1340, storage: null }), autoStart: false },
    });

    try {
      const p1 = makeVerifiedPermission({ requestId: "perm-ext" });
      await openSnapshot(stores, { dialogs: [p1, makeQuestion("q-alongside")] });

      // Both question and sole first permission are visible simultaneously
      expect(host.querySelector('[data-testid="question-dock"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="permission-dock"]')).not.toBeNull();

      // Click allow_rule -> opens confirmation panel without sending yet
      const ruleBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-allow_rule"]',
      )!;
      ruleBtn.focus();
      ruleBtn.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')?.textContent).toContain(
        '["git","status"]',
      );

      // Local cancel leaves request open and returns focus to trigger button
      host.querySelector<HTMLButtonElement>('[data-testid="permission-confirm-cancel-btn"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-dock"]')).not.toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector('[data-testid="permission-option-allow_rule"]'),
      );

      // Re-open confirmation and mutate dialog command -> confirmation resets automatically
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_rule"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
      stores.session.dialogs = [
        makeVerifiedPermission({
          requestId: "perm-ext",
          schemaJson: {
            ...p1.schemaJson,
            "x-zavod-permission": { command: "rm -rf /tmp/changed" },
          },
        }),
        makeQuestion("q-alongside"),
      ];
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();

      // Verified exhaustive const schema has no editable JSON bypass; read-only exact JSON stays inspectable
      expect(host.querySelector('[data-testid="permission-mode-toggle-btn"]')).toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="permission-raw-view-btn"]')!.click();
      await flushAll();
      const rawProposal = host.querySelector('[data-testid="permission-raw-proposal"]');
      expect(rawProposal?.textContent).toContain("rm -rf /tmp/changed");
      expect(rawProposal?.textContent).toContain("execpolicy_amendment");
      expect(respondDialog).not.toHaveBeenCalled();

      // Structured permissions still allow editable subset JSON with explicit confirmation
      await openSnapshot(stores, {
        session: { id: "sess-struct" },
        dialogs: [
          {
            requestId: "perm-struct",
            sessionId: "sess-struct",
            streamId: "stream-root",
            kind: "permissions",
            schemaJson: {},
            payloadJson: { reason: "Allow file write", permissions: { fs: true, net: true } },
            state: "pending",
            createdAt: "2026-12-07T00:00:00Z",
          },
        ],
      });
      host.querySelector<HTMLButtonElement>('[data-testid="permission-mode-toggle-btn"]')!.click();
      await flushAll();
      host.querySelector<HTMLButtonElement>('[data-testid="permission-json-review-btn"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("blocks stale double-click and held-key carry-over across gate/confirm transitions, locks in-flight duplicates, and surfaces same-key retry on 320px viewport", async () => {
    let rejectFirst!: (err: unknown) => void;
    let resolveRetry!: (res: Schemas["RespondDialogResponse"]) => void;
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementationOnce(
        () =>
          new Promise((_res, rej) => {
            rejectFirst = rej;
          }),
      )
      .mockImplementationOnce(
        () =>
          new Promise((res) => {
            resolveRetry = res;
          }),
      );

    let now = 50_000;
    vi.spyOn(Date, "now").mockImplementation(() => now);

    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 320, storage: null });
    layout.openRight();
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await openSnapshot(stores, {
        dialogs: [
          makeVerifiedPermission({ requestId: "perm-g" }),
          makeVerifiedPermission({ requestId: "perm-g-2" }),
        ],
      });

      // Open perm-g from gate bar at (100, 300)
      const openBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-gate-item"][data-dialog-id="perm-g"] [data-testid="permission-open-btn"]',
      )!;
      openBtn.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 100, clientY: 300, detail: 1 }),
      );
      await flushAll();

      // Immediate double-click carry-over (detail=2) on allow_once is BLOCKED
      now += 60;
      const allowBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-allow_once"]',
      )!;
      allowBtn.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 100, clientY: 300, detail: 2 }),
      );
      // Repeat Enter keydown is also blocked
      allowBtn.focus();
      const repeatEv = new KeyboardEvent("keydown", {
        key: "Enter",
        repeat: true,
        bubbles: true,
        cancelable: true,
      });
      allowBtn.dispatchEvent(repeatEv);
      expect(repeatEv.defaultPrevented).toBe(true);
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();

      // Deliberate click at a different coordinate succeeds immediately
      allowBtn.dispatchEvent(
        new MouseEvent("click", { bubbles: true, clientX: 200, clientY: 320, detail: 1 }),
      );
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(host.querySelector('[data-testid="permission-inflight-status"]')).not.toBeNull();

      // Duplicate submission while in-flight is rejected by store
      expect(
        await stores.dialogs.submitDialogAnswer("node-local", "sess-1", "perm-g", {
          decision: "accept",
        }),
      ).toBeNull();
      expect(respondDialog).toHaveBeenCalledTimes(1);

      // Network drop -> network_uncertain notice with same-key retry
      rejectFirst(new ApiError(502, "peer_outcome_uncertain", "Lost peer reply"));
      await flushAll();
      const retryBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="question-retry-same-key-btn"]',
      )!;
      expect(retryBtn).not.toBeNull();
      retryBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(2);
      expect(respondDialog.mock.calls[1][3]).toBe(respondDialog.mock.calls[0][3]);

      resolveRetry({
        commandId: respondDialog.mock.calls[0][3],
        requestId: "perm-g",
        replayed: true,
        state: "answered",
        deliveryState: "delivered",
      });
      await flushAll();
      expect(host.querySelector('[data-testid="question-network-uncertain"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("applies permission layout classes, shows ACP metadata on all options, keeps simple scope honest, and moves safe focus on confirm open", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      // 1. Simple one-time permission (no ACP metadata, no extended options): exact reference order & layout classes
      const simplePerm = makeVerifiedPermission({
        requestId: "perm-simple",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                { const: "accept", "x-zavod-option": { kind: "allow_once" } },
                { const: "decline", "x-zavod-option": { kind: "deny_once" } },
              ],
            },
          },
          "x-zavod-permission": {
            command: "git status --short",
            cwd: "/repo/app",
            reason: "Разрешить чтение состояния проекта?",
          },
        },
        payloadJson: { availableDecisions: ["accept", "decline"] },
      });
      await openSnapshot(stores, {
        dialogs: [simplePerm],
        events: [
          {
            seq: 1,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t-1",
            createdAt: "2026-12-07T00:00:01Z",
            payload: { kind: "message", role: "user", text: "Check status" },
          },
        ],
      });

      const centerPane = host.querySelector<HTMLElement>('[data-testid="center-pane"]')!;
      const dialogsRegion = host.querySelector<HTMLElement>('[data-testid="dialogs-region"]')!;
      const composerRegion = host.querySelector<HTMLElement>('[data-testid="composer-region"]')!;
      const feedWrapper = host.querySelector<HTMLElement>('[data-testid="stream-feed"]')!.parentElement!;
      expect(centerPane.dataset.permissionVisible).toBe("true");
      expect(centerPane.className).toContain("permission-pane");
      expect(feedWrapper.className).toContain("flex-[0_1_auto]");
      expect(composerRegion.className).toContain("mt-auto");
      expect(composerRegion.className.split(/\s+/)).toContain("max-h-[45%]");
      expect(dialogsRegion.className).toContain("pb-3");
      expect(dialogsRegion.className).toContain("max-h-[min(72dvh,calc(100%-140px))]");
      expect(host.querySelector('[data-testid="permission-scroll-hint"]')).toBeNull();

      expect(host.querySelector('[data-testid="permission-scope-note"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-option-meta"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-details"]')).toBeNull();

      // 2. ACP permission with two identical Allows + Deny + extended rule: all options show optionId, name, nativeKind
      const acpPerm = makeVerifiedPermission({
        requestId: "perm-acp",
        sessionId: "sess-acp",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                {
                  const: "allow-a",
                  "x-zavod-option": {
                    kind: "allow_once",
                    optionId: "opt-allow-a",
                    name: "Allow",
                    nativeKind: "allow_once",
                  },
                },
                {
                  const: "allow-b",
                  "x-zavod-option": {
                    kind: "allow_once",
                    optionId: "opt-allow-b",
                    name: "Allow",
                    nativeKind: "allow_once",
                  },
                },
                {
                  const: "deny-a",
                  "x-zavod-option": {
                    kind: "deny_once",
                    optionId: "opt-deny-a",
                    name: "Reject",
                    nativeKind: "reject_once",
                  },
                },
                {
                  const: { rule: ["git", "status"] },
                  "x-zavod-option": {
                    kind: "allow_rule",
                    optionId: "opt-rule",
                    name: "Allow git",
                    nativeKind: "allow_always",
                    prefix: ["git", "status"],
                  },
                },
                {
                  const: "allow-unknown",
                  "x-zavod-option": {
                    kind: "unknown",
                    optionId: "opt-unknown",
                    name: "Allow",
                    nativeKind: "custom_unknown",
                  },
                },
              ],
            },
          },
          "x-zavod-permission": {
            command: "git status --short",
            reason: "Inspect tree",
          },
        },
        payloadJson: {
          availableDecisions: [
            "allow-a",
            "allow-b",
            "deny-a",
            { rule: ["git", "status"] },
            "allow-unknown",
          ],
          unavailablePermissionOptions: [
            { optionId: "opt-always", name: "Always allow", nativeKind: "allow_always" },
          ],
        },
      });
      await openSnapshot(stores, { session: { id: "sess-acp" }, dialogs: [acpPerm] });

      const dockText = host.querySelector('[data-testid="permission-dock"]')?.textContent ?? "";
      expect(dockText).toContain("opt-allow-a");
      expect(dockText).toContain("opt-allow-b");
      expect(dockText).toContain("opt-deny-a");
      expect(dockText).toContain("Reject");
      expect(dockText).toContain("reject_once");
      const unavailableItem = host.querySelector('[data-testid="permission-unavailable-option"]');
      expect(unavailableItem?.textContent).toContain("Always allow");
      expect(unavailableItem?.textContent).toContain("условия правила не подтверждены");
      expect(unavailableItem?.querySelector("button")).toBeNull();
      expect(host.querySelector('[data-testid="permission-details"]')).toBeNull();
      // Accessible keyboard link from ACP option buttons to their visible metadata and custom Tooltip (never native title)
      expect(host.querySelectorAll("[title]").length).toBe(0);
      const allowBtns = host.querySelectorAll<HTMLButtonElement>(
        '[data-testid="permission-option-allow_once"]',
      );
      expect(allowBtns).toHaveLength(2);
      const allowDescs = Array.from(allowBtns, (btn) => {
        expect(btn.getAttribute("title")).toBeNull();
        const descIds = btn.getAttribute("aria-describedby");
        expect(descIds).toBeTruthy();
        return descIds!
          .split(/\s+/)
          .map((id) => document.getElementById(id)?.textContent ?? "")
          .join(" ");
      });
      expect(allowDescs[0]).toContain("opt-allow-a");
      expect(allowDescs[0]).toContain("Allow");
      expect(allowDescs[1]).toContain("opt-allow-b");
      expect(allowDescs[1]).toContain("Allow");
      const unknownBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-unknown"]',
      )!;
      const unknownDescId = unknownBtn.getAttribute("aria-describedby");
      expect(unknownDescId).toBeTruthy();
      const unknownDesc = unknownDescId!
        .split(/\s+/)
        .map((id) => document.getElementById(id)?.textContent ?? "")
        .join(" ");
      expect(unknownDesc).toContain("opt-unknown");
      expect(unknownDesc).toContain("неизвестная область");
      expect(unknownDesc).toContain("подтверждение");
      // Raw option ID/nativeKind metadata stays inside technical details, not inline next to buttons
      const inlineExtendedMeta = Array.from(
        host.querySelectorAll<HTMLElement>(
          '[data-testid="permission-extended-option"] [data-testid="permission-option-meta"]',
        ),
        (el) => el.textContent ?? "",
      ).join(" ");
      expect(inlineExtendedMeta).not.toContain("id: opt-");
      expect(inlineExtendedMeta).not.toContain("allow_always");
      expect(inlineExtendedMeta).toContain('["git","status"]');
      // Does not claim everything is one-time when extended option is present
      expect(host.querySelector('[data-testid="permission-scope-note"]')?.textContent).not.toBe(
        "Решение действует только для этой команды.",
      );

      // Opening confirm step scrolls into view, moves safe focus (tabindex=-1), and does not repeat prefix 3 times
      const scrollCalls: Array<{ target: Element; arg: unknown }> = [];
      const origScrollIntoView = Object.getOwnPropertyDescriptor(
        HTMLElement.prototype,
        "scrollIntoView",
      );
      Object.defineProperty(HTMLElement.prototype, "scrollIntoView", {
        configurable: true,
        writable: true,
        value(this: Element, arg?: unknown) {
          scrollCalls.push({ target: this, arg });
        },
      });
      try {
        const ruleBtn = host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_rule"]')!;
        ruleBtn.click();
        await flushAll();
        const confirmStep = host.querySelector<HTMLElement>('[data-testid="permission-confirm-step"]')!;
        expect(confirmStep).not.toBeNull();
        expect(confirmStep.getAttribute("tabindex")).toBe("-1");
        expect(document.activeElement).toBe(confirmStep);
        expect(scrollCalls).toContainEqual({ target: confirmStep, arg: { block: "start" } });
        const prefixMatches = (confirmStep.textContent ?? "").match(/\["git","status"\]/g) ?? [];
        expect(prefixMatches.length).toBe(1);

        // Held Enter on confirm container must not submit
        confirmStep.dispatchEvent(
          new KeyboardEvent("keydown", { key: "Enter", repeat: true, bubbles: true, cancelable: true }),
        );
        await flushAll();
        expect(respondDialog).not.toHaveBeenCalled();

        // Escape cancels confirmation, reveals the trigger button, and restores focus to it
        scrollCalls.length = 0;
        confirmStep.dispatchEvent(
          new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
        );
        await flushAll();
        expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
        const restoredBtn = host.querySelector<HTMLButtonElement>(
          '[data-testid="permission-option-allow_rule"]',
        )!;
        expect(document.activeElement).toBe(restoredBtn);
        expect(scrollCalls).toContainEqual({ target: restoredBtn, arg: { block: "nearest" } });
        expect(respondDialog).not.toHaveBeenCalled();
      } finally {
        if (origScrollIntoView) {
          Object.defineProperty(HTMLElement.prototype, "scrollIntoView", origScrollIntoView);
        } else {
          delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView;
        }
      }
    } finally {
      unmount(component);
    }
  });

  it("drops pending confirmation focus/scroll on simultaneous reason change, address switch, or unmount without sending", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });

    let mounted = true;
    try {
      const p1 = makeVerifiedPermission({ requestId: "perm-race" });
      await openSnapshot(stores, { dialogs: [p1] });

      // Simultaneous reason mutation in the same dialog right after clicking extended option
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_rule"]')!.click();
      stores.session.dialogs = [
        makeVerifiedPermission({
          requestId: "perm-race",
          schemaJson: {
            ...p1.schemaJson,
            "x-zavod-permission": {
              ...(p1.schemaJson["x-zavod-permission"] as Record<string, unknown>),
              reason: "Mutated reason before tick",
            },
          },
        }),
      ];
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
      expect(respondDialog).not.toHaveBeenCalled();

      // Address switch while confirmation is open clears confirmation and sends nothing
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_rule"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
      await openSnapshot(stores, { session: { id: "sess-other" }, dialogs: [makeQuestion("q-only")] });
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
      expect(
        host.querySelector<HTMLElement>('[data-testid="center-pane"]')?.dataset.permissionVisible,
      ).toBe("false");
      expect(
        host.querySelector<HTMLElement>('[data-testid="center-pane"]')?.className,
      ).not.toContain("permission-pane");
      expect(host.querySelector('[data-testid="permission-scroll-hint"]')).toBeNull();
      expect(respondDialog).not.toHaveBeenCalled();

      // Unmount right after opening confirmation before tick resolves
      await openSnapshot(stores, { session: { id: "sess-unmount" }, dialogs: [makeVerifiedPermission({ requestId: "perm-unmount", sessionId: "sess-unmount" })] });
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_rule"]')!.click();
      unmount(component);
      mounted = false;
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
    } finally {
      if (mounted) {
        unmount(component);
      }
    }
  });

  it("renders allow_always and deny_always as direct 1-click pills with native name tooltips, toggles header Детали, and hides FeedPlanStrip", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockResolvedValue({
        commandId: "cmd-perm-always",
        requestId: "perm-always",
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      });
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      const perm = makeVerifiedPermission({
        requestId: "perm-always",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                { const: "allow_once", "x-zavod-option": { kind: "allow_once", name: "Allow once" } },
                {
                  const: "allow_always",
                  "x-zavod-option": {
                    kind: "allow_always",
                    optionId: "opt-always",
                    name: "Always allow Bash(git:*)",
                    nativeKind: "allow_always",
                  },
                },
                {
                  const: "deny_always",
                  "x-zavod-option": {
                    kind: "deny_always",
                    optionId: "opt-deny-always",
                    name: "Always deny Bash(git:*)",
                    nativeKind: "reject_always",
                  },
                },
              ],
            },
          },
          "x-zavod-permission": {
            command: "git status --short",
            summary: "Run git status",
          },
        },
        payloadJson: {
          availableDecisions: ["allow_once", "allow_always", "deny_always"],
        },
      });
      await openSnapshot(stores, {
        dialogs: [perm],
        events: [
          {
            seq: 1,
            sessionId: "sess-1",
            streamId: "stream-root",
            turnId: "t-plan",
            createdAt: "2026-12-07T00:00:01Z",
            payload: {
              kind: "plan",
              entries: [{ stepId: "p-1", text: "Inspect status", status: "in_progress" }],
            },
          },
        ],
      });

      // FeedPlanStrip is hidden while permission card is active
      expect(host.querySelector('[data-testid="feed-plan-strip"]')).toBeNull();

      // Header Детали toggle reveals hidden technical details panel
      const detailsPanel = host.querySelector<HTMLElement>('[data-testid="permission-technical-details"]')!;
      expect(detailsPanel.hidden).toBe(true);
      const detailsToggle = host.querySelector<HTMLButtonElement>('[data-testid="permission-details-toggle-btn"]')!;
      detailsToggle.click();
      await flushAll();
      expect(detailsPanel.hidden).toBe(false);

      // allow_always and deny_always render as direct 1-click buttons with custom Tooltips (never native title attrs)
      const allowAlwaysBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-allow_always"]',
      )!;
      const denyAlwaysBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-deny_always"]',
      )!;
      const describedText = (btn: HTMLButtonElement) =>
        (btn.getAttribute("aria-describedby") ?? "")
          .split(/\s+/)
          .filter(Boolean)
          .map((id) => document.getElementById(id)?.textContent ?? "")
          .join(" ");
      expect(allowAlwaysBtn.textContent?.trim()).toBe("Всегда разрешать");
      expect(allowAlwaysBtn.getAttribute("title")).toBeNull();
      expect(describedText(allowAlwaysBtn)).toContain("Always allow Bash(git:*)");
      expect(denyAlwaysBtn.textContent?.trim()).toBe("Всегда отклонять");
      expect(denyAlwaysBtn.getAttribute("title")).toBeNull();
      expect(describedText(denyAlwaysBtn)).toContain("Always deny Bash(git:*)");
      expect(host.querySelectorAll("[title]").length).toBe(0);

      allowAlwaysBtn.click();
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({ decision: "allow_always" });
    } finally {
      unmount(component);
    }
  });

  it("wires permission history to feed without Dock duplication, preserves conflict notice, redacts secrets, and keeps exact spaces", async () => {
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(600);
    vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(320);

    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockImplementation(
      () => new Promise(() => {}),
    );
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });

    try {
      const rulePrefix = ["path with space", "arg 1", "arg  2"];
      const ruleDecision = {
        acceptWithExecpolicyAmendment: { execpolicy_amendment: rulePrefix },
      };
      const basePerm = makeVerifiedPermission({
        requestId: "perm-hist-1",
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: {
            decision: {
              anyOf: [
                { const: "decline", "x-zavod-option": { kind: "deny_once" } },
                {
                  const: ruleDecision,
                  "x-zavod-option": { kind: "allow_rule", optionId: "rule-space", prefix: rulePrefix },
                },
              ],
            },
          },
          "x-zavod-permission": {
            command: "git  status",
            cwd: "/repo/my  app",
            reason: "Inspect working tree",
            turnId: "t-hist",
            toolCallId: "tc-hist",
            answerMode: "protocol_acked",
          },
        },
        payloadJson: { availableDecisions: ["decline", ruleDecision] },
      });
      const secretPerm = makeVerifiedPermission({
        requestId: "perm-hist-secret",
        payloadJson: { isSecret: true, command: "export TOKEN=super-secret-value", availableDecisions: ["accept"] },
        state: "answered",
        answerJson: { decision: "accept" },
      });
      const ev = (seq: number, payload: StreamEvent["payload"]): StreamEvent => ({
        seq,
        sessionId: "sess-1",
        streamId: "stream-root",
        turnId: "t-hist",
        createdAt: `2026-12-07T00:00:0${seq}Z`,
        payload,
      });

      const subId = await openSnapshot(stores, {
        dialogs: [basePerm],
        events: [
          ev(1, { kind: "message", role: "user", text: "Check repo" }),
          ev(2, { kind: "dialog", dialog: basePerm }),
        ],
        seq: 2,
      });

      expect(host.querySelector('[data-testid="permission-dock"]')).not.toBeNull();
      expect(host.querySelector('[data-testid="permission-history-card"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-cwd"] span')?.className).toContain("whitespace-pre-wrap");
      const preMeta = host.querySelector('[data-testid="permission-option-meta"]');
      expect(preMeta?.className).toContain("whitespace-pre-wrap");
      expect(preMeta?.textContent).toContain('["path with space","arg 1","arg  2"]');

      // Local tab starts submitting "deny_once", then another client resolves with allow_rule
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-deny_once"]')!.click();
      await flushAll();
      expect(host.querySelector('[data-testid="permission-inflight-status"]')).not.toBeNull();

      stores.session.handleFrame({
        type: "session.events",
        subId,
        nodeId: "node-local",
        sessionId: "sess-1",
        nodeEpoch: "epoch-1",
        events: [
          ev(3, {
            kind: "dialog",
            dialog: { ...basePerm, state: "answered", answerJson: { decision: ruleDecision } },
            commandId: "other-client-cmd",
          }),
          ev(4, { kind: "tool_call", toolCallId: "tc-hist", name: "bash", status: "completed", exitCode: 0 }),
          ev(5, { kind: "dialog", dialog: secretPerm }),
        ],
      });
      await flushAll();

      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-inflight-status"]')).toBeNull();
      expect(host.querySelector('[data-testid="question-closed-notice"]')?.textContent).toContain("в другом окне");
      expect(host.querySelector('[data-testid="permission-history-card"]')).toBeNull();
      expect(host.textContent).not.toContain("super-secret-value");
    } finally {
      unmount(component);
    }
  });

  it("shows MCP arguments as text and sends the verified one-time choice in one click", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>().mockImplementation(
      async (_n, _s, requestId, commandId) => ({
        commandId, requestId, replayed: false, state: "answered", deliveryState: "delivered",
      }),
    );
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });
    try {
      const target = "zavod/zavod_visualize";
      const html = "<div id='raw-html'>" + "a".repeat(62000) + "</div>";
      const input = { ServerName: "zavod", ToolName: "zavod_visualize", Arguments: { html, mode: "wide" } };
      const dialog = makeVerifiedPermission({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: { decision: { anyOf: [
            { const: "approved", "x-zavod-option": { kind: "allow_once" } },
          ] } },
          "x-zavod-permission": { actionKind: "mcp", target, summary: target },
        },
        payloadJson: {
          toolCall: { name: "call_mcp_tool", kind: "execute", rawInput: input, args: input },
          availableDecisions: ["approved"],
        },
      });
      await openSnapshot(stores, { dialogs: [dialog] });
      const card = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(card.querySelector('[data-testid="permission-action-kind"]')?.textContent).toContain("MCP");
      expect(card.textContent).toContain(target);
      expect(card.querySelector('[data-testid="permission-action-note"]')).toBeNull();
      const args = card.querySelector<HTMLElement>('[data-testid="permission-mcp-arguments"]')!;
      expect(args.textContent).toContain("wide");
      const large = args.querySelector("details")!;
      expect(large.open).toBe(false);
      large.querySelector("summary")!.click();
      await flushAll();
      expect(large.textContent).toContain(html);
      expect(card.querySelector("#raw-html")).toBeNull();
      card.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({ decision: "approved" });
    } finally {
      unmount(component);
    }
  });

  it("renders Antigravity run_workflow script and arguments directly on the card for single-click approval", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1280, storage: null }), autoStart: false },
    });

    try {
      const script = "html = open('/tmp/prototype.html').read()\nprint(len(html))";
      const bigPayload = "x".repeat(320);
      const input = {
        Description: "Publish verified prototype",
        Script: script,
        Args: { mode: "wide", payload: bigPayload },
        WaitMsBeforeAsync: 10000,
      };
      const dialog = makeVerifiedPermission({
        schemaJson: {
          type: "object",
          required: ["decision"],
          properties: { decision: { anyOf: [
            { const: "approved", "x-zavod-option": { kind: "allow_once" } },
            { const: "denied", "x-zavod-option": { kind: "deny_once" } },
          ] } },
          "x-zavod-permission": {
            actionKind: "other",
            target: "run_workflow",
            summary: "Publish verified prototype",
          },
        },
        payloadJson: {
          title: "Run run_workflow",
          toolCall: { name: "run_workflow", kind: "other", rawInput: input, args: input },
          availableDecisions: ["approved", "denied"],
        },
      });
      await openSnapshot(stores, { dialogs: [dialog] });
      const card = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(card.textContent).toContain("Publish verified prototype");
      expect(card.querySelector('[data-testid="permission-target"]')?.textContent).toContain("run_workflow");
      expect(card.querySelector('[data-testid="permission-workflow-script"]')?.textContent).toBe(script);
      expect(card.querySelector('[data-testid="permission-action-note"]')).toBeNull();
      expect(card.querySelector('[data-testid="permission-create-rule"]')).toBeNull();
      const args = card.querySelector<HTMLElement>('[data-testid="permission-workflow-args"]')!;
      expect(args.textContent).toContain("wide");
      const large = args.querySelector("details")!;
      expect(large.open).toBe(false);
      large.querySelector("summary")!.click();
      await flushAll();
      expect(large.textContent).toContain(bigPayload);
      card.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({ decision: "approved" });

      // ScriptPath with Description wraps full path without truncation; without Description renders in heading.
      const scriptPath = "/Users/dev/workspace/automation/workflows/deploy_release_pipeline.py";
      await openSnapshot(stores, {
        session: { id: "sess-wf-path-1" },
        dialogs: [
          makeVerifiedPermission({
            requestId: "wf-path-with-desc",
            sessionId: "sess-wf-path-1",
            schemaJson: {
              type: "object",
              required: ["decision"],
              properties: { decision: { anyOf: [
                { const: "approved", "x-zavod-option": { kind: "allow_once" } },
              ] } },
              "x-zavod-permission": {
                actionKind: "other",
                target: scriptPath,
                summary: "Run release workflow",
              },
            },
            payloadJson: {
              title: "Run run_workflow",
              toolCall: {
                name: "run_workflow",
                kind: "other",
                rawInput: { ScriptPath: scriptPath, Description: "Run release workflow" },
              },
              availableDecisions: ["approved"],
            },
          }),
        ],
      });
      const pathCard = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      const pathTarget = pathCard.querySelector<HTMLElement>('[data-testid="permission-target"]')!;
      expect(pathTarget.textContent?.trim()).toBe(scriptPath);
      expect(pathTarget.closest(".zavod-tooltip-trigger")).toBeNull();
      expect(pathTarget.className).toContain("[overflow-wrap:anywhere]");
      expect(pathTarget.className).not.toContain("break-words");
      expect(pathTarget.className).not.toContain("truncate");
      expect(pathCard.querySelector('[data-testid="permission-workflow-script"]')).toBeNull();

      await openSnapshot(stores, {
        session: { id: "sess-wf-path-2" },
        dialogs: [
          makeVerifiedPermission({
            requestId: "wf-path-only",
            sessionId: "sess-wf-path-2",
            schemaJson: {
              type: "object",
              required: ["decision"],
              properties: { decision: { anyOf: [
                { const: "approved", "x-zavod-option": { kind: "allow_once" } },
              ] } },
              "x-zavod-permission": {
                actionKind: "other",
                target: scriptPath,
                summary: scriptPath,
              },
            },
            payloadJson: {
              title: "Run run_workflow",
              toolCall: {
                name: "run_workflow",
                kind: "other",
                rawInput: { ScriptPath: scriptPath },
              },
              availableDecisions: ["approved"],
            },
          }),
        ],
      });
      const pathOnlyCard = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(pathOnlyCard.querySelector("h2")?.textContent?.trim()).toBe(scriptPath);
      expect(pathOnlyCard.querySelector('[data-testid="permission-target"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("renders ambiguous toolCall conflict, non-command toolCall, legacy argv, and patch changes on 320px with exact spaces and safe confirm cancel", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 320, storage: null }), autoStart: false },
    });

    try {
      // 1. Conflicting toolCall (sleep 1 vs sleep 2, same cwd): both visible, allow_once requires confirm, cancel sends nothing
      await openSnapshot(stores, {
        session: { id: "sess-c1" },
        dialogs: [
          makeVerifiedPermission({
            requestId: "perm-c1",
            sessionId: "sess-c1",
            schemaJson: {
              type: "object",
              required: ["decision"],
              properties: {
                decision: {
                  anyOf: [
                    { const: "approved", "x-zavod-option": { kind: "allow_once" } },
                    { const: "denied", "x-zavod-option": { kind: "deny_once" } },
                    { const: "cancel", "x-zavod-option": { kind: "cancel" } },
                  ],
                },
              },
              "x-zavod-permission": { turnId: "t-1", toolCallId: "tc-1", answerMode: "written_to_stdin" },
            },
            payloadJson: {
              title: "Run command",
              toolCall: {
                toolCallId: "tc-1",
                title: "Run command",
                rawInput: { CommandLine: "sleep 1", cwd: "/repo" },
                args: { CommandLine: "sleep 2", cwd: "/repo" },
              },
              availableDecisions: ["approved", "denied", "cancel"],
            },
          }),
        ],
      });
      const dock1 = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(dock1.textContent).toContain("sleep 1");
      expect(dock1.textContent).toContain("sleep 2");
      expect(host.querySelector('[data-testid="permission-cwd"]')).toBeNull();
      expect(host.querySelector('[data-testid="permission-action-note"]')).not.toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).not.toBeNull();
      host.querySelector<HTMLButtonElement>('[data-testid="permission-confirm-cancel-btn"]')!.click();
      await flushAll();
      expect(respondDialog).not.toHaveBeenCalled();
      expect(host.querySelector('[data-testid="permission-history-card"]')).toBeNull();

      // 2. Non-command toolCall (Read file + another path)
      await openSnapshot(stores, {
        session: { id: "sess-c2" },
        dialogs: [
          makeVerifiedPermission({
            requestId: "perm-c2",
            sessionId: "sess-c2",
            schemaJson: {
              type: "object",
              required: ["decision"],
              properties: {
                decision: {
                  anyOf: [
                    { const: "approved", "x-zavod-option": { kind: "allow_once" } },
                    { const: "denied", "x-zavod-option": { kind: "deny_once" } },
                  ],
                },
              },
              "x-zavod-permission": { turnId: "t-2", toolCallId: "tc-2", answerMode: "written_to_stdin" },
            },
            payloadJson: {
              title: "Read file",
              toolCall: { toolCallId: "tc-2", title: "Read file", rawInput: { path: "another path" } },
              availableDecisions: ["approved", "denied"],
            },
          }),
        ],
      });
      const dock2 = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(dock2.textContent).toContain("Read file");
      expect(dock2.textContent).toContain("another path");

      // 3. Legacy execCommandApproval argv array preserving double space
      await openSnapshot(stores, {
        session: { id: "sess-c3" },
        dialogs: [
          {
            requestId: "perm-c3",
            sessionId: "sess-c3",
            streamId: "stream-root",
            kind: "confirm",
            schemaJson: {},
            payloadJson: {
              command: ["git", "show", "a  b"],
              availableDecisions: ["approved", "abort"],
            },
            state: "pending",
            createdAt: "2026-12-07T00:00:00Z",
          },
        ],
      });
      const argvPre = host.querySelector<HTMLElement>('[data-testid="permission-details"]')!;
      expect(argvPre.className).toContain("whitespace-pre-wrap");
      expect(argvPre.textContent).toContain('"git"');
      expect(argvPre.textContent).toContain('"a  b"');

      // 4. Legacy applyPatchApproval changes with spaced path
      await openSnapshot(stores, {
        session: { id: "sess-c4" },
        dialogs: [
          {
            requestId: "perm-c4",
            sessionId: "sess-c4",
            streamId: "stream-root",
            kind: "confirm",
            schemaJson: {},
            payloadJson: {
              changes: { "path with spaces": { type: "update" } },
              availableDecisions: ["approved", "abort"],
            },
            state: "pending",
            createdAt: "2026-12-07T00:00:00Z",
          },
        ],
      });
      const changesPre = host.querySelector<HTMLElement>('[data-testid="permission-details"]')!;
      expect(changesPre.className).toContain("whitespace-pre-wrap");
      expect(changesPre.textContent).toContain('"path with spaces"');
    } finally {
      unmount(component);
    }
  });

  it("edits legacy denied.rejection with exact whitespace, preserves draft on Esc, submits once, and blocks opaque const", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      const legacyExecSchema = {
        type: "object",
        required: ["decision"],
        properties: {
          decision: {
            oneOf: [
              { type: "string", enum: ["approved", "approved_for_session", "abort"] },
              {
                type: "object",
                required: ["denied"],
                additionalProperties: false,
                properties: {
                  denied: {
                    type: "object",
                    required: ["rejection"],
                    additionalProperties: false,
                    properties: { rejection: { type: "string" } },
                  },
                },
              },
            ],
          },
        },
      };
      await openSnapshot(stores, {
        session: { id: "sess-f3" },
        dialogs: [
          {
            requestId: "perm-f3",
            sessionId: "sess-f3",
            streamId: "stream-root",
            kind: "confirm",
            schemaJson: legacyExecSchema,
            payloadJson: {
              command: ["rm", "-rf", "tmp"],
              availableDecisions: ["approved", "approved_for_session", { denied: { rejection: "" } }, "abort"],
            },
            state: "pending",
            createdAt: "2026-12-07T00:00:00Z",
          },
        ],
      });

      const textarea = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Причина отказа"]',
      )!;
      expect(textarea).not.toBeNull();
      const draft = "  keep spaces\nline 2  ";
      textarea.value = draft;
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
      await flushAll();

      const rejectBtn = Array.from(
        host.querySelectorAll<HTMLButtonElement>('[data-testid="permission-option-unknown"]'),
      ).find((b) => b.textContent?.trim() === "Отклонить")!;
      rejectBtn.click();
      await flushAll();

      const confirmStep = host.querySelector<HTMLElement>('[data-testid="permission-confirm-step"]')!;
      expect(confirmStep.textContent).toContain('"rejection": "  keep spaces\\nline 2  "');
      expect(respondDialog).not.toHaveBeenCalled();

      // Escape cancels confirmation while preserving the typed draft in the card
      confirmStep.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
      );
      await flushAll();
      expect(host.querySelector('[data-testid="permission-confirm-step"]')).toBeNull();
      expect(
        host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Причина отказа"]')?.value,
      ).toBe(draft);

      // Confirm submits the exact composed snapshot once and returns focus to session composer when queue is empty
      Array.from(
        host.querySelectorAll<HTMLButtonElement>('[data-testid="permission-option-unknown"]'),
      )
        .find((b) => b.textContent?.trim() === "Отклонить")!
        .click();
      await flushAll();
      const confirmSubmitBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-confirm-submit-btn"]',
      )!;
      confirmSubmitBtn.focus();
      confirmSubmitBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(respondDialog.mock.calls[0][4]).toEqual({
        decision: { denied: { rejection: draft } },
      });
      expect(host.querySelector('[data-testid="dialogs-region"]')).toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector('textarea[aria-label="Message to agent"]'),
      );

      // Opaque const control does not render editable rejection input
      await openSnapshot(stores, {
        session: { id: "sess-f3-opaque" },
        dialogs: [
          {
            requestId: "perm-f3-opaque",
            sessionId: "sess-f3-opaque",
            streamId: "stream-root",
            kind: "confirm",
            schemaJson: {
              type: "object",
              required: ["decision"],
              properties: {
                decision: {
                  oneOf: [{ const: "approved" }, { const: { denied: { rejection: "" } } }],
                },
              },
            },
            payloadJson: { availableDecisions: ["approved", { denied: { rejection: "" } }] },
            state: "pending",
            createdAt: "2026-12-07T00:00:00Z",
          },
        ],
      });
      expect(host.querySelector('textarea[aria-label="Причина отказа"]')).toBeNull();
    } finally {
      unmount(component);
    }
  });

  it("moves safe focus into the opened permission card, restores gate button on collapse, and restores focus after submission", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId,
        requestId,
        replayed: false,
        state: "answered",
        deliveryState: "delivered",
      }));
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const component = mount(App, {
      target: host,
      props: { stores, layout: new LayoutStore({ viewportWidth: 1365, storage: null }), autoStart: false },
    });

    try {
      await openSnapshot(stores, {
        session: { id: "sess-f4" },
        dialogs: [
          makeVerifiedPermission({ requestId: "perm-f4-1", sessionId: "sess-f4" }),
          makeVerifiedPermission({ requestId: "perm-f4-2", sessionId: "sess-f4" }),
        ],
      });

      const secondOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-gate-item"][data-dialog-id="perm-f4-2"] [data-testid="permission-open-btn"]',
      )!;
      secondOpenBtn.focus();
      secondOpenBtn.click();
      await flushAll();

      const card = host.querySelector<HTMLElement>('[data-testid="permission-dock"]')!;
      expect(card.dataset.dialogId).toBe("perm-f4-2");
      expect(card.getAttribute("tabindex")).toBe("-1");
      expect(document.activeElement).toBe(card);
      expect(respondDialog).not.toHaveBeenCalled();

      // Collapsing via "Ещё 1" restores focus to the exact second item's open button
      host.querySelector<HTMLButtonElement>('[data-testid="permission-remaining-btn"]')!.click();
      await flushAll();
      const restoredSecondBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-gate-item"][data-dialog-id="perm-f4-2"] [data-testid="permission-open-btn"]',
      )!;
      expect(document.activeElement).toBe(restoredSecondBtn);

      // Submitting a one-click cancel while another permission remains focuses the waiting list without opening the next card
      restoredSecondBtn.click();
      await flushAll();
      const cancelBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-cancel"]',
      )!;
      cancelBtn.focus();
      cancelBtn.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledTimes(1);
      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      const gateBar = host.querySelector<HTMLElement>('[data-testid="permission-gate-bar"]')!;
      expect(document.activeElement).toBe(gateBar);
      gateBar.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      await flushAll();
      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      expect(respondDialog).toHaveBeenCalledTimes(1);

      // Switching sessions immediately after submit never steals focus in the target session
      const remainingOpenBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-open-btn"]',
      )!;
      remainingOpenBtn.focus();
      remainingOpenBtn.click();
      await flushAll();
      const lastCancelBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-cancel"]',
      )!;
      lastCancelBtn.focus();
      lastCancelBtn.click();
      await openSnapshot(stores, { session: { id: "sess-f4-other" }, dialogs: [] });
      expect(document.activeElement).not.toBe(
        host.querySelector('textarea[aria-label="Message to agent"]'),
      );
    } finally {
      unmount(component);
    }
  });

  it("does not focus the phone keyboard after answering a permission", async () => {
    const respondDialog = vi
      .fn<ZavodApi["respondDialog"]>()
      .mockImplementation(async (_n, _s, requestId, commandId) => ({
        commandId, requestId, replayed: false, state: "answered", deliveryState: "delivered",
      }));
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 390, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      await openSnapshot(stores, { dialogs: [makeVerifiedPermission()] });
      const composer = host.querySelector<HTMLTextAreaElement>('textarea[aria-label="Message to agent"]')!;
      const allow = host.querySelector<HTMLButtonElement>('[data-testid="permission-option-allow_once"]')!;
      allow.focus();
      const onFocus = vi.fn();
      composer.addEventListener("focus", onFocus);
      allow.click();
      await flushAll();
      expect(respondDialog).toHaveBeenCalledOnce();
      expect(host.querySelector('[data-testid="dialogs-region"]')).toBeNull();
      expect(onFocus).not.toHaveBeenCalled();
      composer.focus();
      expect(document.activeElement).toBe(composer);
    } finally {
      unmount(component);
    }
  });

  it("restores focus on external permission close without stealing composer or modal focus", async () => {
    const respondDialog = vi.fn<ZavodApi["respondDialog"]>();
    const stores = createTestStores({ respondDialog });
    vi.spyOn(stores.ws, "send").mockReturnValue(true);
    const layout = new LayoutStore({ viewportWidth: 1365, storage: null });
    const component = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    try {
      // 1. Sole opened permission answered externally while focus is on a decision button -> focus moves to composer
      const p1 = makeVerifiedPermission({ requestId: "perm-ext-1", sessionId: "sess-f5" });
      const sub1 = await openSnapshot(stores, {
        session: { id: "sess-f5" },
        dialogs: [p1],
        seq: 1,
      });
      const allowBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-allow_once"]',
      )!;
      allowBtn.focus();
      expect(document.activeElement).toBe(allowBtn);

      stores.session.handleFrame({
        type: "session.events",
        subId: sub1,
        nodeId: "node-local",
        sessionId: "sess-f5",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-f5",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: { ...p1, state: "answered", answerJson: { decision: "accept" } },
              commandId: "other-tab-cmd-1",
            },
          },
        ],
      });
      await flushAll();
      expect(host.querySelector('[data-testid="dialogs-region"]')).toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector('textarea[aria-label="Message to agent"]'),
      );

      // 2. Opened permission answered externally while another remains -> focus moves to gate bar without auto-opening next
      const p2a = makeVerifiedPermission({ requestId: "perm-ext-2a", sessionId: "sess-f5-multi" });
      const p2b = makeVerifiedPermission({ requestId: "perm-ext-2b", sessionId: "sess-f5-multi" });
      const sub2 = await openSnapshot(stores, {
        session: { id: "sess-f5-multi" },
        dialogs: [p2a, p2b],
        seq: 1,
      });
      host
        .querySelector<HTMLButtonElement>(
          '[data-testid="permission-gate-item"][data-dialog-id="perm-ext-2a"] [data-testid="permission-open-btn"]',
        )!
        .click();
      await flushAll();
      const cancelBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="permission-option-cancel"]',
      )!;
      cancelBtn.focus();
      expect(document.activeElement).toBe(cancelBtn);

      stores.session.handleFrame({
        type: "session.events",
        subId: sub2,
        nodeId: "node-local",
        sessionId: "sess-f5-multi",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-f5-multi",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: { ...p2a, state: "cancelled" },
            },
          },
        ],
      });
      await flushAll();
      expect(host.querySelector('[data-testid="permission-dock"]')).toBeNull();
      expect(document.activeElement).toBe(
        host.querySelector('[data-testid="permission-gate-bar"]'),
      );

      // 3. External close while user is typing in composer must never steal focus to remaining gate bar
      const p3a = makeVerifiedPermission({ requestId: "perm-ext-3a", sessionId: "sess-f5-keep" });
      const p3b = makeVerifiedPermission({ requestId: "perm-ext-3b", sessionId: "sess-f5-keep" });
      const sub3 = await openSnapshot(stores, {
        session: { id: "sess-f5-keep" },
        dialogs: [p3a, p3b],
        seq: 1,
      });
      host
        .querySelector<HTMLButtonElement>(
          '[data-testid="permission-gate-item"][data-dialog-id="perm-ext-3a"] [data-testid="permission-open-btn"]',
        )!
        .click();
      await flushAll();
      const composer = host.querySelector<HTMLTextAreaElement>(
        'textarea[aria-label="Message to agent"]',
      )!;
      composer.focus();
      expect(document.activeElement).toBe(composer);

      stores.session.handleFrame({
        type: "session.events",
        subId: sub3,
        nodeId: "node-local",
        sessionId: "sess-f5-keep",
        nodeEpoch: "epoch-1",
        events: [
          {
            seq: 2,
            sessionId: "sess-f5-keep",
            streamId: "stream-root",
            createdAt: "2026-12-07T00:00:02Z",
            payload: {
              kind: "dialog",
              dialog: { ...p3a, state: "answered", answerJson: { decision: "decline" } },
            },
          },
        ],
      });
      await flushAll();
      expect(document.activeElement).toBe(composer);
      expect(host.querySelector('[data-testid="permission-gate-bar"]')).not.toBeNull();
      expect(respondDialog).not.toHaveBeenCalled();
    } finally {
      unmount(component);
    }
  });
});
