import { flushSync } from "svelte";
import { vi } from "vitest";
import type { Session, Stream, StreamEvent } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";
import { sessionAddressKey } from "../../lib/sessionList.js";
import { createAppStores, type AppStores } from "../../stores/app.svelte.js";
import type { FirstSendStorage } from "../../stores/firstSend.svelte.js";
import type { PreferencesStorage } from "../../stores/preferences.svelte.js";

export function createMemoryStorage(): PreferencesStorage & {
  data: Map<string, string>;
  removeItem(key: string): void;
} {
  const data = new Map<string, string>();
  return {
    data,
    getItem: (key: string) => data.get(key) ?? null,
    setItem: (key: string, value: string) => {
      data.set(key, value);
    },
    removeItem: (key: string) => {
      data.delete(key);
    },
  };
}

export function createMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unimplemented = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: vi.fn<ZavodApi["listNodes"]>().mockResolvedValue({
      localNodeId: "node-local",
      nodes: [
        {
          nodeId: "node-local",
          name: "work-mac",
          role: "local",
          state: "online",
          nodeEpoch: "epoch-1",
          supportsCommandIntake: true,
          supportsFirstSendRecovery: true,
          supportsGuardedDelivery: true,
          supportsGuardedResume: true,
          capabilities: [
            {
              harness: "codex",
              models: [
                {
                  id: "gpt-5.4",
                  displayName: "GPT-5.4",
                  thinkingLevels: ["low", "medium", "high"],
                },
              ],
              supportsThinking: true,
              supportsSteer: true,
              supportsNativeResume: false,
              supportsSubagents: true,
              dialogAnswerMode: "protocol_acked",
              permissionModes: ["workspace-write", "full-access"],
              permissionModeKinds: {
                "workspace-write": "workspace_on_request",
                "full-access": "unrestricted",
              },
            },
          ],
        },
      ],
    }),
    listKnownProjects: unimplemented,
    getSessionUpload: unimplemented,
    putSessionUpload: unimplemented,
    createSession: unimplemented,
    patchSession: vi.fn<ZavodApi["patchSession"]>().mockImplementation(
      async (_nodeId, _sessionId, patch) => ({
        ...makeSession(),
        ...patch,
      }),
    ),
    deleteSession: vi
      .fn<ZavodApi["deleteSession"]>()
      .mockResolvedValue({ sessionId: "sess-1", deleted: true }),
    submitInput: unimplemented,
    steerSession: unimplemented,
    updateQueuedMessageVersion: unimplemented,
    deleteQueuedMessageVersion: unimplemented,
    resumeQueueGuarded: unimplemented,
    stopSession: unimplemented,
    restartSession: unimplemented,
    respondDialog: unimplemented,
    attachProject: unimplemented,
    detachProject: unimplemented,
    inspectWorkspace: vi.fn<ZavodApi["inspectWorkspace"]>().mockResolvedValue({
      sessionDir: "/tmp/session",
      projects: [],
      sandboxRestartRequired: false,
    }),
    getLocalDiff: unimplemented,
    readSessionFile: unimplemented,
    listPeers: unimplemented,
    createPeerInvite: unimplemented,
    connectPeer: unimplemented,
    removePeer: unimplemented,
    ...overrides,
  };
}

export function makeSession(overrides: Partial<Session> = {}): Session {
  return {
    id: "sess-1",
    title: "Verify draft persistence with a deliberately long conversation title",
    harness: "codex",
    workspaceDir: "/tmp/session",
    status: "idle",
    hasUncertain: false,
    queuePaused: false,
    sandboxRestartRequired: false,
    updatedAt: "2026-12-06T00:00:00Z",
    createdAt: "2026-12-06T00:00:00Z",
    modelId: "gpt-5.4",
    thinkingLevel: "high",
    permissionMode: "workspace-write",
    ...overrides,
  };
}

