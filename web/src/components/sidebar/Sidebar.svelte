<script lang="ts">
  import type { Schemas, SessionSummary } from "../../gen/client.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import type { WSStore } from "../../stores/ws.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import StatusBadge from "../ui/StatusBadge.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  type StatusFilter = "all" | Schemas["SessionStatus"] | "uncertain";

  interface Props {
    ws: WSStore;
    shell: ShellStore;
    session: SessionStore;
    isPhone?: boolean;
    onOpenCreate: (triggerEl?: HTMLElement | null) => void;
    onOpenPeers?: (triggerEl?: HTMLElement | null) => void;
    onSelectSession: (nodeId: string, sessionId: string) => void;
    onCollapse?: () => void;
    collapseButtonEl?: HTMLButtonElement | null;
    createButtonEl?: HTMLButtonElement | null;
    peersButtonEl?: HTMLButtonElement | null;
  }

  let {
    ws,
    shell,
    session,
    isPhone = false,
    onOpenCreate,
    onOpenPeers,
    onSelectSession,
    onCollapse,
    collapseButtonEl = $bindable(null),
    createButtonEl = $bindable(null),
    peersButtonEl = $bindable(null),
  }: Props = $props();

  let searchQuery = $state("");
  let statusFilter = $state<StatusFilter>("all");
  let selectedNodeFilter = $state<string>("all");
  let searchInputEl = $state<HTMLInputElement | null>(null);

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

  function focusSearch(): void {
    searchInputEl?.focus();
    searchInputEl?.select();
  }
</script>

<aside
  id="zavod-sidebar"
  aria-label="Sessions sidebar"
  class="flex h-full w-full flex-col bg-bg-panel text-text-primary"
