<script lang="ts">
  import { untrack } from "svelte";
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
  } from "../../lib/peerInvite.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Switch from "../ui/Switch.svelte";

  interface Props {
    api: ZavodApi;
    peersData: PeersListResponse | null;
    localLabel: string;
    isPhone?: boolean;
  }

  let { api, peersData, localLabel, isPhone = false }: Props = $props();

  let inviteUseDirect = $state(false);
  let inviteName = $state("");
  let inviteUrl = $state(typeof window !== "undefined" ? window.location.origin : "");
  let inviteError = $state<string | null>(null);
  let generatingInvite = $state(false);
  let generatedInvite = $state<CreatePeerInviteResponse | null>(null);
  let generatedCode = $state("");
  let generatedCli = $state("");
  let cliOpen = $state(false);
  let copiedKind = $state<"code" | "cli" | null>(null);
  let initializedFromPeers = false;
  let userEdited = false;

  const hasDirectListener = $derived(Boolean(peersData?.direct));
  const inviteAddrKind = $derived(inviteAddressKind(inviteUrl));

  function defaultInviteUrl(data: PeersListResponse | null, useDirect: boolean): string {
    if (useDirect && data?.direct?.url) return data.direct.url;
    if (data?.publicUrl) return data.publicUrl;
    if (typeof window !== "undefined") return window.location.origin;
    return "";
  }

  $effect(() => {
    const data = peersData;
    if (!data) return;
    untrack(() => {
      if (initializedFromPeers) return;
      initializedFromPeers = true;
      if (userEdited) return;
      const useDirect = Boolean(data.direct);
      inviteUseDirect = useDirect;
      inviteUrl = defaultInviteUrl(data, useDirect);
    });
  });

  async function handleInviteSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (generatingInvite) return;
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
</script>

<form onsubmit={(e) => void handleInviteSubmit(e)} class="space-y-3">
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
          userEdited = true;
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
        oninput={() => {
          userEdited = true;
        }}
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

  <Button
    type="submit"
    variant="primary"
    size="sm"
    disabled={generatingInvite || !inviteName.trim()}
  >
    {generatingInvite ? "Создание…" : "Создать приглашение"}
  </Button>

  {#if generatedInvite && generatedCode}
    <div class="space-y-2 rounded-md border border-status-online/30 bg-status-online-soft/35 p-3">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <span class="text-xs font-medium text-text-primary">
          Одноразовая ссылка приглашения готова
        </span>
        <Button variant="secondary" size="xs" onclick={() => void copyInvite("code")}>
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
          <Button variant="secondary" size="xs" onclick={() => void copyInvite("cli")}>
            {copiedKind === "cli" ? "Скопировано" : "Копировать команду"}
          </Button>
        </div>
      {/if}
    </div>
  {/if}
</form>
