import type { NodeInfo } from "../../gen/client.js";
import type { PeersListResponse } from "../../lib/api.js";

export function createReactiveNodesState(initial: readonly NodeInfo[] = []) {
  let nodes = $state<readonly NodeInfo[]>(initial);
  return {
    get nodes() {
      return nodes;
    },
    set nodes(next: readonly NodeInfo[]) {
      nodes = next;
    },
  };
}

export function createReactivePeersDataState(initial: PeersListResponse | null = null) {
  let peersData = $state<PeersListResponse | null>(initial);
  return {
    get peersData() {
      return peersData;
    },
    set peersData(next: PeersListResponse | null) {
      peersData = next;
    },
  };
}
