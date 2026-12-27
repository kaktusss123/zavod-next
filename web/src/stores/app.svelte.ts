import { createZavodApi, type ZavodApi } from "../lib/api.js";
import { CommandIntake } from "../lib/commandIntake.svelte.js";
import { optimizeImageWithPreset } from "../lib/imageOptimize.js";
import { KnownProjectsCatalog } from "../lib/knownProjectsCatalog.svelte.js";
import { ArchiveStore } from "./archive.svelte.js";
import { ComposerStore } from "./composer.svelte.js";
import { DialogStore } from "./dialogs.svelte.js";
import { FirstSendStore, type FirstSendStorage } from "./firstSend.svelte.js";
import { InspectorStore } from "./inspector.svelte.js";
import { PreferencesStore, type PreferencesStorage } from "./preferences.svelte.js";
import { ProjectClonesStore } from "./projectClones.svelte.js";
import { QueueStore } from "./queue.svelte.js";
import { QuotasStore, type QuotasStoreOptions } from "./quotas.svelte.js";
import { ReadingStateStore } from "./readingState.svelte.js";
import { SessionStore } from "./session.svelte.js";
import { ShellStore } from "./shell.svelte.js";
import { SnoozeStore } from "./snooze.svelte.js";
import { UpdatesStore, type UpdatesStoreOptions } from "./updates.svelte.js";
import { WSStore, type WSStoreOptions } from "./ws.svelte.js";

export interface AppStores {
  api: ZavodApi;
  ws: WSStore;
  shell: ShellStore;
  session: SessionStore;
  subagentSession: SessionStore;
  queue: QueueStore;
  dialogs: DialogStore;
  composer: ComposerStore;
  intake: CommandIntake;
  firstSend: FirstSendStore;
  projectCatalog: KnownProjectsCatalog;
  projectClones: ProjectClonesStore;
  inspector: InspectorStore;
  archive: ArchiveStore;
  snooze: SnoozeStore;
  readingState: ReadingStateStore;
  preferences: PreferencesStore;
  updates: UpdatesStore;
  quotas: QuotasStore;
  start(): void;
  destroy(): void;
}

