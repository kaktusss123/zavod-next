<script lang="ts">
  import {
    describeQueueMutationDismissNote,
    describeQueueMutationRisk,
    type QueueMutationRisk,
  } from "../../lib/queueMutationRecovery.svelte.js";
  import type { QueueMutationTarget } from "../../lib/sessionCommandRecoveryStorage.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    risk: QueueMutationRisk;
    hasInMemoryDraft?: boolean;
    resyncing?: boolean;
    isPhone?: boolean;
    onReconcile?: () => void;
    onDismiss?: (target: QueueMutationTarget) => void;
  }

  let {
    risk,
    hasInMemoryDraft = false,
    resyncing = false,
    isPhone = false,
    onReconcile,
    onDismiss,
  }: Props = $props();

  const touchActionClass = $derived(
    isPhone ? "min-h-[44px] min-w-[44px] px-3" : "",
  );
</script>

<div
  role="alert"
  data-testid="queue-mutation-recovery-notice"
  data-mutation-kind={risk.kind}
  data-queue-id={risk.msgId}
  data-queue-version={risk.msgVersion}
  class="flex {isPhone
    ? 'flex-col items-stretch'
    : 'flex-wrap items-start justify-between'} gap-2 rounded-lg border border-status-uncertain/40 bg-status-uncertain-soft px-2.5 py-2 text-xs text-status-uncertain"
>
  <div class="min-w-0 {isPhone ? 'w-full' : 'flex-1 basis-52'} space-y-1">
    <p class="font-medium break-words [overflow-wrap:anywhere]">
      {describeQueueMutationRisk(risk, { hasInMemoryDraft })}
    </p>
    <p class="text-[11px] opacity-90 break-words [overflow-wrap:anywhere]">
      {describeQueueMutationDismissNote()}
    </p>
  </div>
  {#if onReconcile || onDismiss}
    <div class="flex {isPhone ? 'w-full' : 'shrink-0'} flex-wrap items-center gap-1.5">
      {#if onReconcile}
        <Button
          variant="warning"
          size="xs"
          data-testid="queue-mutation-reconcile-btn"
          class={touchActionClass}
          disabled={resyncing}
          onclick={onReconcile}
        >
          <Icon
            name="refresh-cw"
            size={12}
            class={resyncing ? "motion-safe:animate-spin" : ""}
          />
          Сверить
        </Button>
      {/if}
      {#if onDismiss}
        <Button
          variant="ghost"
          size="xs"
          data-testid="queue-mutation-dismiss-btn"
          class={touchActionClass}
          onclick={() => onDismiss(risk)}
        >
          Отказаться от проверки
        </Button>
      {/if}
    </div>
  {/if}
</div>
