<script lang="ts">
  import { formatLocalPreferenceValue } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import type { PendingResetPreview } from "./types.js";

  interface Props {
    preview: PendingResetPreview;
    onConfirm: () => void;
    onCancel: () => void;
  }

  let { preview, onConfirm, onCancel }: Props = $props();
</script>

<div
  data-testid="settings-reset-preview"
  class="rounded-lg border border-status-warning/35 bg-status-warning-soft/50 p-3.5 text-xs"
>
  <div class="font-medium text-text-primary">{preview.title}</div>
  <ul class="mt-2 space-y-1 text-text-secondary">
    {#each preview.changes as change (change.field)}
      <li>
        {change.label}:
        <span class="text-text-muted">
          {formatLocalPreferenceValue(change.field, change.previousValue)}
        </span>
        →
        <span class="font-medium text-text-primary">
          {formatLocalPreferenceValue(change.field, change.nextValue)}
        </span>
      </li>
    {/each}
  </ul>
  <div class="mt-3 flex flex-wrap gap-2">
    <Button
      variant="warning"
      size="sm"
      data-testid="settings-reset-confirm-btn"
      onclick={onConfirm}
    >
      Сбросить по умолчанию
    </Button>
    <Button
      variant="secondary"
      size="sm"
      data-testid="settings-reset-cancel-btn"
      onclick={onCancel}
    >
      Отмена
    </Button>
  </div>
</div>
