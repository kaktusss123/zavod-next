<script lang="ts">
  import AlertTriangle from "lucide-svelte/icons/triangle-alert";
  import RefreshCw from "lucide-svelte/icons/refresh-cw";
  import ShieldAlert from "lucide-svelte/icons/shield-alert";
  import WifiOff from "lucide-svelte/icons/wifi-off";
  import X from "lucide-svelte/icons/x";
  import type { ResyncReason, Stream } from "../../gen/client.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    nodeName: string;
    nodeOnline: boolean;
    hasUncertain: boolean;
    resyncing: boolean;
    lastResyncReason: ResyncReason | null;
    sandboxRestartRequired: boolean;
    integrationRestartRequired?: boolean;
    restarting: boolean;
    restartError: string | null;
    pendingSubagentDialogs?: readonly Stream[];
    onOpenSubagentDialog?: (streamId: string) => void;
    onRestart?: () => void;
    onDismissIntegrationRestart?: () => void;
    onResync?: () => void;
    onOpenWorkspace?: () => void;
  }

  let {
    nodeName,
    nodeOnline,
    hasUncertain,
    resyncing,
    lastResyncReason,
    sandboxRestartRequired,
    integrationRestartRequired = false,
    restarting,
    restartError,
    pendingSubagentDialogs = [],
    onOpenSubagentDialog,
    onRestart,
    onDismissIntegrationRestart,
    onResync,
    onOpenWorkspace,
  }: Props = $props();
</script>

{#if !nodeOnline || hasUncertain || resyncing || sandboxRestartRequired || integrationRestartRequired || restarting || restartError || pendingSubagentDialogs.length > 0}
<div class="zavod-column-track pt-2">
  <div class="zavod-column-shell space-y-1.5">
  {#if pendingSubagentDialogs.length > 0}
    {#each pendingSubagentDialogs as sub (sub.id)}
      <div
        role="status"
        data-testid="subagent-pending-dialog-banner"
        data-stream-id={sub.id}
        class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border border-[#ffc658]/30 bg-[#ffc658]/12 px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#ffdf9f]"
      >
        <div class="flex min-w-0 flex-1 basis-52 items-center gap-2">
          <AlertTriangle class="h-3.5 w-3.5 shrink-0 text-[#ffc658]" />
          <span class="min-w-0 truncate">
            Субагент «<strong class="font-medium">{sub.title || sub.id.slice(-8)}</strong>» ждёт подтверждения
          </span>
        </div>
        {#if onOpenSubagentDialog}
          <Button
            variant="warning"
            size="xs"
            data-testid="subagent-pending-dialog-open-btn"
            onclick={() => onOpenSubagentDialog(sub.id)}
          >
            Открыть →
          </Button>
        {/if}
      </div>
    {/each}
  {/if}

  {#if !nodeOnline}
    <div
      role="status"
      class="flex items-center justify-between gap-2 rounded-[0.5rem] border border-[#ffdf9f]/20 bg-[#433720] px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#ffdf9f]"
    >
      <div class="flex items-center gap-2">
        <WifiOff class="h-3.5 w-3.5 shrink-0" />
        <span>
          Node <strong class="font-medium">{nodeName}</strong> is offline (<code>node_offline</code>).
          Viewing cached state in read-only mode until it reconnects.
        </span>
      </div>
    </div>
  {/if}

  {#if hasUncertain}
    <div
      role="alert"
      data-testid="active-uncertain-banner"
      class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border border-[#d6b996]/35 bg-[#d6b996]/14 px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#d6b996]"
    >
      <div class="flex min-w-0 flex-1 basis-52 items-start gap-2">
        <AlertTriangle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere]">
          При отправке возникла неопределённость. Сверьте последние отметки в ленте и очереди. Автоматического повтора нет.
        </span>
      </div>
      {#if onResync && nodeOnline}
        <Button variant="ghost" size="xs" data-testid="active-uncertain-resync-btn" onclick={onResync}>
          <RefreshCw class="h-3 w-3" />
          Сверить
        </Button>
      {/if}
    </div>
  {/if}

  {#if resyncing}
    <div
      role="status"
      class="flex items-center gap-2 rounded-[0.5rem] border border-[rgba(240,236,224,0.1)] bg-[#181816] px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#94c7f2]"
    >
      <RefreshCw class="h-3.5 w-3.5 shrink-0 animate-spin" />
      <span>
        Сверяем снимок сессии{lastResyncReason ? ` (${lastResyncReason})` : ""}…
      </span>
    </div>
  {/if}

  {#if restartError}
    <div role="alert" class="rounded-[0.5rem] border border-[#ef6b60]/35 bg-[#ef6b60]/14 px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#ef6b60]">
      Не удалось перезапустить процесс сессии. {restartError}
    </div>
  {/if}

  {#if sandboxRestartRequired || integrationRestartRequired || restarting}
    <div
      role="status"
      data-testid={integrationRestartRequired && !sandboxRestartRequired ? "integration-restart-banner" : undefined}
      class="flex flex-wrap items-center justify-between gap-2 rounded-[0.5rem] border border-[#ffdf9f]/20 bg-[#433720] px-3 py-1.5 text-[0.8125rem] leading-[1.125rem] text-[#ffdf9f]"
    >
      <div class="flex min-w-0 flex-1 basis-52 items-center gap-2">
        <ShieldAlert class="h-3.5 w-3.5 shrink-0" />
        <span>
          {#if restarting}
            {sandboxRestartRequired
              ? "Перезапускаем процесс агента для нового состава проектов…"
              : "Перезапускаем процесс агента…"}
          {:else if sandboxRestartRequired}
            Состав проектов изменился — перезапустите процесс агента, чтобы открыть доступ к новым папкам.
          {:else}
            Подключена интеграция — перезапустите процесс агента, чтобы открыть доступ к новым инструментам.
          {/if}
        </span>
      </div>
      <div class="flex items-center gap-1">
        {#if onRestart && !restarting}
          <Button
            variant="warning"
            size="xs"
            data-testid="status-banner-restart-btn"
            onclick={onRestart}
          >
            <RefreshCw class="h-3 w-3" />
            Перезапустить процесс
          </Button>
        {/if}
        {#if sandboxRestartRequired && onOpenWorkspace}
          <Button variant="ghost" size="xs" onclick={onOpenWorkspace}>Проекты</Button>
        {/if}
        {#if integrationRestartRequired && !sandboxRestartRequired && !restarting && onDismissIntegrationRestart}
          <Button
            variant="ghost"
            size="xs"
            aria-label="Скрыть уведомление о перезапуске"
            onclick={onDismissIntegrationRestart}
          >
            <X class="h-3 w-3" />
          </Button>
        {/if}
      </div>
    </div>
  {/if}
  </div>
</div>
{/if}
