<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import {
    discussionTarget,
    isDefaultDiscussionCondition,
    type DiscussionFilterModel,
  } from "../../lib/schedulePresentation.js";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Change = Schemas["ScheduleChange"];

  const DEFAULT_SUMMARY = "Разберу новые замечания";

  let {
    rule,
    seq,
    epoch,
    busy,
    send,
    hidden,
    available,
    elevatedPermission,
    filterModel = { kind: "unknown" },
    chatModelLabel,
    onEnsureTriggerSettings,
    onOpenTriggerModelSettings,
  }: {
    rule: Schemas["SessionSchedules"]["rules"][number];
    seq: number;
    epoch?: string;
    busy: boolean;
    send: (body: Change) => Promise<string>;
    hidden: boolean;
    available: boolean;
    elevatedPermission?: string;
    filterModel?: DiscussionFilterModel;
    chatModelLabel?: string;
    onEnsureTriggerSettings?: () => void;
    onOpenTriggerModelSettings?: (triggerEl?: HTMLElement | null) => void;
  } = $props();

  const target = $derived(discussionTarget(rule.spec.reviewUrl!));
  const summaryText = $derived(rule.spec.reason.trim() || DEFAULT_SUMMARY);
  const rawCondition = $derived(rule.spec.condition?.trim() ?? "");
  const hasCustomCondition = $derived(!isDefaultDiscussionCondition(rawCondition));
  const resolvedChatModel = $derived(
    chatModelLabel?.trim() || (filterModel.kind === "chat" ? filterModel.label : ""),
  );
  const permBadgeId = $derived(`discussion-perm-${rule.id}`);

  let done = $state(false);
  let submitting = $state(false);
  let detailsOpen = $state(false);
  let openingSettings = false;
  let error = $state("");
  let noticeEl = $state<HTMLDivElement>();
  let infoBtnEl = $state<HTMLButtonElement | null>(null);

  $effect(() => {
    if (hidden || !available) {
      detailsOpen = false;
    }
  });

  $effect(() => {
    void epoch;
    if (detailsOpen && !hidden && available) {
      untrack(() => {
        onEnsureTriggerSettings?.();
      });
    }
  });

  function handleOpenTriggerSettings(): void {
    openingSettings = true;
    detailsOpen = false;
    onOpenTriggerModelSettings?.(infoBtnEl ?? null);
  }

  async function answer(accept: boolean): Promise<void> {
    if (done || busy || submitting) return;
    detailsOpen = false;
    submitting = true;
    error = "";
    const base = { ruleId: rule.id, expectedSeq: seq };
    try {
      error = await send(accept ? {
        ...base,
        action: "accept_discussion",
        spec: {
          reviewUrl: rule.spec.reviewUrl,
          at: "",
          zone: "",
          daily: false,
          discussion: "work",
          condition: rule.spec.condition?.trim() || undefined,
          reason: summaryText,
        },
      } : { ...base, action: "cancel" });
      done = !error;
      if (error) {
        await tick();
        noticeEl?.scrollIntoView?.({ block: "nearest" });
      }
    } finally {
      submitting = false;
    }
  }
</script>

