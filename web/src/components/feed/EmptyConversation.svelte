<script lang="ts">
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    isPhone: boolean;
    reserveScrollbar: boolean;
    onOpenCreate: (triggerEl: HTMLElement | null) => void;
    onOpenPeers: (triggerEl: HTMLElement | null) => void;
  }

  let { isPhone, reserveScrollbar, onOpenCreate, onOpenPeers }: Props = $props();
</script>

<!-- New conversation empty state: centered inside the exact same reading/input column -->
<div
  data-testid="empty-conversation-region"
  class="zavod-column-track flex min-h-0 flex-1 flex-col overflow-y-auto py-6 {reserveScrollbar
    ? 'zavod-scroll-region'
    : ''}"
>
  <div
    data-testid="empty-conversation-column"
    class="zavod-column-shell my-auto rounded-[22px] border border-border-default bg-bg-field p-5"
  >
    <div class="space-y-1.5">
      <h2 class="text-[15px] font-medium text-text-primary">
        Start a new task session
      </h2>
      <p class="text-sm leading-relaxed text-text-secondary">
        Pick a target node, harness, model, and project directories, or select an existing session from the sidebar.
      </p>
    </div>
    <div class="mt-4 flex flex-wrap items-center gap-2">
      <Button
        variant="primary"
        size="md"
        class={isPhone ? "min-h-[44px] px-4" : ""}
        onclick={(e) => onOpenCreate(e.currentTarget)}
      >
        <Icon name="plus" size={15} />
        New task session
      </Button>
      <Button
        variant="secondary"
        size="md"
        class={isPhone ? "min-h-[44px] px-4" : ""}
        onclick={(e) => onOpenPeers(e.currentTarget)}
      >
        <Icon name="server" size={15} />
        Nodes &amp; peers
      </Button>
    </div>
  </div>
</div>
