<script lang="ts">
  import {
    formatSecretRetention,
    formatSecretSourceLabel,
    validateSecretDraft,
    type SecretFile,
  } from "../../lib/sessionSecretFiles.js";
  import { uuidv7 } from "../../lib/uuidv7.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    items: readonly SecretFile[];
    selectedIds: readonly string[];
    loading: boolean;
    saving: boolean;
    busyId: string | null;
    error: string | null;
    canWrite: boolean;
    isPhone?: boolean;
    onClose: () => void;
    onRefresh: () => void;
    onCreate: (params: {
      readonly name: string;
      readonly value: string;
      readonly keepUntilDeleted: boolean;
      readonly secretId: string;
      readonly commandId: string;
    }) => Promise<boolean>;
    onToggleSelect: (secretId: string) => void;
    onToggleKeepUntilDeleted: (secretId: string, nextValue: boolean) => void;
    onDelete: (secretId: string) => void;
  }

  let {
    open,
    items,
    selectedIds,
    loading,
    saving,
    busyId,
    error,
    canWrite,
    isPhone = false,
    onClose,
    onRefresh,
    onCreate,
    onToggleSelect,
    onToggleKeepUntilDeleted,
    onDelete,
  }: Props = $props();

  let secretName = $state("");
  let secretValue = $state("");
  let keepUntilDeleted = $state(false);
  let formError = $state<string | null>(null);
  let showAddForm = $state(false);
  let pendingCreate = $state<{
    readonly secretId: string;
    readonly commandId: string;
    readonly name: string;
    readonly value: string;
    readonly keepUntilDeleted: boolean;
  } | null>(null);

  const selectedSet = $derived(new Set(selectedIds));
  const selectedItems = $derived(
    selectedIds
      .map((id) => items.find((item) => item.id === id))
      .filter((item): item is SecretFile => item !== undefined),
  );

  function clearPendingCreate(): void {
    pendingCreate = null;
  }

  function clearForm(): void {
    secretName = "";
    secretValue = "";
    keepUntilDeleted = false;
    formError = null;
    pendingCreate = null;
  }

  $effect(() => {
    if (!open) {
      clearForm();
      showAddForm = false;
    }
  });

  async function handleSubmit(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    if (!canWrite || saving) return;
    const checked = validateSecretDraft(secretName, secretValue);
    if (!checked.ok) {
      formError = checked.error;
      return;
    }
    formError = null;
    const submittedValue = secretValue;
    const submittedKeep = keepUntilDeleted;
    const reusePending =
      pendingCreate !== null &&
      pendingCreate.name === checked.name &&
      pendingCreate.value === submittedValue &&
      pendingCreate.keepUntilDeleted === submittedKeep;
    const attempt = reusePending
      ? pendingCreate!
      : {
          secretId: uuidv7(),
          commandId: uuidv7(),
          name: checked.name,
          value: submittedValue,
          keepUntilDeleted: submittedKeep,
        };
    pendingCreate = attempt;
    const ok = await onCreate({
      name: attempt.name,
      value: attempt.value,
      keepUntilDeleted: attempt.keepUntilDeleted,
      secretId: attempt.secretId,
      commandId: attempt.commandId,
    });
    if (ok) {
      clearForm();
      showAddForm = false;
    }
  }

  function handleKeydown(e: KeyboardEvent): void {
    if (e.key === "Escape" && open) {
      e.stopPropagation();
      onClose();
    }
  }
</script>

