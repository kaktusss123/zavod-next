<script lang="ts">
  import { Dialog } from "bits-ui";
  import { tick } from "svelte";
  import { isTouchPhoneInput } from "../../lib/composerActions.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    parseBusySubmitPreference,
    type BusySubmitPreference,
    type PreferencesStore,
  } from "../../stores/preferences.svelte.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    open: boolean;
    preferences: PreferencesStore;
    isPhone?: boolean;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    preferences,
    isPhone = false,
    onClose,
    onAfterClose,
  }: Props = $props();

  const uid = $props.id();
  const busyModeSelectId = `${uid}-busy-mode`;
  const busyModeDescId = `${uid}-busy-mode-desc`;

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);

  const OPTIONS: readonly {
    readonly value: BusySubmitPreference;
    readonly label: string;
    readonly desktopDescription: string;
    readonly touchDescription: string;
  }[] = [
    {
      value: "steer",
      label: "Уточнить сейчас",
      desktopDescription:
        "По умолчанию кнопка пытается отправить уточнение в текущий ход. ⌘ Enter — разово поставить в очередь.",
      touchDescription:
        "По умолчанию кнопка пытается отправить уточнение в текущий ход. Удержание кнопки откроет разовый выбор.",
    },
    {
      value: "queue",
      label: "Поставить в очередь",
      desktopDescription:
        "По умолчанию кнопка добавляет сообщение в очередь. ⌘ Enter — разово попытаться уточнить текущий ход.",
      touchDescription:
        "По умолчанию кнопка добавляет сообщение в очередь. Удержание кнопки откроет разовый выбор.",
    },
  ];

  const activeOption = $derived(
    OPTIONS.find((opt) => opt.value === preferences.busySubmitMode) ?? OPTIONS[0],
  );
  const useTouchHint = $derived(isPhone || isTouchPhoneInput(isPhone));
  const activeDescription = $derived(
    useTouchHint ? activeOption.touchDescription : activeOption.desktopDescription,
  );

  function handleBusyModeChange(event: Event): void {
    const target = event.currentTarget as HTMLSelectElement;
    preferences.setBusySubmitMode(parseBusySubmitPreference(target.value));
  }

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay class="fixed inset-0 z-40 bg-black/65 backdrop-blur-[1px]" />
    <Dialog.Content
      bind:ref={dialogEl}
      data-testid="settings-modal"
      onOpenAutoFocus={(event) => {
        event.preventDefault();
        void focusInitialControl();
      }}
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      class="fixed top-1/2 left-1/2 z-50 flex max-h-[85dvh] w-[min(540px,calc(100vw-16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel shadow-2xl"
    >
      <div class="flex items-center justify-between gap-2 border-b border-border-subtle px-4 py-3">
        <Dialog.Title class="flex min-w-0 items-center gap-1.5 text-[13px] font-medium text-text-primary">
          <span class="truncate">Настройки</span>
          <span class="text-text-faint">·</span>
          <span class="truncate text-text-muted">Этот браузер</span>
        </Dialog.Title>
        <Dialog.Close
          bind:ref={closeButtonEl}
          class="inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
          aria-label="Закрыть настройки"
        >
          <Icon name="x" size={16} />
        </Dialog.Close>
      </div>

      <div class="min-h-0 flex-1 overflow-y-auto overscroll-contain px-4 py-4">
        <section class="space-y-2.5" aria-labelledby="settings-delivery-heading">
          <h3
            id="settings-delivery-heading"
            class="text-[13px] font-medium text-text-primary"
          >
            Отправка
          </h3>

          <div
            data-testid="pref-busy-mode-row"
            class="flex flex-col gap-3 rounded-xl border border-border-default bg-bg-surface/60 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between sm:gap-4"
          >
            <div class="min-w-0 flex-1 space-y-1">
              <label
                for={busyModeSelectId}
                class="block text-[13px] font-medium text-text-primary"
              >
                Отправка во время работы
              </label>
              <Dialog.Description
                id={busyModeDescId}
                class="text-[12px] leading-[18px] text-text-secondary"
              >
                {activeDescription}
              </Dialog.Description>
            </div>

            <div class="relative w-full shrink-0 sm:w-auto sm:min-w-[196px]">
              <select
                id={busyModeSelectId}
                aria-describedby={busyModeDescId}
                data-testid="pref-busy-mode-select"
                value={preferences.busySubmitMode}
                onchange={handleBusyModeChange}
                class="w-full appearance-none rounded-lg border border-border-default bg-bg-panel pl-3 pr-9 text-[13px] font-medium text-text-primary transition-colors hover:border-border-strong focus:border-accent focus:outline-none focus-visible:ring-2 focus-visible:ring-accent/40 cursor-pointer {isPhone
                  ? 'min-h-[44px] py-2'
                  : 'h-9 py-1.5'}"
              >
                {#each OPTIONS as option (option.value)}
                  <option value={option.value}>{option.label}</option>
                {/each}
              </select>
              <Icon
                name="chevron-down"
                size={14}
                class="pointer-events-none absolute top-1/2 right-3 -translate-y-1/2 text-text-muted"
              />
            </div>
          </div>
        </section>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
