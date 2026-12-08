import { createZavodApi, type ZavodApi } from "../lib/api.js";
import { CommandIntake } from "../lib/commandIntake.svelte.js";
import type { KeyValueStorage } from "../lib/firstSendRecoveryStorage.js";
import { SessionCommandRecoveryLedger } from "../lib/sessionCommandRecoveryLedger.svelte.js";
import { ArchiveStore } from "./archive.svelte.js";
import { ComposerStore } from "./composer.svelte.js";
import { DialogStore } from "./dialogs.svelte.js";
import { FirstSendStore } from "./firstSend.svelte.js";
import { InspectorStore } from "./inspector.svelte.js";
import {
  PreferencesStore,
  type PreferencesStorage,
} from "./preferences.svelte.js";
import { QueueStore } from "./queue.svelte.js";
import { ReadingStateStore } from "./readingState.svelte.js";
import { SessionStore } from "./session.svelte.js";
import { ShellStore } from "./shell.svelte.js";
import { WSStore, type WSStoreOptions } from "./ws.svelte.js";

export interface AppStores {
  api: ZavodApi;
  ws: WSStore;
  shell: ShellStore;
  session: SessionStore;
  queue: QueueStore;
  dialogs: DialogStore;
  composer: ComposerStore;
  commandRecovery: SessionCommandRecoveryLedger;
  intake: CommandIntake;
  firstSend: FirstSendStore;
  inspector: InspectorStore;
  archive: ArchiveStore;
  readingState: ReadingStateStore;
  preferences: PreferencesStore;
  start(): void;
  destroy(): void;
}

export function createAppStores(options?: {
  api?: ZavodApi;
  wsOptions?: WSStoreOptions;
  firstSendStorage?: KeyValueStorage | null;
  commandRecoveryStorage?: KeyValueStorage | null;
  queuePromoteStorage?: KeyValueStorage | null;
  preferencesStorage?: PreferencesStorage | null;
  legacyRecoveryRestoreOnly?: boolean;
}): AppStores {
  const intake = new CommandIntake(
    (nodeId) => shell.getNode(nodeId),
    (nodeId, sessionId) => {
      if (
        session.activeNodeId === nodeId &&
        session.activeSessionId === sessionId &&
        session.session?.title
      ) {
        return session.session.title;
      }
      return shell.getSessionSummary(nodeId, sessionId)?.title;
    },
    (nodeId) => shell.isNodeCatalogConfirmed(nodeId),
  );
  const api: ZavodApi = options?.api ?? createZavodApi(undefined, "", undefined, intake);
  const ws = new WSStore(options?.wsOptions);
  const readingState = new ReadingStateStore();
  const preferences = new PreferencesStore(
    options && "preferencesStorage" in options
      ? { storage: options.preferencesStorage }
      : undefined,
  );
  const commandRecoveryStorage =
    options && "commandRecoveryStorage" in options
      ? options.commandRecoveryStorage
      : options && "queuePromoteStorage" in options
        ? options.queuePromoteStorage
        : undefined;
  // Legacy full-body recovery stores only restore pre-existing records when
  // CommandIntake is active, unless explicitly overridden by configuration.
  const restoreOnly = options?.legacyRecoveryRestoreOnly ?? intake.configured;
  const commandRecovery = new SessionCommandRecoveryLedger(commandRecoveryStorage, restoreOnly);
  const session: SessionStore = new SessionStore(
    ws,
    api,
    undefined,
    (nodeId, sessionId) => {
      clearRemovedSessions(nodeId, [sessionId], true);
    },
    (nodeId, sessionId) => {
      queue.clearRestartRequired(nodeId, sessionId);
      composer.clearRestartRequired(nodeId, sessionId);
    },
    commandRecovery,
  );
  const getRestartEpoch = (nodeId: string, sessionId: string) =>
    session.getRestartEpoch(nodeId, sessionId);
  const queue = new QueueStore(api, {
    ledger: commandRecovery,
    getRestartEpoch,
  });
  const dialogs = new DialogStore(api, undefined, {
    ledger: commandRecovery,
  });
  const composer = new ComposerStore(api, undefined, {
    ledger: commandRecovery,
    getRestartEpoch,
    onClarificationSettled: (submission, result) => {
      dialogs.recordClarificationResult(submission, result);
    },
  });
  const inspector = new InspectorStore(session, api);
  const shell: ShellStore = new ShellStore(ws, api, (nodeId, removedIds) => {
    clearRemovedSessions(nodeId, removedIds, false);
  });
  const firstSend = new FirstSendStore({
    api,
    getNode: (nodeId) => shell.getNode(nodeId),
    isConnected: () => ws.status === "connected",
    storage: options?.firstSendStorage,
    restoreOnly,
  });
  function clearRemovedSessions(
    nodeId: string,
    removedIds: readonly string[],
    confirmedDeleted: boolean,
  ): void {
    if (removedIds.length === 0) return;
    readingState.clearSessions(nodeId, removedIds);
    inspector.clearSessions(nodeId, removedIds);
    if (confirmedDeleted) {
      // App created the shared command recovery ledger and owns clearing it once;
      // individual stores clear only their local state and cancel late responses.
      commandRecovery.clearSessions(nodeId, removedIds);
      session.clearControlSessions(nodeId, removedIds);
      composer.clearSessions(nodeId, removedIds);
      dialogs.clearSessions(nodeId, removedIds);
      queue.clearSessions(nodeId, removedIds);
      firstSend.clearSessions(nodeId, removedIds);
    } else {
      composer.sessionParams.clearSessions(nodeId, removedIds);
      firstSend.clearCompletedSessions(nodeId, removedIds);
    }
  }
  const archive = new ArchiveStore(api, shell, ws);

  const offFrame = ws.onFrame((frame) => {
    shell.handleFrame(frame);
    session.handleFrame(frame);
  });

  const offConnect = ws.onConnect(() => {
    shell.handleConnectionOpen();
    void shell.loadNodes();
    shell.subscribe();
    intake.refresh();
    if (session.activeNodeId && session.activeSessionId) {
      session.resubscribe(false);
    }
  });

  return {
    api,
    ws,
    shell,
    session,
    queue,
    dialogs,
    composer,
    commandRecovery,
    intake,
    firstSend,
    inspector,
    archive,
    readingState,
    preferences,
    start() {
      intake.start();
      void shell.loadNodes();
      ws.connect();
    },
    destroy() {
      intake.destroy();
      offFrame();
      offConnect();
      inspector.destroy();
      archive.destroy();
      firstSend.destroy();
      ws.disconnect();
    },
  };
}
