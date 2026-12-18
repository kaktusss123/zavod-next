<script lang="ts">
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    storageError: string | null;
    serverSyncConflict: boolean;
    serverSyncError: string | null;
    undoConflictNotice: string | null;
    onReloadNodeSettings: () => void;
    onDismissUndoConflict: () => void;
  }

  let {
    storageError,
    serverSyncConflict,
    serverSyncError,
    undoConflictNotice,
    onReloadNodeSettings,
    onDismissUndoConflict,
  }: Props = $props();
</script>

{#if storageError}
  <div
    role="alert"
    class="mx-4 mt-3 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
  >
    {storageError}
  </div>
{/if}

{#if serverSyncConflict || serverSyncError}
  <div
    role="alert"
    class="mx-4 mt-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
  >
    <span>{serverSyncError ?? "Конфликт синхронизации настроек с узлом."}</span>
    <Button variant="secondary" size="xs" onclick={onReloadNodeSettings}>
      Обновить с узла
    </Button>
  </div>
{/if}

{#if undoConflictNotice}
  <div
    role="alert"
    data-testid="settings-undo-conflict-alert"
    class="mx-4 mt-3 flex items-center justify-between gap-2 rounded-lg border border-status-warning/35 bg-status-warning-soft/50 px-3.5 py-2 text-xs text-text-primary sm:mx-6"
  >
    <span>{undoConflictNotice}</span>
    <button
      type="button"
      aria-label="Закрыть предупреждение"
      onclick={onDismissUndoConflict}
      class="text-text-muted hover:text-text-primary cursor-pointer"
    >
      <Icon name="x" size={13} />
    </button>
  </div>
{/if}
