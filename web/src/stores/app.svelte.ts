import { createZavodApi, type ZavodApi } from "../lib/api.js";
import { ArchiveStore } from "./archive.svelte.js";
import { ComposerStore } from "./composer.svelte.js";
import { InspectorStore } from "./inspector.svelte.js";
import { ReadingStateStore } from "./readingState.svelte.js";
import { SessionStore } from "./session.svelte.js";
import { ShellStore } from "./shell.svelte.js";
import { WSStore, type WSStoreOptions } from "./ws.svelte.js";

export interface AppStores {
  api: ZavodApi;
  ws: WSStore;
  shell: ShellStore;
  session: SessionStore;
  composer: ComposerStore;
  inspector: InspectorStore;
  archive: ArchiveStore;
  readingState: ReadingStateStore;
  start(): void;
  destroy(): void;
}

export function createAppStores(options?: {
  api?: ZavodApi;
  wsOptions?: WSStoreOptions;
}): AppStores {
  const api = options?.api ?? createZavodApi();
  const ws = new WSStore(options?.wsOptions);
  const readingState = new ReadingStateStore();
  const session = new SessionStore(ws, api, undefined, (nodeId, sessionId) => {
    clearRemovedSessions(nodeId, [sessionId]);
  });
  const composer = new ComposerStore(api);
  const inspector = new InspectorStore(session, api);
  function clearRemovedSessions(
    nodeId: string,
    removedIds: readonly string[],
  ): void {
    if (removedIds.length === 0) return;
    readingState.clearSessions(nodeId, removedIds);
    inspector.clearSessions(nodeId, removedIds);
  }
  const shell = new ShellStore(ws, api, clearRemovedSessions);
  const archive = new ArchiveStore(api, shell, ws);

  const offFrame = ws.onFrame((frame) => {
    shell.handleFrame(frame);
    session.handleFrame(frame);
  });

  const offConnect = ws.onConnect(() => {
    shell.handleConnectionOpen();
    void shell.loadNodes();
    shell.subscribe();
    if (session.activeNodeId && session.activeSessionId) {
      session.resubscribe(false);
    }
  });

  return {
    api,
    ws,
    shell,
    session,
    composer,
    inspector,
    archive,
    readingState,
    start() {
      void shell.loadNodes();
      ws.connect();
    },
    destroy() {
      offFrame();
      offConnect();
      inspector.destroy();
      archive.destroy();
      ws.disconnect();
    },
  };
}
