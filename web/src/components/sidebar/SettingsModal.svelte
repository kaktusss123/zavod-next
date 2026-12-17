<script lang="ts">
  import type { ComponentProps } from "svelte";
  import SettingsModal from "../settings/SettingsModal.svelte";

  type Props = ComponentProps<typeof SettingsModal>;
  let { open = $bindable(false), ...rest }: Props = $props();
</script>

<SettingsModal bind:open {...rest} />
