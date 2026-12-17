<script lang="ts">
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import Network from "lucide-svelte/icons/network";
  import {
    resolveUserMessageDeliveryView,
    type DeliveryNoticeTone,
  } from "../../lib/deliveryPresentation.js";
  import type { TurnStatus, XRayMessage } from "../../lib/xray.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    segmentId: string;
    message: XRayMessage;
    turnStatus?: TurnStatus;
    turnHasAgentActivity?: boolean;
  }

  let {
    segmentId,
    message,
    turnStatus,
    turnHasAgentActivity = false,
  }: Props = $props();

  let expanded = $state(false);

  const label = "Ответ субагента";
  const hasDetails = $derived(message.text.trim().length > 0);
  const previewHeadline = $derived.by(() => {
    const firstLine = message.text
      .split("\n")
      .map((l) => l.trim())
      .find((l) => l.length > 0);
    if (!firstLine) return "";
    return firstLine.length > 96 ? `${firstLine.slice(0, 95).trimEnd()}…` : firstLine;
  });

  const view = $derived(
    resolveUserMessageDeliveryView(message, turnStatus, { turnHasAgentActivity }),
  );
  const showDeliveryIssue = $derived(
    Boolean(
      view.showNotice &&
        view.headline &&
        (view.tone === "danger" ||
          view.tone === "uncertain" ||
          view.tone === "warning"),
    ),
  );

  const noticeClasses: Readonly<Record<DeliveryNoticeTone, string>> = {
    neutral: "border-border-default bg-bg-surface text-text-secondary",
    running: "border-status-running/30 bg-status-running-soft text-status-running",
    warning: "border-status-warning/35 bg-status-warning-soft text-status-warning",
    uncertain:
      "border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain",
    danger: "border-status-danger/35 bg-status-danger-soft text-status-danger",
  };
</script>

<div
  data-segment-id={segmentId}
  data-segment-kind="user_message"
  data-message-origin="subagent_wake"
  data-message-id={message.id}
  data-delivery-attempt-id={message.deliveryAttemptId}
  data-delivery-outcome={message.delivery?.outcome}
  class="flex w-full min-w-0 flex-col items-center gap-1.5"
>
  <div
    role="separator"
    aria-label={label}
    data-testid="subagent-wake-divider"
    class="flex w-full min-w-0 items-center gap-3.5 py-2.5 text-[0.8125rem] leading-[1.35] text-text-secondary"
  >
    <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
    {#if hasDetails}
      <button
        type="button"
        data-testid="subagent-wake-toggle"
        aria-expanded={expanded}
        onclick={() => (expanded = !expanded)}
        title={previewHeadline || label}
        class="inline-flex min-w-0 max-w-full cursor-pointer items-center gap-1.5 rounded-md px-2 py-0.5 text-[#a8a9a3] transition-colors hover:bg-[rgba(240,236,224,0.05)] hover:text-[#ecebe6]"
      >
        <Network class="h-3.5 w-3.5 shrink-0 text-[#8e8e88]" />
        <span class="shrink-0">{label}</span>
        {#if expanded}
          <ChevronUp class="h-3 w-3 shrink-0 text-[#8e8e88]" />
        {:else}
          <ChevronDown class="h-3 w-3 shrink-0 text-[#8e8e88]" />
        {/if}
      </button>
    {:else}
      <span class="inline-flex items-center gap-1.5 text-[#a8a9a3]">
        <Network class="h-3.5 w-3.5 shrink-0 text-[#8e8e88]" />
        <span>{label}</span>
      </span>
    {/if}
    <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
  </div>

  {#if expanded && hasDetails}
    <pre
      data-testid="subagent-wake-body"
      class="w-full max-w-full min-w-0 whitespace-pre-wrap break-words rounded-xl border border-[rgba(240,236,224,0.08)] bg-[#141413] px-3 py-2 font-sans text-xs leading-relaxed text-[#bdbeb8] [overflow-wrap:anywhere]"
    >{message.text}</pre>
  {/if}

  {#if showDeliveryIssue && view.headline}
    <div
      role={view.role}
      data-testid="subagent-wake-delivery-note"
      data-delivery-notice="true"
      data-delivery-tone={view.tone}
      class="w-fit max-w-full min-w-0 rounded-xl border px-3 py-2 text-xs leading-relaxed break-words [overflow-wrap:anywhere] {noticeClasses[view.tone]}"
    >
      <div class="flex items-start gap-1.5 font-medium">
        {#if view.tone === "danger"}
          <Icon name="circle-x" size={13} class="mt-0.5 shrink-0" />
        {:else}
          <Icon name="triangle-alert" size={13} class="mt-0.5 shrink-0" />
        {/if}
        <span>{view.headline}</span>
      </div>
      {#if view.details.length > 0}
        <div class="mt-1 space-y-0.5 pl-5 text-[0.6875rem] opacity-90">
          {#each view.details as detail (detail)}
            <p>{detail}</p>
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>
