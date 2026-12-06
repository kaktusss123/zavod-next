<script lang="ts">
  import type {
    Capabilities,
    NodeInfo,
    Session,
    SessionSummary,
  } from "../../gen/client.js";
  import type { SidebarSignalSummary } from "../../lib/sessionList.js";
  import type { ArchiveStore } from "../../stores/archive.svelte.js";
  import type { LayoutStore } from "../../stores/layout.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import SessionHeader from "../feed/SessionHeader.svelte";
  import Icon from "./Icon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    layout: LayoutStore;
    session: Session | null;
    sessionStore: SessionStore;
    archive: ArchiveStore;
    summary?: SessionSummary;
    signals: SidebarSignalSummary;
    wsConnected: boolean;
    summarySynced: boolean;
    openGeneration: number;
    node?: NodeInfo;
    writeEnabled: boolean;
    capabilities?: Capabilities;
    hasActiveSession: boolean;
    onToggleLeft: () => void;
    onToggleRight: () => void;
    leftToggleEl?: HTMLButtonElement | null;
    rightToggleEl?: HTMLButtonElement | null;
  }

  let {
    layout,
    session,
    sessionStore,
    archive,
    summary,
    signals,
    wsConnected,
    summarySynced,
    openGeneration,
    node,
    writeEnabled,
    capabilities,
    hasActiveSession,
    onToggleLeft,
    onToggleRight,
    leftToggleEl = $bindable(null),
    rightToggleEl = $bindable(null),
  }: Props = $props();

  const hasOfflineSignal = $derived(
    signals.wsDisconnected || signals.offlineNodeCount > 0,
  );

  const leftToggleDetail = $derived.by(() => {
    const parts: string[] = [];
    if (signals.waiting > 0) parts.push(`Ждут ответа: ${signals.waiting}`);
    if (signals.error > 0) parts.push(`Ошибки: ${signals.error}`);
    if (signals.result > 0) parts.push(`Есть результат: ${signals.result}`);
    if (signals.running > 0) parts.push(`В работе: ${signals.running}`);
    if (signals.wsDisconnected) {
      parts.push("Нет связи с сервером");
    } else if (signals.offlineNodeCount > 0) {
      parts.push(`Узлов без связи: ${signals.offlineNodeCount}`);
    }
    if (!signals.wsDisconnected && signals.awaitingSyncNodeCount > 0) {
      parts.push(`Ожидают сверки: ${signals.awaitingSyncNodeCount}`);
    }
    return parts.length > 0 ? parts.join(" · ") : undefined;
  });

  let showLeftToggle = $derived(!layout.leftOpen || layout.isOverlay);
  let showRightToggle = $derived(!layout.rightOpen || layout.isOverlay);

  // Align the header column with the feed and composer track. Only add edge
  // clearance when the centered column would actually overlap a visible edge toggle.
  let autoMargin = $derived(
    Math.max(
      0,
      (layout.centerWidth -
        layout.gutter * 2 -
        layout.scrollbarWidth -
        layout.columnWidth) /
        2,
    ),
  );
  let minLeftClearance = $derived(
    showLeftToggle ? (layout.isPhone ? 58 : 46) : 0,
  );
  let minRightClearance = $derived(
    showRightToggle ? (layout.isPhone ? 56 : 42) : 0,
  );
  let headerPadLeft = $derived(
    minLeftClearance > 0 && layout.gutter + autoMargin < minLeftClearance
      ? `${minLeftClearance}px`
      : undefined,
  );
  let headerPadRight = $derived(
    minRightClearance > 0 &&
      layout.gutter + layout.scrollbarWidth + autoMargin < minRightClearance
      ? `${minRightClearance}px`
      : undefined,
  );
</script>

<!-- Unified 50px header for both existing and new conversations -->
<header
  data-testid="center-header"
  class="relative z-[var(--zavod-z-pinned)] flex h-[var(--zavod-header-height)] shrink-0 items-center border-b border-border-subtle bg-bg-panel"
