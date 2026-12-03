<script lang="ts">
  import {
    AlertTriangle,
    ListOrdered,
    MessageSquareWarning,
    Network,
    PanelLeftClose,
    Pause,
    Plus,
    Search,
    Server,
    Wifi,
    WifiOff,
  } from "lucide-svelte";
  import type { Schemas, SessionSummary } from "../../gen/client.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import type { WSStore } from "../../stores/ws.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import StatusBadge from "../ui/StatusBadge.svelte";

  type StatusFilter = "all" | Schemas["SessionStatus"] | "uncertain";

  interface Props {
    ws: WSStore;
    shell: ShellStore;
    session: SessionStore;
    onOpenCreate: () => void;
    onOpenPeers?: () => void;
    onSelectSession: (nodeId: string, sessionId: string) => void;
    onCollapse?: () => void;
  }

  let {
    ws,
    shell,
    session,
    onOpenCreate,
    onOpenPeers,
    onSelectSession,
    onCollapse,
  }: Props = $props();

  let searchQuery = $state("");
  let statusFilter = $state<StatusFilter>("all");
  let selectedNodeFilter = $state<string>("all");

  const filterOptions: { value: StatusFilter; label: string }[] = [
    { value: "all", label: "All" },
    { value: "running", label: "Running" },
    { value: "waiting_input", label: "Waiting" },
    { value: "interrupted", label: "Interrupted" },
    { value: "error", label: "Error" },
    { value: "uncertain", label: "Uncertain" },
  ];

  function matchesFilter(item: SessionSummary): boolean {
    if (statusFilter === "uncertain") {
      if (!item.hasUncertain) return false;
    } else if (statusFilter !== "all" && item.status !== statusFilter) {
      return false;
    }
    const q = searchQuery.trim().toLowerCase();
    if (!q) return true;
    return (
      item.title.toLowerCase().includes(q) ||
      item.harness.toLowerCase().includes(q) ||
      item.id.toLowerCase().includes(q)
    );
  }

  let visibleNodes = $derived(
    selectedNodeFilter === "all"
      ? shell.nodeList
      : shell.nodeList.filter((n) => n.nodeId === selectedNodeFilter),
  );

  function shortEpoch(epoch?: string): string {
    if (!epoch) return "—";
    return epoch.length > 8 ? epoch.slice(0, 8) : epoch;
  }
</script>

