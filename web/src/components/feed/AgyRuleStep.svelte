<script lang="ts">
  import { onMount, tick, untrack } from "svelte";
  import { isCommandPrefix } from "../../lib/agySharedPermissions.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  let { command, canWrite, writeDisabledReason, busy, onCancel, onSave }: {
    command: string;
    canWrite: boolean;
    writeDisabledReason: string | null;
    busy: boolean;
    onCancel: () => void;
    onSave: (prefix: string, event: MouseEvent) => Promise<string | null>;
  } = $props();

  const groupId = $props.id();
  let group = $state<HTMLDivElement>();
  let input = $state<HTMLInputElement>();
  let manual = $state(false);
  let prefix = $state(untrack(() => command));
  let error = $state<string | null>(null);
  const words = $derived(command.split(" "));
  const valid = $derived(isCommandPrefix(command, prefix));
  const selected = $derived(valid ? prefix.split(" ").length - 1 : -1);

  function focusWord(): void {
    group?.querySelector<HTMLInputElement>("input:checked")?.focus();
  }

  onMount(focusWord);

  function toggleManual(): void {
    manual = !manual;
    if (!manual && !valid) prefix = command;
    void tick().then(() => manual ? input?.focus() : focusWord());
  }
</script>

<div class="space-y-2.5" data-testid="agy-rule-step">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <h2 class="inline-flex items-center gap-2 text-[0.9375rem] font-semibold text-text-primary">
      <Icon name="shield-check" size={16} class="text-diff-add-text" />
      Правило Shared
    </h2>
    <Button variant="ghost" class="!rounded-full" disabled={busy} aria-pressed={manual} onclick={toggleManual}>
      <Icon name={manual ? "arrow-left" : "pencil-line"} size={13} />
      {manual ? "Выбрать слова" : "Вручную"}
    </Button>
  </div>

  <p class="text-[0.8125rem] text-text-secondary">
    {manual ? "Оставьте начало команды до границы слова." : "Выберите последнее слово, которое войдёт в правило."}
  </p>
  <div bind:this={group} class="flex flex-wrap rounded-lg bg-bg-panel p-2 font-mono text-[0.8125rem]" role="radiogroup" aria-label="Конец разрешённой команды">
    {#each words as word, index (index)}
      <label class="inline-flex min-h-8 min-w-0 max-w-full items-center px-1.5 py-1 [overflow-wrap:anywhere] [@media(pointer:coarse)]:min-h-11
        {index <= selected ? 'bg-status-online-soft text-diff-add-text' : 'text-text-muted'}
        {index === 0 ? 'rounded-l-md' : ''} {index === selected ? 'rounded-r-md' : ''}
        {manual || busy ? '' : 'cursor-pointer hover:text-text-primary focus-within:outline-2 focus-within:outline-focus-ring'}">
        <input
          type="radio"
          name={groupId}
          class="sr-only"
          disabled={manual || busy}
          checked={selected === index}
          onchange={() => { prefix = words.slice(0, index + 1).join(" "); error = null; }}
          aria-label={word}
        />
        <span>{word}</span>
      </label>
    {/each}
  </div>
  {#if manual}
    <input
      bind:this={input}
      bind:value={prefix}
      aria-label="Начало команды"
      aria-invalid={!valid}
      class="w-full rounded-lg border border-border-default bg-bg-field px-3 py-2 font-mono text-[0.8125rem]"
      autocomplete="off"
      spellcheck="false"
      disabled={busy}
      oninput={() => (error = null)}
    />
  {/if}
  {#if valid}
    <div class="flex flex-wrap items-baseline gap-x-2 text-[0.8125rem]" aria-live="polite">
      <span class="font-medium text-diff-add-text">Allow</span>
      <code class="min-w-0 text-text-primary [overflow-wrap:anywhere]">command({prefix})</code>
    </div>
    {#if selected === 0}
      <p class="text-xs text-status-uncertain">Правило охватит все вызовы <code>{prefix}</code> с любыми аргументами.</p>
    {/if}
  {:else}
    <p role="alert" class="text-xs text-status-uncertain">Нужно точное начало исходной команды до конца слова.</p>
  {/if}
  <p class="text-[0.8125rem] leading-snug text-text-secondary">
    Все проекты и продукты этого профиля agy. Правило разрешает команды с таким началом.
    Текущая команда будет разрешена один раз.
  </p>
  {#if error || !canWrite}
    <p role="alert" class="text-xs text-status-uncertain">{error ?? writeDisabledReason ?? "Нет связи с узлом."}</p>
  {/if}
  <div class="flex flex-wrap items-center justify-end gap-2 pt-1">
    <Button variant="ghost" size="md" class="!rounded-full !text-[0.8125rem] [@media(pointer:coarse)]:min-h-11" disabled={busy} onclick={onCancel}>Назад</Button>
    <Button
      variant="primary"
      size="md"
      data-testid="agy-save-rule"
      class="!h-auto !min-h-8 !rounded-full !px-4 !py-1.5 !text-[0.8125rem] [@media(pointer:coarse)]:!min-h-11"
      disabled={busy || !canWrite || !valid}
      onclick={async (event) => { error = await onSave(prefix, event); }}
    >
      {#if busy}<Icon name="loader-circle" class="motion-safe:animate-spin" size={14} />{/if}
      Сохранить и разрешить
    </Button>
  </div>
</div>
