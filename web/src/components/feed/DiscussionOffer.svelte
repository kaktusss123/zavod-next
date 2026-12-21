<script lang="ts">
  import { tick } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { discussionTarget } from "../../lib/schedulePresentation.js";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Change = Schemas["ScheduleChange"];

  const DEFAULT_SUMMARY =
    "Разберу замечания, оценю, по делу ли они, и предложу варианты правок.";

  let { rule, seq, busy, send, hidden, available, elevatedPermission }: {
    rule: Schemas["SessionSchedules"]["rules"][number];
    seq: number;
    busy: boolean;
    send: (body: Change) => Promise<string>;
    hidden: boolean;
    available: boolean;
    elevatedPermission?: string;
  } = $props();

  const target = $derived(discussionTarget(rule.spec.reviewUrl!));
  const shortTarget = $derived(target.provider ? target.label : "");
  const ctaLabel = $derived(shortTarget ? `Следить за ${shortTarget}` : "Следить");
  const summaryText = $derived(rule.spec.reason.trim() || DEFAULT_SUMMARY);
  const permBadgeId = $derived(`discussion-perm-${rule.id}`);

  let done = $state(false);
  let submitting = $state(false);
  let error = $state("");
  let noticeEl = $state<HTMLDivElement>();

  async function answer(accept: boolean): Promise<void> {
    if (done || busy || submitting) return;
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
        <div class="offer-head">
          <span class="offer-forge" aria-hidden="true">
            <ForgeMark
              providers={target.provider ? [target.provider] : []}
              state={available ? "open" : "unknown"}
              size={14}
            />
          </span>
          <span class="offer-target">
            {#if !available}
              {target.label} · наблюдение недоступно
            {:else}
              {target.label}
            {/if}
          </span>
          {#if target.project}
            <span class="offer-project" title={target.project}>{target.project}</span>
          {/if}
          {#if available && elevatedPermission}
            <span id={permBadgeId} data-testid="discussion-offer-permission" class="offer-perm-badge">
              <Icon name="shield" size={11} class="shrink-0" />
              <span>{elevatedPermission}</span>
            </span>
          {/if}
        </div>
        <p class="offer-summary" title={available ? summaryText : undefined}>
          {#if !available}
            Проверьте привязку проекта и настройки поручений.
          {:else}
            {summaryText}
          {/if}
        </p>
      </div>

      <div class="offer-actions">
        {#if available}
          <button
            type="button"
            data-testid="discussion-offer-submit"
            disabled={busy || submitting}
            aria-describedby={elevatedPermission ? permBadgeId : undefined}
            class="offer-cta"
            class:is-elevated={Boolean(elevatedPermission)}
            onclick={() => void answer(true)}
          >
            {#if submitting || busy}
              <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
            {/if}
            <span>{ctaLabel}</span>
          </button>
        {/if}
        <button
          type="button"
          data-testid="discussion-offer-dismiss"
          title="Отклонить предложение"
          aria-label="Отклонить предложение"
          disabled={busy || submitting}
          class="offer-dismiss"
          onclick={() => void answer(false)}
        >
          <Icon name="x" size={16} />
        </button>
      </div>
    </div>

    {#if error}
      <div bind:this={noticeEl} role="alert" class="offer-error">
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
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
    padding: 0.5625rem 0.625rem 0.625rem 0.75rem;
    border-bottom: 1px solid var(--zavod-border-default);
    border-radius: max(0px, calc(var(--composer-top-radius) - 1px))
      max(0px, calc(var(--composer-top-radius) - 1px)) 0 0;
    background: #161614;
    color: var(--zavod-text-primary);
    overflow-wrap: anywhere;
  }

  .offer[data-elevated="true"] {
    background:
      linear-gradient(180deg, rgba(227, 163, 59, 0.07) 0%, rgba(227, 163, 59, 0) 48px),
      #161614;
  }

  .offer-row {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    min-width: 0;
  }

  .offer-copy {
    min-width: 0;
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding-right: 2.25rem;
  }

  .offer-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    min-width: 0;
  }

  .offer-forge {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex: none;
  }

  .offer-target {
    font-size: 0.84375rem;
    font-weight: 600;
    line-height: 1.25rem;
    color: #f2f1ec;
    white-space: nowrap;
  }

  .offer-project {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: #9e9e97;
  }

  .offer-perm-badge {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    border-radius: 9999px;
    border: 1px solid rgba(227, 163, 59, 0.34);
    background: rgba(227, 163, 59, 0.12);
    padding: 0.0625rem 0.4375rem;
    font-size: 0.6875rem;
    font-weight: 500;
    line-height: 1rem;
    color: #f2cf88;
    white-space: nowrap;
  }

  .offer-summary {
    margin: 0;
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    font-size: 0.8125rem;
    line-height: 1.38;
    color: #c2c2ba;
  }

  .offer-actions {
    display: flex;
    align-items: center;
    gap: 0.375rem;
  }

  .offer-cta {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.4375rem;
    flex: 1;
    min-height: 2.25rem;
    padding: 0.375rem 0.9375rem;
    border: 0;
    border-radius: 9999px;
    background: #e6e5da;
    color: #171715;
    font-size: 0.8125rem;
    font-weight: 600;
    line-height: 1.125rem;
    white-space: nowrap;
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      opacity 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-cta:hover:enabled {
    background: #f5f4ee;
  }

  .offer-cta.is-elevated {
    background: #e3a33b;
    color: #15120b;
  }

  .offer-cta.is-elevated:hover:enabled {
    background: #ebb252;
  }

  .offer-cta:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .offer-dismiss {
    position: absolute;
    top: 0.375rem;
    right: 0.375rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 2rem;
    height: 2rem;
    border: 0;
    border-radius: 0.5rem;
    background: transparent;
    color: #a8a8a1;
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-dismiss:hover:enabled {
    background: rgba(240, 236, 224, 0.07);
    color: var(--zavod-text-primary);
  }

  .offer-dismiss:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .offer-error {
    margin-top: 0.5rem;
    display: flex;
    align-items: flex-start;
    gap: 0.4375rem;
    border: 1px solid rgba(239, 107, 96, 0.35);
    border-radius: 0.625rem;
    background: var(--zavod-status-danger-soft);
    padding: 0.4375rem 0.625rem;
    font-size: 0.75rem;
    line-height: 1.35;
    color: var(--zavod-status-danger);
  }

  .offer :global(button:focus-visible) {
    outline: 2px solid #eabd78;
    outline-offset: -2px;
  }

  @container (min-width: 460px) {
    .offer {
      padding: 0.5625rem 0.625rem 0.5625rem 0.8125rem;
    }

    .offer-row {
      flex-direction: row;
      align-items: center;
      gap: 0.75rem;
    }

    .offer-copy {
      padding-right: 0;
    }

    .offer-actions {
      flex: none;
    }

    .offer-cta {
      flex: none;
      min-height: 2rem;
      padding: 0.3125rem 0.9375rem;
    }

    .offer-dismiss {
      position: static;
    }
  }

  @media (pointer: coarse) {
    .offer-cta {
      min-height: 44px;
    }

    .offer-dismiss {
      width: 44px;
      height: 44px;
      top: 0.125rem;
      right: 0.125rem;
    }

    .offer-copy {
      padding-right: 2.75rem;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .offer-cta,
    .offer-dismiss {
      transition: none;
    }
  }
</style>
