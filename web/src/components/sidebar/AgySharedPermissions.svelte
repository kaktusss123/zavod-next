<script lang="ts">
  import { onMount, tick } from "svelte";
  import {
    canEditShared,
    sharedError,
    sharedKinds,
    updateSharedList,
    type SharedKind,
    type SharedPermissions,
  } from "../../lib/agySharedPermissions.js";
  import type { AgySharedApi } from "../../lib/api.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  let { nodeId, api, onSaved }: {
    nodeId: string;
    api?: AgySharedApi;
    onSaved?: () => void;
  } = $props();

  const labels = { allow: "Allow", ask: "Ask", deny: "Deny" };
  const tones = { allow: "text-diff-add-text", ask: "text-status-uncertain", deny: "text-diff-del-text" };

  let current = $state.raw<SharedPermissions | null>(null);
  let kind = $state<SharedKind>("allow");
  let input = $state<HTMLInputElement>();
  let draft = $state("");
  let editing = $state<number | null>(null);
  let removing = $state<number | null>(null);
  let busy = $state(false);
  let error = $state("");
  let message = $state("");
  let mounted = false;
  const rules = $derived(current?.[kind] ?? []);
  const value = $derived(draft.trim());
  const duplicate = $derived(sharedKinds.find((list) =>
    current?.[list].some((rule, i) => rule === value && (list !== kind || i !== editing)),
  ));

  onMount(() => {
    mounted = true;
    void load();
    return () => { mounted = false; };
  });

  async function load(): Promise<void> {
    if (busy || !canEditShared(api)) return;
    busy = true;
    removing = null;
    message = error = "";
    try {
      const profile = await api.getAgySharedPermissions(nodeId);
      if (editing !== null && profile[kind][editing] !== rules[editing]) {
        editing = null;
        message = "Исходное правило изменилось. Черновик оставлен для добавления.";
      }
      current = profile;
    } catch (e) {
      error = sharedError(e, false);
    } finally {
      busy = false;
    }
  }

  function reset(): void {
    editing = removing = null;
    draft = error = message = "";
  }

  async function save(remove: boolean): Promise<void> {
    if (!current || busy || !canEditShared(api)) return;
    const updated = rules.slice();
    if (remove) {
      if (removing === null) return;
      updated.splice(removing, 1);
    } else {
      if (!value || duplicate) return;
      if (editing === null) updated.push(value);
      else updated[editing] = value;
    }
    busy = true;
    message = error = "";
    try {
      current = await updateSharedList(api, nodeId, current, kind, updated);
      reset();
      message = remove ? "Правило удалено." : "Правило сохранено.";
      if (mounted) onSaved?.();
    } catch (e) {
      error = sharedError(e, true);
    } finally {
      busy = false;
    }
  }

  function edit(index: number): void {
    reset();
    editing = index;
    draft = rules[index];
    void tick().then(() => input?.focus());
  }
</script>

<div class="space-y-3 text-[0.8125rem] text-text-secondary" data-testid="agy-shared-permissions">
  <div class="flex items-start justify-between gap-2">
    <div>
      <h4 class="font-medium text-text-primary">Правила Shared</h4>
      <p class="mt-0.5 text-text-muted">Действуют во всех проектах и продуктах этого профиля. Приоритет от высшего к низшему — Deny, Ask, Allow.</p>
    </div>
    {#if canEditShared(api)}
      <Button variant="ghost" size="md" disabled={busy} aria-label="Обновить правила Shared" onclick={() => void load()}>
        <Icon name="refresh-cw" size={14} class={busy ? "motion-safe:animate-spin" : ""} />
      </Button>
    {/if}
  </div>
  {#if !canEditShared(api)}
    <p>Редактирование правил Shared недоступно.</p>
  {:else if current}
    <div class="flex flex-wrap gap-1" role="group" aria-label="Тип правила Shared">
      {#each sharedKinds as item (item)}
        <Button
          variant={kind === item ? "secondary" : "ghost"}
          size="md"
          aria-pressed={kind === item}
          disabled={busy || editing !== null || removing !== null || !!value}
          class="!px-2.5 !text-[0.8125rem] [@media(pointer:coarse)]:min-h-11"
          onclick={() => { reset(); kind = item; }}
        >
          <span class={kind === item ? tones[item] : ""}>{labels[item]}</span>
          <span class="text-xs tabular-nums text-text-muted">{current[item].length}</span>
        </Button>
      {/each}
    </div>
    <form class="flex flex-wrap items-center gap-2" onsubmit={(e) => { e.preventDefault(); void save(false); }}>
      <input
        bind:this={input}
        bind:value={draft}
        oninput={() => { message = error = ""; }}
        class="h-9 min-w-0 flex-[1_1_11rem] rounded-lg border border-border-default bg-bg-field px-3 font-mono text-text-primary placeholder:text-text-muted focus:border-border-strong [@media(pointer:coarse)]:min-h-11"
        autocomplete="off"
        spellcheck="false"
        aria-label="Правило {labels[kind]}"
        placeholder="command(git status)"
        disabled={busy || removing !== null}
      />
      {#if editing !== null || draft}
        <Button size="md" variant="ghost" disabled={busy} onclick={reset}>Отмена</Button>
      {/if}
      <Button type="submit" size="md" variant="primary" class="!h-9 !rounded-lg !text-[0.8125rem]"
        disabled={busy || !value || !!duplicate || (editing !== null && value === rules[editing])}>
        {editing === null ? "Добавить" : "Сохранить"}
      </Button>
    </form>
    {#if duplicate}
      <p role="status">Такое правило уже есть в {labels[duplicate]}.</p>
    {/if}
  {:else if busy}
    <p role="status">Загружаю правила Shared…</p>
  {/if}
  {#if error}
    <div role="alert" class="flex flex-wrap items-center gap-2 text-status-uncertain">
      <span>{error}</span>
      <Button disabled={busy} onclick={() => void load()}>Обновить список</Button>
    </div>
  {:else if message}
    <p role="status">{message}</p>
  {/if}
  {#if current}
    <ul class="divide-y divide-border-subtle" aria-label="Правила {labels[kind]}">
      {#each rules as rule, index (index)}
        <li class="flex flex-wrap items-center gap-1 py-1">
          <code class="min-w-0 flex-[1_1_8rem] py-1 whitespace-pre-wrap [overflow-wrap:anywhere] {editing === index ? tones[kind] : 'text-text-primary'}">{rule}</code>
          {#if removing === index}
            <Button variant="ghost" size="md" disabled={busy} onclick={reset}>Отмена</Button>
            <Button variant="danger" size="md" disabled={busy} onclick={() => void save(true)}>Удалить правило</Button>
          {:else}
            {@const locked = busy || editing !== null || removing !== null || !!draft}
            <Button variant="ghost" size="md" class="!px-2 [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
              disabled={locked} aria-label="Изменить {rule}" onclick={() => edit(index)}>
              <Icon name="pencil-line" size={14} />
            </Button>
            <Button variant="ghost" size="md" class="!px-2 hover:!text-status-danger [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
              disabled={locked} aria-label="Удалить {rule}" onclick={() => { reset(); removing = index; }}>
              <Icon name="trash-2" size={14} />
            </Button>
          {/if}
        </li>
      {:else}
        <li class="text-text-muted">В {labels[kind]} пока нет правил.</li>
      {/each}
    </ul>
  {/if}
</div>
