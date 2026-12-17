<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo, NodeUpdateStatus } from "../../gen/client.js";
  import { resolveNodeIcon } from "../../lib/nodeIcons.js";
  import {
    formatBuildLabel,
    formatChannelLabel,
    formatDisabledReason,
    formatProgressPercent,
    formatUpdateCheckTime,
    hasActiveSessionsNotice,
    isDowngradeAvailable,
    isUpdateActionable,
    isUpdateAvailable,
    isUpdateBusy,
    safeReleaseUrl,
  } from "../../lib/updates.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import type { UpdatesStore } from "../../stores/updates.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import SegmentedControl, { type SegmentedOption } from "../ui/SegmentedControl.svelte";

  interface Props {
    updates?: UpdatesStore;
    nodes: readonly NodeInfo[];
    localNodeId?: string | null;
    preferences: PreferencesStore;
    isPhone?: boolean;
    onOpenUpdatesModal?: () => void;
  }

  let {
    updates,
    nodes,
    localNodeId = null,
    preferences,
    isPhone = false,
    onOpenUpdatesModal,
  }: Props = $props();

  const channelOptions: readonly SegmentedOption<"stable" | "edge">[] = [
    { value: "stable", label: "stable" },
    { value: "edge", label: "edge" },
  ];

  const effectiveLocalNodeId = $derived(
    localNodeId ?? nodes.find((n) => n.role === "local")?.nodeId ?? null,
  );

  const orderedNodes = $derived.by(() =>
    [...nodes].sort((a, b) => {
      const aLocal = a.role === "local" || a.nodeId === effectiveLocalNodeId;
      const bLocal = b.role === "local" || b.nodeId === effectiveLocalNodeId;
      if (aLocal !== bLocal) return aLocal ? -1 : 1;
      const aOnline = a.state === "online";
      const bOnline = b.state === "online";
      if (aOnline !== bOnline) return aOnline ? -1 : 1;
      return preferences
        .getNodeDisplayName(a)
        .localeCompare(preferences.getNodeDisplayName(b), "ru");
    }),
  );

  $effect(() => {
    const store = updates;
    const list = orderedNodes;
    if (!store || list.length === 0) return;
    untrack(() => {
      void store.refreshStatuses(list);
      void store.ensureLoaded(list);
    });
  });

  const actionableNodes = $derived.by(() => {
    if (!updates) return [] as NodeInfo[];
    return orderedNodes.filter(
      (n) =>
        n.state === "online" &&
        n.supportsUpdates === true &&
        isUpdateActionable(updates.statusByNode[n.nodeId], true),
    );
  });

  const anyChecking = $derived(
    Boolean(updates && orderedNodes.some((n) => updates.checkingByNode[n.nodeId])),
  );
  const anyApplying = $derived(
    Boolean(
      updates &&
        (updates.applyingAll ||
          orderedNodes.some((n) => isUpdateBusy(updates.statusByNode[n.nodeId]))),
    ),
  );

  const lastCheckedLabel = $derived.by(() => {
    if (!updates) return null;
    let latest = "";
    for (const n of orderedNodes) {
      const ts = updates.statusByNode[n.nodeId]?.lastCheckedAt;
      if (ts && ts > latest) latest = ts;
    }
    return latest ? formatUpdateCheckTime(latest) : null;
  });

  const mixedChannelsWarning = $derived.by(() => {
    if (!updates) return null;
    let seenEdge = false;
    let seenStable = false;
    let localCh: string | null = null;
    for (const n of orderedNodes) {
      if (n.state !== "online" || n.supportsUpdates !== true) continue;
      const ch = updates.statusByNode[n.nodeId]?.channel;
      if (ch === "edge") seenEdge = true;
      else if (ch === "stable") seenStable = true;
      else continue;
      if (n.role === "local" || n.nodeId === effectiveLocalNodeId) {
        localCh = ch;
      }
    }
    if (!(seenEdge && seenStable)) return null;
    if (localCh === "stable") {
      return "Этот узел на канале stable, а часть подключённых узлов — на edge. Совместимость протокола лучше при одном канале.";
    }
    return "Узлы работают на разных каналах обновлений (stable и edge).";
  });

  function activityNoticeText(st: NodeUpdateStatus | undefined): string | null {
    if (!st || !hasActiveSessionsNotice(st.activity)) return null;
    const parts: string[] = [];
    if ((st.activity?.runningSessions ?? 0) > 0) {
      parts.push(`активных сессий: ${st.activity!.runningSessions}`);
    }
    if ((st.activity?.waitingInputSessions ?? 0) > 0) {
      parts.push(`ждут ответа: ${st.activity!.waitingInputSessions}`);
    }
    if ((st.activity?.otherBlockingSessions ?? 0) > 0) {
      parts.push(`блокирующих задач: ${st.activity!.otherBlockingSessions}`);
    }
    return parts.length > 0 ? `Сейчас на узле ${parts.join(", ")}.` : null;
  }
