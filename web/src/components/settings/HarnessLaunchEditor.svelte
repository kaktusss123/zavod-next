<script lang="ts">
  import type { Schemas } from "../../gen/client.js";
  import {
    formatLaunchCommand,
    formatLaunchEnv,
    parseLaunchCommand,
    parseLaunchEnv,
  } from "../../lib/harnessLaunch.js";
  import Button from "../ui/Button.svelte";

  type HarnessLaunchEntry = Schemas["HarnessLaunchEntry"];

  interface Props {
    harness: string;
    nodeDisplayName: string;
    isOnline: boolean;
    isPhone?: boolean;
    entry: HarnessLaunchEntry;
    launchSummaryText: string;
    launchLoaded: boolean;
    launchLoading: boolean;
    launchLoadError: string | null;
    launchReadOnly: boolean;
    cmdDraft: string;
    envDraft: string;
    saving: boolean;
    anySaving: boolean;
    saveError: string | null;
    highlighted?: boolean;
    onCmdChange: (next: string) => void;
    onEnvChange: (next: string) => void;
    onSave: () => void;
    onDiscard: () => void;
    onClear: () => void;
    onRetryLoad: () => void;
  }

  let {
    harness,
    nodeDisplayName,
    isOnline,
    isPhone = false,
    entry,
    launchSummaryText,
    launchLoaded,
    launchLoading,
    launchLoadError,
    launchReadOnly,
    cmdDraft,
    envDraft,
    saving,
    anySaving,
    saveError,
    highlighted = false,
    onCmdChange,
    onEnvChange,
    onSave,
    onDiscard,
    onClear,
    onRetryLoad,
  }: Props = $props();

  const cmdParsed = $derived(parseLaunchCommand(cmdDraft));
  const envParsed = $derived(parseLaunchEnv(envDraft));
  const savedCmdText = $derived(formatLaunchCommand(entry.command));
  const savedEnvText = $derived(formatLaunchEnv(entry.env));
  const draftDirty = $derived(cmdDraft !== savedCmdText || envDraft !== savedEnvText);
  const configured = $derived(
    (entry.command?.length ?? 0) > 0 || Object.keys(entry.env ?? {}).length > 0,
  );
  const validationError = $derived(
    (!cmdParsed.ok ? cmdParsed.error : null) ??
      (!envParsed.ok ? envParsed.error : null),
  );
</script>

<div
  data-testid="harness-launch-section"
  data-setting-field="nodes.harnessLaunch"
  class="space-y-3 {highlighted
    ? 'rounded-md ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-panel'
    : ''}"
>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-baseline gap-2">
      <span class="text-xs font-medium text-text-secondary">Запуск и окружение</span>
      {#if !launchLoadError && !(isOnline && (!launchLoaded || launchLoading))}
        <span class="font-mono text-[0.6875rem] text-text-muted [overflow-wrap:anywhere]">
          {launchSummaryText}
        </span>
      {/if}
    </div>
    {#if launchLoadError}
      <Button
        variant="secondary"
        size="xs"
        data-testid="harness-launch-retry-btn"
        onclick={onRetryLoad}
      >
        Повторить
      </Button>
    {/if}
  </div>

  {#if launchLoadError}
    <div
      role="alert"
      data-testid="harness-launch-load-error"
      class="rounded-md border border-status-danger/35 bg-status-danger-soft/50 px-3 py-2 text-xs text-status-danger"
    >
      {launchLoadError}
    </div>
  {:else if isOnline && (!launchLoaded || launchLoading)}
    <div
      role="status"
      data-testid="harness-launch-loading"
      class="text-xs text-text-muted"
    >
      Загрузка настроек запуска…
    </div>
  {:else}
    <div class="space-y-3">
      <div class="space-y-1">
        <label
          for="zavod-launch-cmd-{harness}"
          class="block text-xs text-text-muted"
        >
          Команда запуска (обёртка или аргументы)
        </label>
        <input
          id="zavod-launch-cmd-{harness}"
          type="text"
          value={cmdDraft}
          oninput={(e) => onCmdChange((e.currentTarget as HTMLInputElement).value)}
          disabled={launchReadOnly || anySaving}
          data-testid="harness-launch-command-{harness}"
          placeholder="{entry.defaultBinary || harness} — без обёртки"
          class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!cmdParsed.ok
            ? 'border-status-danger'
            : 'border-border-default'} {isPhone ? 'min-h-[44px] text-base' : ''}"
        />
        {#if !cmdParsed.ok}
          <div
            role="alert"
            data-testid="harness-launch-command-error-{harness}"
            class="text-xs text-status-danger"
          >
            {cmdParsed.error}
          </div>
        {/if}
      </div>

      <div class="space-y-1">
        <label
          for="zavod-launch-env-{harness}"
          class="block text-xs text-text-muted"
        >
          Переменные окружения (KEY=VALUE по строкам)
        </label>
        <textarea
          id="zavod-launch-env-{harness}"
          rows="3"
          value={envDraft}
          oninput={(e) => onEnvChange((e.currentTarget as HTMLTextAreaElement).value)}
          disabled={launchReadOnly || anySaving}
          data-testid="harness-launch-env-{harness}"
          placeholder="HTTPS_PROXY=http://…"
          class="w-full rounded-md border bg-bg-field px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {!envParsed.ok
            ? 'border-status-danger'
            : 'border-border-default'} {isPhone ? 'text-base' : ''}"
        ></textarea>
        {#if !envParsed.ok}
          <div
            role="alert"
            data-testid="harness-launch-env-error-{harness}"
            class="text-xs text-status-danger"
          >
            {envParsed.error}
          </div>
        {/if}
        <p class="text-[0.75rem] text-text-muted">
          Применяется к новым сессиям {harness} на узле {nodeDisplayName}. Значения переменных не показываются в сводке.
        </p>
        {#if harness === "pi" && (cmdDraft.trim() || envDraft.trim())}
          <p class="text-xs text-status-warning">
            С такой настройкой разборы на этой машине недоступны. Чтобы их включить, оставьте оба поля пустыми.
          </p>
        {/if}
      </div>

      {#if saveError}
        <div role="alert" class="text-xs text-status-danger">{saveError}</div>
      {/if}

      <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
        <Button
          variant="primary"
          size="sm"
          disabled={launchReadOnly || anySaving || !draftDirty || Boolean(validationError)}
          data-testid="harness-launch-save-{harness}"
          onclick={onSave}
        >
          {saving ? "Сохранение…" : "Сохранить и обновить модели"}
        </Button>
        {#if !launchReadOnly && draftDirty}
          <Button
            variant="ghost"
            size="sm"
            disabled={anySaving}
            data-testid="harness-launch-reset-draft-{harness}"
            onclick={onDiscard}
          >
            Отменить правки
          </Button>
        {:else if !launchReadOnly && (configured || cmdDraft.trim() || envDraft.trim())}
          <Button
            variant="ghost"
            size="sm"
            disabled={anySaving}
            data-testid="harness-launch-reset-draft-{harness}"
            onclick={onClear}
          >
            Очистить настройки
          </Button>
        {/if}
      </div>
    </div>
  {/if}
</div>
