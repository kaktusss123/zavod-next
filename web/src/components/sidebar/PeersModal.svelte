<script lang="ts">
  import { Dialog } from "bits-ui";
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import ArrowDownLeft from "lucide-svelte/icons/arrow-down-left";
  import ArrowUpRight from "lucide-svelte/icons/arrow-up-right";
  import Check from "lucide-svelte/icons/check";
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronRight from "lucide-svelte/icons/chevron-right";
  import Copy from "lucide-svelte/icons/copy";
  import KeyRound from "lucide-svelte/icons/key-round";
  import Link2 from "lucide-svelte/icons/link-2";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import Server from "lucide-svelte/icons/server";
  import X from "lucide-svelte/icons/x";
  import { onDestroy, tick } from "svelte";
  import type {
    CreatePeerInviteResponse,
    PeersListResponse,
    ZavodApi,
  } from "../../lib/api.js";
  import {
    directInviteError,
    formatInviteCode,
    formatJoinCliCommand,
    inviteAddressKind,
    parseInviteInput,
  } from "../../lib/peerInvite.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  type ModalTab = "connect" | "invite";

  interface Props {
    open: boolean;
    api: ZavodApi;
    onClose: () => void;
    onAfterClose?: () => void;
    onPeersChanged?: () => void;
  }

  let {
    open = $bindable(),
    api,
    onClose,
    onAfterClose,
    onPeersChanged,
  }: Props = $props();

  let activeTab = $state<ModalTab>("connect");
  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }

  // Peer list state
  let peersData = $state<PeersListResponse | null>(null);
  let loadingPeers = $state(false);
  let loadError = $state<string | null>(null);
  let loadSeq = 0;

  // Connect form state
  let connectHubUrl = $state("");
  let connectToken = $state("");
  let connectPin = $state<string>();
  const pinError = $derived(
    connectPin === undefined ? null : directInviteError(connectHubUrl.trim(), connectPin),
  );
  let connectName = $state("");
  let connecting = $state(false);
  let connectError = $state<string | null>(null);
  let connectSuccess = $state<string | null>(null);
  let parsedHint = $state<string | null>(null);

  // Invite form state
  let invitePeerName = $state("");
  let useDirect = $state(true);
  const direct = $derived(useDirect ? peersData?.direct : undefined);
  const defaultUrl = $derived(direct?.url ?? peersData?.publicUrl ?? globalThis.location?.origin ?? "");
  let invitePublicUrl = $derived(inviteAddressKind(defaultUrl) === "remote" ? defaultUrl : "");
  const inviteAddress = $derived(inviteAddressKind(invitePublicUrl.trim()));
  const invitePinError = $derived(direct && directInviteError(invitePublicUrl.trim(), direct.pin));
  let generatingInvite = $state(false);
  const canInvite = $derived(
    !!peersData && !loadingPeers && !generatingInvite && !!invitePeerName.trim() &&
      inviteAddress !== "invalid" && !invitePinError,
  );
  let inviteError = $state<string | null>(null);
  let generatedInvite = $state<(CreatePeerInviteResponse & { url: string; pin?: string }) | null>(null);
  let showCliFallback = $state(false);
  let copiedField = $state<"code" | "cli" | null>(null);
  let copyTimer: ReturnType<typeof setTimeout> | null = null;

  // Remove confirmation state
  let confirmRemoveKey = $state<string | null>(null);
  let removingKey = $state<string | null>(null);
  let removeError = $state<string | null>(null);

  let outboundPeers = $derived(peersData?.outbound ?? []);
  let inboundPeers = $derived(peersData?.inbound ?? []);
  let totalPeers = $derived(outboundPeers.length + inboundPeers.length);

  let wasOpen = false;

  $effect(() => {
    if (open && !wasOpen) {
      wasOpen = true;
      confirmRemoveKey = null;
      removeError = null;
      void loadPeers();
    } else if (!open && wasOpen) {
      wasOpen = false;
      confirmRemoveKey = null;
    }
  });

  onDestroy(() => {
    if (copyTimer) {
      clearTimeout(copyTimer);
      copyTimer = null;
    }
  });

  function shortId(id: string): string {
    return id.length > 8 ? id.slice(0, 8) : id;
  }

  function formatTimestamp(iso?: string): string {
    if (!iso) return "";
    const date = new Date(iso);
    if (Number.isNaN(date.getTime())) return iso;
    return date.toLocaleString(undefined, {
      month: "short",
      day: "numeric",
      hour: "2-digit",
      minute: "2-digit",
    });
  }

  async function loadPeers(): Promise<void> {
    const seq = ++loadSeq;
    loadingPeers = true;
    loadError = null;
    try {
      const res = await api.listPeers();
      if (seq !== loadSeq) return;
      peersData = res;
    } catch (err) {
      if (seq !== loadSeq) return;
      loadError = err instanceof Error ? err.message : "Failed to load peers";
    } finally {
      if (seq === loadSeq) {
        loadingPeers = false;
      }
    }
  }

  function applyParsedInvite(raw: string): boolean {
    const parsed = parseInviteInput(raw);
    if (!parsed) return false;

    // Don't carry a previous token over to a different peer key.
    if (parsed.pin !== undefined && parsed.pin !== connectPin) clearInvite();
    if (parsed.pin !== undefined || (parsed.hubUrl && parsed.token)) {
      connectPin = parsed.pin;
    }
    if (parsed.hubUrl) {
      connectHubUrl = parsed.hubUrl;
    }
    if (parsed.token) {
      connectToken = parsed.token;
    }
    connectError = null;
    connectSuccess = null;

    if (parsed.hubUrl && parsed.token) {
      parsedHint = "Filled Peer URL and invite token from pasted invite.";
    } else if (parsed.token) {
      parsedHint = "Filled invite token from pasted invite. Enter Peer URL.";
    } else {
      parsedHint = "Filled Peer URL from pasted invite.";
    }
    return true;
  }

  function handleQuickPaste(event: ClipboardEvent): void {
    const text = event.clipboardData?.getData("text") ?? "";
    if (!text) return;
    if (applyParsedInvite(text)) {
      event.preventDefault();
    }
  }

  function handleHubUrlInput(event: Event): void {
    const value = (event.currentTarget as HTMLInputElement).value;
    if (applyParsedInvite(value)) return;
    connectHubUrl = value;
    parsedHint = null;
    connectError = null;
  }

  function handleTokenInput(event: Event): void {
    const value = (event.currentTarget as HTMLInputElement).value;
    if (applyParsedInvite(value)) return;
    connectToken = value;
    parsedHint = null;
    connectError = null;
  }

  async function handleConnectSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (connecting || pinError) return;

    const hubUrl = connectHubUrl.trim().replace(/\/+$/, "");
    const token = connectToken.trim();
    const name = connectName.trim();
    if (!hubUrl || !token) return;

    connecting = true;
    connectError = null;
    connectSuccess = null;
    try {
      const result = await api.connectPeer({
        hubUrl,
        token,
        ...(connectPin !== undefined ? { pin: connectPin } : {}),
        ...(name ? { name } : {}),
      });
      clearInvite();
      connectName = "";
      const label = result.name || result.hubUrl;
      if (result.online) {
        connectSuccess = `Connected to ${label}.`;
      } else if (result.lastError) {
        connectSuccess = `Paired with ${label}; connecting in background (${result.lastError}).`;
      } else {
        connectSuccess = `Paired with ${label}; connecting in background...`;
      }
      await loadPeers();
      onPeersChanged?.();
    } catch (err) {
      connectError =
        err instanceof Error ? err.message : "Failed to connect to peer";
    } finally {
      connecting = false;
    }
  }

  function clearInvite(): void {
    connectHubUrl = "";
    connectToken = "";
    connectPin = undefined;
    parsedHint = null;
    connectError = null;
  }

  async function handleInviteSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (!canInvite) return;

    const name = invitePeerName.trim();
    const url = invitePublicUrl.trim();
    const pin = direct?.pin;

    generatingInvite = true;
    inviteError = null;
    try {
      const invite = await api.createPeerInvite({ name });
      generatedInvite = { ...invite, url, pin };
      copiedField = null;
      showCliFallback = false;
      invitePeerName = "";
    } catch (err) {
      inviteError =
        err instanceof Error ? err.message : "Failed to generate invite";
    } finally {
      generatingInvite = false;
    }
  }

  async function copyText(text: string, field: "code" | "cli"): Promise<void> {
    let copied = false;
    if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
      try {
        await navigator.clipboard.writeText(text);
        copied = true;
      } catch {
        copied = false;
      }
    }
    if (!copied && typeof document !== "undefined") {
      try {
        const textarea = document.createElement("textarea");
        textarea.value = text;
        textarea.setAttribute("readonly", "");
        textarea.style.position = "fixed";
        textarea.style.opacity = "0";
        const container = dialogEl ?? document.body;
        container.appendChild(textarea);
        textarea.focus();
        textarea.select();
        copied = document.execCommand("copy");
        textarea.remove();
      } catch {
        copied = false;
      }
    }
    if (copied) {
      copiedField = field;
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copiedField = null;
        copyTimer = null;
      }, 2000);
    }
  }

  async function handleRemovePeer(
    key: string,
    peerId: string,
    direction: "inbound" | "outbound",
    bindingId?: string,
  ): Promise<void> {
    if (removingKey) return;
    removingKey = key;
    removeError = null;
    try {
      await api.removePeer(peerId, direction, ...bindingId ? [bindingId] : []);
      confirmRemoveKey = null;
      await loadPeers();
      onPeersChanged?.();
    } catch (err) {
      removeError =
        err instanceof Error ? err.message : "Failed to remove peer";
    } finally {
      removingKey = null;
    }
  }
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-bg-scrim backdrop-blur-[1px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[85vh] w-full max-w-xl -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface shadow-modal"
    >
      <!-- Header -->
      <div class="flex items-start justify-between gap-3 border-b border-border-subtle px-5 py-4">
        <div>
          <Dialog.Title class="text-sm font-semibold text-text-primary">
            Nodes &amp; Peers
          </Dialog.Title>
          <Dialog.Description class="mt-0.5 text-xs text-text-muted">
            Pair ZAVOD instances for bidirectional session and node access.
          </Dialog.Description>
        </div>
        <div class="flex items-center gap-1">
          <Tooltip text="Refresh peers" placement="bottom">
            <Button
              variant="ghost"
              size="xs"
              class="w-7 px-0!"
              onclick={() => void loadPeers()}
              disabled={loadingPeers}
              aria-label="Refresh peers"
            >
              <RefreshCw class="h-3.5 w-3.5 {loadingPeers ? 'animate-spin' : ''}" />
            </Button>
          </Tooltip>
          <Dialog.Close
            bind:ref={closeButtonEl}
            class="rounded p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
            aria-label="Close"
          >
            <X class="h-4 w-4" />
          </Dialog.Close>
        </div>
      </div>

      <!-- Scrollable Body -->
      <div class="flex-1 space-y-5 overflow-y-auto px-5 py-4">
        <!-- Tabs -->
        <div>
          <div
            role="tablist"
            aria-label="Peer pairing actions"
            class="grid grid-cols-2 gap-1 rounded-md border border-border-subtle bg-bg-surface p-1"
          >
            <button
              type="button"
              role="tab"
              id="peers-tab-connect"
              aria-selected={activeTab === "connect"}
              aria-controls="peers-panel-connect"
              onclick={() => (activeTab = "connect")}
              class="inline-flex items-center justify-center gap-1.5 rounded px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer {activeTab === 'connect'
                ? 'bg-bg-active text-text-primary'
                : 'text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
            >
              <Link2 class="h-3.5 w-3.5" />
              Connect to another ZAVOD
            </button>
            <button
              type="button"
              role="tab"
              id="peers-tab-invite"
              aria-selected={activeTab === "invite"}
              aria-controls="peers-panel-invite"
              onclick={() => (activeTab = "invite")}
              class="inline-flex items-center justify-center gap-1.5 rounded px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer {activeTab === 'invite'
                ? 'bg-bg-active text-text-primary'
                : 'text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
            >
              <KeyRound class="h-3.5 w-3.5" />
              Invite another ZAVOD here
            </button>
          </div>

          {#if activeTab === "connect"}
            <div
              id="peers-panel-connect"
              role="tabpanel"
              aria-labelledby="peers-tab-connect"
              class="mt-3.5"
            >
              <form onsubmit={handleConnectSubmit} autocomplete="off" class="space-y-3">
              <p class="text-[0.6875rem] text-text-muted">
                Paste a <span class="font-mono text-text-secondary">zavod://join?...</span> invite code or CLI join command into either field to fill both automatically.
              </p>

              <div>
                <label
                  class="block text-[0.6875rem] font-medium text-text-secondary"
                  for="peer-connect-url"
                >
                  Peer URL
                </label>
                <input
                  id="peer-connect-url"
                  type="text"
                  value={connectHubUrl}
                  oninput={handleHubUrlInput}
                  onpaste={handleQuickPaste}
                  disabled={connecting}
                  autocomplete="off"
                  spellcheck="false"
                  placeholder="https://zavod.example.com"
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                />
              </div>

              <div>
                <label
                  class="block text-[0.6875rem] font-medium text-text-secondary"
                  for="peer-connect-token"
                >
                  Invite token
                </label>
                <input
                  id="peer-connect-token"
                  type="text"
                  value={connectToken}
                  oninput={handleTokenInput}
                  onpaste={handleQuickPaste}
                  disabled={connecting}
                  autocomplete="off"
                  spellcheck="false"
                  placeholder="Paste one-time token or zavod://join?..."
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                />
              </div>

              <div>
                <label
                  class="block text-[0.6875rem] font-medium text-text-secondary"
                  for="peer-connect-name"
                >
                  This node name (optional)
                </label>
                <input
                  id="peer-connect-name"
                  type="text"
                  bind:value={connectName}
                  disabled={connecting}
                  autocomplete="off"
                  placeholder={peersData?.localNode.name ?? "e.g. work-mac"}
                  class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                />
              </div>

              {#if connectPin !== undefined}
                <div class="flex items-center justify-between gap-2 text-[0.6875rem]">
                  {#if pinError}
                    <span role="alert" class="text-status-danger">{pinError}</span>
                  {:else}
                    <span role="status" class="text-text-secondary">
                      Peer key <code class="whitespace-nowrap">{connectPin.slice(0, 8)}…{connectPin.slice(-8)}</code>
                    </span>
                  {/if}
                  <Button type="button" variant="ghost" size="xs" class="shrink-0" disabled={connecting} onclick={clearInvite}>
                    Clear invite
                  </Button>
                </div>
              {:else if parsedHint}
                <p role="status" class="text-[0.6875rem] text-accent">
                  {parsedHint}
                </p>
              {/if}

              {#if connectError}
                <div
                  role="alert"
                  class="rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
                >
                  {connectError}
                </div>
              {/if}

              {#if connectSuccess}
                <div
                  role="status"
                  class="rounded-md border border-status-online/30 bg-status-online-soft px-3 py-2 text-xs text-status-online"
                >
                  {connectSuccess}
                </div>
              {/if}

              <div class="flex justify-end">
                <Button
                  type="submit"
                  variant="primary"
                  disabled={connecting || !!pinError || !connectHubUrl.trim() || !connectToken.trim()}
                >
                  <Link2 class="h-3.5 w-3.5" />
                  {connecting ? "Connecting..." : "Connect"}
                </Button>
              </div>
              </form>
            </div>
          {:else}
            <div
              id="peers-panel-invite"
              role="tabpanel"
              aria-labelledby="peers-tab-invite"
              class="mt-3.5 space-y-3"
            >
              <form onsubmit={handleInviteSubmit} autocomplete="off" class="space-y-3">
                {#if peersData?.direct}
                  <label class="flex cursor-pointer items-center gap-2 text-xs text-text-secondary">
                    <input
                      id="peer-invite-direct"
                      type="checkbox"
                      bind:checked={useDirect}
                      disabled={generatingInvite}
                      class="accent-accent"
                    />
                    Connect directly with this node’s key
                  </label>
                {/if}
                <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
                  <div>
                    <label
                      class="block text-[0.6875rem] font-medium text-text-secondary"
                      for="peer-invite-name"
                    >
                      Peer name
                    </label>
                    <input
                      id="peer-invite-name"
                      type="text"
                      bind:value={invitePeerName}
                      disabled={generatingInvite}
                      autocomplete="off"
                      placeholder="e.g. work-mac"
                      class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                    />
                  </div>

                  <div>
                    <label
                      class="block text-[0.6875rem] font-medium text-text-secondary"
                      for="peer-invite-url"
                    >
                      {direct ? "Direct URL of this node" : "Public URL of this node"}
                    </label>
                    <input
                      id="peer-invite-url"
                      type="text"
                      bind:value={invitePublicUrl}
                      disabled={generatingInvite}
                      autocomplete="off"
                      spellcheck="false"
                      placeholder="https://zavod.example.com"
                      class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
                    />
                  </div>
                </div>

                <p class="text-[0.6875rem] text-text-muted">
                  {#if invitePinError}
                    <span class="text-status-danger">{invitePinError}</span>
                  {:else if inviteAddress === "local"}
                    This address only works for two instances on the same machine.
                  {:else if direct}
                    Use a LAN or VPN address the other node can reach. The invite includes this node’s key fingerprint.
                  {:else}
                    Use an HTTPS address the other node can reach.
                    {#if !peersData?.direct}
                      No certificate? Start this node with <code class="whitespace-nowrap">--peer-listen 192.168.1.4:7444</code> using its own LAN or VPN address.
                    {/if}
                  {/if}
                </p>

                {#if inviteError}
                  <div
                    role="alert"
                    class="rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
                  >
                    {inviteError}
                  </div>
                {/if}

                <div class="flex justify-end">
                  <Button
                    type="submit"
                    variant="primary"
                    disabled={!canInvite}
                  >
                    <KeyRound class="h-3.5 w-3.5" />
                    {generatingInvite ? "Generating..." : "Generate invite"}
                  </Button>
                </div>
              </form>

              {#if generatedInvite}
                {@const { url, token, pin, name } = generatedInvite}
                {@const code = formatInviteCode(url, token, pin)}
                {@const cli = formatJoinCliCommand(url, token, name, pin)}
                <div class="space-y-2.5 rounded-md border border-border-default bg-bg-surface p-3">
                  <div class="flex flex-wrap items-center justify-between gap-2">
                    <div class="flex items-center gap-1.5">
                      <span class="text-xs font-medium text-text-primary">
                        Invite for {generatedInvite.name}
                      </span>
                      <Badge tone="accent">one-time</Badge>
                    </div>
                    <Tooltip text={generatedInvite.expiresAt} placement="top">
                      <span class="text-[0.6875rem] text-text-muted">
                        Expires {formatTimestamp(generatedInvite.expiresAt)}
                      </span>
                    </Tooltip>
                  </div>

                  <p class="break-all font-mono text-[0.6875rem] text-text-muted">
                    {url}{#if pin} · {pin.slice(0, 8)}…{pin.slice(-8)}{/if}
                  </p>
                  <div class="flex items-center gap-1.5">
                    <code
                      data-testid="generated-invite-code"
                      class="min-w-0 flex-1 overflow-x-auto rounded border border-border-subtle bg-bg-code px-2.5 py-1.5 font-mono text-[0.6875rem] whitespace-nowrap text-text-primary select-all"
                    >
                      {code}
                    </code>
                    <Button
                      variant="secondary"
                      size="xs"
                      onclick={() => void copyText(code, "code")}
                    >
                      {#if copiedField === "code"}
                        <Check class="h-3 w-3 text-status-online" />
                        Copied!
                      {:else}
                        <Copy class="h-3 w-3" />
                        Copy
                      {/if}
                    </Button>
                  </div>

                  <div class="pt-0.5">
                    <button
                      type="button"
                      onclick={() => (showCliFallback = !showCliFallback)}
                      class="inline-flex items-center gap-1 text-[0.6875rem] text-text-muted hover:text-text-secondary cursor-pointer"
                    >
                      {#if showCliFallback}
                        <ChevronDown class="h-3 w-3" />
                        Hide CLI command
                      {:else}
                        <ChevronRight class="h-3 w-3" />
                        CLI fallback command
                      {/if}
                    </button>

                    {#if showCliFallback}
                      <div class="mt-2 flex items-center gap-1.5">
                        <code
                          data-testid="generated-cli-command"
                          class="min-w-0 flex-1 overflow-x-auto rounded border border-border-subtle bg-bg-code px-2.5 py-1.5 font-mono text-[0.6875rem] whitespace-nowrap text-text-secondary select-all"
                        >
                          {cli}
                        </code>
                        <Button
                          variant="ghost"
                          size="xs"
                          onclick={() => void copyText(cli, "cli")}
                        >
                          {#if copiedField === "cli"}
                            <Check class="h-3 w-3 text-status-online" />
                            Copied!
                          {:else}
                            <Copy class="h-3 w-3" />
                            Copy
                          {/if}
                        </Button>
                      </div>
                    {/if}
                  </div>
                </div>
              {/if}
            </div>
          {/if}
        </div>

        <!-- Connected & Paired Nodes -->
        <section class="space-y-2.5 border-t border-border-subtle pt-4">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-xs font-semibold text-text-primary">
              Connected &amp; paired nodes
            </h3>
            {#if peersData?.localNode}
              <Tooltip
                text="Local node ID: {peersData.localNode.nodeId} ({peersData.localNode.role})"
                placement="bottom"
              >
                <Badge tone="neutral" mono>
                  <Server class="h-2.5 w-2.5" />
                  This node: {peersData.localNode.name} ({shortId(peersData.localNode.nodeId)})
                </Badge>
              </Tooltip>
            {/if}
          </div>

          {#if loadError}
            <div
              role="alert"
              class="flex items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
            >
              <span>{loadError}</span>
              <Button variant="ghost" size="xs" onclick={() => void loadPeers()}>
                Retry
              </Button>
            </div>
          {/if}

          {#if removeError}
            <div
              role="alert"
              class="rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
            >
              {removeError}
            </div>
          {/if}

          {#if loadingPeers && !peersData}
            <div class="rounded-md border border-border-subtle bg-bg-surface/60 px-3 py-5 text-center text-xs text-text-muted">
              Loading peers...
            </div>
          {:else if totalPeers === 0}
            <div class="rounded-md border border-border-subtle bg-bg-surface/60 px-3 py-5 text-center text-xs text-text-muted">
              No peers connected or paired yet.
            </div>
          {:else}
            <div class="space-y-2">
              {#each outboundPeers as peer (peer.id)}
                {@const rowKey = `outbound:${peer.id}:${peer.bindingId ?? ""}`}
                {@const busy = removingKey === rowKey}
                <div
                  data-testid="peer-row-outbound"
                  class="rounded-md border border-border-subtle bg-bg-surface px-3 py-2.5"
                >
                  <div class="flex flex-wrap items-start justify-between gap-2">
                    <div class="min-w-0 flex-1 space-y-1">
                      <div class="flex flex-wrap items-center gap-1.5">
                        <span class="truncate text-xs font-medium text-text-primary">
                          {peer.name || peer.hubNodeId || peer.hubUrl}
                        </span>
                        <Badge tone="accent">
                          <ArrowUpRight class="h-2.5 w-2.5" />
                          outbound
                        </Badge>
                        <Badge tone={peer.online ? "online" : "danger"}>
                          {peer.online ? "online" : "offline"}
                        </Badge>
                      </div>
                      <Tooltip text={peer.hubUrl} placement="top" class="max-w-full">
                        <p class="truncate font-mono text-[0.6875rem] text-text-muted">
                          {peer.hubUrl}
                        </p>
                      </Tooltip>
                      {#if !peer.online && peer.lastError}
                        <p class="flex items-center gap-1 text-[0.6875rem] text-status-warning">
                          <AlertTriangle class="h-3 w-3 shrink-0" />
                          <span class="break-words">{peer.lastError}</span>
                        </p>
                      {/if}
                    </div>

                    <div class="flex shrink-0 items-center gap-1">
                      {#if confirmRemoveKey === rowKey}
                        <div class="inline-flex items-center gap-1 rounded border border-status-danger/35 bg-status-danger-soft px-1.5 py-0.5">
                          <Button
                            variant="danger"
                            size="xs"
                            disabled={busy}
                            onclick={() =>
                              void handleRemovePeer(rowKey, peer.id, "outbound", peer.bindingId)}
                          >
                            {busy ? "..." : "Confirm"}
                          </Button>
                          <Button
                            variant="ghost"
                            size="xs"
                            disabled={busy}
                            onclick={() => (confirmRemoveKey = null)}
                          >
                            Cancel
                          </Button>
                        </div>
                      {:else}
                        <Button
                          variant="ghost"
                          size="xs"
                          disabled={removingKey !== null}
                          onclick={() => {
                            removeError = null;
                            confirmRemoveKey = rowKey;
                          }}
                        >
                          Disconnect
                        </Button>
                      {/if}
                    </div>
                  </div>
                </div>
              {/each}

              {#each inboundPeers as peer (peer.peerId)}
                {@const rowKey = `inbound:${peer.peerId}:${peer.bindingId ?? ""}`}
                {@const busy = removingKey === rowKey}
                <div
                  data-testid="peer-row-inbound"
                  class="rounded-md border border-border-subtle bg-bg-surface px-3 py-2.5"
                >
                  <div class="flex flex-wrap items-start justify-between gap-2">
                    <div class="min-w-0 flex-1 space-y-1">
                      <div class="flex flex-wrap items-center gap-1.5">
                        <span class="truncate text-xs font-medium text-text-primary">
                          {peer.name || peer.peerId}
                        </span>
                        <Badge tone="neutral">
                          <ArrowDownLeft class="h-2.5 w-2.5" />
                          inbound
                        </Badge>
                        <Badge tone={peer.online ? "online" : "danger"}>
                          {peer.online ? "online" : "offline"}
                        </Badge>
                      </div>
                      <div class="flex flex-wrap items-center gap-2 text-[0.6875rem] text-text-muted">
                        <Tooltip text={peer.peerId} placement="top">
                          <span class="font-mono">
                            {shortId(peer.peerId)}
                          </span>
                        </Tooltip>
                        {#if peer.lastSeenAt}
                          <Tooltip text={peer.lastSeenAt} placement="top">
                            <span>
                              Last seen {formatTimestamp(peer.lastSeenAt)}
                            </span>
                          </Tooltip>
                        {/if}
                      </div>
                    </div>

                    <div class="flex shrink-0 items-center gap-1">
                      {#if confirmRemoveKey === rowKey}
                        <div class="inline-flex items-center gap-1 rounded border border-status-danger/35 bg-status-danger-soft px-1.5 py-0.5">
                          <Button
                            variant="danger"
                            size="xs"
                            disabled={busy}
                            onclick={() =>
                              void handleRemovePeer(rowKey, peer.peerId, "inbound", peer.bindingId)}
                          >
                            {busy ? "..." : "Confirm"}
                          </Button>
                          <Button
                            variant="ghost"
                            size="xs"
                            disabled={busy}
                            onclick={() => (confirmRemoveKey = null)}
                          >
                            Cancel
                          </Button>
                        </div>
                      {:else}
                        <Button
                          variant="ghost"
                          size="xs"
                          disabled={removingKey !== null}
                          onclick={() => {
                            removeError = null;
                            confirmRemoveKey = rowKey;
                          }}
                        >
                          Revoke
                        </Button>
                      {/if}
                    </div>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        </section>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
