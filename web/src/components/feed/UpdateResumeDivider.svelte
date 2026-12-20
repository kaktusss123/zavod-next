<script lang="ts">
  import {
    resolveUserMessageDeliveryView,
    type DeliveryNoticeTone,
  } from "../../lib/deliveryPresentation.js";
  import { scheduleTriggers, scheduleTurnLabel } from "../../lib/schedulePresentation.js";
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

  function observationLabel(text: string) {
    if (text.startsWith("Session task: ")) return text.split("\n")[0]?.slice("Session task: ".length);
    if (text.startsWith("Playbook ")) {
      return text.split("\n")[0]?.slice(9).replace(/ \(([a-z_]+)\)$/, (match, trigger: string) =>
        trigger in scheduleTriggers ? ` · ${scheduleTriggers[trigger]}` : match,
      );
    }
    const prefix = "Observation data (JSON):\n";
    if (text.startsWith(prefix)) {
      try {
        const data = JSON.parse(text.slice(prefix.length));
        if (typeof data?.goal === "string" && typeof data.head === "string") {
          const object = data.project || data.reviewUrl;
          return [data.goal, typeof object === "string" && object, data.head.slice(0, 8)].filter(Boolean).join(" · ");
        }
      } catch {
        // Preserve the original message if the observation format is unfamiliar.
      }
    }
    return "Данные наблюдения";
  }

  const label = $derived(
    message.origin === "schedule_analysis" ? scheduleTurnLabel(message.text) :
    message.text.includes("restarted the agent process")
      ? "Автопродолжение после перезапуска"
      : "Автопродолжение после обновления",
  );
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
  data-message-origin={message.origin}
  data-message-id={message.id}
  data-delivery-attempt-id={message.deliveryAttemptId}
  data-delivery-outcome={message.delivery?.outcome}
  class="flex w-full min-w-0 flex-col items-center gap-1.5"
>
  <div
    role="separator"
    aria-label={label}
    data-testid="update-resume-divider"
    class="flex w-full min-w-0 items-center gap-3.5 py-2.5 text-[0.8125rem] leading-[1.35] text-text-secondary"
  >
    <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
    <span class="inline-flex min-w-0 flex-wrap items-center justify-center gap-x-2 gap-y-1 text-center">
      <span class="inline-flex items-center gap-1.5 text-[#a8a9a3]">
        <Icon name="rotate-ccw" size={13} />
        <span>{label}</span>
      </span>
    </span>
    <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
  </div>

  {#if message.origin === "schedule_analysis"}
    <details class="max-w-full text-xs text-text-secondary">
      <summary class="cursor-pointer [overflow-wrap:anywhere]">{observationLabel(message.text)}</summary>
      <pre class="whitespace-pre-wrap [overflow-wrap:anywhere]">{message.text.startsWith("Playbook ") ? message.text.slice(message.text.indexOf("\n") + 1) : message.text}</pre>
    </details>
  {/if}
  {#if showDeliveryIssue && view.headline}
    <div
      role={view.role}
      data-testid="update-resume-delivery-note"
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
