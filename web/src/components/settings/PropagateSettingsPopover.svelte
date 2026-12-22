<script lang="ts">
  import { Popover } from "bits-ui";
  import type { NodeInfo } from "../../gen/client.js";
  import { mergeFloatingStyle } from "../../lib/floating.js";
  import {
    normalizeNodeColorId,
    resolveNodeIcon,
  } from "../../lib/nodeIcons.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import {
    NODE_SETTINGS_SLICES,
    type NodeSettingsSliceId,
    type PropagationNodeOutcome,
  } from "./remoteNodeSettings.svelte.js";

  interface Props {
    sourceNode: NodeInfo;
    nodes: readonly NodeInfo[];
    localNodeId?: string | null;
    preferences: PreferencesStore;
    defaultSlices: readonly NodeSettingsSliceId[];
    disabled?: boolean;
    isPhone?: boolean;
    onPropagate: (
      sourceNode: NodeInfo,
      targetNodeIds: readonly string[],
      slices: readonly NodeSettingsSliceId[],
    ) => Promise<readonly PropagationNodeOutcome[]>;
  }

  let {
    sourceNode,
    nodes,
    localNodeId = null,
    preferences,
    defaultSlices,
    disabled = false,
    isPhone = false,
    onPropagate,
  }: Props = $props();

  let open = $state(false);
  let selectedSlices = $state<NodeSettingsSliceId[]>([]);
  let selectedTargets = $state<string[]>([]);
  let nodeSearch = $state("");
  let running = $state(false);
  let outcomes = $state<readonly PropagationNodeOutcome[] | null>(null);

  const otherNodes = $derived(
    nodes.filter((n) => n.nodeId !== sourceNode.nodeId),
  );
  const eligibleTargets = $derived(
    otherNodes.filter(
      (n) => n.state === "online" && n.supportsNodeSettings === true,
    ),
  );
  const showTrigger = $derived(
    nodes.length >= 2 && eligibleTargets.length >= 1,
  );
  const showSearch = $derived(otherNodes.length >= 7);

  const filteredTargets = $derived.by(() => {
    const q = nodeSearch.trim().toLowerCase();
    if (!q) return otherNodes;
    return otherNodes.filter((n) => {
      const label = preferences.getNodeDisplayName(n).toLowerCase();
      return (
        label.includes(q) ||
        n.name.toLowerCase().includes(q) ||
        n.nodeId.toLowerCase().includes(q)
      );
    });
  });

  const allOnlineSelected = $derived(
    eligibleTargets.length > 0 &&
      eligibleTargets.every((n) => selectedTargets.includes(n.nodeId)),
  );

  const failedOutcomes = $derived(
    outcomes ? outcomes.filter((o) => !o.ok) : [],
  );
  const succeededCount = $derived(
    outcomes ? outcomes.filter((o) => o.ok).length : 0,
  );

  function handleOpenChange(next: boolean): void {
    open = next;
    if (next) {
      selectedSlices = [...defaultSlices];
      selectedTargets = eligibleTargets.map((n) => n.nodeId);
      nodeSearch = "";
      outcomes = null;
    }
  }

  function toggleSlice(sliceId: NodeSettingsSliceId): void {
    if (selectedSlices.includes(sliceId)) {
      selectedSlices = selectedSlices.filter((id) => id !== sliceId);
    } else {
      selectedSlices = [...selectedSlices, sliceId];
    }
  }

  function toggleTarget(nodeId: string): void {
    if (selectedTargets.includes(nodeId)) {
      selectedTargets = selectedTargets.filter((id) => id !== nodeId);
    } else {
      selectedTargets = [...selectedTargets, nodeId];
    }
  }

  function toggleAllOnline(): void {
    if (allOnlineSelected) {
      selectedTargets = [];
    } else {
      selectedTargets = eligibleTargets.map((n) => n.nodeId);
    }
  }

  function ineligibleReason(node: NodeInfo): string | null {
    if (node.state !== "online") return "не в сети";
    if (node.supportsNodeSettings !== true) return "старая версия узла";
    return null;
  }

  async function runPropagation(targetIds: readonly string[]): Promise<void> {
    if (running || selectedSlices.length === 0 || targetIds.length === 0) return;
    running = true;
    try {
      const res = await onPropagate(sourceNode, targetIds, selectedSlices);
      outcomes = res;
    } finally {
      running = false;
    }
  }

  function nodeLabelById(id: string): string {
    const found = nodes.find((n) => n.nodeId === id);
    return found ? preferences.getNodeDisplayName(found) : id;
  }
