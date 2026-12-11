<script lang="ts">
  import { Tabs } from "bits-ui";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import {
    extractPrimaryTaskRef,
    receiveTaskBadge,
    sendTaskBadge,
  } from "../../lib/taskBadge.js";
  import {
    formatCostUsd,
    projectSessionUsage,
    type ContextBand,
  } from "../../lib/usageMetrics.js";
  import type { Schemas } from "../../gen/client.js";
  import type { KnownProjectsCatalog } from "../../lib/knownProjectsCatalog.svelte.js";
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
    projectCatalog?: KnownProjectsCatalog;
    nodeDisplayName?: string;
    isPhone?: boolean;
    readingState?: ReadingStateStore;
    writeDisabledReason: string | null;
    activeTab: InspectorTab;
    asSheet?: boolean;
    rightOpen?: boolean;
    hasActiveSession: boolean;
    sessionChangeRequests?: readonly Schemas["ChangeRequest"][];
    onTabChange: (tab: InspectorTab) => void;
    onClose: () => void;
    onJumpToPlanEntry?: (entryId: string, stepTitle: string) => void;
    onOpenForgeSettings?: (nodeId: string) => void;
    closeButtonEl?: HTMLButtonElement | null;
  }

  let {
    session,
    inspector,
    projectCatalog,
    nodeDisplayName = "",
    isPhone = false,
    readingState,
    writeDisabledReason,
    activeTab,
    asSheet = false,
    rightOpen = true,
    hasActiveSession,
    sessionChangeRequests,
    onTabChange,
    onClose,
    onJumpToPlanEntry,
    onOpenForgeSettings,
    closeButtonEl = $bindable(null),
  }: Props = $props();

  let subagentTabRef = $state<{ openSearch(): boolean } | null>(null);
  let subagentCount = $derived(session.subagentStreams.length);
  let visibleTab = $derived<Exclude<InspectorTab, "changes">>(
    activeTab === "changes" ? "workspace" : activeTab,
  );
  const workspaceTaskRef = $derived(
    inspector.getWorkspaceState(session.activeNodeId, session.activeSessionId)
      .primaryTaskRef ?? null,
  );
  const primaryTaskRef = $derived(
    extractPrimaryTaskRef(session.projects) ?? workspaceTaskRef,
  );

  export function openSubagentSearch(): boolean {
    if (visibleTab !== "subagent" || !session.selectedSubagentStreamId || !subagentTabRef) {
      return false;
    }
    return subagentTabRef.openSearch();
  }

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
            fallbackModelId: session.session?.modelId,
            fallbackHarness: session.session?.harness,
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
      const hasLinkedWorktrees =
        inspector.getLinkedWorktrees(session.activeNodeId, session.activeSessionId).length > 0;
      const nextFilter =
        projectName && (session.projects.length > 1 || hasLinkedWorktrees)
          ? projectName
          : "";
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
  aria-label="Детали сессии"
  class="zavod-details flex h-full w-full flex-col bg-[#111110] text-[#ecebe6]"
