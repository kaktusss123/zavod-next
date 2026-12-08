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
  class="flex h-full w-full flex-col bg-bg-panel text-text-primary"
>
  <!-- 50px header matching desktop/sheet reference: close button at right: 6px, top: 10px -->
  <div class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between pr-[6px] pl-3.5">
    <h2 class="text-[14px] font-medium text-text-primary">Session details</h2>

    <Tooltip text="Hide session details" placement="left">
      <button
        bind:this={closeButtonEl}
        type="button"
        onclick={onClose}
        aria-label="Hide session details"
        aria-expanded="true"
        aria-controls="zavod-details"
        data-testid="details-close-btn"
        class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {asSheet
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
      <div class="border-b border-white/[0.07]">
        <Tabs.List class="flex items-center gap-5 px-3.5">
          <Tabs.Trigger
            value="workspace"
            class="relative inline-flex shrink-0 items-center gap-1.5 pt-1 pb-2.5 text-[13px] whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary after:pointer-events-none after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[1.5px] after:bg-transparent data-[state=active]:after:bg-[#ecebe6]"
          >
            Work
            {#if session.sandboxRestartRequired}
              <span
                aria-label="Restart required"
                class="h-1.5 w-1.5 shrink-0 rounded-full bg-status-warning"
              ></span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="subagent"
            class="relative inline-flex shrink-0 items-center gap-1.5 pt-1 pb-2.5 text-[13px] whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary after:pointer-events-none after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[1.5px] after:bg-transparent data-[state=active]:after:bg-[#ecebe6]"
          >
            Agents
            {#if subagentCount > 0}
              <span class="text-[12px] font-normal text-text-muted tabular-nums">
                {subagentCount}
              </span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="usage"
            class="relative inline-flex shrink-0 items-center gap-1.5 pt-1 pb-2.5 text-[13px] whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary after:pointer-events-none after:absolute after:inset-x-0 after:bottom-[-1px] after:h-[1.5px] after:bg-transparent data-[state=active]:after:bg-[#ecebe6]"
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
      class="px-3.5 py-4 text-sm leading-relaxed text-text-secondary"
    >
      Здесь появятся план, файлы и исполнители новой сессии.
    </div>
  {/if}
</aside>