</script>

<div class="space-y-6" data-testid="settings-section-updates">
  <div class="flex flex-wrap items-start justify-between gap-3">
    <div>
      <h2 class="text-base font-semibold tracking-[-0.015em] text-text-primary">
        Обновления
      </h2>
      <p class="mt-1 text-[0.8125rem] text-text-muted">
        {lastCheckedLabel
          ? `Последняя проверка: ${lastCheckedLabel} · плановая проверка каждые 30 минут.`
          : "Плановая проверка версий Завода каждые полчаса (:00 и :30)."}
      </p>
    </div>

    {#if updates}
      <div class="flex flex-wrap items-center gap-2">
        <Button
          variant="secondary"
          size="sm"
          disabled={anyChecking || anyApplying || orderedNodes.length === 0}
          data-testid="settings-updates-check-all-btn"
          onclick={() => void updates.checkAll(orderedNodes)}
        >
          <Icon name="refresh-cw" size={13} class={anyChecking ? "animate-spin" : ""} />
          <span>{anyChecking ? "Проверка…" : "Проверить сейчас"}</span>
        </Button>
        {#if actionableNodes.length > 1}
          <Button
            variant="primary"
            size="sm"
            disabled={anyApplying}
            data-testid="settings-updates-apply-all-btn"
            onclick={() => void updates.applyAll(orderedNodes, effectiveLocalNodeId)}
          >
            Обновить все ({actionableNodes.length})
          </Button>
        {/if}
      </div>
    {:else if onOpenUpdatesModal}
      <Button variant="secondary" size="sm" onclick={onOpenUpdatesModal}>
        Открыть окно обновлений
      </Button>
    {/if}
  </div>

  {#if mixedChannelsWarning}
    <div
      role="status"
      class="rounded-lg border border-status-warning/35 bg-status-warning-soft/45 px-3.5 py-2.5 text-xs text-text-primary"
    >
      {mixedChannelsWarning}
    </div>
  {/if}

  {#if updates}
    {#if orderedNodes.length === 0}
      <div class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-4 text-xs text-text-muted">
        Нет подключённых узлов для проверки обновлений.
      </div>
    {:else}
    <div class="space-y-2.5">
      {#each orderedNodes as node (node.nodeId)}
        {@const isLocal = node.role === "local" || node.nodeId === effectiveLocalNodeId}
        {@const isOnline = node.state === "online"}
        {@const status = updates.statusByNode[node.nodeId]}
        {@const checking = Boolean(updates.checkingByNode[node.nodeId])}
        {@const switching = Boolean(updates.switchingChannelByNode[node.nodeId])}
        {@const applying = Boolean(updates.applyingByNode[node.nodeId])}
        {@const busy = isUpdateBusy(status) || applying}
        {@const avail = isOnline && node.supportsUpdates === true && isUpdateAvailable(status)}
        {@const downgrade = isOnline && node.supportsUpdates === true && isDowngradeAvailable(status)}
        {@const canSwitchChannel =
          isOnline && node.supportsUpdates === true && Boolean(status && status.channel !== "dev")}
        {@const releaseUrl = safeReleaseUrl(status?.available?.htmlUrl)}
        {@const progressPct =
          status?.state === "downloading" ? formatProgressPercent(status.progress) : null}
        {@const rowError = updates.errorByNode[node.nodeId] || status?.lastError || null}
        {@const actNote = avail || downgrade ? activityNoticeText(status) : null}
        {@const nLabel = preferences.getNodeDisplayName(node)}

        <div
          data-testid="settings-update-row-{node.nodeId}"
          class="rounded-lg border border-border-subtle bg-bg-surface px-4 py-3.5"
        >
          <div class="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
            <div class="min-w-0 flex-1 space-y-1.5">
              <div class="flex flex-wrap items-center gap-2">
                <span class="inline-flex min-w-0 items-center gap-1.5">
                  <span
                    aria-hidden="true"
                    class="h-2 w-2 shrink-0 rounded-full {isOnline
                      ? 'bg-status-online'
                      : 'bg-text-faint'}"
                  ></span>
                  <NodeIcon
                    icon={resolveNodeIcon(node, effectiveLocalNodeId)}
                    size={14}
                    dim={!isOnline}
                    class="text-text-secondary"
                  />
                  <span class="min-w-0 break-words text-[0.8125rem] font-medium text-text-primary [overflow-wrap:anywhere]">
                    {nLabel}
                  </span>
                </span>
                {#if isLocal}
                  <Badge tone="neutral">этот узел</Badge>
                {/if}
                {#if canSwitchChannel && status && (status.channel === "stable" || status.channel === "edge")}
                  <SegmentedControl
                    options={channelOptions}
                    value={status.channel}
                    ariaLabel="Канал обновлений для {nLabel}"
                    disabled={switching || busy || anyApplying}
                    {isPhone}
                    onChange={(ch) => void updates.setChannel(node.nodeId, ch)}
                  />
                {:else if status?.channel}
                  <Badge tone="neutral" mono>{formatChannelLabel(status.channel)}</Badge>
                {/if}
              </div>

              <div class="flex flex-wrap items-center gap-x-2 gap-y-1 font-mono text-xs text-text-muted">
                {#if status}
                  <span>{formatBuildLabel(status.current)}</span>
                  {#if (avail || downgrade) && status.available}
                    <span>→</span>
                    <span class={downgrade ? "text-status-warning" : "text-accent"}>
                      {formatBuildLabel(status.available)}
                    </span>
                  {/if}
                  {#if releaseUrl}
                    <a
                      href={releaseUrl}
                      target="_blank"
                      rel="noopener noreferrer"
                      class="font-sans text-accent underline-offset-2 hover:underline"
                    >
                      Заметки о релизе ↗
                    </a>
                  {/if}
                {/if}
                {#if node.platform}
                  <span class="text-text-faint">{node.platform}</span>
                {/if}
              </div>
            </div>

            <div class="flex shrink-0 flex-wrap items-center gap-2">
              {#if !isOnline}
                <Badge tone="neutral">Не в сети</Badge>
              {:else if node.supportsUpdates !== true}
                <Badge tone="neutral">Не поддерживается</Badge>
              {:else if !status}
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={checking}
                  onclick={() => void updates.checkNode(node.nodeId)}
                >
                  {checking ? "Проверка…" : "Проверить"}
                </Button>
              {:else if status.state === "downloading"}
                <Badge tone="accent" mono>
                  Скачивание{progressPct !== null ? ` ${progressPct}%` : "…"}
                </Badge>
              {:else if status.state === "verifying"}
                <Badge tone="accent">Проверка…</Badge>
              {:else if status.state === "restarting"}
                <Badge tone="warning">Перезапуск…</Badge>
              {:else if switching}
                <Badge tone="neutral">Смена канала…</Badge>
              {:else if checking}
                <Badge tone="neutral">Проверка…</Badge>
              {:else if avail}
                {#if status.canSelfUpdate}
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={busy || anyApplying}
                    onclick={() => void updates.applyNode(node.nodeId)}
                  >
                    Обновить
                  </Button>
                {:else}
                  <Badge tone="warning">
                    {formatDisabledReason(status.disabledReason) ?? "Автообновление недоступно"}
                  </Badge>
                {/if}
              {:else if downgrade}
                {#if status.canSelfUpdate}
                  <Button
                    variant="warning"
                    size="sm"
                    disabled={busy || anyApplying}
                    onclick={() =>
                      void updates.applyNode(node.nodeId, { allowDowngrade: true })}
                  >
                    Откатить на {status.available ? formatBuildLabel(status.available) : "версию"}
                  </Button>
                {:else}
                  <Badge tone="warning">
                    {formatDisabledReason(status.disabledReason) ?? "Откат недоступен"}
                  </Badge>
                {/if}
              {:else if status.noStableReleases}
                <Badge tone="neutral">Стабильных релизов пока нет</Badge>
              {:else if !status.canSelfUpdate && status.disabledReason}
                <Badge tone="neutral">
                  {formatDisabledReason(status.disabledReason)}
                </Badge>
              {:else}
                <Badge tone="online">Актуальная версия</Badge>
              {/if}
            </div>
          </div>

          {#if status?.state === "downloading" && progressPct !== null}
            <div class="mt-2.5 h-1.5 w-full overflow-hidden rounded-full bg-bg-field">
              <div
                class="h-full bg-accent transition-[width] duration-150"
                style:width={`${progressPct}%`}
              ></div>
            </div>
          {/if}

          {#if downgrade}
            <p class="mt-2 text-xs text-status-warning">
              Переход на более старую версию требует явного подтверждения и не включается в «Обновить все».
            </p>
          {/if}

          {#if actNote}
            <p class="mt-2 text-xs text-status-warning">{actNote}</p>
          {/if}

          {#if rowError}
            <div
              role="alert"
              class="mt-2 flex flex-wrap items-center justify-between gap-2 rounded-md border border-status-danger/30 bg-status-danger-soft/45 px-2.5 py-1.5 text-xs text-status-danger"
            >
              <span>{rowError}</span>
              <Button
                variant="secondary"
                size="xs"
                onclick={() => void updates.checkNode(node.nodeId)}
              >
                Повторить
              </Button>
            </div>
          {/if}
        </div>
      {/each}
    </div>
    {/if}
  {/if}
</div>
