import { mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { defaultSessionDraft } from "../../stores/composer.svelte.js";
import SessionSubmissionAlerts from "../feed/SessionSubmissionAlerts.svelte";
import { flushAll } from "./shellFixtures.js";

function baseProps() {
  return {
    sessionDraft: defaultSessionDraft(),
    pending: null,
    draftDiffersFromPending: false,
    canWriteSession: true,
    sessionWriteDisabledReason: null,
    onRetryInput: vi.fn(),
    onDiscardPending: vi.fn(),
  };
}

describe("SessionSubmissionAlerts simultaneous Stop and restart actions", () => {
  let host: HTMLDivElement;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
  });

  afterEach(() => {
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders simultaneous uncertain Stop and restart alerts in order with distinct roles, phase attributes, and independent actions", async () => {
    const onReconcileStop = vi.fn();
    const onDismissStopError = vi.fn();
    const onReconcileRestart = vi.fn();
    const onDismissRestartError = vi.fn();

    const component = mount(SessionSubmissionAlerts, {
      target: host,
      props: {
        ...baseProps(),
        stopPhase: "uncertain",
        stopError: "Stop outcome uncertain",
        restartPhase: "uncertain",
        restartError: null,
        onReconcileStop,
        onDismissStopError,
        onReconcileRestart,
        onDismissRestartError,
      },
    });

    try {
      await flushAll();
      const scroll = host.querySelector<HTMLElement>(
        '[data-testid="composer-alerts-scroll"]',
      )!;
      const stopAlert = scroll.querySelector<HTMLElement>(
        '[data-testid="session-stop-error"]',
      )!;
      const restartAlert = scroll.querySelector<HTMLElement>(
        '[data-testid="session-restart-error"]',
      )!;

      expect(stopAlert).not.toBeNull();
      expect(restartAlert).not.toBeNull();
      expect(stopAlert.parentElement).toBe(scroll);
      expect(restartAlert.parentElement).toBe(scroll);
      expect(stopAlert.getAttribute("role")).toBe("alert");
      expect(restartAlert.getAttribute("role")).toBe("alert");
      expect(
        stopAlert.compareDocumentPosition(restartAlert) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();

      expect(stopAlert.dataset.stopPhase).toBe("uncertain");
      expect(stopAlert.dataset.restartPhase).toBeUndefined();
      expect(restartAlert.dataset.restartPhase).toBe("uncertain");
      expect(restartAlert.dataset.stopPhase).toBeUndefined();

      scroll.querySelector<HTMLButtonElement>('[data-testid="stop-reconcile-btn"]')!.click();
      scroll.querySelector<HTMLButtonElement>('[data-testid="stop-dismiss-btn"]')!.click();
      scroll.querySelector<HTMLButtonElement>('[data-testid="restart-reconcile-btn"]')!.click();
      scroll.querySelector<HTMLButtonElement>('[data-testid="restart-dismiss-btn"]')!.click();

      expect(onReconcileStop).toHaveBeenCalledTimes(1);
      expect(onDismissStopError).toHaveBeenCalledTimes(1);
      expect(onReconcileRestart).toHaveBeenCalledTimes(1);
      expect(onDismissRestartError).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("keeps distinct failed dismiss controls and accessibility for simultaneous Stop and restart errors", async () => {
    const onDismissStopError = vi.fn();
    const onDismissRestartError = vi.fn();

    const component = mount(SessionSubmissionAlerts, {
      target: host,
      props: {
        ...baseProps(),
        stopPhase: "failed",
        stopError: "Stop rejected",
        restartPhase: "failed",
        restartError: "Restart rejected",
        onDismissStopError,
        onDismissRestartError,
      },
    });

    try {
      await flushAll();
      const scroll = host.querySelector<HTMLElement>(
        '[data-testid="composer-alerts-scroll"]',
      )!;
      const stopAlert = scroll.querySelector<HTMLElement>(
        '[data-testid="session-stop-error"]',
      )!;
      const restartAlert = scroll.querySelector<HTMLElement>(
        '[data-testid="session-restart-error"]',
      )!;

      expect(stopAlert.getAttribute("role")).toBe("alert");
      expect(restartAlert.getAttribute("role")).toBe("alert");
      expect(stopAlert.dataset.stopPhase).toBe("failed");
      expect(stopAlert.dataset.restartPhase).toBeUndefined();
      expect(restartAlert.dataset.restartPhase).toBe("failed");
      expect(restartAlert.dataset.stopPhase).toBeUndefined();
      expect(
        stopAlert.compareDocumentPosition(restartAlert) &
          Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy();

      const stopCloseBtn = stopAlert.querySelector<HTMLButtonElement>(
        'button[aria-label="Скрыть ошибку остановки"]',
      )!;
      expect(stopCloseBtn).not.toBeNull();
      stopCloseBtn.click();
      expect(onDismissStopError).toHaveBeenCalledTimes(1);
      expect(onDismissRestartError).not.toHaveBeenCalled();

      const restartDismissBtn = restartAlert.querySelector<HTMLButtonElement>(
        '[data-testid="restart-dismiss-btn"]',
      )!;
      expect(restartDismissBtn).not.toBeNull();
      expect(restartDismissBtn.textContent?.trim()).toBe("Скрыть");
      restartDismissBtn.click();
      expect(onDismissRestartError).toHaveBeenCalledTimes(1);
      expect(onDismissStopError).toHaveBeenCalledTimes(1);
    } finally {
      unmount(component);
    }
  });

  it("hides the composer same-key retry button when repeat is forbidden while preserving reconcile and discard actions", async () => {
    const onRetryInput = vi.fn();
    const onReconcileSession = vi.fn();
    const onDiscardPending = vi.fn();
    const pending = {
      commandId: "cmd-stale-1",
      nodeId: "node-1",
      sessionId: "sess-1",
      mode: "send" as const,
      text: "Blocked retry text",
      attachments: [],
      fromDraft: true,
      requestSeq: 1,
    };
    const draft = {
      ...defaultSessionDraft(),
      text: "Blocked retry text",
      outcomeUncertain: true,
      pendingSubmission: pending,
      error: "Outcome uncertain",
    };

    const blocked = mount(SessionSubmissionAlerts, {
      target: host,
      props: {
        ...baseProps(),
        sessionDraft: draft,
        pending,
        canRepeatPending: false,
        onRetryInput,
        onReconcileSession,
        onDiscardPending,
      },
    });
    try {
      await flushAll();
      expect(host.querySelector('[data-testid="retry-same-id-btn"]')).toBeNull();
      const reconcileBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="pending-input-reconcile-btn"]',
      );
      expect(reconcileBtn).not.toBeNull();
      reconcileBtn!.click();
      expect(onReconcileSession).toHaveBeenCalledTimes(1);
      expect(host.textContent).toContain("Повтор с прежним ключом недоступен");
    } finally {
      unmount(blocked);
    }

    const allowed = mount(SessionSubmissionAlerts, {
      target: host,
      props: {
        ...baseProps(),
        sessionDraft: draft,
        pending,
        canRepeatPending: true,
        onRetryInput,
        onReconcileSession,
        onDiscardPending,
      },
    });
    try {
      await flushAll();
      const retryBtn = host.querySelector<HTMLButtonElement>(
        '[data-testid="retry-same-id-btn"]',
      );
      expect(retryBtn).not.toBeNull();
      retryBtn!.click();
      expect(onRetryInput).toHaveBeenCalledTimes(1);
    } finally {
      unmount(allowed);
    }
  });
});
