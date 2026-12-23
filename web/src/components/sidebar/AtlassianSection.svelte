<script lang="ts">
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { ApiError, type AtlassianApi } from "../../lib/api.js";
  import { setJiraConnected } from "../../lib/atlassianStatusCache.svelte.js";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import Icon from "../ui/Icon.svelte";

  type Product = Schemas["AtlassianProduct"];
  type Edition = Schemas["AtlassianEdition"];
  type AccessMode = Schemas["AtlassianAccessMode"];
  type Connection = Schemas["AtlassianConnection"];

  interface Props {
    api: AtlassianApi;
    nodeId: string;
    online: boolean;
    remote: boolean;
    highlighted: boolean;
    loginRequested?: boolean;
    onConnectionChanged?: (nodeId: string, product: Product, connected: boolean) => void;
  }

  let {
    api,
    nodeId,
    online,
    remote,
    highlighted,
    loginRequested = false,
    onConnectionChanged,
  }: Props = $props();

  const products = [
    { id: "jira", name: "Jira", summary: "Задачи, связи, комментарии и вложения", scopePlural: "проекты", scopeExample: "TEAM, DOCS" },
    { id: "confluence", name: "Confluence", summary: "Поиск и чтение страниц пространств", scopePlural: "пространства", scopeExample: "ENG, DOCS" },
  ] as const;

  let panelEl = $state<HTMLDivElement | null>(null);
  let connections = $state<Connection[] | null>(null);
  let unavailable = $state<Product[]>([]);
  let editing = $state<Product | null>(null);
  let removing = $state<Product | null>(null);
  let edition = $state<Edition>("cloud");
  let accessMode = $state<AccessMode>("read_only");
  let baseUrl = $state("");
  let email = $state("");
  let cloudId = $state("");
  let showCloudId = $state(false);
  let token = $state("");
  let keys = $state("");
  let defaultProject = $state("");
  let busy = $state(false);
  let loadError = $state("");
  let formError = $state("");
  let redirectSuggestion = $state("");
  let notice = $state("");
  let jiraUpdated = $state(false);
  let autoOpenedForLogin = false;
  let sequence = 0;

  const parsedKeys = $derived.by(() => {
    const out: string[] = [];
    const seen: Record<string, true> = Object.create(null);
    for (const part of keys.trim().split(/[,\s]+/).filter(Boolean)) {
      const lower = part.toLowerCase();
      if (!seen[lower]) {
        seen[lower] = true;
        out.push(part);
      }
    }
    return out;
  });

  const isAllScope = $derived(
    parsedKeys.length === 0 || (parsedKeys.length === 1 && parsedKeys[0] === "*"),
  );

  function normalizeBaseUrl(raw: string, product: Product, ed: Edition): string {
    const trimmed = raw.trim().replace(/\/+$/, "");
    if (ed === "cloud" && product === "confluence" && trimmed.endsWith("/wiki")) {
      return trimmed.slice(0, -"/wiki".length);
    }
    return trimmed;
  }

  function formatHost(raw: string): string {
    return raw.replace(/^https:\/\//i, "").replace(/\/+$/, "");
  }

  function tokenHelpUrl(product: Product, ed: Edition, rawBase: string): { href: string; label: string } {
    if (ed === "cloud") {
      return {
        href: "https://id.atlassian.com/manage-profile/security/api-tokens",
        label: "Создать API-токен",
      };
    }
    try {
      const u = new URL(rawBase.trim());
      if (u.protocol === "https:" && u.hostname && !u.username && !u.password && !u.search && !u.hash) {
        const root = u.origin + u.pathname.replace(/\/+$/, "");
        const suffix =
          product === "jira"
            ? "/secure/ViewProfile.jspa?selectedTab=com.atlassian.pats.pats-plugin:jira-user-personal-access-tokens"
            : "/plugins/personalaccesstokens/usertokens.action";
        return { href: root + suffix, label: `Управление токенами на ${u.hostname}` };
      }
    } catch {
      // Fall through to official Data Center PAT documentation.
    }
    return {
      href: "https://confluence.atlassian.com/enterprise/using-personal-access-tokens-1026032365.html",
      label: "Как создать токен",
    };
  }

  function isSameTarget(product: Product, current?: Connection): boolean {
    if (!current) return false;
    if (edition !== current.edition) return false;
    if (normalizeBaseUrl(baseUrl, product, edition) !== current.baseUrl) return false;
    if (edition === "cloud") {
      if (email.trim() !== current.email || cloudId.trim() !== current.cloudId) return false;
    }
    return true;
  }

  function needsToken(product: Product, current?: Connection): boolean {
    if (!current) return true;
    if (product === "jira" && loginRequested && !jiraUpdated) return true;
    return !isSameTarget(product, current);
  }

  function submitDisabledReason(product: Product, current?: Connection): string {
    if (!baseUrl.trim()) return "Укажите адрес HTTPS.";
    if (edition === "cloud" && !email.trim()) return "Укажите почту Atlassian.";
    if (needsToken(product, current) && !token.trim()) {
      return current ? "Введите токен для проверки подключения." : "Введите токен для проверки.";
    }
    return "";
  }

  function isLikelyAuthRedirect(rawUrl: string): boolean {
    try {
      const u = new URL(rawUrl);
      if (u.protocol !== "https:") return true;
      return /\/(login|signin|sso|auth|oauth|saml|oidc|idp|adfs)(\b|\/|\.)/i.test(u.pathname);
    } catch {
      return true;
    }
  }

  function mapError(err: unknown): {
    message: string;
    unsupported: boolean;
    redirectUrl?: string;
  } {
    const msg = err instanceof Error ? err.message : "";
    if (err instanceof ApiError && (err.isNotFound || msg.includes("unknown peer method"))) {
      return {
        message: "API Jira и Confluence недоступен. Проверьте версию Завода на сервере и выбранном узле.",
        unsupported: true,
      };
    }
    const redirectMatch = /server redirected \(HTTP (\d+)\)(?: to (https?:\/\/\S+))?/i.exec(msg);
    if (redirectMatch) {
      const code = redirectMatch[1];
      const target = redirectMatch[2] ?? "";
      if (target && !isLikelyAuthRedirect(target)) {
        return {
          message: `Сервер перенаправил запрос (HTTP ${code}) на ${target}. Токен по редиректу не пересылается.`,
          unsupported: false,
          redirectUrl: target,
        };
      }
      return {
        message: target
          ? `Сервер перенаправил запрос (HTTP ${code}) на ${target}. Укажите конечный адрес без редиректа и проверьте, что токен принимается без SSO.`
          : `Сервер вернул редирект (HTTP ${code}). Укажите конечный адрес без редиректа.`,
        unsupported: false,
      };
    }
    if (msg.includes("rejected the credentials")) {
      return { message: "Не удалось войти. Проверьте токен и учётную запись.", unsupported: false };
    }
    if (msg.includes("rate limit")) {
      return { message: "Atlassian ограничил частоту запросов. Повторите позже.", unsupported: false };
    }
    if (msg.includes("HTTPS")) {
      return { message: "Проверьте адрес HTTPS, сертификат сервера и доступность сети с узла.", unsupported: false };
    }
    if (msg.includes("scope") || msg.includes("space key")) {
      return { message: "Проверьте права токена, адрес и ключи проектов или пространств.", unsupported: false };
    }
    if (msg.includes("Cloud")) {
      return { message: "Проверьте адрес сайта, почту и Cloud ID.", unsupported: false };
    }
    if (msg.includes("re-enter the token")) {
      return { message: "При смене адреса, редакции или учётной записи введите токен заново.", unsupported: false };
    }
    const statusMatch = /server returned HTTP (\d+)/i.exec(msg);
    if (statusMatch) {
      return {
        message: `Сервер вернул HTTP ${statusMatch[1]}. Проверьте адрес и доступность инстанса.`,
        unsupported: false,
      };
    }
    return { message: "Не удалось получить ответ. Проверьте подключение и обновите статус на узле.", unsupported: false };
  }

  function reset() {
    editing = removing = null;
    loadError = formError = redirectSuggestion = notice = token = "";
    defaultProject = "";
    showCloudId = false;
  }

  function closeDrawer(product: Product) {
    reset();
    void tick().then(() => {
      panelEl?.querySelector<HTMLButtonElement>(`[data-product-action="${product}"]`)?.focus();
    });
  }

  function edit(product: Product, current?: Connection) {
    reset();
    editing = product;
    edition = current?.edition ?? "cloud";
    accessMode = product === "jira" && current?.accessMode === "read_write" ? "read_write" : "read_only";
    baseUrl = current?.baseUrl ?? "";
    email = current?.email ?? "";
    cloudId = current?.cloudId ?? "";
    showCloudId = Boolean(current?.cloudId);
    keys = current?.scope[0] === "*" ? "" : (current?.scope.join(", ") ?? "");
    defaultProject = product === "jira" ? (current?.defaultProject ?? "") : "";
    void tick().then(() => {
      const form = panelEl?.querySelector<HTMLFormElement>(`#atl-url-${product}`)?.form;
      if (form && !form.contains(document.activeElement)) {
        panelEl?.querySelector<HTMLInputElement>(`#atl-url-${product}`)?.focus();
      }
    });
  }

  function startRemove(product: Product) {
    reset();
    removing = product;
    void tick().then(() => {
      const cancel = panelEl?.querySelector<HTMLButtonElement>(`[data-cancel-remove="${product}"]`);
      const drawer = cancel?.closest(".atlDangerDrawer");
      if (cancel && drawer && !drawer.contains(document.activeElement)) {
        cancel.focus();
      }
    });
  }

  function switchEdition(next: Edition, current?: Connection) {
    if (next === edition) return;
    const prevUrl = baseUrl.trim();
    edition = next;
    // Discard credentials when changing edition so a Cloud token is never sent to Data Center or vice versa.
    token = "";
    email = "";
    cloudId = "";
    showCloudId = false;
    formError = "";
    redirectSuggestion = "";
    if ((current && prevUrl === current.baseUrl) || (next === "datacenter" && /\.atlassian\.net\/?$/i.test(prevUrl))) {
      baseUrl = "";
    }
  }

  async function request(
    action: () => Promise<Schemas["AtlassianStatus"]>,
    opts: { success?: string; mutated?: Product; keepForm?: boolean; connected?: boolean } = {},
  ) {
    const seq = ++sequence;
    busy = true;
    if (opts.keepForm) {
      loadError = "";
    } else {
      loadError = formError = redirectSuggestion = notice = "";
    }
    try {
      const result = await action();
      if (seq !== sequence) return;
      const hasJira = Boolean(result.connections.find((c) => c.product === "jira"));
      setJiraConnected(api, nodeId, hasJira);
      if (opts.mutated === "jira") jiraUpdated = true;
      if (!opts.keepForm) reset();
      connections = result.connections;
      unavailable = result.unavailable ?? [];
      if (opts.success) notice = opts.success;
      if (opts.mutated && opts.connected !== undefined) {
        onConnectionChanged?.(nodeId, opts.mutated, opts.connected);
      }
      if (opts.mutated) {
        const targetProduct = opts.mutated;
        void tick().then(() => {
          if (document.activeElement === document.body || !panelEl?.contains(document.activeElement)) {
            panelEl?.querySelector<HTMLButtonElement>(`[data-product-action="${targetProduct}"]`)?.focus();
          }
        });
      }
    } catch (err) {
      if (seq !== sequence) return;
      const mapped = mapError(err);
      if (mapped.unsupported) {
        reset();
        connections = null;
        loadError = mapped.message;
      } else if (opts.keepForm || (!editing && !removing)) {
        loadError = mapped.message;
      } else {
        formError = mapped.message;
        redirectSuggestion = mapped.redirectUrl ?? "";
      }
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
      autoOpenedForLogin = false;
      reset();
      busy = false;
      connections = null;
      unavailable = [];
      if (available) void request(() => api.status(id));
    });
    return () => {
      sequence++;
    };
  });

  $effect(() => {
    if (!loginRequested) {
      autoOpenedForLogin = false;
      return;
    }
    if (!online || jiraUpdated || autoOpenedForLogin || connections === null || editing || removing) {
      return;
    }
    const currentJira = connections.find((c) => c.product === "jira");
    autoOpenedForLogin = true;
    untrack(() => {
      edit("jira", currentJira);
    });
  });

  function submitConnection(product: Product, current?: Connection) {
    if (!online || busy) return;
    const scope = isAllScope ? ["*"] : parsedKeys;
    if (!isAllScope && (scope.length > 50 || scope.some((k) => !/^[A-Za-z0-9_~.-]{1,128}$/.test(k)))) {
      formError = "Укажите до 50 ключей через запятую (латиница, цифры, _ . - ~).";
      redirectSuggestion = "";
      return;
    }
    const trimmedDefaultProject = product === "jira" ? defaultProject.trim().toUpperCase() : "";
    if (trimmedDefaultProject) {
      if (!/^[A-Za-z0-9_~.-]{1,128}$/.test(trimmedDefaultProject)) {
        formError = "Основной проект Jira должен быть ключом проекта (латиница, цифры, _ . - ~).";
        redirectSuggestion = "";
        return;
      }
      if (
        !isAllScope &&
        !scope.some((k) => k.toUpperCase() === trimmedDefaultProject)
      ) {
        formError = `Основной проект «${trimmedDefaultProject}» должен входить в список ограниченных проектов.`;
        redirectSuggestion = "";
        return;
      }
    }
    const trimmedToken = token.trim();
    const requireToken = needsToken(product, current);
    if (requireToken && !trimmedToken) {
      formError = "Введите токен для проверки подключения.";
      redirectSuggestion = "";
      return;
    }
    const body: Schemas["AtlassianLogin"] = {
      baseUrl: baseUrl.trim(),
      edition,
      scope,
      ...(product === "jira" ? { accessMode } : {}),
      ...(trimmedDefaultProject ? { defaultProject: trimmedDefaultProject } : {}),
      ...(trimmedToken ? { token: trimmedToken } : {}),
      ...(edition === "cloud" ? { email: email.trim(), cloudId: cloudId.trim() } : {}),
    };
    const successText = current && !trimmedToken
      ? "Настройки подключения обновлены и проверены."
      : "Подключение проверено.";
    void request(() => api.connect(nodeId, product, body), {
      success: successText,
      mutated: product,
      connected: true,
    });
  }

  function save(event: SubmitEvent, product: Product, current?: Connection) {
    event.preventDefault();
    submitConnection(product, current);
  }

  function applyRedirectAndRetry(product: Product, current?: Connection) {
    if (!redirectSuggestion || busy) return;
    baseUrl = redirectSuggestion;
    redirectSuggestion = "";
    formError = "";
    submitConnection(product, current);
  }
