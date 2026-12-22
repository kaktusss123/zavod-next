<script lang="ts">
  import { getContext, onDestroy } from "svelte";
  import type { AttachmentRef } from "../../gen/client.js";
  import {
    feedDisplayPrefsContext,
    type FeedDisplayPrefsReader,
  } from "../../lib/visualization.js";
  import { ClipboardCopyController } from "../../lib/clipboardCopy.svelte.js";
  import {
    formatMessageTime,
    hasDeliveryIssueNotice,
    resolveUserMessageDeliveryView,
    type DeliveryNoticeTone,
    type UserBubbleVariant,
  } from "../../lib/deliveryPresentation.js";
  import { getLocalDayStartMs } from "../../lib/localDay.svelte.js";
  import type {
    TurnRuntimeSettingsSnapshot,
    TurnStatus,
    XRayMessage,
  } from "../../lib/xray.js";
  import Badge from "../ui/Badge.svelte";
  import Icon from "../ui/Icon.svelte";
  import TurnSettingsPanel from "./TurnSettingsPanel.svelte";

  interface Props {
    segmentId: string;
    message: XRayMessage;
    turnStatus?: TurnStatus;
    turnRuntimeSettings?: TurnRuntimeSettingsSnapshot;
    isPrimaryTurnMessage?: boolean;
    turnHasAgentActivity?: boolean;
    resolveAttachmentUrl?: (att: AttachmentRef) => string | null;
    onPreviewAttachment?: (att: AttachmentRef, triggerEl: HTMLElement | null) => void;
    onForkMessage?: (message: XRayMessage, triggerEl: HTMLElement | null) => void;
  }

  let {
    segmentId,
    message,
    turnStatus,
    turnRuntimeSettings,
    isPrimaryTurnMessage = false,
    turnHasAgentActivity = false,
    resolveAttachmentUrl,
    onPreviewAttachment,
    onForkMessage,
  }: Props = $props();

  let brokenThumbs = $state<Record<string, true>>({});

  function isRasterImageAttachment(att: AttachmentRef): boolean {
    if (att.mimeType && /^image\/(?:png|jpe?g|webp|gif|bmp|avif)$/i.test(att.mimeType)) {
      return true;
    }
    return /\.(?:png|jpe?g|webp|gif|bmp|avif)$/i.test(att.name);
  }

  const clipboard = new ClipboardCopyController();
  const copyKey = $derived(message.id);
  const copyState = $derived(clipboard.getStatus(copyKey));

  const view = $derived(
    resolveUserMessageDeliveryView(message, turnStatus, { turnHasAgentActivity }),
  );
  const feedDisplayPrefs = getContext<FeedDisplayPrefsReader | undefined>(
    feedDisplayPrefsContext,
  );
  const formattedTime = $derived(
    formatMessageTime(
      message.createdAt,
      getLocalDayStartMs(),
      feedDisplayPrefs?.getMessageTimeFormat() ?? "relative",
    ),
  );
  const effectiveTurnSettings = $derived(
    isPrimaryTurnMessage ? turnRuntimeSettings : undefined,
  );

  const bubbleClasses: Readonly<Record<UserBubbleVariant, string>> = {
    normal: "border border-user-border bg-user-bg",
    pending_steer: "border border-dashed border-card-active-border bg-user-bg",
    warning: "border border-status-warning/50 bg-user-bg",
    uncertain: "border border-status-uncertain/50 bg-user-bg",
    danger: "border border-status-danger/50 bg-user-bg",
  };
  const isWaitingBubble = $derived(view.bubbleVariant === "pending_steer");
  const canFork = $derived(
    Boolean(
      onForkMessage &&
        message.seq > 0 &&
        !message.origin &&
        !message.streaming &&
        !isWaitingBubble &&
        !hasDeliveryIssueNotice(view),
    ),
  );

  const noticeClasses: Readonly<Record<DeliveryNoticeTone, string>> = {
    neutral: "border-border-default bg-bg-surface text-text-secondary",
    running: "border-status-running/30 bg-status-running-soft text-status-running",
    warning: "border-status-warning/35 bg-status-warning-soft text-status-warning",
    uncertain:
      "border-status-uncertain/40 bg-status-uncertain-soft text-status-uncertain",
    danger: "border-status-danger/35 bg-status-danger-soft text-status-danger",
  };

  onDestroy(() => {
    clipboard.destroy();
  });

  function handleCopy(): Promise<boolean> {
    return clipboard.copy(message.text, copyKey);
  }
