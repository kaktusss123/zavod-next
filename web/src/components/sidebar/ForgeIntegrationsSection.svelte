<script lang="ts">
  import { untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import {
    formatProviderDisplayName,
    safeExternalHttpUrl,
    type ForgeProvider,
  } from "../../lib/crq.js";
  import ForgeMark from "../ui/ForgeMark.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";

  const PROTOCOL_OPTIONS: readonly SegmentedOption<"ssh" | "https">[] = [
    { value: "ssh", label: "SSH" },
    { value: "https", label: "HTTPS" },
  ];

  type NodeForgeStatusResponse = Schemas["NodeForgeStatusResponse"];
  type ForgeProviderStatus = Schemas["ForgeProviderStatus"];
  type ForgeHostStatus = Schemas["ForgeHostStatus"];
  type UpdateForgeConfigRequest = Schemas["UpdateForgeConfigRequest"];
  type ForgeAuthLoginRequest = Schemas["ForgeAuthLoginRequest"];
  type ForgeAuthLogoutRequest = Schemas["ForgeAuthLogoutRequest"];

  interface Props {
    nodeId: string;
    isOnline: boolean;
    highlighted?: boolean;
    onLoadStatus?: (
      nodeId: string,
      force?: boolean,
    ) => Promise<NodeForgeStatusResponse>;
    onSaveConfig?: (
      nodeId: string,
      body: UpdateForgeConfigRequest,
    ) => Promise<NodeForgeStatusResponse>;
    onLoginHost?: (
      nodeId: string,
      body: ForgeAuthLoginRequest,
    ) => Promise<NodeForgeStatusResponse>;
    onLogoutHost?: (
      nodeId: string,
      body: ForgeAuthLogoutRequest,
    ) => Promise<NodeForgeStatusResponse>;
  }

  let {
    nodeId,
    isOnline,
    highlighted = false,
    onLoadStatus,
    onSaveConfig,
    onLoginHost,
    onLogoutHost,
  }: Props = $props();

  let status = $state<NodeForgeStatusResponse | null>(null);
  let loading = $state(false);
  let loadError = $state<string | null>(null);
  let busyProvider = $state<ForgeProvider | null>(null);
  let actionMessage = $state<string | null>(null);
  let actionError = $state<string | null>(null);

  // Per-provider inline token setup form state
  let loginOpenFor = $state<ForgeProvider | null>(null);
  let loginHost = $state("");
  let loginToken = $state("");
  let loginProtocol = $state<"ssh" | "https">("ssh");

  // Per-provider collapsible binary/proxy env override state
  let envOpenFor = $state<Record<ForgeProvider, boolean>>({
    github: false,
    gitlab: false,
  });
  let binaryDrafts = $state<Record<ForgeProvider, string>>({
    github: "",
    gitlab: "",
  });
  let envDrafts = $state<Record<ForgeProvider, string>>({
    github: "",
    gitlab: "",
  });

  const ENV_PLACEHOLDER = "HTTPS_PROXY=\nNO_PROXY=localhost,127.0.0.1";
  let reqSeq = 0;

  function formatEnvMap(env?: Record<string, string>): string {
    if (!env) return "";
    return Object.entries(env)
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([k, v]) => `${k}=${v}`)
      .join("\n");
  }

  function parseForgeEnvText(raw: string): {
    env: Record<string, string>;
    error: string | null;
  } {
    const env: Record<string, string> = {};
    const lines = raw.split(/\r?\n/);
    for (let i = 0; i < lines.length; i += 1) {
      const line = lines[i]?.trim() ?? "";
      if (!line || line.startsWith("#")) continue;
      const eq = line.indexOf("=");
      if (eq <= 0) {
        return {
          env: {},
          error: `Строка ${i + 1}: используйте формат KEY=VALUE (или KEY= чтобы сбросить переменную)`,
        };
      }
      const key = line.slice(0, eq).trim();
      const val = line.slice(eq + 1);
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
        return { env: {}, error: `Строка ${i + 1}: некорректное имя переменной "${key}"` };
      }
      env[key] = val;
    }
    return { env, error: null };
  }

  function syncDrafts(next: NodeForgeStatusResponse): void {
    const nextBins: Record<ForgeProvider, string> = { github: "", gitlab: "" };
    const nextEnvs: Record<ForgeProvider, string> = { github: "", gitlab: "" };
    for (const p of next.providers) {
      const defaultBin = p.provider === "github" ? "gh" : "glab";
      nextBins[p.provider] = p.binary === defaultBin ? "" : p.binary;
      nextEnvs[p.provider] = formatEnvMap(p.env);
    }
    binaryDrafts = nextBins;
    envDrafts = nextEnvs;
  }

  async function load(force = false): Promise<void> {
    if (!onLoadStatus || !isOnline) return;
    const targetNode = nodeId;
    const seq = ++reqSeq;
    loading = true;
    loadError = null;
    if (force) {
      actionMessage = null;
      actionError = null;
    }
    try {
      const res = await onLoadStatus(targetNode, force);
      if (seq !== reqSeq || targetNode !== nodeId) return;
      status = res;
      syncDrafts(res);
    } catch (err) {
      if (seq !== reqSeq || targetNode !== nodeId) return;
      loadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось проверить статус gh и glab.";
    } finally {
      if (seq === reqSeq && targetNode === nodeId) {
        loading = false;
      }
    }
  }

  $effect(() => {
    const targetNode = nodeId;
    const online = isOnline;
    untrack(() => {
      reqSeq += 1;
      status = null;
      loadError = null;
      busyProvider = null;
      loginOpenFor = null;
      loginToken = "";
      actionMessage = null;
      actionError = null;
    });
    if (!targetNode || !online) {
      return;
    }
    untrack(() => {
      void load(false);
    });
  });

  function openLoginForm(provider: ForgeProvider, host?: string): void {
    actionError = null;
    actionMessage = null;
    loginOpenFor = provider;
    loginHost = host?.trim() || (provider === "github" ? "github.com" : "gitlab.com");
    loginToken = "";
    loginProtocol = "ssh";
  }

  function tokenCreationUrl(provider: ForgeProvider, host: string): string {
    const cleanHost = (host.trim() || (provider === "github" ? "github.com" : "gitlab.com"))
      .replace(/^https?:\/\//i, "")
      .replace(/\/.*$/, "");
    if (provider === "github") {
      return `https://${cleanHost}/settings/tokens/new?scopes=repo,read:org&description=ZAVOD`;
    }
    return `https://${cleanHost}/-/user_settings/personal_access_tokens?name=ZAVOD&scopes=api,read_repository`;
  }

  async function submitLogin(provider: ForgeProvider): Promise<void> {
    if (!onLoginHost || !isOnline || !loginToken.trim()) return;
    const targetNode = nodeId;
    const seq = ++reqSeq;
    busyProvider = provider;
    actionError = null;
    actionMessage = null;
    try {
      const res = await onLoginHost(targetNode, {
        provider,
        host: loginHost.trim() || (provider === "github" ? "github.com" : "gitlab.com"),
        token: loginToken.trim(),
        gitProtocol: loginProtocol,
      });
      if (seq !== reqSeq || targetNode !== nodeId) return;
      status = res;
      syncDrafts(res);
      loginToken = "";
      loginOpenFor = null;
      actionMessage = `Подключение ${formatProviderDisplayName(provider)} обновлено.`;
    } catch (err) {
      if (seq !== reqSeq || targetNode !== nodeId) return;
      actionError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось выполнить вход.";
    } finally {
      if (seq === reqSeq && targetNode === nodeId) {
        busyProvider = null;
      }
    }
  }

  async function handleLogout(provider: ForgeProvider, host: string): Promise<void> {
    if (!onLogoutHost || !isOnline) return;
    const targetNode = nodeId;
    const seq = ++reqSeq;
    busyProvider = provider;
    actionError = null;
    actionMessage = null;
    try {
      const res = await onLogoutHost(targetNode, { provider, host });
      if (seq !== reqSeq || targetNode !== nodeId) return;
      status = res;
      syncDrafts(res);
      actionMessage = `Учётная запись ${host} отключена.`;
    } catch (err) {
      if (seq !== reqSeq || targetNode !== nodeId) return;
      actionError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось отключить хост.";
    } finally {
      if (seq === reqSeq && targetNode === nodeId) {
        busyProvider = null;
      }
    }
  }

  async function handleSaveProviderConfig(provider: ForgeProvider): Promise<void> {
    if (!onSaveConfig || !isOnline || !status) return;
    const parsedTarget = parseForgeEnvText(envDrafts[provider] ?? "");
    if (parsedTarget.error) {
      actionError = `${formatProviderDisplayName(provider)}: ${parsedTarget.error}`;
      return;
    }
    const providersPayload: UpdateForgeConfigRequest["providers"] = {};
    for (const p of status.providers) {
      if (p.provider === provider) {
        providersPayload[p.provider] = {
          binary: (binaryDrafts[p.provider] ?? "").trim(),
          env: parsedTarget.env,
        };
      } else {
        const defaultBin = p.provider === "github" ? "gh" : "glab";
        providersPayload[p.provider] = {
          binary: p.binary === defaultBin ? "" : p.binary,
          env: p.env ? { ...p.env } : {},
        };
      }
    }

    const targetNode = nodeId;
    const seq = ++reqSeq;
    busyProvider = provider;
    actionError = null;
    actionMessage = null;
    try {
      const res = await onSaveConfig(targetNode, { providers: providersPayload });
      if (seq !== reqSeq || targetNode !== nodeId) return;
      status = res;
      syncDrafts(res);
      actionMessage = `Параметры ${formatProviderDisplayName(provider)} сохранены и проверены.`;
    } catch (err) {
      if (seq !== reqSeq || targetNode !== nodeId) return;
      actionError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось сохранить настройки CLI.";
    } finally {
      if (seq === reqSeq && targetNode === nodeId) {
        busyProvider = null;
      }
    }
  }

  function hostStatusMeta(hs: ForgeHostStatus): {
    label: string;
    dotClass: string;
    textClass: string;
  } {
    switch (hs.status) {
      case "authenticated":
        return {
          label: hs.username ? `Подключён (@${hs.username})` : "Подключён",
          dotClass: "bg-status-running",
          textClass: "text-status-running-text",
        };
      case "network_error":
        return {
          label: "Ошибка сети / прокси",
          dotClass: "bg-status-danger",
          textClass: "text-status-danger-text",
        };
      case "token_invalid":
        return {
          label: "Токен недействителен",
          dotClass: "bg-status-danger",
          textClass: "text-status-danger-text",
        };
      case "not_installed":
        return {
          label: "CLI не установлен",
          dotClass: "bg-text-muted",
          textClass: "text-text-secondary",
        };
      default:
        return {
          label: "Требуется вход",
          dotClass: "bg-status-warning",
          textClass: "text-status-warning-text",
        };
    }
  }

  function providerSummaryLabel(p: ForgeProviderStatus): { text: string; tone: string } {
    if (!p.installed) {
      return { text: "Не установлен", tone: "text-text-secondary" };
    }
    const authCount = p.hosts.filter((h) => h.status === "authenticated").length;
    const errorCount = p.hosts.filter(
      (h) => h.status === "network_error" || h.status === "token_invalid",
    ).length;
    if (authCount > 0 && errorCount === 0) {
      return { text: "Готово", tone: "text-status-running-text" };
    }
    if (authCount > 0 && errorCount > 0) {
      return { text: "Частично", tone: "text-status-warning-text" };
    }
    if (errorCount > 0) {
      return { text: "Ошибка", tone: "text-status-danger-text" };
    }
    return { text: "Не настроен", tone: "text-status-warning-text" };
  }
</script>

<h3 class="zavod-forge-heading">GitHub и GitLab (PR/MR и CI)</h3>
<div
  data-setting-field="nodes.forgeIntegrations"
  data-testid="forge-integrations-section"
  class="zavod-forge-box {highlighted ? 'zavod-forge-hit' : ''}"
>
  <div class="flex flex-wrap items-start justify-between gap-2 border-b border-border-subtle px-4 py-3">
    <p class="m-0 max-w-[34rem] text-[0.8125rem] leading-[1.45] text-text-secondary">
      Автоматически определяет PR/MR и статус CI через локальные <code class="font-mono text-text-primary">gh</code> и <code class="font-mono text-text-primary">glab</code> на этом узле. Токены передаются напрямую в хранилище CLI через stdin.
    </p>
    {#if isOnline && onLoadStatus}
      <button
        type="button"
        data-testid="forge-refresh-btn"
        disabled={loading || busyProvider !== null}
        onclick={() => void load(true)}
        class="inline-flex items-center gap-1.5 rounded-md border border-border-strong bg-transparent px-2.5 py-1 text-xs text-text-primary transition-colors hover:bg-bg-hover disabled:opacity-45 cursor-pointer"
      >
        <Icon name="refresh-cw" size={13} class={loading ? "animate-spin" : ""} />
        <span>{loading ? "Проверка…" : "Проверить"}</span>
      </button>
    {/if}
  </div>

  {#if !isOnline}
    <div class="px-4 py-3 text-[0.8125rem] text-text-secondary">
      Узел сейчас недоступен. Проверка и настройка <code class="font-mono">gh</code> / <code class="font-mono">glab</code> станут доступны после восстановления связи.
    </div>
  {:else if loadError}
    <div class="px-4 py-3 text-[0.8125rem] text-status-danger-text">
      {loadError}
    </div>
  {:else if loading && !status}
    <div class="px-4 py-3 text-[0.8125rem] text-text-secondary">
      Проверяем <code class="font-mono">gh</code> и <code class="font-mono">glab</code> на узле…
    </div>
  {:else if status}
    {#if actionError}
      <div
        data-testid="forge-action-error"
        class="mx-4 mt-3 rounded-lg border border-status-danger-border bg-status-danger-soft px-3 py-2 text-xs text-status-danger-text"
      >
        {actionError}
      </div>
    {/if}
    {#if actionMessage}
      <div
        data-testid="forge-action-message"
        class="mx-4 mt-3 rounded-lg border border-status-running-border bg-status-running-soft px-3 py-2 text-xs text-status-running-text"
      >
        {actionMessage}
      </div>
    {/if}

    <div class="divide-y divide-border-subtle">
      {#each status.providers as provider (provider.provider)}
        {@const summary = providerSummaryLabel(provider)}
        {@const isBusy = busyProvider === provider.provider}
        {@const isLoginOpen = loginOpenFor === provider.provider}
        {@const isEnvOpen = envOpenFor[provider.provider]}
        <div
          data-testid="forge-provider-{provider.provider}"
          class="px-4 py-3.5"
        >
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex min-w-0 items-center gap-2">
              <ForgeMark
                providers={[provider.provider]}
                state={provider.installed ? "open" : "unknown"}
                size={16}
              />
              <strong class="text-sm font-[550] text-text-primary">
                {formatProviderDisplayName(provider.provider)}
              </strong>
              <span class="rounded-sm bg-bg-elevated px-1.5 py-0.5 font-mono text-[0.6875rem] text-text-secondary">
                {provider.binary}
              </span>
              <span class="text-xs font-medium {summary.tone}">
                {summary.text}
              </span>
            </div>

            <div class="flex items-center gap-1.5">
              {#if provider.installed && onLoginHost}
                <button
                  type="button"
                  data-testid="forge-add-host-btn-{provider.provider}"
                  disabled={isBusy}
                  onclick={() =>
                    isLoginOpen
                      ? (loginOpenFor = null)
                      : openLoginForm(provider.provider, provider.hosts[0]?.host)}
                  class="rounded-md border border-border-strong px-2.5 py-1 text-xs text-text-primary hover:bg-bg-hover disabled:opacity-45 cursor-pointer"
                >
                  {isLoginOpen ? "Скрыть вход" : "Подключить хост"}
                </button>
              {/if}
              {#if onSaveConfig}
                <button
                  type="button"
                  data-testid="forge-env-toggle-{provider.provider}"
                  onclick={() =>
                    (envOpenFor = {
                      ...envOpenFor,
                      [provider.provider]: !isEnvOpen,
                    })}
                  class="rounded-md px-2 py-1 text-xs text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  {isEnvOpen ? "Скрыть прокси/env" : "Бинарь и прокси"}
                </button>
              {/if}
            </div>
          </div>

          {#if provider.installed && (provider.version || provider.resolvedPath)}
            <div class="mt-1 text-xs text-text-muted">
              {provider.version || ""}{provider.version && provider.resolvedPath ? " · " : ""}{provider.resolvedPath || ""}
            </div>
          {:else if !provider.installed}
            <div class="mt-2 rounded-lg border border-border-default bg-bg-panel px-3 py-2 text-xs text-text-secondary">
              Утилита <code class="font-mono text-text-primary">{provider.binary}</code> не найдена на этом узле.
              {#if provider.installHint}
                Установите: <code class="font-mono text-status-running-text">{provider.installHint}</code>, затем нажмите «Проверить».
              {/if}
            </div>
          {/if}

          <!-- Per-host statuses -->
          {#if provider.hosts.length > 0}
            <div class="mt-2.5 space-y-2">
              {#each provider.hosts as host (host.host)}
                {@const meta = hostStatusMeta(host)}
                {@const createUrl = safeExternalHttpUrl(host.tokenUrl)}
                <div
                  data-testid="forge-host-{provider.provider}-{host.host}"
                  class="rounded-lg border border-border-subtle bg-bg-panel px-3 py-2"
                >
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2">
                      <span class="h-2 w-2 shrink-0 rounded-full {meta.dotClass}"></span>
                      <span class="truncate font-mono text-[0.8125rem] text-text-primary">
                        {host.host}
                      </span>
                      {#if host.detectedFromRepos}
                        <span class="rounded-sm bg-status-running-soft px-1.5 py-0.5 text-[0.6875rem] text-status-running-text">
                          из проектов
                        </span>
                      {/if}
                      <span class="text-xs {meta.textClass}">
                        {meta.label}
                      </span>
                    </div>

                    <div class="flex items-center gap-1.5">
                      {#if provider.installed && host.status !== "authenticated" && onLoginHost}
                        <button
                          type="button"
                          data-testid="forge-connect-host-{provider.provider}-{host.host}"
                          disabled={isBusy}
                          onclick={() => openLoginForm(provider.provider, host.host)}
                          class="rounded-md bg-primary-bg px-2.5 py-1 text-xs font-medium text-primary-fg hover:bg-primary-bg-hover disabled:opacity-45 cursor-pointer"
                        >
                          {host.status === "token_invalid" ? "Обновить токен" : "Войти"}
                        </button>
                      {/if}
                      {#if provider.installed && host.status === "authenticated" && onLogoutHost}
                        <button
                          type="button"
                          data-testid="forge-logout-host-{provider.provider}-{host.host}"
                          disabled={isBusy}
                          onclick={() => void handleLogout(provider.provider, host.host)}
                          class="rounded-md px-2 py-1 text-xs text-text-secondary hover:bg-bg-hover hover:text-status-danger-text disabled:opacity-45 cursor-pointer"
                        >
                          Выйти
                        </button>
                      {/if}
                    </div>
                  </div>

                  {#if host.message && host.status !== "authenticated"}
                    <div class="mt-1.5 space-y-1 text-xs leading-[1.4] text-text-secondary">
                      <div class="break-words">{host.message}</div>
                      {#if host.status === "network_error"}
                        <div class="text-status-warning-text">
                          Проверьте VPN или задайте/сбросьте прокси в «Бинарь и прокси» (например <code class="font-mono">HTTPS_PROXY=</code>).
                        </div>
                      {/if}
                      {#if createUrl && (host.status === "unauthenticated" || host.status === "token_invalid")}
                        <div>
                          <a
                            href={createUrl}
                            target="_blank"
                            rel="noopener noreferrer"
                            class="inline-flex items-center gap-0.5 text-accent-text hover:underline"
                          >
                            <span>Создать токен</span>
                            <Icon name="external-link" size={11} />
                          </a>
                        </div>
                      {/if}
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}

          <!-- Guided Token Login Form -->
          {#if isLoginOpen && provider.installed && onLoginHost}
            {@const patLink = safeExternalHttpUrl(tokenCreationUrl(provider.provider, loginHost))}
            <form
              data-testid="forge-login-form-{provider.provider}"
              class="mt-3 space-y-2.5 rounded-lg border border-border-default bg-bg-surface p-3"
              onsubmit={(e) => {
                e.preventDefault();
                void submitLogin(provider.provider);
              }}
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-[0.8125rem] font-medium text-text-primary">
                  Вход в {formatProviderDisplayName(provider.provider)} по токену
                </span>
                {#if patLink}
                  <a
                    href={patLink}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center gap-1 text-xs text-accent-text hover:underline"
                  >
                    <span>Создать токен на {loginHost || (provider.provider === "github" ? "github.com" : "gitlab.com")}</span>
                    <Icon name="external-link" size={12} />
                  </a>
                {/if}
              </div>

              <div class="grid grid-cols-1 gap-2 sm:grid-cols-3">
                <label class="sm:col-span-2 block text-xs text-text-secondary">
                  Хост
                  <input
                    type="text"
                    data-testid="forge-login-host-input"
                    bind:value={loginHost}
                    placeholder={provider.provider === "github" ? "github.com" : "gitlab.com или git.company.ru"}
                    class="mt-1 w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-[0.8125rem] text-text-primary focus:border-focus-ring focus:outline-none"
                  />
                </label>
                <div class="block text-xs text-text-secondary">
                  <div>Git протокол</div>
                  <div class="mt-1">
                    <SegmentedControl
                      options={PROTOCOL_OPTIONS}
                      value={loginProtocol}
                      ariaLabel="Git протокол"
                      layout="equal"
                      onChange={(next) => (loginProtocol = next)}
                    />
                  </div>
                </div>
              </div>

              <label class="block text-xs text-text-secondary">
                Personal Access Token
                <input
                  type="password"
                  data-testid="forge-login-token-input"
                  bind:value={loginToken}
                  autocomplete="off"
                  spellcheck={false}
                  placeholder={provider.provider === "github" ? "ghp_… (scopes: repo, read:org)" : "glpat-… (scopes: api, read_repository)"}
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-[0.8125rem] text-text-primary focus:border-focus-ring focus:outline-none"
                />
              </label>

              <div class="flex items-center justify-end gap-2">
                <button
                  type="button"
                  onclick={() => {
                    loginOpenFor = null;
                    loginToken = "";
                  }}
                  class="rounded-md px-2.5 py-1 text-xs text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
                >
                  Отмена
                </button>
                <button
                  type="submit"
                  data-testid="forge-login-submit-btn"
                  disabled={isBusy || !loginToken.trim()}
                  class="rounded-md bg-primary-bg px-3 py-1 text-xs font-medium text-primary-fg hover:bg-primary-bg-hover disabled:opacity-45 cursor-pointer"
                >
                  {isBusy ? "Подключение…" : "Подключить"}
                </button>
              </div>
            </form>
          {/if}

          <!-- Collapsible binary & proxy env overrides -->
          {#if isEnvOpen && onSaveConfig}
            <div
              data-testid="forge-env-form-{provider.provider}"
              class="mt-3 space-y-2.5 rounded-lg border border-border-default bg-bg-panel p-3"
            >
              <label class="block text-xs text-text-secondary">
                Путь к бинарю (необязательно)
                <input
                  type="text"
                  bind:value={binaryDrafts[provider.provider]}
                  placeholder={provider.provider === "github" ? "gh" : "glab"}
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-[0.8125rem] text-text-primary focus:border-focus-ring focus:outline-none"
                />
              </label>
              <label class="block text-xs text-text-secondary">
                Переменные окружения (по одной <code class="font-mono">KEY=VALUE</code>; пустое значение <code class="font-mono">HTTPS_PROXY=</code> сбрасывает прокси)
                <textarea
                  rows={3}
                  bind:value={envDrafts[provider.provider]}
                  placeholder={ENV_PLACEHOLDER}
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary focus:border-focus-ring focus:outline-none"
                ></textarea>
              </label>
              <div class="flex justify-end">
                <button
                  type="button"
                  data-testid="forge-env-save-{provider.provider}"
                  disabled={isBusy}
                  onclick={() => void handleSaveProviderConfig(provider.provider)}
                  class="rounded-md bg-primary-bg px-3 py-1 text-xs font-medium text-primary-fg hover:bg-primary-bg-hover disabled:opacity-45 cursor-pointer"
                >
                  {isBusy ? "Сохранение…" : "Сохранить и проверить"}
                </button>
              </div>
            </div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  .zavod-forge-heading {
    margin: 0 0 0.625rem;
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--zavod-text-secondary);
  }

  .zavod-forge-box {
    border: 1px solid var(--zavod-border-subtle);
    border-radius: var(--zavod-radius-md);
    background: var(--zavod-bg-surface);
    overflow: hidden;
  }

  .zavod-forge-hit {
    border-color: var(--zavod-accent-border);
    box-shadow: 0 0 0 1px var(--zavod-accent-soft);
  }
</style>
