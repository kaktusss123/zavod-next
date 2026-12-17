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
          dotClass: "bg-[#4fd69c]",
          textClass: "text-[#86d4a1]",
        };
      case "network_error":
        return {
          label: "Ошибка сети / прокси",
          dotClass: "bg-[#ff766e]",
          textClass: "text-[#ff9289]",
        };
      case "token_invalid":
        return {
          label: "Токен недействителен",
          dotClass: "bg-[#ff766e]",
          textClass: "text-[#ff9289]",
        };
      case "not_installed":
        return {
          label: "CLI не установлен",
          dotClass: "bg-[#8d918b]",
          textClass: "text-[#a4a7a1]",
        };
      default:
        return {
          label: "Требуется вход",
          dotClass: "bg-[#ffc658]",
          textClass: "text-[#f1c076]",
        };
    }
  }

  function providerSummaryLabel(p: ForgeProviderStatus): { text: string; tone: string } {
    if (!p.installed) {
      return { text: "Не установлен", tone: "text-[#a4a7a1]" };
    }
    const authCount = p.hosts.filter((h) => h.status === "authenticated").length;
    const errorCount = p.hosts.filter(
      (h) => h.status === "network_error" || h.status === "token_invalid",
    ).length;
    if (authCount > 0 && errorCount === 0) {
      return { text: "Готово", tone: "text-[#86d4a1]" };
    }
    if (authCount > 0 && errorCount > 0) {
      return { text: "Частично", tone: "text-[#f1c076]" };
    }
    if (errorCount > 0) {
      return { text: "Ошибка", tone: "text-[#ff9289]" };
    }
    return { text: "Не настроен", tone: "text-[#f1c076]" };
  }
</script>

<h3 class="zavod-forge-heading">GitHub и GitLab (PR/MR и CI)</h3>
<div
  data-setting-field="nodes.forgeIntegrations"
  data-testid="forge-integrations-section"
  class="zavod-forge-box {highlighted ? 'zavod-forge-hit' : ''}"
