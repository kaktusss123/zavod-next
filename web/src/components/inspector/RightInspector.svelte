<script lang="ts">
  import { Tabs } from "bits-ui";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import {
    formatCostUsd,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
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
    onJumpToPlanEntry?: (entryId: string, stepTitle: string) => void;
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
    onJumpToPlanEntry,
    closeButtonEl = $bindable(null),
  }: Props = $props();

  let subagentCount = $derived(session.subagentStreams.length);
  let visibleTab = $derived<Exclude<InspectorTab, "changes">>(
    activeTab === "changes" ? "workspace" : activeTab,
  );

  const isStale = $derived(
    session.isOfflineSnapshot ||
      session.subscriptionError === "node_offline" ||
      session.subscriptionError === "connection_unavailable",
  );

  const usageSummary = $derived(
    hasActiveSession && visibleTab !== "usage"
      ? projectSessionUsage(
          session.events,
          session.streams,
          session.rootStream?.id ?? null,
          {
            ...(session.activeSessionId ? { sessionId: session.activeSessionId } : {}),
            isStale,
          },
        )
      : null,
  );

  const footerCostLabel = $derived(
    usageSummary?.root
      ? formatCostUsd(usageSummary.root.costUsd, {
          estimated: usageSummary.root.costEstimated,
          partial: usageSummary.root.costPartial,
        })
      : null,
  );

  function summaryBarColor(band: ContextBand): string {
    switch (band) {
      case "normal":
        return "bg-[#b4b2aa]";
      case "warning":
        return "bg-[#ffc658]";
      case "danger":
        return "bg-[#ff766e]";
    }
  }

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
  <div class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between pr-[6px] pl-[15px]">
    <h2 class="zavod-details-heading text-[13px] leading-[19.5px] font-semibold text-[#ecebe6]">Session details</h2>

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
          {onJumpToPlanEntry}
        />
      </Tabs.Content>

      <Tabs.Content value="subagent" class="min-h-0 flex-1 overflow-hidden">
        <SubagentTab {session} {readingState} active={activeTab === "subagent"} />
      </Tabs.Content>

      <Tabs.Content value="usage" class="min-h-0 flex-1 overflow-hidden">
        <UsageTab {session} />
      </Tabs.Content>

      {#if visibleTab !== "usage" && (usageSummary?.context || footerCostLabel)}
        <div class="shrink-0 border-t border-[rgba(240,236,224,0.07)] bg-[#111110] px-[15px] pb-[20px]">
          <button
            type="button"
            data-testid="work-usage-footer"
            onclick={() => onTabChange("usage")}
            class="flex min-h-[40px] w-full items-center gap-[8px] py-[8px] text-left transition-colors hover:text-[#ecebe6] cursor-pointer"
          >
            {#if usageSummary?.context}
              <span
                data-testid="work-context-percent"
                data-context-band={usageSummary.context.band}
                class="shrink-0 text-[12px] leading-[18px] font-normal tabular-nums text-[#ecebe6]"
              >
                {usageSummary.context.percentLabel.replace(".", ",")}
              </span>
              <div class="h-[4px] min-w-0 flex-1 overflow-hidden rounded-[4px] bg-[#080807]">
                <div
                  data-testid="work-context-bar"
                  data-context-band={usageSummary.context.band}
                  style="width: {usageSummary.context.barPercent}%;"
                  class="h-full rounded-[4px] transition-all {summaryBarColor(usageSummary.context.band)}"
                ></div>
              </div>
            {:else}
              <span class="min-w-0 flex-1"></span>
            {/if}

            {#if footerCostLabel}
              <span
                data-testid="work-footer-cost"
                class="shrink-0 font-mono text-[12px] leading-[18px] font-semibold tabular-nums text-[#ecebe6]"
              >
                {footerCostLabel}
              </span>
            {/if}

            <ChevronRight class="h-3.5 w-3.5 shrink-0 text-[#aaa9a2]" />
          </button>
        </div>
      {/if}
    </Tabs.Root>
  {:else}
    <div
      data-testid="details-empty-state"
      class="px-[31px] pt-[15px] pb-4 text-[14px] leading-[21px] text-[#aaa9a2]"
    >
      {session.activeSessionId
        ? "Загрузка деталей сессии…"
        : "Здесь появятся план, файлы и исполнители новой сессии."}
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
    font-weight: 600;
  }

  .zavod-rl-tabs-wrap {
    margin: 0 15px 8px;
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
