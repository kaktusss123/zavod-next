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
    children: Snippet;
  }

  let {
    tone = "neutral",
    mono = false,
    class: className = "",
    children,
  }: Props = $props();

  const toneClasses: Record<Tone, string> = {
    neutral: "bg-bg-elevated text-text-secondary border-border-subtle",
    accent: "bg-accent-soft text-accent-text border-accent-border",
    online: "bg-status-online-soft text-status-online-text border-status-online-border",
    running: "bg-status-running-soft text-status-running-text border-status-running-border",
    waiting: "bg-status-waiting-soft text-status-waiting-text border-status-waiting-border",
    warning: "bg-status-warning-soft text-status-warning-text border-status-warning-border",
    uncertain: "bg-status-uncertain-soft text-status-uncertain-text border-status-uncertain-border",
    danger: "bg-status-danger-soft text-status-danger-text border-status-danger-border",
  };
</script>

<span
  class="inline-flex items-center gap-1 rounded-sm border px-1.5 py-0.5 text-[0.6875rem] leading-none font-medium whitespace-nowrap {toneClasses[tone]} {mono ? 'font-mono' : ''} {className}"
>
  {@render children()}
</span>
