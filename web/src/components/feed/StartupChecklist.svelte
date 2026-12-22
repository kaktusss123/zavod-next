<script lang="ts">
  import type { StartupStep } from "../../lib/startupChecklist.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    steps: readonly StartupStep[];
  }

  let { steps }: Props = $props();
</script>

{#if steps.length > 0}
  <div
    role="status"
    aria-live="polite"
    data-testid="session-startup-checklist"
    class="startup-checklist mt-3 rounded-lg border border-border-subtle bg-bg-panel/90 px-3.5 py-2.5 text-[0.8125rem] leading-[1.35]"
  >
    <ul class="space-y-1.5">
      {#each steps as step (step.id)}
        <li
          data-testid={`startup-step-${step.id}`}
          data-status={step.status}
          class="flex items-center gap-2.5 {step.status === 'pending'
            ? 'text-text-muted'
            : step.status === 'done'
              ? 'text-text-secondary'
              : step.status === 'error'
                ? 'text-status-danger'
                : 'text-text-primary'}"
        >
          <span class="flex h-4 w-4 shrink-0 items-center justify-center" aria-hidden="true">
            {#if step.status === "done"}
              <Icon name="check" size={13} class="text-status-running-text" />
            {:else if step.status === "active"}
              <span class="startup-dot-active h-2 w-2 rounded-full bg-status-running"></span>
            {:else if step.status === "error"}
              <Icon name="circle-x" size={13} class="text-status-danger" />
            {:else}
              <span class="h-1.5 w-1.5 rounded-full bg-bg-elevated"></span>
            {/if}
          </span>
          <span class="min-w-0 truncate">{step.label}</span>
          {#if step.detail}
            <span class="ml-auto shrink-0 font-mono text-xs text-text-muted">
              {step.detail}
            </span>
          {/if}
        </li>
      {/each}
    </ul>
  </div>
{/if}

<style>
  @keyframes startup-checklist-enter {
    from {
      opacity: 0;
      transform: translateY(4px);
    }
    to {
      opacity: 1;
      transform: translateY(0);
    }
  }

  @keyframes startup-dot-pulse {
    0%,
    100% {
      opacity: 1;
      transform: scale(1);
    }
    50% {
      opacity: 0.45;
      transform: scale(0.8);
    }
  }

  .startup-checklist {
    animation: startup-checklist-enter 180ms ease-out both;
  }

  .startup-dot-active {
    animation: startup-dot-pulse 1.2s ease-in-out infinite;
  }

  @media (prefers-reduced-motion: reduce) {
    .startup-checklist,
    .startup-dot-active {
      animation: none;
    }
  }
</style>