<aside class="flex h-full w-64 shrink-0 flex-col border-r border-border-subtle bg-bg-panel xl:w-72">
  <!-- Brand + Connection + New Session -->
  <div class="flex items-center justify-between gap-1.5 border-b border-border-subtle px-3 py-2.5">
    <div class="flex min-w-0 items-center gap-2">
      <span class="font-mono text-xs font-semibold tracking-wider text-text-primary">
        ZAVOD
      </span>
      <span
        title="WebSocket: {ws.status}"
        class="inline-flex items-center gap-1 rounded-full px-1.5 py-0.5 text-[10px] font-medium {ws.status === 'connected'
          ? 'bg-status-online-soft text-status-online'
          : ws.status === 'reconnecting' || ws.status === 'connecting'
            ? 'bg-status-warning-soft text-status-warning'
            : 'bg-status-danger-soft text-status-danger'}"
      >
        {#if ws.status === "connected"}
          <Wifi class="h-2.5 w-2.5" />
          live
        {:else if ws.status === "reconnecting" || ws.status === "connecting"}
          <Wifi class="h-2.5 w-2.5 animate-pulse" />
          sync
        {:else}
          <WifiOff class="h-2.5 w-2.5" />
          down
        {/if}
      </span>
    </div>

    <div class="flex shrink-0 items-center gap-1">
      {#if onOpenPeers}
        <Button
          variant="ghost"
          size="xs"
          class="w-6 px-0!"
          onclick={onOpenPeers}
          title="Nodes & Peers"
          aria-label="Nodes & Peers"
        >
          <Network class="h-3.5 w-3.5" />
        </Button>
      {/if}
      <Button variant="primary" size="xs" onclick={onOpenCreate} title="Create new session">
        <Plus class="h-3.5 w-3.5" />
        New
      </Button>
      {#if onCollapse}
        <Button
          variant="ghost"
          size="xs"
          class="w-6 px-0!"
          onclick={onCollapse}
          title="Collapse sidebar"
          aria-label="Collapse sidebar"
        >
          <PanelLeftClose class="h-3.5 w-3.5" />
        </Button>
      {/if}
    </div>
  </div>

  <!-- Search & Filters -->
  <div class="space-y-2 border-b border-border-subtle px-3 py-2.5">
    <div class="relative">
      <Search class="pointer-events-none absolute top-1/2 left-2.5 h-3.5 w-3.5 -translate-y-1/2 text-text-muted" />
      <input
        type="text"
        bind:value={searchQuery}
        placeholder="Filter sessions..."
        aria-label="Filter sessions"
        class="w-full rounded-md border border-border-default bg-bg-surface py-1.5 pr-2.5 pl-8 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
      />
    </div>

    <div class="grid grid-cols-3 gap-1">
      {#each filterOptions as opt (opt.value)}
        <button
          type="button"
          onclick={() => (statusFilter = opt.value)}
          class="truncate rounded px-1.5 py-1 text-center text-[11px] leading-none transition-colors cursor-pointer {statusFilter === opt.value
            ? 'bg-bg-active text-text-primary font-medium'
            : 'bg-bg-surface/50 text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
        >
          {opt.label}
        </button>
      {/each}
    </div>

    {#if shell.nodeList.length > 1}
      <div class="flex items-center gap-1 overflow-x-auto pt-0.5">
        <button
          type="button"
          onclick={() => (selectedNodeFilter = "all")}
          class="rounded border px-1.5 py-0.5 text-[10px] whitespace-nowrap cursor-pointer {selectedNodeFilter === 'all'
            ? 'border-accent/40 bg-accent-soft text-accent'
            : 'border-border-subtle bg-bg-surface text-text-muted hover:text-text-secondary'}"
        >
          All nodes ({shell.nodeList.length})
        </button>
        {#each shell.nodeList as node (node.nodeId)}
          <button
            type="button"
            onclick={() => (selectedNodeFilter = node.nodeId)}
            class="inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[10px] whitespace-nowrap cursor-pointer {selectedNodeFilter === node.nodeId
              ? 'border-accent/40 bg-accent-soft text-accent'
              : 'border-border-subtle bg-bg-surface text-text-muted hover:text-text-secondary'}"
          >
            <span
              class="h-1.5 w-1.5 rounded-full {node.state === 'online'
                ? 'bg-status-online'
                : 'bg-status-danger'}"
            ></span>
            {node.name}
          </button>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Nodes & Sessions Tree -->
  <div class="flex-1 overflow-y-auto px-2 py-2">
    {#if shell.error}
      <div class="mx-1 mb-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-2.5 py-2 text-[11px] text-status-danger">
        {shell.error}
      </div>
    {/if}

    {#if visibleNodes.length === 0}
      <div class="px-3 py-8 text-center text-xs text-text-muted">
        {shell.loadingNodes ? "Loading nodes..." : "No nodes discovered yet."}
      </div>
    {:else}
      <div class="space-y-4">
        {#each visibleNodes as node (node.nodeId)}
          {@const rawSessions = shell.sessionsByNode[node.nodeId] ?? []}
          {@const filtered = rawSessions.filter(matchesFilter)}
          {@const cursor = shell.shellCursor[node.nodeId]}
          <div>
            <div class="flex items-center justify-between gap-2 px-1.5 pb-1.5">
              <div class="flex min-w-0 items-center gap-1.5">
                <Server class="h-3.5 w-3.5 shrink-0 text-text-muted" />
                <span class="truncate text-xs font-medium text-text-secondary">
                  {node.name}
                </span>
                <span
                  class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                    ? 'bg-status-online'
                    : 'bg-status-danger'}"
                  title={node.state}
                ></span>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                {#if node.state === "offline"}
                  <Badge tone="danger">offline</Badge>
                {:else}
                  <Badge
                    tone="neutral"
                    mono
                    title="nodeEpoch: {node.nodeEpoch ?? cursor?.nodeEpoch ?? '—'} · seq: {cursor?.seq ?? 0}"
                  >
                    {shortEpoch(node.nodeEpoch ?? cursor?.nodeEpoch)}
                  </Badge>
                {/if}
              </div>
            </div>

            {#if filtered.length === 0}
              <div class="px-2 py-2 text-[11px] text-text-faint">
                {rawSessions.length === 0 ? "No sessions on this node" : "No matching sessions"}
              </div>
            {:else}
              <div class="space-y-1">
                {#each filtered as item (item.id)}
                  {@const active =
                    session.activeNodeId === node.nodeId &&
                    session.activeSessionId === item.id}
                  <button
                    type="button"
                    onclick={() => onSelectSession(node.nodeId, item.id)}
                    class="w-full rounded-md border px-2.5 py-2 text-left transition-colors cursor-pointer {active
                      ? 'border-border-strong bg-bg-active'
                      : 'border-transparent bg-transparent hover:border-border-subtle hover:bg-bg-hover'}"
                  >
                    <div class="flex items-start justify-between gap-2">
                      <span class="line-clamp-1 text-xs font-medium text-text-primary">
                        {item.title || item.id}
                      </span>
                      <StatusBadge status={item.status} compact />
                    </div>

                    <div class="mt-1.5 flex flex-wrap items-center gap-1.5">
                      <Badge tone="neutral" mono>{item.harness}</Badge>
                      <StatusBadge status={item.status} />

                      {#if item.hasUncertain}
                        <Badge tone="uncertain" title="Uncertain delivery state">
                          <AlertTriangle class="h-2.5 w-2.5" />
                          uncertain
                        </Badge>
                      {/if}

                      {#if item.pendingDialogsCount > 0}
                        <Badge tone="waiting" title="{item.pendingDialogsCount} pending dialog(s)">
                          <MessageSquareWarning class="h-2.5 w-2.5" />
                          {item.pendingDialogsCount}
                        </Badge>
                      {/if}

                      {#if item.queuedCount > 0}
                        <Badge
                          tone={item.queuePaused ? "warning" : "neutral"}
                          title="{item.queuedCount} queued message(s){item.queuePaused ? ' (paused)' : ''}"
                        >
                          {#if item.queuePaused}
                            <Pause class="h-2.5 w-2.5" />
                          {:else}
                            <ListOrdered class="h-2.5 w-2.5" />
                          {/if}
                          {item.queuedCount}
                        </Badge>
                      {/if}
                    </div>
                  </button>
                {/each}
              </div>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
  </div>
</aside>
