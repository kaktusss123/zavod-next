<script lang="ts">
  import { onMount, tick } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { ApiError, type AtlassianApi } from "../../lib/api.js";
  import { setJiraConnected } from "../../lib/atlassianStatusCache.svelte.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Issue = Schemas["JiraIssue"];
  type Result = Schemas["JiraLookupResult"];
  type SessionTask = Schemas["SessionTask"];

  interface Props {
    api?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    nodeId: string | null;
    mode?: "mention" | "session-task";
    currentTaskKey?: string | null;
    hideFooter?: boolean;
    onBack?: () => void;
    onSettings?: () => void;
    onNotConnected?: () => void;
    onInsert?: (text: string) => void;
    onSelectTask?: (task: SessionTask) => void;
  }

  let {
    api,
    nodeId,
    mode = "mention",
    currentTaskKey = null,
    hideFooter = false,
    onBack,
    onSettings,
    onNotConnected,
    onInsert,
    onSelectTask,
  }: Props = $props();

  let input: HTMLInputElement;
  let choices: HTMLDivElement;
  let site = $state("");
  let cloudId = "";
  let query = $state("");
  let myIssues = $state<Result | null>(null);
  let result = $state<Result | null>(null);
  let preview = $state<Issue | null>(null);
  let busy = $state(false);
  let error = $state("");
  let errorCanOpenSettings = $state(false);
  let requestedText = $state<string | undefined>(undefined);
  let request: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const isTaskMode = $derived(mode === "session-task");
  const visibleList = $derived(query.trim() ? result : myIssues);

  function statusTone(status: string, category?: string): "done" | "progress" | "waiting" | "neutral" {
    const cat = category?.trim().toLowerCase() ?? "";
    if (cat === "done") return "done";
    if (cat === "indeterminate") return "progress";
    if (cat === "new") return "neutral";
    const s = status.trim().toLowerCase();
    if (!s) return "neutral";
    if (/(done|closed|resolved|fixed|готов|закрыт|выполнен|решен)/.test(s)) return "done";
    if (/(block|wait|hold|pause|блок|ожид|пауз)/.test(s)) return "waiting";
    if (/(progress|review|testing|active|работ|ревью|проверк|тест)/.test(s)) return "progress";
    return "neutral";
  }

  function toSessionTask(issue: Issue): SessionTask {
    return {
      key: issue.key,
      title: issue.title,
      url: issue.url,
      source: "jira",
    };
  }

  function cancel() {
    clearTimeout(timer);
    request?.abort();
    busy = false;
  }

  async function load(text?: string) {
    cancel();
    error = "";
    errorCanOpenSettings = false;
    if (!nodeId || !api) {
      error = nodeId ? "Проверьте версию Завода на узле." : "Сначала выберите узел для сессии.";
      return;
    }
    requestedText = text;
    const fromChoice = choices?.contains(document.activeElement) ?? false;
    busy = true;
    const controller = new AbortController();
    request = controller;
    const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(25_000)]);
    try {
      if (text === undefined) {
        const status = await api.status(nodeId, signal);
        if (controller.signal.aborted) return;
        const jira = status.connections.find((c) => c.product === "jira");
        setJiraConnected(api, nodeId, Boolean(jira));
        if (!jira) {
          if (onNotConnected) onNotConnected();
          else onSettings?.();
          return;
        }
        site = jira.baseUrl;
        cloudId = jira.cloudId;
        await tick();
        if (!controller.signal.aborted) input?.focus();
        const mine = await api.lookupJiraIssues(nodeId, { site, cloudId, query: "" }, signal);
        if (controller.signal.aborted) return;
        myIssues = mine;
      } else {
        const data = await api.lookupJiraIssues(nodeId, { site, cloudId, query: text }, signal);
        if (controller.signal.aborted) return;
        const first = data.issues[0];
        if (text === "") {
          myIssues = data;
          result = null;
          preview = null;
        } else if (first?.description !== undefined) {
          preview = first;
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
        if (onNotConnected && !site) {
          onNotConnected();
        } else if (isTaskMode) {
          error = "Jira отклонила сохранённый токен или адрес изменился. Обновите настройки.";
          errorCanOpenSettings = Boolean(onSettings);
        } else if (onSettings) {
          onSettings();
        } else {
          error = "Подключение Jira недоступно или токен истёк.";
        }
      } else if (err instanceof ApiError && err.isNotFound) {
        error = "Задача не найдена или недоступна. Проверьте ключ и разрешённые проекты.";
        errorCanOpenSettings = true;
      } else if (err instanceof ApiError && err.status === 400) {
        error = "Укажите ключ задачи, ссылку на подключённую Jira или более простой текстовый запрос.";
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
    errorCanOpenSettings = false;
    const text = query.trim();
    if (text.length >= 2) {
      timer = setTimeout(() => void load(text), 350);
    } else if (text.length === 0 && site && !myIssues) {
      void load("");
    }
  }

  function clearQuery() {
    change("");
    void tick().then(() => input?.focus());
  }

  function focusChoice(direction: number) {
    const buttons = Array.from(choices.querySelectorAll<HTMLButtonElement>("button:enabled"));
    const index = buttons.findIndex((button) => button === document.activeElement);
    const next = index < 0 ? (direction > 0 ? 0 : buttons.length - 1) : index + direction;
    (buttons[next] ?? input).focus();
  }

  function navigate(event: KeyboardEvent) {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      if (choices.querySelector("button:enabled")) {
        event.preventDefault();
        focusChoice(event.key === "ArrowDown" ? 1 : -1);
      }
    } else if (preview && (event.key === "ArrowRight" || event.key === "ArrowLeft") && choices.contains(document.activeElement)) {
      event.preventDefault();
      focusChoice(event.key === "ArrowRight" ? 1 : -1);
    } else if (event.key === "Escape" && preview && visibleList) {
      event.preventDefault();
      event.stopPropagation();
      back();
    }
  }

  function search(event: SubmitEvent) {
    event.preventDefault();
    if (busy) return;
    if (error) {
      void load(requestedText);
      return;
    }
    const text = query.trim();
    if (!text) {
      if (visibleList?.issues.length) focusChoice(1);
      else if (site) void load("");
      return;
    }
    if (preview || result?.issues.length) focusChoice(1);
    else void load(text);
  }

  function back() {
    if (preview && visibleList) {
      preview = null;
      void tick().then(() => input?.focus());
    } else if (onBack) {
      onBack();
    }
  }

  function handleRowClick(issue: Issue) {
    if (isTaskMode && onSelectTask) {
      onSelectTask(toSessionTask(issue));
    } else {
      void load(issue.key);
    }
  }
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="jpRoot" onkeydown={navigate}>
  <div class="jpHeader">
    {#if onBack || (preview && visibleList)}
      <button
        type="button"
        class="jpBack"
        onclick={back}
        aria-label={preview && visibleList ? "К списку задач" : "К материалам"}
      >
        <Icon name="arrow-left" size={14} />
        <span>{preview && visibleList ? "Список" : "Jira"}</span>
      </button>
    {/if}

    <form class="jpSearchForm" onsubmit={search}>
      <span class="jpSearchIcon" aria-hidden="true">
        <Icon name={busy && site ? "loader-circle" : "search"} size={13} class={busy && site ? "motion-safe:animate-spin" : ""} />
      </span>
      <input
        bind:this={input}
        class="jpSearchInput"
        type="text"
        aria-label="Поиск задачи Jira"
        placeholder="Ключ TEAM-123, ссылка или текст…"
        value={query}
        oninput={(e) => change(e.currentTarget.value)}
        disabled={!site}
        maxlength="4096"
        autocomplete="off"
        spellcheck="false"
      />
      {#if query}
        <button type="button" class="jpClear" aria-label="Очистить поиск" onclick={clearQuery}>
          <Icon name="x" size={13} />
        </button>
      {/if}
    </form>
  </div>

  <div class="jpBody" bind:this={choices}>
    {#if busy && !preview}
      <div class="jpState" role="status">
        <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
        <span>
          {#if !site}
            Проверяем подключение Jira…
          {:else if requestedText && /^[A-Z][A-Z0-9_]*-[1-9][0-9]*$/i.test(requestedText.trim())}
            Загружаем {requestedText.trim().toUpperCase()}…
          {:else if !requestedText}
            Загружаем ваши открытые задачи…
          {:else}
            Ищем задачи в Jira…
          {/if}
        </span>
      </div>
    {:else if error}
      <div class="jpError">
        <div class="jpErrorRow" role="alert">
          <Icon name="circle-alert" size={14} class="jpErrorIcon" />
          <p>{error}</p>
        </div>
        <div class="jpErrorActions">
          {#if nodeId && api}
            <button type="button" class="jpBtn" onclick={() => void load(requestedText)}>
              Повторить
            </button>
          {/if}
          {#if errorCanOpenSettings && onSettings}
            <button type="button" class="jpBtn jpBtnGhost" onclick={() => onSettings?.()}>
              Настройки Jira
            </button>
          {/if}
        </div>
      </div>
    {:else if preview}
      {@const issue = preview}
      {@const hasDesc = Boolean(issue.description?.trim())}
      {@const tone = statusTone(issue.status, issue.statusCategory)}
      {@const externalHref = safeExternalHttpUrl(issue.url)}
      {@const isCurrentTask = Boolean(currentTaskKey && currentTaskKey.toUpperCase() === issue.key.toUpperCase())}
      <div class="jpPreview" role="status">
        <div class="jpPreviewHead">
          <div class="jpPreviewMeta">
            <AtlassianMark product="jira" size={13} class="jpMark" />
            <strong class="jpKey">{issue.key}</strong>
            {#if issue.status}
              <span class="jpStatus jpStatus-{tone}">{issue.status}</span>
            {/if}
          </div>
          {#if externalHref}
            <a
              class="jpExternal"
              href={externalHref}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={`Открыть ${issue.key} в Jira`}
            >
              <span>Открыть</span>
              <Icon name="external-link" size={11} />
            </a>
          {/if}
        </div>

        <div class="jpPreviewTitle">{issue.title}</div>

        <div class="jpExcerpt">
          <p class="jpDesc" class:jpDescEmpty={!hasDesc}>
            {issue.description?.trim() || "У задачи нет описания."}
          </p>
        </div>

        <div class="jpPreviewActions">
          {#if isTaskMode}
            <button
              type="button"
              class="jpBtn jpBtnPrimary"
              onclick={() => onSelectTask?.(toSessionTask(issue))}
            >
              {isCurrentTask ? "Оставить задачей сессии" : "Выбрать задачей сессии"}
            </button>
          {:else}
            <button
              type="button"
              class="jpBtn jpBtnPrimary"
              onclick={() => onInsert?.(issue.url)}
            >
              Вставить ссылку
            </button>
            {#if onSelectTask && !isCurrentTask}
              <button
                type="button"
                class="jpBtn"
                onclick={() => onSelectTask?.(toSessionTask(issue))}
              >
                Сделать задачей сессии
              </button>
            {/if}
          {/if}
        </div>

        <p class="jpConsequence">
          {#if isTaskMode}
            Ключ, название и ссылка попадут в контекст сессии — агент прочитает описание, связи, комментарии и вложения через Jira MCP.
          {:else}
            Вставит ссылку в черновик — агент сам прочитает описание, связи, комментарии и вложения через Jira MCP.
          {/if}
        </p>
      </div>
    {:else if visibleList}
      {@const isMine = !query.trim()}
      {#if visibleList.issues.length}
        <span class="sr-only" role="status">Найдено задач: {visibleList.issues.length}</span>
      {/if}
      <div class="jpList">
        {#if isMine && visibleList.issues.length > 0}
          <div class="jpSectionHead">
            <span>Мои открытые задачи</span>
            <span class="jpSectionSub">недавно обновлённые</span>
          </div>
        {/if}
        {#each visibleList.issues as issue (issue.key)}
          {@const tone = statusTone(issue.status, issue.statusCategory)}
          {@const activeTask = Boolean(currentTaskKey && currentTaskKey.toUpperCase() === issue.key.toUpperCase())}
          <button
            type="button"
            class="jpRow"
            class:jpRowActive={activeTask}
            onclick={() => handleRowClick(issue)}
          >
            <span class="jpRowMain">
              <span class="jpRowMeta">
                <AtlassianMark product="jira" size={12} class="jpMark" />
                <strong class="jpKey">{issue.key}</strong>
                {#if issue.status}
                  <span class="jpStatus jpStatus-{tone}">{issue.status}</span>
                {/if}
                {#if activeTask}
                  <span class="jpCurrentTag">текущая</span>
                {/if}
              </span>
              <span class="jpRowTitle">{issue.title}</span>
            </span>
            <Icon name={isTaskMode ? (activeTask ? "check" : "plus") : "chevron-right"} size={14} class="jpRowChev" />
          </button>
        {:else}
          <div class="jpEmpty" role="status">
            {#if isMine}
              <p>На вас нет открытых задач в доступных проектах. Введите ключ (<code class="jpInlineCode">TEAM-123</code>), ссылку или слова из названия.</p>
            {:else}
              <p>По запросу «{query.trim()}» задач не найдено.</p>
              <button type="button" class="jpBtn jpBtnGhost" onclick={clearQuery}>
                Очистить запрос
              </button>
            {/if}
          </div>
        {/each}
        {#if visibleList.truncated}
          <p class="jpListNote">Показаны первые {visibleList.issues.length} — введите текст или ключ для поиска.</p>
        {/if}
      </div>
    {/if}
  </div>

  {#if !hideFooter}
    <div class="jpFooter">
      <span class="jpHints">
        {#if preview}
          Enter {isTaskMode ? "выбрать" : "вставить"} · Esc {visibleList ? "к списку" : "закрыть"}
        {:else}
          ↑↓ выбор · Enter {isTaskMode ? "выбрать" : "открыть"} · Esc закрыть
        {/if}
      </span>
      {#if site && onSettings}
        <button type="button" class="jpSettingsBtn" onclick={() => onSettings?.()}>
          <Icon name="settings" size={12} />
          <span>Настройки</span>
        </button>
      {/if}
    </div>
  {/if}
</div>

<style>
  .jpRoot {
    display: flex;
    flex-direction: column;
    min-height: 0;
    flex: 1;
    gap: 0.25rem;
    color: var(--zavod-text-primary);
  }

  .jpHeader {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    padding-bottom: 0.375rem;
    border-bottom: 1px solid #303030;
    flex: none;
  }

  .jpBack {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    flex: none;
    height: 1.875rem;
    padding: 0 0.4375rem;
    border: 0;
    border-radius: 0.375rem;
    background: transparent;
    color: #aaa9a2;
    font: inherit;
    font-size: 0.8125rem;
    cursor: pointer;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpBack:hover {
    background: #313131;
    color: #eeeeee;
  }

  .jpSearchForm {
    position: relative;
    display: flex;
    align-items: center;
    flex: 1;
    min-width: 0;
  }

  .jpSearchIcon {
    position: absolute;
    left: 0.5625rem;
    display: inline-flex;
    align-items: center;
    color: #8e8e88;
    pointer-events: none;
  }

  .jpSearchInput {
    width: 100%;
    min-width: 0;
    height: 1.875rem;
    padding: 0 1.75rem 0 1.75rem;
    border-radius: 0.4375rem;
    border: 1px solid #3d3d3d;
    background: #1e1e1e;
    color: #eeeeee;
    font: inherit;
    font-size: 0.78125rem;
    transition: border-color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpSearchInput::placeholder {
    color: #8e8e8e;
  }

  .jpSearchInput:focus {
    outline: none;
    border-color: #6e6d68;
  }

  .jpSearchInput:disabled {
    opacity: 0.5;
  }

  .jpClear {
    position: absolute;
    right: 0.25rem;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.375rem;
    height: 1.375rem;
    border: 0;
    border-radius: 0.3125rem;
    background: transparent;
    color: #9c9b95;
    cursor: pointer;
  }

  .jpClear:hover {
    background: #313131;
    color: #eeeeee;
  }

  .jpBody {
    min-height: 0;
    flex: 1;
    overflow-y: auto;
    overscroll-behavior: contain;
    overflow-wrap: anywhere;
  }

  .jpState {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.625rem;
    font-size: 0.78125rem;
    color: #9c9b95;
  }

  .jpSectionHead {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.25rem 0.625rem 0.1875rem;
    font-size: 0.71875rem;
    font-weight: 500;
    color: #a5a49c;
  }

  .jpSectionSub {
    font-weight: 400;
    font-size: 0.6875rem;
    color: #7d7c76;
  }

  .jpInlineCode {
    font-family: var(--font-mono);
    font-size: 0.71875rem;
    color: var(--zavod-accent);
  }

  .jpList {
    display: flex;
    flex-direction: column;
    gap: 0.125rem;
  }

  .jpRow {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    width: 100%;
    padding: 0.4375rem 0.625rem;
    border: 0;
    border-radius: 0.5rem;
    background: transparent;
    color: #eeeeee;
    text-align: left;
    cursor: pointer;
    transition: background-color 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpRow:hover {
    background: #2b2b2b;
  }

  .jpRowActive {
    background: rgba(148, 199, 242, 0.08);
  }

  .jpRow:focus-visible {
    background: #282828;
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .jpRowMain {
    display: flex;
    flex-direction: column;
    gap: 0.1875rem;
    min-width: 0;
    flex: 1;
  }

  .jpRowMeta,
  .jpPreviewMeta {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }

  .jpRoot :global(.jpMark) {
    color: var(--zavod-accent);
  }

  .jpKey {
    font-family: var(--font-mono);
    font-size: 0.75rem;
    font-weight: 550;
    color: var(--zavod-accent);
  }

  .jpStatus {
    display: inline-flex;
    align-items: center;
    padding: 0.0625rem 0.375rem;
    border-radius: 0.25rem;
    font-size: 0.65625rem;
    font-weight: 500;
    line-height: 1.3;
  }

  .jpStatus-neutral {
    background: #242423;
    color: #bdbeb8;
  }

  .jpStatus-progress {
    background: rgba(148, 199, 242, 0.13);
    color: #a9d1f4;
  }

  .jpStatus-done {
    background: rgba(79, 214, 156, 0.13);
    color: #8adbb0;
  }

  .jpStatus-waiting {
    background: rgba(227, 163, 59, 0.14);
    color: #efc06e;
  }

  .jpCurrentTag {
    font-size: 0.65625rem;
    color: #8adbb0;
  }

  .jpRowTitle {
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    font-size: 0.8125rem;
    line-height: 1.3;
    color: #ededed;
  }

  .jpRow :global(.jpRowChev) {
    color: #777670;
    flex: none;
  }

  .jpRow:hover :global(.jpRowChev),
  .jpRow:focus-visible :global(.jpRowChev) {
    color: #cfcfc9;
  }

  .jpListNote {
    margin: 0.25rem 0 0;
    padding: 0.25rem 0.625rem;
    font-size: 0.71875rem;
    color: #8e8e88;
  }

  .jpEmpty {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 0.5rem;
    padding: 0.625rem;
  }

  .jpEmpty p {
    margin: 0;
    font-size: 0.78125rem;
    line-height: 1.45;
    color: #9c9b95;
  }

  .jpError {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.625rem;
  }

  .jpErrorRow {
    display: flex;
    align-items: flex-start;
    gap: 0.4375rem;
    font-size: 0.78125rem;
    line-height: 1.4;
    color: #f3a19a;
  }

  .jpErrorRow p {
    margin: 0;
  }

  .jpErrorRow :global(.jpErrorIcon) {
    flex: none;
    margin-top: 0.125rem;
  }

  .jpErrorActions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .jpPreview {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.5rem 0.625rem 0.375rem;
  }

  .jpPreviewHead {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem 0.5rem;
  }

  .jpExternal {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    font-size: 0.71875rem;
    color: #9c9b95;
    text-decoration: none;
  }

  .jpExternal:hover {
    color: var(--zavod-accent);
  }

  .jpPreviewTitle {
    font-size: 0.84375rem;
    font-weight: 550;
    line-height: 1.35;
    color: var(--zavod-text-primary);
  }

  .jpExcerpt {
    display: flex;
    flex-direction: column;
    gap: 0.3125rem;
    padding: 0.5rem 0.625rem;
    border-radius: 0.5rem;
    border: 1px solid rgba(240, 236, 224, 0.07);
    background: #101010;
  }

  .jpDesc {
    margin: 0;
    display: -webkit-box;
    line-clamp: 4;
    -webkit-line-clamp: 4;
    -webkit-box-orient: vertical;
    overflow: hidden;
    font-size: 0.75rem;
    line-height: 1.45;
    color: #bdbeb8;
    white-space: pre-line;
  }

  .jpDescEmpty {
    color: #7d7c76;
    font-style: normal;
  }

  .jpPreviewActions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    padding-top: 0.125rem;
  }

  .jpConsequence {
    margin: 0;
    font-size: 0.6875rem;
    line-height: 1.35;
    color: #8e8e88;
  }

  .jpBtn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.3125rem;
    height: 1.9375rem;
    padding: 0 0.75rem;
    border-radius: 0.4375rem;
    border: 1px solid rgba(240, 236, 224, 0.14);
    background: #1e1e1c;
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.78125rem;
    font-weight: 500;
    cursor: pointer;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpBtn:hover:enabled {
    background: #2a2a28;
  }

  .jpBtn:active:enabled {
    transform: scale(0.98);
  }

  .jpBtnPrimary {
    border-color: transparent;
    background: var(--zavod-primary-bg);
    color: var(--zavod-primary-fg);
  }

  .jpBtnPrimary:hover:enabled {
    background: #ffffff;
  }

  .jpBtnGhost {
    border-color: transparent;
    background: transparent;
    color: #bdbeb8;
  }

  .jpBtnGhost:hover:enabled {
    background: #282828;
    color: #eeeeee;
  }

  .jpFooter {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.25rem 0.5rem;
    margin-top: 0.125rem;
    padding: 0.25rem 0.5rem 0.125rem;
    border-top: 1px solid #2c2c2c;
    flex: none;
  }

  .jpHints {
    font-size: 0.71875rem;
    color: #8e8e88;
  }

  .jpSettingsBtn {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.125rem 0.375rem;
    border: 0;
    border-radius: 0.3125rem;
    background: transparent;
    color: #9c9b95;
    font: inherit;
    font-size: 0.71875rem;
    cursor: pointer;
  }

  .jpSettingsBtn:hover {
    background: #282828;
    color: #eeeeee;
  }

  @media (max-width: 23rem) {
    .jpBack span {
      display: none;
    }
  }

  @media (max-width: 40rem), (pointer: coarse) {
    .jpBack {
      min-height: 2.5rem;
      min-width: 2.5rem;
    }

    .jpSearchInput {
      height: 2.5rem;
      padding-right: 2.5rem;
      font-size: 1rem;
    }

    .jpBtn {
      min-height: 2.5rem;
      padding: 0 0.875rem;
    }

    .jpRow {
      min-height: 2.75rem;
    }

    .jpClear {
      width: 2.25rem;
      height: 2.25rem;
      right: 0.125rem;
    }

    .jpSettingsBtn,
    .jpExternal {
      min-height: 2.5rem;
      padding: 0 0.5rem;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .jpBack,
    .jpSearchInput,
    .jpRow,
    .jpBtn {
      transition: none;
    }

    .jpBtn:active:enabled {
      transform: none;
    }
  }
</style>
