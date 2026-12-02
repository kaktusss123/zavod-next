<script lang="ts">
  import { Dialog } from "bits-ui";
  import { FileCode, X } from "lucide-svelte";
  import type { FileContent } from "../../gen/client.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    open: boolean;
    loading: boolean;
    error: string | null;
    file: FileContent | null;
    requestedPath: string;
    onClose: () => void;
  }

  let { open = $bindable(), loading, error, file, requestedPath, onClose }: Props = $props();

  let lines = $derived(file?.content ? file.content.split("\n") : []);
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 z-40 bg-black/70 backdrop-blur-[1px]" />
    <Dialog.Content
      class="fixed top-1/2 left-1/2 z-50 flex max-h-[82vh] w-full max-w-4xl -translate-x-1/2 -translate-y-1/2 flex-col rounded-lg border border-border-default bg-bg-panel shadow-2xl"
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
