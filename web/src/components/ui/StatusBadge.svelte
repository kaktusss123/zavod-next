<script lang="ts">
  import type { Schemas } from "../../gen/client.js";
  import Badge from "./Badge.svelte";

  type SessionStatus = Schemas["SessionStatus"];

  interface Props {
    status: SessionStatus | "uncertain";
    compact?: boolean;
  }

  let { status, compact = false }: Props = $props();

  const config: Record<
    SessionStatus | "uncertain",
    { label: string; tone: "neutral" | "running" | "waiting" | "warning" | "uncertain" | "danger"; dot: string; pulse?: boolean }
  > = {
    idle: { label: "idle", tone: "neutral", dot: "bg-text-muted" },
    running: { label: "running", tone: "running", dot: "bg-status-running", pulse: true },
    stopping: { label: "stopping", tone: "warning", dot: "bg-status-warning", pulse: true },
    waiting_input: { label: "waiting", tone: "waiting", dot: "bg-status-waiting" },
    interrupted: { label: "interrupted", tone: "warning", dot: "bg-status-warning" },
    error: { label: "error", tone: "danger", dot: "bg-status-danger" },
    uncertain: { label: "uncertain", tone: "uncertain", dot: "bg-status-uncertain" },
  };

  let meta = $derived(config[status] ?? config.interrupted);
</script>

<Badge tone={meta.tone}>
  <span
    class="inline-block h-1.5 w-1.5 rounded-full {meta.dot} {meta.pulse ? 'animate-pulse' : ''}"
  ></span>
  {#if !compact}
    <span>{meta.label}</span>
  {/if}
</Badge>
