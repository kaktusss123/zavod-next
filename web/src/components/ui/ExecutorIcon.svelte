<script lang="ts">
  import { getExecutorIconUrl } from "../../lib/executors.js";
  import Icon from "./Icon.svelte";

  interface Props {
    harness: string;
    size?: number;
    class?: string;
  }

  let { harness, size = 14, class: className = "" }: Props = $props();

  const normalizedHarness = $derived(harness.trim().toLowerCase());
  const iconUrl = $derived(getExecutorIconUrl(harness));
  const maskUrl = $derived(iconUrl ? `url(${JSON.stringify(iconUrl)})` : undefined);
</script>

{#if maskUrl}
  <span
    aria-hidden="true"
    data-executor-icon={normalizedHarness}
    style="width: {size}px; height: {size}px;"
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