export function makeRootStream(overrides: Partial<Stream> = {}): Stream {
  return {
    id: "stream-root",
    sessionId: "sess-1",
    role: "root",
    title: "Verify draft persistence",
    harness: "codex",
    status: "completed",
    startedAt: "2026-12-06T00:00:00Z",
    ...overrides,
  };
}

export function createTestStores(
  apiOverrides: Partial<ZavodApi> = {},
  options: { firstSendStorage?: FirstSendStorage | null } = {},
): AppStores {
  let currentStores: AppStores | null = null;
  const defaultListNodes = vi.fn<ZavodApi["listNodes"]>(async () => ({
    localNodeId: currentStores?.shell.localNodeId ?? "node-local",
    nodes: currentStores
      ? JSON.parse(JSON.stringify(Object.values(currentStores.shell.nodes)))
      : [],
  }));
  const api = createMockApi({
    listNodes: defaultListNodes,
    ...apiOverrides,
  });
  const stores = createAppStores({
    api,
    preferencesStorage: createMemoryStorage(),
    firstSendStorage:
      "firstSendStorage" in options
        ? options.firstSendStorage
        : createMemoryStorage(),
  });
  currentStores = stores;
  stores.ws.status = "connected";
  stores.shell.localNodeId = "node-local";
  stores.shell.nodes = {
    "node-local": {
      nodeId: "node-local",
      name: "work-mac",
      role: "local",
      state: "online",
      nodeEpoch: "epoch-1",
      supportsCommandIntake: true,
      supportsFirstSendRecovery: true,
      supportsGuardedDelivery: true,
      supportsGuardedResume: true,
      capabilities: [
        {
          harness: "codex",
          models: [
            {
              id: "gpt-5.4",
              displayName: "GPT-5.4",
              thinkingLevels: ["low", "medium", "high"],
            },
          ],
          supportsThinking: true,
          supportsSteer: true,
          supportsNativeResume: false,
          supportsSubagents: true,
          dialogAnswerMode: "protocol_acked",
          permissionModes: ["workspace-write", "full-access"],
          permissionModeKinds: {
            "workspace-write": "workspace_on_request",
            "full-access": "unrestricted",
          },
        },
      ],
    },
  };
  stores.shell.sessionsByNode = {
    "node-local": [
      {
        id: "sess-1",
        nodeId: "node-local",
        title: "Verify draft persistence",
        harness: "codex",
        status: "idle",
        hasUncertain: false,
        pendingDialogsCount: 0,
        queuedCount: 0,
        queuePaused: false,
        createdAt: "2026-12-06T00:00:00Z",
        updatedAt: "2026-12-06T00:00:00Z",
      },
    ],
  };
  stores.shell.nodeSummarySynced = { "node-local": true };
  return stores;
}

export function activateSession(
  stores: AppStores,
  events: StreamEvent[] = [],
  sessionOverrides: Partial<Session> = {},
): void {
  const sessionId = sessionOverrides.id ?? "sess-1";
  stores.session.activeNodeId = "node-local";
  stores.session.activeSessionId = sessionId;
  stores.session.session = makeSession(sessionOverrides);
  stores.session.streams = [makeRootStream({ sessionId })];
  stores.session.events = events;
  stores.session.snapshotAddressKey = sessionAddressKey("node-local", sessionId);
  stores.session.snapshotRevision = 1;
}

export async function flushAll(): Promise<void> {
  flushSync();
  await Promise.resolve();
  await new Promise((resolve) => setTimeout(resolve, 0));
  flushSync();
}

export function findTextareaByLabel(
  root: ParentNode,
  labelText: string,
): HTMLTextAreaElement {
  const label = Array.from(root.querySelectorAll<HTMLLabelElement>("label[for]")).find(
    (el) => el.textContent?.trim() === labelText,
  );
  const control = label?.control;
  if (!(control instanceof HTMLTextAreaElement)) {
    throw new Error(`Expected textarea for label "${labelText}"`);
  }
  return control;
}
