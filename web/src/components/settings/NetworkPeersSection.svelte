<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import type {
    CreatePeerInviteResponse,
    PeersListResponse,
    ZavodApi,
  } from "../../lib/api.js";
  import {
    isLocalNode,
    resolveLocalNodeId,
    resolveNodeIcon,
  } from "../../lib/nodeIcons.js";
  import {
    directInviteError,
    formatInviteCode,
    formatJoinCliCommand,
    inviteAddressKind,
    parseInviteInput,
  } from "../../lib/peerInvite.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import Switch from "../ui/Switch.svelte";

  type ListPeersResponse = PeersListResponse;
  type PeerInvite = CreatePeerInviteResponse;

  interface Props {
    api?: ZavodApi;
    nodes: readonly NodeInfo[];
    localNodeId?: string | null;
    preferences: PreferencesStore;
    isPhone?: boolean;
    onOpenNode: (nodeId: string) => void;
    onPeersChanged?: () => void;
    onOpenPeersModal?: () => void;
  }

  let {
    api,
    nodes,
    localNodeId = null,
    preferences,
    isPhone = false,
    onOpenNode,
    onPeersChanged,
    onOpenPeersModal,
  }: Props = $props();

  let peersData = $state<ListPeersResponse | null>(null);
  let loading = $state(false);
  let loadError = $state<string | null>(null);
  let loadSeq = 0;

  let drawerTab = $state<"connect" | "invite" | null>(null);

  // Connect form
  let connectRaw = $state("");
  let connectUrl = $state("");
  let connectToken = $state("");
  let connectName = $state("");
  let connectPin = $state("");
  let connectNotice = $state<string | null>(null);
  let connectError = $state<string | null>(null);
  let connecting = $state(false);

  // Invite form
  let inviteUseDirect = $state(true);
  let inviteName = $state("");
  let inviteUrl = $state("");
  let inviteError = $state<string | null>(null);
  let generatingInvite = $state(false);
  let generatedInvite = $state<PeerInvite | null>(null);
  let generatedCode = $state("");
  let generatedCli = $state("");
  let cliOpen = $state(false);
  let copiedKind = $state<"code" | "cli" | null>(null);

  // Remove confirmation
  let confirmRemove = $state<{
    readonly dir: "outbound" | "inbound";
    readonly peerId: string;
    readonly bindingId?: string;
  } | null>(null);
  let removing = $state(false);
  let removeError = $state<string | null>(null);

  const effectiveLocalNodeId = $derived(
    resolveLocalNodeId(nodes, localNodeId),
  );
  const localNode = $derived(
    nodes.find((n) => isLocalNode(n, effectiveLocalNodeId)) ?? nodes[0] ?? null,
  );
  const localLabel = $derived(
    localNode ? preferences.getNodeDisplayName(localNode) : "текущий узел",
  );
  const hasDirectListener = $derived(Boolean(peersData?.direct));
  const inviteAddrKind = $derived(inviteAddressKind(inviteUrl));

  function defaultInviteUrl(data: ListPeersResponse | null, useDirect: boolean): string {
    if (useDirect && data?.direct?.url) return data.direct.url;
    if (data?.publicUrl) return data.publicUrl;
    if (typeof window !== "undefined") return window.location.origin;
    return "";
  }

  async function loadPeers(): Promise<void> {
    if (!api) return;
    const seq = ++loadSeq;
    loading = true;
    loadError = null;
    try {
      const res = await api.listPeers();
      if (seq !== loadSeq) return;
      peersData = res;
      if (!inviteUrl) {
        inviteUseDirect = Boolean(res.direct);
        inviteUrl = defaultInviteUrl(res, inviteUseDirect);
      }
    } catch (err) {
      if (seq !== loadSeq) return;
      loadError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось загрузить список подключений.";
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }

  $effect(() => {
    if (!api) return;
    untrack(() => {
      void loadPeers();
    });
  });

  function applyQuickPaste(raw: string): void {
    const trimmed = raw.trim();
    if (!trimmed) return;
    const parsed = parseInviteInput(trimmed);
    if (!parsed) {
      connectError = "Не удалось распознать приглашение. Вставьте zavod://join или команду zavod peer join.";
      return;
    }
    if (parsed.hubUrl) connectUrl = parsed.hubUrl;
    if (parsed.token) connectToken = parsed.token;
    connectPin = parsed.pin ?? "";
    connectRaw = "";
    connectError = null;
    connectNotice = parsed.hubUrl
      ? "Поля заполнены из приглашения; исходная строка очищена."
      : "Токен заполнен из команды — укажите адрес удалённого узла ниже.";
  }

  function handleUrlChange(next: string): void {
    if (next !== connectUrl && (connectToken || connectPin)) {
      connectToken = "";
      connectPin = "";
      connectNotice = "При смене адреса узла токен и отпечаток очищены.";
    }
    connectUrl = next;
    connectError = null;
  }

  async function handleConnectSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (!api || connecting) return;
    const url = connectUrl.trim();
    const token = connectToken.trim();
    if (!url || !token) {
      connectError = "Укажите адрес узла и одноразовый токен.";
      return;
    }
    if (connectPin) {
      const pinErr = directInviteError(url, connectPin);
      if (pinErr) {
        connectError = pinErr;
        return;
      }
    }
    connecting = true;
    connectError = null;
    try {
      await api.connectPeer({
        hubUrl: url,
        token,
        ...(connectPin ? { pin: connectPin } : {}),
        ...(connectName.trim() ? { name: connectName.trim() } : {}),
      });
      connectRaw = "";
      connectUrl = "";
      connectToken = "";
      connectName = "";
      connectPin = "";
      connectNotice = "Узел подключён.";
      drawerTab = null;
      await loadPeers();
      onPeersChanged?.();
    } catch (err) {
      connectError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось подключиться к узлу.";
    } finally {
      connecting = false;
    }
  }

  async function handleInviteSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (!api || generatingInvite) return;
    const name = inviteName.trim();
    const addr = inviteUrl.trim();
    if (!name) {
      inviteError = "Укажите имя подключаемого узла.";
      return;
    }
    if (inviteUseDirect && peersData?.direct?.pin) {
      const pinErr = directInviteError(addr, peersData.direct.pin);
      if (pinErr) {
        inviteError = pinErr;
        return;
      }
    } else if (inviteAddrKind === "invalid") {
      inviteError = "Укажите корректный HTTPS-адрес этого узла.";
      return;
    }
    generatingInvite = true;
    inviteError = null;
    try {
      const invite = await api.createPeerInvite({ name });
      const pin = inviteUseDirect ? peersData?.direct?.pin : undefined;
      generatedInvite = invite;
      generatedCode = formatInviteCode(addr, invite.token, pin);
      generatedCli = formatJoinCliCommand(addr, invite.token, invite.name || name, pin);
      cliOpen = false;
    } catch (err) {
      inviteError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось создать приглашение.";
    } finally {
      generatingInvite = false;
    }
  }

  async function copyInvite(kind: "code" | "cli"): Promise<void> {
    const value = kind === "code" ? generatedCode : generatedCli;
    if (!value) return;
    try {
      await navigator.clipboard.writeText(value);
      copiedKind = kind;
      window.setTimeout(() => {
        if (copiedKind === kind) copiedKind = null;
      }, 1500);
    } catch {
      // Clipboard unavailable
    }
  }

  async function executeRemove(): Promise<void> {
    if (!api || !confirmRemove || removing) return;
    removing = true;
    removeError = null;
    try {
      await api.removePeer(
        confirmRemove.peerId,
        confirmRemove.dir,
        confirmRemove.bindingId,
      );
      confirmRemove = null;
      await loadPeers();
      onPeersChanged?.();
    } catch (err) {
      removeError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось разорвать подключение.";
    } finally {
      removing = false;
    }
  }

  function findKnownNode(peerId?: string, name?: string): NodeInfo | undefined {
    const remoteNodes = nodes.filter((n) => !isLocalNode(n, effectiveLocalNodeId));
    if (peerId) {
      const byId = remoteNodes.find((n) => n.nodeId === peerId);
      if (byId) return byId;
    }
    if (name) {
      return remoteNodes.find((n) => n.name === name);
    }
    return undefined;
  }