>
  {#if showLeftToggle}
    <div class="absolute top-1/2 left-[10px] z-20 -translate-y-1/2">
      <Tooltip
        text="Open sessions sidebar"
        detail={leftToggleDetail}
        placement="bottom"
      >
        <button
          bind:this={leftToggleEl}
          type="button"
          onclick={onToggleLeft}
          aria-label="Open sessions sidebar"
          aria-expanded={layout.leftOpen}
          aria-controls="zavod-sidebar"
          data-testid="sidebar-open-btn"
          class="relative inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {layout.isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <span class="relative inline-flex h-4 w-4 items-center justify-center">
            <Icon name={layout.isPhone ? "menu" : "panel-left-open"} size={16} />

            {#if signals.waiting > 0}
              <span
                data-testid="sidebar-signal-waiting"
                class="pointer-events-none absolute -top-2 -right-2.5 inline-flex min-w-[16px] items-center justify-center rounded-full bg-status-waiting px-1 text-[10px] font-semibold leading-[16px] text-[#121212] tabular-nums"
              >
                {signals.waiting > 99 ? "99+" : signals.waiting}
              </span>
            {:else if signals.error > 0}
              <span
                data-testid="sidebar-signal-error"
                class="pointer-events-none absolute -top-2 -right-2.5 inline-flex min-w-[16px] items-center justify-center rounded-full bg-status-danger px-1 text-[10px] font-semibold leading-[16px] text-[#121212] tabular-nums"
              >
                {signals.error > 99 ? "99+" : signals.error}
              </span>
            {:else if signals.result > 0}
              <span
                data-testid="sidebar-signal-result"
                class="pointer-events-none absolute -top-0.5 -right-0.5 h-2 w-2 rounded-full bg-accent"
              ></span>
            {/if}

            {#if hasOfflineSignal}
              <span
                data-testid="sidebar-signal-offline"
                class="pointer-events-none absolute -right-2 -bottom-1.5 inline-flex h-3.5 w-3.5 items-center justify-center rounded-full border border-bg-panel bg-status-warning text-[#121212]"
              >
                <Icon name="wifi-off" size={8} />
              </span>
            {/if}
          </span>
        </button>
      </Tooltip>
    </div>
  {/if}

  <div
    class="zavod-column-track flex min-w-0 flex-1 items-center"
    style:padding-left={headerPadLeft}
    style:padding-right={headerPadRight}
  >
    <div
      data-testid="header-column"
      class="zavod-column-shell flex min-w-0 items-center"
    >
      {#if hasActiveSession && session}
        {#key openGeneration}
          <SessionHeader
            {session}
            {sessionStore}
            {archive}
            {summary}
            {wsConnected}
            {summarySynced}
            {node}
            {writeEnabled}
            {capabilities}
            isPhone={layout.isPhone}
          />
        {/key}
      {:else}
        <h1
          data-testid="new-session-title"
          class="truncate text-[15px] font-medium leading-[21px] text-text-primary"
        >
          New session
        </h1>
      {/if}
    </div>
  </div>

  {#if showRightToggle}
    <div class="absolute top-1/2 right-[6px] z-20 -translate-y-1/2">
      <Tooltip
        text={layout.rightOpen ? "Hide session details" : "Open session details"}
        placement="left"
      >
        <button
          bind:this={rightToggleEl}
          type="button"
          onclick={onToggleRight}
          aria-label={layout.rightOpen
            ? "Hide session details"
            : "Open session details"}
          aria-expanded={layout.rightOpen}
          aria-controls="zavod-details"
          data-testid="details-toggle-btn"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {layout.isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon
            name={layout.rightOpen ? "panel-right-close" : "panel-right-open"}
            size={16}
            rotate={layout.detailsAsSheet ? 90 : 0}
          />
        </button>
      </Tooltip>
    </div>
  {/if}
</header>
