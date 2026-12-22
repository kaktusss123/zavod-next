<script lang="ts">
  import {
    DEFAULT_NOTIFICATION_EVENTS,
    dispatchBrowserNotification,
    getBrowserNotificationPermission,
    playSubtleNotificationChime,
    primeNotificationAudio,
    requestBrowserNotificationPermission,
    type NotificationEvents,
  } from "../../lib/backgroundNotifications.js";
  import {
    DEFAULT_BUSY_SUBMIT_PREFERENCE,
    formatLocalPreferenceValue,
    isDefaultNotificationEvents,
    serializeNotificationEvents,
    type BusySubmitPreference,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import Switch from "../ui/Switch.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";
  import type { PendingResetPreview } from "./types.js";

  type NotificationPermissionState = NotificationPermission | "unsupported";

  interface Props {
    preferences: PreferencesStore;
    localNodeName?: string;
    isPhone?: boolean;
    highlightedField?: string | null;
    pendingReset: PendingResetPreview | null;
    onRequestReset: (preview: PendingResetPreview) => void;
    onConfirmReset: () => void;
    onCancelReset: () => void;
    onNotifySingleChange: (title: string, detail: string, spec: SinglePreferenceUndoSpec) => void;
  }

  let {
    preferences,
    localNodeName = "",
    isPhone = false,
    highlightedField = null,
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
  let testingNotification = $state(false);
  let testFeedback = $state<{
    readonly tone: "info" | "warning";
    readonly text: string;
  } | null>(null);

  $effect(() => {
    if (typeof window === "undefined") return;
    const syncPermission = () => {
      permissionState = getBrowserNotificationPermission();
    };
    window.addEventListener("focus", syncPermission);
    return () => {
      window.removeEventListener("focus", syncPermission);
    };
  });

  const busyOptions: readonly SegmentedOption<BusySubmitPreference>[] = [
    { value: "steer", label: "Уточнить сейчас", testId: "pref-busy-steer" },
    { value: "queue", label: "Поставить в очередь", testId: "pref-busy-queue" },
  ];

  const eventChips: readonly {
    readonly key: keyof NotificationEvents;
    readonly label: string;
  }[] = [
    { key: "waitingInput", label: "Ждёт ответа" },
    { key: "error", label: "Ошибка" },
    { key: "turnCompleted", label: "Ход завершён" },
  ];

  const modifiedBusy = $derived(
    preferences.busySubmitMode !== DEFAULT_BUSY_SUBMIT_PREFERENCE,
  );
  const modifiedEvents = $derived(
    !isDefaultNotificationEvents(preferences.notificationEvents),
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
      ? "Enter — уточнить текущий ход; ⌘/Ctrl+Enter — отправить так же и перейти к следующей задаче. Очередь доступна разово в меню кнопки отправки."
      : "Enter — поставить в очередь; ⌘/Ctrl+Enter — отправить так же и перейти к следующей задаче. Уточнение доступно разово в меню кнопки отправки.";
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
    testFeedback = null;
    preferences.setNotificationsEnabled(next);
    onNotifySingleChange(
      "Сохранено",
      `Уведомления в фоне: ${next ? "включены" : "выключены"}`,
      { field: "notificationsEnabled", previousValue: prev, expectedValue: next },
    );
    permissionState = getBrowserNotificationPermission();
    if (next && permissionState === "default") {
      requestingPermission = true;
      try {
        permissionState = await requestBrowserNotificationPermission();
      } finally {
        requestingPermission = false;
      }
    }
  }

  function handleEventsChange(next: NotificationEvents): void {
    const prev = { ...preferences.notificationEvents };
    if (
      prev.waitingInput === next.waitingInput &&
      prev.error === next.error &&
      prev.turnCompleted === next.turnCompleted
    ) {
      return;
    }
    preferences.setNotificationEvents(next);
    const saved = { ...preferences.notificationEvents };
    onNotifySingleChange(
      "Сохранено",
      `О чём сообщать: ${formatLocalPreferenceValue("notificationEvents", serializeNotificationEvents(saved))}`,
      { field: "notificationEvents", previousValue: prev, expectedValue: saved },
    );
  }

  function handleSoundToggle(next: boolean): void {
    const prev = preferences.notificationsSound;
    if (prev === next) return;
    testFeedback = null;
    if (next) {
      primeNotificationAudio();
    }
    preferences.setNotificationsSound(next);
    onNotifySingleChange(
      "Сохранено",
      `Тихий звук уведомлений: ${next ? "включён" : "выключен"}`,
      { field: "notificationsSound", previousValue: prev, expectedValue: next },
    );
  }

  async function handleTestNotification(): Promise<void> {
    const wantNotify = preferences.notificationsEnabled;
    const wantSound = preferences.notificationsSound;
    if (!wantNotify && !wantSound) return;

    testingNotification = true;
    testFeedback = null;
    try {
      // Prime audio synchronously inside the click gesture before any awaited
      // permission prompt can consume transient user activation.
      if (wantSound) {
        primeNotificationAudio();
      }

      let currentPermission = getBrowserNotificationPermission();
      if (wantNotify && currentPermission === "default") {
        currentPermission = await requestBrowserNotificationPermission();
      }
      permissionState = currentPermission;

      const soundPlayed = wantSound
        ? await playSubtleNotificationChime("waiting_input")
        : false;

      const notificationSent = wantNotify
        ? dispatchBrowserNotification(
            {
              nodeId: "test",
              sessionId: "preview",
              title: "ZAVOD",
              kind: "waiting_input",
              body: "Тестовое уведомление — доставка работает",
            },
            { notify: true, sound: false },
          )
        : false;

      if (wantNotify && wantSound) {
        if (notificationSent && soundPlayed) {
          testFeedback = {
            tone: "info",
            text: "Отправлено тестовое уведомление и воспроизведён звук.",
          };
        } else if (notificationSent) {
          testFeedback = {
            tone: "warning",
            text: "Уведомление отправлено, но браузер не дал воспроизвести звук.",
          };
        } else if (soundPlayed) {
          testFeedback = {
            tone: "warning",
            text:
              currentPermission === "denied"
                ? "Звук воспроизведён, но системные уведомления заблокированы браузером."
                : "Звук воспроизведён, но системные уведомления недоступны в этом браузере.",
          };
        } else {
          testFeedback = {
            tone: "warning",
            text:
              currentPermission === "denied"
                ? "Браузер заблокировал уведомления и не дал воспроизвести звук."
                : "Не удалось отправить уведомление и воспроизвести звук.",
          };
        }
      } else if (wantNotify) {
        testFeedback = notificationSent
          ? { tone: "info", text: "Отправлено тестовое уведомление." }
          : {
              tone: "warning",
              text:
                currentPermission === "denied"
                  ? "Браузер заблокировал уведомления для этого адреса — разрешите их в настройках сайта."
                  : currentPermission === "unsupported"
                    ? "Системные уведомления не поддерживаются этим браузером."
                    : "Не удалось отправить уведомление — подтвердите разрешение в браузере.",
            };
      } else {
        testFeedback = soundPlayed
          ? { tone: "info", text: "Воспроизведён тестовый звук." }
          : {
              tone: "warning",
              text: "Не удалось воспроизвести звук — проверьте настройки звука браузера.",
            };
      }
    } finally {
      testingNotification = false;
    }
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
      title: "Сбросить «Ввод и уведомления»?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-delivery">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
        Ввод и уведомления
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
        Общие для всех браузеров, открытых через {localNodeName || "локальный узел"}.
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
    <SettingsResetPreview
      preview={pendingReset}
      onConfirm={onConfirmReset}
      onCancel={onCancelReset}
    />
  {/if}

  <SettingsSection title="Когда агент уже отвечает">
    <SettingsRow
      title="Enter во время работы"
      description={busyShortcutHint}
      fieldId="busySubmitMode"
      highlighted={highlightedField === "busySubmitMode"}
      modified={modifiedBusy}
      resetLabel="Сбросить отправку по умолчанию"
      resetTestId="pref-busy-reset"
      onReset={() => handleBusyChange(DEFAULT_BUSY_SUBMIT_PREFERENCE)}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={busyOptions}
          value={preferences.busySubmitMode}
          ariaLabel="Отправка во время работы"
          testId="pref-busy-submit-mode"
          {isPhone}
          onChange={handleBusyChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>

  <SettingsSection title="Уведомления в фоне">
    {#snippet action()}
      <Button
        variant="ghost"
        size="xs"
        disabled={testingNotification || (!preferences.notificationsEnabled && !preferences.notificationsSound)}
        data-testid="settings-notifications-test-btn"
        onclick={() => void handleTestNotification()}
      >
        <Icon name="bell" size={12} />
        <span>Проверить</span>
      </Button>
    {/snippet}

    <SettingsRow
      title="Системные уведомления"
      description="Когда вкладка в фоне или окно не в фокусе и в задаче наступило выбранное событие."
      fieldId="notificationsEnabled"
      highlighted={highlightedField === "notificationsEnabled"}
      modified={preferences.notificationsEnabled}
      resetLabel="Сбросить системные уведомления по умолчанию"
      resetTestId="pref-notifications-enabled-reset"
      onReset={() => void handleNotificationsToggle(false)}
      {isPhone}
    >
      {#snippet badge()}
        {#if preferences.notificationsEnabled}
          <Badge tone={permissionTone}>{permissionLabel}</Badge>
        {/if}
      {/snippet}
      {#snippet control()}
        <Switch
          checked={preferences.notificationsEnabled}
          ariaLabel="Системные уведомления в фоне"
          testId="pref-notifications-enabled"
          {isPhone}
          onChange={(next) => void handleNotificationsToggle(next)}
        />
      {/snippet}
    </SettingsRow>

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

    <SettingsRow
      title="О чём сообщать"
      description="Системные уведомления и звук."
      fieldId="notificationEvents"
      highlighted={highlightedField === "notificationEvents"}
      modified={modifiedEvents}
      resetLabel="Сбросить события уведомлений по умолчанию"
      resetTestId="pref-notification-events-reset"
      onReset={() => handleEventsChange({ ...DEFAULT_NOTIFICATION_EVENTS })}
      {isPhone}
    >
      {#snippet control()}
        <div
          role="group"
          aria-label="О чём сообщать"
          data-testid="pref-notification-events"
          class="flex flex-wrap items-center gap-1.5"
        >
          {#each eventChips as chip (chip.key)}
            {@const active = preferences.notificationEvents[chip.key]}
            <button
              type="button"
              data-testid="pref-notif-event-{chip.key}"
              aria-pressed={active}
              onclick={() =>
                handleEventsChange({
                  ...preferences.notificationEvents,
                  [chip.key]: !active,
                })}
              class="inline-flex items-center rounded-full border px-3 py-1 text-xs transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring {isPhone
                ? 'min-h-[44px]'
                : 'min-h-[28px]'} {active
                ? 'border-card-active-border/70 bg-bg-elevated font-medium text-text-primary'
                : 'border-border-subtle bg-bg-field text-text-muted hover:border-border-default hover:text-text-primary'}"
            >
              {chip.label}
            </button>
          {/each}
        </div>
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Тихий звуковой сигнал"
      description="Короткий мягкий тон, когда вкладка в фоне или окно не в фокусе. Работает и без системных уведомлений."
      fieldId="notificationsSound"
      highlighted={highlightedField === "notificationsSound"}
      modified={preferences.notificationsSound}
      resetLabel="Сбросить звук уведомлений по умолчанию"
      resetTestId="pref-notifications-sound-reset"
      onReset={() => handleSoundToggle(false)}
      {isPhone}
    >
      {#snippet control()}
        <Switch
          checked={preferences.notificationsSound}
          ariaLabel="Тихий звуковой сигнал уведомлений"
          testId="pref-notifications-sound"
          {isPhone}
          onChange={handleSoundToggle}
        />
      {/snippet}
    </SettingsRow>

    {#if testFeedback}
      <div
        role="status"
        data-testid="settings-notifications-test-feedback"
        class="px-4 py-2.5 text-xs {testFeedback.tone === 'warning'
          ? 'bg-status-warning-soft/35 text-text-secondary'
          : 'bg-bg-elevated/60 text-text-secondary'}"
      >
        {testFeedback.text}
      </div>
    {/if}
  </SettingsSection>
</div>
