<script lang="ts">
  import {
    AlertTriangle,
    Compass,
    ListPlus,
    Paperclip,
    RotateCcw,
    Send,
    Square,
    X,
  } from "lucide-svelte";
  import type { Capabilities, Session } from "../../gen/client.js";
  import type { ComposerStore, InputMode } from "../../stores/composer.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";

  interface Props {
    nodeId: string;
    session: Session;
    sessionStore: SessionStore;
    composer: ComposerStore;
    capabilities?: Capabilities;
    nodeOnline: boolean;
  }

  let {
    nodeId,
    session,
    sessionStore,
    composer,
    capabilities,
    nodeOnline,
  }: Props = $props();

  let fileInputEl = $state<HTMLInputElement | null>(null);
  let uploading = $state(false);
  let uploadError = $state<string | null>(null);
  let stopping = $state(false);

  let draft = $derived(composer.getDraft(nodeId, session.id));
  let supportsSteer = $derived(Boolean(capabilities?.supportsSteer));
  let isBusySession = $derived(
    session.status === "running" ||
      session.status === "stopping" ||
      session.status === "waiting_input",
  );
  let canStop = $derived(
    nodeOnline &&
      (sessionStore.restarting ||
        session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );

  // Respect both harness capabilities and active turn state to avoid 409 conflicts.
  let effectiveMode = $derived.by<InputMode>(() => {
    if (isBusySession) {
      if (draft.mode === "steer" && supportsSteer) return "steer";
      return "queue";
    }
    if (draft.mode === "steer") return "send";
    return draft.mode;
  });

  let canSubmit = $derived(
    nodeOnline &&
      !draft.submitting &&
      !draft.outcomeUncertain &&
      (draft.text.trim().length > 0 || draft.attachments.length > 0),
  );

  let pending = $derived(draft.pendingSubmission);

  let draftDiffersFromPending = $derived.by(() => {
    if (!pending) return false;
    if (effectiveMode !== pending.mode || draft.text !== pending.text) {
      return true;
    }
    if (draft.attachments.length !== pending.attachments.length) {
      return true;
    }
    return draft.attachments.some(
      (att, idx) => att.id !== pending.attachments[idx]?.id,
    );
  });

  function summarizePendingText(text: string): string {
    const collapsed = text.replace(/\s+/g, " ").trim();
    if (collapsed.length <= 72) return collapsed;
    return `${collapsed.slice(0, 69)}...`;
  }

  async function handleSubmit(overrideMode?: InputMode): Promise<void> {
    if (!canSubmit) return;
    const mode = overrideMode ?? effectiveMode;
    if (mode === "steer" && (!supportsSteer || !isBusySession)) return;
    if (mode === "send" && isBusySession) return;
    await composer.submitInput(nodeId, session.id, mode);
  }

  async function handleStop(): Promise<void> {
    if (!canStop || stopping) return;
    stopping = true;
    try {
      await sessionStore.stop();
    } finally {
      stopping = false;
    }
  }

  function handleKeydown(event: KeyboardEvent): void {
    if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
      event.preventDefault();
      void handleSubmit();
    }
  }

  async function handleFileChange(event: Event): Promise<void> {
    const input = event.currentTarget as HTMLInputElement;
    const files = input.files;
    if (!files || files.length === 0) return;
    const targetNodeId = nodeId;
    const sessionId = session.id;

    uploading = true;
    uploadError = null;
    try {
      for (const file of Array.from(files)) {
        await composer.uploadAttachment(targetNodeId, sessionId, file);
      }
    } catch (err) {
      uploadError = err instanceof Error ? err.message : "Upload failed";
    } finally {
      uploading = false;
      input.value = "";
    }
  }
</script>

