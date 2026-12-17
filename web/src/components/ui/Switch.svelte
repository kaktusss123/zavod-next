<script lang="ts">
  interface Props {
    checked: boolean;
    ariaLabel: string;
    disabled?: boolean;
    isPhone?: boolean;
    testId?: string;
    id?: string;
    onChange: (next: boolean) => void;
  }

  let {
    checked,
    ariaLabel,
    disabled = false,
    isPhone = false,
    testId,
    id,
    onChange,
  }: Props = $props();
</script>

<button
  {id}
  type="button"
  role="switch"
  aria-checked={checked}
  aria-label={ariaLabel}
  data-testid={testId}
  {disabled}
  onclick={() => onChange(!checked)}
  class="inline-flex shrink-0 items-center justify-center rounded-full transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
    ? 'min-h-[44px] min-w-[44px]'
    : 'p-1'}"
>
  <span
    class="relative inline-flex h-[1.375rem] w-[2.375rem] items-center rounded-full border transition-colors {checked
      ? 'border-status-online/50 bg-status-online/25'
      : 'border-border-default bg-bg-field'}"
  >
    <span
      class="inline-block h-[0.9375rem] w-[0.9375rem] rounded-full transition-transform duration-150 {checked
        ? 'translate-x-[1.125rem] bg-status-online'
        : 'translate-x-[0.1875rem] bg-text-muted'}"
    ></span>
  </span>
</button>
