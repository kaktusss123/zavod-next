<script lang="ts">
  import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
  import type { LayoutStore } from "../../stores/layout.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import SessionHeader from "../feed/SessionHeader.svelte";
  import Icon from "./Icon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    layout: LayoutStore;
    session: Session | null;
    sessionStore: SessionStore;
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
      <Tooltip text="Open sessions sidebar" placement="bottom">
        <button
          bind:this={leftToggleEl}
          type="button"
          onclick={onToggleLeft}
          aria-label="Open sessions sidebar"
          aria-expanded={layout.leftOpen}
          aria-controls="zavod-sidebar"
          data-testid="sidebar-open-btn"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {layout.isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon name={layout.isPhone ? "menu" : "panel-left-open"} size={16} />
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
            {node}
            {writeEnabled}
            {capabilities}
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
