<script lang="ts">
  import { Tabs } from "bits-ui";
  import {
    FolderGit2,
    GitCompareArrows,
    Maximize2,
    Minimize2,
    Network,
    PanelRightClose,
  } from "lucide-svelte";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import ChangesTab from "./ChangesTab.svelte";
  import SubagentTab from "./SubagentTab.svelte";
  import WorkspaceTab from "./WorkspaceTab.svelte";

  export type InspectorTab = "workspace" | "changes" | "subagent";

  interface Props {
    session: SessionStore;
    nodeOnline: boolean;
    activeTab: InspectorTab;
    expanded: boolean;
    onTabChange: (tab: InspectorTab) => void;
    onToggleExpand: () => void;
    onClose: () => void;
  }

  let {
    session,
    nodeOnline,
    activeTab,
    expanded,
    onTabChange,
    onToggleExpand,
    onClose,
  }: Props = $props();

  let subagentCount = $derived(session.subagentStreams.length);
</script>

<aside
  class="flex h-full shrink-0 flex-col border-l border-border-subtle bg-bg-panel transition-[width] duration-150 {expanded
    ? 'w-[560px]'
    : 'w-[348px] xl:w-[360px]'}"
>
  <Tabs.Root
    value={activeTab}
    onValueChange={(v) => onTabChange(v as InspectorTab)}
    class="flex h-full flex-col"
  >
    <div class="flex items-center justify-between gap-1 border-b border-border-subtle px-1.5 py-1.5 xl:px-2">
      <Tabs.List class="flex min-w-0 flex-1 items-center gap-0.5 overflow-hidden">
        <Tabs.Trigger
          value="workspace"
          class="inline-flex min-w-0 items-center gap-1 rounded-md px-1.5 py-1 text-[11px] whitespace-nowrap text-text-muted transition-colors cursor-pointer data-[state=active]:bg-bg-active data-[state=active]:text-text-primary data-[state=active]:font-medium hover:text-text-secondary"
        >
          <FolderGit2 class="h-3 w-3 shrink-0 xl:h-3.5 xl:w-3.5" />
          Workspace
          {#if session.sandboxRestartRequired}
            <span class="h-1.5 w-1.5 shrink-0 rounded-full bg-status-warning"></span>
          {/if}
        </Tabs.Trigger>

        <Tabs.Trigger
          value="changes"
          class="inline-flex min-w-0 items-center gap-1 rounded-md px-1.5 py-1 text-[11px] whitespace-nowrap text-text-muted transition-colors cursor-pointer data-[state=active]:bg-bg-active data-[state=active]:text-text-primary data-[state=active]:font-medium hover:text-text-secondary"
        >
          <GitCompareArrows class="h-3 w-3 shrink-0 xl:h-3.5 xl:w-3.5" />
          Changes
        </Tabs.Trigger>

        <Tabs.Trigger
          value="subagent"
          class="inline-flex min-w-0 items-center gap-1 rounded-md px-1.5 py-1 text-[11px] whitespace-nowrap text-text-muted transition-colors cursor-pointer data-[state=active]:bg-bg-active data-[state=active]:text-text-primary data-[state=active]:font-medium hover:text-text-secondary"
        >
          <Network class="h-3 w-3 shrink-0 xl:h-3.5 xl:w-3.5" />
          Subagent
          {#if subagentCount > 0}
            <Badge tone="neutral" class="px-1! text-[10px]!">{subagentCount}</Badge>
          {/if}
        </Tabs.Trigger>
      </Tabs.List>

      <div class="flex shrink-0 items-center gap-0.5">
        <Button
          variant="ghost"
          size="xs"
          class="w-6 px-0!"
          onclick={onToggleExpand}
          title={expanded ? "Restore width" : "Expand inspector"}
          aria-label={expanded ? "Restore width" : "Expand inspector"}
        >
          {#if expanded}
            <Minimize2 class="h-3.5 w-3.5" />
          {:else}
            <Maximize2 class="h-3.5 w-3.5" />
          {/if}
        </Button>
        <Button
          variant="ghost"
          size="xs"
          class="w-6 px-0!"
          onclick={onClose}
          title="Collapse inspector"
          aria-label="Collapse inspector"
        >
          <PanelRightClose class="h-3.5 w-3.5" />
        </Button>
      </div>
    </div>

    <Tabs.Content value="workspace" class="min-h-0 flex-1 overflow-hidden">
      <WorkspaceTab {session} {nodeOnline} active={activeTab === "workspace"} />
    </Tabs.Content>

    <Tabs.Content value="changes" class="min-h-0 flex-1 overflow-hidden">
      <ChangesTab {session} active={activeTab === "changes"} />
    </Tabs.Content>

    <Tabs.Content value="subagent" class="min-h-0 flex-1 overflow-hidden">
      <SubagentTab {session} />
    </Tabs.Content>
  </Tabs.Root>
</aside>
