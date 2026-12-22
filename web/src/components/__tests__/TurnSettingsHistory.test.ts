import { flushSync, mount, unmount } from "svelte";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import App from "../../App.svelte";
import type { Stream, StreamEvent } from "../../gen/client.js";
import { computeTurnSettingsTransition } from "../../lib/executionSettings.js";
import { projectStreamTurns } from "../../lib/xray.js";
import { LayoutStore } from "../../stores/layout.svelte.js";
import StreamFeed from "../feed/StreamFeed.svelte";
import {
  installReadingGeometryMock,
  type ReadingGeometryMock,
} from "./readingFixtures.js";
import {
  activateSession,
  createTestStores,
  flushAll,
  makeRootStream,
} from "./shellFixtures.js";

const ROOT_STREAM = makeRootStream({ id: "root", sessionId: "sess-1" });
const CHILD_STREAM: Stream = {
  ...ROOT_STREAM,
  id: "child-1",
  parentStreamId: "root",
  role: "subagent",
  title: "Child",
  harness: "pi",
};

function makeEvent(
  seq: number,
  turnId: string,
  payload: StreamEvent["payload"],
  streamId = "root",
): StreamEvent {
  return {
    seq,
    sessionId: "sess-1",
    streamId,
    turnId,
    createdAt: `2026-12-07T10:0${seq}:00Z`,
    payload,
  };
}

