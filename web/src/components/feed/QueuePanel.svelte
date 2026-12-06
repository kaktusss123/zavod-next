<script lang="ts">
  import {
    Check,
    ListOrdered,
    Pause,
    Pencil,
    Play,
    Square,
    Trash2,
    X,
  } from "lucide-svelte";
  import type { QueuedMessage, Session } from "../../gen/client.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    session: Session;
    queue: readonly QueuedMessage[];
    sessionStore: SessionStore;
    writeDisabledReason?: string | null;
    stopDisabledReason?: string | null;
  }

  let {
    session,
    queue,
    sessionStore,
    writeDisabledReason = null,
    stopDisabledReason,
  }: Props = $props();

  let canWrite = $derived(writeDisabledReason === null);
  let effectiveStopDisabledReason = $derived(
    stopDisabledReason === undefined ? writeDisabledReason : stopDisabledReason,
  );
  let canStop = $derived(effectiveStopDisabledReason === null);

  let editingId = $state<string | null>(null);
  let editText = $state("");
  let busy = $state(false);
  let error = $state<string | null>(null);
  let stopping = $derived(sessionStore.stopPending);
  let stopBlocked = $derived(stopping || sessionStore.stopPhase === "uncertain");

  let showPanel = $derived(queue.length > 0 || session.queuePaused);

  function startEdit(msg: QueuedMessage): void {
    editingId = msg.id;
    editText = msg.text;
    error = null;
  }

  async function saveEdit(msg: QueuedMessage): Promise<void> {
    const allowsEmptyText = msg.state === "oversized" && (msg.attachments?.length ?? 0) > 0;
    if ((!editText.trim() && !allowsEmptyText) || busy || !canWrite) return;
    busy = true;
    error = null;
    try {
      await sessionStore.updateQueuedMessage(msg.id, editText);
      editingId = null;
    } catch (err) {
      error = err instanceof Error ? err.message : "Failed to update queued message";
    } finally {
      busy = false;
    }
  }

  async function removeItem(msgId: string): Promise<void> {
    if (busy || !canWrite) return;
    busy = true;
    error = null;
    try {
      await sessionStore.deleteQueuedMessage(msgId);
    } catch (err) {
      error = err instanceof Error ? err.message : "Failed to delete queued message";
    } finally {
      busy = false;
    }
  }

  async function handleResume(): Promise<void> {
    if (busy || !canWrite) return;
    busy = true;
    error = null;
    try {
      await sessionStore.resumeQueue();
    } catch (err) {
      error = err instanceof Error ? err.message : "Failed to resume queue";
    } finally {
      busy = false;
    }
  }

  async function handleStop(): Promise<void> {
    if (stopBlocked || !canStop) return;
    error = null;
    await sessionStore.stop();
  }
</script>

