<script lang="ts">
  import { Dialog } from "bits-ui";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    breadcrumb: string;
    isPhone?: boolean;
    canReturnToSearch?: boolean;
    onBackToList: () => void;
    onReturnToSearch?: () => void;
  }

  let {
    breadcrumb,
    isPhone = false,
    canReturnToSearch = false,
    onBackToList,
    onReturnToSearch,
  }: Props = $props();
</script>

<header class="flex h-12 shrink-0 items-center justify-between gap-2 border-b border-border-subtle px-4 sm:px-6">
  <div class="flex min-w-0 items-center gap-2">
    {#if isPhone}
      <button
        type="button"
        aria-label="Назад к разделам"
        data-testid="settings-mobile-back-btn"
        onclick={onBackToList}
        class="inline-flex h-11 w-11 -ml-2 shrink-0 items-center justify-center rounded-md text-text-secondary hover:bg-bg-hover hover:text-text-primary cursor-pointer"
      >
        <Icon name="chevron-left" size={18} />
      </button>
    {/if}
    <Dialog.Title class="truncate text-[0.8125rem] font-medium text-text-secondary">
      Настройки <span class="text-text-faint">/</span>
      <span class="text-text-primary">{breadcrumb}</span>
    </Dialog.Title>
  </div>

  <div class="flex shrink-0 items-center gap-1.5">
    {#if canReturnToSearch && onReturnToSearch}
      <Button variant="ghost" size="xs" onclick={onReturnToSearch}>
        К поиску
      </Button>
    {/if}

    <Dialog.Close
      aria-label="Закрыть настройки"
      data-testid="settings-close-btn"
      class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
        ? 'h-11 w-11 -mr-1.5'
        : 'h-8 w-8'}"
    >
      <Icon name="x" size={16} />
    </Dialog.Close>
  </div>
</header>
