import { mount, tick, unmount } from "svelte";
import { afterEach, describe, expect, it, vi } from "vitest";
import GeneralSection from "../../components/settings/GeneralSection.svelte";
import {
  dispatchBrowserNotification,
  installNotificationAudioUnlock,
  isPageInBackground,
  playSubtleNotificationChime,
  primeNotificationAudio,
  resetNotificationAudioForTests,
} from "../backgroundNotifications.js";
import {
  PreferencesStore,
  type PreferencesStorage,
} from "../../stores/preferences.svelte.js";

function createMemoryStorage(): PreferencesStorage {
  const map = new Map<string, string>();
  return {
    getItem(key: string): string | null {
      return map.get(key) ?? null;
    },
    setItem(key: string, value: string): void {
      map.set(key, value);
    },
  };
}

interface FakeOscillator {
  type: OscillatorType;
  frequency: { setValueAtTime: ReturnType<typeof vi.fn> };
  connect: ReturnType<typeof vi.fn>;
  disconnect: ReturnType<typeof vi.fn>;
  start: ReturnType<typeof vi.fn>;
  stop: ReturnType<typeof vi.fn>;
  onended: (() => void) | null;
}

interface FakeGainNode {
  gain: {
    setValueAtTime: ReturnType<typeof vi.fn>;
    exponentialRampToValueAtTime: ReturnType<typeof vi.fn>;
  };
  connect: ReturnType<typeof vi.fn>;
  disconnect: ReturnType<typeof vi.fn>;
}

interface FakeAudioContextInstance {
  state: AudioContextState;
  currentTime: number;
  destination: Record<string, never>;
  oscillators: FakeOscillator[];
  gains: FakeGainNode[];
  resume: ReturnType<typeof vi.fn>;
  close: ReturnType<typeof vi.fn>;
  createOscillator: ReturnType<typeof vi.fn>;
  createGain: ReturnType<typeof vi.fn>;
}

function installFakeAudioContext(options: {
  initialState?: AudioContextState;
  resumeBehavior?: "resolve-running" | "hang" | "reject";
} = {}) {
  const { initialState = "running", resumeBehavior = "resolve-running" } = options;
  const instances: FakeAudioContextInstance[] = [];

  class FakeAudioContext {
    state: AudioContextState = initialState;
    currentTime = 1.0;
    destination: Record<string, never> = {};
    oscillators: FakeOscillator[] = [];
    gains: FakeGainNode[] = [];

    resume = vi.fn(() => {
      if (resumeBehavior === "hang") {
        return new Promise<void>(() => {});
      }
      if (resumeBehavior === "reject") {
        return Promise.reject(new Error("autoplay blocked"));
      }
      this.state = "running";
      return Promise.resolve();
    });

    close = vi.fn(() => {
      this.state = "closed";
      return Promise.resolve();
    });

    createOscillator = vi.fn(() => {
      const osc: FakeOscillator = {
        type: "sine",
        frequency: { setValueAtTime: vi.fn() },
        connect: vi.fn(),
        disconnect: vi.fn(),
        start: vi.fn(),
        stop: vi.fn(),
        onended: null,
      };
      this.oscillators.push(osc);
      return osc;
    });

    createGain = vi.fn(() => {
      const gain: FakeGainNode = {
        gain: {
          setValueAtTime: vi.fn(),
          exponentialRampToValueAtTime: vi.fn(),
        },
        connect: vi.fn(),
        disconnect: vi.fn(),
      };
      this.gains.push(gain);
      return gain;
    });

    constructor() {
      instances.push(this);
    }
  }

  vi.stubGlobal("AudioContext", FakeAudioContext);
  return { instances };
}

function installFakeNotification(options: {
  permission?: NotificationPermission;
  requestResult?: NotificationPermission;
} = {}) {
  const calls: Array<{ title: string; opts?: NotificationOptions }> = [];
  let permission: NotificationPermission = options.permission ?? "granted";
  const requestPermission = vi.fn(async () => {
    permission = options.requestResult ?? permission;
    return permission;
  });

  class FakeNotification {
    static get permission(): NotificationPermission {
      return permission;
    }
    static requestPermission = requestPermission;
    onclick: (() => void) | null = null;
    close = vi.fn();

    constructor(title: string, opts?: NotificationOptions) {
      calls.push({ title, opts });
    }
  }

  vi.stubGlobal("Notification", FakeNotification);
  return {
    calls,
    requestPermission,
    setPermission(next: NotificationPermission) {
      permission = next;
    },
  };
}

