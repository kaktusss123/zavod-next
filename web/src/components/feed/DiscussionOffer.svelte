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
  let filter = $state(false);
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
  let more = $state<HTMLButtonElement>();
  let when = $state<HTMLButtonElement>();
  let job = $state<HTMLButtonElement>();

  async function choose(show: boolean) {
    filter = show;
    error = "";
    await tick();
    (show ? when : more)?.focus({ preventScroll: true });
  }

  async function edit(field?: Field) {
    const previous = editing;
    editing = field;
    error = "";
    if (field) draft = text[field];
    await tick();
    (field ? input : previous === "condition" ? when : job)?.focus({ preventScroll: true });
  }

  async function answer(mode?: Mode) {
    if (done || busy) return;
    const base = { ruleId: rule.id, expectedSeq: seq };
    error = await send(mode ? {
      ...base, action: "accept_discussion",
      spec: {
        reviewUrl: rule.spec.reviewUrl, at: "", zone: "", daily: false,
        discussion: mode, condition: mode === "all" ? undefined : text.condition,
        reason: mode === "all" ? "Комментарии и ревью" : mode === "notify" ? "Важные ответы" : text.reason,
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
      {#if expanded && filter && !editing}
        <button aria-label="Назад" disabled={busy} onclick={() => choose(false)}><Icon name="arrow-left" /></button>
      {/if}
      <button
        bind:this={fold}
        aria-expanded={expanded}
        class="min-w-0 flex-1 gap-2 py-2 text-left text-[15px] leading-snug font-semibold"
        onclick={() => expanded = !expanded}
      >
        {#if !expanded || !filter || editing}<Icon name="bell" class="ml-3.5 text-text-secondary" />{/if}
        <span class="flex-1">
          {#if !expanded}Следить за {target.label}?
          {:else if !available}{target.label} · наблюдение недоступно
          {:else if editing}{editing === "condition" ? "Какие ответы важны?" : "Что поручить агенту?"}
          {:else if filter}Ответы в {target.label}
          {:else}Отложить чат и сообщать о комментариях и ревью в {target.label}?{/if}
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
          {#if !filter}<p class="pb-2 text-[13px] leading-snug text-text-secondary">{target.project} · До слияния или закрытия.</p>{/if}
          {#if error}<p bind:this={notice} class="pb-2 scroll-mt-16 text-status-danger" role="alert">{error}</p>{/if}
          {#if !filter}
            <div class="grid grid-cols-[1fr_1.25fr] gap-1.5 pb-1 font-semibold">
              <button class="rounded-full bg-[#efefe9] text-[#141413]" onclick={() => answer("all")}>Обо всех</button>
              <button class="gap-1 rounded-full bg-[#2c2c29]" bind:this={more} onclick={() => choose(true)}>
                Только о важных <Icon name="chevron-right" size={14} />
              </button>
            </div>
          {:else}
            <p class="pb-2 text-[13px] leading-snug text-text-secondary">ИИ проверяет комментарии и ревью.</p>
            <p class="mb-1 font-semibold">Условие срабатывания</p>
            <button bind:this={when} class="field" onclick={() => edit("condition")} aria-label={"Изменить условие · " + text.condition}>
              <span>{text.condition}</span><Icon name="pencil" />
            </button>
            <p class="pt-2 font-semibold">Что делать при совпадении?</p>
            <button class="choice" onclick={() => answer("notify")}>Только уведомлять меня</button>
            <p class="border-t border-border-default pt-2 pb-1 font-semibold">Задание для автозапуска</p>
            <button bind:this={job} class="field" onclick={() => edit("reason")} aria-label={"Изменить задание · " + text.reason}>
              <span>{text.reason}</span><Icon name="pencil" />
            </button>
            <p id="discussion-tools" class="pt-1 text-[13px] leading-snug text-text-secondary">В этом чате со всеми инструментами.</p>
            <button class="choice" onclick={() => answer("work")} aria-describedby="discussion-tools">Уведомлять и запускать агента</button>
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
  .field, .choice {
    width: 100%;
    text-align: left;
    justify-content: space-between;
    padding: 0.5rem 0.25rem;
  }
  .field {
    padding-inline: 0.625rem;
    gap: 0.75rem;
    border-radius: 0.75rem;
    white-space: pre-wrap;
    background: #262623;
  }
  .choice { color: var(--color-accent); font-weight: 600; justify-content: center; background: #232c33; border-radius: 0.75rem; margin-block: 0.25rem; }
</style>
