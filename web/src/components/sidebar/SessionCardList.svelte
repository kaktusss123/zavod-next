<script lang="ts">
  import type {
    NodeInfo,
    ProjectRef,
    SessionSummary,
    Stream,
  } from "../../gen/client.js";
  import type { SidebarPendingLaunch } from "../../lib/firstSendState.js";
  import { isLocalNode as checkIsLocalNode } from "../../lib/nodeIcons.js";
  import {
    parsePendingLaunchCommandId,
    sessionAddressKey,
  } from "../../lib/sessionList.js";
  import { activeSessionStatusRank } from "../../lib/sidebarListView.js";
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
    pendingLaunches?: readonly SidebarPendingLaunch[];
    showCardPreview?: boolean;
    showCardStatusAge?: boolean;
    snoozeMorningHour?: number;
    snoozeEveningHour?: number;
    isTitleGenerating?: (nodeId: string, sessionId: string) => boolean;
    gapClass?: string;
    showStatusGaps?: boolean;
    onSelect: (nodeId: string, sessionId: string) => void;
    onArchive: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onSnoozed?: (nodeId: string, sessionId: string) => void;
    onRestore: (item: SessionSummary, triggerEl: HTMLElement | null) => void;
    onRetryPendingLaunch?: (createCommandId: string) => void;
    onDismissPendingLaunch?: (createCommandId: string) => void;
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
    pendingLaunches = [],
    showCardPreview = true,
    showCardStatusAge = true,
    snoozeMorningHour,
    snoozeEveningHour,
    isTitleGenerating,
    gapClass = "flex flex-col gap-[0.375rem]",
    showStatusGaps = false,
    onSelect,
    onArchive,
    onSnoozed,
    onRestore,
    onRetryPendingLaunch,
    onDismissPendingLaunch,
  }: Props = $props();

  function findBackgroundLaunchError(
    item: SessionSummary,
  ): SidebarPendingLaunch | undefined {
    if (pendingLaunches.length === 0) return undefined;
    const cmdId = parsePendingLaunchCommandId(item.id);
    return pendingLaunches.find(
      (launch) =>
        launch.source === "background" &&
        launch.phase === "error" &&
        launch.nodeId === item.nodeId &&
        ((cmdId !== null && launch.createCommandId === cmdId) ||
          (launch.sessionId !== null && launch.sessionId === item.id)),
    );
  }

  let listEl: HTMLDivElement | null = $state(null);
  let prevTops: Record<string, number> = Object.create(null);

  const orderSignature = $derived(
    items.map((item) => sessionAddressKey(item.nodeId, item.id)).join("\u0001"),
  );

  $effect.pre(() => {
    void orderSignature;
    const snapshot: Record<string, number> = Object.create(null);
    if (listEl) {
      for (const el of listEl.querySelectorAll<HTMLElement>("[data-session-card-key]")) {
        const key = el.getAttribute("data-session-card-key");
        if (key) snapshot[key] = el.getBoundingClientRect().top;
      }
    }
    prevTops = snapshot;
  });

  $effect(() => {
    void orderSignature;
    if (!listEl) return;
    if (
      typeof window !== "undefined" &&
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches
    ) {
      return;
    }
    for (const el of listEl.querySelectorAll<HTMLElement>("[data-session-card-key]")) {
      const key = el.getAttribute("data-session-card-key");
      if (!key) continue;
      const oldTop = prevTops[key];
      if (oldTop === undefined) continue;
      const dy = oldTop - el.getBoundingClientRect().top;
      if (Math.abs(dy) >= 1 && typeof el.animate === "function") {
        el.animate(
          [{ transform: `translateY(${dy}px)` }, { transform: "none" }],
          { duration: 340, easing: "cubic-bezier(0.22, 1, 0.36, 1)" },
        );
      }
    }
  });
</script>

<div bind:this={listEl} class={gapClass}>
  {#each items as item, idx (sessionAddressKey(item.nodeId, item.id))}
    {@const active =
      activeNodeId === item.nodeId && activeSessionId === item.id}
    {@const hasGroupGap =
      showStatusGaps &&
      idx > 0 &&
      activeSessionStatusRank(items[idx - 1]) !== activeSessionStatusRank(item)}
    {@const bgError = findBackgroundLaunchError(item)}
    <SessionCard
      {item}
      node={nodesById[item.nodeId]}
      isLocalNode={localNodeId
        ? item.nodeId === localNodeId
        : checkIsLocalNode(nodesById[item.nodeId], localNodeId)}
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
      titleGenerating={isTitleGenerating
        ? isTitleGenerating(item.nodeId, item.id)
        : Boolean(item.titleGenerating)}
      error={archive.getError(item.nodeId, item.id)}
      pendingLaunchError={bgError?.error ?? null}
      pendingLaunchCommandId={bgError?.createCommandId ?? null}
      pendingLaunchCanRetry={bgError?.canRetry ?? false}
      {snooze}
      {onSnoozed}
      {showCardPreview}
      {showCardStatusAge}
      {snoozeMorningHour}
      {snoozeEveningHour}
      statusGroupGap={hasGroupGap}
      {onSelect}
      {onArchive}
      {onRestore}
      onDismissError={(nodeId, sessionId) =>
        archive.clearError(nodeId, sessionId)}
      {onRetryPendingLaunch}
      {onDismissPendingLaunch}
    />
  {/each}
</div>
