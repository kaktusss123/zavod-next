<script lang="ts">
  import {
    getExecutorColorIconUrl,
    getExecutorIconUrl,
  } from "../../lib/executors.js";
  import Icon from "./Icon.svelte";

  interface Props {
    harness: string;
    size?: number;
    variant?: "color" | "status";
    class?: string;
  }

  let {
    harness,
    size = 14,
    variant = "color",
    class: className = "",
  }: Props = $props();

  const normalizedHarness = $derived(harness.trim().toLowerCase());
  const colorIconUrl = $derived(getExecutorColorIconUrl(harness));
  const statusIconUrl = $derived(getExecutorIconUrl(harness));
  const maskUrl = $derived(
    statusIconUrl ? `url(${JSON.stringify(statusIconUrl)})` : undefined,
  );
</script>

{#if variant === "color" && colorIconUrl}
  <img
    src={colorIconUrl}
    alt=""
    aria-hidden="true"
    draggable="false"
    data-executor-icon={normalizedHarness}
    data-executor-variant="color"
    style="width: {size / 16}rem; height: {size / 16}rem;"
    class="inline-block shrink-0 select-none object-contain {className}"
  />
{:else if maskUrl}
  <span
    aria-hidden="true"
    data-executor-icon={normalizedHarness}
    data-executor-variant="status"
    style="width: {size / 16}rem; height: {size / 16}rem;"
    style:--zavod-executor-mask={maskUrl}
    class="zavod-executor-mark inline-block shrink-0 {className}"
  ></span>
{:else}
  <Icon name="terminal" {size} class={className} />
{/if}

<style>
  .zavod-executor-mark {
    background-color: currentColor;
    -webkit-mask-image: var(--zavod-executor-mask);
    mask-image: var(--zavod-executor-mask);
    -webkit-mask-repeat: no-repeat;
    mask-repeat: no-repeat;
    -webkit-mask-position: center;
    mask-position: center;
    -webkit-mask-size: contain;
    mask-size: contain;
  }
</style>