describe("StreamFeed turn execution settings disclosure and divider", () => {
  let host: HTMLDivElement;
  let geometry: ReadingGeometryMock;

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    geometry = installReadingGeometryMock();
  });

  afterEach(() => {
    host.remove();
    geometry.restore();
  });

  it("renders one full-width transition divider without duplicate border and discloses settings layers on demand", () => {
    const events: StreamEvent[] = [
      makeEvent(1, "t1", {
        kind: "message",
        role: "user",
        text: "First turn",
        deliveryAttemptId: "a1",
        deliveryState: "delivered",
        inputMode: "send",
        savedSettings: { harness: "codex", modelId: "openai/gpt-5.2", thinkingLevel: "high" },
      }),
      makeEvent(2, "t1", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "openai/gpt-5.2", thinkingLevel: "high" },
          observed: { harness: "codex", provider: "openai", modelId: "gpt-5.2", thinkingLevel: "high" },
          scope: "response",
        },
      }),
      makeEvent(3, "t2", {
        kind: "message",
        role: "user",
        text: "Second turn",
        deliveryAttemptId: "a2",
        deliveryState: "delivered",
        inputMode: "send",
        savedSettings: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "xhigh" },
      }),
      makeEvent(4, "t2", {
        kind: "message",
        role: "user",
        text: "Clarification",
        deliveryAttemptId: "a2-steer",
        deliveryState: "delivered",
        inputMode: "steer",
        savedSettings: { harness: "codex", modelId: "gpt-5.4-mini", thinkingLevel: "low" },
      }),
      makeEvent(5, "t2", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          sent: { harness: "codex", modelId: "gpt-5.4", thinkingLevel: "high" },
          observed: { harness: "codex", provider: "azure", modelId: "gpt-5.4", thinkingLevel: "high" },
          scope: "response",
        },
      }),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: { streamId: "root", sessionId: "sess-1", events, streams: [ROOT_STREAM] },
    });

    try {
      flushSync();

      const dividers = host.querySelectorAll('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(1);
      const divider = dividers[0] as HTMLElement;
      expect(divider.getAttribute("role")).toBe("separator");
      expect(divider.textContent).toContain("openai/gpt-5.2 · high");
      expect(divider.textContent).toContain("azure/gpt-5.4 · high");
      expect(divider.querySelectorAll('[role="img"][aria-label="codex"]')).toHaveLength(2);
      expect(divider.querySelector("[title]")).toBeNull();

      const t1 = host.querySelector('[data-turn-id="t1"]');
      expect(t1?.parentElement?.className).not.toContain("border-b");
      expect(host.querySelectorAll('[data-testid="turn-settings-panel"]')).toHaveLength(0);

      const t1Meta = t1?.querySelector<HTMLElement>(".zavod-msg-meta");
      expect(t1Meta?.className).toContain("has-[[aria-expanded=true]]:opacity-100");

      const t1Toggle = t1?.querySelector<HTMLButtonElement>('[data-settings-toggle="true"]');
      expect(t1Toggle).not.toBeNull();
      // Keep the control in the actions row, reachable without keyboard focus.
      expect(t1Toggle?.parentElement).toBe(t1Meta);
      expect(t1Toggle?.textContent).not.toContain("Расхождение");
      t1Toggle?.click();
      flushSync();

      const t1Panel = t1?.querySelector<HTMLElement>('[data-testid="turn-settings-panel"]');
      expect(t1Toggle?.getAttribute("aria-expanded")).toBe("true");
      expect(t1Panel?.id).toBe(t1Toggle?.getAttribute("aria-controls"));
      expect(t1Panel?.textContent).toContain("Сохранённые настройки ввода");
      expect(t1Panel?.textContent).toContain("Запуск процесса");
      expect(t1Panel?.textContent).toContain("Подтверждено в ответе");
      expect(t1Panel?.textContent).not.toContain(";");
      const t1Close = t1Panel!.querySelector<HTMLButtonElement>('[aria-label="Закрыть параметры"]')!;
      const t1Content = t1Panel!.querySelector<HTMLElement>("[data-settings-row]")?.parentElement;
      expect(Array.from(t1Panel!.children)).toEqual([t1Content, t1Close]);
      t1Close.click();
      flushSync();
      expect(t1Toggle?.getAttribute("aria-expanded")).toBe("false");
      expect(document.activeElement).toBe(t1Toggle);

      const t2Toggles = host
        .querySelector('[data-turn-id="t2"]')
        ?.querySelectorAll<HTMLButtonElement>('[data-settings-toggle="true"]');
      expect(t2Toggles).toHaveLength(2);

      // Steer bubble shows only its savedSettings without overriding the turn.
      t2Toggles?.[1].click();
      flushSync();
      const t2Panel = host.querySelector('[data-turn-id="t2"] [data-testid="turn-settings-panel"]');
      expect(t2Panel?.textContent).toContain("Сохранённые настройки уточнения");
      expect(t2Panel?.textContent).toContain("gpt-5.4-mini");
      expect(t2Panel?.textContent).toContain("Не подменяет параметры уже запущенного хода");
    } finally {
      unmount(component);
    }
  });

  it("suppresses dividers for subagent and unknown streams (including projectedTurns) and isolates panel ids", () => {
    const childEvents: StreamEvent[] = [
      makeEvent(
        1,
        "ct1",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: { harness: "pi", modelId: "sonnet-4", thinkingLevel: "low" },
            scope: "response",
          },
        },
        "child-1",
      ),
      makeEvent(
        2,
        "ct2",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: { harness: "pi", modelId: "opus-4", thinkingLevel: "high" },
            scope: "response",
          },
        },
        "child-1",
      ),
    ];

    // Even with pre-projected turns whose runtimeSettings prove a change,
    // an unknown streamId without role=root must not render a divider.
    const preProjected = projectStreamTurns(childEvents, "child-1", { sessionId: "sess-1" });
    expect(
      computeTurnSettingsTransition(
        preProjected[0].runtimeSettings,
        preProjected[1].runtimeSettings,
      ),
    ).toBeDefined();

    const host2 = document.createElement("div");
    document.body.appendChild(host2);

    const unknownFeed = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "child-1",
        sessionId: "sess-1",
        events: childEvents,
        streams: [],
        projectedTurns: preProjected,
      },
    });
    const childFeed = mount(StreamFeed, {
      target: host2,
      props: {
        streamId: "child-1",
        sessionId: "sess-1",
        events: childEvents,
        streams: [ROOT_STREAM, CHILD_STREAM],
      },
    });

    try {
      flushSync();

      expect(host.querySelectorAll('[data-testid="turn-settings-divider"]')).toHaveLength(0);
      expect(host2.querySelectorAll('[data-testid="turn-settings-divider"]')).toHaveLength(0);

      const toggleA = host.querySelector<HTMLButtonElement>('[data-settings-toggle="true"]');
      const toggleB = host2.querySelector<HTMLButtonElement>('[data-settings-toggle="true"]');
      expect(toggleA).not.toBeNull();
      expect(toggleB).not.toBeNull();

      const controlsA = toggleA?.getAttribute("aria-controls");
      const controlsB = toggleB?.getAttribute("aria-controls");
      expect(controlsA).toBeTruthy();
      expect(controlsB).toBeTruthy();
      expect(controlsA).not.toBe(controlsB);

      toggleB?.click();
      flushSync();
      const panelB = host2.querySelector<HTMLElement>('[data-testid="turn-settings-panel"]');
      expect(panelB?.id).toBe(controlsB);
      expect(panelB?.textContent).toContain("sonnet-4");
    } finally {
      unmount(unknownFeed);
      unmount(childFeed);
      host2.remove();
    }
  });

  it("labels provider-only, preliminary response, and historical thread/session snapshots accurately", () => {
    const events: StreamEvent[] = [
      makeEvent(1, "t-prelim", {
        kind: "turn",
        status: "started",
        runtimeSettings: {
          observed: { harness: "codex", provider: "openai" },
          scope: "response",
        },
      }),
      makeEvent(2, "t-thread", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          observed: { harness: "codex", modelId: "gpt-5.2", thinkingLevel: "high" },
          scope: "thread",
        },
      }),
      makeEvent(3, "t-session", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          observed: { harness: "codex", provider: "azure" },
          scope: "session",
        },
      }),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: { streamId: "root", sessionId: "sess-1", events, streams: [ROOT_STREAM] },
    });

    try {
      flushSync();

      for (const toggle of host.querySelectorAll<HTMLButtonElement>('[data-settings-toggle="true"]')) {
        toggle.click();
      }
      flushSync();

      const prelimPanel = host.querySelector('[data-turn-id="t-prelim"] [data-testid="turn-settings-panel"]');
      expect(prelimPanel?.textContent).toContain("Предварительные сведения ответа");
      expect(prelimPanel?.textContent).not.toContain("Подтверждено в ответе");
      expect(prelimPanel?.textContent).toContain("Поставщик:");
      expect(prelimPanel?.textContent).toContain("openai");

      const threadPanel = host.querySelector('[data-turn-id="t-thread"] [data-testid="turn-settings-panel"]');
      expect(threadPanel?.textContent).toContain("Снимок потока на момент хода");

      const sessionPanel = host.querySelector('[data-turn-id="t-session"] [data-testid="turn-settings-panel"]');
      expect(sessionPanel?.textContent).toContain("Снимок сессии на момент хода");
      expect(sessionPanel?.textContent).toContain("Поставщик:");
      expect(sessionPanel?.textContent).toContain("azure");
    } finally {
      unmount(component);
    }
  });

  it("renders a transition divider through App for a real sessionID:root stream and excludes child streams", async () => {
    const realRootId = "sess-1:root";
    const realChildId = "sess-1:child-1";
    const events: StreamEvent[] = [
      makeEvent(
        1,
        "t1",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: {
              harness: "pi",
              provider: "openai",
              modelId: "gpt-5.2",
              thinkingLevel: "medium",
            },
            scope: "response",
          },
        },
        realRootId,
      ),
      makeEvent(
        2,
        "t2",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: {
              harness: "pi",
              provider: "anthropic",
              modelId: "claude-sonnet-4",
              thinkingLevel: "high",
            },
            scope: "response",
          },
        },
        realRootId,
      ),
      makeEvent(
        3,
        "ct1",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: { harness: "pi", modelId: "sonnet-4", thinkingLevel: "low" },
            scope: "response",
          },
        },
        realChildId,
      ),
      makeEvent(
        4,
        "ct2",
        {
          kind: "turn",
          status: "completed",
          runtimeSettings: {
            observed: { harness: "pi", modelId: "opus-4", thinkingLevel: "high" },
            scope: "response",
          },
        },
        realChildId,
      ),
    ];

    const stores = createTestStores();
    activateSession(stores, events);
    stores.session.streams = [
      makeRootStream({ id: realRootId, sessionId: "sess-1" }),
      { ...CHILD_STREAM, id: realChildId, parentStreamId: realRootId },
    ];
    const layout = new LayoutStore({ viewportWidth: 1280, storage: null });
    const appComponent = mount(App, {
      target: host,
      props: { stores, layout, autoStart: false },
    });

    const childHost = document.createElement("div");
    document.body.appendChild(childHost);
    const childProjected = projectStreamTurns(events, realChildId, { sessionId: "sess-1" });
    const childComponent = mount(StreamFeed, {
      target: childHost,
      props: {
        streamId: realChildId,
        sessionId: "sess-1",
        events,
        streams: stores.session.streams,
        projectedTurns: childProjected,
      },
    });

    try {
      await flushAll();

      const rootDividers = host.querySelectorAll('[data-testid="turn-settings-divider"]');
      expect(rootDividers).toHaveLength(1);
      expect(rootDividers[0].textContent).toContain("openai/gpt-5.2 · medium");
      expect(rootDividers[0].textContent).toContain("anthropic/claude-sonnet-4 · high");
      expect(host.querySelector('[data-turn-id="t1"]')?.parentElement?.className).not.toContain(
        "border-b",
      );

      expect(childHost.querySelectorAll('[data-testid="turn-settings-divider"]')).toHaveLength(0);
    } finally {
      unmount(childComponent);
      unmount(appComponent);
      childHost.remove();
      window.history.replaceState(null, "", "/");
    }
  });

  it("shows same-harness transition immediately on started Codex turn and omits trailing dot when thinkingLevel is absent", () => {
    const events: StreamEvent[] = [
      makeEvent(1, "t1", {
        kind: "message",
        role: "user",
        text: "First",
        deliveryAttemptId: "a1",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(2, "t1", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "medium" },
          sent: { modelId: "gpt-6.3-astra", thinkingLevel: "medium" },
          observed: { modelId: "gpt-6.3-astra" },
          scope: "thread",
        },
      }),
      makeEvent(3, "t2", {
        kind: "message",
        role: "user",
        text: "Second (reasoning switch)",
        deliveryAttemptId: "a2",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(4, "t2", {
        kind: "turn",
        status: "started",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "medium" },
          sent: { modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
          observed: { modelId: "gpt-6.3-astra" },
          scope: "thread",
        },
      }),
      makeEvent(5, "t3", {
        kind: "message",
        role: "user",
        text: "Third (model without thinking)",
        deliveryAttemptId: "a3",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(6, "t3", {
        kind: "turn",
        status: "started",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.3-astra", thinkingLevel: "medium" },
          sent: { modelId: "gpt-5-nano" },
          observed: { modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
          scope: "thread",
        },
      }),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: {
        streamId: "root",
        sessionId: "sess-1",
        events,
        streams: [ROOT_STREAM],
        capabilities: [
          {
            harness: "codex",
            availability: "ready",
            models: [
              { id: "gpt-6.3-astra", displayName: "GPT-6.3-Astra", thinkingLevels: ["medium", "persistent"] },
              { id: "gpt-5-nano", displayName: "GPT-5-Nano" },
            ],
            permissionModes: ["on-request"],
            supportsSteer: true,
            supportsThinking: true,
            supportsNativeResume: true,
            supportsSubagents: true,
            dialogAnswerMode: "protocol_acked",
          },
        ],
      },
    });

    try {
      flushSync();
      const dividers = host.querySelectorAll<HTMLElement>('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(2);
      const firstFrom = dividers[0].querySelector<HTMLElement>('[data-transition-label="from"]');
      const firstTo = dividers[0].querySelector<HTMLElement>('[data-transition-label="to"]');
      expect(firstFrom?.textContent?.trim()).toBe("GPT-6.3-Astra · medium");
      expect(firstTo?.textContent?.trim()).toBe("GPT-6.3-Astra · persistent");
      expect(firstFrom?.textContent).not.toContain("Codex");
      expect(firstTo?.textContent).not.toContain("Codex");

      const secondTo = dividers[1].querySelector<HTMLElement>('[data-transition-label="to"]');
      expect(secondTo?.textContent?.trim()).toBe("GPT-5-Nano");
      expect(secondTo?.textContent).not.toContain("·");
    } finally {
      unmount(component);
    }
  });

  it("ignores not_sent/rejected attempts without breaking next-turn transition, and blocks dividers on uncertain deliveries", () => {
    const events: StreamEvent[] = [
      // Turn 1: completed on gpt-6.2-sol / medium
      makeEvent(1, "t1", {
        kind: "message",
        role: "user",
        text: "Turn 1",
        deliveryAttemptId: "att-1",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(2, "t1", {
        kind: "turn",
        status: "completed",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
          sent: { modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
        },
      }),
      // Attempt 2: late Codex turn/start rejection -> emits rejected evidence + failed turn with sent runtimeSettings.
      // Must NOT render a divider AND must NOT suppress t3's real transition from t1.
      makeEvent(3, "t2-rej", {
        kind: "message",
        role: "user",
        text: "Rejected send",
        deliveryAttemptId: "att-2",
        deliveryState: "not_sent",
        inputMode: "send",
      }),
      makeEvent(4, "t2-rej", {
        kind: "turn",
        status: "started",
        deliveryAttemptId: "att-2",
        deliveryEvidence: "rejected",
        errorCode: "codex_rpc_error",
      }),
      makeEvent(5, "t2-rej", {
        kind: "turn",
        status: "failed",
        errorCode: "codex_rpc_error",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
          sent: { modelId: "bad-model", thinkingLevel: "high" },
        },
      }),
      // Attempt 3: plain not_sent without runtimeSettings (e.g. payload_too_large).
      makeEvent(6, "t2-nosend", {
        kind: "message",
        role: "user",
        text: "Too large",
        deliveryAttemptId: "att-3",
        deliveryState: "not_sent",
        inputMode: "send",
      }),
      // Turn 4: actual execution on gpt-6.3-astra / persistent -> MUST show t1 -> t4 divider.
      makeEvent(7, "t4", {
        kind: "message",
        role: "user",
        text: "Real send",
        deliveryAttemptId: "att-4",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(8, "t4", {
        kind: "turn",
        status: "started",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
          sent: { modelId: "gpt-6.3-astra", thinkingLevel: "persistent" },
        },
      }),
      // Attempt 5: agy written receipt that settles as deliveryState=uncertain (turn.status stays undefined).
      // Must NOT render a divider AND must reset baseline so t6 does not jump across it.
      makeEvent(9, "t5-unc", {
        kind: "message",
        role: "user",
        text: "Uncertain write",
        deliveryAttemptId: "att-5",
        deliveryState: "uncertain",
        inputMode: "send",
      }),
      makeEvent(
        10,
        "t5-unc",
        {
          kind: "turn",
          status: "started",
          deliveryAttemptId: "att-5",
          deliveryEvidence: "written",
          runtimeSettings: {
            launch: { harness: "agy", modelId: "gemini-neon", thinkingLevel: "medium" },
            observed: { modelId: "gemini-neon", thinkingLevel: "xhigh" },
            scope: "session",
          },
        },
        "",
      ),
      // Turn 6 after uncertain turn: must NOT jump across t5-unc.
      makeEvent(11, "t6", {
        kind: "message",
        role: "user",
        text: "After uncertain",
        deliveryAttemptId: "att-6",
        deliveryState: "delivered",
        inputMode: "send",
      }),
      makeEvent(12, "t6", {
        kind: "turn",
        status: "started",
        runtimeSettings: {
          launch: { harness: "codex", modelId: "gpt-6.2-sol", thinkingLevel: "medium" },
          sent: { modelId: "gpt-5-nano" },
        },
      }),
    ];

    const component = mount(StreamFeed, {
      target: host,
      props: { streamId: "root", sessionId: "sess-1", events, streams: [ROOT_STREAM] },
    });

    try {
      flushSync();
      const dividers = host.querySelectorAll<HTMLElement>('[data-testid="turn-settings-divider"]');
      expect(dividers).toHaveLength(1);
      expect(dividers[0].querySelector('[data-transition-label="from"]')?.textContent?.trim()).toBe(
        "gpt-6.2-sol · medium",
      );
      expect(dividers[0].querySelector('[data-transition-label="to"]')?.textContent?.trim()).toBe(
        "gpt-6.3-astra · persistent",
      );
    } finally {
      unmount(component);
    }
  });
});