>
  <!-- 50px header matching desktop reference: collapse button at left edge under same pointer -->
  <div
    class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between border-b border-border-subtle {isPhone
      ? 'gap-1 px-1.5'
      : 'gap-1.5 pr-2 pl-[10px]'}"
  >
    <div
      class="flex min-w-0 flex-1 items-center overflow-hidden {isPhone
        ? 'gap-1'
        : 'gap-2'}"
    >
      {#if onCollapse}
        <Tooltip text="Hide sessions sidebar" placement="bottom">
          <button
            bind:this={collapseButtonEl}
            type="button"
            onclick={onCollapse}
            aria-label="Hide sessions sidebar"
            aria-expanded="true"
            aria-controls="zavod-sidebar"
            data-testid="sidebar-collapse-btn"
            class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="panel-left-close" size={16} />
          </button>
        </Tooltip>
      {/if}

      {#if !isPhone}
        <span class="min-w-0 truncate font-mono text-xs font-semibold tracking-[0.14em] text-text-primary">
          ZAVOD
        </span>
      {/if}

      <Tooltip text="WebSocket: {ws.status}" placement="bottom" class="shrink-0">
        <span
          data-testid="ws-status-badge"
          class="inline-flex shrink-0 items-center gap-1 rounded-full px-1.5 py-0.5 text-[10px] font-medium whitespace-nowrap {ws.status === 'connected'
            ? 'bg-status-online-soft text-status-online'
            : ws.status === 'reconnecting' || ws.status === 'connecting'
              ? 'bg-status-warning-soft text-status-warning'
              : 'bg-status-danger-soft text-status-danger'}"
        >
          {#if ws.status === "connected"}
            <Icon name="wifi" size={10} />
            live
          {:else if ws.status === "reconnecting" || ws.status === "connecting"}
            <Icon name="wifi" size={10} class="animate-pulse" />
            sync
          {:else}
            <Icon name="wifi-off" size={10} />
            down
          {/if}
        </span>
      </Tooltip>
    </div>

    <div class="flex shrink-0 items-center {isPhone ? 'gap-0' : 'gap-0.5'}">
      <Tooltip text="Filter sessions" placement="bottom">
        <button
          type="button"
          onclick={focusSearch}
          aria-label="Filter sessions"
          data-testid="sidebar-search-btn"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon name="search" size={15} />
        </button>
      </Tooltip>

      {#if onOpenPeers}
        <Tooltip text="Nodes and peers" placement="bottom">
          <button
            bind:this={peersButtonEl}
            type="button"
            onclick={(e) => onOpenPeers(e.currentTarget)}
            aria-label="Nodes and peers"
            data-testid="sidebar-peers-btn"
            class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="network" size={15} />
          </button>
        </Tooltip>
      {/if}

      <Tooltip text="New task session" placement="bottom">
        <button
          bind:this={createButtonEl}
          type="button"
          onclick={(e) => onOpenCreate(e.currentTarget)}
          aria-label="New task session"
          data-testid="sidebar-new-session-btn"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon name="plus" size={16} />
        </button>
      </Tooltip>
    </div>
  </div>

  <!-- Search & Filters -->
  <div class="space-y-2 border-b border-border-subtle px-3 py-2.5">
    <div class="relative">
      <Icon
        name="search"
        size={14}
        class="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-text-muted"
      />
      <input
        bind:this={searchInputEl}
        type="text"
        bind:value={searchQuery}
        placeholder="Filter sessions..."
        aria-label="Filter sessions"
        class="w-full rounded-md border border-border-default bg-bg-field py-1.5 pr-2.5 pl-8 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
      />
    </div>

    <div class="grid grid-cols-3 gap-1">
      {#each filterOptions as opt (opt.value)}
        <button
          type="button"
          onclick={() => (statusFilter = opt.value)}
          aria-pressed={statusFilter === opt.value}
          class="truncate rounded px-1.5 py-1 text-center text-[11px] leading-none transition-colors cursor-pointer {statusFilter === opt.value
            ? 'bg-bg-active text-text-primary font-medium'
            : 'bg-bg-surface/60 text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
        >
          {opt.label}
        </button>
      {/each}
    </div>

    {#if shell.nodeList.length > 1}
      <div
        data-horizontal-scroll
        data-testid="sidebar-node-filters"
        class="flex items-center gap-1 overflow-x-auto pt-0.5"
      >
        <button
          type="button"
          onclick={() => (selectedNodeFilter = "all")}
          aria-pressed={selectedNodeFilter === "all"}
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
            aria-pressed={selectedNodeFilter === node.nodeId}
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
  <div class="flex-1 overflow-y-auto overflow-x-hidden px-2 py-2">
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
                <Icon name="server" size={14} class="text-text-muted" />
                <span class="truncate text-xs font-medium text-text-secondary">
                  {node.name}
                </span>
                <span
                  aria-label="Node status: {node.state}"
                  class="h-1.5 w-1.5 shrink-0 rounded-full {node.state === 'online'
                    ? 'bg-status-online'
                    : 'bg-status-danger'}"
                ></span>
              </div>

              <div class="flex shrink-0 items-center gap-1">
                {#if node.state === "offline"}
                  <Badge tone="danger">offline</Badge>
                {:else}
                  <Tooltip
                    text="nodeEpoch: {node.nodeEpoch ?? cursor?.nodeEpoch ?? '—'}"
                    detail="seq: {cursor?.seq ?? 0}"
                    placement="bottom"
                  >
                    <Badge tone="neutral" mono>
                      {shortEpoch(node.nodeEpoch ?? cursor?.nodeEpoch)}
                    </Badge>
                  </Tooltip>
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
                    aria-current={active ? "true" : undefined}
                    class="w-full rounded-lg border px-2.5 py-2 text-left transition-colors cursor-pointer {active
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
                        <Badge tone="uncertain">
                          <Icon name="triangle-alert" size={10} />
                          uncertain
                        </Badge>
                      {/if}

                      {#if item.pendingDialogsCount > 0}
                        <Badge tone="waiting">
                          <Icon name="circle-alert" size={10} />
                          {item.pendingDialogsCount}
                        </Badge>
                      {/if}

                      {#if item.queuedCount > 0}
                        <Badge tone={item.queuePaused ? "warning" : "neutral"}>
                          <Icon name={item.queuePaused ? "pause" : "list"} size={10} />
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