afterEach(() => {
  resetNotificationAudioForTests();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("backgroundNotifications", () => {
  it("treats hidden tabs and unfocused windows as background, and focused visible windows as foreground", () => {
    expect(isPageInBackground({ hidden: true, hasFocus: () => true })).toBe(true);
    expect(isPageInBackground({ hidden: false, hasFocus: () => false })).toBe(true);
    expect(isPageInBackground({ hidden: true, hasFocus: () => false })).toBe(true);
    expect(isPageInBackground({ hidden: false, hasFocus: () => true })).toBe(false);
    expect(isPageInBackground(null)).toBe(false);
  });

  it("reuses a single shared AudioContext across chimes, raises peak gain, and disconnects ended nodes", async () => {
    const { instances } = installFakeAudioContext({ initialState: "running" });

    expect(await playSubtleNotificationChime("waiting_input")).toBe(true);
    expect(await playSubtleNotificationChime("error")).toBe(true);

    expect(instances).toHaveLength(1);
    const ctx = instances[0]!;
    expect(ctx.close).not.toHaveBeenCalled();
    expect(ctx.oscillators).toHaveLength(4);
    expect(ctx.gains).toHaveLength(4);

    // Peak gain is bumped from 0.045 to 0.14 so the chime is clearly audible.
    const rampCalls = ctx.gains[0]!.gain.exponentialRampToValueAtTime.mock.calls;
    expect(rampCalls[0]?.[0]).toBeCloseTo(0.14, 3);

    // Nodes clean themselves up onended without closing the shared context.
    ctx.oscillators[0]!.onended?.();
    expect(ctx.oscillators[0]!.disconnect).toHaveBeenCalledTimes(1);
    expect(ctx.gains[0]!.disconnect).toHaveBeenCalledTimes(1);
  });

  it("unlocks a suspended AudioContext on first user gesture and removes listeners once running", async () => {
    const { instances } = installFakeAudioContext({
      initialState: "suspended",
      resumeBehavior: "resolve-running",
    });

    const cleanup = installNotificationAudioUnlock();
    try {
      expect(instances).toHaveLength(0);

      window.dispatchEvent(new Event("pointerdown"));
      await Promise.resolve();

      expect(instances).toHaveLength(1);
      expect(instances[0]!.resume).toHaveBeenCalledTimes(1);
      expect(instances[0]!.state).toBe("running");

      // Subsequent gesture does not re-call resume because listeners self-removed.
      window.dispatchEvent(new Event("keydown"));
      await Promise.resolve();
      expect(instances[0]!.resume).toHaveBeenCalledTimes(1);

      expect(await playSubtleNotificationChime("turn_completed")).toBe(true);
      expect(instances[0]!.oscillators).toHaveLength(2);
    } finally {
      cleanup();
    }
  });

  it("returns false cleanly without hanging when resume stays suspended", async () => {
    vi.useFakeTimers();
    const { instances } = installFakeAudioContext({
      initialState: "suspended",
      resumeBehavior: "hang",
    });

    const chimePromise = playSubtleNotificationChime("waiting_input");
    await vi.advanceTimersByTimeAsync(350);

    expect(await chimePromise).toBe(false);
    expect(instances).toHaveLength(1);
    expect(instances[0]!.oscillators).toHaveLength(0);
  });

  it("supports sound-only dispatch without creating a browser Notification", async () => {
    const audio = installFakeAudioContext({ initialState: "running" });
    const notif = installFakeNotification({ permission: "granted" });

    const shown = dispatchBrowserNotification(
      {
        nodeId: "node-1",
        sessionId: "sess-1",
        title: "Task",
        kind: "turn_completed",
        body: "Агент завершил ход",
      },
      { notify: false, sound: true },
    );
    await Promise.resolve();

    expect(shown).toBe(false);
    expect(notif.calls).toHaveLength(0);
    expect(audio.instances).toHaveLength(1);
    expect(audio.instances[0]!.oscillators).toHaveLength(2);
  });

  it("supports notification-only dispatch without touching AudioContext", () => {
    const audio = installFakeAudioContext({ initialState: "running" });
    const notif = installFakeNotification({ permission: "granted" });

    const shown = dispatchBrowserNotification(
      {
        nodeId: "node-1",
        sessionId: "sess-1",
        title: "Task",
        kind: "waiting_input",
        body: "Агент ждёт ответа",
      },
      { notify: true, sound: false },
    );

    expect(shown).toBe(true);
    expect(notif.calls).toHaveLength(1);
    expect(notif.calls[0]).toMatchObject({
      title: "Task",
      opts: { body: "Агент ждёт ответа", tag: "zavod:node-1:sess-1" },
    });
    expect(audio.instances).toHaveLength(0);
  });

  it("primes suspended AudioContext directly via primeNotificationAudio", async () => {
    const audio = installFakeAudioContext({
      initialState: "suspended",
      resumeBehavior: "resolve-running",
    });
    primeNotificationAudio();
    await Promise.resolve();
    expect(audio.instances).toHaveLength(1);
    expect(audio.instances[0]!.state).toBe("running");
  });
});

describe("GeneralSection notification preview button", () => {
  function mountSection(prefs: PreferencesStore) {
    const host = document.createElement("div");
    document.body.appendChild(host);
    const comp = mount(GeneralSection, {
      target: host,
      props: {
        preferences: prefs,
        localNodeName: "mac",
        pendingReset: null,
        onRequestReset: vi.fn(),
        onConfirmReset: vi.fn(),
        onCancelReset: vi.fn(),
        onNotifySingleChange: vi.fn(),
      },
    });
    return {
      host,
      unmount() {
        unmount(comp);
        host.remove();
      },
    };
  }

  it("disables Test when both switches are off, and runs sound-only test without Notification", async () => {
    const audio = installFakeAudioContext({ initialState: "suspended" });
    const notif = installFakeNotification({ permission: "granted" });
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });

    const mounted = mountSection(prefs);
    try {
      await tick();
      const testBtn = mounted.host.querySelector<HTMLButtonElement>(
        '[data-testid="settings-notifications-test-btn"]',
      )!;
      expect(testBtn.disabled).toBe(true);

      prefs.setNotificationsSound(true);
      await tick();
      expect(testBtn.disabled).toBe(false);

      testBtn.click();
      await vi.waitFor(() => {
        expect(
          mounted.host
            .querySelector('[data-testid="settings-notifications-test-feedback"]')
            ?.textContent?.trim(),
        ).toBe("Воспроизведён тестовый звук.");
      });

      expect(notif.calls).toHaveLength(0);
      expect(audio.instances).toHaveLength(1);
      expect(audio.instances[0]!.oscillators).toHaveLength(2);
    } finally {
      mounted.unmount();
    }
  });

  it("primes audio before requesting permission and dispatches both notification and chime on Test", async () => {
    const audio = installFakeAudioContext({ initialState: "suspended" });
    const notif = installFakeNotification({
      permission: "default",
      requestResult: "granted",
    });
    const order: string[] = [];
    notif.requestPermission.mockImplementation(async () => {
      order.push(`request:audio=${audio.instances[0]?.state ?? "none"}`);
      notif.setPermission("granted");
      return "granted";
    });

    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.setNotificationsEnabled(true);
    prefs.setNotificationsSound(true);

    const mounted = mountSection(prefs);
    try {
      await tick();
      const testBtn = mounted.host.querySelector<HTMLButtonElement>(
        '[data-testid="settings-notifications-test-btn"]',
      )!;
      testBtn.click();

      await vi.waitFor(() => {
        expect(
          mounted.host
            .querySelector('[data-testid="settings-notifications-test-feedback"]')
            ?.textContent?.trim(),
        ).toBe("Отправлено тестовое уведомление и воспроизведён звук.");
      });

      // Audio was primed synchronously before awaiting Notification.requestPermission().
      expect(order).toEqual(["request:audio=running"]);
      expect(notif.calls).toHaveLength(1);
      expect(notif.calls[0]?.title).toBe("ZAVOD");
      expect(audio.instances[0]!.oscillators).toHaveLength(2);
    } finally {
      mounted.unmount();
    }
  });

  it("surfaces a warning when notifications are blocked while sound succeeds", async () => {
    installFakeAudioContext({ initialState: "running" });
    const notif = installFakeNotification({ permission: "denied" });
    const prefs = new PreferencesStore({ storage: createMemoryStorage() });
    prefs.setNotificationsEnabled(true);
    prefs.setNotificationsSound(true);

    const mounted = mountSection(prefs);
    try {
      await tick();
      mounted.host
        .querySelector<HTMLButtonElement>('[data-testid="settings-notifications-test-btn"]')!
        .click();

      await vi.waitFor(() => {
        expect(
          mounted.host
            .querySelector('[data-testid="settings-notifications-test-feedback"]')
            ?.textContent?.trim(),
        ).toBe("Звук воспроизведён, но системные уведомления заблокированы браузером.");
      });
      expect(notif.calls).toHaveLength(0);
    } finally {
      mounted.unmount();
    }
  });
});
