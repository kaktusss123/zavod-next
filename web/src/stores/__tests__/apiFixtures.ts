import type { WSClientFrame } from "../../gen/client.js";
import type { ZavodApi } from "../../lib/api.js";

export function createMockApi(overrides: Partial<ZavodApi> = {}): ZavodApi {
  const unimplemented = async () => {
    throw new Error("Unexpected API call");
  };
  return {
    listNodes: unimplemented,
    listKnownProjects: unimplemented,
    getSessionUpload: unimplemented,
    putSessionUpload: unimplemented,
    createSession: unimplemented,
    patchSession: unimplemented,
    deleteSession: unimplemented,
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
    inspectWorkspace: unimplemented,
    getLocalDiff: unimplemented,
    readSessionFile: unimplemented,
    listPeers: unimplemented,
    createPeerInvite: unimplemented,
    connectPeer: unimplemented,
    removePeer: unimplemented,
    ...overrides,
  };
}

export function createFakeTransport() {
  const sent: WSClientFrame[] = [];
  return {
    sent,
    send(frame: WSClientFrame): boolean {
      sent.push(frame);
      return true;
    },
  };
}
