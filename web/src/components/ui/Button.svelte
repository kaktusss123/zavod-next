<script lang="ts">
  import type { Snippet } from "svelte";
  import type { HTMLButtonAttributes } from "svelte/elements";

  type Variant = "primary" | "secondary" | "ghost" | "danger" | "warning";
  type Size = "xs" | "sm" | "md";

  interface Props extends HTMLButtonAttributes {
    variant?: Variant;
    size?: Size;
    pill?: boolean;
    children: Snippet;
  }

  let {
    variant = "secondary",
    size = "sm",
    pill = false,
    type = "button",
    class: className = "",
    children,
    ...rest
  }: Props = $props();

  const variantClasses: Record<Variant, string> = {
    primary:
      "bg-primary-bg text-primary-fg hover:bg-primary-bg-hover border-transparent font-medium",
    secondary:
      "bg-bg-elevated text-text-primary hover:bg-bg-elevated-hover border-border-default",
    ghost:
      "bg-transparent text-text-secondary hover:text-text-primary hover:bg-bg-hover border-transparent",
    danger:
      "bg-status-danger-soft text-status-danger-text hover:bg-status-danger/20 border-status-danger-border",
    warning:
      "bg-status-warning-soft text-status-warning-text hover:bg-status-warning/20 border-status-warning-border",
  };

  const sizeClasses: Record<Size, string> = {
    xs: "h-6 px-2 text-[0.6875rem] gap-1",
    sm: "h-7 px-2.5 text-xs gap-1.5",
    md: "h-8 px-3 text-xs gap-1.5",
  };

  const radiusClass = $derived(
    pill ? "rounded-full" : size === "xs" ? "rounded-sm" : "rounded-md",
  );
</script>

<button
  {type}
  class="inline-flex items-center justify-center border transition-colors cursor-pointer disabled:opacity-45 disabled:cursor-not-allowed {variantClasses[variant]} {sizeClasses[size]} {radiusClass} {className}"
  {...rest}
>
  {@render children()}
</button>
