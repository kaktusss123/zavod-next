<script lang="ts">
  import type { Snippet } from "svelte";

  type Tone =
    | "neutral"
    | "accent"
    | "online"
    | "running"
    | "waiting"
    | "warning"
    | "uncertain"
    | "danger";

  interface Props {
    tone?: Tone;
    mono?: boolean;
    class?: string;
    title?: string;
    children: Snippet;
  }

  let {
    tone = "neutral",
    mono = false,
    class: className = "",
    title,
    children,
  }: Props = $props();

  const toneClasses: Record<Tone, string> = {
    neutral: "bg-bg-elevated text-text-secondary border-border-subtle",
    accent: "bg-accent-soft text-accent border-accent/25",
    online: "bg-status-online-soft text-status-online border-status-online/25",
    running: "bg-status-running-soft text-status-running border-status-running/25",
    waiting: "bg-status-waiting-soft text-status-waiting border-status-waiting/25",
    warning: "bg-status-warning-soft text-status-warning border-status-warning/25",
    uncertain: "bg-status-uncertain-soft text-status-uncertain border-status-uncertain/30",
    danger: "bg-status-danger-soft text-status-danger border-status-danger/25",
  };
</script>

<span
  {title}
  class="inline-flex items-center gap-1 rounded border px-1.5 py-0.5 text-[0.6875rem] leading-none font-medium whitespace-nowrap {toneClasses[tone]} {mono ? 'font-mono' : ''} {className}"
>
  {@render children()}
</span>
