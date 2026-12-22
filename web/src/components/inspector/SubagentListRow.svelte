<script lang="ts">
  import type { Capabilities, NodeInfo } from "../../gen/client.js";
  import type { ChildOutcomeState, ChildRunSummary, ChildVerdict } from "../../lib/childVerdict.js";
  import { resolveSubagentMeta } from "../../lib/subagentMeta.js";
  import CrossfadeCaption from "../ui/CrossfadeCaption.svelte";
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    run: ChildRunSummary;
    mode: "active" | "finished";
    duration?: string | null;
    activeActionLabel?: string | null;
    taskSnippet?: string | null;
    isDuplicateTitle?: boolean;
    activeNodeId?: string | null;
    capabilities?: readonly Capabilities[];
    getNode?: (nodeId: string) => NodeInfo | undefined;
    getNodeDisplayName?: (node: NodeInfo) => string;
    rowTestId?: string;
    actionTestId?: string;
    pendingDialogTestId?: string;
    outcomeTone?: "running" | "online" | "warning" | "danger" | "uncertain" | "neutral";
    outcomeBadgeText?: string | null;
    outcomeTooltip?: string | null;
    outcomeState?: ChildOutcomeState;
    outcomeVerdict?: ChildVerdict | null;
    outcomeSnippet?: string | null;
    onclick?: () => void;
  }

  let {
    run,
    mode,
    duration = null,
    activeActionLabel = null,
    taskSnippet = null,
    isDuplicateTitle = false,
    activeNodeId = null,
    capabilities,
    getNode,
    getNodeDisplayName,
    rowTestId = "agent-row",
    actionTestId = "subagent-running-action",
    pendingDialogTestId = "agent-row-pending-dialog",
    outcomeTone = "neutral",
    outcomeBadgeText = null,
    outcomeTooltip = null,
    outcomeState,
    outcomeVerdict = null,
    outcomeSnippet = null,
    onclick,
  }: Props = $props();

  const meta = $derived(
    resolveSubagentMeta(run.stream, {
      activeNodeId,
      capabilities,
      getNode,
      getNodeDisplayName,
    }),
  );

  const showOutcomeBadge = $derived(
    mode === "finished" &&
      Boolean(outcomeBadgeText) &&
      (outcomeState !== "observed" || outcomeVerdict !== null),
  );
</script>

<button
  type="button"
  data-testid={rowTestId}
  data-agent-row-id={run.stream.id}
  data-stream-id={run.stream.id}
  {onclick}
  class="zavod-subagent-row zavod-plain-k"
