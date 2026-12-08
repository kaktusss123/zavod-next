<script lang="ts">
  import { Tabs } from "bits-ui";
  import type { InspectorStore } from "../../stores/inspector.svelte.js";
  import type { ReadingStateStore } from "../../stores/readingState.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ChangesTab, { type OpenDiffFileRequest } from "./ChangesTab.svelte";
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
    onOpenDiffFile?: (request: OpenDiffFileRequest) => void;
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
    onOpenDiffFile,
    onClose,
    closeButtonEl = $bindable(null),
  }: Props = $props();

  let subagentCount = $derived(session.subagentStreams.length);
</script>

<aside
  id="zavod-details"
  aria-label="Session details"
  class="flex h-full w-full flex-col bg-bg-panel text-text-primary"
>
  <!-- 50px header matching desktop/sheet reference: close button at right: 6px, top: 10px -->
  <div class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between border-b border-border-subtle pr-[6px] pl-3.5">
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
      value={activeTab}
      onValueChange={(v) => onTabChange(v as InspectorTab)}
      class="flex min-h-0 flex-1 flex-col"
    >
      <div class="border-b border-border-subtle">
        <Tabs.List class="flex items-center gap-3 overflow-x-auto px-3.5 sm:gap-4">
          <Tabs.Trigger
            value="workspace"
            class="relative inline-flex shrink-0 items-center gap-1.5 border-b-2 border-transparent py-2.5 text-xs whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:border-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary"
          >
            <Icon name="folder" size={13} />
            Workspace
            {#if session.sandboxRestartRequired}
              <span
                aria-label="Restart required"
                class="h-1.5 w-1.5 shrink-0 rounded-full bg-status-warning"
              ></span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="changes"
            class="relative inline-flex shrink-0 items-center gap-1.5 border-b-2 border-transparent py-2.5 text-xs whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:border-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary"
          >
            <Icon name="diff" size={13} />
            Changes
          </Tabs.Trigger>

          <Tabs.Trigger
            value="subagent"
            class="relative inline-flex shrink-0 items-center gap-1.5 border-b-2 border-transparent py-2.5 text-xs whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:border-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary"
          >
            <Icon name="list-tree" size={13} />
            Agents
            {#if subagentCount > 0}
              <Badge tone="neutral" class="px-1! text-[10px]!">{subagentCount}</Badge>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="usage"
            class="relative inline-flex shrink-0 items-center gap-1.5 border-b-2 border-transparent py-2.5 text-xs whitespace-nowrap text-text-secondary transition-colors cursor-pointer hover:text-text-primary data-[state=active]:border-text-primary data-[state=active]:font-medium data-[state=active]:text-text-primary"
          >
            <Icon name="clock" size={13} />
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
          onOpenUsage={() => onTabChange("usage")}
        />
      </Tabs.Content>

      <Tabs.Content value="changes" class="min-h-0 flex-1 overflow-hidden">
        <ChangesTab
          {session}
          {inspector}
          active={activeTab === "changes"}
          onOpenFile={onOpenDiffFile}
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
