<script module lang="ts">
  export interface SelectMenuOption<V extends string = string> {
    readonly value: V;
    readonly label: string;
    readonly description?: string;
    readonly meta?: string;
    readonly tone?: "default" | "amber";
    readonly fontFamily?: string;
    readonly disabled?: boolean;
  }
</script>

<script lang="ts" generics="T extends string">
  import { Popover } from "bits-ui";
  import { tick } from "svelte";
  import Icon from "./Icon.svelte";

  interface Props {
    options: readonly SelectMenuOption<T>[];
    value: T | null | undefined;
    ariaLabel: string;
    placeholder?: string;
    disabled?: boolean;
    isPhone?: boolean;
    align?: "start" | "end" | "center";
    side?: "bottom" | "top";
    triggerClass?: string;
    menuClass?: string;
    testId?: string;
    id?: string;
    onChange: (value: T) => void;
  }

  let {
    options,
    value,
    ariaLabel,
    placeholder = "Выбрать…",
    disabled = false,
    isPhone = false,
    align = "start",
    side = "bottom",
    triggerClass = "",
    menuClass = "",
    testId,
    id,
    onChange,
  }: Props = $props();

  let open = $state(false);
  let openedByKeyboard = false;
  let triggerEl = $state<HTMLButtonElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);

  const selectedOption = $derived(options.find((o) => o.value === value) ?? null);
  const triggerIsAmber = $derived(selectedOption?.tone === "amber");

  function mergeFloatingStyle(style: unknown, zIndex: string): string {
    const base = typeof style === "string" ? style.trim() : "";
    if (!base) return `z-index: ${zIndex};`;
    return base.endsWith(";") ? `${base} z-index: ${zIndex};` : `${base}; z-index: ${zIndex};`;
  }

  async function focusOption(index: number): Promise<void> {
    await tick();
    const btns = listEl?.querySelectorAll<HTMLButtonElement>('[role="option"]:not(:disabled)');
    if (!btns || btns.length === 0) return;
    const clamped = Math.max(0, Math.min(index, btns.length - 1));
    btns[clamped]?.focus();
  }

  function handleTriggerKeydown(
    event: KeyboardEvent,
    bitsKeydown?: (e: KeyboardEvent) => void,
  ): void {
    if (disabled) return;
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      openedByKeyboard = true;
      if (!open) {
        open = true;
      } else {
        const enabledOpts = options.filter((o) => !o.disabled);
        const selectedIdx = enabledOpts.findIndex((o) => o.value === value);
        const targetIdx =
          selectedIdx >= 0
            ? selectedIdx
            : event.key === "ArrowUp"
              ? enabledOpts.length - 1
              : 0;
        void focusOption(targetIdx);
      }
      return;
    }
    if (event.key === "Enter" || event.key === " ") {
      openedByKeyboard = true;
    }
    bitsKeydown?.(event);
  }

  function handleListKeydown(
    event: KeyboardEvent,
    bitsKeydown?: (e: KeyboardEvent) => void,
  ): void {
    const btns = Array.from(
      listEl?.querySelectorAll<HTMLButtonElement>('[role="option"]:not(:disabled)') ?? [],
    );
    if (btns.length === 0) {
      bitsKeydown?.(event);
      return;
    }
    const currentIdx = btns.findIndex((b) => b === document.activeElement);
    if (event.key === "ArrowDown") {
      event.preventDefault();
      btns[(currentIdx + 1 + btns.length) % btns.length]?.focus();
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      btns[(currentIdx - 1 + btns.length) % btns.length]?.focus();
    } else if (event.key === "Home") {
      event.preventDefault();
      btns[0]?.focus();
    } else if (event.key === "End") {
      event.preventDefault();
      btns[btns.length - 1]?.focus();
    } else if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      open = false;
      triggerEl?.focus();
    } else {
      bitsKeydown?.(event);
    }
  }

  function selectOption(opt: SelectMenuOption<T>): void {
    if (opt.disabled) return;
    open = false;
    if (opt.value !== value) {
      onChange(opt.value);
    }
    triggerEl?.focus();
  }

  $effect(() => {
    if (open) {
      if (openedByKeyboard) {
        const enabledOpts = options.filter((o) => !o.disabled);
        const selectedIdx = enabledOpts.findIndex((o) => o.value === value);
        void focusOption(selectedIdx >= 0 ? selectedIdx : 0);
      }
    } else {
      openedByKeyboard = false;
    }
  });
</script>

