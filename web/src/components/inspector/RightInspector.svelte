<script lang="ts">
  import { Tabs } from "bits-ui";
  import type { InspectorStore } from "../../stores/inspector.svelte.js";
  import type { ReadingStateStore } from "../../stores/readingState.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import SubagentTab from "./SubagentTab.svelte";
  import UsageTab from "./UsageTab.svelte";
  import WorkspaceTab from "./WorkspaceTab.svelte";

  export type InspectorTab = "workspace" | "changes" | "subagent" | "usage";

  interface Props {
    session: SessionStore;
    inspector: InspectorStore;
    readingState?: ReadingStateStore;
    writeDisabledReason: string | null;
    activeTab: InspectorTab;
    asSheet?: boolean;
    hasActiveSession: boolean;
    onTabChange: (tab: InspectorTab) => void;
    onClose: () => void;
    closeButtonEl?: HTMLButtonElement | null;
  }

  let {
    session,
    inspector,
    readingState,
    writeDisabledReason,
    activeTab,
    asSheet = false,
    hasActiveSession,
    onTabChange,
    onClose,
    closeButtonEl = $bindable(null),
  }: Props = $props();

  let subagentCount = $derived(session.subagentStreams.length);
  let visibleTab = $derived<Exclude<InspectorTab, "changes">>(
    activeTab === "changes" ? "workspace" : activeTab,
  );

  function handleOpenChanges(projectName?: string): void {
    if (session.activeNodeId && session.activeSessionId) {
      const nextFilter =
        projectName && session.projects.length > 1 ? projectName : "";
      inspector.changes.setProjectFilter(
        session.activeNodeId,
        session.activeSessionId,
        nextFilter,
      );
    }
    onTabChange("changes");
  }
</script>

<aside
  id="zavod-details"
  aria-label="Session details"
  class="zavod-details flex h-full w-full flex-col bg-[#111110] text-[#ecebe6]"
>
  <!-- 50px header matching desktop/sheet reference: close button at right: 6px, top: 10px -->
  <div class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between pr-[6px] pl-[14px]">
    <h2 class="zavod-details-heading text-[14px] text-[#ecebe6]">Session details</h2>

    <Tooltip text="Hide session details" placement="left">
      <button
        bind:this={closeButtonEl}
        type="button"
        onclick={onClose}
        aria-label="Hide session details"
        aria-expanded="true"
        aria-controls="zavod-details"
        data-testid="details-close-btn"
        class="inline-flex shrink-0 items-center justify-center rounded-md text-[#999992] transition-colors hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6] cursor-pointer {asSheet
          ? 'h-11 w-11'
          : 'h-7 w-7'}"
      >
        {#if asSheet}
          <Icon name="x" size={16} />
        {:else}
          <Icon name="panel-right-close" size={16} />
        {/if}
      </button>
    </Tooltip>
  </div>

  {#if hasActiveSession}
    <Tabs.Root
      value={visibleTab}
      onValueChange={(v) => onTabChange(v as InspectorTab)}
      class="flex min-h-0 flex-1 flex-col"
    >
      <div class="zavod-rl-tabs-wrap">
        <Tabs.List class="zavod-rl-tabs">
          <Tabs.Trigger
            value="workspace"
            class="zavod-rl-tab {asSheet ? 'is-sheet' : ''}"
          >
            Work
            {#if session.sandboxRestartRequired}
              <span
                aria-label="Restart required"
                class="h-1.5 w-1.5 shrink-0 rounded-full bg-[#e3a33b]"
              ></span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="subagent"
            class="zavod-rl-tab {asSheet ? 'is-sheet' : ''}"
          >
            Agents
            {#if subagentCount > 0}
              <span class="zavod-rl-tab-count">
                {subagentCount}
              </span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="usage"
            class="zavod-rl-tab {asSheet ? 'is-sheet' : ''}"
          >
            Usage
          </Tabs.Trigger>
        </Tabs.List>
      </div>

      <Tabs.Content value="workspace" class="min-h-0 flex-1 overflow-hidden">
        <WorkspaceTab
          {session}
          {inspector}
          {writeDisabledReason}
          active={activeTab === "workspace"}
          onInspectSubagent={(id) => {
            session.selectSubagent(id);
            onTabChange("subagent");
          }}
          onOpenChanges={handleOpenChanges}
          onOpenUsage={() => onTabChange("usage")}
        />
      </Tabs.Content>

      <Tabs.Content value="subagent" class="min-h-0 flex-1 overflow-hidden">
        <SubagentTab {session} {readingState} />
      </Tabs.Content>

      <Tabs.Content value="usage" class="min-h-0 flex-1 overflow-hidden">
        <UsageTab {session} />
      </Tabs.Content>
    </Tabs.Root>
  {:else}
    <div
      data-testid="details-empty-state"
      class="px-[14px] py-4 text-[13px] leading-[1.5] text-[#999992]"
    >
      Здесь появятся план, файлы и исполнители новой сессии.
    </div>
  {/if}
</aside>

<style>
  .zavod-details {
    font-family: var(--font-sans);
    font-size: 14px;
    line-height: 21px;
  }

  .zavod-details-heading {
    font-family: var(--font-sans);
    font-weight: 550;
  }

  .zavod-rl-tabs-wrap {
    margin: 0 14px 8px;
    border-bottom: 1px solid rgba(240, 236, 224, 0.07);
  }

  .zavod-details :global(.zavod-rl-tabs) {
    display: flex;
    align-items: center;
    gap: 16px;
  }

  .zavod-details :global(.zavod-rl-tab) {
    position: relative;
    display: inline-flex;
    flex-shrink: 0;
    align-items: center;
    gap: 5px;
    padding: 8px 0;
    margin-bottom: -1px;
    border: 0;
    border-bottom: 2px solid transparent;
    background: transparent;
    font-family: var(--font-sans);
    font-size: 12px;
    line-height: 18px;
    font-weight: 400;
    color: #999992;
    white-space: nowrap;
    cursor: pointer;
    transition: color 120ms ease;
  }

  .zavod-details :global(.zavod-rl-tab:hover) {
    color: #ecebe6;
  }

  .zavod-details :global(.zavod-rl-tab[data-state="active"]) {
    color: #ecebe6;
    border-bottom-color: #bdbeb8;
  }

  .zavod-details :global(.zavod-rl-tab:focus-visible) {
    outline: 2px solid #4fd69c;
    outline-offset: -2px;
  }

  .zavod-details :global(.zavod-rl-tab.is-sheet) {
    min-height: 44px;
    min-width: 44px;
    justify-content: center;
  }

  @media (max-width: 960px) {
    .zavod-details :global(.zavod-rl-tab) {
      min-height: 44px;
      min-width: 44px;
      justify-content: center;
    }
  }

  .zavod-rl-tab-count {
    font-size: 12px;
    line-height: 18px;
    color: #999992;
    font-variant-numeric: tabular-nums;
  }
</style>