export function createAppStores(options?: {
  api?: ZavodApi;
  wsOptions?: WSStoreOptions;
  preferencesStorage?: PreferencesStorage | null;
  firstSendStorage?: FirstSendStorage | null;
  updatesOptions?: UpdatesStoreOptions;
  quotasOptions?: QuotasStoreOptions;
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
  );
  const subagentSession: SessionStore = new SessionStore(
    ws,
    api,
    undefined,
    (nodeId, sessionId) => {
      dialogs.clearSessions(nodeId, [sessionId]);
    },
  );
  const getRestartEpoch = (nodeId: string, sessionId: string) =>
    session.getRestartEpoch(nodeId, sessionId);
  const queue = new QueueStore(api, {
    getRestartEpoch,
    onActivityAccepted: (nodeId, sessionId) => {
      snooze.wakeOnAcceptedActivity(nodeId, sessionId);
    },
  });
  const dialogs = new DialogStore(api, undefined, {
    onResponseAccepted: (nodeId, sessionId) => {
      snooze.wakeOnAcceptedActivity(nodeId, sessionId);
    },
  });
  const optimizeImage = (file: File): Promise<File> =>
    optimizeImageWithPreset(file, preferences.imageOptimizePreset);
  const composer = new ComposerStore(api, undefined, {
    getRestartEpoch,
    canRepeatCommand: (nodeId, commandId) => intake.canRepeatCommand(nodeId, commandId),
    optimizeImage,
    onClarificationSettled: (submission, result) => {
      dialogs.recordClarificationResult(submission, result);
    },
    onInputAccepted: (nodeId, sessionId) => {
      snooze.wakeOnAcceptedActivity(nodeId, sessionId);
    },
  });
  const shell: ShellStore = new ShellStore(
    ws,
    api,
    (nodeId, removedIds) => {
      clearRemovedSessions(nodeId, removedIds, false);
    },
    () => {
      reconcileServerSnoozesFromShell();
      projectCatalog.reconcileNodeCapabilities(Object.keys(shell.nodes));
      updates.syncNodes(shell.nodeList, shell.localNodeId);
      void updates.ensureLoaded(shell.nodeList);
      quotas.syncNodes(shell.nodeList);
      void quotas.ensureLoaded(shell.nodeList);
    },
  );
  const updates = new UpdatesStore(api, {
    getLocalNodeId: () => shell.localNodeId,
    ...options?.updatesOptions,
  });
  const quotas = new QuotasStore(api, options?.quotasOptions);
  const projectClones = new ProjectClonesStore(api, {
    getNode: (nodeId) => shell.getNode(nodeId),
    onProjectCloned: (nodeId, project) => {
      projectCatalog.promoteRecent(nodeId, [project.path], {
        [project.path]: project.kind,
      });
    },
    onAutoAttach: async (intent, project) => {
      if (intent.mode === "draft") {
        if (
          session.activeSessionId !== null ||
          firstSend.isLaunchLocked ||
          firstSend.draft.nodeId !== intent.nodeId
        ) {
          return false;
        }
        if (!firstSend.draft.projectPaths.includes(project.path)) {
          firstSend.setProjectPaths([...firstSend.draft.projectPaths, project.path]);
        }
        return true;
      }
      if (
        session.activeNodeId !== intent.nodeId ||
        session.activeSessionId !== intent.sessionId
      ) {
        return false;
      }
      if (session.projects.some((p) => p.canonicalPath === project.path)) {
        return true;
      }
      return inspector.attachProjectPath(intent.nodeId, intent.sessionId, project.path);
    },
  });
  const projectCatalog = new KnownProjectsCatalog(
    api,
    (nodeId) => shell.getNode(nodeId),
    (nodeId) => shell.isNodeAwaitingCatalog(nodeId),
    projectClones,
  );
  const inspector = new InspectorStore(session, api, {
    onProjectAttached: (nodeId, canonicalPath, kind) => {
      projectCatalog.promoteRecent(nodeId, [canonicalPath], { [canonicalPath]: kind });
    },
  });
  const firstSend = new FirstSendStore({
    api,
    getNode: (nodeId) => shell.getNode(nodeId),
    isConnected: () => ws.status === "connected",
    getPreferredPermissionModes: () => preferences.harnessDefaultModes,
    getNewSessionDefaults: (nodeId) => shell.getNode(nodeId)?.newSessionDefaults,
    optimizeImage,
    onSyncReposChanged: (nodeId, mode, enabled) => {
      if (
        preferences.serverSyncLoaded &&
        preferences.serverSyncNodeId === nodeId &&
        !preferences.serverSyncConflict
      ) {
        const nextWs = {
          ...(preferences.workspace ?? {}),
          ...(mode === "worktree"
            ? { syncReposWorktree: enabled }
            : { syncReposCheckout: enabled }),
        };
        void preferences.setWorkspace(nextWs).then((res) => {
          if (res.ok) void shell.loadNodes();
        });
      }
    },
    ...(options && "firstSendStorage" in options
      ? { storage: options.firstSendStorage }
      : {}),
    knownProjects: projectCatalog,
    lookupReceipt: (address) => intake.lookup(address),
    getRoute: (nodeId) => intake.routeFor(nodeId),
  });
  const snooze = new SnoozeStore({
    supportsServerSnooze: (nodeId) => {
      const node = shell.nodes[nodeId];
      if (node?.supportsServerSnooze === true) return true;
      if (shell.isNodeAwaitingCatalog(nodeId)) return undefined;
      return Boolean(node?.supportsServerSnooze);
    },
    persistSnooze: async (nodeId, sessionId, patch) => {
      const res = await api.patchSession(nodeId, sessionId, { snooze: patch });
      return { seq: res.seq, nodeEpoch: res.nodeEpoch };
    },
  });
  function reconcileServerSnoozesFromShell(): void {
    for (const [nodeId, node] of Object.entries(shell.nodes)) {
      if (node.supportsServerSnooze === true) {
        const cursor = shell.shellCursor[nodeId];
        if (cursor) {
          snooze.syncNodeSnapshot(
            nodeId,
            cursor.nodeEpoch,
            cursor.seq,
            shell.sessionsByNode[nodeId] ?? [],
          );
        }
      } else if (!shell.isNodeAwaitingCatalog(nodeId)) {
        snooze.dropDeferredMutationsForLegacyNode(nodeId);
      }
    }
  }
  function clearRemovedSessions(
    nodeId: string,
    removedIds: readonly string[],
    confirmedDeleted: boolean,
  ): void {
    if (removedIds.length === 0) return;
    readingState.clearSessions(nodeId, removedIds);
    inspector.clearSessions(nodeId, removedIds);
    if (confirmedDeleted) {
      session.clearControlSessions(nodeId, removedIds);
      composer.clearSessions(nodeId, removedIds);
      dialogs.clearSessions(nodeId, removedIds);
      queue.clearSessions(nodeId, removedIds);
      firstSend.clearSessions(nodeId, removedIds);
      snooze.clearForNodeSessions(nodeId, removedIds);
    } else {
      composer.sessionParams.clearSessions(nodeId, removedIds);
    }
  }
  const archive = new ArchiveStore(api, shell, ws);

  const offFrame = ws.onFrame((frame) => {
    if (frame.type === "node.update") {
      updates.handleFrame(frame);
      return;
    }
    if (frame.type === "node.project_clones") {
      projectClones.handleFrame(frame);
      return;
    }
    const settledHarnesses: string[] = [];
    if (frame.type === "shell.delta") {
      for (const upsert of frame.upserts) {
        const prev = shell.getSessionSummary(frame.nodeId, upsert.id);
        if (prev?.status === "running" && upsert.status !== "running") {
          settledHarnesses.push(upsert.harness);
        }
      }
    }
    shell.handleFrame(frame);
    if (frame.type === "shell.snapshot") {
      snooze.syncNodeSnapshot(frame.nodeId, frame.nodeEpoch, frame.seq, frame.items);
    } else if (frame.type === "shell.delta") {
      if (shell.isNodeSummarySynced(frame.nodeId)) {
        snooze.syncNodeDelta(
          frame.nodeId,
          frame.nodeEpoch,
          frame.seq,
          frame.upserts,
          frame.removedIds,
        );
      }
      for (const harness of settledHarnesses) {
        quotas.notifyTurnSettled(frame.nodeId, harness, shell.getNode(frame.nodeId));
      }
    }
    session.handleFrame(frame);
    subagentSession.handleFrame(frame);
    if (frame.type === "session.events") {
      const hasTerminalTurn = frame.events.some(
        (ev) =>
          ev.payload.kind === "turn" &&
          (ev.payload.status === "completed" ||
            ev.payload.status === "interrupted" ||
            ev.payload.status === "failed" ||
            ev.payload.status === "uncertain"),
      );
      if (hasTerminalTurn) {
        const harness =
          session.session?.id === frame.sessionId
            ? session.session.harness
            : subagentSession.session?.id === frame.sessionId
              ? subagentSession.session.harness
              : shell.getSessionSummary(frame.nodeId, frame.sessionId)?.harness;
        quotas.notifyTurnSettled(frame.nodeId, harness, shell.getNode(frame.nodeId));
      }
    }
  });

  const offConnect = ws.onConnect(() => {
    shell.handleConnectionOpen();
    session.handleConnectionOpen();
    subagentSession.handleConnectionOpen();
    void shell.loadNodes();
    shell.subscribe();
    intake.refresh();
    if (session.activeNodeId && session.activeSessionId) {
      session.resubscribe(false);
    }
    if (subagentSession.activeNodeId && subagentSession.activeSessionId) {
      subagentSession.resubscribe(false);
    }
  });

  return {
    api,
    ws,
    shell,
    session,
    subagentSession,
    queue,
    dialogs,
    composer,
    intake,
    firstSend,
    projectCatalog,
    projectClones,
    inspector,
    archive,
    snooze,
    readingState,
    preferences,
    updates,
    quotas,
    start() {
      intake.start();
      void updates.captureBootedCommitFromHealth();
      void shell.loadNodes();
      ws.connect();
    },
    destroy() {
      intake.destroy();
      offFrame();
      offConnect();
      shell.destroy();
      subagentSession.close();
      inspector.destroy();
      archive.destroy();
      snooze.destroy();
      firstSend.destroy();
      projectClones.destroy();
      preferences.destroy();
      updates.destroy();
      quotas.destroy();
      ws.disconnect();
    },
  };
}