</script>

{#if showTrigger}
  <Popover.Root {open} onOpenChange={handleOpenChange}>
    <Popover.Trigger {disabled}>
      {#snippet child({ props })}
        <Button
          {...props}
          variant="secondary"
          size="sm"
          {disabled}
          data-testid="settings-propagate-btn"
        >
          <Icon name="copy" size={13} />
          <span>На другие узлы…</span>
        </Button>
      {/snippet}
    </Popover.Trigger>

    <Popover.Portal>
      <Popover.Content side="bottom" align="end" sideOffset={6} collisionPadding={10}>
        {#snippet child({ wrapperProps, props })}
          <div
            {...wrapperProps}
            style={mergeFloatingStyle(wrapperProps.style, "var(--zavod-z-popover-top, 65)")}
          >
            <div
              {...props}
              data-testid="settings-propagate-popover"
              style={mergeFloatingStyle(props.style, "var(--zavod-z-popover-top, 65)")}
              class="flex w-[min(24rem,calc(100vw-24px))] max-h-[min(34rem,calc(100dvh-28px))] flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface text-text-primary shadow-popover"
            >
              <div class="border-b border-border-subtle px-3.5 py-2.5">
                <div class="text-xs font-semibold text-text-primary">
                  Применить с «{preferences.getNodeDisplayName(sourceNode)}»
                </div>
                <p class="mt-0.5 text-[0.6875rem] text-text-muted">
                  Имя, иконка, цвет узла и токены интеграций никогда не копируются.
                </p>
              </div>

              <div class="flex-1 space-y-3.5 overflow-y-auto px-3.5 py-3">
                <div class="space-y-1.5">
                  <div class="text-[0.6875rem] font-medium tracking-[0.03em] text-text-faint uppercase">
                    Разделы настроек
                  </div>
                  <div class="space-y-1">
                    {#each NODE_SETTINGS_SLICES as slice (slice.id)}
                      {@const checked = selectedSlices.includes(slice.id)}
                      <label
                        class="flex cursor-pointer items-start gap-2 rounded-md px-2 py-1.5 transition-colors hover:bg-bg-hover {isPhone
                          ? 'min-h-[44px]'
                          : ''}"
                      >
                        <input
                          type="checkbox"
                          data-testid="propagate-slice-{slice.id}"
                          {checked}
                          disabled={running}
                          onchange={() => toggleSlice(slice.id)}
                          class="mt-0.5 h-3.5 w-3.5 shrink-0 accent-accent"
                        />
                        <span class="min-w-0">
                          <span class="block text-xs font-medium text-text-primary">
                            {slice.label}
                          </span>
                          <span class="block text-[0.6875rem] text-text-muted">
                            {slice.description}
                          </span>
                        </span>
                      </label>
                    {/each}
                  </div>
                </div>

                <div class="space-y-1.5">
                  <div class="flex items-center justify-between gap-2">
                    <span class="text-[0.6875rem] font-medium tracking-[0.03em] text-text-faint uppercase">
                      Целевые узлы ({selectedTargets.length}/{eligibleTargets.length})
                    </span>
                    <button
                      type="button"
                      data-testid="propagate-select-all-online"
                      disabled={running}
                      onclick={toggleAllOnline}
                      class="text-[0.6875rem] font-medium text-accent hover:underline cursor-pointer disabled:opacity-50"
                    >
                      {allOnlineSelected ? "Снять все" : "Выбрать все онлайн"}
                    </button>
                  </div>

                  {#if showSearch}
                    <input
                      type="text"
                      bind:value={nodeSearch}
                      data-testid="propagate-node-search"
                      placeholder="Поиск узла…"
                      aria-label="Поиск целевого узла"
                      class="w-full rounded-md border border-border-default bg-bg-field px-2.5 py-1 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                        ? 'min-h-[44px] text-base'
                        : 'h-7'}"
                    />
                  {/if}

                  <div class="max-h-44 space-y-0.5 overflow-y-auto">
                    {#each filteredTargets as target (target.nodeId)}
                      {@const reason = ineligibleReason(target)}
                      {@const isDisabled = running || reason !== null}
                      {@const checked = selectedTargets.includes(target.nodeId)}
                      <label
                        class="flex items-center justify-between gap-2 rounded-md px-2 py-1.5 text-xs transition-colors {isDisabled
                          ? 'opacity-55'
                          : 'cursor-pointer hover:bg-bg-hover'} {isPhone ? 'min-h-[44px]' : ''}"
                      >
                        <span class="flex min-w-0 items-center gap-2">
                          <input
                            type="checkbox"
                            data-testid="propagate-target-{target.nodeId}"
                            {checked}
                            disabled={isDisabled}
                            onchange={() => toggleTarget(target.nodeId)}
                            class="h-3.5 w-3.5 shrink-0 accent-accent"
                          />
                          <NodeIcon
                            icon={resolveNodeIcon(target, localNodeId)}
                            color={normalizeNodeColorId(target.color)}
                            size={13}
                            dim={target.state !== "online"}
                          />
                          <span class="truncate text-text-primary">
                            {preferences.getNodeDisplayName(target)}
                          </span>
                        </span>
                        {#if reason}
                          <span class="shrink-0 text-[0.6875rem] text-text-muted">
                            {reason}
                          </span>
                        {/if}
                      </label>
                    {:else}
                      <div class="px-2 py-2 text-center text-xs text-text-muted">
                        Узлы не найдены
                      </div>
                    {/each}
                  </div>
                </div>

                {#if outcomes}
                  <div
                    role="status"
                    data-testid="propagate-result-summary"
                    class="rounded-lg border px-3 py-2 text-xs {failedOutcomes.length === 0
                      ? 'border-status-online/35 bg-status-online-soft/35 text-text-primary'
                      : 'border-status-warning/35 bg-status-warning-soft/35 text-text-primary'}"
                  >
                    <div class="font-medium">
                      Применено на {succeededCount} из {outcomes.length} узлов
                    </div>
                    {#if failedOutcomes.length > 0}
                      <ul class="mt-1.5 space-y-1 text-[0.6875rem] text-status-danger">
                        {#each failedOutcomes as fail (fail.nodeId)}
                          <li>
                            <strong>{nodeLabelById(fail.nodeId)}</strong>: {fail.error}
                          </li>
                        {/each}
                      </ul>
                      <div class="mt-2">
                        <Button
                          variant="secondary"
                          size="xs"
                          disabled={running}
                          data-testid="propagate-retry-failed-btn"
                          onclick={() =>
                            void runPropagation(failedOutcomes.map((f) => f.nodeId))}
                        >
                          Повторить для ошибок ({failedOutcomes.length})
                        </Button>
                      </div>
                    {/if}
                  </div>
                {/if}
              </div>

              <div class="flex items-center justify-end gap-2 border-t border-border-subtle px-3.5 py-2.5">
                <Button
                  variant="ghost"
                  size="sm"
                  disabled={running}
                  onclick={() => (open = false)}
                >
                  Закрыть
                </Button>
                <Button
                  variant="primary"
                  size="sm"
                  disabled={running || selectedSlices.length === 0 || selectedTargets.length === 0}
                  data-testid="propagate-apply-btn"
                  onclick={() => void runPropagation(selectedTargets)}
                >
                  {#if running}
                    <Icon name="loader-circle" size={13} class="motion-safe:animate-spin" />
                    <span>Применение…</span>
                  {:else}
                    <span>Применить ({selectedTargets.length})</span>
                  {/if}
                </Button>
              </div>
            </div>
          </div>
        {/snippet}
      </Popover.Content>
    </Popover.Portal>
  </Popover.Root>
{/if}
