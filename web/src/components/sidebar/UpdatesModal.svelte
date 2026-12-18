<script lang="ts">
  import { Dialog } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { NodeInfo, NodeUpdateStatus } from "../../gen/client.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import {
    formatBuildLabel,
    formatChannelLabel,
    formatDisabledReason,
    formatNonResumableReasons,
    formatProgressPercent,
    formatUpdateCheckTime,
    hasActiveSessionsNotice,
    isDowngradeAvailable,
    isUpdateActionable,
    isUpdateAvailable,
    isUpdateBusy,
    safeReleaseUrl,
  } from "../../lib/updates.js";
  import {
    isLocalNode as checkIsLocalNode,
    normalizeNodeColorId,
    resolveLocalNodeId,
    resolveNodeIcon,
  } from "../../lib/nodeIcons.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";

  interface Props {
    open: boolean;
    updates: UpdatesStore;
    nodes: readonly NodeInfo[];
    localNodeId?: string | null;
    preferences?: PreferencesStore;
    isPhone?: boolean;
    onClose: () => void;
    onAfterClose?: () => void;
  }

  let {
    open = $bindable(),
    updates,
    nodes,
    localNodeId = null,
    preferences,
    isPhone = false,
    onClose,
    onAfterClose,
  }: Props = $props();

  const uid = $props.id();
  const zavodHeadingId = `${uid}-updates-zavod`;

  let dialogEl = $state<HTMLElement | null>(null);
  let closeButtonEl = $state<HTMLElement | null>(null);

  async function focusInitialControl(): Promise<void> {
    await tick();
    if (!open || !dialogEl?.isConnected) return;
    if (dialogEl.contains(document.activeElement)) return;
    restoreFocusWithoutTooltip(closeButtonEl ?? dialogEl);
  }

  const effectiveLocalNodeId = $derived(
    resolveLocalNodeId(nodes, localNodeId),
  );

  function isLocalNode(node: NodeInfo): boolean {
    return checkIsLocalNode(node, effectiveLocalNodeId);
  }

  function getNodeName(node: NodeInfo): string {
    return preferences ? preferences.getNodeDisplayName(node) : node.name;
  }

  const orderedNodes = $derived.by<NodeInfo[]>(() => {
    return [...nodes].sort((a, b) => {
      const aLocal = isLocalNode(a);
      const bLocal = isLocalNode(b);
      if (aLocal !== bLocal) return aLocal ? -1 : 1;
      if (a.state !== b.state) return a.state === "online" ? -1 : 1;
      const nameCmp = getNodeName(a).localeCompare(getNodeName(b), undefined, {
        numeric: true,
      });
      if (nameCmp !== 0) return nameCmp;
      return a.nodeId.localeCompare(b.nodeId, undefined, { numeric: true });
    });
  });

  const hasOnlineUpdatableNodes = $derived(
    orderedNodes.some(
      (node) => node.state === "online" && node.supportsUpdates === true,
    ),
  );

  const actionableNodes = $derived(
    orderedNodes.filter(
      (node) =>
        node.state === "online" &&
        node.supportsUpdates === true &&
        isUpdateActionable(updates.statusByNode[node.nodeId], true),
    ),
  );

  const availableCount = $derived(
    orderedNodes.filter((node) =>
      isUpdateAvailable(updates.statusByNode[node.nodeId]),
    ).length,
  );

  const mixedChannelsNotice = $derived.by<string | null>(() => {
    let hasEdge = false;
    let hasStable = false;
    let localChannel: string | null = null;
    let remoteHasEdge = false;

    for (const node of orderedNodes) {
      if (node.state !== "online") continue;
      const ch = updates.statusByNode[node.nodeId]?.channel;
      if (ch !== "edge" && ch !== "stable") continue;
      if (ch === "edge") hasEdge = true;
      if (ch === "stable") hasStable = true;
      if (isLocalNode(node)) {
        localChannel = ch;
      } else if (ch === "edge") {
        remoteHasEdge = true;
      }
    }
    if (!hasEdge || !hasStable) return null;
    if (localChannel === "stable" && remoteHasEdge) {
      return "Узлы на разных каналах: Hub на stable, а удалённый узел на edge. Новые возможности edge-узла не появятся в интерфейсе, пока Hub не обновится.";
    }
    return "Узлы на разных каналах (edge и stable). Базовый протокол совместим, но новые функции edge будут недоступны на stable-узлах до выхода релиза.";
  });

  const checkTiming = $derived.by(() => {
    let latestCheckedMs = -Infinity;
    let latestCheckedIso: string | null = null;
    let earliestNextMs = Infinity;
    let earliestNextIso: string | null = null;

    for (const node of orderedNodes) {
      const status = updates.statusByNode[node.nodeId];
      if (!status) continue;
      if (status.lastCheckedAt) {
        const ms = Date.parse(status.lastCheckedAt);
        if (!Number.isNaN(ms) && ms > latestCheckedMs) {
          latestCheckedMs = ms;
          latestCheckedIso = status.lastCheckedAt;
        }
      }
      if (status.nextCheckAt) {
        const ms = Date.parse(status.nextCheckAt);
        if (!Number.isNaN(ms) && ms < earliestNextMs) {
          earliestNextMs = ms;
          earliestNextIso = status.nextCheckAt;
        }
      }
    }

    return {
      lastCheckedLabel: formatUpdateCheckTime(latestCheckedIso),
      nextCheckLabel: formatUpdateCheckTime(earliestNextIso),
    };
  });

  function channelBadgeTone(
    status: NodeUpdateStatus,
  ): "accent" | "online" | "neutral" {
    if (status.channel === "edge") return "accent";
    if (status.channel === "stable") return "online";
    return "neutral";
  }

  $effect(() => {
    if (!open) return;
    void updates.refreshStatuses(untrack(() => orderedNodes));
  });

  $effect(() => {
    if (!open) return;
    void updates.ensureLoaded(orderedNodes);
  });
