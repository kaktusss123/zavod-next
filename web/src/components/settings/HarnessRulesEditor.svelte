<script lang="ts">
  import { untrack } from "svelte";
  import type { AgySharedApi } from "../../lib/api.js";
  import type { HarnessPermissionRules } from "../../stores/preferences.svelte.js";
  import AgySharedPermissions from "../sidebar/AgySharedPermissions.svelte";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";

  interface Props {
    harness: string;
    nodeId: string;
    supportsAgySharedPermissions: boolean;
    isOnline: boolean;
    isPhone?: boolean;
    accessReadOnly: boolean;
    rules: HarnessPermissionRules;
    legacyAgyRules: readonly { readonly kind: "allow" | "deny"; readonly pattern: string }[];
    denyOnly: boolean;
    denyOnlyNote: string | null;
    agySharedApi?: AgySharedApi;
    showRestartAgyPrompt: boolean;
    restartingAgy: boolean;
    highlighted?: boolean;
    onAgySharedSaved: () => void;
    onRestartAgy?: () => void;
    onDismissRestartAgy: () => void;
    onAddRule: (kind: "allow" | "deny", pattern: string) => Promise<boolean>;
    onRemoveRule: (harness: string, kind: "allow" | "deny", pattern: string) => Promise<void>;
  }

  let {
    harness,
    nodeId,
    supportsAgySharedPermissions,
    isOnline,
    isPhone = false,
    accessReadOnly,
    rules,
    legacyAgyRules,
    denyOnly,
    denyOnlyNote,
    agySharedApi,
    showRestartAgyPrompt,
    restartingAgy,
    highlighted = false,
    onAgySharedSaved,
    onRestartAgy,
    onDismissRestartAgy,
    onAddRule,
    onRemoveRule,
  }: Props = $props();

  let ruleKind = $state<"allow" | "deny">("allow");
  let ruleDraft = $state("");
  let ruleError = $state<string | null>(null);
  let legacyOpen = $state(true);
  let lastScopeKey = "";

  const effectiveRuleKind = $derived<"allow" | "deny">(denyOnly ? "deny" : ruleKind);
  const visibleGroups = $derived<readonly ("allow" | "deny")[]>(
    denyOnly ? ["deny"] : ["allow", "deny"],
  );
  const kindOptions: readonly SelectMenuOption<"allow" | "deny">[] = [
    { value: "allow", label: "Разрешать" },
    { value: "deny", label: "Запрещать" },
  ];

  $effect(() => {
    const scopeKey = `${nodeId}\u0000${harness}`;
    untrack(() => {
      if (scopeKey !== lastScopeKey) {
        lastScopeKey = scopeKey;
        ruleDraft = "";
        ruleError = null;
      }
    });
  });

  $effect(() => {
    if (denyOnly) {
      untrack(() => {
        ruleKind = "deny";
        ruleError = null;
      });
    }
  });

  async function handleSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (accessReadOnly) return;
    ruleError = null;
    const pattern = ruleDraft.trim();
    if (!pattern) {
      ruleError = "Введите шаблон правила (например, git status* или execute).";
      return;
    }
    if (pattern.length > 240) {
      ruleError = "Правило слишком длинное (максимум 240 символов).";
      return;
    }
    const targetKind = effectiveRuleKind;
    if (rules[targetKind].includes(pattern)) {
      ruleError = "Такое правило уже есть в этом списке.";
      return;
    }
    if (rules[targetKind].length >= 100) {
      ruleError = "Достигнут лимит 100 правил в списке.";
      return;
    }
    const targetScopeKey = `${nodeId}\u0000${harness}`;
    const ok = await onAddRule(targetKind, pattern);
    if (ok && targetScopeKey === `${nodeId}\u0000${harness}`) {
      ruleDraft = "";
    }
  }
</script>

<div
  data-testid="settings-permission-rules"
  data-setting-field="permissionRules"
  class="space-y-3 {highlighted
    ? 'rounded-md ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-panel'
    : ''}"