<Popover.Root bind:open>
  <Popover.Trigger {id} {disabled}>
    {#snippet child({ props })}
      <button
        {...props}
        bind:this={triggerEl}
        type="button"
        {disabled}
        data-testid={testId}
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        onpointerdown={() => {
          openedByKeyboard = false;
        }}
        onkeydown={(e) =>
          handleTriggerKeydown(e, props.onkeydown as ((ev: KeyboardEvent) => void) | undefined)}
        class="inline-flex items-center justify-between gap-2 rounded-[0.4375rem] border px-2.5 text-[0.8125rem] leading-tight transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
          ? 'min-h-[44px]'
          : 'h-[2.125rem]'} {triggerIsAmber
          ? 'border-[rgba(227,163,59,0.42)] bg-[rgba(227,163,59,0.12)] text-[#f3c169] hover:bg-[rgba(227,163,59,0.18)]'
          : 'border-border-default bg-bg-field text-text-primary hover:border-border-strong hover:bg-bg-surface'} {triggerClass}"
      >
        <span
          class="min-w-0 truncate"
          style:font-family={selectedOption?.fontFamily}
        >
          {selectedOption?.label ?? placeholder}
        </span>
        <Icon
          name="chevron-down"
          size={13}
          class="shrink-0 text-text-muted transition-transform duration-150 {open ? 'rotate-180' : ''}"
        />
      </button>
    {/snippet}
  </Popover.Trigger>

  <Popover.Portal>
    <Popover.Content
      {side}
      {align}
      sideOffset={6}
      collisionPadding={12}
      avoidCollisions={true}
      sticky="always"
      updatePositionStrategy="always"
      onOpenAutoFocus={(e) => e.preventDefault()}
      style="z-index: var(--zavod-z-popover-top, 65);"
    >
      {#snippet child({ wrapperProps, props })}
        <div
          {...wrapperProps}
          style={mergeFloatingStyle(wrapperProps.style, "var(--zavod-z-popover-top, 65)")}
        >
          <div
            {...props}
            bind:this={listEl}
            role="listbox"
            tabindex="-1"
            aria-label={ariaLabel}
            onkeydown={(e) =>
              handleListKeydown(e, props.onkeydown as ((ev: KeyboardEvent) => void) | undefined)}
            data-testid={testId ? `${testId}-menu` : undefined}
            style={mergeFloatingStyle(props.style, "var(--zavod-z-popover-top, 65)")}
            class="max-h-[min(20rem,70vh)] min-w-[13rem] max-w-[min(22rem,calc(100vw-24px))] overflow-y-auto overscroll-contain rounded-[0.8125rem] border border-[#383838] bg-[#151515] p-[0.3125rem] text-[#eeeeee] shadow-[0_12px_36px_rgba(0,0,0,0.44),0_2px_6px_rgba(0,0,0,0.31)] focus:!outline-none {menuClass}"
          >
            <div class="grid gap-[2px]">
            {#each options as opt (opt.value)}
              {@const selected = opt.value === value}
              <button
                type="button"
                role="option"
                aria-selected={selected}
                disabled={Boolean(opt.disabled)}
                data-value={opt.value}
                data-testid={testId ? `${testId}-opt-${opt.value}` : undefined}
                onclick={() => selectOption(opt)}
                class="flex w-full flex-col gap-0.5 rounded-[0.5rem] px-[0.6875rem] py-[0.5rem] text-left transition-colors cursor-pointer focus-visible:!outline-2 focus-visible:!-outline-offset-2 focus-visible:!outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
                  ? 'min-h-[44px] justify-center'
                  : ''} {selected
                  ? 'bg-[#252525] text-[#f0f0f0]'
                  : 'bg-transparent text-[#d8d8d8] hover:bg-[#303030] hover:text-[#f0f0f0]'}"
              >
                <span class="flex w-full items-center justify-between gap-2 text-[0.8125rem] font-medium">
                  <span
                    class="min-w-0 truncate {opt.tone === 'amber' ? 'text-[#efb17e]' : ''}"
                    style:font-family={opt.fontFamily}
                  >
                    {opt.label}
                  </span>
                  <span class="inline-flex shrink-0 items-center gap-1.5">
                    {#if opt.meta}
                      <span class="font-mono text-[0.6875rem] font-normal text-[#adadad]">
                        {opt.meta}
                      </span>
                    {/if}
                    {#if selected}
                      <Icon name="check" size={14} class="shrink-0 text-[#eaeaea]" />
                    {/if}
                  </span>
                </span>
                {#if opt.description}
                  <span class="text-[0.75rem] leading-[1.35] font-normal text-[#adadad]">
                    {opt.description}
                  </span>
                {/if}
              </button>
            {/each}
            </div>
          </div>
        </div>
      {/snippet}
    </Popover.Content>
  </Popover.Portal>
</Popover.Root>
