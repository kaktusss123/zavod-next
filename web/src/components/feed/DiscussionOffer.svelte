<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { discussionTarget } from "../../lib/schedulePresentation.js";
  import Icon from "../ui/Icon.svelte";

  type Change = Schemas["ScheduleChange"];
  type Mode = "all" | "notify" | "work";
  type Field = "condition" | "reason";
  let { rule, seq, busy, send, hidden, available }: {
    rule: Schemas["SessionSchedules"]["rules"][number];
    seq: number;
    busy: boolean;
    send: (body: Change) => Promise<string>;
    hidden: boolean;
    available: boolean;
  } = $props();

  const target = $derived(discussionTarget(rule.spec.reviewUrl!));
  let expanded = $state(true);
  let mode = $state<"notify" | "work">();
  let done = $state(false);
  let error = $state("");
  let editing = $state<Field>();
  let draft = $state("");
  // The parent keys this instance by the owner and revision of the offered rule.
  const text = $state(untrack(() => ({ condition: rule.spec.condition ?? "", reason: rule.spec.reason })));
  const editingLimit = $derived(editing === "condition" ? 1000 : 4000);
  let input = $state<HTMLTextAreaElement>();
  let notice = $state<HTMLParagraphElement>();
  let fold = $state<HTMLButtonElement>();
  let notify = $state<HTMLButtonElement>();
  let work = $state<HTMLButtonElement>();
  let when = $state<HTMLButtonElement>();
  let job = $state<HTMLButtonElement>();

  async function choose(next?: typeof mode) {
    const previous = mode;
    mode = next;
    error = "";
    await tick();
    (next ? when : previous === "work" ? work : notify)?.focus({ preventScroll: true });
  }

  async function edit(field?: Field) {
    const previous = editing;
    editing = field;
    error = "";
    if (field) draft = text[field];
    await tick();
    (field ? input : previous === "condition" ? when : job)?.focus({ preventScroll: true });
  }

  async function answer(selected?: Mode) {
    if (done || busy) return;
    const base = { ruleId: rule.id, expectedSeq: seq };
    error = await send(selected ? {
      ...base, action: "accept_discussion",
      spec: {
        reviewUrl: rule.spec.reviewUrl, at: "", zone: "", daily: false,
        discussion: selected, condition: selected === "all" ? undefined : text.condition,
        reason: selected === "all" ? "Комментарии и ревью" : selected === "notify" ? "Важные ответы" : text.reason,
      },
    } : { ...base, action: "cancel" });
    done = !error;
    if (error) {
      await tick();
      notice?.scrollIntoView?.({ block: "nearest" });
    }
  }
</script>

