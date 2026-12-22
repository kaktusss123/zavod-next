<script lang="ts">
  import { tick } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { discussionTarget } from "../../lib/schedulePresentation.js";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Change = Schemas["ScheduleChange"];

  const DEFAULT_SUMMARY = "Разберу новые замечания";
  const DEFAULT_CONDITION =
    "Substantive human review comments, change requests, or technical questions that need a decision or response. Ignore bots, CI status reports, and empty acknowledgments like LGTM or will check later.";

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
  const summaryText = $derived(rule.spec.reason.trim() || DEFAULT_SUMMARY);
  const rawCondition = $derived(rule.spec.condition?.trim() ?? "");
  const hasCustomCondition = $derived(
    rawCondition !== "" && rawCondition !== DEFAULT_CONDITION,
  );
  const conditionText = $derived(
    hasCustomCondition
      ? rawCondition
      : "замечания и вопросы по делу (без ботов и CI)",
  );
  const permBadgeId = $derived(`discussion-perm-${rule.id}`);
  const detailsId = $derived(`discussion-details-${rule.id}`);

  let done = $state(false);
  let submitting = $state(false);
  let detailsOpen = $state(false);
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
          <button
            type="button"
            data-testid="discussion-offer-info"
            aria-expanded={detailsOpen}
            aria-controls={detailsId}
            aria-label="Условие отбора и что произойдёт"
            title="Условие отбора и что произойдёт"
            class="offer-info-btn"
            class:is-open={detailsOpen}
            onclick={() => { detailsOpen = !detailsOpen; }}
          >
            <Icon name="circle-help" size={14} />
          </button>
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

    {#if available && detailsOpen}
      <div id={detailsId} data-testid="discussion-offer-details" class="offer-details">
        <p>
          Новые комментарии отберёт модель триггеров (или модель чата). На замечания по делу агент сделает разбор в этом чате без правок кода и ответов в PR/MR.
        </p>
        <p class="offer-details-cond">
          <span class="offer-details-label">Отбор:</span>
          <span>{conditionText}</span>
        </p>
      </div>
    {/if}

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

  .offer-details {
    margin-top: 0.4375rem;
    border-top: 1px solid var(--zavod-border-subtle);
    padding-top: 0.4375rem;
    font-size: 0.75rem;
    line-height: 1.4;
    color: var(--zavod-text-muted);
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .offer-details p {
    margin: 0;
  }

  .offer-details-cond {
    color: var(--zavod-text-secondary);
  }

  .offer-details-label {
    color: var(--zavod-text-faint);
    margin-right: 0.25rem;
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
