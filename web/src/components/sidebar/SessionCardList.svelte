<script lang="ts">
  import type {
    NodeInfo,
    ProjectRef,
    SessionSummary,
    Stream,
  } from "../../gen/client.js";
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { SnoozeStore } from "../../stores/snooze.svelte.js";
  import SessionCard from "./SessionCard.svelte";

  interface Props {
    items: readonly SessionSummary[];
    nodesById: Readonly<Record<string, NodeInfo>>;
    localNodeId: string | null;
    activeNodeId: string | null;
    activeSessionId: string | null;
    openSessionStreams: readonly Stream[] | null;
    openSessionProjects: readonly ProjectRef[] | null;
    nodeLastSyncedAt: Readonly<Record<string, number>>;
    nodeSummarySynced: Readonly<Record<string, boolean>>;
    nowMs: number;
    wsConnected: boolean;
    isPhone: boolean;
    archive: ArchiveStore;
    snooze?: SnoozeStore;
    gapClass?: string;
    onSelect: (nodeId: string, sessionId: string) => void;
    onArchive: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onRestore: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
  }

  let {
    items,
    nodesById,
    localNodeId,
    activeNodeId,
    activeSessionId,
    openSessionStreams,
    openSessionProjects,
    nodeLastSyncedAt,
    nodeSummarySynced,
    nowMs,
    wsConnected,
    isPhone,
    archive,
    snooze,
    gapClass = "flex flex-col gap-[0.375rem]",
    onSelect,
    onArchive,
    onRestore,
  }: Props = $props();
</script>

<div class={gapClass}>
  {#each items as item (sessionAddressKey(item.nodeId, item.id))}
    {@const active =
      activeNodeId === item.nodeId && activeSessionId === item.id}
    <SessionCard
      {item}
      node={nodesById[item.nodeId]}
      isLocalNode={item.nodeId === localNodeId ||
        nodesById[item.nodeId]?.role === "local"}
      {active}
      {wsConnected}
      summarySynced={Boolean(nodeSummarySynced[item.nodeId])}
      {isPhone}
      openSessionStreams={active ? openSessionStreams : null}
      openSessionProjects={active ? openSessionProjects : null}
      lastSyncedAt={nodeLastSyncedAt[item.nodeId]}
      {nowMs}
      inFlight={archive.isInFlight(item.nodeId, item.id)}
      reconciling={archive.isReconciling(item.nodeId, item.id)}
      error={archive.getError(item.nodeId, item.id)}
      {snooze}
      {onSelect}
      {onArchive}
      {onRestore}
      onDismissError={(nodeId, sessionId) =>
        archive.clearError(nodeId, sessionId)}
    />
  {/each}
</div>
