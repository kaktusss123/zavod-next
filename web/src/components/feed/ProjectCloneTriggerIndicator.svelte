<script lang="ts">
  import type { ProjectCloneJob } from "../../gen/client.js";

  interface Props {
    job: ProjectCloneJob;
    stalled?: boolean;
    nodeOffline?: boolean;
  }

  let { job, stalled = false, nodeOffline = false }: Props = $props();

  const isRunning = $derived(job.state === "running");
  const isFailed = $derived(job.state === "failed");
  const percent = $derived(job.progress?.percent);
  const warn = $derived(isRunning && (stalled || nodeOffline));
  const label = $derived.by(() => {
    if (isFailed) return "Сбой клона";
    if (percent !== undefined) return `${job.folderName} · ${percent}%`;
    return `${job.folderName}…`;
  });
  const barWidth = $derived(
    isFailed ? 100 : percent !== undefined ? percent : 30,
  );
</script>

<span
  data-testid="project-clone-trigger-pill"
  data-clone-trigger-state={isFailed ? "failed" : warn ? "warning" : "running"}
  class="inline-flex min-w-0 items-center gap-1.5 font-mono text-[0.71875rem] font-medium tabular-nums"
>
  <span
    aria-hidden="true"
    class="h-1.5 w-1.5 shrink-0 rounded-full {isFailed
      ? 'bg-status-danger'
      : warn
        ? 'bg-status-warning'
        : 'zavod-clone-pill-pulse bg-status-running'}"
  ></span>
  <span class="max-w-[8.5rem] truncate">{label}</span>
</span>
<span
  aria-hidden="true"
  class="pointer-events-none absolute inset-x-0 bottom-0 h-[2px] bg-bg-code/70"
>
  <span
    class="block h-full transition-[width] duration-200 {isFailed
      ? 'bg-status-danger'
      : warn
        ? 'bg-status-warning'
        : 'bg-accent'}"
    style="width: {barWidth}%;"
  ></span>
</span>

<style>
  .zavod-clone-pill-pulse {
    animation: zavodClonePillPulse 1.6s ease-in-out infinite;
  }

  @keyframes zavodClonePillPulse {
    0%,
    100% {
      opacity: 1;
    }
    50% {
      opacity: 0.4;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .zavod-clone-pill-pulse {
      animation: none;
    }
  }
</style>