</script>

<h3 id="atlassian-title" class="atlHeading">Jira и Confluence</h3>
<div
  bind:this={panelEl}
  class="atlBox"
  class:highlighted
  data-setting-field="nodes.atlassian"
  data-testid="atlassian-section"
  role="group"
  aria-labelledby="atlassian-title"
  tabindex="-1"
>
  <div class="atlIntro">
    <p class="atlIntroText">
      Доступ к Jira и Confluence через <code class="atlCode">zavod mcp</code> во всех сессиях этого узла. Токены хранятся зашифрованными на узле и не передаются агенту.
    </p>
    {#if online}
      <button
        type="button"
        class="atlBtn atlBtnSm"
        data-testid="atlassian-refresh-btn"
        disabled={busy}
        onclick={() => void request(() => api.status(nodeId), { keepForm: true })}
      >
        <Icon name="refresh-cw" size={12} class={busy && !editing && !removing ? "motion-safe:animate-spin" : ""} />
        <span>Обновить</span>
      </button>
    {/if}
  </div>

  {#if !online}
    <div class="atlStateRow">
      Узел сейчас недоступен. Проверка и настройка Jira и Confluence появятся после восстановления связи.
    </div>
  {:else}
    {#if !connections && busy}
      <div class="atlStateRow" role="status">
        <Icon name="loader-circle" size={14} class="motion-safe:animate-spin" />
        <span>Загружаем подключения Jira и Confluence…</span>
      </div>
    {/if}

    {#if notice}
      <div class="atlBanner atlBannerSuccess" role="status">
        <Icon name="circle-check" size={14} class="atlBannerIcon" />
        <p class="atlBannerText">{notice}</p>
        <button type="button" class="atlBannerClose" aria-label="Скрыть уведомление" onclick={() => (notice = "")}>
          <Icon name="x" size={13} />
        </button>
      </div>
    {/if}

    {#if loadError}
      <div class="atlBanner atlBannerDanger" role="alert">
        <Icon name="circle-alert" size={14} class="atlBannerIcon" />
        <p class="atlBannerText">{loadError}</p>
        <button
          type="button"
          class="atlBtn atlBtnSm"
          disabled={busy}
          onclick={() => void request(() => api.status(nodeId), { keepForm: Boolean(editing || removing) })}
        >
          Обновить статус
        </button>
      </div>
    {/if}

    {#if connections}
      {#each products as product (product.id)}
        {@const current = connections.find((c) => c.product === product.id)}
        {@const broken = unavailable.includes(product.id)}
        {@const needsReauth = Boolean(current && product.id === "jira" && loginRequested && !jiraUpdated)}
        {@const isEditing = editing === product.id}
        {@const isRemoving = removing === product.id}
        {@const promptConnect = !current && !broken && product.id === "jira" && loginRequested && !jiraUpdated}
        <section class="atlProduct" aria-label={product.name}>
          <div class="atlRow">
            <div class="atlIdentity">
              <div
                class="atlMarkChip"
                class:atlMarkConnected={Boolean(current && !needsReauth)}
                class:atlMarkWarn={needsReauth}
                class:atlMarkDanger={broken}
              >
                <AtlassianMark product={product.id} size={15} />
              </div>

              <div class="atlInfo">
                <div class="atlTitleLine">
                  <strong class="atlName">{product.name}</strong>
                  {#if current && needsReauth}
                    <span class="atlStatus atlStatusWarn">
                      <span class="atlLamp atlLampWarn" aria-hidden="true"></span>
                      <span>Нужен токен</span>
                    </span>
                  {:else if current}
                    <span class="atlStatus atlStatusOk">
                      <span class="atlLamp atlLampOk" aria-hidden="true"></span>
                      <span>Подключён</span>
                    </span>
                  {:else if broken}
                    <span class="atlStatus atlStatusDanger">
                      <span class="atlLamp atlLampDanger" aria-hidden="true"></span>
                      <span>Ошибка данных</span>
                    </span>
                  {:else}
                    <span class="atlStatus atlStatusIdle">Не подключён</span>
                  {/if}

                  {#if current}
                    <span class="atlEditionPill">{current.edition === "cloud" ? "Cloud" : "Data Center"}</span>
                    {#if product.id === "jira"}
                      <span
                        class="atlAccessPill"
                        class:atlAccessPillWrite={current.accessMode === "read_write"}
                      >
                        {current.accessMode === "read_write" ? "Чтение и запись" : "Только чтение"}
                      </span>
                      {#if current.defaultProject}
                        <span
                          data-testid="atlassian-jira-default-project"
                          class="atlKeyChip"
                          title="Основной проект для поиска по номеру"
                        >
                          #{current.defaultProject}
                        </span>
                      {/if}
                    {/if}
                  {/if}
                </div>

                {#if current}
                  <div class="atlMetaLine">
                    <span class="atlHost">{formatHost(current.baseUrl)}</span>
                    <span class="atlAccount"><span class="atlDot" aria-hidden="true">·</span> {current.account}</span>
                  </div>
                  <div class="atlScopeLine">
                    {#if current.scope[0] === "*"}
                      <span class="atlScopeAll">Все доступные {product.scopePlural}</span>
                    {:else}
                      {#each current.scope.slice(0, 8) as key, idx (`${key}:${idx}`)}
                        <span class="atlKeyChip">{key}</span>
                      {/each}
                      {#if current.scope.length > 8}
                        <span class="atlScopeMore">+{current.scope.length - 8}</span>
                      {/if}
                    {/if}
                  </div>
                {:else if !broken}
                  <p class="atlSummary">{product.summary}</p>
                {/if}
              </div>
            </div>

            <div class="atlRowActions">
              {#if isEditing}
                <button
                  type="button"
                  class="atlBtn atlBtnGhost"
                  disabled={busy}
                  onclick={() => closeDrawer(product.id)}
                >
                  Свернуть
                </button>
              {:else if !isRemoving}
                <button
                  type="button"
                  data-product-action={product.id}
                  class={needsReauth || broken || promptConnect ? "atlBtn atlBtnPrimary" : "atlBtn"}
                  disabled={busy}
                  onclick={() => edit(product.id, current)}
                >
                  {needsReauth ? "Обновить токен" : current ? "Изменить" : broken ? "Подключить заново" : "Подключить"}
                </button>
                {#if current || broken}
                  <button
                    type="button"
                    class="atlBtn atlBtnGhost atlBtnGhostDanger"
                    disabled={busy}
                    onclick={() => startRemove(product.id)}
                  >
                    Отключить
                  </button>
                {/if}
              {/if}
            </div>
          </div>

          {#if needsReauth && !isEditing && !isRemoving}
            <div class="atlInlineAlert atlInlineAlertWarn" role="alert">
              <Icon name="triangle-alert" size={14} class="atlBannerIcon" />
              <p>Не удалось открыть задачу. Проверьте адрес Jira и обновите токен, если он истёк.</p>
            </div>
          {:else if broken && !isEditing && !isRemoving}
            <div class="atlInlineAlert atlInlineAlertDanger" role="alert">
              <Icon name="circle-alert" size={14} class="atlBannerIcon" />
              <p>Не удалось прочитать сохранённые данные. Подключите заново или удалите токен с узла.</p>
            </div>
          {/if}

          {#if isRemoving}
            <div class="atlDangerDrawer">
              <div class="atlDangerCopy">
                <Icon name="triangle-alert" size={15} class="atlDangerIcon" />
                <p>Удалить токен {product.name} с узла и закрыть доступ для всех его сессий?</p>
              </div>
              {#if formError}
                <div class="atlFormAlert atlFormAlertDanger atlDangerError" role="alert">
                  <Icon name="circle-alert" size={14} class="atlBannerIcon" />
                  <p>{formError}</p>
                </div>
              {/if}
              <div class="atlDrawerActions">
                <button
                  type="button"
                  data-cancel-remove={product.id}
                  class="atlBtn atlBtnGhost"
                  disabled={busy}
                  onclick={() => closeDrawer(product.id)}
                >
                  Отмена
                </button>
                <button
                  type="button"
                  class="atlBtn atlBtnDanger"
                  disabled={busy}
                  onclick={() =>
                    void request(() => api.disconnect(nodeId, product.id), {
                      success: "Токен удалён с узла.",
                      mutated: product.id,
                      connected: false,
                    })}
                >
                  {#if busy}
                    <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
                  {/if}
                  <span>Удалить токен</span>
                </button>
              </div>
            </div>
          {:else if isEditing}
            {@const requireToken = needsToken(product.id, current)}
            {@const reason = submitDisabledReason(product.id, current)}
            {@const tokenHelp = tokenHelpUrl(product.id, edition, baseUrl)}
            {@const willVerifyNewToken = requireToken || Boolean(token.trim())}
            {@const tokenId = `atl-token-${product.id}`}
            {@const cloudIdInputId = `atl-cloudid-${product.id}`}
            {@const cloudIdHintId = `atl-cloudid-hint-${product.id}`}
            {@const footerCopy = reason
              ? remote && willVerifyNewToken
                ? `${reason} Токен пройдёт через Hub.`
                : reason
              : remote && willVerifyNewToken
                ? "При сохранении токен пройдёт через Hub на выбранный узел."
                : !willVerifyNewToken
                  ? "Сохранённый токен на узле останется прежним."
                  : ""}
            <form class="atlDrawer" novalidate onsubmit={(event) => save(event, product.id, current)} autocomplete="off">
              <fieldset class="atlFieldset" disabled={busy}>
                {#if needsReauth}
                  <div class="atlFormAlert atlFormAlertWarn" role="alert">
                    <Icon name="triangle-alert" size={14} class="atlBannerIcon" />
                    <p>Jira отклонила сохранённый токен или адрес изменился. Введите актуальный токен для проверки.</p>
                  </div>
                {/if}

                <div class="atlGrid">
                  <div class="atlField">
                    <span class="atlLabel" id={`atl-edition-${product.id}`}>Редакция</span>
                    <div class="atlSeg" role="radiogroup" aria-labelledby={`atl-edition-${product.id}`}>
                      <label class="atlSegBtn" class:atlSegActive={edition === "cloud"}>
                        <input
                          type="radio"
                          class="sr-only"
                          name={`atl-edition-${nodeId}-${product.id}`}
                          value="cloud"
                          checked={edition === "cloud"}
                          onchange={() => switchEdition("cloud", current)}
                        />
                        <span>Cloud</span>
                      </label>
                      <label class="atlSegBtn" class:atlSegActive={edition === "datacenter"}>
                        <input
                          type="radio"
                          class="sr-only"
                          name={`atl-edition-${nodeId}-${product.id}`}
                          value="datacenter"
                          checked={edition === "datacenter"}
                          onchange={() => switchEdition("datacenter", current)}
                        />
                        <span>Data Center</span>
                      </label>
                    </div>
                  </div>

                  <div class="atlField">
                    <label class="atlLabel" for={`atl-url-${product.id}`}>Адрес сайта {product.name}</label>
                    <input
                      id={`atl-url-${product.id}`}
                      class="atlInput atlMono"
                      type="url"
                      required
                      pattern="https://.+"
                      bind:value={baseUrl}
                      placeholder={edition === "cloud" ? "https://team.atlassian.net" : "https://tools.example.org/" + product.id}
                    />
                  </div>

                  {#if edition === "cloud"}
                    <div class="atlField">
                      <label class="atlLabel" for={`atl-email-${product.id}`}>Почта Atlassian</label>
                      <input
                        id={`atl-email-${product.id}`}
                        class="atlInput"
                        type="email"
                        required
                        bind:value={email}
                        placeholder="name@example.org"
                      />
                    </div>
                  {/if}

                  <div class="atlField" class:atlSpanFull={edition === "datacenter"}>
                    <div class="atlLabelRow">
                      <label class="atlLabel" for={tokenId}>
                        {edition === "cloud" ? "API-токен" : "Персональный токен доступа"}
                      </label>
                      <a
                        class="atlHelpLink"
                        href={tokenHelp.href}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        <span>{tokenHelp.label}</span>
                        <Icon name="external-link" size={11} />
                      </a>
                    </div>
                    <input
                      id={tokenId}
                      class="atlInput atlMono"
                      type="password"
                      autocomplete="new-password"
                      required={requireToken}
                      maxlength="8192"
                      bind:value={token}
                      placeholder={!requireToken
                        ? "Оставьте пустым — сохранится текущий токен"
                        : current
                          ? "Введите токен заново"
                          : edition === "cloud"
                            ? "ATATT3x…"
                            : "Персональный токен доступа"}
                    />
                  </div>
                </div>

                {#if edition === "cloud"}
                  <div class="atlDisclosure">
                    <button
                      type="button"
                      class="atlDisclosureBtn"
                      aria-expanded={showCloudId}
                      onclick={() => (showCloudId = !showCloudId)}
                    >
                      <Icon name="chevron-right" size={13} rotate={showCloudId ? 90 : 0} />
                      <span>Ограниченный токен (Cloud ID)</span>
                      {#if cloudId.trim()}
                        <span class="atlDisclosureTag">задан</span>
                      {/if}
                    </button>
                    {#if showCloudId}
                      <div class="atlField atlDisclosureBody">
                        <label class="atlLabel" for={cloudIdInputId}>Cloud ID сайта</label>
                        <input
                          id={cloudIdInputId}
                          aria-describedby={cloudIdHintId}
                          class="atlInput atlMono"
                          type="text"
                          bind:value={cloudId}
                          placeholder="Необязательно"
                        />
                        <span id={cloudIdHintId} class="atlFieldHint">
                          Нужен только для API-токенов Cloud с ограниченными областями доступа (запросы идут через шлюз Atlassian).
                        </span>
                      </div>
                    {/if}
                  </div>
                {/if}

                {#if product.id === "jira"}
                  <div class="atlField">
                    <span class="atlLabel" id={`atl-access-${product.id}`}>Доступ агентов</span>
                    <div class="atlSeg" role="radiogroup" aria-labelledby={`atl-access-${product.id}`}>
                      <label class="atlSegBtn" class:atlSegActive={accessMode === "read_only"}>
                        <input
                          type="radio"
                          class="sr-only"
                          name={`atl-access-${nodeId}-${product.id}`}
                          value="read_only"
                          checked={accessMode === "read_only"}
                          onchange={() => (accessMode = "read_only")}
                        />
                        <span>Только чтение</span>
                      </label>
                      <label class="atlSegBtn" class:atlSegActive={accessMode === "read_write"}>
                        <input
                          type="radio"
                          class="sr-only"
                          name={`atl-access-${nodeId}-${product.id}`}
                          value="read_write"
                          checked={accessMode === "read_write"}
                          onchange={() => (accessMode = "read_write")}
                        />
                        <span>Чтение и запись</span>
                      </label>
                    </div>
                    <span class="atlFieldHint" class:atlFieldHintWarn={accessMode === "read_write"}>
                      {#if accessMode === "read_write"}
                        Агенты (включая субагентов) могут создавать, изменять, переводить и комментировать задачи. Активные сессии получат инструменты записи после перезапуска.{edition === "cloud" && cloudId.trim() ? " Для ограниченного токена Cloud нужен скоуп write:jira-work." : ""}
                      {:else}
                        Агенты видят только инструменты поиска и чтения задач — без лишней нагрузки на контекст и риска изменений.
                      {/if}
                    </span>
                  </div>
                {/if}

                <div class="atlField">
                  <div class="atlLabelRow">
                    <label class="atlLabel" for={`atl-scope-${product.id}`}>
                      {product.id === "jira" ? "Ограничить проектами" : "Ограничить пространствами"}
                    </label>
                    <span class="atlOptionalTag">необязательно</span>
                  </div>
                  <input
                    id={`atl-scope-${product.id}`}
                    class="atlInput atlMono"
                    type="text"
                    aria-label={product.id === "jira" ? "Ключи проектов Jira" : "Ключи пространств Confluence"}
                    bind:value={keys}
                    placeholder={`Все доступные — или ключи, например ${product.scopeExample}`}
                  />
                  <span class="atlFieldHint" class:atlFieldHintWarn={isAllScope}>
                    {#if isAllScope}
                      Пусто — агент получит доступ ко всем {product.id === "jira" ? "проектам" : "пространствам"} этой учётной записи.
                    {:else}
                      Доступ ограничен указанными ключами (через запятую, до 50).
                    {/if}
                  </span>
                </div>

                {#if product.id === "jira"}
                  <div class="atlField">
                    <div class="atlLabelRow">
                      <label class="atlLabel" for="atl-default-project-jira">
                        Основной проект для поиска по номеру
                      </label>
                      <span class="atlOptionalTag">необязательно</span>
                    </div>
                    <input
                      id="atl-default-project-jira"
                      data-testid="atlassian-jira-default-project-input"
                      class="atlInput atlMono"
                      type="text"
                      bind:value={defaultProject}
                      placeholder="Например, TEAM"
                    />
                    <span class="atlFieldHint">
                      Подставляется первым при поиске задачи по цифровому номеру (например, 1234 → TEAM-1234).
                    </span>
                  </div>
                {/if}

                {#if formError}
                  <div class="atlFormAlert atlFormAlertDanger" role="alert">
                    <Icon name="circle-alert" size={14} class="atlBannerIcon" />
                    <div class="atlFormAlertBody">
                      <p>{formError}</p>
                      {#if redirectSuggestion}
                        <div class="atlFormAlertActions">
                          <button
                            type="button"
                            class="atlBtn atlBtnSm atlBtnPrimary"
                            data-testid="atlassian-apply-redirect"
                            disabled={busy}
                            onclick={() => applyRedirectAndRetry(product.id, current)}
                          >
                            Подставить {formatHost(redirectSuggestion)} и повторить
                          </button>
                        </div>
                      {/if}
                    </div>
                  </div>
                {/if}

                <div class="atlFormFooter">
                  <div class="atlFormMeta">
                    <span class={reason ? "atlMetaReason" : "atlMetaHint"}>{footerCopy || "\u00A0"}</span>
                  </div>
                  <div class="atlDrawerActions">
                    <button
                      type="button"
                      class="atlBtn atlBtnGhost"
                      disabled={busy}
                      onclick={() => closeDrawer(product.id)}
                    >
                      Отмена
                    </button>
                    <button type="submit" class="atlBtn atlBtnPrimary" disabled={busy || Boolean(reason)}>
                      {#if busy}
                        <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
                      {/if}
                      <span>{willVerifyNewToken ? "Проверить и сохранить" : "Сохранить"}</span>
                    </button>
                  </div>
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
  .atlHeading {
    margin: 0 0 0.625rem;
    padding: 0;
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--zavod-text-secondary);
  }

  .atlBox {
    scroll-margin-block-start: 2.5rem;
    border: 1px solid var(--zavod-border-subtle);
    border-radius: var(--zavod-radius-md);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-secondary);
    font-size: 0.8125rem;
    line-height: 1.45;
    overflow: hidden;
    transition: background-color 180ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .atlBox.highlighted {
    box-shadow: inset 2px 0 0 var(--zavod-accent);
    background: #101215;
  }

  .atlIntro {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.625rem 1rem;
    padding: 0.75rem 1rem;
    background: var(--zavod-bg-code);
    border-bottom: 1px solid var(--zavod-border-subtle);
  }

  .atlIntroText {
    margin: 0;
    flex: 1 1 18rem;
    min-width: 0;
    font-size: 0.75rem;
    line-height: 1.45;
    color: var(--zavod-text-muted);
    text-wrap: pretty;
  }

  .atlCode {
    font-family: var(--font-mono);
    font-size: 0.71875rem;
    color: var(--zavod-text-secondary);
  }

  .atlStateRow {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.875rem 1rem;
    font-size: 0.8125rem;
    color: var(--zavod-text-muted);
  }

  .atlBanner {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 0.625rem;
    padding: 0.625rem 1rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
    font-size: 0.78125rem;
  }

  .atlBannerSuccess {
    background: var(--zavod-status-online-soft);
    color: var(--zavod-status-online);
  }

  .atlBannerDanger {
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger);
  }

  .atlBannerText {
    margin: 0;
    flex: 1 1 12rem;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .atlBanner :global(.atlBannerIcon),
  .atlInlineAlert :global(.atlBannerIcon),
  .atlFormAlert :global(.atlBannerIcon) {
    flex: none;
  }

  .atlBannerClose {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 1.625rem;
    height: 1.625rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: inherit;
    opacity: 0.8;
    cursor: pointer;
  }

  .atlBannerClose:hover {
    opacity: 1;
    background: var(--zavod-bg-hover);
  }

  .atlProduct + .atlProduct {
    border-top: 1px solid var(--zavod-border-subtle);
  }

  .atlRow {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    padding: 0.875rem 1rem;
  }

  .atlIdentity {
    display: flex;
    align-items: flex-start;
    gap: 0.75rem;
    flex: 1 1 15rem;
    min-width: 0;
  }

  .atlMarkChip {
    display: grid;
    place-items: center;
    width: 1.875rem;
    height: 1.875rem;
    flex: none;
    margin-top: 0.0625rem;
    border-radius: var(--zavod-radius-md);
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-muted);
  }

  .atlMarkConnected {
    color: var(--zavod-accent);
    background: var(--zavod-accent-soft);
    border-color: var(--zavod-accent-border);
  }

  .atlMarkWarn {
    color: var(--zavod-status-warning);
    background: var(--zavod-status-warning-soft);
    border-color: var(--zavod-status-warning-border);
  }

  .atlMarkDanger {
    color: var(--zavod-status-danger);
    background: var(--zavod-status-danger-soft);
    border-color: var(--zavod-status-danger-border);
  }

  .atlInfo {
    min-width: 0;
    flex: 1;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .atlTitleLine {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem 0.5rem;
  }

  .atlName {
    font-size: 0.875rem;
    font-weight: 550;
    color: var(--zavod-text-primary);
    line-height: 1.3;
  }

  .atlStatus {
    display: inline-flex;
    align-items: center;
    gap: 0.3125rem;
    font-size: 0.71875rem;
    font-weight: 500;
    line-height: 1.2;
  }

  .atlStatusOk { color: var(--zavod-status-online); }
  .atlStatusWarn { color: var(--zavod-status-warning); }
  .atlStatusDanger { color: var(--zavod-status-danger); }
  .atlStatusIdle { color: var(--zavod-text-faint); }

  .atlLamp {
    width: 0.375rem;
    height: 0.375rem;
    border-radius: 50%;
    flex: none;
  }

  .atlLampOk { background: var(--zavod-status-online); }
  .atlLampWarn { background: var(--zavod-status-warning); }
  .atlLampDanger { background: var(--zavod-status-danger); }

  .atlEditionPill {
    display: inline-flex;
    align-items: center;
    padding: 0.0625rem 0.4375rem;
    border-radius: var(--zavod-radius-sm);
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-muted);
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1.35;
  }

  .atlAccessPill {
    display: inline-flex;
    align-items: center;
    padding: 0.0625rem 0.4375rem;
    border-radius: var(--zavod-radius-sm);
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-muted);
    font-size: 0.6875rem;
    line-height: 1.35;
  }

  .atlAccessPillWrite {
    border-color: var(--zavod-status-warning-border);
    background: var(--zavod-status-warning-soft);
    color: var(--zavod-status-warning-text);
  }

  .atlMetaLine {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.125rem 0.375rem;
    font-size: 0.75rem;
    min-width: 0;
  }

  .atlHost {
    font-family: var(--font-mono);
    color: var(--zavod-text-secondary);
    overflow-wrap: anywhere;
  }

  .atlDot { color: var(--zavod-text-faint); }
  .atlAccount { color: var(--zavod-text-muted); overflow-wrap: anywhere; }

  .atlScopeLine {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem;
    margin-top: 0.125rem;
  }

  .atlScopeAll {
    font-size: 0.71875rem;
    color: var(--zavod-text-muted);
  }

  .atlKeyChip {
    display: inline-flex;
    align-items: center;
    flex: none;
    padding: 0.0625rem 0.375rem;
    border-radius: 0.25rem;
    border: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-surface);
    color: var(--zavod-text-secondary);
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    line-height: 1.3;
  }

  .atlScopeMore {
    flex: none;
    font-family: var(--font-mono);
    font-size: 0.6875rem;
    color: var(--zavod-text-muted);
    padding-left: 0.125rem;
  }

  .atlSummary {
    margin: 0;
    font-size: 0.75rem;
    color: var(--zavod-text-muted);
  }

  .atlRowActions,
  .atlDrawerActions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    flex: none;
  }

  .atlInlineAlert,
  .atlFormAlert {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    padding: 0.5625rem 0.75rem;
    border-radius: var(--zavod-radius-md);
    font-size: 0.75rem;
    line-height: 1.4;
  }

  .atlInlineAlert { margin: 0 1rem 0.875rem; }

  .atlInlineAlert p,
  .atlFormAlert p,
  .atlDangerCopy p {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .atlFormAlertBody {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    min-width: 0;
    flex: 1;
  }

  .atlFormAlertActions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem;
  }

  .atlInlineAlertWarn,
  .atlFormAlertWarn {
    border: 1px solid var(--zavod-status-warning-border);
    background: var(--zavod-status-warning-soft);
    color: var(--zavod-status-warning-text);
  }

  .atlInlineAlertDanger,
  .atlFormAlertDanger {
    border: 1px solid var(--zavod-status-danger-border);
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger-text);
  }

  .atlDangerDrawer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem 1rem;
    padding: 0.75rem 1rem;
    border-top: 1px solid var(--zavod-status-danger-border);
    background: var(--zavod-status-danger-soft);
  }

  .atlDangerError { flex: 1 0 100%; }

  .atlDangerCopy {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
    flex: 1 1 14rem;
    min-width: 0;
    font-size: 0.78125rem;
    color: var(--zavod-text-primary);
  }

  .atlDangerCopy :global(.atlDangerIcon) {
    flex: none;
    margin-top: 0.125rem;
    color: var(--zavod-status-danger);
  }

  .atlDrawer {
    container-type: inline-size;
    border-top: 1px solid var(--zavod-border-subtle);
    background: var(--zavod-bg-canvas);
    padding: 0.875rem 1rem 1rem;
  }

  .atlFieldset {
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.875rem;
  }

  .atlGrid {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: 0.75rem 0.875rem;
  }

  @container (min-width: 31rem) {
    .atlGrid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .atlSpanFull { grid-column: 1 / -1; }
  }

  .atlField {
    display: flex;
    flex-direction: column;
    gap: 0.3125rem;
    min-width: 0;
  }

  .atlLabelRow {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.25rem 0.5rem;
  }

  .atlLabel {
    font-size: 0.75rem;
    font-weight: 500;
    color: var(--zavod-text-secondary);
  }

  .atlHelpLink {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    font-size: 0.71875rem;
    color: var(--zavod-accent);
    text-decoration: none;
  }

  .atlHelpLink:hover {
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .atlInput {
    width: 100%;
    min-width: 0;
    height: 2.125rem;
    padding: 0 0.6875rem;
    border-radius: var(--zavod-radius-md);
    border: 1px solid var(--zavod-border-default);
    background: var(--zavod-bg-field);
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.8125rem;
    transition: border-color 150ms cubic-bezier(0.23, 1, 0.32, 1),
      background-color 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .atlInput::placeholder { color: var(--zavod-text-faint); }
  .atlInput:hover:not(:disabled) { border-color: var(--zavod-border-strong); }
  .atlInput:focus { outline: none; border-color: var(--zavod-border-strong); }
  .atlInput:focus-visible { outline: 2px solid var(--zavod-focus-ring); outline-offset: 1px; }

  .atlInput:disabled {
    background: var(--zavod-bg-hover);
    border-color: var(--zavod-border-subtle);
    color: var(--zavod-text-faint);
    cursor: not-allowed;
  }

  .atlInput:disabled::placeholder { color: var(--zavod-text-muted); }

  .atlMono {
    font-family: var(--font-mono);
    font-size: 0.78125rem;
  }

  .atlSeg {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 2px;
    padding: 2px;
    height: 2.125rem;
    border-radius: var(--zavod-radius-md);
    border: 1px solid var(--zavod-border-default);
    background: var(--zavod-bg-field);
  }

  .atlOptionalTag {
    font-size: 0.6875rem;
    color: var(--zavod-text-muted);
  }

  .atlSegBtn {
    position: relative;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0 0.625rem;
    border: 1px solid transparent;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.75rem;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
    user-select: none;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      border-color 140ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .atlSegBtn:hover:not(.atlSegActive) { color: var(--zavod-text-primary); }

  .atlSegActive {
    background: var(--zavod-bg-elevated);
    border-color: var(--zavod-border-default);
    color: var(--zavod-text-primary);
  }

  .atlSegBtn:has(:focus-visible) {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .atlDisclosure {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }

  .atlDisclosureBtn {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    width: fit-content;
    padding: 0.1875rem 0.25rem;
    margin-left: -0.25rem;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: var(--zavod-text-muted);
    font: inherit;
    font-size: 0.75rem;
    cursor: pointer;
  }

  .atlDisclosureBtn:hover { color: var(--zavod-text-primary); }

  .atlDisclosureTag {
    padding: 0 0.375rem;
    border-radius: 0.25rem;
    background: var(--zavod-accent-soft);
    color: var(--zavod-accent);
    font-family: var(--font-mono);
    font-size: 0.6875rem;
  }

  .atlDisclosureBody {
    padding-left: 1rem;
    border-left: 1px solid var(--zavod-border-subtle);
  }

  .atlFieldHint {
    font-size: 0.71875rem;
    line-height: 1.4;
    color: var(--zavod-text-muted);
  }

  .atlFieldHintWarn {
    color: var(--zavod-status-warning-text);
  }

  .atlFormFooter {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.625rem 1rem;
    padding-top: 0.625rem;
    border-top: 1px solid var(--zavod-border-subtle);
  }

  .atlFormMeta {
    flex: 1 1 12rem;
    min-width: 0;
    min-height: 1.25rem;
  }

  .atlMetaHint,
  .atlMetaReason {
    display: block;
    font-size: 0.71875rem;
    line-height: 1.4;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .atlMetaHint { color: var(--zavod-text-muted); }
  .atlMetaReason { color: var(--zavod-text-secondary); }

  .atlBtn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 0.375rem;
    height: 1.875rem;
    padding: 0 0.75rem;
    border-radius: var(--zavod-radius-md);
    border: 1px solid var(--zavod-border-default);
    background: transparent;
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.78125rem;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
    transition: background-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      border-color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      color 140ms cubic-bezier(0.23, 1, 0.32, 1),
      transform 120ms cubic-bezier(0.23, 1, 0.32, 1);
  }

  .atlBtnSm {
    height: 1.6875rem;
    padding: 0 0.625rem;
    font-size: 0.71875rem;
  }

  .atlBtn:hover:enabled {
    background: var(--zavod-bg-active);
    border-color: var(--zavod-border-strong);
  }

  .atlBtn:active:enabled { transform: scale(0.98); }

  .atlBtnGhost {
    border-color: transparent;
    color: var(--zavod-text-muted);
  }

  .atlBtnGhost:hover:enabled {
    border-color: transparent;
    background: var(--zavod-bg-hover);
    color: var(--zavod-text-primary);
  }

  .atlBtnGhostDanger:hover:enabled {
    color: var(--zavod-status-danger-text);
    background: var(--zavod-status-danger-soft);
  }

  .atlBtnPrimary {
    border-color: transparent;
    background: var(--zavod-primary-bg);
    color: var(--zavod-primary-fg);
  }

  .atlBtnPrimary:hover:enabled {
    background: var(--zavod-primary-bg-hover);
    border-color: transparent;
  }

  .atlBtnDanger {
    border-color: var(--zavod-status-danger-border);
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger-text);
  }

  .atlBtnDanger:hover:enabled {
    background: var(--zavod-status-danger-border);
    border-color: var(--zavod-status-danger);
  }

  .atlBtn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  @media (max-width: 40rem), (pointer: coarse) {
    .atlHeading { padding: 0 0.25rem; }
    .atlInput { height: 2.75rem; font-size: 1rem; }
    .atlSeg { height: 2.75rem; }
    .atlBtn { min-height: 2.5rem; padding: 0 0.875rem; }
    .atlBtnSm { min-height: 2.5rem; }
    .atlBannerClose { width: 2.5rem; height: 2.5rem; }
    .atlDisclosureBtn { min-height: 2.5rem; padding: 0.375rem 0.5rem; margin-left: -0.5rem; }
  }

  @media (prefers-reduced-motion: reduce) {
    .atlBox, .atlInput, .atlSegBtn, .atlBtn { transition: none; }
    .atlBtn:active:enabled { transform: none; }
  }
</style>
