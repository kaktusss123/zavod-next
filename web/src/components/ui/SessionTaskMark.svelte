<script lang="ts">
  import type { Schemas } from "../../gen/client.js";
  import AtlassianMark from "./AtlassianMark.svelte";
  import Icon from "./Icon.svelte";

  let { task, size = 14 }: { task: Schemas["SessionTask"]; size?: number } = $props();
</script>

{#if task.source === "jira"}
  <AtlassianMark product="jira" {size} class="text-accent" />
{:else}
  <Icon name="circle-dot" {size} class="shrink-0 text-accent" />
{/if}
