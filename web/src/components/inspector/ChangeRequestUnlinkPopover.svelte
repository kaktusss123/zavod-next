<script lang="ts">
  import { Popover } from "bits-ui";
  import Unlink2 from "lucide-svelte/icons/unlink-2";
  import {
    CHANGE_REQUEST_SOURCE_LABELS,
    formatChangeRequestNumber,
    type ChangeRequest,
    type ChangeRequestEditor,
  } from "../../lib/crq.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  let { crq, editor }: { crq: ChangeRequest; editor: ChangeRequestEditor } = $props();
  const id = $props.id();
  const label = $derived(`Отвязать ${crq.repoPath} ${formatChangeRequestNumber(crq)} от сессии`);
  let trigger = $state<HTMLButtonElement | null>(null);
  let open = $state(false);
  let pending = $state(false);
  let error = $state("");
  let outside = false;

  async function unlink(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (pending || editor.disabledReason) return;
    error = "";
    pending = true;
    try {
      await editor.unlink(crq);
      open = false;
    } catch (err) {
      error = err instanceof Error ? err.message : "Не удалось отвязать запрос. Попробуйте ещё раз.";
    } finally {
      pending = false;
    }
  }
</script>

<Tooltip text={label} detail={editor.disabledReason ?? CHANGE_REQUEST_SOURCE_LABELS[crq.source]} placement="left" disabled={open}>
  <Popover.Root bind:open onOpenChange={(next) => {
    if (next) {
      error = "";
      outside = false;
    }
  }}>
    <Popover.Trigger
      bind:ref={trigger}
      type="button"
      aria-label={label}
      disabled={!!editor.disabledReason}
      class="inline-flex size-6 cursor-pointer items-center justify-center rounded text-text-muted opacity-70 transition-opacity group-hover/crq:opacity-100 hover:bg-bg-hover hover:text-text-primary focus-visible:opacity-100 data-[state=open]:bg-bg-active data-[state=open]:opacity-100 active:bg-bg-active disabled:cursor-not-allowed disabled:opacity-40 pointer-coarse:size-11 pointer-coarse:opacity-100"
    >
      <Unlink2 size={13} />
    </Popover.Trigger>
    <Popover.Portal>
      <Popover.Content
        side="bottom"
        align="end"
        sideOffset={6}
        collisionPadding={8}
        role="dialog"
        aria-labelledby="{id}-title"
        aria-describedby="{id}-description"
        onInteractOutside={(event) => { outside = !trigger?.contains(event.target as Node); }}
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          if (outside) return;
          restoreFocusWithoutTooltip(
            trigger?.isConnected
              ? trigger
              : document.querySelector<HTMLElement>('[data-testid="workspace-attach-toggle"]') ??
                document.querySelector<HTMLElement>('[data-testid="details-toggle-btn"]'),
          );
        }}
        style="z-index: var(--zavod-z-menu);"
        class="z-[var(--zavod-z-menu)] max-h-[var(--bits-popover-content-available-height,calc(100dvh-1rem))] w-[min(21rem,calc(100vw-1rem))] overflow-y-auto rounded-xl border border-border-default bg-bg-surface p-3 text-text-primary shadow-popover focus:outline-none"
      >
        <form class="space-y-2 [overflow-wrap:anywhere]" onsubmit={unlink}>
          <h3 id="{id}-title" class="text-sm font-semibold">{label}?</h3>
          <p id="{id}-description" class="text-xs text-text-secondary">
            Связь исчезнет только в этой сессии. Сам запрос останется без изменений.
          </p>
          {#if error || editor.disabledReason}
            <div role="alert" class="text-xs text-status-danger-text">{editor.disabledReason ?? error}</div>
          {/if}
          <div class="flex justify-end gap-2 pt-1">
            <Button variant="ghost" size="md" class="pointer-coarse:min-h-11" onclick={() => (open = false)}>
              {pending ? "Закрыть" : "Отмена"}
            </Button>
            <Button type="submit" variant="primary" size="md" class="pointer-coarse:min-h-11" disabled={pending || !!editor.disabledReason}>
              {pending ? "Отвязка…" : "Отвязать"}
            </Button>
          </div>
        </form>
      </Popover.Content>
    </Popover.Portal>
  </Popover.Root>
</Tooltip>