{#if selectedItems.length > 0 && !open}
  <div
    data-testid="selected-secret-files-bar"
    class="flex flex-wrap items-center gap-1.5"
  >
    {#each selectedItems as item (item.id)}
      <div
        data-testid="selected-secret-chip"
        class="inline-flex items-center gap-1.5 rounded-full border border-border-default bg-bg-surface px-2.5 py-1 {isPhone ? 'min-h-[44px] text-[0.8125rem]' : 'text-xs'}"
      >
        <Icon name="lock-keyhole" size={12} class="shrink-0 text-text-secondary" />
        <span class="max-w-[11.25rem] truncate font-medium text-text-primary">{item.name}</span>
        <span class="text-[0.6875rem] text-text-muted">{formatSecretRetention(item)}</span>
        <button
          type="button"
          data-testid="remove-selected-secret-btn"
          aria-label="Убрать секрет {item.name} из сообщения"
          onclick={() => onToggleSelect(item.id)}
          class="inline-flex items-center justify-center rounded-full text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11 -my-1 -mr-1.5'
            : 'h-5 w-5 [@media(pointer:coarse)]:h-11 [@media(pointer:coarse)]:w-11'}"
        >
          <Icon name="x" size={12} />
        </button>
      </div>
    {/each}
  </div>
{/if}

{#if open}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <section
    data-testid="session-secret-files-panel"
    aria-label="Секретные файлы задачи"
    onkeydown={handleKeydown}
    class="rounded-xl border border-border-default bg-bg-surface p-2.5 {isPhone ? 'text-[0.8125rem]' : 'text-xs'}"
  >
    <div class="flex flex-wrap items-center justify-between gap-2 pb-2">
      <div class="flex min-w-0 items-center gap-1.5">
        <Icon name="lock-keyhole" size={14} class="shrink-0 text-text-secondary" />
        <span class="font-medium text-text-primary">Секретные файлы задачи</span>
        {#if items.length > 0}
          <span class="text-[0.6875rem] text-text-muted">({items.length})</span>
        {/if}
      </div>

      <div class="flex items-center gap-1">
        <Button
          variant="secondary"
          size="xs"
          class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
          disabled={!canWrite || saving}
          onclick={() => {
            showAddForm = !showAddForm;
            formError = null;
          }}
        >
          {showAddForm ? "Скрыть форму" : "Добавить секрет"}
        </Button>
        <Button
          variant="ghost"
          size="xs"
          class={isPhone ? "min-h-[44px] min-w-[44px]" : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]"}
          aria-label="Обновить список секретов"
          disabled={loading}
          onclick={onRefresh}
        >
          <Icon name={loading ? "loader-circle" : "refresh-cw"} size={13} class={loading ? "animate-spin" : ""} />
        </Button>
        <Button
          variant="ghost"
          size="xs"
          class={isPhone ? "min-h-[44px] min-w-[44px]" : "[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]"}
          aria-label="Закрыть панель секретов"
          onclick={onClose}
        >
          <Icon name="x" size={13} />
        </Button>
      </div>
    </div>

    <p class="pb-2 text-[0.6875rem] leading-4 text-text-muted">
      Хранится локально в файле 0600 этой задачи. При выборе исполнитель получает путь к файлу; байты не попадают в историю и браузер.
    </p>

    {#if error}
      <div
        role="alert"
        data-testid="secret-files-error"
        class="mb-2 rounded-lg border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-status-danger"
      >
        {error}
      </div>
    {/if}

    {#if showAddForm}
      <form
        data-testid="add-secret-file-form"
        onsubmit={(e) => void handleSubmit(e)}
        class="mb-2.5 space-y-2 rounded-lg border border-border-subtle bg-bg-field p-2.5"
      >
        <div class="space-y-1">
          <label for="secret-file-name-input" class="block text-[0.6875rem] font-medium text-text-secondary">
            Открытое название (метаданные)
          </label>
          <input
            id="secret-file-name-input"
            data-testid="secret-name-input"
            type="text"
            autocomplete="off"
            spellcheck={false}
            maxlength={120}
            bind:value={secretName}
            oninput={clearPendingCreate}
            disabled={!canWrite || saving}
            placeholder="Например: prod-api-token"
            class="w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-text-primary placeholder:text-text-muted focus:border-border-strong focus:outline-none {isPhone ? 'min-h-[44px] text-[0.9375rem]' : 'text-xs'}"
          />
        </div>

        <div class="space-y-1">
          <label for="secret-file-value-input" class="block text-[0.6875rem] font-medium text-text-secondary">
            Значение секрета (только в памяти до сохранения)
          </label>
          <input
            id="secret-file-value-input"
            data-testid="secret-value-input"
            type="password"
            autocomplete="new-password"
            spellcheck={false}
            bind:value={secretValue}
            oninput={clearPendingCreate}
            disabled={!canWrite || saving}
            placeholder="Вставьте токен или ключ"
            class="w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-text-primary placeholder:text-text-muted focus:border-border-strong focus:outline-none {isPhone ? 'min-h-[44px] text-[0.9375rem]' : 'text-xs'}"
          />
        </div>

        <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
          <label class="inline-flex items-center gap-2 text-text-secondary cursor-pointer {isPhone ? 'min-h-[44px]' : ''}">
            <input
              data-testid="secret-keep-checkbox"
              type="checkbox"
              bind:checked={keepUntilDeleted}
              onchange={clearPendingCreate}
              disabled={!canWrite || saving}
              class="h-4 w-4 rounded border-border-default"
            />
            <span>Хранить до удаления (иначе 24 ч)</span>
          </label>

          <div class="flex items-center gap-1.5">
            <Button
              type="button"
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
              disabled={saving}
              onclick={() => {
                clearForm();
                showAddForm = false;
              }}
            >
              Отмена
            </Button>
            <Button
              type="submit"
              variant="primary"
              size="xs"
              data-testid="secret-save-btn"
              class={isPhone ? "min-h-[44px] px-3.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
              disabled={!canWrite || saving || !secretName.trim() || secretValue.length === 0}
            >
              {saving ? "Сохранение…" : "Сохранить"}
            </Button>
          </div>
        </div>

        {#if formError}
          <div role="alert" class="text-[0.6875rem] text-status-danger">{formError}</div>
        {/if}
      </form>
    {/if}

    {#if loading && items.length === 0}
      <div class="py-2 text-center text-text-muted">Загрузка секретных файлов…</div>
    {:else if items.length === 0}
      <div data-testid="secret-files-empty" class="py-1.5 text-text-muted">
        Для этой задачи пока нет сохранённых секретных файлов.
      </div>
    {:else}
      <div data-testid="secret-files-list" class="space-y-1.5">
        {#each items as item (item.id)}
          {@const selected = selectedSet.has(item.id)}
          {@const busy = busyId === item.id}
          {@const sourceLabel = formatSecretSourceLabel(item)}
          <div
            data-testid="secret-file-row"
            data-secret-id={item.id}
            data-selected={selected ? "true" : "false"}
            class="flex flex-wrap items-center justify-between gap-2 rounded-lg border px-2.5 py-1.5 {selected
              ? 'border-accent/45 bg-bg-field'
              : 'border-border-subtle bg-bg-field/60'}"
          >
            <div class="min-w-0 flex-1">
              <div class="flex items-center gap-1.5">
                <span class="truncate font-medium text-text-primary">{item.name}</span>
                <span class="shrink-0 text-[0.6875rem] text-text-muted">
                  · {formatSecretRetention(item)}
                </span>
              </div>
              {#if sourceLabel}
                <div class="truncate text-[0.6875rem] text-text-faint">{sourceLabel}</div>
              {/if}
            </div>

            <div class="flex shrink-0 flex-wrap items-center gap-1">
              <Button
                variant={selected ? "primary" : "secondary"}
                size="xs"
                data-testid="secret-select-btn"
                aria-pressed={selected}
                class={isPhone ? "min-h-[44px] px-3" : "[@media(pointer:coarse)]:min-h-[44px]"}
                disabled={!canWrite || busy}
                onclick={() => onToggleSelect(item.id)}
              >
                {selected ? "Выбран" : "Прикрепить"}
              </Button>
              <Button
                variant="ghost"
                size="xs"
                data-testid="secret-retention-btn"
                class={isPhone ? "min-h-[44px] px-2.5" : "[@media(pointer:coarse)]:min-h-[44px]"}
                disabled={!canWrite || busy}
                onclick={() => onToggleKeepUntilDeleted(item.id, !item.keepUntilDeleted)}
              >
                {item.keepUntilDeleted ? "На 24 ч" : "До удаления"}
              </Button>
              <Button
                variant="ghost"
                size="xs"
                data-testid="secret-delete-btn"
                aria-label="Удалить секрет {item.name}"
                class="text-status-danger hover:text-status-danger {isPhone ? 'min-h-[44px] min-w-[44px]' : '[@media(pointer:coarse)]:min-h-[44px] [@media(pointer:coarse)]:min-w-[44px]'}"
                disabled={!canWrite || busy}
                onclick={() => onDelete(item.id)}
              >
                <Icon name="trash-2" size={13} />
              </Button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </section>
{/if}
