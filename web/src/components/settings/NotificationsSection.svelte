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
    DEFAULT_NOTIFICATION_SCOPE_PREFERENCE,
    DEFAULT_SNOOZE_EVENING_HOUR,
    DEFAULT_SNOOZE_MORNING_HOUR,
    MAX_SNOOZE_EVENING_HOUR,
    MAX_SNOOZE_MORNING_HOUR,
    MIN_SNOOZE_EVENING_HOUR,
    MIN_SNOOZE_MORNING_HOUR,
    formatLocalPreferenceValue,
    isDefaultNotificationEvents,
    notificationEventsEqual,
    serializeNotificationEvents,
    type NotificationScopePreference,
    type PreferencesStore,
    type SinglePreferenceUndoSpec,
  } from "../../stores/preferences.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";
  import SelectMenu, { type SelectMenuOption } from "../ui/SelectMenu.svelte";
  import Switch from "../ui/Switch.svelte";
  import SettingsResetPreview from "./SettingsResetPreview.svelte";
  import SettingsRow from "./SettingsRow.svelte";
  import SettingsSection from "./SettingsSection.svelte";
  import type { PendingResetPreview } from "./types.js";

  type NotificationPermissionState = NotificationPermission | "unsupported";

  interface Props {
    preferences: PreferencesStore;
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

  const scopeOptions: readonly SegmentedOption<NotificationScopePreference>[] = [
    { value: "background", label: "Только в фоне", testId: "pref-notif-scope-background" },
    {
      value: "background_or_inactive",
      label: "В фоне и другие задачи",
      testId: "pref-notif-scope-inactive",
    },
  ];

  const eventChips: readonly {
    readonly key: keyof NotificationEvents;
    readonly label: string;
  }[] = [
    { key: "waitingInput", label: "Ждёт ответа" },
    { key: "error", label: "Ошибка" },
    { key: "snoozeWoken", label: "Напоминание (snooze)" },
    { key: "turnCompleted", label: "Ход завершён" },
  ];

  function buildHourOptions(min: number, max: number): readonly SelectMenuOption<string>[] {
    const out: SelectMenuOption<string>[] = [];
    for (let h = min; h <= max; h += 1) {
      out.push({
        value: String(h),
        label: `${String(h).padStart(2, "0")}:00`,
      });
    }
    return out;
  }

  const morningHourOptions = buildHourOptions(
    MIN_SNOOZE_MORNING_HOUR,
    MAX_SNOOZE_MORNING_HOUR,
  );
  const eveningHourOptions = buildHourOptions(
    MIN_SNOOZE_EVENING_HOUR,
    MAX_SNOOZE_EVENING_HOUR,
  );

  const modifiedScope = $derived(
    preferences.notificationScope !== DEFAULT_NOTIFICATION_SCOPE_PREFERENCE,
  );
  const modifiedEvents = $derived(
    !isDefaultNotificationEvents(preferences.notificationEvents),
  );
  const modifiedMorning = $derived(
    preferences.snoozeMorningHour !== DEFAULT_SNOOZE_MORNING_HOUR,
  );
  const modifiedEvening = $derived(
    preferences.snoozeEveningHour !== DEFAULT_SNOOZE_EVENING_HOUR,
  );
  const notificationsModified = $derived(
    preferences.getModifiedFieldsForSection("notifications"),
  );
  const showingReset = $derived(pendingReset?.target === "notifications");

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

  async function handleNotificationsToggle(next: boolean): Promise<void> {
    const prev = preferences.notificationsEnabled;
    if (prev === next) return;
    testFeedback = null;
    preferences.setNotificationsEnabled(next);
    onNotifySingleChange(
      "Сохранено",
      `Системные уведомления: ${next ? "включены" : "выключены"}`,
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

  function handleScopeChange(next: NotificationScopePreference): void {
    const prev = preferences.notificationScope;
    if (prev === next) return;
    preferences.setNotificationScope(next);
    onNotifySingleChange(
      "Сохранено",
      `Когда сообщать: ${formatLocalPreferenceValue("notificationScope", next)}`,
      { field: "notificationScope", previousValue: prev, expectedValue: next },
    );
  }

  function handleEventsChange(next: NotificationEvents): void {
    const prev = { ...preferences.notificationEvents };
    if (notificationEventsEqual(prev, next)) {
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

  function handleMorningHourChange(raw: string): void {
    const prev = preferences.snoozeMorningHour;
    const next = Number(raw);
    if (!Number.isInteger(next) || prev === next) return;
    preferences.setSnoozeMorningHour(next);
    onNotifySingleChange(
      "Сохранено",
      `Утро (Snooze): ${formatLocalPreferenceValue("snoozeMorningHour", String(next))}`,
      { field: "snoozeMorningHour", previousValue: prev, expectedValue: next },
    );
  }

  function handleEveningHourChange(raw: string): void {
    const prev = preferences.snoozeEveningHour;
    const next = Number(raw);
    if (!Number.isInteger(next) || prev === next) return;
    preferences.setSnoozeEveningHour(next);
    onNotifySingleChange(
      "Сохранено",
      `Вечер (Snooze): ${formatLocalPreferenceValue("snoozeEveningHour", String(next))}`,
      { field: "snoozeEveningHour", previousValue: prev, expectedValue: next },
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

  function openResetPreview(): void {
    const changes = preferences.getModifiedFieldsForSection("notifications");
    if (changes.length === 0) return;
    onRequestReset({
      sectionId: "notifications",
      target: "notifications",
      title: "Сбросить «Уведомления и таймеры»?",
      changes,
    });
  }
</script>

<div class="space-y-6" data-testid="settings-section-notifications">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary [text-wrap:balance]">
        Уведомления и таймеры
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted [text-wrap:pretty]">
        Сохраняются только в этом браузере и не влияют на другие устройства.
      </p>
    </div>
    {#if notificationsModified.length > 0 && !showingReset}
      <Button
        variant="ghost"
        size="sm"
        data-testid="settings-reset-notifications-btn"
        onclick={openResetPreview}
      >
        <Icon name="rotate-ccw" size={13} />
        <span>Сбросить раздел</span>
      </Button>
    {/if}
  </div>

  {#if showingReset && pendingReset}
    <SettingsResetPreview
      preview={pendingReset}
      onConfirm={onConfirmReset}
      onCancel={onCancelReset}
    />
  {/if}

  <SettingsSection title="Уведомления">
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
      description="Показывать уведомления браузера при наступлении выбранных событий."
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
          ariaLabel="Системные уведомления"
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
            : "Чтобы получать уведомления, подтвердите запрос браузера."}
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
      title="Когда показывать"
      description="Только когда вкладка в фоне или также о событиях в других (неоткрытых) задачах."
      fieldId="notificationScope"
      highlighted={highlightedField === "notificationScope"}
      modified={modifiedScope}
      resetLabel="Сбросить область уведомлений по умолчанию"
      resetTestId="pref-notification-scope-reset"
      onReset={() => handleScopeChange(DEFAULT_NOTIFICATION_SCOPE_PREFERENCE)}
      stacked={true}
      {isPhone}
    >
      {#snippet control()}
        <SegmentedControl
          options={scopeOptions}
          value={preferences.notificationScope}
          ariaLabel="Когда показывать уведомления"
          testId="pref-notification-scope"
          layout="equal"
          maxColumns={2}
          {isPhone}
          onChange={handleScopeChange}
        />
      {/snippet}
    </SettingsRow>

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
      description="Короткий мягкий тон при выбранных событиях. Работает и без системных уведомлений."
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

  <SettingsSection title="Откладывание (Snooze)">
    <SettingsRow
      title="Утро"
      description="Час по умолчанию для пресетов «Завтра» и «В понедельник»."
      fieldId="snoozeMorningHour"
      highlighted={highlightedField === "snoozeMorningHour"}
      modified={modifiedMorning}
      resetLabel="Сбросить утренний час по умолчанию"
      resetTestId="pref-snooze-morning-reset"
      onReset={() => handleMorningHourChange(String(DEFAULT_SNOOZE_MORNING_HOUR))}
      {isPhone}
    >
      {#snippet control()}
        <SelectMenu
          options={morningHourOptions}
          value={String(preferences.snoozeMorningHour)}
          ariaLabel="Утренний час откладывания"
          testId="pref-snooze-morning-hour"
          align="end"
          triggerClass="min-w-[6.5rem]"
          {isPhone}
          onChange={handleMorningHourChange}
        />
      {/snippet}
    </SettingsRow>

    <SettingsRow
      title="Вечер"
      description="Час для пресета «Сегодня вечером»."
      fieldId="snoozeEveningHour"
      highlighted={highlightedField === "snoozeEveningHour"}
      modified={modifiedEvening}
      resetLabel="Сбросить вечерний час по умолчанию"
      resetTestId="pref-snooze-evening-reset"
      onReset={() => handleEveningHourChange(String(DEFAULT_SNOOZE_EVENING_HOUR))}
      {isPhone}
    >
      {#snippet control()}
        <SelectMenu
          options={eveningHourOptions}
          value={String(preferences.snoozeEveningHour)}
          ariaLabel="Вечерний час откладывания"
          testId="pref-snooze-evening-hour"
          align="end"
          triggerClass="min-w-[6.5rem]"
          {isPhone}
          onChange={handleEveningHourChange}
        />
      {/snippet}
    </SettingsRow>
  </SettingsSection>
</div>
