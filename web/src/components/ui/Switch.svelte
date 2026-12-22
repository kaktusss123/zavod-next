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
    aria-hidden="true"
    class="relative inline-flex h-[1.25rem] w-[2.125rem] items-center rounded-full border p-[2px] transition-colors duration-150 {checked
      ? 'border-transparent bg-switch-on'
      : 'border-border-default bg-switch-off'}"
  >
    <span
      class="inline-block h-[1rem] w-[1rem] rounded-full transition-transform duration-150 {checked
        ? 'translate-x-[0.875rem] bg-text-primary'
        : 'translate-x-0 bg-text-secondary'}"
    ></span>
  </span>
</button>