>
  <div class="flex flex-wrap items-start justify-between gap-2 border-b border-[rgba(240,236,224,0.08)] px-4 py-3">
    <p class="m-0 max-w-[34rem] text-[0.8125rem] leading-[1.45] text-[#b4b7b1]">
      Автоматически определяет PR/MR и статус CI через локальные <code class="font-mono text-[#e2e4de]">gh</code> и <code class="font-mono text-[#e2e4de]">glab</code> на этом узле. Токены передаются напрямую в хранилище CLI через stdin.
    </p>
    {#if isOnline && onLoadStatus}
      <button
        type="button"
        data-testid="forge-refresh-btn"
        disabled={loading || busyProvider !== null}
        onclick={() => void load(true)}
        class="inline-flex items-center gap-1.5 rounded-[0.4375rem] border border-[rgba(240,236,224,0.16)] bg-transparent px-2.5 py-1 text-[0.75rem] text-[#e4e6e2] transition-colors hover:bg-[#ffffff0d] disabled:opacity-45 cursor-pointer"
      >
        <Icon name="refresh-cw" size={13} class={loading ? "animate-spin" : ""} />
        <span>{loading ? "Проверка…" : "Проверить"}</span>
      </button>
    {/if}
  </div>

  {#if !isOnline}
    <div class="px-4 py-3 text-[0.8125rem] text-[#b4b7b1]">
      Узел сейчас недоступен. Проверка и настройка <code class="font-mono">gh</code> / <code class="font-mono">glab</code> станут доступны после восстановления связи.
    </div>
  {:else if loadError}
    <div class="px-4 py-3 text-[0.8125rem] text-[#ff9289]">
      {loadError}
    </div>
  {:else if loading && !status}
    <div class="px-4 py-3 text-[0.8125rem] text-[#b4b7b1]">
      Проверяем <code class="font-mono">gh</code> и <code class="font-mono">glab</code> на узле…
    </div>
  {:else if status}
    {#if actionError}
      <div
        data-testid="forge-action-error"
        class="mx-4 mt-3 rounded-[0.5rem] border border-[#ff766e]/30 bg-[#ff766e]/10 px-3 py-2 text-[0.75rem] text-[#ff9289]"
      >
        {actionError}
      </div>
    {/if}
    {#if actionMessage}
      <div
        data-testid="forge-action-message"
        class="mx-4 mt-3 rounded-[0.5rem] border border-[#4fd69c]/30 bg-[#4fd69c]/10 px-3 py-2 text-[0.75rem] text-[#86d4a1]"
      >
        {actionMessage}
      </div>
    {/if}

    <div class="divide-y divide-[rgba(240,236,224,0.08)]">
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
              <strong class="text-[0.875rem] font-[550] text-[#ecebe6]">
                {formatProviderDisplayName(provider.provider)}
              </strong>
              <span class="rounded-[0.25rem] bg-[#222320] px-1.5 py-0.5 font-mono text-[0.6875rem] text-[#b4b2aa]">
                {provider.binary}
              </span>
              <span class="text-[0.75rem] font-medium {summary.tone}">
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
                  class="rounded-[0.4375rem] border border-[rgba(240,236,224,0.16)] px-2.5 py-1 text-[0.75rem] text-[#e4e6e2] hover:bg-[#ffffff0d] disabled:opacity-45 cursor-pointer"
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
                  class="rounded-[0.4375rem] px-2 py-1 text-[0.75rem] text-[#aaa9a2] hover:bg-[#ffffff0d] hover:text-[#ecebe6] cursor-pointer"
                >
                  {isEnvOpen ? "Скрыть прокси/env" : "Бинарь и прокси"}
                </button>
              {/if}
            </div>
          </div>

          {#if provider.installed && (provider.version || provider.resolvedPath)}
            <div class="mt-1 text-[0.75rem] text-[#9b9e98]">
              {provider.version || ""}{provider.version && provider.resolvedPath ? " · " : ""}{provider.resolvedPath || ""}
            </div>
          {:else if !provider.installed}
            <div class="mt-2 rounded-[0.5rem] border border-[rgba(240,236,224,0.1)] bg-[#141514] px-3 py-2 text-[0.75rem] text-[#c4c6c0]">
              Утилита <code class="font-mono text-[#ecebe6]">{provider.binary}</code> не найдена на этом узле.
              {#if provider.installHint}
                Установите: <code class="font-mono text-[#86d4a1]">{provider.installHint}</code>, затем нажмите «Проверить».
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
                  class="rounded-[0.5rem] border border-[rgba(240,236,224,0.08)] bg-[#141514] px-3 py-2"
                >
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex min-w-0 items-center gap-2">
                      <span class="h-2 w-2 shrink-0 rounded-full {meta.dotClass}"></span>
                      <span class="truncate font-mono text-[0.8125rem] text-[#ecebe6]">
                        {host.host}
                      </span>
                      {#if host.detectedFromRepos}
                        <span class="rounded-[0.25rem] bg-[#242a25] px-1.5 py-0.5 text-[0.6875rem] text-[#a7cfb5]">
                          из проектов
                        </span>
                      {/if}
                      <span class="text-[0.75rem] {meta.textClass}">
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
                          class="rounded-[0.375rem] bg-[#e6e5da] px-2.5 py-1 text-[0.75rem] font-medium text-[#171715] hover:bg-white disabled:opacity-45 cursor-pointer"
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
                          class="rounded-[0.375rem] px-2 py-1 text-[0.75rem] text-[#aaa9a2] hover:bg-[#ffffff0d] hover:text-[#ff9289] disabled:opacity-45 cursor-pointer"
                        >
                          Выйти
                        </button>
                      {/if}
                    </div>
                  </div>

                  {#if host.message && host.status !== "authenticated"}
                    <div class="mt-1.5 space-y-1 text-[0.75rem] leading-[1.4] text-[#c2c4be]">
                      <div class="break-words">{host.message}</div>
                      {#if host.status === "network_error"}
                        <div class="text-[#f1c076]">
                          Проверьте VPN или задайте/сбросьте прокси в «Бинарь и прокси» (например <code class="font-mono">HTTPS_PROXY=</code>).
                        </div>
                      {/if}
                      {#if createUrl && (host.status === "unauthenticated" || host.status === "token_invalid")}
                        <div>
                          <a
                            href={createUrl}
                            target="_blank"
                            rel="noopener noreferrer"
                            class="inline-flex items-center gap-0.5 text-[#8bbafa] hover:underline"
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
              class="mt-3 space-y-2.5 rounded-[0.5625rem] border border-[rgba(240,236,224,0.14)] bg-[#171816] p-3"
              onsubmit={(e) => {
                e.preventDefault();
                void submitLogin(provider.provider);
              }}
            >
              <div class="flex flex-wrap items-center justify-between gap-2">
                <span class="text-[0.8125rem] font-medium text-[#ecebe6]">
                  Вход в {formatProviderDisplayName(provider.provider)} по токену
                </span>
                {#if patLink}
                  <a
                    href={patLink}
                    target="_blank"
                    rel="noopener noreferrer"
                    class="inline-flex items-center gap-1 text-[0.75rem] text-[#8bbafa] hover:underline"
                  >
                    <span>Создать токен на {loginHost || (provider.provider === "github" ? "github.com" : "gitlab.com")}</span>
                    <Icon name="external-link" size={12} />
                  </a>
                {/if}
              </div>

              <div class="grid grid-cols-1 gap-2 sm:grid-cols-3">
                <label class="sm:col-span-2 block text-[0.75rem] text-[#aaa9a2]">
                  Хост
                  <input
                    type="text"
                    data-testid="forge-login-host-input"
                    bind:value={loginHost}
                    placeholder={provider.provider === "github" ? "github.com" : "gitlab.com или git.company.ru"}
                    class="mt-1 w-full rounded-[0.375rem] border border-[#3d3f3c] bg-[#101110] px-2.5 py-1.5 font-mono text-[0.8125rem] text-[#ecebe6] focus:border-[#9ebce3] focus:outline-none"
                  />
                </label>
                <div class="block text-[0.75rem] text-[#aaa9a2]">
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

              <label class="block text-[0.75rem] text-[#aaa9a2]">
                Personal Access Token
                <input
                  type="password"
                  data-testid="forge-login-token-input"
                  bind:value={loginToken}
                  autocomplete="off"
                  spellcheck={false}
                  placeholder={provider.provider === "github" ? "ghp_… (scopes: repo, read:org)" : "glpat-… (scopes: api, read_repository)"}
                  class="mt-1 w-full rounded-[0.375rem] border border-[#3d3f3c] bg-[#101110] px-2.5 py-1.5 font-mono text-[0.8125rem] text-[#ecebe6] focus:border-[#9ebce3] focus:outline-none"
                />
              </label>

              <div class="flex items-center justify-end gap-2">
                <button
                  type="button"
                  onclick={() => {
                    loginOpenFor = null;
                    loginToken = "";
                  }}
                  class="rounded-[0.375rem] px-2.5 py-1 text-[0.75rem] text-[#aaa9a2] hover:bg-[#ffffff0d] hover:text-[#ecebe6] cursor-pointer"
                >
                  Отмена
                </button>
                <button
                  type="submit"
                  data-testid="forge-login-submit-btn"
                  disabled={isBusy || !loginToken.trim()}
                  class="rounded-[0.375rem] bg-[#e6e5da] px-3 py-1 text-[0.75rem] font-medium text-[#171715] hover:bg-white disabled:opacity-45 cursor-pointer"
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
              class="mt-3 space-y-2.5 rounded-[0.5625rem] border border-[rgba(240,236,224,0.1)] bg-[#141514] p-3"
            >
              <label class="block text-[0.75rem] text-[#aaa9a2]">
                Путь к бинарю (необязательно)
                <input
                  type="text"
                  bind:value={binaryDrafts[provider.provider]}
                  placeholder={provider.provider === "github" ? "gh" : "glab"}
                  class="mt-1 w-full rounded-[0.375rem] border border-[#3d3f3c] bg-[#101110] px-2.5 py-1.5 font-mono text-[0.8125rem] text-[#ecebe6] focus:border-[#9ebce3] focus:outline-none"
                />
              </label>
              <label class="block text-[0.75rem] text-[#aaa9a2]">
                Переменные окружения (по одной <code class="font-mono">KEY=VALUE</code>; пустое значение <code class="font-mono">HTTPS_PROXY=</code> сбрасывает прокси)
                <textarea
                  rows={3}
                  bind:value={envDrafts[provider.provider]}
                  placeholder={ENV_PLACEHOLDER}
                  class="mt-1 w-full rounded-[0.375rem] border border-[#3d3f3c] bg-[#101110] px-2.5 py-1.5 font-mono text-[0.75rem] text-[#ecebe6] focus:border-[#9ebce3] focus:outline-none"
                ></textarea>
              </label>
              <div class="flex justify-end">
                <button
                  type="button"
                  data-testid="forge-env-save-{provider.provider}"
                  disabled={isBusy}
                  onclick={() => void handleSaveProviderConfig(provider.provider)}
                  class="rounded-[0.375rem] bg-[#e6e5da] px-3 py-1 text-[0.75rem] font-medium text-[#171715] hover:bg-white disabled:opacity-45 cursor-pointer"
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
    border-radius: 0.5rem;
    background: var(--zavod-bg-surface);
    overflow: hidden;
  }

  .zavod-forge-hit {
    border-color: rgba(158, 188, 227, 0.55);
    box-shadow: 0 0 0 1px rgba(158, 188, 227, 0.25);
  }
</style>