</script>

<div class="space-y-6" data-testid="settings-section-peers">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
        Подключения
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted">
        Связи равноправных узлов для <strong class="font-medium text-text-secondary">{localLabel}</strong>. Все узлы автономны и обмениваются задачами напрямую.
      </p>
    </div>
    {#if api}
      <Button
        variant="ghost"
        size="sm"
        disabled={loading}
        onclick={() => void loadPeers()}
      >
        <Icon name="refresh-cw" size={13} class={loading ? "animate-spin" : ""} />
        <span>Обновить</span>
      </Button>
    {:else if onOpenPeersModal}
      <Button variant="secondary" size="sm" onclick={onOpenPeersModal}>
        Управление подключениями
      </Button>
    {/if}
  </div>

  {#if api}
    <div class="flex flex-wrap items-center gap-2">
      <Button
        variant={drawerTab === "connect" ? "primary" : "secondary"}
        size="sm"
        data-testid="settings-peers-connect-tab"
        onclick={() => (drawerTab = drawerTab === "connect" ? null : "connect")}
      >
        Подключиться к узлу
      </Button>
      <Button
        variant={drawerTab === "invite" ? "primary" : "secondary"}
        size="sm"
        data-testid="settings-peers-invite-tab"
        onclick={() => {
          drawerTab = drawerTab === "invite" ? null : "invite";
          if (drawerTab === "invite" && !inviteUrl) {
            inviteUrl = defaultInviteUrl(peersData, inviteUseDirect);
          }
        }}
      >
        Пригласить узел
      </Button>
    </div>

    {#if drawerTab === "connect"}
      <form
        onsubmit={(e) => void handleConnectSubmit(e)}
        class="space-y-3 rounded-lg border border-border-default bg-bg-surface p-4"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="text-[0.8125rem] font-medium text-text-primary">
            Подключиться к существующему узлу
          </span>
          <button
            type="button"
            aria-label="Закрыть форму подключения"
            onclick={() => (drawerTab = null)}
            class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <Icon name="x" size={14} />
          </button>
        </div>

        <div class="space-y-1">
          <label for="zvs-peer-raw" class="block text-xs font-medium text-text-secondary">
            Ссылка приглашения или команда
          </label>
          <input
            id="zvs-peer-raw"
            type="text"
            bind:value={connectRaw}
            onpaste={(e) => {
              const text = e.clipboardData?.getData("text");
              if (text) {
                e.preventDefault();
                applyQuickPaste(text);
              }
            }}
            onchange={() => applyQuickPaste(connectRaw)}
            placeholder="Ссылка или команда подключения"
            class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
              ? 'min-h-[44px] text-base'
              : ''}"
          />
          <p class="text-[0.75rem] text-text-muted">
            Вставьте <code class="font-mono text-text-secondary">zavod://join?…</code> или <code class="font-mono text-text-secondary">zavod peer join …</code> — поля заполнятся автоматически.
          </p>
          {#if connectNotice}
            <div role="status" class="text-xs text-accent">{connectNotice}</div>
          {/if}
        </div>

        <div class="grid gap-3 sm:grid-cols-2">
          <div class="space-y-1">
            <label for="zvs-peer-url" class="block text-xs font-medium text-text-secondary">
              Адрес узла
            </label>
            <input
              id="zvs-peer-url"
              type="text"
              value={connectUrl}
              oninput={(e) => handleUrlChange((e.currentTarget as HTMLInputElement).value)}
              placeholder="https://node.internal:8443"
              class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] text-base'
                : ''}"
            />
          </div>
          <div class="space-y-1">
            <label for="zvs-peer-tok" class="block text-xs font-medium text-text-secondary">
              Одноразовый токен
            </label>
            <input
              id="zvs-peer-tok"
              type="password"
              bind:value={connectToken}
              oninput={() => {
                connectNotice = null;
                connectError = null;
              }}
              placeholder="Вставьте токен приглашения"
              class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] text-base'
                : ''}"
            />
          </div>
        </div>

        <div class="space-y-1">
          <label for="zvs-peer-name" class="block text-xs font-medium text-text-secondary">
            Имя этого узла для удалённого (необязательно)
          </label>
          <input
            id="zvs-peer-name"
            type="text"
            bind:value={connectName}
            placeholder={localLabel}
            class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
              ? 'min-h-[44px] text-base'
              : ''}"
          />
        </div>

        {#if connectPin}
          <div class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border-subtle bg-bg-field px-2.5 py-2 font-mono text-xs text-text-secondary">
            <span class="truncate">Отпечаток ключа: {connectPin.slice(0, 8)}…{connectPin.slice(-8)}</span>
            <Button
              variant="ghost"
              size="xs"
              onclick={() => {
                connectPin = "";
                connectToken = "";
                connectNotice = null;
              }}
            >
              Очистить
            </Button>
          </div>
        {/if}

        {#if connectError}
          <div role="alert" class="text-xs text-status-danger">{connectError}</div>
        {/if}

        <div>
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={connecting || !connectUrl.trim() || !connectToken.trim()}
          >
            {connecting ? "Подключение…" : "Подключить узел"}
          </Button>
        </div>
      </form>
    {:else if drawerTab === "invite"}
      <form
        onsubmit={(e) => void handleInviteSubmit(e)}
        class="space-y-3 rounded-lg border border-border-default bg-bg-surface p-4"
      >
        <div class="flex items-center justify-between gap-2">
          <span class="text-[0.8125rem] font-medium text-text-primary">
            Создать одноразовое приглашение
          </span>
          <button
            type="button"
            aria-label="Закрыть форму приглашения"
            onclick={() => (drawerTab = null)}
            class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          >
            <Icon name="x" size={14} />
          </button>
        </div>

        {#if hasDirectListener}
          <div class="flex items-center justify-between gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-xs font-medium text-text-primary">
                Прямое подключение по ключу этого узла
              </div>
              <p class="mt-0.5 text-[0.75rem] text-text-muted">
                Включает отпечаток TLS-ключа (pin) для прямой HTTPS-связи без внешнего УЦ.
              </p>
            </div>
            <Switch
              checked={inviteUseDirect}
              ariaLabel="Прямое подключение по ключу"
              {isPhone}
              onChange={(next) => {
                inviteUseDirect = next;
                inviteUrl = defaultInviteUrl(peersData, next);
                generatedInvite = null;
              }}
            />
          </div>
        {/if}

        <div class="grid gap-3 sm:grid-cols-2">
          <div class="space-y-1">
            <label for="zvs-inv-name" class="block text-xs font-medium text-text-secondary">
              Имя подключаемого узла
            </label>
            <input
              id="zvs-inv-name"
              type="text"
              bind:value={inviteName}
              placeholder="staging-box"
              class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] text-base'
                : ''}"
            />
          </div>
          <div class="space-y-1">
            <label for="zvs-inv-addr" class="block text-xs font-medium text-text-secondary">
              Адрес этого узла ({localLabel})
            </label>
            <input
              id="zvs-inv-addr"
              type="text"
              bind:value={inviteUrl}
              class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] text-base'
                : ''}"
            />
          </div>
        </div>

        {#if inviteAddrKind === "local"}
          <div
            role="status"
            class="rounded-md border border-status-warning/35 bg-status-warning-soft/45 px-3 py-2 text-xs text-text-primary"
          >
            Локальный адрес работает только между двумя экземплярами Завода на одной машине.
          </div>
        {/if}

        {#if inviteError}
          <div role="alert" class="text-xs text-status-danger">{inviteError}</div>
        {/if}

        <div>
          <Button
            type="submit"
            variant="primary"
            size="sm"
            disabled={generatingInvite || !inviteName.trim()}
          >
            {generatingInvite ? "Создание…" : "Создать приглашение"}
          </Button>
        </div>

        {#if generatedInvite && generatedCode}
          <div class="space-y-2 rounded-md border border-status-online/30 bg-status-online-soft/35 p-3">
            <div class="flex flex-wrap items-center justify-between gap-2">
              <span class="text-xs font-medium text-text-primary">
                Одноразовая ссылка приглашения готова
              </span>
              <Button
                variant="secondary"
                size="xs"
                onclick={() => void copyInvite("code")}
              >
                <Icon name={copiedKind === "code" ? "copy-check" : "copy"} size={12} />
                <span>{copiedKind === "code" ? "Скопировано" : "Копировать"}</span>
              </Button>
            </div>
            <div class="break-all font-mono text-[0.75rem] text-text-secondary">
              {generatedCode}
            </div>
            <button
              type="button"
              aria-expanded={cliOpen}
              onclick={() => (cliOpen = !cliOpen)}
              class="inline-flex items-center gap-1 text-xs text-text-muted hover:text-text-primary cursor-pointer"
            >
              <Icon name={cliOpen ? "chevron-down" : "chevron-right"} size={12} />
              <span>Команда для командной строки</span>
            </button>
            {#if cliOpen}
              <div class="space-y-2 rounded border border-border-subtle bg-bg-field p-2.5">
                <div class="break-all font-mono text-[0.75rem] text-text-secondary">
                  {generatedCli}
                </div>
                <Button
                  variant="secondary"
                  size="xs"
                  onclick={() => void copyInvite("cli")}
                >
                  {copiedKind === "cli" ? "Скопировано" : "Копировать команду"}
                </Button>
              </div>
            {/if}
          </div>
        {/if}
      </form>
    {/if}

    {#if loadError}
      <div
        role="alert"
        class="rounded-lg border border-status-danger/35 bg-status-danger-soft/50 px-3.5 py-2.5 text-xs text-status-danger"
      >
        {loadError}
      </div>
    {:else if loading && !peersData}
      <div class="text-xs text-text-muted">Загрузка подключений…</div>
    {:else if peersData}
      {#if removeError}
        <div role="alert" class="text-xs text-status-danger">{removeError}</div>
      {/if}

      <section class="space-y-2.5">
        <h3 class="text-[0.8125rem] font-medium text-text-secondary">
          Исходящие подключения ({peersData.outbound?.length ?? 0})
        </h3>
        <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface">
          {#if !peersData.outbound?.length}
            <div class="px-4 py-3 text-xs text-text-muted">
              Нет исходящих подключений к другим узлам.
            </div>
          {:else}
            {#each peersData.outbound as peer (peer.id || peer.bindingId || peer.hubUrl)}
              {@const linked = findKnownNode(peer.hubNodeId, peer.name)}
              {@const isOnline = linked ? linked.state === "online" : peer.online}
              {@const label = linked
                ? preferences.getNodeDisplayName(linked)
                : peer.name || peer.hubNodeId || peer.hubUrl}
              {@const outboundTargetId = peer.id || peer.hubNodeId || peer.peerId || ""}
              {@const confirming =
                confirmRemove?.dir === "outbound" &&
                confirmRemove.peerId === outboundTargetId &&
                confirmRemove.bindingId === peer.bindingId}
              <div class="space-y-2.5 px-4 py-3">
                <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-2">
                      <span class="inline-flex min-w-0 items-center gap-1.5">
                        <span
                          aria-hidden="true"
                          class="h-2 w-2 shrink-0 rounded-full {isOnline
                            ? 'bg-status-online'
                            : 'bg-text-faint'}"
                        ></span>
                        <NodeIcon
                          icon={linked ? resolveNodeIcon(linked, effectiveLocalNodeId) : "server"}
                          size={14}
                          dim={!isOnline}
                          class="text-text-secondary"
                        />
                        <span class="min-w-0 break-words text-[0.8125rem] font-medium text-text-primary [overflow-wrap:anywhere]">
                          {label}
                        </span>
                      </span>
                      <Badge tone={isOnline ? "online" : "neutral"}>
                        {isOnline ? "На связи" : "Не в сети"}
                      </Badge>
                    </div>
                    <div class="mt-0.5 break-all font-mono text-xs text-text-muted">
                      {peer.hubUrl}
                    </div>
                    {#if peer.lastError}
                      <div class="mt-1 text-xs text-status-warning">{peer.lastError}</div>
                    {/if}
                  </div>
                  <div class="flex shrink-0 flex-wrap items-center gap-1.5">
                    {#if linked}
                      <Button
                        variant="ghost"
                        size="sm"
                        onclick={() => onOpenNode(linked.nodeId)}
                      >
                        Открыть узел ↗
                      </Button>
                    {/if}
                    <Button
                      variant="secondary"
                      size="sm"
                      onclick={() =>
                        (confirmRemove = {
                          dir: "outbound",
                          peerId: outboundTargetId,
                          bindingId: peer.bindingId,
                        })}
                    >
                      Отключить
                    </Button>
                  </div>
                </div>
                {#if confirming}
                  <div class="rounded-md border border-status-danger/35 bg-status-danger-soft/45 p-3 text-xs">
                    <div class="text-text-primary">
                      Отключить исходящую связь с <strong>{label}</strong>?
                    </div>
                    <div class="mt-2 flex flex-wrap gap-2">
                      <Button
                        variant="danger"
                        size="xs"
                        disabled={removing}
                        onclick={() => void executeRemove()}
                      >
                        {removing ? "Отключение…" : "Подтвердить отключение"}
                      </Button>
                      <Button
                        variant="secondary"
                        size="xs"
                        onclick={() => (confirmRemove = null)}
                      >
                        Отмена
                      </Button>
                    </div>
                  </div>
                {/if}
              </div>
            {/each}
          {/if}
        </div>
      </section>

      <section class="space-y-2.5">
        <h3 class="text-[0.8125rem] font-medium text-text-secondary">
          Входящие подключения ({peersData.inbound?.length ?? 0})
        </h3>
        <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface">
          {#if !peersData.inbound?.length}
            <div class="px-4 py-3 text-xs text-text-muted">
              Ни один внешний узел не имеет входящего доступа к {localLabel}.
            </div>
          {:else}
            {#each peersData.inbound as peer (peer.peerId)}
              {@const linked = findKnownNode(peer.peerId, peer.name)}
              {@const label = linked
                ? preferences.getNodeDisplayName(linked)
                : peer.name || peer.peerId}
              {@const confirming =
                confirmRemove?.dir === "inbound" &&
                confirmRemove.peerId === peer.peerId}
              <div class="space-y-2.5 px-4 py-3">
                <div class="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                  <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-2">
                      <span class="inline-flex min-w-0 items-center gap-1.5">
                        <span
                          aria-hidden="true"
                          class="h-2 w-2 shrink-0 rounded-full {peer.online
                            ? 'bg-status-online'
                            : 'bg-text-faint'}"
                        ></span>
                        <NodeIcon
                          icon={linked ? resolveNodeIcon(linked, effectiveLocalNodeId) : "server"}
                          size={14}
                          dim={!peer.online}
                          class="text-text-secondary"
                        />
                        <span class="min-w-0 break-words text-[0.8125rem] font-medium text-text-primary [overflow-wrap:anywhere]">
                          {label}
                        </span>
                      </span>
                      <span class="font-mono text-xs text-text-faint">
                        {peer.peerId.slice(0, 8)}
                      </span>
                    </div>
                  </div>
                  <div class="shrink-0">
                    <Button
                      variant="secondary"
                      size="sm"
                      onclick={() =>
                        (confirmRemove = {
                          dir: "inbound",
                          peerId: peer.peerId,
                          bindingId: peer.bindingId,
                        })}
                    >
                      Отозвать доступ
                    </Button>
                  </div>
                </div>
                {#if confirming}
                  <div class="rounded-md border border-status-danger/35 bg-status-danger-soft/45 p-3 text-xs">
                    <div class="text-text-primary">
                      Отозвать входящий доступ для <strong>{label}</strong>? Для повторного подключения потребуется новое приглашение.
                    </div>
                    <div class="mt-2 flex flex-wrap gap-2">
                      <Button
                        variant="danger"
                        size="xs"
                        disabled={removing}
                        onclick={() => void executeRemove()}
                      >
                        {removing ? "Отзыв…" : "Подтвердить отзыв"}
                      </Button>
                      <Button
                        variant="secondary"
                        size="xs"
                        onclick={() => (confirmRemove = null)}
                      >
                        Отмена
                      </Button>
                    </div>
                  </div>
                {/if}
              </div>
            {/each}
          {/if}
        </div>
      </section>
    {/if}
  {/if}
</div>
