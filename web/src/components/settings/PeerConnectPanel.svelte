<script lang="ts">
  import type { PeersListResponse, ZavodApi } from "../../lib/api.js";
  import { directInviteError, parseInviteInput } from "../../lib/peerInvite.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import PeerInviteForm from "./PeerInviteForm.svelte";

  interface Props {
    api: ZavodApi;
    peersData: PeersListResponse | null;
    localLabel: string;
    isPhone?: boolean;
    onConnected: () => Promise<void> | void;
    onClose: () => void;
  }

  let {
    api,
    peersData,
    localLabel,
    isPhone = false,
    onConnected,
    onClose,
  }: Props = $props();

  type PanelTab = "connect" | "invite";

  const tabOptions: readonly SegmentedOption<PanelTab>[] = [
    { value: "connect", label: "Подключиться к узлу", testId: "settings-peers-connect-tab" },
    { value: "invite", label: "Пригласить узел", testId: "settings-peers-invite-tab" },
  ];

  let activeTab = $state<PanelTab>("connect");

  // Connect form
  let connectRaw = $state("");
  let connectUrl = $state("");
  let connectToken = $state("");
  let connectName = $state("");
  let connectPin = $state("");
  let connectNotice = $state<string | null>(null);
  let connectError = $state<string | null>(null);
  let connecting = $state(false);

  function applyQuickPaste(raw: string): void {
    const trimmed = raw.trim();
    if (!trimmed) return;
    const parsed = parseInviteInput(trimmed);
    if (!parsed) {
      connectError =
        "Не удалось распознать приглашение. Вставьте zavod://join или команду zavod peer join.";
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
    if (connecting) return;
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
      await onConnected();
      onClose();
    } catch (err) {
      connectError =
        err instanceof Error && err.message
          ? err.message
          : "Не удалось подключиться к узлу.";
    } finally {
      connecting = false;
    }
  }
</script>

<div
  data-testid="settings-peer-connect-panel"
  class="space-y-4 rounded-lg border border-border-default bg-bg-surface p-4"
>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <SegmentedControl
      options={tabOptions}
      value={activeTab}
      ariaLabel="Способ подключения узла"
      {isPhone}
      onChange={(next) => (activeTab = next)}
    />
    <button
      type="button"
      aria-label="Закрыть панель подключения"
      onclick={onClose}
      class="inline-flex items-center justify-center rounded text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
        ? 'h-11 w-11 -mr-2'
        : 'h-7 w-7'}"
    >
      <Icon name="x" size={14} />
    </button>
  </div>

  {#if activeTab === "connect"}
    <form onsubmit={(e) => void handleConnectSubmit(e)} class="space-y-3">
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
          placeholder="zavod://join?… или zavod peer join …"
          class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
            ? 'min-h-[44px] text-base'
            : ''}"
        />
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

      <Button
        type="submit"
        variant="primary"
        size="sm"
        disabled={connecting || !connectUrl.trim() || !connectToken.trim()}
      >
        {connecting ? "Подключение…" : "Подключить узел"}
      </Button>
    </form>
  {:else}
    <PeerInviteForm {api} {peersData} {localLabel} {isPhone} />
  {/if}
</div>
