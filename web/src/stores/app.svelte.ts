import { createZavodApi, type ZavodApi } from "../lib/api.js";
import { ComposerStore } from "./composer.svelte.js";
import { SessionStore } from "./session.svelte.js";
import { ShellStore } from "./shell.svelte.js";
import { WSStore, type WSStoreOptions } from "./ws.svelte.js";

export interface AppStores {
  api: ZavodApi;
  ws: WSStore;
  shell: ShellStore;
  session: SessionStore;
  composer: ComposerStore;
  start(): void;
  destroy(): void;
}

export function createAppStores(options?: {
  api?: ZavodApi;
  wsOptions?: WSStoreOptions;
}): AppStores {
  const api = options?.api ?? createZavodApi();
  const ws = new WSStore(options?.wsOptions);
  const shell = new ShellStore(ws, api);
  const session = new SessionStore(ws, api);
  const composer = new ComposerStore(api);

  const offFrame = ws.onFrame((frame) => {
    const removedIds = shell.handleFrame(frame);
    if (removedIds?.length) {
      session.handleShellRemovals(frame.nodeId, removedIds);
    }
    session.handleFrame(frame);
  });

  const offConnect = ws.onConnect(() => {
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
    start() {
      void shell.loadNodes();
      ws.connect();
    },
    destroy() {
      offFrame();
      offConnect();
      ws.disconnect();
    },
  };
}
