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
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";

  let { nodeId, api, isPhone = false, onSaved }: {
    nodeId: string;
    api?: AgySharedApi;
    isPhone?: boolean;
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

  const kindOptions = $derived<readonly SegmentedOption<SharedKind>[]>(
    sharedKinds.map((item) => ({
      value: item,
      label: labels[item],
      meta: String(current?.[item].length ?? 0),
    })),
  );
  const kindSwitchLocked = $derived(
    busy || editing !== null || removing !== null || Boolean(value),
  );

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

<div class="space-y-3 text-xs text-text-secondary" data-testid="agy-shared-permissions">
  <div class="flex items-start justify-between gap-2">
    <div>
      <div class="text-[0.8125rem] font-medium text-text-primary">Правила Shared</div>
      <p class="mt-0.5 text-xs text-text-muted">Действуют во всех проектах и продуктах этого профиля. Приоритет от высшего к низшему — Deny, Ask, Allow.</p>
    </div>
    {#if canEditShared(api)}
      <Button variant="ghost" size="sm" disabled={busy} aria-label="Обновить правила Shared" onclick={() => void load()}>
        <Icon name="refresh-cw" size={13} class={busy ? "motion-safe:animate-spin" : ""} />
      </Button>
    {/if}
  </div>
  {#if !canEditShared(api)}
    <p class="text-text-muted">Редактирование правил Shared недоступно.</p>
  {:else if current}
    <div role="group" aria-label="Тип правила Shared" class="inline-flex max-w-full">
      <SegmentedControl
        options={kindOptions}
        value={kind}
        ariaLabel="Тип правила Shared"
        disabled={kindSwitchLocked}
        {isPhone}
        onChange={(next) => {
          reset();
          kind = next;
        }}
      >
        {#snippet optionContent(opt, _idx, active)}
          <span class={active ? tones[opt.value] : ""}>{opt.label}</span>
          {#if opt.meta !== undefined}
            <span class="font-mono text-[0.6875rem] tabular-nums text-text-muted">{opt.meta}</span>
          {/if}
        {/snippet}
      </SegmentedControl>
    </div>
    <form class="flex flex-wrap items-center gap-2" onsubmit={(e) => { e.preventDefault(); void save(false); }}>
      <input
        bind:this={input}
        bind:value={draft}
        oninput={() => { message = error = ""; }}
        class="h-[2.125rem] min-w-0 flex-[1_1_11rem] rounded-md border border-border-default bg-bg-field px-2.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
          ? 'min-h-[44px] text-base'
          : ''}"
        autocomplete="off"
        spellcheck="false"
        aria-label="Правило {labels[kind]}"
        placeholder="command(git status)"
        disabled={busy || removing !== null}
      />
      {#if editing !== null || draft}
        <Button size="sm" variant="ghost" disabled={busy} onclick={reset}>Отмена</Button>
      {/if}
      <Button
        type="submit"
        size="sm"
        variant="primary"
        disabled={busy || !value || !!duplicate || (editing !== null && value === rules[editing])}
      >
        {editing === null ? "Добавить" : "Сохранить"}
      </Button>
    </form>
    {#if duplicate}
      <p role="status" class="text-status-warning">Такое правило уже есть в {labels[duplicate]}.</p>
    {/if}
  {:else if busy}
    <p role="status" class="text-text-muted">Загружаю правила Shared…</p>
  {/if}
  {#if error}
    <div role="alert" class="flex flex-wrap items-center gap-2 text-status-uncertain">
      <span>{error}</span>
      <Button variant="secondary" size="xs" disabled={busy} onclick={() => void load()}>Обновить список</Button>
    </div>
  {:else if message}
    <p role="status" class="text-text-muted">{message}</p>
  {/if}
  {#if current}
    <ul class="divide-y divide-border-subtle" aria-label="Правила {labels[kind]}">
      {#each rules as rule, index (index)}
        <li class="flex flex-wrap items-center gap-1 py-1.5">
          <code class="min-w-0 flex-[1_1_8rem] font-mono text-xs whitespace-pre-wrap [overflow-wrap:anywhere] {editing === index ? tones[kind] : 'text-text-primary'}">{rule}</code>
          {#if removing === index}
            <Button variant="ghost" size="xs" disabled={busy} onclick={reset}>Отмена</Button>
            <Button variant="danger" size="xs" disabled={busy} onclick={() => void save(true)}>Удалить правило</Button>
          {:else}
            {@const locked = busy || editing !== null || removing !== null || !!draft}
            <Button variant="ghost" size="sm" class="!px-1.5 [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
              disabled={locked} aria-label="Изменить {rule}" onclick={() => edit(index)}>
              <Icon name="pencil-line" size={13} />
            </Button>
            <Button variant="ghost" size="sm" class="!px-1.5 hover:!text-status-danger [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
              disabled={locked} aria-label="Удалить {rule}" onclick={() => { reset(); removing = index; }}>
              <Icon name="trash-2" size={13} />
            </Button>
          {/if}
        </li>
      {:else}
        <li class="py-1.5 text-text-faint">В {labels[kind]} пока нет правил.</li>
      {/each}
    </ul>
  {/if}
</div>