</script>

<div
  data-segment-id={segmentId}
  data-segment-kind="user_message"
  data-message-id={message.id}
  data-delivery-attempt-id={message.deliveryAttemptId}
  data-command-id={message.commandId}
  data-queue-message-id={message.queueMessageId}
  data-delivery-outcome={message.delivery?.outcome}
  data-steer-pending={view.isPendingSteer ? "true" : undefined}
  class="group/user-msg ml-auto flex w-full max-w-[78%] min-w-0 flex-col items-end gap-1"
>
  <div
    data-user-bubble="true"
    data-delivery-waiting={isWaitingBubble ? "true" : undefined}
    class="w-fit max-w-full min-w-0 rounded-composer pt-[0.625rem] pr-[0.875rem] pb-[0.625rem] pl-[0.8125rem] text-user-text {bubbleClasses[view.bubbleVariant]}"
  >
    {#if isWaitingBubble}
      <span class="sr-only">{view.headline ?? "Ожидает подтверждения"}</span>
    {/if}
    {#if message.text || (message.attachments.length === 0 && (message.secretFiles?.length ?? 0) === 0)}
      <div
        data-message-body="true"
        class="whitespace-pre-wrap break-words [overflow-wrap:anywhere] [font-family:var(--zavod-reading-font,var(--font-sans))] [font-size:var(--zavod-reading-font-size,0.9375rem)] leading-[1.55] font-normal text-user-text"
      >
        {message.text}
      </div>
    {/if}

    {#if message.attachments.length > 0 || (message.secretFiles && message.secretFiles.length > 0)}
      <div class="{message.text ? 'mt-2' : ''} flex flex-wrap gap-1.5">
        {#each message.attachments as att (att.id)}
          {@const thumbUrl =
            isRasterImageAttachment(att) && !brokenThumbs[att.id]
              ? (resolveAttachmentUrl?.(att) ?? null)
              : null}
          {#if onPreviewAttachment}
            {#if thumbUrl}
              <button
                type="button"
                data-testid="user-message-attachment-btn"
                data-attachment-id={att.id}
                aria-label="Открыть изображение {att.name}"
                onclick={(e) => onPreviewAttachment(att, e.currentTarget)}
                class="group/thumb relative overflow-hidden rounded-lg border border-border-strong bg-user-bg/70 transition-colors hover:border-border-strong focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-focus-ring cursor-pointer"
              >
                <img
                  src={thumbUrl}
                  alt={att.name}
                  loading="lazy"
                  onerror={() => {
                    brokenThumbs = { ...brokenThumbs, [att.id]: true };
                  }}
                  class="block max-h-[7.5rem] max-w-[11.25rem] min-h-[44px] min-w-[44px] object-cover"
                />
              </button>
            {:else}
              <button
                type="button"
                data-testid="user-message-attachment-btn"
                data-attachment-id={att.id}
                onclick={(e) => onPreviewAttachment(att, e.currentTarget)}
                class="inline-flex max-w-full items-center gap-1.5 rounded-md border border-border-strong bg-bg-hover px-2 py-0.5 font-mono text-[0.6875rem] leading-[1.45] text-user-text transition-colors hover:border-border-strong hover:bg-bg-active focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-focus-ring cursor-pointer whitespace-normal break-all text-left"
              >
                <Icon name="paperclip" size={11} class="shrink-0 opacity-80" />
                <span>{att.name}</span>
              </button>
            {/if}
          {:else}
            <Badge tone="neutral" mono class="max-w-full whitespace-normal break-all">
              <Icon name="paperclip" size={11} class="shrink-0" />
              <span>{att.name}</span>
            </Badge>
          {/if}
        {/each}
        {#each message.secretFiles ?? [] as secret (secret.id)}
          <Badge tone="neutral" mono class="max-w-full whitespace-normal break-all">
            <Icon name="lock-keyhole" size={11} class="shrink-0" />
            <span data-testid="user-message-secret-chip" data-secret-id={secret.id}>{secret.name}</span>
          </Badge>
        {/each}
      </div>
    {/if}
  </div>

  {#if isWaitingBubble}
    <div
      role="status"
      data-testid="user-bubble-sending-label"
      class="flex w-full items-center justify-end px-1 text-xs leading-[1.125rem] text-text-muted"
    >
      <span>Отправка…</span>
    </div>
  {/if}

  <div
    class="zavod-msg-meta flex w-full flex-wrap items-center justify-end gap-x-1.5 gap-y-1 px-1 text-[0.6875rem] text-text-muted transition-opacity {copyState !==
    'idle'
      ? 'opacity-100'
      : '[@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-hover/user-msg:opacity-100 [@media(hover:hover)]:group-focus-within/user-msg:opacity-100 [@media(hover:hover)]:has-[[aria-expanded=true]]:opacity-100'}"
  >
    {#if formattedTime}
      <time
        datetime={message.createdAt}
        class="text-[0.8125rem] leading-[1.25rem] tabular-nums text-text-muted"
      >
        {formattedTime}
      </time>
    {/if}

    <TurnSettingsPanel
      runtimeSettings={effectiveTurnSettings}
      savedSettings={message.savedSettings}
      isSteerInput={!isPrimaryTurnMessage && message.inputMode === "steer"}
    />

    {#if canFork && onForkMessage}
      <button
        type="button"
        data-testid="user-fork-btn"
        data-fork-message="true"
        aria-label="Создать ответвление от сообщения"
        onclick={(e) => onForkMessage(message, e.currentTarget)}
        class="zavod-copy-btn inline-flex items-center justify-center gap-1 rounded-md px-1.5 py-0.5 text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary active:bg-bg-hover active:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring cursor-pointer"
      >
        <Icon name="git-branch" size={12} class="shrink-0" />
      </button>
    {/if}

    <button
      type="button"
      data-copy-message="true"
      aria-label={copyState === "copied"
        ? "Сообщение скопировано"
        : copyState === "error"
          ? "Не удалось скопировать сообщение"
          : "Скопировать сообщение"}
      onclick={() => void handleCopy()}
      class="zavod-copy-btn inline-flex items-center justify-center gap-1 rounded-md px-1.5 py-0.5 text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary active:bg-bg-hover active:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring cursor-pointer"
    >
      {#if copyState === "copied"}
        <Icon name="check" size={12} class="shrink-0 text-status-online" />
        <span class="text-status-online" role="status">Скопировано</span>
      {:else if copyState === "error"}
        <Icon name="circle-alert" size={12} class="shrink-0 text-status-danger" />
        <span class="text-status-danger" role="alert">Не удалось скопировать</span>
      {:else}
        <Icon name="copy" size={12} class="shrink-0" />
      {/if}
    </button>
  </div>

  {#if view.showNotice && view.headline}
    {#if view.boxed}
      <div
        role={view.role}
        data-delivery-notice="true"
        data-delivery-tone={view.tone}
        class="w-fit max-w-full min-w-0 rounded-xl border px-3 py-2 text-xs leading-relaxed break-words [overflow-wrap:anywhere] {noticeClasses[view.tone]}"
      >
        <div class="flex items-start gap-1.5 font-medium">
          {#if view.tone === "danger"}
            <Icon name="circle-x" size={13} class="mt-0.5 shrink-0" />
          {:else}
            <Icon name="triangle-alert" size={13} class="mt-0.5 shrink-0" />
          {/if}
          <span>{view.headline}</span>
        </div>

        {#if view.details.length > 0}
          <div class="mt-1 space-y-0.5 pl-5 text-[0.6875rem] opacity-90">
            {#each view.details as detail (detail)}
              <p>{detail}</p>
            {/each}
          </div>
        {/if}
      </div>
    {:else}
      <div
        role={view.role}
        data-delivery-notice="true"
        data-delivery-tone={view.tone}
        class="flex max-w-full min-w-0 items-center gap-1.5 px-1 text-[0.6875rem] leading-snug break-words [overflow-wrap:anywhere] text-text-secondary"
      >
        <span>{view.headline}</span>
      </div>
    {/if}
  {/if}
</div>

<style>
  @media (pointer: coarse), (hover: none) {
    .zavod-msg-meta {
      min-height: 1.75rem;
    }

    .zavod-copy-btn {
      min-width: 44px;
      min-height: 44px;
      margin-top: -0.25rem;
      margin-bottom: -0.75rem;
      margin-right: -0.5rem;
      color: var(--color-text-secondary);
    }
  }
</style>
