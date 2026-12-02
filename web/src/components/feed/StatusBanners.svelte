<script lang="ts">
  import { AlertTriangle, RefreshCw, ShieldAlert, WifiOff } from "lucide-svelte";
  import type { ResyncReason } from "../../gen/client.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    nodeName: string;
    nodeOnline: boolean;
    hasUncertain: boolean;
    resyncing: boolean;
    lastResyncReason: ResyncReason | null;
    sandboxRestartRequired: boolean;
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
    onResync,
    onOpenWorkspace,
  }: Props = $props();
</script>

<div class="space-y-1.5 px-4 pt-2">
  {#if !nodeOnline}
    <div
      role="status"
      class="flex items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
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
      class="flex items-center justify-between gap-2 rounded-md border border-status-uncertain/35 bg-status-uncertain-soft px-3 py-2 text-xs text-status-uncertain"
    >
      <div class="flex items-center gap-2">
        <AlertTriangle class="h-3.5 w-3.5 shrink-0" />
        <span>
          Uncertain delivery detected in this session. Automatic silent retry is disabled — inspect the last command or retry explicitly with the preserved command ID.
        </span>
      </div>
      {#if onResync && nodeOnline}
        <Button variant="ghost" size="xs" onclick={onResync}>
          <RefreshCw class="h-3 w-3" />
          Resync
        </Button>
      {/if}
    </div>
  {/if}

  {#if resyncing}
    <div
      role="status"
      class="flex items-center gap-2 rounded-md border border-accent/30 bg-accent-soft px-3 py-1.5 text-xs text-accent"
    >
      <RefreshCw class="h-3.5 w-3.5 shrink-0 animate-spin" />
      <span>
        Resyncing session snapshot{lastResyncReason ? ` (${lastResyncReason})` : ""}...
      </span>
    </div>
  {/if}

  {#if sandboxRestartRequired}
    <div
      role="status"
      class="flex items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-3 py-1.5 text-xs text-status-warning"
    >
      <div class="flex items-center gap-2">
        <ShieldAlert class="h-3.5 w-3.5 shrink-0" />
        <span>
          Project sandbox changed while CLI is running — restart active process for updated write access.
        </span>
      </div>
      {#if onOpenWorkspace}
        <Button variant="warning" size="xs" onclick={onOpenWorkspace}>
          Workspace
        </Button>
      {/if}
    </div>
  {/if}
</div>
