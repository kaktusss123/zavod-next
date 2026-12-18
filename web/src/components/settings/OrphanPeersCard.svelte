<script lang="ts">
  import type { InboundPeerInfo, OutboundPeerInfo, ZavodApi } from "../../lib/api.js";
  import Button from "../ui/Button.svelte";
  import SettingsSection from "./SettingsSection.svelte";

  interface Props {
    api: ZavodApi;
    outbound: readonly OutboundPeerInfo[];
    inbound: readonly InboundPeerInfo[];
    onPeersChanged: () => Promise<void> | void;
  }

  let { api, outbound, inbound, onPeersChanged }: Props = $props();

  let confirmOrphan = $state<{
    readonly dir: "outbound" | "inbound";
    readonly peerId: string;
    readonly bindingId?: string;
  } | null>(null);
  let removing = $state(false);
  let removeError = $state<string | null>(null);

  async function removeOrphanPeer(): Promise<void> {
    if (!confirmOrphan || removing) return;
    removing = true;
    removeError = null;
    try {
      await api.removePeer(confirmOrphan.peerId, confirmOrphan.dir, confirmOrphan.bindingId);
      confirmOrphan = null;
      await onPeersChanged();
    } catch (err) {
      removeError =
        err instanceof Error && err.message ? err.message : "Не удалось разорвать подключение.";
    } finally {
      removing = false;
    }
  }
</script>

<SettingsSection title="Другие подключения" testId="settings-orphan-peers-section">
  {#each outbound as peer (peer.id || peer.bindingId || peer.hubUrl)}
    {@const targetId = peer.id || peer.hubNodeId || peer.peerId || ""}
    {@const confirming =
      confirmOrphan?.dir === "outbound" &&
      confirmOrphan.peerId === targetId &&
      confirmOrphan.bindingId === peer.bindingId}
    <div class="space-y-2 px-4 py-3 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="min-w-0">
          <div class="font-medium text-text-primary">
            {peer.name || peer.hubNodeId || peer.hubUrl}
          </div>
          <div class="break-all font-mono text-text-muted">{peer.hubUrl}</div>
        </div>
        <Button
          variant="secondary"
          size="sm"
          onclick={() => {
            removeError = null;
            confirmOrphan = { dir: "outbound", peerId: targetId, bindingId: peer.bindingId };
          }}
        >
          Отключить
        </Button>
      </div>
      {#if confirming}
        <div class="rounded-md border border-status-danger/35 bg-status-danger-soft/45 p-2.5">
          <div class="text-text-primary">Отключить связь с {peer.name || peer.hubUrl}?</div>
          {#if removeError}
            <div role="alert" class="mt-1 text-status-danger">{removeError}</div>
          {/if}
          <div class="mt-2 flex gap-2">
            <Button variant="danger" size="xs" disabled={removing} onclick={() => void removeOrphanPeer()}>
              Подтвердить отключение
            </Button>
            <Button variant="secondary" size="xs" onclick={() => (confirmOrphan = null)}>
              Отмена
            </Button>
          </div>
        </div>
      {/if}
    </div>
  {/each}

  {#each inbound as peer (peer.peerId)}
    {@const confirming =
      confirmOrphan?.dir === "inbound" && confirmOrphan.peerId === peer.peerId}
    <div class="space-y-2 px-4 py-3 text-xs">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="min-w-0">
          <div class="font-medium text-text-primary">{peer.name || peer.peerId}</div>
          <div class="font-mono text-text-faint">{peer.peerId.slice(0, 8)}</div>
        </div>
        <Button
          variant="secondary"
          size="sm"
          onclick={() => {
            removeError = null;
            confirmOrphan = { dir: "inbound", peerId: peer.peerId, bindingId: peer.bindingId };
          }}
        >
          Отозвать доступ
        </Button>
      </div>
      {#if confirming}
        <div class="rounded-md border border-status-danger/35 bg-status-danger-soft/45 p-2.5">
          <div class="text-text-primary">Отозвать доступ для {peer.name || peer.peerId}?</div>
          {#if removeError}
            <div role="alert" class="mt-1 text-status-danger">{removeError}</div>
          {/if}
          <div class="mt-2 flex gap-2">
            <Button variant="danger" size="xs" disabled={removing} onclick={() => void removeOrphanPeer()}>
              Подтвердить отзыв
            </Button>
            <Button variant="secondary" size="xs" onclick={() => (confirmOrphan = null)}>
              Отмена
            </Button>
          </div>
        </div>
      {/if}
    </div>
  {/each}
</SettingsSection>
