<script lang="ts">
  import {
    getNodeLucideIcon,
    nodeColorCssVar,
    type NodeColorId,
    type NodeIconId,
  } from "../../lib/nodeIcons.js";
  import Icon from "./Icon.svelte";

  interface Props {
    icon: NodeIconId;
    /** Node palette color; empty or omitted keeps the inherited (neutral) color. */
    color?: NodeColorId | "";
    size?: number;
    dim?: boolean;
    class?: string;
  }

  let { icon, color = "", size = 14, dim = false, class: className = "" }: Props = $props();

  const lucide = $derived(getNodeLucideIcon(icon));
  const sizeRem = $derived(`${size / 16}rem`);
  const colorValue = $derived(nodeColorCssVar(color));
</script>

{#if icon === "apple"}
  <svg
    aria-hidden="true"
    focusable="false"
    viewBox="0 0 16 16"
    fill="currentColor"
    style:width={sizeRem}
    style:height={sizeRem}
    style:color={colorValue}
    class="inline-block shrink-0 align-middle {dim ? 'opacity-50' : ''} {className}"
  >
    <path
      d="M11.18 8.39c-.01-1.45 1.18-2.15 1.24-2.19-.68-.99-1.73-1.12-2.1-1.14-.88-.09-1.74.53-2.19.53-.46 0-1.15-.52-1.89-.5-.96.01-1.86.57-2.36 1.43-1.01 1.75-.26 4.34.72 5.76.48.7 1.05 1.48 1.8 1.45.73-.03 1-.46 1.88-.46.87 0 1.12.46 1.88.45.78-.01 1.27-.7 1.75-1.4.55-.81.78-1.59.79-1.63-.02-.01-1.51-.58-1.52-2.3zM9.74 4.02c.4-.49.67-1.16.6-1.84-.58.02-1.29.39-1.7.87-.37.43-.7 1.12-.61 1.78.65.05 1.31-.33 1.71-.81z"
    />
  </svg>
{:else if lucide}
  <Icon
    name={lucide}
    {size}
    color={colorValue}
    class="shrink-0 {dim ? 'opacity-50' : ''} {className}"
  />
{/if}
