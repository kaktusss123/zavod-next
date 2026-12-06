<script lang="ts">
  import { Dialog } from "bits-ui";
  import { FileCode, X } from "lucide-svelte";
  import { tick } from "svelte";
  import type { FileContent } from "../../gen/client.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    open: boolean;
    loading: boolean;
    error: string | null;
    file: FileContent | null;
    requestedPath: string;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open,
    loading,
    error,
    file,
    requestedPath,
    onClose,
    onAfterClose,
  }: Props = $props();

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);

  let lines = $derived(file?.content ? file.content.split("\n") : []);

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      data-testid="file-viewer-backdrop"
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-black/70 backdrop-blur-[1px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      aria-describedby={undefined}
      data-testid="file-viewer-modal"
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[min(82dvh,calc(100dvh_-_24px))] w-[min(56rem,calc(100vw_-_24px))] -translate-x-1/2 -translate-y-1/2 flex-col rounded-lg border border-border-default bg-bg-panel shadow-2xl"
    >
      <div class="flex items-center justify-between gap-3 border-b border-border-subtle px-4 py-3">
        <div class="flex min-w-0 items-center gap-2">
          <FileCode class="h-4 w-4 shrink-0 text-accent" />
          <Dialog.Title class="truncate font-mono text-xs font-medium text-text-primary">
            {file?.path ?? requestedPath}
          </Dialog.Title>
          {#if file}
            <Badge tone="neutral" mono>{file.sizeBytes} B</Badge>
            {#if file.truncated}
              <Badge tone="warning">truncated</Badge>
            {/if}
            {#if file.binary}
              <Badge tone="neutral">binary</Badge>
            {/if}
          {/if}
        </div>
        <Dialog.Close
          bind:ref={closeButtonEl}
          class="rounded p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary"
          aria-label="Close file viewer"
        >
          <X class="h-4 w-4" />
        </Dialog.Close>
      </div>

      <div class="flex-1 overflow-auto bg-bg-code p-3 font-mono text-xs leading-5">
        {#if loading}
          <div class="py-8 text-center text-text-muted">Loading file...</div>
        {:else if error}
          <div class="rounded border border-status-danger/30 bg-status-danger-soft p-3 text-status-danger">
            {error}
          </div>
        {:else if file?.binary}
          <div class="py-8 text-center text-text-muted">
            Binary file ({file.sizeBytes} bytes) cannot be previewed as text.
          </div>
        {:else if file}
          <table class="w-full border-collapse">
            <tbody>
              {#each lines as line, idx (idx)}
                <tr class="hover:bg-bg-hover/40">
                  <td class="w-12 select-none pr-3 text-right align-top text-text-faint">
                    {idx + 1}
                  </td>
                  <td class="whitespace-pre text-text-primary">{line}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
