<script lang="ts">
  import { untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { ApiError, type AtlassianApi } from "../../lib/api.js";

  type Product = Schemas["AtlassianProduct"];
  type Connection = Schemas["AtlassianConnection"];
  interface Props {
    api: AtlassianApi;
    nodeId: string;
    online: boolean;
    remote: boolean;
    highlighted: boolean;
    loginRequested?: boolean;
  }
  let { api, nodeId, online, remote, highlighted, loginRequested = false }: Props = $props();
  const products = [
    { id: "jira", name: "Jira", summary: "Задачи и комментарии" },
    { id: "confluence", name: "Confluence", summary: "Поиск и чтение страниц" },
  ] as const;
  let connections = $state<Connection[] | null>(null);
  let unavailable = $state<Product[]>([]);
  let editing = $state<Product | null>(null);
  let removing = $state<Product | null>(null);
  let edition = $state<Schemas["AtlassianEdition"]>("cloud");
  let baseUrl = $state("");
  let email = $state("");
  let cloudId = $state("");
  let token = $state("");
  let keys = $state("");
  let all = $state(false);
  let busy = $state(false);
  let error = $state("");
  let notice = $state("");
  let jiraUpdated = $state(false);
  let sequence = 0;

  function reset() {
    editing = removing = null;
    error = notice = token = "";
  }

  function edit(product: Product, current?: Connection) {
    reset();
    editing = product;
    edition = current?.edition ?? "cloud";
    baseUrl = current?.baseUrl ?? "";
    email = current?.email ?? "";
    cloudId = current?.cloudId ?? "";
    all = current?.scope[0] === "*";
    keys = all ? "" : current?.scope.join(", ") ?? "";
  }

  async function request(action: () => Promise<Schemas["AtlassianStatus"]>, success = "") {
    const seq = ++sequence;
    busy = true;
    error = notice = "";
    try {
      const result = await action();
      if (seq !== sequence) return;
      if (editing === "jira" || removing === "jira") jiraUpdated = true;
      reset();
      connections = result.connections;
      unavailable = result.unavailable ?? [];
      notice = success;
    } catch (err) {
      if (seq !== sequence) return;
      const msg = err instanceof Error ? err.message : "";
      if (err instanceof ApiError && (err.isNotFound || msg.includes("unknown peer method"))) {
        reset();
        connections = null;
        error = "API Jira и Confluence недоступен. Проверьте версию Завода на сервере и выбранном узле.";
      } else if (msg.includes("rejected the credentials")) error = "Не удалось войти. Проверьте токен и учётную запись.";
      else if (msg.includes("rate limit")) error = "Atlassian ограничил частоту запросов. Повторите позже.";
      else if (msg.includes("HTTPS")) error = "Проверьте адрес HTTPS, сертификат сервера и доступность сети с узла.";
      else if (msg.includes("scope") || msg.includes("space key")) error = "Проверьте права токена, адрес и ключи проектов или пространств.";
      else if (msg.includes("Cloud")) error = "Проверьте адрес сайта, почту и Cloud ID.";
      else error = "Не удалось получить ответ. Проверьте подключение и обновите статус на узле.";
    } finally {
      if (seq === sequence) busy = false;
    }
  }

  $effect(() => {
    const id = nodeId;
    const available = online;
    untrack(() => {
      sequence++;
      jiraUpdated = false;
      reset();
      busy = false;
      connections = null;
      unavailable = [];
      if (available) void request(() => api.status(id));
    });
    return () => { sequence++; };
  });

  function save(event: SubmitEvent, product: Product) {
    event.preventDefault();
    if (!online || busy) return;
    const scope = all ? ["*"] : keys.trim().split(/[,\s]+/).filter(Boolean);
    if (!all && (!scope.length || scope.length > 50 || scope.some(k => !/^[A-Za-z0-9_~.-]{1,128}$/.test(k)))) {
      error = "Укажите от 1 до 50 ключей через запятую.";
      return;
    }
    const body = {
      baseUrl: baseUrl.trim(), edition, scope, token: token.trim(),
      ...(edition === "cloud" ? { email: email.trim(), cloudId: cloudId.trim() } : {}),
    };
    token = "";
    void request(() => api.connect(nodeId, product, body),
      "Подключение проверено. Чтобы увидеть новые инструменты в открытой сессии, перезапустите её среду.");
  }
</script>

<h3 id="atlassian-title">Jira и Confluence</h3>
<div class="panel" class:highlighted data-setting-field="nodes.atlassian" role="group" aria-labelledby="atlassian-title" tabindex="-1">
  <p class="intro">Поиск и чтение через Zavod MCP во всех сессиях этого узла. Агент не получает токен.</p>
  {#if !online}
    <p class="intro">Узел недоступен. Настройки появятся после подключения.</p>
  {:else}
    {#if !connections && busy}<p class="intro" role="status">Загрузка подключений…</p>{/if}
    {#if notice}<p class="intro success" role="status">{notice}</p>{/if}
    {#if error && !editing}
      <div class="row intro">
        <p role="alert">{error}</p>
        <button type="button" disabled={busy} onclick={() => request(() => api.status(nodeId))}>Обновить статус</button>
      </div>
    {/if}
    {#if connections}
      {#each products as product (product.id)}
        {@const current = connections.find(c => c.product === product.id)}
        {@const broken = unavailable.includes(product.id)}
        <section aria-label={product.name}>
          <div class="row">
            <div class="info">
              <strong>{product.name}</strong>
              {#if current}
                {@const verify = product.id === "jira" && loginRequested && !jiraUpdated}
                <span class:success={!verify}>{current.edition === "cloud" ? "Cloud" : "Data Center"} · {current.account}</span>
                <p>{current.baseUrl}</p>
                {#if verify}<p role="alert">Не удалось открыть задачу. Проверьте адрес Jira и обновите токен, если он истёк.</p>{/if}
                <p>{current.scope[0] === "*" ? "Всё доступное учётной записи" : current.scope.join(", ")}</p>
              {:else if broken}
                <p role="alert">Не удалось прочитать сохранённые данные. Подключите заново или удалите токен с узла.</p>
              {:else}
                <p>{product.summary}</p>
              {/if}
            </div>
            {#if !editing && !removing}
              <div class="actions">
                <button type="button" disabled={busy} onclick={() => edit(product.id, current)}>{current ? "Изменить" : broken ? "Подключить заново" : "Подключить"}</button>
                {#if current || broken}
                  <button type="button" disabled={busy} onclick={() => { reset(); removing = product.id; }}>Отключить</button>
                {/if}
              </div>
            {/if}
          </div>
          {#if removing === product.id}
            <p>Удалить токен {product.name} с узла и закрыть доступ для всех его сессий?</p>
            <div class="actions">
              <button type="button" disabled={busy} onclick={reset}>Отмена</button>
              <button type="button" class="remove" disabled={busy} onclick={() => request(() => api.disconnect(nodeId, product.id), "Токен удалён с узла.")}>Удалить токен</button>
            </div>
          {:else if editing === product.id}
            <form onsubmit={event => save(event, product.id)} autocomplete="off">
              <fieldset disabled={busy}>
                <label>Редакция
                  <select bind:value={edition} onchange={() => { token = error = ""; baseUrl = email = cloudId = ""; }}>
                    <option value="cloud">Cloud</option>
                    <option value="datacenter">Data Center</option>
                  </select>
                </label>
                <label>Адрес сайта {product.name}
                  <input type="url" required pattern="https://.+" bind:value={baseUrl}
                    placeholder={edition === "cloud" ? "https://team.atlassian.net" : "https://tools.example.org/" + product.id} />
                </label>
                {#if edition === "cloud"}
                  <label>Почта Atlassian<input type="email" required bind:value={email} placeholder="name@example.org" /></label>
                  <label>Cloud ID для токена с областями доступа
                    <input type="text" bind:value={cloudId} placeholder="Необязательно" />
                  </label>
                {/if}
                <label>{edition === "cloud" ? "API-токен" : "Персональный токен доступа"}
                  <input type="password" autocomplete="new-password" required maxlength="8192" bind:value={token} placeholder={current ? "Введите токен заново" : ""} />
                </label>
                <label>{product.id === "jira" ? "Ключи проектов Jira" : "Ключи пространств Confluence"}
                  <input type="text" bind:value={keys} placeholder={all ? "Все доступные" : "TEAM, DOCS"} disabled={all} required={!all} />
                </label>
                <label class="check"><input type="checkbox" bind:checked={all} />Все {product.id === "jira" ? "проекты" : "пространства"}, доступные учётной записи</label>
                {#if remote}<p>При сохранении токен пройдёт через Hub на выбранный узел.</p>{/if}
                {#if error}<p role="alert">{error}</p>{/if}
                <div class="actions">
                  <button type="button" onclick={reset}>Отмена</button>
                  <button type="submit" class="primary" disabled={!token.trim()}>{busy ? "Проверка…" : "Проверить и сохранить"}</button>
                </div>
              </fieldset>
            </form>
          {/if}
        </section>
      {/each}
    {/if}
  {/if}
</div>

<style>
  h3 { margin: 1.375rem 0 .56rem; font-size: .9375rem; font-weight: 560; color: #ecebe6; }
  .panel { scroll-margin-block-start: 2.5rem; border: 1px solid #f0ece01c; border-radius: .75rem; background: #1a1b19; color: #b4b7b1; font-size: .8125rem; line-height: 1.45; }
  .highlighted { border-color: var(--zavod-accent); }
  .intro, section { padding: .8rem 1rem; }
  section { display: grid; gap: .75rem; border-top: 1px solid #f0ece018; }
  .row, .actions { display: flex; flex-wrap: wrap; align-items: center; gap: .5rem; justify-content: space-between; }
  .actions { justify-content: flex-end; }
  p, .info { min-width: 0; overflow-wrap: anywhere; margin: 0; }
  strong { color: #ecebe6; font-size: .875rem; margin-right: .5rem; }
  .success { color: #86d4a1; }
  [role="alert"], .remove { color: #ff9289; }
  form, section, label { min-width: 0; }
  fieldset { display: grid; min-width: 0; gap: .75rem; padding: .8rem; background: #151614; border-radius: .55rem; border: 1px solid #f0ece022; }
  label { display: grid; gap: .25rem; }
  .check { display: flex; min-height: 2.5rem; align-items: center; gap: .5rem; }
  input:not([type="checkbox"]), select, button { min-height: 2.5rem; min-width: 0; border-radius: .4rem; padding: .4rem .65rem; border: 1px solid #454642; color: #ecebe6; background: #101110; }
  input:not([type="checkbox"]), select { width: 100%; }
  input[type="text"]:disabled { background: var(--zavod-bg-hover); border-color: var(--zavod-border-subtle); color: var(--zavod-text-muted); }
  input:disabled::placeholder { color: var(--zavod-text-muted); }
  .check input { width: 1rem; height: 1rem; flex-shrink: 0; accent-color: var(--zavod-accent); }
  form { container-type: inline-size; }
  @container (min-width: 34rem) {
    fieldset { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    fieldset > :is(.actions, .check, p) { grid-column: 1 / -1; }
  }
  button { cursor: pointer; background: transparent; }
  button:hover:enabled { border-color: #b4b7b1; }
  button.primary { color: #171715; background: #e6e5da; font-weight: 550; }
  button:disabled { opacity: .5; cursor: default; }
  :is(button, input, select):focus-visible { outline: 2px solid #9ebce3; outline-offset: 2px; }
</style>