<footer class="border-t border-border-subtle bg-bg-panel px-3 py-2.5 xl:px-4 xl:py-3">
  <div class="mx-auto max-w-4xl space-y-2">
    {#if draft.error || (pending && draft.outcomeUncertain)}
      <div
        role="alert"
        class="flex flex-wrap items-start justify-between gap-2 rounded-md border px-3 py-2 text-xs {draft.outcomeUncertain
          ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
          : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
      >
        <div class="min-w-0 flex-1 space-y-1">
          <div class="flex items-center gap-2">
            <AlertTriangle class="h-3.5 w-3.5 shrink-0" />
            <span>
              {draft.error ?? "Pending submission requires confirmation"}
              {#if pending}
                <code class="ml-1 text-[10px] opacity-85">
                  cmd={pending.commandId}
                </code>
              {/if}
            </span>
          </div>

          {#if pending}
            <div class="pl-5 text-[11px] opacity-90">
              <span class="font-mono uppercase">{pending.mode}</span>
              {#if pending.text.trim()}
                <span class="mx-1">·</span>
                <span>"{summarizePendingText(pending.text)}"</span>
              {/if}
              {#if pending.attachments.length > 0}
                <span class="mx-1">·</span>
                <span>
                  {pending.attachments.length}
                  {pending.attachments.length === 1 ? "attachment" : "attachments"}
                </span>
              {/if}
            </div>
          {/if}

          {#if draft.outcomeUncertain && pending}
            <p class="pl-5 text-[11px] opacity-90">
              {#if draftDiffersFromPending}
                Retry or dismiss the previous submission before sending your draft. Retrying sends the original message and keeps your edits.
              {:else}
                Retry with the same command ID to avoid duplicates, or dismiss to abandon the retry.
              {/if}
            </p>
          {/if}
        </div>

        <div class="flex shrink-0 items-center gap-1.5">
          {#if pending}
            <Button
              variant="warning"
              size="xs"
              disabled={!nodeOnline || draft.submitting}
              onclick={() => composer.retryInput(nodeId, session.id)}
            >
              <RotateCcw class="h-3 w-3" />
              Retry (same ID)
            </Button>
          {/if}
          <Button
            variant="ghost"
            size="xs"
            disabled={draft.submitting}
            onclick={() => composer.discardPendingSubmission(nodeId, session.id)}
          >
            Dismiss
          </Button>
        </div>
      </div>
    {/if}

    {#if uploadError}
      <div class="rounded border border-status-danger/30 bg-status-danger-soft px-2.5 py-1.5 text-[11px] text-status-danger">
        {uploadError}
      </div>
    {/if}

    {#if draft.attachments.length > 0}
      <div class="flex flex-wrap gap-1.5">
        {#each draft.attachments as att (att.id)}
          <Badge tone="neutral" mono>
            <Paperclip class="h-2.5 w-2.5" />
            <span>{att.name}</span>
            <button
              type="button"
              onclick={() => composer.removeAttachment(nodeId, session.id, att.id)}
              class="ml-0.5 rounded hover:text-status-danger cursor-pointer"
              aria-label="Remove attachment {att.name}"
            >
              <X class="h-2.5 w-2.5" />
            </button>
          </Badge>
        {/each}
      </div>
    {/if}

    <div class="rounded-lg border border-border-default bg-bg-surface focus-within:border-accent">
      <textarea
        rows="3"
        value={draft.text}
        oninput={(e) =>
          composer.setDraftText(nodeId, session.id, e.currentTarget.value)}
        onkeydown={handleKeydown}
        disabled={draft.submitting}
        placeholder={nodeOnline
          ? isBusySession
            ? "Session is running — queue next instruction" +
              (supportsSteer ? " or steer active turn..." : "...")
            : "Send instruction to session (Ctrl/Cmd+Enter)..."
          : "Node is offline. You can edit your draft."}
        class="w-full resize-none bg-transparent px-3 pt-2.5 pb-1.5 text-[13px] text-text-primary placeholder:text-text-faint focus:outline-none disabled:opacity-50"
      ></textarea>

      <div class="flex items-center justify-between gap-1.5 border-t border-border-subtle/70 px-2 py-1.5 xl:px-2.5">
        <div class="flex min-w-0 items-center gap-1 xl:gap-1.5">
          <!-- File attachment -->
          <input
            bind:this={fileInputEl}
            type="file"
            multiple
            class="hidden"
            onchange={handleFileChange}
          />
          <Button
            variant="ghost"
            size="xs"
            class="shrink-0 px-1.5! xl:px-2!"
            disabled={!nodeOnline || uploading}
            onclick={() => fileInputEl?.click()}
            title="Attach file to session uploads"
            aria-label={uploading ? "Uploading attachment" : "Attach file"}
          >
            <Paperclip class="h-3.5 w-3.5" />
            <span class="hidden xl:inline">{uploading ? "Uploading..." : "Attach"}</span>
          </Button>

          <!-- Mode selector (strictly capability- and status-driven) -->
          <div class="inline-flex shrink-0 items-center rounded-md border border-border-subtle bg-bg-panel p-0.5">
            <button
              type="button"
              disabled={isBusySession}
              title={isBusySession
                ? "Session is running — use queue or steer"
                : "Send immediately"}
              onclick={() => composer.setDraftMode(nodeId, session.id, "send")}
              class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 xl:px-2 {effectiveMode === 'send'
                ? 'bg-bg-active text-text-primary font-medium'
                : 'text-text-muted hover:text-text-secondary'}"
            >
              <Send class="h-2.5 w-2.5 shrink-0" />
              send
            </button>
            <button
              type="button"
              onclick={() => composer.setDraftMode(nodeId, session.id, "queue")}
              class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] whitespace-nowrap transition-colors cursor-pointer xl:px-2 {effectiveMode === 'queue'
                ? 'bg-bg-active text-text-primary font-medium'
                : 'text-text-muted hover:text-text-secondary'}"
            >
              <ListPlus class="h-2.5 w-2.5 shrink-0" />
              queue
            </button>
            {#if supportsSteer}
              <button
                type="button"
                disabled={!isBusySession}
                title={!isBusySession
                  ? "Steer is available while a turn is running"
                  : "Steer active turn"}
                onclick={() => composer.setDraftMode(nodeId, session.id, "steer")}
                class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 xl:px-2 {effectiveMode === 'steer'
                  ? 'bg-accent-soft text-accent font-medium'
                  : 'text-text-muted hover:text-text-secondary'}"
              >
                <Compass class="h-2.5 w-2.5 shrink-0" />
                steer
              </button>
            {/if}
          </div>
        </div>

        <div class="flex shrink-0 items-center gap-1 xl:gap-1.5">
          {#if canStop}
            <Button
              variant="danger"
              size="xs"
              class="whitespace-nowrap"
              disabled={stopping}
              onclick={handleStop}
            >
              <Square class="h-3 w-3 shrink-0" />
              Stop
            </Button>
          {/if}

          <Button
            variant="primary"
            size="sm"
            class="whitespace-nowrap"
            disabled={!canSubmit}
            onclick={() => handleSubmit()}
          >
            {#if effectiveMode === "queue"}
              <ListPlus class="h-3.5 w-3.5 shrink-0" />
              {draft.submitting ? "Queueing..." : "Queue"}
            {:else if effectiveMode === "steer"}
              <Compass class="h-3.5 w-3.5 shrink-0" />
              {draft.submitting ? "Steering..." : "Steer"}
            {:else}
              <Send class="h-3.5 w-3.5 shrink-0" />
              {draft.submitting ? "Sending..." : "Send"}
            {/if}
          </Button>
        </div>
      </div>
    </div>
  </div>
</footer>