{#if !done}
  <section
    data-testid="discussion-offer"
    data-elevated={elevatedPermission ? "true" : undefined}
    aria-label="Предложение наблюдения за обсуждением"
    aria-busy={busy || submitting}
    {hidden}
    class="offer"
  >
    <div class="offer-row">
      <div class="offer-copy">
        <span class="offer-forge" aria-hidden="true">
          <ForgeMark
            providers={target.provider ? [target.provider] : []}
            state={available ? "open" : "unknown"}
            size={13}
          />
        </span>
        <div class="offer-copy-main">
          <span class="offer-text">
            <span class="offer-target" title={target.project || undefined}>{target.label}</span>
            <span class="offer-sep" aria-hidden="true">·</span>
            <span class="offer-summary" title={available ? summaryText : undefined}>
              {#if !available}
                наблюдение недоступно
              {:else}
                {summaryText}
              {/if}
            </span>
          </span>
          {#if available && elevatedPermission}
            <span id={permBadgeId} data-testid="discussion-offer-permission" class="offer-perm-badge">
              <Icon name="shield" size={10} class="shrink-0" />
              <span>{elevatedPermission}</span>
            </span>
          {/if}
        </div>
        {#if available}
          <Popover.Root bind:open={detailsOpen}>
            <Popover.Trigger>
              {#snippet child({ props })}
                <button
                  {...props}
                  bind:this={infoBtnEl}
                  type="button"
                  data-testid="discussion-offer-info"
                  aria-label="Условие отбора и что произойдёт"
                  title="Условие отбора и что произойдёт"
                  class="offer-info-btn"
                  class:is-open={detailsOpen}
                >
                  <Icon name="circle-help" size={14} />
                </button>
              {/snippet}
            </Popover.Trigger>
            {#if detailsOpen}
              <Popover.Portal>
                <Popover.Content
                  side="top"
                  align="end"
                  sideOffset={8}
                  collisionPadding={12}
                  avoidCollisions={true}
                  onCloseAutoFocus={(event) => {
                    if (openingSettings || hidden) event.preventDefault();
                    openingSettings = false;
                  }}
                  style="z-index: var(--zavod-z-menu);"
                >
                  {#snippet child({ wrapperProps, props })}
                    <div
                      {...wrapperProps}
                      style={mergeFloatingStyle(
                        wrapperProps.style,
                        "var(--zavod-z-menu)",
                      )}
                    >
                      <div
                        {...props}
                        data-testid="discussion-offer-details"
                        style={mergeFloatingStyle(
                          props.style,
                          "var(--zavod-z-menu)",
                        )}
                        class="z-[var(--zavod-z-menu)] w-[min(22rem,calc(100vw-1.5rem))] max-w-[min(22rem,calc(100vw-1.5rem))] max-h-[min(24rem,calc(100dvh-6rem))] overflow-y-auto overscroll-contain rounded-xl border border-border-default bg-bg-surface p-3 text-xs text-text-secondary shadow-popover focus:outline-none [overflow-wrap:anywhere]"
                      >
                        <div class="flex items-center justify-between gap-2">
                          <div class="flex min-w-0 items-center gap-1.5">
                            <ForgeMark
                              providers={target.provider ? [target.provider] : []}
                              state="open"
                              size={13}
                            />
                            <span class="truncate font-semibold text-text-primary">
                              {target.label} · наблюдение
                            </span>
                          </div>
                          <Popover.Close
                            type="button"
                            aria-label="Закрыть подсказку"
                            class="inline-flex h-6 w-6 shrink-0 cursor-pointer items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary"
                          >
                            <Icon name="x" size={13} />
                          </Popover.Close>
                        </div>

                        <blockquote class="mt-2 rounded-lg border border-border-subtle bg-bg-panel px-2.5 py-2 text-xs leading-relaxed text-text-primary whitespace-pre-wrap">
                          {summaryText}
                        </blockquote>

                        <dl class="mt-2.5 grid grid-cols-[auto_1fr] gap-x-3 gap-y-2 text-xs leading-relaxed">
                          <dt class="text-text-faint">События</dt>
                          <dd class="min-w-0 text-text-secondary">
                            Комментарии, ревью и падения CI
                          </dd>

                          <dt class="text-text-faint">Отбор</dt>
                          <dd class="min-w-0 space-y-1.5">
                            {#if filterModel.kind === "custom"}
                              <div class="flex flex-wrap items-baseline gap-x-2 gap-y-0.5">
                                <span
                                  data-testid="discussion-offer-filter-model"
                                  class="font-medium text-text-primary"
                                >
                                  {filterModel.label}
                                </span>
                                {#if onOpenTriggerModelSettings}
                                  <button
                                    type="button"
                                    data-testid="discussion-offer-trigger-settings"
                                    class="inline-flex cursor-pointer items-center text-accent-text hover:underline"
                                    onclick={handleOpenTriggerSettings}
                                  >
                                    Изменить →
                                  </button>
                                {/if}
                              </div>
                            {:else if filterModel.kind === "chat"}
                              <div
                                data-testid="discussion-offer-filter-model"
                                class="text-text-primary"
                              >
                                <span class="font-medium">{filterModel.label}</span>
                                <span class="text-text-muted"> (модель чата)</span>
                              </div>
                              {#if onOpenTriggerModelSettings}
                                <div class="rounded-md border border-border-subtle bg-bg-panel px-2 py-1.5 text-[0.6875rem] leading-snug text-text-muted">
                                  <div>Для отбора можно задать отдельную лёгкую модель.</div>
                                  <button
                                    type="button"
                                    data-testid="discussion-offer-trigger-settings"
                                    class="mt-1 inline-flex cursor-pointer items-center font-medium text-accent-text hover:underline"
                                    onclick={handleOpenTriggerSettings}
                                  >
                                    Выбрать модель триггеров →
                                  </button>
                                </div>
                              {/if}
                            {:else if filterModel.kind === "custom_unavailable"}
                              <div
                                data-testid="discussion-offer-filter-model"
                                class="font-medium text-status-warning-text"
                              >
                                {filterModel.label}
                              </div>
                              <div
                                role="status"
                                class="rounded-md border border-status-warning-border bg-status-warning-soft px-2 py-1.5 text-[0.6875rem] leading-snug text-status-warning-text"
                              >
                                <div class="flex items-start gap-1.5">
                                  <Icon name="triangle-alert" size={12} class="mt-0.5 shrink-0" />
                                  <span>
                                    Модель триггеров недоступна на узле — придут обычные уведомления без автозапуска.
                                  </span>
                                </div>
                                {#if onOpenTriggerModelSettings}
                                  <button
                                    type="button"
                                    data-testid="discussion-offer-trigger-settings"
                                    class="mt-1.5 inline-flex cursor-pointer items-center font-medium underline underline-offset-2 hover:opacity-80"
                                    onclick={handleOpenTriggerSettings}
                                  >
                                    Исправить в настройках →
                                  </button>
                                {/if}
                              </div>
                            {:else}
                              <span
                                data-testid="discussion-offer-filter-model"
                                class="text-text-muted"
                              >
                                Модель триггеров узла
                              </span>
                            {/if}
                          </dd>

                          {#if hasCustomCondition}
                            <dt class="text-text-faint">Условие</dt>
                            <dd
                              data-testid="discussion-offer-condition"
                              class="min-w-0 text-text-secondary whitespace-pre-wrap"
                            >
                              {rawCondition}
                            </dd>
                          {/if}

                          <dt class="text-text-faint">Разбор</dt>
                          <dd class="min-w-0 text-text-secondary">
                            в этом чате{#if resolvedChatModel} ({resolvedChatModel}){/if} · без правок кода и ответов в PR/MR
                          </dd>
                        </dl>
                      </div>
                    </div>
                  {/snippet}
                </Popover.Content>
              </Popover.Portal>
            {/if}
          </Popover.Root>
        {/if}
      </div>

      <div class="offer-actions">
        <button
          type="button"
          data-testid="discussion-offer-dismiss"
          disabled={busy || submitting}
          class="offer-btn offer-btn-dismiss"
          onclick={() => void answer(false)}
        >
          {available ? "Не следить" : "Скрыть"}
        </button>
        {#if available}
          <button
            type="button"
            data-testid="discussion-offer-submit"
            disabled={busy || submitting}
            aria-describedby={elevatedPermission ? permBadgeId : undefined}
            class="offer-btn offer-btn-accept"
            class:is-elevated={Boolean(elevatedPermission)}
            onclick={() => void answer(true)}
          >
            {#if submitting || busy}
              <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
            {/if}
            <span>Следить</span>
          </button>
        {/if}
      </div>
    </div>

    {#if error}
      <div bind:this={noticeEl} role="alert" class="offer-error">
        <Icon name="triangle-alert" size={13} class="mt-0.5 shrink-0" />
        <span>{error}</span>
      </div>
    {/if}
  </section>
{/if}

<style>
  .offer {
    position: relative;
    z-index: 1;
    container-type: inline-size;
    margin: calc(1px - 0.625rem) calc(1px - 0.6875rem) 0.5625rem;
    padding: 0.5rem 0.6875rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
    border-radius: max(0px, calc(var(--composer-top-radius) - 1px))
      max(0px, calc(var(--composer-top-radius) - 1px)) 0 0;
    background: var(--zavod-bg-panel);
    color: var(--zavod-text-secondary);
    overflow-wrap: anywhere;
  }

  .offer-row {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    min-width: 0;
  }

  .offer-copy {
    display: flex;
    align-items: flex-start;
    gap: 0.4375rem;
    min-width: 0;
    flex: 1;
  }

  .offer-forge {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex: none;
    margin-top: 0.1875rem;
    opacity: 0.8;
  }

  .offer-copy-main {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 0.25rem;
    min-width: 0;
    flex: 1;
  }

  .offer-text {
    min-width: 0;
    font-size: 0.8125rem;
    line-height: 1.35;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .offer-target {
    font-weight: 560;
    color: var(--zavod-text-primary);
    white-space: nowrap;
  }

  .offer-sep {
    margin: 0 0.25rem;
    color: var(--zavod-text-faint);
  }

  .offer-summary {
    color: var(--zavod-text-muted);
  }

  .offer-perm-badge {
    display: inline-flex;
    align-items: center;
    gap: 0.2rem;
    flex: none;
    border-radius: 9999px;
    border: 1px solid var(--zavod-status-warning-border);
    background: var(--zavod-status-warning-soft);
    padding: 0.0625rem 0.375rem;
    font-size: 0.6875rem;
    font-weight: 500;
    line-height: 0.95rem;
    color: var(--zavod-status-warning-text);
    white-space: nowrap;
  }

  .offer-actions {
    display: flex;
    align-items: center;
    gap: 0.375rem;
  }

  .offer-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.375rem;
    flex: 1;
    min-height: 2rem;
    padding: 0.3125rem 0.75rem;
    border-radius: 9999px;
    font-size: 0.78125rem;
    font-weight: 500;
    line-height: 1.125rem;
    white-space: nowrap;
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      border-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      opacity 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-btn-dismiss {
    border: 1px solid var(--zavod-border-subtle);
    background: transparent;
    color: var(--zavod-text-secondary);
  }

  .offer-btn-dismiss:hover:enabled {
    background: var(--zavod-bg-hover);
    border-color: var(--zavod-border-default);
    color: var(--zavod-text-primary);
  }

  .offer-btn-accept {
    border: 1px solid var(--zavod-border-strong);
    background: var(--zavod-bg-active);
    color: var(--zavod-text-primary);
  }

  .offer-btn-accept:hover:enabled {
    background: var(--zavod-bg-elevated-hover);
    border-color: var(--zavod-card-active-border);
    color: var(--zavod-text-primary);
  }

  .offer-btn-accept.is-elevated {
    border-color: var(--zavod-status-warning-border);
    background: var(--zavod-status-warning-soft);
    color: var(--zavod-status-warning-text);
  }

  .offer-btn-accept.is-elevated:hover:enabled {
    background: color-mix(in srgb, var(--zavod-status-warning) 20%, transparent);
    border-color: var(--zavod-status-warning);
  }

  .offer-btn:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .offer-info-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex: none;
    width: 1.5rem;
    height: 1.5rem;
    margin: -0.1875rem -0.125rem -0.1875rem 0;
    border: 0;
    border-radius: 9999px;
    background: transparent;
    color: var(--zavod-text-muted);
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-info-btn:hover,
  .offer-info-btn.is-open {
    background: var(--zavod-bg-active);
    color: var(--zavod-text-primary);
  }

  .offer-error {
    margin-top: 0.4375rem;
    display: flex;
    align-items: flex-start;
    gap: 0.375rem;
    border: 1px solid var(--zavod-status-danger-border);
    border-radius: var(--zavod-radius-md);
    background: var(--zavod-status-danger-soft);
    padding: 0.375rem 0.5625rem;
    font-size: 0.75rem;
    line-height: 1.35;
    color: var(--zavod-status-danger-text);
  }

  .offer :global(button:focus-visible) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  @container (min-width: 460px) {
    .offer {
      padding: 0.4375rem 0.625rem 0.4375rem 0.8125rem;
    }

    .offer-row {
      flex-direction: row;
      align-items: center;
      gap: 0.75rem;
    }

    .offer-copy {
      align-items: center;
    }

    .offer-forge {
      margin-top: 0;
    }

    .offer-copy-main {
      flex-direction: row;
      align-items: center;
      gap: 0.5rem;
    }

    .offer-text {
      flex: 0 1 auto;
      -webkit-line-clamp: 1;
      line-clamp: 1;
    }

    .offer-actions {
      flex: none;
    }

    .offer-btn {
      flex: none;
      min-height: 1.875rem;
      padding: 0.25rem 0.75rem;
    }
  }

  @media (pointer: coarse) {
    .offer-btn {
      min-height: 44px;
    }

    .offer-info-btn {
      width: 2.25rem;
      height: 2.25rem;
      margin: -0.5rem -0.375rem -0.5rem 0;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .offer-btn,
    .offer-info-btn {
      transition: none;
    }
  }
</style>
