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
  type TextPart = { text: string; hit: boolean };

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

  const NUMERIC_QUERY = /^#?([1-9][0-9]{0,9})$/;
  const FULL_KEY_QUERY = /^[A-Z][A-Z0-9_]*-[1-9][0-9]*$/i;

  let input: HTMLInputElement;
  let choices: HTMLDivElement;
  let site = $state("");
  let cloudId = "";
  let query = $state("");
  let myIssues = $state<Result | null>(null);
  let serverResult = $state<Result | null>(null);
  let serverQuery = $state<string | null>(null);
  let preview = $state<Issue | null>(null);
  let busy = $state(false);
  let error = $state("");
  let errorCanOpenSettings = $state(false);
  let requestedText = $state<string | undefined>(undefined);
  let activeIndex = $state(0);
  let request: AbortController | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const isTaskMode = $derived(mode === "session-task");
  const trimmedQuery = $derived(query.trim());
  const numericMatch = $derived(trimmedQuery.match(NUMERIC_QUERY));
  const numericDigits = $derived(numericMatch ? numericMatch[1] : null);
  const hasFreshServerResult = $derived(
    trimmedQuery !== "" && serverQuery === trimmedQuery && serverResult !== null,
  );

  const myKeySet = $derived.by(() => {
    const map: Record<string, true> = Object.create(null);
    for (const item of myIssues?.issues ?? []) {
      map[item.key.toUpperCase()] = true;
    }
    return map;
  });

  const knownMyProjects = $derived.by(() => {
    const out: string[] = [];
    const seen: Record<string, true> = Object.create(null);
    for (const item of myIssues?.issues ?? []) {
      const dash = item.key.indexOf("-");
      if (dash <= 0) continue;
      const proj = item.key.slice(0, dash).toUpperCase();
      if (seen[proj]) continue;
      seen[proj] = true;
      out.push(proj);
    }
    return out;
  });

  const localMatches = $derived.by<Issue[]>(() => {
    const base = myIssues?.issues ?? [];
    if (!trimmedQuery || base.length === 0) return [];
    if (trimmedQuery.includes("://") || trimmedQuery.startsWith("//")) return [];
    return base.filter((issue) => matchesLocalIssue(issue, trimmedQuery));
  });

  const sections = $derived.by(() => {
    if (!trimmedQuery) {
      return {
        mine: myIssues?.issues ?? [],
        others: [] as Issue[],
        truncated: Boolean(myIssues?.truncated),
        isLocalOnly: false,
      };
    }
    if (hasFreshServerResult && serverResult) {
      const mine: Issue[] = [];
      const others: Issue[] = [];
      for (const issue of serverResult.issues) {
        const isMine =
          issue.mine === true ||
          (issue.mine === undefined && Boolean(myKeySet[issue.key.toUpperCase()]));
        if (isMine) mine.push(issue);
        else others.push(issue);
      }
      return {
        mine,
        others,
        truncated: serverResult.truncated,
        isLocalOnly: false,
      };
    }
    return {
      mine: localMatches,
      others: [] as Issue[],
      truncated: false,
      isLocalOnly: true,
    };
  });

  const flatIssues = $derived([...sections.mine, ...sections.others]);
  const hasVisibleList = $derived(
    !trimmedQuery
      ? myIssues !== null
      : hasFreshServerResult || localMatches.length > 0,
  );
  const showFullLoading = $derived(
    busy && !preview && (!site || flatIssues.length === 0),
  );
  const showInlineSync = $derived(
    busy && Boolean(site) && !preview && flatIssues.length > 0,
  );

  $effect(() => {
    const count = flatIssues.length;
    if (count === 0 || activeIndex >= count) {
      activeIndex = 0;
    }
  });

  function matchesLocalIssue(issue: Issue, raw: string): boolean {
    const digitsMatch = raw.match(NUMERIC_QUERY);
    if (digitsMatch) {
      const digits = digitsMatch[1];
      const dash = issue.key.indexOf("-");
      const numPart = dash >= 0 ? issue.key.slice(dash + 1) : "";
      if (numPart === digits || numPart.startsWith(digits)) return true;
      return issue.title.toLowerCase().includes(digits);
    }
    const tokens = raw.toLowerCase().split(/\s+/).filter(Boolean);
    if (tokens.length === 0) return true;
    const hay = `${issue.key} ${issue.title}`.toLowerCase();
    return tokens.every((tok) => hay.includes(tok));
  }

  function splitHighlight(text: string, raw: string): TextPart[] {
    if (!raw || raw.includes("://") || raw.startsWith("//")) {
      return [{ text, hit: false }];
    }
    const digitsMatch = raw.match(NUMERIC_QUERY);
    let tokens: string[];
    if (digitsMatch) {
      tokens = [digitsMatch[1]];
    } else {
      const unique: Record<string, true> = Object.create(null);
      for (const tok of raw.split(/\s+/)) {
        if (tok.length >= 2) unique[tok.toLowerCase()] = true;
      }
      tokens = Object.keys(unique).sort((a, b) => b.length - a.length);
    }
    if (tokens.length === 0) return [{ text, hit: false }];
    const escaped = tokens.map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
    const re = new RegExp(`(${escaped.join("|")})`, "ig");
    const parts: TextPart[] = [];
    let lastIndex = 0;
    for (const match of text.matchAll(re)) {
      const idx = match.index ?? 0;
      if (idx > lastIndex) {
        parts.push({ text: text.slice(lastIndex, idx), hit: false });
      }
      parts.push({ text: match[0], hit: true });
      lastIndex = idx + match[0].length;
    }
    if (lastIndex < text.length) {
      parts.push({ text: text.slice(lastIndex), hit: false });
    }
    return parts.length > 0 ? parts : [{ text, hit: false }];
  }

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
          serverResult = null;
          serverQuery = null;
          preview = null;
        } else if (first?.description !== undefined) {
          preview = first;
        } else {
          serverResult = data;
          serverQuery = text;
          activeIndex = 0;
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
    serverResult = null;
    serverQuery = null;
    preview = null;
    error = "";
    errorCanOpenSettings = false;
    activeIndex = 0;
    const text = query.trim();
    if (text.length >= 2) {
      timer = setTimeout(() => void load(text), 280);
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

  function captureEscape(event: KeyboardEvent) {
    if (event.key !== "Escape") return;
    if (preview && hasVisibleList) {
      event.preventDefault();
      event.stopPropagation();
      back();
    } else if (query) {
      event.preventDefault();
      event.stopPropagation();
      clearQuery();
    }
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
      const target = flatIssues[activeIndex] ?? flatIssues[0];
      if (target) handleRowClick(target);
      else if (site) void load("");
      return;
    }
    if (preview) {
      focusChoice(1);
      return;
    }
    if (hasFreshServerResult) {
      const target = flatIssues[activeIndex] ?? flatIssues[0];
      if (target) {
        handleRowClick(target);
        return;
      }
    }
    void load(text);
  }

  function back() {
    if (preview && hasVisibleList) {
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
<div class="jpRoot" onkeydowncapture={captureEscape} onkeydown={navigate}>
  <div class="jpHeader">
    {#if onBack || (preview && hasVisibleList)}
      <button
        type="button"
        class="jpBack"
        onclick={back}
        aria-label={preview && hasVisibleList ? "К списку задач" : "К материалам"}
      >
        <Icon name="arrow-left" size={14} />
        <span>{preview && hasVisibleList ? "Список" : "Jira"}</span>
      </button>
    {/if}

    <form class="jpSearchForm" onsubmit={search}>
      <span class="jpSearchIcon" aria-hidden="true">
        <Icon
          name={busy && site ? "loader-circle" : "search"}
          size={13}
          class={busy && site ? "motion-safe:animate-spin" : ""}
        />
      </span>
      <input
        bind:this={input}
        class="jpSearchInput"
        type="text"
        aria-label="Поиск задачи Jira"
        placeholder="Номер 11442, ключ, ссылка или текст…"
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

    {#if showInlineSync}
      <div class="jpSyncRail" aria-hidden="true">
        <div class="jpSyncBar"></div>
      </div>
    {/if}
  </div>

  <div class="jpBody" bind:this={choices}>
    {#if showFullLoading}
      <div class="jpState" role="status">
        <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
        <span>
          {#if !site}
            Проверяем подключение Jira…
          {:else if requestedText && FULL_KEY_QUERY.test(requestedText.trim())}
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
    {:else if hasVisibleList}
      {@const isMineOnly = !trimmedQuery}
      {#if flatIssues.length}
        <span class="sr-only" role="status">Найдено задач: {flatIssues.length}</span>
      {/if}
      <div class="jpGroups">
        {#if sections.mine.length > 0}
          <div class="jpGroup" data-section="mine">
            <div class="jpSectionHead">
              <span>{isMineOnly ? "Мои открытые задачи" : "Мои задачи"}</span>
              <span class="jpSectionSub">
                {#if isMineOnly}
                  недавно обновлённые
                {:else if sections.isLocalOnly}
                  {busy ? "дозагрузка из Jira…" : "из ваших задач"}
                {:else}
                  {sections.mine.length}
                {/if}
              </span>
            </div>
            <div class="jpList">
              {#each sections.mine as issue, i (issue.key)}
                {@const tone = statusTone(issue.status, issue.statusCategory)}
                {@const isCurrent = Boolean(currentTaskKey && currentTaskKey.toUpperCase() === issue.key.toUpperCase())}
                {@const isActive = i === activeIndex}
                <button
                  type="button"
                  class="jpRow"
                  class:jpRowSelected={isActive}
                  class:jpRowActive={isCurrent}
                  onmouseenter={() => (activeIndex = i)}
                  onfocus={() => (activeIndex = i)}
                  onclick={() => handleRowClick(issue)}
                >
                  <span class="jpRowMain">
                    <span class="jpRowMeta">
                      <span class="jpLamp jpLamp-{tone}" aria-hidden="true"></span>
                      <strong class="jpKey">
                        {#each splitHighlight(issue.key, trimmedQuery) as part, pi (pi)}
                          {#if part.hit}<mark class="jpMatch jpMatchKey">{part.text}</mark>{:else}{part.text}{/if}
                        {/each}
                      </strong>
                      {#if issue.status}
                        <span class="jpStatus jpStatus-{tone}">{issue.status}</span>
                      {/if}
                      {#if isCurrent}
                        <span class="jpCurrentTag">текущая</span>
                      {/if}
                    </span>
                    <span class="jpRowTitle">
                      {#each splitHighlight(issue.title, trimmedQuery) as part, pi (pi)}
                        {#if part.hit}<mark class="jpMatch">{part.text}</mark>{:else}{part.text}{/if}
                      {/each}
                    </span>
                  </span>
                  <span class="jpRowAction" aria-hidden="true">
                    {#if isCurrent}
                      <Icon name="check" size={13} class="jpRowCheck" />
                    {:else if isActive}
                      <kbd class="jpKbd">↵</kbd>
                    {:else if !isTaskMode}
                      <Icon name="chevron-right" size={13} class="jpRowChev" />
                    {/if}
                  </span>
                </button>
              {/each}
            </div>
          </div>
        {/if}

        {#if sections.others.length > 0}
          <div class="jpGroup" data-section="others">
            <div class="jpSectionHead">
              <span>Другие в Jira</span>
              <span class="jpSectionSub">{sections.others.length}</span>
            </div>
            <div class="jpList">
              {#each sections.others as issue, j (issue.key)}
                {@const rowIdx = sections.mine.length + j}
                {@const tone = statusTone(issue.status, issue.statusCategory)}
                {@const isCurrent = Boolean(currentTaskKey && currentTaskKey.toUpperCase() === issue.key.toUpperCase())}
                {@const isActive = rowIdx === activeIndex}
                <button
                  type="button"
                  class="jpRow jpRowSecondary"
                  class:jpRowSelected={isActive}
                  class:jpRowActive={isCurrent}
                  onmouseenter={() => (activeIndex = rowIdx)}
                  onfocus={() => (activeIndex = rowIdx)}
                  onclick={() => handleRowClick(issue)}
                >
                  <span class="jpRowMain">
                    <span class="jpRowMeta">
                      <span class="jpLamp jpLamp-{tone}" aria-hidden="true"></span>
                      <strong class="jpKey">
                        {#each splitHighlight(issue.key, trimmedQuery) as part, pi (pi)}
                          {#if part.hit}<mark class="jpMatch jpMatchKey">{part.text}</mark>{:else}{part.text}{/if}
                        {/each}
                      </strong>
                      {#if issue.status}
                        <span class="jpStatus jpStatus-{tone}">{issue.status}</span>
                      {/if}
                      {#if issue.assignee}
                        <span class="jpAssignee">{issue.assignee}</span>
                      {/if}
                    </span>
                    <span class="jpRowTitle">
                      {#each splitHighlight(issue.title, trimmedQuery) as part, pi (pi)}
                        {#if part.hit}<mark class="jpMatch">{part.text}</mark>{:else}{part.text}{/if}
                      {/each}
                    </span>
                  </span>
                  <span class="jpRowAction" aria-hidden="true">
                    {#if isCurrent}
                      <Icon name="check" size={13} class="jpRowCheck" />
                    {:else if isActive}
                      <kbd class="jpKbd">↵</kbd>
                    {:else if !isTaskMode}
                      <Icon name="chevron-right" size={13} class="jpRowChev" />
                    {/if}
                  </span>
                </button>
              {/each}
            </div>
          </div>
        {/if}

        {#if flatIssues.length === 0}
          <div class="jpEmpty" role="status">
            {#if isMineOnly}
              <p>На вас нет открытых задач в доступных проектах. Введите номер (<code class="jpInlineCode">11442</code>), ключ (<code class="jpInlineCode">TEAM-123</code>), ссылку или слова из названия.</p>
            {:else if numericDigits}
              <p>По номеру «{numericDigits}» задач не найдено.</p>
              <p class="jpEmptyHint">
                {#if knownMyProjects.length > 0 && knownMyProjects.length <= 3}
                  Проверили ваши недавние проекты ({knownMyProjects.join(", ")}) и названия. Для другого проекта укажите ключ целиком, например <code class="jpInlineCode">TEAM-{numericDigits}</code>.
                {:else}
                  Проверили ваши недавние проекты и названия. Для другого проекта укажите ключ целиком, например <code class="jpInlineCode">TEAM-{numericDigits}</code>.
                {/if}
              </p>
              <button type="button" class="jpBtn jpBtnGhost" onclick={clearQuery}>
                Очистить запрос
              </button>
            {:else}
              <p>По запросу «{trimmedQuery}» задач не найдено.</p>
              <button type="button" class="jpBtn jpBtnGhost" onclick={clearQuery}>
                Очистить запрос
              </button>
            {/if}
          </div>
        {/if}

        {#if sections.truncated}
          <p class="jpListNote">Показаны первые {flatIssues.length} — уточните запрос или введите ключ.</p>
        {/if}
      </div>
    {:else if trimmedQuery.length === 1 && !busy}
      <div class="jpEmpty" role="status">
        <p class="jpEmptyHint">Введите ещё символ или нажмите <kbd class="jpKbd">↵</kbd> для поиска в Jira.</p>
      </div>
    {/if}
  </div>

  {#if !hideFooter}
    <div class="jpFooter">
      <span class="jpHints">
        {#if preview}
          <kbd class="jpKbd">↵</kbd> {isTaskMode ? "выбрать" : "вставить"} · <kbd class="jpKbd">Esc</kbd> {hasVisibleList ? "к списку" : "закрыть"}
        {:else}
          <kbd class="jpKbd">↑↓</kbd> выбор · <kbd class="jpKbd">↵</kbd> {isTaskMode ? "выбрать" : "открыть"} · <kbd class="jpKbd">Esc</kbd> {query ? "очистить" : "закрыть"}
        {/if}
      </span>
      {#if site && onSettings}
        <button type="button" class="jpSettingsBtn" onclick={() => onSettings?.()}>
          <Icon name="settings" size={12} />
          <span>{isTaskMode ? "Настройки Jira" : "Настройки"}</span>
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
    color: var(--zavod-text-primary);
  }

  .jpHeader {
    position: relative;
    display: flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0 0 0.4375rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
    flex: none;
  }

  .jpSyncRail {
    position: absolute;
    left: 0;
    right: 0;
    bottom: -1px;
    height: 1.5px;
    overflow: hidden;
    pointer-events: none;
  }

  .jpSyncBar {
    width: 38%;
    height: 100%;
    background: linear-gradient(90deg, transparent, var(--zavod-accent), transparent);
    animation: jp-sync-sweep 800ms cubic-bezier(0.4, 0, 0.2, 1) infinite;
  }

  @keyframes jp-sync-sweep {
    from {
      transform: translateX(-100%);
    }
    to {
      transform: translateX(320%);
    }
  }

  .jpBack {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    flex: none;
    height: 2rem;
    padding: 0 0.4375rem;
    border: 0;
    border-radius: 0.375rem;
    background: transparent;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.8125rem;
    cursor: pointer;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpBack:hover {
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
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
    color: var(--zavod-text-muted);
    pointer-events: none;
  }

  .jpSearchInput {
    width: 100%;
    min-width: 0;
    height: 2rem;
    padding: 0 1.75rem 0 1.75rem;
    border-radius: 0.4375rem;
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-code);
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.78125rem;
    transition: border-color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpSearchInput::placeholder {
    color: var(--zavod-text-faint);
  }

  .jpSearchInput:focus {
    outline: none;
    border-color: rgba(148, 199, 242, 0.42);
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
    color: var(--zavod-text-muted);
    cursor: pointer;
  }

  .jpClear:hover {
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
  }

  .jpBody {
    min-height: 0;
    flex: 1;
    overflow-y: auto;
    overscroll-behavior: contain;
    overflow-wrap: anywhere;
    padding: 0.375rem 0 0.25rem;
  }

  .jpState {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.625rem;
    font-size: 0.78125rem;
    color: var(--zavod-text-muted);
  }

  .jpGroups {
    display: flex;
    flex-direction: column;
    gap: 0.625rem;
  }

  .jpGroup {
    display: flex;
    flex-direction: column;
    gap: 0.125rem;
  }

  .jpSectionHead {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.125rem 0.625rem 0.125rem;
    font-size: 0.6875rem;
    font-weight: 500;
    letter-spacing: 0.01em;
    color: var(--zavod-text-muted);
  }

  .jpSectionSub {
    font-weight: 400;
    font-size: 0.65625rem;
    font-variant-numeric: tabular-nums;
    color: var(--zavod-text-faint);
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
    position: relative;
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    width: 100%;
    padding: 0.4375rem 0.625rem 0.4375rem 0.6875rem;
    border: 0;
    border-radius: 0.4375rem;
    background: transparent;
    color: var(--zavod-text-primary);
    text-align: left;
    cursor: pointer;
    transition: background-color 110ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpRow:hover {
    background: var(--zavod-bg-surface);
  }

  .jpRowSelected {
    background: rgba(148, 199, 242, 0.08);
  }

  .jpRowSelected::before {
    content: "";
    position: absolute;
    left: 2px;
    top: 0.4375rem;
    bottom: 0.4375rem;
    width: 2px;
    border-radius: 2px;
    background: var(--zavod-accent);
  }

  .jpRowActive {
    background: rgba(79, 214, 156, 0.08);
  }

  .jpRow:focus-visible {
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

  .jpLamp {
    width: 6px;
    height: 6px;
    border-radius: 999px;
    flex: none;
  }

  .jpLamp-progress {
    background: var(--zavod-accent);
  }

  .jpLamp-done {
    background: var(--zavod-status-online);
  }

  .jpLamp-waiting {
    background: var(--zavod-status-waiting);
  }

  .jpLamp-neutral {
    background: var(--lamp-done);
  }

  .jpRoot :global(.jpMark) {
    color: var(--zavod-accent);
  }

  .jpKey {
    font-family: var(--font-mono);
    font-size: 0.75rem;
    font-weight: 550;
    font-variant-numeric: tabular-nums;
    letter-spacing: -0.01em;
    color: var(--zavod-accent);
  }

  .jpStatus {
    display: inline-flex;
    align-items: center;
    padding: 0.0625rem 0.3125rem;
    border-radius: 0.25rem;
    font-size: 0.65625rem;
    font-weight: 500;
    line-height: 1.25;
  }

  .jpStatus-neutral {
    background: rgba(240, 236, 224, 0.06);
    color: var(--zavod-text-secondary);
  }

  .jpStatus-progress {
    background: rgba(148, 199, 242, 0.12);
    color: #a9d1f4;
  }

  .jpStatus-done {
    background: rgba(79, 214, 156, 0.12);
    color: #8adbb0;
  }

  .jpStatus-waiting {
    background: rgba(227, 163, 59, 0.13);
    color: #efc06e;
  }

  .jpAssignee {
    margin-left: auto;
    max-width: 7rem;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 0.65625rem;
    color: var(--zavod-text-faint);
  }

  .jpCurrentTag {
    font-size: 0.65625rem;
    color: var(--zavod-status-online);
  }

  .jpRowTitle {
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    font-size: 0.8125rem;
    line-height: 1.32;
    color: var(--zavod-text-primary);
  }

  .jpRowSecondary .jpRowTitle {
    color: var(--zavod-text-secondary);
  }

  .jpMatch {
    border-radius: 2px;
    padding: 0 1px;
    background: rgba(227, 163, 59, 0.22);
    color: #f6e7c1;
  }

  .jpMatchKey {
    background: rgba(148, 199, 242, 0.24);
    color: #dceeff;
  }

  .jpRowAction {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    min-width: 1.25rem;
    flex: none;
  }

  .jpRoot :global(.jpRowChev) {
    color: var(--zavod-text-faint);
  }

  .jpRoot :global(.jpRowCheck) {
    color: var(--zavod-status-online);
  }

  .jpKbd {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0.0625rem 0.3125rem;
    border-radius: 0.25rem;
    border: 1px solid var(--zavod-border-default);
    background: var(--zavod-bg-code);
    color: var(--zavod-text-secondary);
    font-family: var(--font-mono);
    font-size: 0.65625rem;
    line-height: 1.25;
  }

  .jpListNote {
    margin: 0.125rem 0 0;
    padding: 0.125rem 0.625rem;
    font-size: 0.6875rem;
    color: var(--zavod-text-faint);
  }

  .jpEmpty {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 0.4375rem;
    padding: 0.625rem;
  }

  .jpEmpty p {
    margin: 0;
    font-size: 0.78125rem;
    line-height: 1.45;
    color: var(--zavod-text-secondary);
  }

  .jpEmpty .jpEmptyHint {
    font-size: 0.71875rem;
    color: var(--zavod-text-muted);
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
    color: var(--zavod-status-danger);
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
    padding: 0.375rem 0.625rem 0.375rem;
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
    color: var(--zavod-text-muted);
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
    border-radius: 0.4375rem;
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-code);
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
    color: var(--zavod-text-secondary);
    white-space: pre-line;
  }

  .jpDescEmpty {
    color: var(--zavod-text-faint);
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
    color: var(--zavod-text-muted);
  }

  .jpBtn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.3125rem;
    height: 1.9375rem;
    padding: 0 0.75rem;
    border-radius: 0.4375rem;
    border: 1px solid var(--zavod-border-default);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.78125rem;
    font-weight: 500;
    cursor: pointer;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .jpBtn:hover:enabled {
    background: var(--zavod-bg-elevated);
  }

  .jpBtn:active:enabled {
    transform: scale(0.97);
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
    color: var(--zavod-text-secondary);
  }

  .jpBtnGhost:hover:enabled {
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
  }

  .jpFooter {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.25rem 0.5rem;
    padding: 0.375rem 0.5rem 0.125rem;
    border-top: 1px solid var(--zavod-border-subtle);
    flex: none;
  }

  .jpHints {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem;
    font-size: 0.6875rem;
    color: var(--zavod-text-faint);
  }

  .jpSettingsBtn {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.125rem 0.375rem;
    border: 0;
    border-radius: 0.3125rem;
    background: transparent;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.6875rem;
    cursor: pointer;
  }

  .jpSettingsBtn:hover {
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-primary);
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

    .jpSyncBar {
      animation: none;
      width: 100%;
      opacity: 0.5;
    }

    .jpBtn:active:enabled {
      transform: none;
    }
  }
</style>
