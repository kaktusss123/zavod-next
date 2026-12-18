<script lang="ts">
  import { getIconComponent, type IconName } from "../../lib/icons.js";

  interface Props {
    name: IconName;
    size?: number;
    strokeWidth?: number;
    filled?: boolean;
    rotate?: 0 | 90 | 180 | 270;
    class?: string;
    decorative?: boolean;
    /** CSS stroke color; defaults to currentColor. */
    color?: string | null;
  }

  let {
    name,
    size = 16,
    strokeWidth = 1.75,
    filled = false,
    rotate = 0,
    class: className = "",
    decorative = true,
    color = null,
  }: Props = $props();

  let IconComponent = $derived(getIconComponent(name));

  let rotateClass = $derived(
    rotate === 90
      ? "rotate-90"
      : rotate === 180
        ? "rotate-180"
        : rotate === 270
          ? "-rotate-90"
          : "",
  );
  let sizeRem = $derived(`${size / 16}rem`);
</script>

<IconComponent
  size={sizeRem}
  {strokeWidth}
  color={color ?? "currentColor"}
  fill={filled ? "currentColor" : "none"}
  aria-hidden={decorative ? "true" : undefined}
  focusable="false"
  data-icon={name}
  data-rotate={rotate !== 0 ? String(rotate) : undefined}
  class="shrink-0 transition-transform duration-150 {rotateClass} {className}"
/>
