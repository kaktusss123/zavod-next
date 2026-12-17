<script lang="ts">
  import {
    getBrowserNotificationPermission,
    requestBrowserNotificationPermission,
  } from "../../lib/backgroundNotifications.js";

  type NotificationPermissionState = NotificationPermission | "unsupported";
  import {
    DEFAULT_BUSY_SUBMIT_PREFERENCE,
    formatLocalPreferenceValue,
    type BusySubmitPreference,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Switch from "../ui/Switch.svelte";
  import type { PendingResetPreview } from "./types.js";

  interface Props {
    preferences: PreferencesStore;
    isPhone?: boolean;
    pendingReset: PendingResetPreview | null;
    onRequestReset: (preview: PendingResetPreview) => void;
    onConfirmReset: () => void;
    onCancelReset: () => void;
    onNotifySingleChange: (title: string, detail: string, spec: SinglePreferenceUndoSpec) => void;
  }

  let {
    preferences,
    isPhone = false,
    pendingReset,
    onRequestReset,
    onConfirmReset,
    onCancelReset,
    onNotifySingleChange,
  }: Props = $props();

  let permissionState = $state<NotificationPermissionState>(
    getBrowserNotificationPermission(),
  );
  let requestingPermission = $state(false);

  const busyOptions: readonly SegmentedOption<BusySubmitPreference>[] = [
    { value: "steer", label: "Уточнить сейчас", testId: "pref-busy-steer" },
    { value: "queue", label: "Поставить в очередь", testId: "pref-busy-queue" },
  ];

  const modifiedBusy = $derived(
    preferences.busySubmitMode !== DEFAULT_BUSY_SUBMIT_PREFERENCE,
  );
  const deliveryModified = $derived(
    preferences.getModifiedFieldsForSection("delivery"),
  );
  const showingDeliveryReset = $derived(pendingReset?.target === "delivery");

  const busyShortcutHint = $derived.by(() => {
    if (isPhone) {
      return preferences.busySubmitMode === "steer"
        ? "При активном ответе сообщение сразу уточнит текущий ход агента."
        : "При активном ответе сообщение встанет в очередь до завершения текущего хода.";
    }
    return preferences.busySubmitMode === "steer"
      ? "Enter — уточнить текущий ход; ⌘/Ctrl+Enter — поставить в очередь."
      : "Enter — поставить в очередь; ⌘/Ctrl+Enter — уточнить текущий ход.";
  });

  const permissionLabel = $derived.by(() => {
    if (permissionState === "granted") return "Разрешены в браузере";
    if (permissionState === "denied") return "Заблокированы в браузере";
    if (permissionState === "unsupported") return "Не поддерживаются браузером";
    return "Нужно разрешение браузера";
  });

  const permissionTone = $derived<"online" | "warning" | "neutral">(
    permissionState === "granted"
      ? "online"
      : permissionState === "denied"
        ? "warning"
        : "neutral",
  );

  function handleBusyChange(next: BusySubmitPreference): void {
    const prev = preferences.busySubmitMode;
    if (prev === next) return;
    preferences.setBusySubmitMode(next);
    onNotifySingleChange(
      "Сохранено",
      `Отправка во время работы: ${formatLocalPreferenceValue("busySubmitMode", next)}`,
      { field: "busySubmitMode", previousValue: prev, expectedValue: next },
    );
  }

  async function handleNotificationsToggle(next: boolean): Promise<void> {
    const prev = preferences.notificationsEnabled;
    if (prev === next) return;
    preferences.setNotificationsEnabled(next);
    onNotifySingleChange(
      "Сохранено",
      `Уведомления в фоне: ${next ? "включены" : "выключены"}`,
      { field: "notificationsEnabled", previousValue: prev, expectedValue: next },
    );
    if (next && permissionState === "default") {
      requestingPermission = true;
      try {
        permissionState = await requestBrowserNotificationPermission();
      } finally {
        requestingPermission = false;
      }
    }
  }

  function handleSoundToggle(next: boolean): void {
    const prev = preferences.notificationsSound;
    if (prev === next) return;
    preferences.setNotificationsSound(next);
    onNotifySingleChange(
      "Сохранено",
      `Тихий звук уведомлений: ${next ? "включён" : "выключен"}`,
      { field: "notificationsSound", previousValue: prev, expectedValue: next },
    );
  }

  async function handleRequestPermission(): Promise<void> {
    requestingPermission = true;
    try {
      permissionState = await requestBrowserNotificationPermission();
    } finally {
      requestingPermission = false;
    }
  }

  function openDeliveryResetPreview(): void {
    const changes = preferences.getModifiedFieldsForSection("delivery");
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "delivery",
      target: "delivery",
      title: "Сбросить «Отправка и уведомления»?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-delivery">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
        Отправка и уведомления
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted">
        Поведение отправки во время активного хода и фоновые уведомления браузера.
      </p>
    </div>
    {#if deliveryModified.length > 0 && !showingDeliveryReset}
      <Button
        variant="ghost"
        size="sm"
        data-testid="settings-reset-section-btn"
        onclick={openDeliveryResetPreview}
      >
        <Icon name="rotate-ccw" size={13} />
        <span>Сбросить раздел</span>
      </Button>
    {/if}
  </div>

  {#if showingDeliveryReset && pendingReset}
    <div
      data-testid="settings-reset-preview"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/50 p-3.5 text-xs"
    >
      <div class="font-medium text-text-primary">{pendingReset.title}</div>
      <ul class="mt-2 space-y-1 text-text-secondary">
        {#each pendingReset.changes as change (change.field)}
          <li>
            {change.label}:
            <span class="text-text-muted">
              {formatLocalPreferenceValue(change.field, change.previousValue)}
            </span>
            →
            <span class="font-medium text-text-primary">
              {formatLocalPreferenceValue(change.field, change.nextValue)}
            </span>
          </li>
        {/each}
      </ul>
      <div class="mt-3 flex flex-wrap gap-2">
        <Button
          variant="warning"
          size="sm"
          data-testid="settings-reset-confirm-btn"
          onclick={onConfirmReset}
        >
          Сбросить по умолчанию
        </Button>
        <Button
          variant="secondary"
          size="sm"
          data-testid="settings-reset-cancel-btn"
          onclick={onCancelReset}
        >
          Отмена
        </Button>
      </div>
    </div>
  {/if}

  <section class="space-y-2.5">
    <div class="flex items-center justify-between gap-2">
      <h3 class="text-[0.8125rem] font-medium text-text-secondary">Отправка</h3>
      {#if modifiedBusy}
        <button
          type="button"
          aria-label="Сбросить отправку по умолчанию"
          title="Сбросить по умолчанию"
          onclick={() => handleBusyChange(DEFAULT_BUSY_SUBMIT_PREFERENCE)}
          class="inline-flex h-6 w-6 items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer"
        >
          <Icon name="rotate-ccw" size={12} />
        </button>
      {/if}
    </div>

    <div class="rounded-lg border border-border-subtle bg-bg-surface">
      <div class="flex flex-col gap-3 px-4 py-3.5 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">
            Когда агент уже отвечает
          </div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            {busyShortcutHint}
          </p>
        </div>
        <div class="shrink-0">
          <SegmentedControl
            options={busyOptions}
            value={preferences.busySubmitMode}
            ariaLabel="Отправка во время работы"
            testId="pref-busy-submit-mode"
            {isPhone}
            onChange={handleBusyChange}
          />
        </div>
      </div>
    </div>
  </section>

  <section class="space-y-2.5">
    <h3 class="text-[0.8125rem] font-medium text-text-secondary">
      Уведомления в фоне
    </h3>

    <div class="divide-y divide-border-subtle rounded-lg border border-border-subtle bg-bg-surface">
      <div class="flex items-center justify-between gap-4 px-4 py-3.5">
        <div class="min-w-0 flex-1">
          <div class="flex flex-wrap items-center gap-2">
            <span class="text-[0.8125rem] font-medium text-text-primary">
              Системные уведомления
            </span>
            {#if preferences.notificationsEnabled}
              <Badge tone={permissionTone}>{permissionLabel}</Badge>
            {/if}
          </div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Когда вкладка свёрнута, а агент ждёт ответа или остановился с ошибкой.
          </p>
        </div>
        <Switch
          checked={preferences.notificationsEnabled}
          ariaLabel="Системные уведомления в фоне"
          testId="pref-notifications-enabled"
          {isPhone}
          onChange={(next) => void handleNotificationsToggle(next)}
        />
      </div>

      {#if preferences.notificationsEnabled && permissionState !== "granted" && permissionState !== "unsupported"}
        <div class="flex flex-wrap items-center justify-between gap-2 bg-status-warning-soft/35 px-4 py-2.5 text-xs">
          <span class="text-text-secondary">
            {permissionState === "denied"
              ? "Браузер заблокировал уведомления для этого адреса — разрешите их в настройках сайта."
              : "Чтобы получать уведомления в фоне, подтвердите запрос браузера."}
          </span>
          {#if permissionState === "default"}
            <Button
              variant="secondary"
              size="sm"
              disabled={requestingPermission}
              data-testid="settings-notifications-request-btn"
              onclick={() => void handleRequestPermission()}
            >
              Разрешить
            </Button>
          {/if}
        </div>
      {/if}

      <div class="flex items-center justify-between gap-4 px-4 py-3.5">
        <div class="min-w-0 flex-1">
          <div class="text-[0.8125rem] font-medium text-text-primary">
            Тихий звуковой сигнал
          </div>
          <p class="mt-0.5 text-xs leading-relaxed text-text-muted">
            Короткий мягкий тон при ожидании ответа в фоновой вкладке. Работает независимо от системных уведомлений.
          </p>
        </div>
        <Switch
          checked={preferences.notificationsSound}
          ariaLabel="Тихий звуковой сигнал уведомлений"
          testId="pref-notifications-sound"
          {isPhone}
          onChange={handleSoundToggle}
        />
      </div>
    </div>
  </section>
</div>
