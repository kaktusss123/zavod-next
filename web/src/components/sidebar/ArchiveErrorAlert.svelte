<script lang="ts">
  import type { ScopedArchiveError } from "../../stores/archive.svelte.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    error: ScopedArchiveError;
    reconciling?: boolean;
    isPhone?: boolean;
    contextLabel?: string;
    testId?: string;
    dismissTestId?: string;
    class?: string;
    onDismiss: () => void;
  }

  let {
    error,
    reconciling = false,
    isPhone = false,
    contextLabel,
    testId,
    dismissTestId,
    class: className = "",
    onDismiss,
  }: Props = $props();
</script>

<div
  role="alert"
  data-testid={testId}
  data-node-id={error.nodeId}
  data-session-id={error.sessionId}
  data-error-kind={error.kind}
  class="flex items-start justify-between gap-1.5 rounded-md border border-status-danger/35 bg-status-danger-soft px-2 py-1.5 text-[0.6875rem] leading-snug text-status-danger {className}"
>
  <div class="min-w-0 flex-1 [overflow-wrap:anywhere]">
    {#if contextLabel}
      <div
        data-testid={testId ? `${testId}-context` : undefined}
        class="mb-0.5 font-medium text-text-primary [overflow-wrap:anywhere]"
      >
        {contextLabel}
      </div>
    {/if}
    <span>{error.message}</span>
    {#if reconciling}
      <span class="block text-text-secondary">Сверка сводки с узлом...</span>
    {/if}
  </div>
  <button
    type="button"
    data-testid={dismissTestId}
    aria-label="Скрыть ошибку"
    onclick={(e) => {
      e.stopPropagation();
      onDismiss();
    }}
    class="inline-flex shrink-0 items-center justify-center rounded hover:bg-bg-hover cursor-pointer {isPhone
      ? 'h-11 w-11 -my-1.5 -mr-1.5'
      : 'h-5 w-5'}"
  >
    <Icon name="x" size={11} />
  </button>
</div>