{#if !done}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions (Escape from a button or editor collapses this panel only.) -->
  <section
    data-testid="discussion-offer"
    aria-label="Предложение наблюдения"
    aria-busy={busy}
    {hidden}
    class="offer bg-[#191918] text-text-primary"
    onkeydown={(event) => {
      if (event.key === "Escape" && expanded) {
        event.stopPropagation();
        expanded = false;
        fold?.focus();
      }
    }}
  >
    <div class="sticky top-0 z-10 flex items-start bg-[#191918]">
      {#if expanded && mode && !editing}
        <button aria-label="Назад" disabled={busy} onclick={() => choose()}><Icon name="arrow-left" /></button>
      {/if}
      <button
        bind:this={fold}
        aria-expanded={expanded}
        class="min-w-0 flex-1 gap-2 py-2 text-left text-[15px] leading-snug font-semibold"
        onclick={() => expanded = !expanded}
      >
        {#if !expanded || !mode || editing}<Icon name="bell" class="ml-3.5 text-text-secondary" />{/if}
        <span class="flex-1">
          {#if !expanded}Следить за {target.label}?
          {:else if !available}{target.label} · наблюдение недоступно
          {:else if editing}{editing === "condition" ? "Какие ответы важны?" : "Что поручить агенту?"}
          {:else if mode}{target.label} · {mode === "work" ? "Автозапуск" : "Уведомления"}
          {:else}Следить за {target.label}?{/if}
        </span>
        <Icon name={expanded ? "chevron-down" : "chevron-up"} class="text-text-secondary" />
      </button>
      <button aria-label="Отклонить предложение" disabled={busy} onclick={() => answer()}><Icon name="x" size={18} /></button>
    </div>

    {#if expanded}
      <fieldset disabled={busy} class="min-w-0 px-3 pb-2 text-sm">
        {#if !available}
          <p class="text-text-secondary">{target.project} · Проверьте привязку и доступ к поручениям.</p>
          {#if error}<p class="text-status-danger" role="alert">{error}</p>{/if}
          <button class="choice" onclick={() => answer()}>Отклонить предложение</button>
        {:else if editing}
          <textarea
            bind:this={input}
            bind:value={draft}
            aria-label={editing === "condition" ? "Условие отбора" : "Задание агенту"}
            rows={3}
            class="block w-full resize-none rounded-xl border border-border-default bg-bg-canvas p-2 text-base"
          ></textarea>
          {#if [...draft.trim()].length > editingLimit}
            <p role="alert" class="text-status-danger">Максимум {editingLimit} символов</p>
          {/if}
          <div class="flex justify-between">
            <button onclick={() => edit()}>Отмена</button>
            <button
              class="text-accent"
              disabled={!draft.trim() || [...draft.trim()].length > editingLimit}
              onclick={() => { if (editing) text[editing] = draft.trim(); void edit(); }}
            >Готово</button>
          </div>
        {:else}
          {#if error}<p bind:this={notice} class="pb-2 scroll-mt-16 text-status-danger" role="alert">{error}</p>{/if}
          {#if !mode}
            <p class="pb-2 text-[13px] text-text-secondary">{target.project}</p>
            <p class="pb-2">Новые комментарии и ревью до слияния или закрытия.</p>
            <div class="divide-y divide-border-default overflow-hidden rounded-xl bg-[#262623]">
              <button class="option text-accent" onclick={() => answer("all")}>Уведомлять обо всех</button>
              <button class="option" bind:this={notify} onclick={() => choose("notify")}>
                Уведомлять по условию <Icon name="chevron-right" size={15} />
              </button>
              <button class="option" bind:this={work} onclick={() => choose("work")}>
                Запускать агента по условию <Icon name="chevron-right" size={15} />
              </button>
            </div>
            <p class="pt-2 text-[13px] text-text-secondary">Чат отложится до первого уведомления.</p>
          {:else}
            <p class="pb-1 font-semibold">{mode === "work" ? "Когда запускать агента" : "Когда уведомлять меня"}</p>
            <button bind:this={when} class="field" onclick={() => edit("condition")} aria-label={"Изменить условие · " + text.condition}>
              <span>{text.condition}</span><Icon name="pencil" />
            </button>
            <p class="pt-1 text-[13px] leading-snug text-text-secondary">ИИ проверит новые комментарии и ревью по этому условию.</p>
            {#if mode === "work"}
              <p class="pt-3 pb-1 font-semibold">Что отправить агенту</p>
              <button bind:this={job} class="field" onclick={() => edit("reason")} aria-label={"Изменить задание · " + text.reason}>
                <span>{text.reason}</span><Icon name="pencil" />
              </button>
              <p id="discussion-tools" class="pt-1 text-[13px] leading-snug text-text-secondary">Агент продолжит этот чат со всеми его инструментами.</p>
            {/if}
            <button class="choice mt-3" onclick={() => answer(mode)} aria-describedby={mode === "work" ? "discussion-tools" : undefined}>
              {mode === "work" ? "Разрешить автозапуск" : "Включить уведомления"}
            </button>
          {/if}
        {/if}
      </fieldset>
    {/if}
  </section>
{/if}

<style>
  .offer {
    margin: calc(1px - 0.625rem) calc(1px - 0.6875rem) 0.625rem;
    border-bottom: 1px solid var(--color-border-default);
    border-radius: var(--composer-top-radius) var(--composer-top-radius) 0 0;
    max-height: min(63dvh, 30rem);
    overflow-y: auto;
    overflow-wrap: anywhere;
    overscroll-behavior: contain;
  }
  button {
    cursor: pointer;
    min-width: 44px;
    min-height: 44px;
    display: flex;
    align-items: center;
    justify-content: center;
  }
  button:disabled { opacity: 0.55; cursor: default; }
  button:enabled:hover { filter: brightness(1.12); }
  .field, .choice, .option {
    width: 100%;
    text-align: left;
    justify-content: space-between;
    padding: 0.5rem 0.625rem;
    gap: 0.5rem;
  }
  .field {
    border-radius: 0.75rem;
    white-space: pre-wrap;
    background: #262623;
  }
  .choice { color: var(--color-accent); font-weight: 600; justify-content: center; background: #232c33; border-radius: 0.75rem; margin-bottom: 0.25rem; }
</style>