>
  <div class="flex items-center justify-between gap-2">
    <span class="flex min-w-0 flex-1 items-center gap-1.5">
      {#if meta.isExternal}
        <Tooltip text={meta.harness} placement="top">
          <span class="inline-flex shrink-0 items-center" aria-label={meta.harness}>
            <ExecutorIcon harness={meta.harness} size={13} />
          </span>
        </Tooltip>
      {/if}
      <strong class="min-w-0 truncate font-medium text-text-primary">
        {run.stream.title || meta.shortId}
      </strong>
    </span>

    {#if mode === "active"}
      {#if run.stream.hasPendingDialog}
        <span
          data-testid={pendingDialogTestId}
          class="zavod-subagent-outcome shrink-0"
          data-tone="warning"
        >
          ждёт подтверждения
        </span>
      {:else if duration}
        <span class="shrink-0 text-xs tabular-nums text-text-muted">
          {duration}
        </span>
      {/if}
    {:else if showOutcomeBadge && outcomeBadgeText}
      <Tooltip text={outcomeTooltip ?? outcomeBadgeText} placement="left">
        <span
          data-testid="agent-row-outcome"
          data-outcome-label={outcomeTooltip ?? outcomeBadgeText}
          class="zavod-subagent-outcome shrink-0"
          data-tone={outcomeTone}
        >
          {outcomeBadgeText}
        </span>
      </Tooltip>
    {/if}
  </div>

  <div
    data-testid="subagent-meta-line"
    class="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-[0.6875rem] leading-[1rem] text-text-muted"
  >
    {#if meta.modelLabel}
      <span class="truncate text-text-secondary">{meta.modelLabel}</span>
    {/if}
    {#if meta.thinkingLevel}
      {#if meta.modelLabel}
        <span aria-hidden="true" class="text-text-faint">·</span>
      {/if}
      <span class="shrink-0 text-text-muted">{meta.thinkingLevel}</span>
    {/if}
    {#if meta.remoteNodeLabel}
      {#if meta.modelLabel || meta.thinkingLevel}
        <span aria-hidden="true" class="text-text-faint">·</span>
      {/if}
      <span class="truncate text-text-muted">{meta.remoteNodeLabel}</span>
    {/if}
    {#if meta.modelLabel || meta.thinkingLevel || meta.remoteNodeLabel}
      <span aria-hidden="true" class="text-text-faint">·</span>
    {/if}
    <Tooltip text={run.stream.id} placement="top">
      <code class={isDuplicateTitle ? "zavod-subagent-id-dup" : "zavod-subagent-id"}>
        {meta.shortId}
      </code>
    </Tooltip>
    {#if mode === "finished" && duration}
      <span aria-hidden="true" class="text-text-faint">·</span>
      <span class="shrink-0 tabular-nums text-text-muted">{duration}</span>
    {/if}
    {#if mode === "finished" && run.parentLabel && run.parentLabel !== "основной поток"}
      <span aria-hidden="true" class="text-text-faint">·</span>
      <span class="min-w-0 truncate">родитель: {run.parentLabel}</span>
    {/if}
  </div>

  {#if mode === "active" && run.parentLabel && run.parentLabel !== "основной поток"}
    <div class="zavod-subagent-sub mt-0.5 truncate">
      родитель: {run.parentLabel}
    </div>
  {/if}

  {#if mode === "active" && taskSnippet}
    <p class="mt-0.5 line-clamp-2 text-xs leading-[1.0625rem] text-text-muted">
      {taskSnippet}
    </p>
  {/if}

  {#if mode === "active" && activeActionLabel}
    <CrossfadeCaption
      text={activeActionLabel}
      testId={actionTestId}
      class="mt-0.5 font-mono text-xs leading-[1.125rem] text-status-running-text"
    />
  {/if}

  {#if mode === "finished" && outcomeSnippet}
    <p class="zavod-subagent-sub mt-1 line-clamp-2">
      {outcomeSnippet}
    </p>
  {/if}
</button>

<style>
  .zavod-plain-k {
    border: 0;
    background: transparent;
    cursor: pointer;
    text-align: left;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .zavod-plain-k:hover {
    color: var(--zavod-text-primary);
    background: var(--zavod-bg-hover);
  }

  .zavod-subagent-row {
    display: block;
    width: 100%;
    padding: 0.375rem 0;
    font-size: 0.8125rem;
    border-radius: var(--zavod-radius-sm);
  }

  .zavod-subagent-row:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  :global(.zavod-subagent-row + .zavod-subagent-row) {
    border-top: 1px solid var(--zavod-border-subtle);
    border-top-left-radius: 0;
    border-top-right-radius: 0;
  }

  .zavod-subagent-sub {
    display: block;
    font-size: 0.75rem;
    line-height: 1.0625rem;
    color: var(--zavod-text-secondary);
    overflow-wrap: anywhere;
  }

  .zavod-subagent-id {
    flex: none;
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: var(--zavod-text-muted);
  }

  .zavod-subagent-id-dup {
    flex: none;
    border-radius: 3px;
    background: var(--zavod-border-default);
    padding: 0 0.3125rem;
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: var(--zavod-text-primary);
  }

  .zavod-subagent-outcome {
    display: inline-flex;
    align-items: center;
    border-radius: var(--zavod-radius-sm);
    padding: 1px 0.375rem;
    font-size: 0.6875rem;
    line-height: 1rem;
    font-weight: 600;
    white-space: nowrap;
  }

  .zavod-subagent-outcome[data-tone="running"],
  .zavod-subagent-outcome[data-tone="online"] {
    background: var(--zavod-status-running-soft);
    color: var(--zavod-status-running-text);
  }

  .zavod-subagent-outcome[data-tone="danger"] {
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger-text);
  }

  .zavod-subagent-outcome[data-tone="warning"] {
    background: var(--zavod-status-warning-soft);
    color: var(--zavod-status-warning-text);
  }

  .zavod-subagent-outcome[data-tone="uncertain"] {
    background: var(--zavod-status-uncertain-soft);
    color: var(--zavod-status-uncertain-text);
  }

  .zavod-subagent-outcome[data-tone="neutral"] {
    background: var(--zavod-border-subtle);
    color: var(--zavod-text-secondary);
  }

  @media (pointer: coarse) {
    .zavod-subagent-row {
      min-height: 44px;
    }
  }
</style>
