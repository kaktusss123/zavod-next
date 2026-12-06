<script lang="ts">
  import type { Capabilities, Session } from "../../gen/client.js";
  import type { ComposerStore, InputMode } from "../../stores/composer.svelte.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    nodeId: string;
    session: Session;
    sessionStore: SessionStore;
    composer: ComposerStore;
    capabilities?: Capabilities;
    nodeOnline: boolean;
    centered?: boolean;
    isPhone?: boolean;
    textareaEl?: HTMLTextAreaElement | null;
  }

  let {
    nodeId,
    session,
    sessionStore,
    composer,
    capabilities,
    nodeOnline,
    centered = false,
    isPhone = false,
    textareaEl = $bindable(null),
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

  let submitDisabledReason = $derived.by<string | undefined>(() => {
    if (!nodeOnline) return "Unavailable while node is offline";
    if (draft.submitting) return "Sending message...";
    if (draft.outcomeUncertain) {
      return "Resolve or dismiss the uncertain submission first";
    }
    if (draft.text.trim().length === 0 && draft.attachments.length === 0) {
      return "Enter a message or attach a file";
    }
    return undefined;
  });

  let attachDisabledReason = $derived<string | undefined>(
    !nodeOnline
      ? "Unavailable while node is offline"
      : uploading
        ? "Uploading attachment..."
        : undefined,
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
      if (event.repeat || draft.submitting) return;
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

<footer
  data-testid="composer-footer"
  data-centered={centered ? "true" : "false"}
  class="zavod-column-track shrink-0 bg-bg-canvas {centered ? 'py-4' : 'pt-2 pb-[22px]'}"
>
  <div class="zavod-column-shell space-y-2" data-testid="composer-column">
    {#if draft.error || (pending && draft.outcomeUncertain)}
      <div
        role="alert"
        class="flex flex-wrap items-start justify-between gap-2 rounded-md border px-3 py-2 text-xs {draft.outcomeUncertain
          ? 'border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain'
          : 'border-status-danger/35 bg-status-danger-soft text-status-danger'}"
      >
        <div class="min-w-0 flex-1 space-y-1">
          <div class="flex items-center gap-2">
            <Icon name="triangle-alert" size={14} />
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
            <Tooltip
              disabled={nodeOnline && !draft.submitting}
              text={!nodeOnline
                ? "Unavailable while node is offline"
                : "Submission in progress"}
              placement="top"
            >
              <Button
                variant="warning"
                size="xs"
                disabled={!nodeOnline || draft.submitting}
                onclick={() => composer.retryInput(nodeId, session.id)}
              >
                <Icon name="rotate-ccw" size={12} />
                Retry (same ID)
              </Button>
            </Tooltip>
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
            <Icon name="paperclip" size={10} />
            <span>{att.name}</span>
            <button
              type="button"
              onclick={() => composer.removeAttachment(nodeId, session.id, att.id)}
              class="ml-0.5 rounded hover:text-status-danger cursor-pointer"
              aria-label="Remove attachment {att.name}"
            >
              <Icon name="x" size={10} />
            </button>
          </Badge>
        {/each}
      </div>
    {/if}

    <div
      class="rounded-[22px] border border-border-default bg-bg-field px-[11px] pt-[10px] pb-[9px] transition-colors focus-within:border-border-strong"
    >
      <textarea
        bind:this={textareaEl}
        rows={1}
        value={draft.text}
        oninput={(e) => {
          if (draft.submitting) return;
          composer.setDraftText(nodeId, session.id, e.currentTarget.value);
        }}
        onkeydown={handleKeydown}
        readonly={draft.submitting}
        aria-busy={draft.submitting ? "true" : undefined}
        aria-label="Message to agent"
        placeholder={nodeOnline
          ? isBusySession
            ? "Session is running — queue next instruction" +
              (supportsSteer ? " or steer active turn..." : "...")
            : "Send instruction to session (Ctrl/Cmd+Enter)..."
          : "Node is offline. You can edit your draft."}
        class="block w-full [field-sizing:content] min-h-[30px] max-h-[28dvh] overflow-y-auto resize-none bg-transparent px-1.5 pb-1.5 text-[16px] leading-[23.68px] text-text-primary placeholder:text-text-faint focus:outline-none read-only:opacity-60"
      ></textarea>

      <div class="flex flex-wrap items-center justify-between gap-2 pt-3">
        <div class="flex min-w-0 items-center gap-1.5">
          <!-- File attachment -->
          <input
            bind:this={fileInputEl}
            type="file"
            multiple
            class="hidden"
            onchange={handleFileChange}
          />
          <Tooltip
            text={uploading ? "Uploading attachment..." : "Attach file"}
            detail={attachDisabledReason}
            placement="top"
          >
            <button
              type="button"
              disabled={!nodeOnline || uploading}
              onclick={() => fileInputEl?.click()}
              aria-label={uploading ? "Uploading attachment" : "Attach file"}
              class="inline-flex shrink-0 items-center justify-center rounded-full text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-8 w-8'}"
            >
              <Icon name="plus" size={16} />
            </button>
          </Tooltip>

          <!-- Mode selector (strictly capability- and status-driven) -->
          <div class="inline-flex shrink-0 items-center rounded-lg border border-border-subtle bg-bg-panel p-0.5">
            <Tooltip
              disabled={!isBusySession}
              text="Unavailable while a turn is active"
              placement="top"
            >
              <button
                type="button"
                disabled={isBusySession}
                aria-pressed={effectiveMode === "send"}
                onclick={() => composer.setDraftMode(nodeId, session.id, "send")}
                class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {effectiveMode === 'send'
                  ? 'bg-bg-active text-text-primary font-medium'
                  : 'text-text-secondary hover:text-text-primary'}"
              >
                send
              </button>
            </Tooltip>
            <button
              type="button"
              aria-pressed={effectiveMode === "queue"}
              onclick={() => composer.setDraftMode(nodeId, session.id, "queue")}
              class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer {effectiveMode === 'queue'
                ? 'bg-bg-active text-text-primary font-medium'
                : 'text-text-secondary hover:text-text-primary'}"
            >
              queue
            </button>
            {#if supportsSteer}
              <Tooltip
                disabled={isBusySession}
                text="Available only while a turn is active"
                placement="top"
              >
                <button
                  type="button"
                  disabled={!isBusySession}
                  aria-pressed={effectiveMode === "steer"}
                  onclick={() => composer.setDraftMode(nodeId, session.id, "steer")}
                  class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs whitespace-nowrap transition-colors cursor-pointer disabled:cursor-not-allowed disabled:opacity-45 {effectiveMode === 'steer'
                    ? 'bg-accent-soft text-accent font-medium'
                    : 'text-text-secondary hover:text-text-primary'}"
                >
                  steer
                </button>
              </Tooltip>
            {/if}
          </div>
        </div>

        <div class="flex shrink-0 items-center gap-1.5">
          {#if canStop}
            <Tooltip
              text="Stop active run"
              detail={stopping ? "Stopping active run..." : undefined}
              placement="top"
            >
              <button
                type="button"
                disabled={stopping}
                onclick={handleStop}
                aria-label="Stop active run"
                class="inline-flex items-center justify-center rounded-full bg-primary-bg text-primary-fg transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                  ? 'h-11 w-11'
                  : 'h-8 w-8'}"
              >
                <Icon name="square" size={12} filled />
              </button>
            </Tooltip>
          {/if}

          <Tooltip
            text={effectiveMode === "queue"
              ? "Queue message"
              : effectiveMode === "steer"
                ? "Steer active turn"
                : "Send message"}
            detail={submitDisabledReason}
            shortcut="Ctrl+Enter"
            placement="top"
          >
            <button
              type="button"
              disabled={!canSubmit}
              onclick={() => handleSubmit()}
              aria-label={effectiveMode === "queue"
                ? draft.submitting
                  ? "Queueing message"
                  : "Queue message"
                : effectiveMode === "steer"
                  ? draft.submitting
                    ? "Steering active turn"
                    : "Steer active turn"
                  : draft.submitting
                    ? "Sending message"
                    : "Send message"}
              class="inline-flex items-center justify-center rounded-full bg-primary-bg text-primary-fg transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-35 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-8 w-8'}"
            >
              <Icon name="arrow-up" size={16} />
            </button>
          </Tooltip>
        </div>
      </div>
    </div>
  </div>
</footer>