{#if showPanel}
  <section class="zavod-column-track border-t border-border-subtle bg-bg-panel/90 py-2">
    <div class="zavod-column-shell space-y-2">
      <div class="flex items-center justify-between gap-2">
        <div class="flex items-center gap-2 text-[11px] font-medium text-text-secondary">
          <ListOrdered class="h-3.5 w-3.5 text-text-muted" />
          <span>Queue ({queue.length})</span>
          {#if session.queuePaused}
            <Badge tone="warning">
              <Pause class="h-2.5 w-2.5" />
              paused
            </Badge>
          {/if}
        </div>

        <div class="flex items-center gap-1.5">
          {#if session.queuePaused}
            <Tooltip
              disabled={canWrite && !busy}
              text={writeDisabledReason ??
                "Waiting for the current operation to finish"}
              placement="top"
            >
              <Button
                variant="warning"
                size="xs"
                disabled={!canWrite || busy}
                onclick={handleResume}
              >
                <Play class="h-3 w-3" />
                Resume queue
              </Button>
            </Tooltip>
          {/if}

          {#if session.status === "running" || session.status === "stopping" || session.status === "waiting_input"}
            <Tooltip
              disabled={canStop && !stopBlocked}
              text={effectiveStopDisabledReason ??
                (sessionStore.stopPhase === "uncertain"
                  ? "Сначала сверьте состояние сессии или скройте предупреждение об остановке"
                  : "Остановка процесса сессии…")}
              placement="top"
            >
              <Button
                variant="danger"
                size="xs"
                disabled={!canStop || stopBlocked}
                onclick={handleStop}
              >
                <Square class="h-3 w-3" />
                Stop
              </Button>
            </Tooltip>
          {/if}
        </div>
      </div>

      {#if error}
        <div class="rounded border border-status-danger/30 bg-status-danger-soft px-2.5 py-1.5 text-[11px] text-status-danger">
          {error}
        </div>
      {/if}

      {#if queue.length > 0}
        <div class="space-y-1.5">
          {#each queue as msg (msg.id)}
            <div class="rounded-md border border-border-subtle bg-bg-surface px-2.5 py-2">
              {#if editingId === msg.id && msg.state !== "blocked"}
                <form
                  onsubmit={(e) => {
                    e.preventDefault();
                    void saveEdit(msg);
                  }}
                  class="space-y-1.5"
                >
                  <textarea
                    rows="2"
                    bind:value={editText}
                    class="w-full rounded border border-accent bg-bg-panel px-2 py-1 text-xs text-text-primary focus:outline-none"
                  ></textarea>
                  <div class="flex items-center justify-end gap-1.5">
                    <Button variant="ghost" size="xs" onclick={() => (editingId = null)}>
                      <X class="h-3 w-3" />
                      Cancel
                    </Button>
                    <Button type="submit" variant="primary" size="xs" disabled={busy}>
                      <Check class="h-3 w-3" />
                      Save v{msg.version + 1}
                    </Button>
                  </div>
                </form>
              {:else}
                <div class="flex items-start justify-between gap-2">
                  <div class="min-w-0 flex-1 space-y-1">
                    <div class="flex items-center gap-1.5">
                      <Badge tone="neutral" mono>#{msg.position}</Badge>
                      <Badge
                        tone={msg.state === "uncertain"
                          ? "uncertain"
                          : msg.state === "dispatching"
                            ? "running"
                            : msg.state === "paused" || msg.state === "blocked" || msg.state === "oversized"
                              ? "warning"
                              : "neutral"}
                      >
                        {msg.state}
                      </Badge>
                      <span class="font-mono text-[10px] text-text-faint">v{msg.version}</span>
                    </div>
                    <p class="whitespace-pre-wrap break-words text-xs text-text-primary">
                      {msg.text}
                    </p>
                    {#if msg.state === "blocked"}
                      <p class="text-[11px] text-status-warning">
                        Attachment verification failed. Copy the text into a new message and upload the attachments again.
                      </p>
                    {:else if msg.state === "oversized"}
                      <p class="text-[11px] text-status-warning">
                        This message exceeds the request size limit. Shorten the text, or send a new message with fewer attachments.
                      </p>
                    {/if}
                  </div>

                  {#if canWrite && msg.state !== "dispatching"}
                    <div class="flex shrink-0 items-center gap-0.5">
                      {#if msg.state !== "blocked"}
                        <Tooltip text="Edit queued message" placement="top">
                          <Button
                            variant="ghost"
                            size="xs"
                            onclick={() => startEdit(msg)}
                            aria-label="Edit queued message"
                          >
                            <Pencil class="h-3 w-3" />
                          </Button>
                        </Tooltip>
                      {/if}
                      <Tooltip text="Delete queued message" placement="top">
                        <Button
                          variant="ghost"
                          size="xs"
                          onclick={() => removeItem(msg.id)}
                          disabled={busy}
                          aria-label="Delete queued message"
                        >
                          <Trash2 class="h-3 w-3 text-status-danger" />
                        </Button>
                      </Tooltip>
                    </div>
                  {/if}
                </div>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    </div>
  </section>
{/if}
