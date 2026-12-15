<script lang="ts">
  import { onMount, tick } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { ApiError, type AtlassianApi } from "../../lib/api.js";
  import Icon from "../ui/Icon.svelte";

  type Issue = Schemas["JiraIssue"];
  type Result = Schemas["JiraLookupResult"];

  interface Props {
    api?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    nodeId: string | null;
    onBack: () => void;
    onSettings?: () => void;
    onInsert?: (text: string) => void;
  }
  let { api, nodeId, onBack, onSettings, onInsert }: Props = $props();

  let input: HTMLInputElement;
  let choices: HTMLDivElement;
  let site = $state("");
  let cloudId = "";
  let query = $state("");
  let result = $state<Result | null>(null);
  let preview = $state<Issue | null>(null);
  let truncated = $state(false);
  let busy = $state(false);
  let error = $state("");
  let requestedText: string | undefined;
  let request: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  function cancel() {
    clearTimeout(timer);
    request?.abort();
    busy = false;
  }

  async function load(text?: string) {
    cancel();
    error = "";
    if (!nodeId || !api) {
      error = nodeId ? "Проверьте версию Завода на узле." : "Сначала выберите узел для сессии.";
      return;
    }
    requestedText = text;
    const fromChoice = choices.contains(document.activeElement);
    busy = true;
    const controller = new AbortController();
    request = controller;
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(25_000)]);
    try {
      if (!text) {
        const status = await api.status(nodeId, signal);
        if (controller.signal.aborted) return;
        const jira = status.connections.find(c => c.product === "jira");
        if (!jira) {
          onSettings?.();
          return;
        }
        site = jira.baseUrl;
        cloudId = jira.cloudId;
        await tick();
        if (!controller.signal.aborted) input.focus();
      } else {
        const data = await api.lookupJiraIssues(nodeId, { site, cloudId, query: text }, signal);
        if (controller.signal.aborted) return;
        const first = data.issues[0];
        if (first?.description !== undefined) {
          preview = first;
          truncated = data.truncated;
        } else {
          result = data;
        }
      }
    } catch (err) {
      if (controller.signal.aborted) return;
      const unsupported = err instanceof ApiError && err.message.includes("unknown peer method");
      if (site && unsupported) {
        error = "Поиск Jira недоступен. Обновите Завод на выбранном узле.";
      } else if (err instanceof ApiError && (err.isConflict || (!site && (err.isNotFound || unsupported)))) {
        onSettings?.();
      } else if (err instanceof ApiError && err.isNotFound) {
        error = "Задача не найдена или недоступна. Проверьте ключ и права на проект.";
      } else if (err instanceof ApiError && err.status === 400) {
        error = "Укажите ключ, короткий запрос или ссылку на задачу в подключённой Jira.";
      } else if (err instanceof ApiError && err.message.includes("rate limit")) {
        error = "Jira ограничила частоту запросов. Повторите поиск позже.";
      } else {
        error = "Не удалось связаться с Jira. Проверьте соединение и повторите попытку.";
      }
    } finally {
      if (!controller.signal.aborted) {
        busy = false;
        if (fromChoice) {
          await tick();
          if (!controller.signal.aborted) focusChoice(1);
        }
      }
    }
  }

  onMount(() => {
    void load();
    return cancel;
  });

  function change(value: string) {
    cancel();
    query = value;
    result = preview = null;
    error = "";
    const text = query.trim();
    if (text.length >= 2) timer = setTimeout(() => void load(text), 350);
  }

  function focusChoice(direction: number) {
    const buttons = Array.from(choices.querySelectorAll<HTMLButtonElement>("button:enabled"));
    const index = buttons.findIndex(button => button === document.activeElement);
    const next = index < 0 ? (direction > 0 ? 0 : buttons.length - 1) : index + direction;
    (buttons[next] ?? input).focus();
  }

  function navigate(event: KeyboardEvent) {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      focusChoice(event.key === "ArrowDown" ? 1 : -1);
    }
  }

  function search(event: SubmitEvent) {
    event.preventDefault();
    if (busy || !query.trim()) return;
    if (error) void load(requestedText);
    else if (preview || result?.issues.length) focusChoice(1);
    else void load(query.trim());
  }

  function back() {
    if (preview && result) {
      preview = null;
      input.focus();
    } else onBack();
  }

  function snapshot(issue: Issue) {
    const lines = [
      `${issue.key} — ${issue.title}`,
      issue.url,
      ...(issue.status ? [`Статус: ${issue.status}`] : []),
      "",
      issue.description ?? "",
    ];
    if (truncated) lines.push("[Начало описания. Полный текст доступен в Jira.]");
    return lines.join("\n").split(/\r\n?|\n/).map(line => "> " + line).join("\n");
  }
</script>

