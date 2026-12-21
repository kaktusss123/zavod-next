<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { discussionTarget } from "../../lib/schedulePresentation.js";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Change = Schemas["ScheduleChange"];
  type Mode = "all" | "notify" | "work";

  const MODES: readonly { id: Mode; label: string }[] = [
    { id: "all", label: "Обо всём" },
    { id: "notify", label: "По условию" },
    { id: "work", label: "Автозапуск" },
  ];
  const CONDITION_LIMIT = 1000;
  const REASON_LIMIT = 4000;

  let { rule, seq, busy, send, hidden, available, permissionLabel }: {
    rule: Schemas["SessionSchedules"]["rules"][number];
    seq: number;
    busy: boolean;
    send: (body: Change) => Promise<string>;
    hidden: boolean;
    available: boolean;
    permissionLabel?: string;
  } = $props();

  const target = $derived(discussionTarget(rule.spec.reviewUrl!));
  let expanded = $state(true);
  let mode = $state<Mode>("notify");
  let done = $state(false);
  let submitting = $state(false);
  let error = $state("");
  // The parent keys this instance by the owner and revision of the offered rule.
  let condition = $state(untrack(() => rule.spec.condition ?? ""));
  let reason = $state(untrack(() => rule.spec.reason));

  let noticeEl = $state<HTMLDivElement>();
  let foldBtnEl = $state<HTMLButtonElement>();
  let modesEl = $state<HTMLDivElement>();

  const conditionLen = $derived([...condition.trim()].length);
  const reasonLen = $derived([...reason.trim()].length);
  const conditionInvalid = $derived(
    mode !== "all" && (conditionLen === 0 || conditionLen > CONDITION_LIMIT),
  );
  const reasonInvalid = $derived(
    mode === "work" && (reasonLen === 0 || reasonLen > REASON_LIMIT),
  );
  const canConfirm = $derived(!busy && !submitting && !conditionInvalid && !reasonInvalid);

  const confirmLabel = $derived(
    mode === "all"
      ? "Уведомлять обо всех"
      : mode === "notify"
        ? "Уведомлять по условию"
        : "Разрешить автозапуск",
  );
  const footnoteLabel = "Чат отложится до ответа или слияния";

  const conditionId = $derived(`discussion-condition-${rule.id}`);
  const reasonId = $derived(`discussion-reason-${rule.id}`);
  const toolsNoteId = $derived(`discussion-tools-${rule.id}`);

  function selectMode(next: Mode, focusButton = false): void {
    if (mode === next) return;
    mode = next;
    error = "";
    if (focusButton) {
      void tick().then(() =>
        modesEl
          ?.querySelector<HTMLButtonElement>(`[data-testid="discussion-mode-${next}"]`)
          ?.focus({ preventScroll: true }),
      );
    }
  }

  function handleModeKeydown(event: KeyboardEvent, currentIndex: number): void {
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight" && event.key !== "Home" && event.key !== "End") {
      return;
    }
    event.preventDefault();
    const nextIndex =
      event.key === "Home"
        ? 0
        : event.key === "End"
          ? MODES.length - 1
          : (currentIndex + (event.key === "ArrowRight" ? 1 : -1) + MODES.length) % MODES.length;
    selectMode(MODES[nextIndex].id, true);
  }

  async function answer(selected?: Mode): Promise<void> {
    if (done || busy || submitting) return;
    if (selected && (conditionInvalid || reasonInvalid)) return;
    submitting = true;
    error = "";
    const base = { ruleId: rule.id, expectedSeq: seq };
    try {
      const nextCondition = condition.trim();
      const nextReason = reason.trim();
      error = await send(selected ? {
        ...base,
        action: "accept_discussion",
        spec: {
          reviewUrl: rule.spec.reviewUrl,
          at: "",
          zone: "",
          daily: false,
          discussion: selected,
          condition: selected === "all" ? undefined : nextCondition,
          reason:
            selected === "all"
              ? "Комментарии и ревью"
              : selected === "notify"
                ? "Важные ответы"
                : nextReason,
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
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions (Escape inside the offer collapses only this panel.) -->
  <section
    data-testid="discussion-offer"
    data-mode={mode}
    data-expanded={expanded ? "true" : "false"}
    aria-label="Предложение наблюдения"
    aria-busy={busy || submitting}
    {hidden}
    class="offer"
    onkeydown={(event) => {
      if (event.key === "Escape" && expanded) {
        event.stopPropagation();
        event.preventDefault();
        expanded = false;
        void tick().then(() => foldBtnEl?.focus({ preventScroll: true }));
      }
    }}
  >
    <div class="offer-header">
      <button
        bind:this={foldBtnEl}
        type="button"
        data-testid="discussion-offer-toggle"
        aria-expanded={expanded}
        class="offer-header-main"
        onclick={() => {
          expanded = !expanded;
        }}
      >
        <span class="offer-forge-icon" aria-hidden="true">
          <ForgeMark
            providers={target.provider ? [target.provider] : []}
            state={available ? "open" : "unknown"}
            size={14}
          />
        </span>
        <span class="offer-header-text">
          <span class="offer-title">
            {#if !available}
              {target.label} · наблюдение недоступно
            {:else}
              Следить за {target.label}?
            {/if}
          </span>
          {#if expanded && target.project}
            <span class="offer-subtitle" title={target.project}>
              {target.project}
            </span>
          {/if}
        </span>
      </button>

      <div class="offer-header-actions">
        <button
          type="button"
          class="offer-icon-btn"
          title={expanded ? "Свернуть" : "Развернуть"}
          aria-label={expanded ? "Свернуть предложение" : "Развернуть предложение"}
          aria-expanded={expanded}
          onclick={() => {
            expanded = !expanded;
          }}
        >
          <Icon name={expanded ? "chevron-down" : "chevron-up"} size={16} />
        </button>
        <button
          type="button"
          class="offer-icon-btn"
          title="Отклонить предложение"
          aria-label="Отклонить предложение"
          disabled={busy || submitting}
          onclick={() => void answer()}
        >
          <Icon name="x" size={16} />
        </button>
      </div>
    </div>

    {#if expanded}
      <fieldset disabled={busy || submitting} class="offer-body">
        {#if !available}
          <div class="offer-unavailable">
            <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0 text-status-warning" />
            <p class="min-w-0 flex-1">
              Проверьте привязку проекта и настройки поручений для {target.project || target.label}.
            </p>
          </div>
          {#if error}
            <div bind:this={noticeEl} role="alert" class="offer-error">
              <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
              <span>{error}</span>
            </div>
          {/if}
          <div class="offer-footer">
            <button
              type="button"
              class="offer-cta offer-cta-secondary"
              onclick={() => void answer()}
            >
              Отклонить предложение
            </button>
          </div>
        {:else}
          <div
            bind:this={modesEl}
            role="radiogroup"
            aria-label="Режим наблюдения"
            class="offer-modes"
          >
            {#each MODES as item, idx (item.id)}
              {@const active = mode === item.id}
              <button
                type="button"
                role="radio"
                data-testid="discussion-mode-{item.id}"
                aria-checked={active}
                tabindex={active ? 0 : -1}
                class="offer-mode-btn"
                class:is-active={active}
                class:is-work={item.id === "work"}
                onclick={() => selectMode(item.id)}
                onkeydown={(e) => handleModeKeydown(e, idx)}
              >
                <span>{item.label}</span>
              </button>
            {/each}
          </div>

          {#if mode === "all"}
            <p class="offer-all-summary">
              Уведомление о каждом новом комментарии и ревью. Без вызова ИИ.
            </p>
          {:else}
            <div class="offer-fields">
              <div class="offer-field">
                <div class="offer-field-head">
                  <label for={conditionId} class="offer-field-label">
                    {mode === "work" ? "Условие запуска" : "Условие уведомления"}
                  </label>
                  <span class="offer-field-hint">отбор моделью чата</span>
                </div>
                <div class="offer-textarea-wrap">
                  <textarea
                    id={conditionId}
                    data-testid="discussion-condition-input"
                    rows={1}
                    autocomplete="off"
                    placeholder="Например: просят правки или задают вопрос по коду"
                    aria-invalid={conditionInvalid ? "true" : undefined}
                    bind:value={condition}
                    oninput={() => {
                      error = "";
                    }}
                    class="offer-textarea"
                    class:is-work={mode === "work"}
                    class:is-invalid={conditionInvalid}
                  ></textarea>
                  <span class="offer-edit-cue" aria-hidden="true">
                    <Icon name="pencil" size={12} />
                  </span>
                </div>
                {#if conditionLen === 0}
                  <p role="alert" class="offer-field-error">Укажите условие отбора</p>
                {:else if conditionLen > CONDITION_LIMIT}
                  <p role="alert" class="offer-field-error">Максимум {CONDITION_LIMIT} символов</p>
                {/if}
              </div>

              {#if mode === "notify"}
                <p class="offer-caption">
                  Только уведомление — агент не запускается.
                </p>
              {:else}
                <div class="offer-field">
                  <div class="offer-field-head">
                    <label for={reasonId} class="offer-field-label">
                      <Icon name="corner-down-right" size={12} class="text-status-warning" />
                      <span>Задание агенту</span>
                    </label>
                    <span class="offer-field-hint">получит текст ответа</span>
                  </div>
                  <div class="offer-textarea-wrap">
                    <textarea
                      id={reasonId}
                      data-testid="discussion-reason-input"
                      rows={1}
                      autocomplete="off"
                      placeholder="Например: разбери замечания и предложи правки"
                      aria-invalid={reasonInvalid ? "true" : undefined}
                      bind:value={reason}
                      oninput={() => {
                        error = "";
                      }}
                      class="offer-textarea is-work"
                      class:is-invalid={reasonInvalid}
                    ></textarea>
                    <span class="offer-edit-cue" aria-hidden="true">
                      <Icon name="pencil" size={12} />
                    </span>
                  </div>
                  {#if reasonLen === 0}
                    <p role="alert" class="offer-field-error">Укажите задание агенту</p>
                  {:else if reasonLen > REASON_LIMIT}
                    <p role="alert" class="offer-field-error">Максимум {REASON_LIMIT} символов</p>
                  {/if}
                </div>

                <div id={toolsNoteId} class="offer-authority-note">
                  <Icon name="shield" size={14} class="mt-0.5 shrink-0 text-status-warning" />
                  <p class="min-w-0 flex-1">
                    Запустится в этом чате с его инструментами{permissionLabel
                      ? ` (${permissionLabel})`
                      : ""} и вернёт чат с уведомлением.
                  </p>
                </div>
              {/if}
            </div>
          {/if}

          {#if error}
            <div bind:this={noticeEl} role="alert" class="offer-error">
              <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
              <span>{error}</span>
            </div>
          {/if}

          <div class="offer-footer">
            <span class="offer-footnote">{footnoteLabel}</span>
            <button
              type="button"
              data-testid="discussion-offer-submit"
              disabled={!canConfirm}
              aria-describedby={mode === "work" ? toolsNoteId : undefined}
              class="offer-cta"
              class:offer-cta-work={mode === "work"}
              onclick={() => void answer(mode)}
            >
              {#if submitting || busy}
                <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
              {/if}
              <span>{confirmLabel}</span>
            </button>
          </div>
        {/if}
      </fieldset>
    {/if}
  </section>
{/if}

<style>
  .offer {
    position: relative;
    z-index: 1;
    container-type: inline-size;
    margin: calc(1px - 0.625rem) calc(1px - 0.6875rem) 0.5625rem;
    border-bottom: 1px solid var(--zavod-border-default);
    border-radius: max(0px, calc(var(--composer-top-radius) - 1px))
      max(0px, calc(var(--composer-top-radius) - 1px)) 0 0;
    background: #161614;
    color: var(--zavod-text-primary);
    max-height: min(63dvh, 32rem);
    overflow-y: auto;
    overflow-wrap: anywhere;
    overscroll-behavior: contain;
    transition: background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer[data-expanded="true"][data-mode="work"] {
    background:
      linear-gradient(180deg, rgba(227, 163, 59, 0.065) 0%, rgba(227, 163, 59, 0) 56px),
      #161614;
  }

  .offer-header {
    position: sticky;
    top: 0;
    z-index: 2;
    display: flex;
    align-items: center;
    gap: 0.25rem;
    min-height: 2.5rem;
    padding: 0.25rem 0.375rem 0.25rem 0.75rem;
    background: inherit;
  }

  .offer[data-expanded="true"] .offer-header {
    align-items: flex-start;
    padding-top: 0.375rem;
    padding-bottom: 0.25rem;
  }

  .offer-header-main {
    display: flex;
    min-width: 0;
    flex: 1;
    align-items: center;
    gap: 0.5rem;
    min-height: 2rem;
    padding: 0.25rem 0;
    border: 0;
    border-radius: 0.5rem;
    background: transparent;
    color: inherit;
    text-align: left;
    cursor: pointer;
  }

  .offer[data-expanded="true"] .offer-header-main {
    align-items: flex-start;
  }

  .offer-forge-icon {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.25rem;
    height: 1.25rem;
    flex: none;
    margin-top: 1px;
  }

  .offer-header-text {
    display: flex;
    min-width: 0;
    flex: 1;
    flex-direction: column;
    gap: 0.125rem;
  }

  .offer-title {
    font-size: 0.875rem;
    font-weight: 560;
    line-height: 1.25rem;
    color: #f2f1ec;
  }

  .offer-subtitle {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--mono);
    font-size: 0.6875rem;
    line-height: 1rem;
    color: #a8a8a1;
  }

  .offer-header-actions {
    display: flex;
    flex: none;
    align-items: center;
    gap: 0.125rem;
  }

  .offer-icon-btn {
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

  .offer-icon-btn:hover:enabled {
    background: rgba(240, 236, 224, 0.06);
    color: var(--zavod-text-primary);
  }

  .offer-icon-btn:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .offer-body {
    min-width: 0;
    margin: 0;
    border: 0;
    padding: 0.125rem 0.75rem 0.5625rem;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }

  .offer-modes {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 3px;
    padding: 3px;
    border: 1px solid var(--zavod-border-subtle);
    border-radius: 0.75rem;
    background: #0d0d0c;
  }

  .offer-mode-btn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.25rem;
    min-width: 0;
    min-height: 2rem;
    padding: 0.25rem 0.375rem;
    border: 1px solid transparent;
    border-radius: 0.5625rem;
    background: transparent;
    color: #a8a8a1;
    font-size: 0.78125rem;
    font-weight: 500;
    line-height: 1.125rem;
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      border-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-mode-btn:hover:enabled:not(.is-active) {
    background: rgba(240, 236, 224, 0.04);
    color: var(--zavod-text-primary);
  }

  .offer-mode-btn.is-active {
    border-color: rgba(240, 236, 224, 0.12);
    background: #21221f;
    color: #f2f1ec;
    box-shadow:
      inset 0 1px 0 rgba(255, 255, 255, 0.05),
      0 1px 2px rgba(0, 0, 0, 0.35);
  }

  .offer-mode-btn.is-active.is-work {
    border-color: rgba(227, 163, 59, 0.38);
    background: #252015;
    color: #f3d28f;
    box-shadow:
      inset 0 1px 0 rgba(255, 214, 130, 0.08),
      0 1px 2px rgba(0, 0, 0, 0.35);
  }

  .offer-all-summary {
    margin: 0;
    padding: 0.125rem 0.125rem 0;
    font-size: 0.8125rem;
    line-height: 1.4;
    color: var(--zavod-text-secondary);
  }

  .offer-unavailable {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    border: 1px solid var(--zavod-border-subtle);
    border-radius: 0.6875rem;
    background: #111110;
    padding: 0.5625rem 0.6875rem;
    font-size: 0.8125rem;
    line-height: 1.38;
    color: var(--zavod-text-secondary);
  }

  .offer-fields {
    display: flex;
    flex-direction: column;
    gap: 0.4375rem;
  }

  .offer-field {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .offer-field-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0 0.125rem;
  }

  .offer-field-label {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    font-size: 0.75rem;
    font-weight: 560;
    line-height: 1rem;
    color: #e4e3dc;
  }

  .offer-field-hint {
    font-size: 0.6875rem;
    line-height: 1rem;
    color: #a8a8a1;
  }

  .offer-textarea-wrap {
    position: relative;
  }

  .offer-edit-cue {
    position: absolute;
    top: 0.625rem;
    right: 0.625rem;
    display: inline-flex;
    color: #8f8f88;
    pointer-events: none;
    transition:
      opacity 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-textarea-wrap:hover .offer-edit-cue {
    color: #c8c7c0;
  }

  .offer-textarea-wrap:focus-within .offer-edit-cue {
    opacity: 0;
  }

  .offer-textarea {
    display: block;
    width: 100%;
    min-height: 2.25rem;
    max-height: 6rem;
    resize: none;
    overflow-y: auto;
    field-sizing: content;
    border: 1px solid rgba(240, 236, 224, 0.14);
    border-radius: 0.6875rem;
    background: #0c0c0b;
    padding: 0.5rem 2rem 0.5rem 0.6875rem;
    font-family: inherit;
    font-size: 0.84375rem;
    line-height: 1.35;
    color: var(--zavod-text-primary);
    transition:
      border-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-textarea::placeholder {
    color: var(--zavod-text-faint);
  }

  .offer-textarea:hover:enabled:not(:focus) {
    border-color: rgba(240, 236, 224, 0.25);
  }

  .offer-textarea:focus {
    outline: none;
    border-color: rgba(148, 199, 242, 0.6);
    background: #090908;
  }

  .offer-textarea.is-work:focus {
    border-color: rgba(227, 163, 59, 0.65);
  }

  .offer-textarea.is-invalid {
    border-color: rgba(239, 107, 96, 0.65);
  }

  .offer-field-error {
    margin: 0;
    padding: 0 0.125rem;
    font-size: 0.75rem;
    line-height: 1.125rem;
    color: var(--zavod-status-danger);
  }

  .offer-caption {
    margin: -0.0625rem 0 0;
    padding: 0 0.125rem;
    font-size: 0.75rem;
    line-height: 1.35;
    color: #a8a8a1;
  }

  .offer-authority-note {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    border: 1px solid rgba(227, 163, 59, 0.26);
    border-radius: 0.625rem;
    background: rgba(227, 163, 59, 0.08);
    padding: 0.375rem 0.5625rem;
    font-size: 0.75rem;
    line-height: 1.32;
    color: #ebd7b0;
  }

  .offer-error {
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
    scroll-margin-top: 3.5rem;
  }

  .offer-footer {
    display: flex;
    flex-direction: column;
    gap: 0.3125rem;
    padding-top: 0;
  }

  .offer-footnote {
    font-size: 0.75rem;
    line-height: 1.0625rem;
    color: #a8a8a1;
    text-align: center;
  }

  .offer-cta {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.4375rem;
    width: 100%;
    min-height: 2.375rem;
    padding: 0.4375rem 1rem;
    border: 1px solid transparent;
    border-radius: 9999px;
    background: #e6e5da;
    color: #171715;
    font-size: 0.8125rem;
    font-weight: 600;
    line-height: 1.125rem;
    cursor: pointer;
    transition:
      background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      opacity 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .offer-cta:hover:enabled {
    background: #f5f4ee;
  }

  .offer-cta-work {
    background: #e3a33b;
    color: #15120b;
  }

  .offer-cta-work:hover:enabled {
    background: #ebb252;
  }

  .offer-cta-secondary {
    border-color: #3a3b36;
    background: #21221f;
    color: var(--zavod-text-primary);
  }

  .offer-cta-secondary:hover:enabled {
    background: #2b2c28;
    color: #ffffff;
  }

  .offer-cta:disabled {
    opacity: 0.45;
    cursor: default;
  }

  .offer :global(button:focus-visible) {
    outline: 2px solid #eabd78;
    outline-offset: -2px;
  }

  @container (max-width: 340px) {
    .offer-body {
      gap: 0.4375rem;
      padding-bottom: 0.5rem;
    }

    .offer-mode-btn {
      font-size: 0.71875rem;
      padding: 0.25rem 0.25rem;
    }

    .offer-textarea {
      padding: 0.4375rem 1.875rem 0.4375rem 0.625rem;
    }

    .offer-edit-cue {
      top: 0.5625rem;
      right: 0.5625rem;
    }
  }

  @container (min-width: 420px) {
    .offer-footer {
      flex-direction: row;
      align-items: center;
      justify-content: flex-end;
      gap: 0.75rem;
    }

    .offer-footnote {
      text-align: right;
    }

    .offer-cta {
      width: auto;
      min-height: 2rem;
      padding: 0.3125rem 1rem;
    }
  }

  @media (pointer: coarse) {
    .offer-header-main,
    .offer-icon-btn,
    .offer-mode-btn,
    .offer-cta {
      min-height: 44px;
    }

    .offer-icon-btn {
      width: 44px;
    }

    .offer-textarea {
      font-size: 1rem;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .offer,
    .offer-icon-btn,
    .offer-mode-btn,
    .offer-edit-cue,
    .offer-textarea,
    .offer-cta {
      transition: none;
    }
  }
</style>