</script>

<Dialog.Root
  bind:open
  onOpenChange={(next) => {
    if (!next) onClose();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: calc(var(--zavod-z-modal) - 1);"
      class="fixed inset-0 bg-black/65 backdrop-blur-[2px]"
    />
    <Dialog.Content
      bind:ref={dialogEl}
      data-testid="updates-modal"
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
      style="z-index: var(--zavod-z-modal);"
      class="fixed top-1/2 left-1/2 flex max-h-[85dvh] w-[min(40rem,calc(100vw-1.5rem))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-panel text-text-primary shadow-2xl"
    >
      <!-- Header -->
      <div class="flex flex-wrap items-start justify-between gap-3 border-b border-border-subtle px-5 py-4">
        <div class="min-w-0 flex-1">
          <Dialog.Title class="text-sm font-semibold text-text-primary">
            Обновления
          </Dialog.Title>
          <Dialog.Description
            data-testid="updates-schedule-meta"
            class="mt-1 flex flex-wrap items-center gap-x-2.5 gap-y-0.5 text-xs text-text-muted"
          >
            {#if checkTiming.lastCheckedLabel || checkTiming.nextCheckLabel}
              {#if checkTiming.lastCheckedLabel}
                <span>Проверено: <span class="tabular-nums text-text-secondary">{checkTiming.lastCheckedLabel}</span></span>
              {/if}
              {#if checkTiming.nextCheckLabel}
                <span>Следующая проверка: <span class="tabular-nums text-text-secondary">{checkTiming.nextCheckLabel}</span></span>
              {/if}
            {:else}
              <span>Плановая проверка каждые полчаса (:00 и :30)</span>
            {/if}
          </Dialog.Description>
        </div>

        <div class="flex shrink-0 items-center gap-1.5">
          <Button
            variant="secondary"
            size="sm"
            data-testid="updates-check-all-btn"
            disabled={updates.checkingAll || !hasOnlineUpdatableNodes}
            onclick={() => void updates.checkAll(orderedNodes)}
            class={isPhone ? "min-h-[44px]" : ""}
          >
            <Icon
              name="refresh-cw"
              size={13}
              class={updates.checkingAll ? "animate-spin" : ""}
            />
            <span>{updates.checkingAll ? "Проверка…" : "Проверить сейчас"}</span>
          </Button>

          {#if actionableNodes.length > 1}
            <Button
              variant="primary"
              size="sm"
              data-testid="updates-apply-all-btn"
              disabled={updates.applyingAll}
              onclick={() =>
                void updates.applyAll(orderedNodes, effectiveLocalNodeId)}
              class={isPhone ? "min-h-[44px]" : ""}
            >
              <Icon
                name={updates.applyingAll ? "loader-circle" : "download"}
                size={13}
                class={updates.applyingAll ? "animate-spin" : ""}
              />
              <span>{updates.applyingAll ? "Обновление…" : "Обновить все"}</span>
            </Button>
          {/if}

          <Dialog.Close
            bind:ref={closeButtonEl}
            aria-label="Закрыть обновления"
            class="inline-flex items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
              ? 'h-11 w-11'
              : 'h-7 w-7'}"
          >
            <Icon name="x" size={16} />
          </Dialog.Close>
        </div>
      </div>

      <!-- Scrollable sectioned body (structured so future harness updates can sit in sibling sections) -->
      <div class="flex-1 space-y-5 overflow-y-auto px-5 py-4">
        <section
          data-testid="updates-section-zavod"
          aria-labelledby={zavodHeadingId}
          class="space-y-2.5"
        >
          <div class="flex items-center justify-between gap-2">
            <h3
              id={zavodHeadingId}
              class="text-xs font-semibold tracking-wide text-text-secondary uppercase"
            >
              Завод
            </h3>
            {#if availableCount > 0}
              <Badge tone="accent">Доступно: {availableCount}</Badge>
            {/if}
          </div>

          {#if mixedChannelsNotice}
            <div
              data-testid="updates-mixed-channels-notice"
              class="rounded-lg border border-status-warning/25 bg-status-warning-soft px-3 py-2 text-xs leading-relaxed text-status-warning"
            >
              {mixedChannelsNotice}
            </div>
          {/if}

          {#if orderedNodes.length === 0}
            <div class="rounded-lg border border-border-subtle bg-bg-surface/60 px-4 py-6 text-center text-xs text-text-muted">
              Узлы пока не обнаружены.
            </div>
          {:else}
            <div class="space-y-2.5">
              {#each orderedNodes as node (node.nodeId)}
                {@const isLocal = isLocalNode(node)}
                {@const isOnline = node.state === "online"}
                {@const status = updates.statusByNode[node.nodeId]}
                {@const checking = Boolean(updates.checkingByNode[node.nodeId])}
                {@const switchingChannel = Boolean(
                  updates.switchingChannelByNode[node.nodeId],
                )}
                {@const applying = Boolean(updates.applyingByNode[node.nodeId])}
                {@const loading = Boolean(updates.loadingByNode[node.nodeId])}
                {@const available = isUpdateAvailable(status)}
                {@const downgradeAvailable = isDowngradeAvailable(status)}
                {@const busy = isUpdateBusy(status)}
                {@const actionable =
                  isOnline &&
                  node.supportsUpdates === true &&
                  isUpdateActionable(status, true)}
                {@const canSwitchChannel =
                  isOnline &&
                  node.supportsUpdates === true &&
                  Boolean(status && status.channel !== "dev")}
                {@const releaseUrl = safeReleaseUrl(status?.available?.htmlUrl)}
                {@const progressPct =
                  status?.state === "downloading"
                    ? formatProgressPercent(status.progress)
                    : null}
                {@const rowError =
                  updates.errorByNode[node.nodeId] || status?.lastError || null}

                <div
                  data-testid="update-node-row-{node.nodeId}"
                  class="rounded-lg border border-border-subtle bg-bg-surface px-3.5 py-3"
                >
                  <div class="flex flex-wrap items-start justify-between gap-3">
                    <!-- Node identity & version -->
                    <div class="min-w-0 flex-1 space-y-1.5">
                      <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
                        <span
                          aria-hidden="true"
                          class="h-2 w-2 shrink-0 rounded-full {isOnline
                            ? 'bg-status-online'
                            : 'bg-text-faint'}"
                        ></span>
                        <NodeIcon
                          icon={resolveNodeIcon(node, effectiveLocalNodeId)}
                          color={isOnline ? normalizeNodeColorId(node.color) : ""}
                          size={14}
                          dim={!isOnline}
                          class="text-text-secondary"
                        />
                        <span class="truncate text-[0.8125rem] font-medium text-text-primary">
                          {getNodeName(node)}
                        </span>
                        <span class="text-[0.6875rem] text-text-muted">
                          {isLocal ? "этот узел" : "удалённый узел"}
                        </span>
                        {#if canSwitchChannel && status}
                          <div
                            role="group"
                            aria-label="Канал обновлений для {getNodeName(node)}"
                            class="inline-flex items-center rounded-md border border-border-default bg-bg-panel/80 p-0.5 font-mono text-[0.6875rem]"
                          >
                            {#each ["edge", "stable"] as const as ch (ch)}
                              {@const active = status.channel === ch}
                              <button
                                type="button"
                                data-testid="update-channel-btn-{node.nodeId}-{ch}"
                                aria-pressed={active}
                                disabled={checking ||
                                  switchingChannel ||
                                  applying ||
                                  busy ||
                                  updates.applyingAll}
                                onclick={() =>
                                  void updates.setChannel(node.nodeId, ch)}
                                class="rounded px-1.5 py-0.5 transition-colors disabled:opacity-50 cursor-pointer disabled:cursor-default {active
                                  ? ch === 'edge'
                                    ? 'bg-accent/18 text-accent'
                                    : 'bg-status-online/18 text-status-online'
                                  : 'text-text-muted hover:text-text-primary'}"
                              >
                                {ch}
                              </button>
                            {/each}
                          </div>
                        {:else if status}
                          <Badge tone={channelBadgeTone(status)} mono>
                            {formatChannelLabel(status.channel)}
                          </Badge>
                        {/if}
                      </div>

                      {#if status}
                        <div class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                          <span class="font-mono text-text-secondary">
                            {formatBuildLabel(status.current)}
                          </span>
                          {#if status.available && (available || downgradeAvailable || busy)}
                            <span aria-hidden="true" class="text-text-faint">→</span>
                            <span
                              class="font-mono font-medium {downgradeAvailable
                                ? 'text-status-warning'
                                : 'text-accent'}"
                            >
                              {formatBuildLabel(status.available, status.channel)}
                            </span>
                            {#if releaseUrl}
                              <a
                                href={releaseUrl}
                                target="_blank"
                                rel="noopener noreferrer"
                                data-testid="update-release-link-{node.nodeId}"
                                class="inline-flex items-center gap-1 text-[0.6875rem] text-accent hover:underline"
                              >
                                <span>Релиз</span>
                                <Icon name="external-link" size={11} />
                              </a>
                            {/if}
                          {/if}
                          {#if status.current.os && status.current.arch}
                            <span class="font-mono text-[0.6875rem] text-text-faint">
                              {status.current.os}/{status.current.arch}
                            </span>
                          {/if}
                        </div>
                      {/if}
                    </div>

                    <!-- Right status / action -->
                    <div class="flex shrink-0 items-center gap-2 self-center">
                      {#if !isOnline}
                        <span class="text-xs text-text-muted">Не в сети</span>
                      {:else if node.supportsUpdates !== true}
                        <span class="text-xs text-text-muted">
                          Обновление не поддерживается
                        </span>
                      {:else if !status && loading}
                        <span class="inline-flex items-center gap-1.5 text-xs text-text-muted">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>Загрузка…</span>
                        </span>
                      {:else if !status}
                        <Button
                          variant="ghost"
                          size="xs"
                          disabled={checking || node.supportsUpdates !== true}
                          onclick={() => void updates.checkNode(node.nodeId)}
                        >
                          Проверить
                        </Button>
                      {:else if status.state === "downloading"}
                        <span class="inline-flex items-center gap-1.5 text-xs tabular-nums text-accent">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>
                            {progressPct !== null
                              ? `Скачивание ${progressPct}%`
                              : "Скачивание…"}
                          </span>
                        </span>
                      {:else if status.state === "verifying"}
                        <span class="inline-flex items-center gap-1.5 text-xs text-accent">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>Проверка…</span>
                        </span>
                      {:else if status.state === "restarting"}
                        <span class="inline-flex items-center gap-1.5 text-xs text-status-warning">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>Перезапуск…</span>
                        </span>
                      {:else if switchingChannel}
                        <span class="inline-flex items-center gap-1.5 text-xs text-text-muted">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>Переключение…</span>
                        </span>
                      {:else if status.state === "checking" || checking}
                        <span class="inline-flex items-center gap-1.5 text-xs text-text-muted">
                          <Icon name="loader-circle" size={13} class="animate-spin" />
                          <span>Проверка…</span>
                        </span>
                      {:else if available}
                        {#if status.canSelfUpdate}
                          <Button
                            variant="primary"
                            size="sm"
                            data-testid="update-apply-btn-{node.nodeId}"
                            disabled={applying || updates.applyingAll}
                            onclick={() => void updates.applyNode(node.nodeId)}
                            class={isPhone ? "min-h-[44px]" : ""}
                          >
                            <Icon
                              name={applying ? "loader-circle" : "download"}
                              size={13}
                              class={applying ? "animate-spin" : ""}
                            />
                            <span>{applying ? "Запуск…" : "Обновить"}</span>
                          </Button>
                        {:else}
                          <span
                            data-testid="update-disabled-reason-{node.nodeId}"
                            class="max-w-[14rem] text-right text-xs text-text-muted"
                          >
                            {formatDisabledReason(status.disabledReason, true)}
                          </span>
                        {/if}
                      {:else if downgradeAvailable && status.available}
                        {#if status.canSelfUpdate}
                          <Button
                            variant="secondary"
                            size="sm"
                            data-testid="update-rollback-btn-{node.nodeId}"
                            disabled={applying || updates.applyingAll}
                            onclick={() =>
                              void updates.applyNode(node.nodeId, {
                                allowDowngrade: true,
                              })}
                            class={isPhone ? "min-h-[44px]" : ""}
                          >
                            <Icon
                              name={applying ? "loader-circle" : "rotate-ccw"}
                              size={13}
                              class={applying ? "animate-spin" : ""}
                            />
                            <span>
                              {applying
                                ? "Запуск…"
                                : `Откатить на ${formatBuildLabel(status.available, status.channel)}`}
                            </span>
                          </Button>
                        {:else}
                          <span
                            data-testid="update-disabled-reason-{node.nodeId}"
                            class="max-w-[14rem] text-right text-xs text-text-muted"
                          >
                            {formatDisabledReason(status.disabledReason, true)}
                          </span>
                        {/if}
                      {:else if status.noStableReleases}
                        <span
                          data-testid="update-no-stable-{node.nodeId}"
                          class="text-xs text-text-muted"
                        >
                          Стабильных релизов пока нет
                        </span>
                      {:else if !status.canSelfUpdate && status.disabledReason}
                        <span
                          data-testid="update-disabled-reason-{node.nodeId}"
                          class="max-w-[14rem] text-right text-xs text-text-muted"
                        >
                          {formatDisabledReason(status.disabledReason, true)}
                        </span>
                      {:else if status.state === "error" || Boolean(updates.errorByNode[node.nodeId])}
                        <span
                          data-testid="update-error-badge-{node.nodeId}"
                          class="inline-flex items-center gap-1.5 text-xs text-status-danger"
                        >
                          <Icon name="circle-alert" size={13} />
                          <span>Ошибка проверки</span>
                        </span>
                      {:else}
                        <span class="inline-flex items-center gap-1.5 text-xs text-text-muted">
                          <Icon
                            name="circle-check"
                            size={13}
                            class="text-status-online"
                          />
                          <span>Актуальная версия</span>
                        </span>
                      {/if}
                    </div>
                  </div>

                  <!-- Downgrade policy notice -->
                  {#if status && downgradeAvailable}
                    <div
                      data-testid="update-downgrade-notice-{node.nodeId}"
                      class="mt-2.5 rounded-md border border-status-warning/25 bg-status-warning-soft px-3 py-2 text-xs leading-relaxed text-status-warning"
                    >
                      Канал переключён на stable — переход произойдёт с выходом более нового релиза. Откат на более старый релиз доступен вручную; перед перезапуском проверится совместимость схемы БД.
                    </div>
                  {/if}

                  <!-- Download progress bar -->
                  {#if status?.state === "downloading"}
                    <div class="mt-2.5 space-y-1">
                      <div
                        role="progressbar"
                        aria-label="Загрузка обновления для {getNodeName(node)}"
                        aria-valuemin={0}
                        aria-valuemax={100}
                        aria-valuenow={progressPct ?? undefined}
                        data-testid="update-progress-bar-{node.nodeId}"
                        class="h-1.5 w-full overflow-hidden rounded-full bg-bg-elevated"
                      >
                        <div
                          class="h-full rounded-full bg-accent transition-[width] duration-150"
                          style="width: {progressPct ?? 100}%;"
                        ></div>
                      </div>
                    </div>
                  {/if}

                  <!-- Local reload hint while restarting -->
                  {#if isLocal && status?.state === "restarting"}
                    <div class="mt-2 text-[0.75rem] text-text-muted">
                      После перезапуска страница обновится автоматически.
                    </div>
                  {/if}

                  <!-- Active session notice when update or rollback is ready -->
                  {#if status && (available || downgradeAvailable) && hasActiveSessionsNotice(status.activity)}
                    {@const runningCount = status.activity.runningSessions}
                    {@const hasResumablePreview =
                      typeof status.activity.resumableSessions === "number"}
                    {@const resumableCount = hasResumablePreview
                      ? Math.max(
                          0,
                          Math.min(
                            runningCount,
                            status.activity.resumableSessions ?? 0,
                          ),
                        )
                      : 0}
                    {@const excludedCount = hasResumablePreview
                      ? runningCount - resumableCount
                      : 0}
                    {@const nonResumableItems = hasResumablePreview
                      ? formatNonResumableReasons(
                          status.activity.nonResumableReasons,
                        )
                      : []}
                    <div
                      data-testid="update-activity-notice-{node.nodeId}"
                      class="mt-2.5 space-y-0.5 rounded-md border border-status-warning/25 bg-status-warning-soft px-3 py-2 text-xs text-status-warning"
                    >
                      {#if runningCount > 0}
                        {#if hasResumablePreview}
                          {#if resumableCount === runningCount}
                            <p>
                              Активных ходов: {runningCount} — попытаются продолжить работу после перезапуска
                            </p>
                          {:else if resumableCount > 0}
                            <p>
                              Активных ходов: {runningCount} — попытаются продолжить работу: {resumableCount}, без автопродолжения: {excludedCount}
                            </p>
                          {:else}
                            <p>
                              Активных ходов: {runningCount} — без автопродолжения: {excludedCount}
                            </p>
                          {/if}
                          {#if excludedCount > 0 && nonResumableItems.length > 0}
                            <p
                              data-testid="update-activity-reasons-{node.nodeId}"
                              class="text-[0.6875rem] opacity-90"
                            >
                              Причины исключения: {nonResumableItems.join("; ")}
                            </p>
                          {/if}
                        {:else}
                          <p>
                            Активных ходов: {runningCount} — узел не передаёт состав автопродолжения; часть ходов может не продолжиться автоматически
                          </p>
                        {/if}
                      {/if}
                      {#if status.activity.waitingInputSessions > 0}
                        <p>
                          Ждут ответа: {status.activity.waitingInputSessions} — диалоги сбросятся при перезапуске
                        </p>
                      {/if}
                      {#if status.activity.otherBlockingSessions > 0}
                        <p>
                          Других активных процессов: {status.activity.otherBlockingSessions}
                        </p>
                      {/if}
                    </div>
                  {/if}

                  <!-- Inline error with retry -->
                  {#if rowError}
                    <div
                      role="alert"
                      data-testid="update-node-error-{node.nodeId}"
                      class="mt-2.5 flex flex-wrap items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger"
                    >
                      <span class="min-w-0 flex-1 break-words">{rowError}</span>
                      {#if isOnline && node.supportsUpdates === true && !busy}
                        <Button
                          variant="ghost"
                          size="xs"
                          data-testid="update-retry-btn-{node.nodeId}"
                          disabled={checking || switchingChannel || applying}
                          onclick={() =>
                            void (actionable
                              ? updates.applyNode(node.nodeId)
                              : updates.checkNode(node.nodeId))}
                        >
                          Повторить
                        </Button>
                      {/if}
                    </div>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </section>
      </div>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