<div class="picker">
  <form onsubmit={search}>
    <button type="button" class="back" onclick={back} aria-label={preview && result ? "К результатам поиска" : "К материалам"}>
      <Icon name="chevron-left" size={16} /><span>Jira</span>
    </button>
    <input
      bind:this={input}
      type="search"
      aria-label="Поиск задачи Jira"
      placeholder="Ключ, ссылка, текст"
      value={query}
      oninput={e => change(e.currentTarget.value)}
      onkeydown={navigate}
      disabled={!site}
      maxlength="4096"
      autocomplete="off"
      spellcheck="false"
    />
    <button type="submit" class="find" aria-label="Найти задачу" disabled={busy || !query.trim()}>
      <Icon name="search" size={17} />
    </button>
  </form>
  <div class="choices" bind:this={choices}>
    {#if busy}
      <p role="status">{site ? "Ищем задачу в Jira…" : "Проверяем подключение Jira…"}</p>
    {:else if error}
      <p role="alert">{error}</p>
      {#if nodeId && api}
        <button type="button" class="retry" onclick={() => load(requestedText)}>Повторить</button>
      {/if}
    {:else if preview}
      {@const issue = preview}
      <div class="summary" role="status">
        <div class="meta"><strong>{issue.key}</strong><span>{issue.status}</span></div>
        <div>{issue.title}</div>
        <p class="description">{issue.description?.trim() || "У задачи нет описания."}</p>
      </div>
      <div class="actions">
        <button type="button" onclick={() => onInsert?.(issue.url)} onkeydown={navigate}>Вставить ссылку</button>
        {#if issue.description?.trim()}
          <button type="button" onclick={() => onInsert?.(snapshot(issue))} onkeydown={navigate}>
            {truncated ? "С началом описания" : "С описанием"}
          </button>
        {/if}
      </div>
    {:else if result}
      {#if result.issues.length}<span class="sr-only" role="status">Найдено задач: {result.issues.length}</span>{/if}
      {#each result.issues as issue (issue.key)}
        <button type="button" class="match" onclick={() => load(issue.key)} onkeydown={navigate}>
          <span class="meta"><strong>{issue.key}</strong><span>{issue.status}</span></span>
          <span class="title">{issue.title}</span>
        </button>
      {:else}
        <p role="status">Задач не найдено. Попробуйте другой запрос.</p>
      {/each}
      {#if result.truncated}<p>Показаны первые {result.issues.length} задач. Уточните запрос.</p>{/if}
    {:else if site}
      <p>{site.replace(/^https:\/\//, "")}</p>
    {/if}
  </div>
</div>

<style>
  .picker { display: flex; flex-direction: column; min-height: 0; gap: .25rem; font-size: .84375rem; }
  form, .actions, .meta { display: flex; align-items: center; gap: .5rem; }
  form { padding-bottom: .25rem; gap: .25rem; border-bottom: 1px solid var(--zavod-border-default); }
  /* Keep the input next to the composer as the results grow away from it. */
  :global([data-side="top"]) .picker { flex-direction: column-reverse; }
  :global([data-side="top"]) form { padding: .25rem 0 0; border: 0; border-top: 1px solid var(--zavod-border-default); }
  input, button { border-radius: .5rem; min-height: 2.5rem; }
  input { flex: 1; min-width: 0; background: var(--zavod-bg-field); border: 1px solid var(--zavod-border-strong); padding: 0 .625rem; }
  button { cursor: pointer; display: inline-flex; align-items: center; justify-content: center; gap: .25rem; padding: .5rem; color: var(--zavod-text-primary); }
  button:hover:enabled { background: var(--zavod-bg-active); }
  button:active:enabled { background: var(--zavod-accent-soft); }
  button:disabled { opacity: .45; cursor: default; }
  :is(button, input):focus-visible { outline: 2px solid var(--zavod-accent); outline-offset: -2px; }
  .back { color: var(--zavod-text-secondary); }
  .find { width: 2.5rem; }
  .choices { min-height: 0; overflow-y: auto; overscroll-behavior: contain; overflow-wrap: anywhere; }
  .summary, .match, p { padding: .5rem .625rem; }
  .match { display: grid; width: 100%; grid-template-columns: minmax(0, 1fr); text-align: left; gap: .125rem; }
  .meta { flex-wrap: wrap; font-size: .75rem; color: var(--zavod-text-muted); }
  strong { color: var(--zavod-accent); font-weight: 550; }
  .title, .description { display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
  p { margin: 0; font-size: .8125rem; color: var(--zavod-text-muted); }
  .description { padding: 0; margin-top: .25rem; -webkit-line-clamp: 3; }
  [role="alert"] { color: var(--zavod-status-danger); }
  .retry { color: var(--zavod-accent); }
  .actions { padding: .25rem; flex-wrap: wrap; }
  .actions button { flex: 1 0 auto; border: 1px solid var(--zavod-border-default); }
  .actions button:first-child { background: var(--zavod-primary-bg); color: var(--zavod-primary-fg); font-weight: 550; }
  .actions button:first-child:hover { opacity: .9; }
  @media (max-width: 23rem) {
    .back { width: 2.75rem; }
    .back span { display: none; }
  }
  @media (max-width: 40rem) {
    input { font-size: 1rem; }
    input, button { min-height: 2.75rem; }
    .find { width: 2.75rem; }
  }
</style>
