<script lang="ts">
  import { onMount, tick, untrack } from "svelte";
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
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";

  interface Props {
    nodeId: string;
    api?: AgySharedApi;
    isPhone?: boolean;
    denyOnly?: boolean;
    denyOnlyNote?: string | null;
    onSaved?: () => void;
  }

  let {
    nodeId,
    api,
    isPhone = false,
    denyOnly = false,
    denyOnlyNote = null,
    onSaved,
  }: Props = $props();

  const VERB_LABELS: Readonly<Record<SharedKind, string>> = {
    allow: "Разрешать",
    ask: "Спрашивать",
    deny: "Запрещать",
  };
  const LIST_NAMES: Readonly<Record<SharedKind, string>> = {
    allow: "Allow",
    ask: "Ask",
    deny: "Deny",
  };
  const CHIP_TONES: Readonly<Record<SharedKind, string>> = {
    allow: "border-border-default bg-bg-field",
    ask: "border-accent/40 bg-bg-field",
    deny: "border-status-danger/40 bg-bg-field",
  };

  let current = $state.raw<SharedPermissions | null>(null);
  let kind = $state<SharedKind>("allow");
  let input = $state<HTMLInputElement>();
  let draft = $state("");
  let editing = $state<{ readonly kind: SharedKind; readonly index: number } | null>(null);
  let removing = $state<{ readonly kind: SharedKind; readonly index: number } | null>(null);
  let busy = $state(false);
  let error = $state("");
  let message = $state("");
  let mounted = false;

  const visibleKinds = $derived<readonly SharedKind[]>(
    denyOnly ? ["deny"] : sharedKinds,
  );
  const activeKind = $derived<SharedKind>(
    editing ? editing.kind : denyOnly ? "deny" : kind,
  );
  const value = $derived(draft.trim());
  const duplicate = $derived(
    sharedKinds.find((list) =>
      current?.[list].some(
        (rule, i) =>
          rule === value &&
          (!editing || editing.kind !== list || editing.index !== i),
      ),
    ),
  );
  const kindOptions = $derived<readonly SelectMenuOption<SharedKind>[]>(
    visibleKinds.map((item) => ({
      value: item,
      label: VERB_LABELS[item],
    })),
  );

  $effect(() => {
    if (denyOnly) {
      untrack(() => {
        kind = "deny";
        if (editing && editing.kind !== "deny") {
          editing = null;
          draft = "";
        }
        if (removing && removing.kind !== "deny") {
          removing = null;
        }
      });
    }
  });

  onMount(() => {
    mounted = true;
    void load();
    return () => {
      mounted = false;
    };
  });

  async function load(): Promise<void> {
    if (busy || !canEditShared(api)) return;
    busy = true;
    removing = null;
    message = error = "";
    try {
      const profile = await api.getAgySharedPermissions(nodeId);
      if (
        editing &&
        current &&
        profile[editing.kind][editing.index] !== current[editing.kind][editing.index]
      ) {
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
    const targetKind = remove ? removing?.kind : activeKind;
    if (!targetKind) return;
    const updated = current[targetKind].slice();
    if (remove) {
      if (!removing) return;
      updated.splice(removing.index, 1);
    } else {
      if (!value || duplicate) return;
      if (editing === null) updated.push(value);
      else updated[editing.index] = value;
    }
    busy = true;
    message = error = "";
    try {
      current = await updateSharedList(api, nodeId, current, targetKind, updated);
      reset();
      message = remove ? "Правило удалено." : "Правило сохранено.";
      if (mounted) onSaved?.();
    } catch (e) {
      error = sharedError(e, true);
    } finally {
      busy = false;
    }
  }

  function editRule(ruleKind: SharedKind, index: number): void {
    if (!current) return;
    reset();
    kind = ruleKind;
    editing = { kind: ruleKind, index };
    draft = current[ruleKind][index] ?? "";
    void tick().then(() => input?.focus());
  }
</script>

<div class="space-y-3 text-xs text-text-secondary" data-testid="agy-shared-permissions">
  <div class="flex items-center justify-between gap-2">
    <span class="text-xs text-text-muted">
      Профиль Shared (<code class="font-mono text-text-secondary">~/.gemini/config/config.json</code>)
    </span>
    {#if canEditShared(api)}
      <Button
        variant="ghost"
        size="xs"
        disabled={busy}
        aria-label="Обновить правила Shared"
        onclick={() => void load()}
      >
        <Icon name="refresh-cw" size={12} class={busy ? "motion-safe:animate-spin" : ""} />
      </Button>
    {/if}
  </div>

  {#if !canEditShared(api)}
    <p class="text-text-muted">Редактирование правил Shared недоступно.</p>
  {:else if current}
    <div class="grid gap-y-2.5 sm:grid-cols-[5.75rem_1fr] sm:gap-x-3 sm:items-start">
      {#each visibleKinds as listKind (listKind)}
        {@const list = current[listKind]}
        <span class="pt-0.5 text-xs text-text-muted">{VERB_LABELS[listKind]}</span>
        <div
          class="flex flex-wrap items-center gap-1.5"
          aria-label="Правила {LIST_NAMES[listKind]}"
        >
          {#each list as rule, index (`${listKind}:${index}:${rule}`)}
            {@const isEditingThis = editing?.kind === listKind && editing.index === index}
            {@const isRemovingThis = removing?.kind === listKind && removing.index === index}
            {@const locked = busy || editing !== null || removing !== null || Boolean(draft)}
            <span
              data-testid="agy-shared-chip-{listKind}"
              class="inline-flex max-w-full items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-xs text-text-primary {CHIP_TONES[listKind]} {isEditingThis
                ? 'ring-1 ring-accent'
                : ''}"
            >
              <button
                type="button"
                disabled={locked}
                aria-label="Изменить {rule}"
                onclick={() => editRule(listKind, index)}
                class="min-w-0 break-all text-left transition-colors hover:text-accent disabled:cursor-default disabled:hover:text-text-primary cursor-pointer"
              >
                {rule}
              </button>
              {#if isRemovingThis}
                <Button
                  variant="danger"
                  size="xs"
                  disabled={busy}
                  data-testid="agy-shared-confirm-remove"
                  onclick={() => void save(true)}
                >
                  Удалить правило
                </Button>
                <Button variant="ghost" size="xs" disabled={busy} onclick={reset}>
                  Отмена
                </Button>
              {:else}
                <button
                  type="button"
                  disabled={locked}
                  aria-label="Удалить {rule}"
                  onclick={() => {
                    reset();
                    removing = { kind: listKind, index };
                  }}
                  class="inline-flex shrink-0 items-center justify-center rounded text-text-muted transition-colors hover:text-status-danger disabled:opacity-40 cursor-pointer {isPhone
                    ? 'min-h-[36px] min-w-[32px]'
                    : 'h-4 w-4'}"
                >
                  <Icon name="x" size={11} />
                </button>
              {/if}
            </span>
          {:else}
            <span class="py-0.5 text-text-faint">—</span>
          {/each}
        </div>
      {/each}
    </div>

    {#if denyOnly && denyOnlyNote}
      <p
        data-testid="agy-shared-deny-only-note"
        class="text-xs text-text-muted"
      >
        {denyOnlyNote}
      </p>
    {/if}

    <form
      class="flex flex-wrap items-center gap-2 pt-0.5"
      onsubmit={(e) => {
        e.preventDefault();
        void save(false);
      }}
    >
      <input
        bind:this={input}
        bind:value={draft}
        oninput={() => {
          message = error = "";
        }}
        class="h-[2.125rem] min-w-0 flex-[1_1_11rem] rounded-md border border-border-default bg-bg-field px-2.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
          ? 'min-h-[44px] text-base'
          : ''}"
        autocomplete="off"
        spellcheck="false"
        aria-label="Правило {LIST_NAMES[activeKind]}"
        placeholder="command(git status)"
        disabled={busy || removing !== null}
      />
      {#if !denyOnly && editing === null}
        <SelectMenu
          options={kindOptions}
          value={activeKind}
          ariaLabel="Действие правила Shared"
          testId="agy-shared-kind-select"
          disabled={busy || removing !== null}
          {isPhone}
          onChange={(next) => {
            kind = next;
            error = message = "";
          }}
        />
      {/if}
      {#if editing !== null || draft}
        <Button size="sm" variant="ghost" disabled={busy} onclick={reset}>Отмена</Button>
      {/if}
      <Button
        type="submit"
        size="sm"
        variant="secondary"
        disabled={busy ||
          !value ||
          Boolean(duplicate) ||
          (editing !== null && value === current[editing.kind][editing.index])}
      >
        {editing === null ? "Добавить" : "Сохранить"}
      </Button>
    </form>

    {#if duplicate}
      <p role="status" class="text-status-warning">
        Такое правило уже есть в {LIST_NAMES[duplicate]}.
      </p>
    {/if}
  {:else if busy}
    <p role="status" class="text-text-muted">Загружаю правила Shared…</p>
  {/if}

  {#if error}
    <div role="alert" class="flex flex-wrap items-center gap-2 text-status-uncertain">
      <span>{error}</span>
      <Button variant="secondary" size="xs" disabled={busy} onclick={() => void load()}>
        Обновить список
      </Button>
    </div>
  {:else if message}
    <p role="status" class="text-text-muted">{message}</p>
  {/if}
</div>