>
  <div class="relative flex h-[var(--zavod-header-height)] shrink-0 items-center justify-between gap-2 px-[0.9375rem]">
    <h2 class="zavod-details-heading min-w-0 truncate text-[0.8125rem] leading-[1.21875rem] font-semibold text-[#ecebe6]">
      Детали сессии
    </h2>

    <div class="flex shrink-0 items-center gap-1.5">
      {#if rightOpen && hasActiveSession && primaryTaskRef}
        <span
          data-testid="inspector-task-badge"
          in:receiveTaskBadge={{ key: "session-task-badge" }}
          out:sendTaskBadge={{ key: "session-task-badge" }}
          class="inline-flex max-w-[9rem] items-center truncate rounded-[0.3125rem] border border-[rgba(240,236,224,0.12)] bg-[rgba(240,236,224,0.06)] px-1.5 py-0.5 font-mono text-[0.6875rem] leading-[1rem] font-medium text-[#d8d7d1]"
        >
          {primaryTaskRef}
        </span>
      {/if}

      <Tooltip text="Скрыть детали сессии" placement="left">
        <button
          bind:this={closeButtonEl}
          type="button"
          onclick={onClose}
          aria-label="Скрыть детали сессии"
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
            В работе
            {#if session.sandboxRestartRequired}
              <span
                aria-label="Требуется перезапуск"
                class="h-1.5 w-1.5 shrink-0 rounded-full bg-[#e3a33b]"
              ></span>
            {/if}
          </Tabs.Trigger>

          <Tabs.Trigger
            value="subagent"
            class="zavod-rl-tab {asSheet ? 'is-sheet' : ''}"
          >
            Агенты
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
            Ресурсы
          </Tabs.Trigger>
        </Tabs.List>
      </div>

      <Tabs.Content value="workspace" class="min-h-0 flex-1 overflow-hidden">
        <WorkspaceTab
          {session}
          {inspector}
          {projectCatalog}
          {nodeDisplayName}
          {isPhone}
          {writeDisabledReason}
          active={activeTab === "workspace"}
          {sessionChangeRequests}
          onInspectSubagent={(id) => {
            session.selectSubagent(id);
            onTabChange("subagent");
          }}
          onOpenChanges={handleOpenChanges}
          {onJumpToPlanEntry}
          {onOpenForgeSettings}
        />
      </Tabs.Content>

      <Tabs.Content value="subagent" class="min-h-0 flex-1 overflow-hidden">
        <SubagentTab
          bind:this={subagentTabRef}
          {session}
          {readingState}
          active={activeTab === "subagent"}
        />
      </Tabs.Content>

      <Tabs.Content value="usage" class="min-h-0 flex-1 overflow-hidden">
        <UsageTab {session} />
      </Tabs.Content>

      {#if visibleTab !== "usage" && (usageSummary?.context || footerCostLabel)}
        <div class="shrink-0 border-t border-[rgba(240,236,224,0.07)] bg-[#111110] px-[0.9375rem] pb-[1.25rem]">
          <button
            type="button"
            data-testid="work-usage-footer"
            onclick={() => onTabChange("usage")}
            class="flex min-h-[2.5rem] w-full items-center gap-[0.5rem] py-[0.5rem] text-left transition-colors hover:text-[#ecebe6] cursor-pointer"
          >
            {#if usageSummary?.context}
              <span
                data-testid="work-context-percent"
                data-context-band={usageSummary.context.band}
                class="shrink-0 text-[0.75rem] leading-[1.125rem] font-normal tabular-nums text-[#ecebe6]"
              >
                {usageSummary.context.percentLabel.replace(".", ",")}
              </span>
              <div class="h-[0.25rem] min-w-0 flex-1 overflow-hidden rounded-[0.25rem] bg-[#080807]">
                <div
                  data-testid="work-context-bar"
                  data-context-band={usageSummary.context.band}
                  style="width: {usageSummary.context.barPercent}%;"
                  class="h-full rounded-[0.25rem] transition-all {summaryBarColor(usageSummary.context.band)}"
                ></div>
              </div>
            {:else}
              <span class="min-w-0 flex-1"></span>
            {/if}

            {#if footerCostLabel}
              <span
                data-testid="work-footer-cost"
                data-cost-estimated={usageSummary?.root?.costEstimated ? "true" : "false"}
                class="shrink-0 font-mono text-[0.75rem] leading-[1.125rem] font-semibold tabular-nums text-[#ecebe6]"
              >
                {usageSummary?.root?.costEstimated ? "~" : ""}{footerCostLabel}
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
      class="px-[1.9375rem] pt-[0.9375rem] pb-4 text-[0.875rem] leading-[1.3125rem] text-[#aaa9a2]"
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
    font-size: 0.875rem;
    line-height: 1.3125rem;
  }

  .zavod-details-heading {
    font-family: var(--font-sans);
    font-weight: 600;
  }

  .zavod-rl-tabs-wrap {
    margin: 0 0.9375rem 0.5rem;
    border-bottom: 1px solid rgba(240, 236, 224, 0.07);
  }

  .zavod-details :global(.zavod-rl-tabs) {
    display: flex;
    align-items: center;
    gap: 1rem;
  }

  .zavod-details :global(.zavod-rl-tab) {
    position: relative;
    display: inline-flex;
    flex-shrink: 0;
    align-items: center;
    gap: 0.3125rem;
    padding: 0.5rem 0;
    margin-bottom: -1px;
    border: 0;
    border-bottom: 2px solid transparent;
    background: transparent;
    font-family: var(--font-sans);
    font-size: 0.75rem;
    line-height: 1.125rem;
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
    font-size: 0.75rem;
    line-height: 1.125rem;
    color: #999992;
    font-variant-numeric: tabular-nums;
  }
</style>