>
  <div class="text-xs font-medium text-text-secondary">Правила команд</div>

  {#if harness === "agy"}
    {#if showRestartAgyPrompt && onRestartAgy}
      <div
        role="status"
        class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-accent/35 bg-accent-soft/60 px-3 py-2 text-xs"
      >
        <span class="text-text-primary">
          Общие правила agy сохранены. Чтобы применить их к открытой сессии, перезапустите agy.
        </span>
        <div class="flex items-center gap-2">
          <Button
            variant="primary"
            size="xs"
            disabled={!isOnline || restartingAgy}
            onclick={onRestartAgy}
          >
            {restartingAgy ? "Перезапуск…" : "Перезапустить agy"}
          </Button>
          <Button variant="ghost" size="xs" onclick={onDismissRestartAgy}>
            Позже
          </Button>
        </div>
      </div>
    {/if}

    {#if supportsAgySharedPermissions}
      {#key nodeId}
        <AgySharedPermissions
          {nodeId}
          api={agySharedApi}
          {isPhone}
          {denyOnly}
          {denyOnlyNote}
          onSaved={onAgySharedSaved}
        />
      {/key}
    {:else}
      <p class="text-xs text-text-muted">
        Этот узел не поддерживает редактирование общего профиля agy.
      </p>
    {/if}

    {#if legacyAgyRules.length > 0}
      <div class="rounded-md border border-border-subtle bg-bg-surface">
        <button
          type="button"
          aria-expanded={legacyOpen}
          onclick={() => (legacyOpen = !legacyOpen)}
          class="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-xs font-medium text-text-secondary hover:bg-bg-hover cursor-pointer"
        >
          <span class="flex items-center gap-1.5">
            <Icon name={legacyOpen ? "chevron-down" : "chevron-right"} size={12} />
            <span>Прежние правила Завода для agy</span>
          </span>
          <Badge tone="neutral" mono>{legacyAgyRules.length}</Badge>
        </button>
        {#if legacyOpen}
          <div class="space-y-2 border-t border-border-subtle px-3 py-2.5 text-xs">
            <p class="text-text-muted">
              Разрешающие шаблоны отключены для agy; запреты продолжают действовать на переданные запросы.
            </p>
            <ul class="divide-y divide-border-subtle">
              {#each legacyAgyRules as item (`${item.kind}:${item.pattern}`)}
                <li class="flex items-center justify-between gap-2 py-1.5">
                  <code class="min-w-0 font-mono text-xs break-words whitespace-pre-wrap text-text-secondary">
                    <span class={item.kind === "deny" ? "text-diff-del-text" : "text-text-muted"}>
                      {item.kind}:
                    </span>
                    &nbsp;{item.pattern}
                  </code>
                  <Button
                    variant="ghost"
                    size="xs"
                    disabled={accessReadOnly}
                    aria-label="Удалить прежнее правило {item.pattern}"
                    class="!px-1.5 hover:!text-status-danger [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:min-w-11"
                    onclick={() => void onRemoveRule("agy", item.kind, item.pattern)}
                  >
                    <Icon name="trash-2" size={12} />
                  </Button>
                </li>
              {/each}
            </ul>
          </div>
        {/if}
      </div>
    {/if}
  {:else}
    <div class="space-y-3 text-xs">
      <div class="grid gap-y-2.5 sm:grid-cols-[5.75rem_1fr] sm:gap-x-3 sm:items-start">
        {#each visibleGroups as groupKind (groupKind)}
          {@const items = rules[groupKind]}
          <span class="pt-0.5 text-text-muted">
            {groupKind === "allow" ? "Разрешать" : "Запрещать"}
          </span>
          <div
            class="flex flex-wrap items-center gap-1.5"
            aria-label="Правила {groupKind === 'allow' ? 'Allow' : 'Deny'}"
          >
            {#each items as pattern (pattern)}
              <span
                data-testid="settings-rule-chip-{groupKind}"
                class="inline-flex max-w-full items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-xs text-text-primary {groupKind === 'deny'
                  ? 'border-status-danger/40 bg-bg-field'
                  : 'border-border-default bg-bg-field'}"
              >
                <span class="min-w-0 break-all">{pattern}</span>
                <button
                  type="button"
                  disabled={accessReadOnly}
                  aria-label="Удалить правило {pattern}"
                  onclick={() => void onRemoveRule(harness, groupKind, pattern)}
                  class="inline-flex shrink-0 items-center justify-center rounded text-text-muted transition-colors hover:text-status-danger disabled:opacity-40 cursor-pointer {isPhone
                    ? 'min-h-[44px] min-w-[44px]'
                    : 'h-4 w-4'}"
                >
                  <Icon name="x" size={11} />
                </button>
              </span>
            {:else}
              <span class="py-0.5 text-text-faint">—</span>
            {/each}
          </div>
        {/each}
      </div>

      {#if denyOnly && denyOnlyNote}
        <p data-testid="settings-rules-deny-only-note" class="text-xs text-text-muted">
          {denyOnlyNote}
        </p>
      {/if}

      <form onsubmit={(e) => void handleSubmit(e)} class="flex flex-wrap items-center gap-2">
        <input
          type="text"
          bind:value={ruleDraft}
          oninput={() => {
            ruleError = null;
          }}
          disabled={accessReadOnly}
          aria-label="Шаблон правила доступа"
          data-testid="settings-permission-rule-input"
          placeholder={effectiveRuleKind === "deny" ? "rm -rf* или execute" : "git status*"}
          class="h-[2.125rem] min-w-0 flex-[1_1_11rem] rounded-md border border-border-default bg-bg-field px-2.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
            ? 'min-h-[44px] text-base'
            : ''}"
        />
        {#if !denyOnly}
          <SelectMenu
            options={kindOptions}
            value={ruleKind}
            ariaLabel="Действие правила"
            testId="settings-permission-rule-kind"
            disabled={accessReadOnly}
            {isPhone}
            onChange={(next) => {
              ruleKind = next;
              ruleError = null;
            }}
          />
        {/if}
        <Button
          type="submit"
          variant="secondary"
          size="sm"
          disabled={accessReadOnly || !ruleDraft.trim()}
          data-testid="settings-permission-rule-add-btn"
        >
          Добавить
        </Button>
      </form>

      {#if ruleError}
        <div role="alert" class="text-xs text-status-danger">{ruleError}</div>
      {/if}
    </div>
  {/if}
</div>
