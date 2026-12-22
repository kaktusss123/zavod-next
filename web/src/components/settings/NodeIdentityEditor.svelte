<script lang="ts">
  import { untrack } from "svelte";
  import type { NodeInfo } from "../../gen/client.js";
  import {
    defaultNodeIcon,
    NODE_COLOR_OPTIONS,
    NODE_ICON_OPTIONS,
    nodeColorCssVar,
    normalizeNodeColorId,
    normalizeNodeIconId,
    resolveNodeIcon,
    type NodeColorId,
    type NodeIconId,
  } from "../../lib/nodeIcons.js";
  import type { PreferencesStore } from "../../stores/preferences.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import NodeIcon from "../ui/NodeIcon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import { findDuplicateNodeIdentities, nodeTileStyle } from "./routes.js";
  import SettingsSection from "./SettingsSection.svelte";

  interface Props {
    node: NodeInfo;
    allNodes: readonly NodeInfo[];
    isLocal: boolean;
    localNodeId?: string | null;
    roleSubtitle: string;
    preferences: PreferencesStore;
    isPhone?: boolean;
    highlighted?: boolean;
    canSaveToNode: boolean;
    identitySyncNotice?: string | null;
    onReloadNodeSettings?: () => Promise<void> | void;
    onSaveNodeIdentity: (next: {
      readonly displayName?: string;
      readonly icon?: NodeIconId | "";
      readonly color?: NodeColorId | "";
    }) => Promise<{ readonly ok: boolean; readonly error?: string }>;
  }

  let {
    node,
    allNodes,
    isLocal,
    localNodeId = null,
    roleSubtitle,
    preferences,
    isPhone = false,
    highlighted = false,
    canSaveToNode,
    identitySyncNotice = null,
    onReloadNodeSettings,
    onSaveNodeIdentity,
  }: Props = $props();

  let confirmedDisplayName = $state<string | null>(null);
  let confirmedIcon = $state<NodeIconId | "" | null>(null);
  let confirmedColor = $state<NodeColorId | "" | null>(null);
  let nameDraft = $state("");
  let saving = $state(false);
  let identityError = $state<string | null>(null);
  let savedNote = $state<string | null>(null);
  let destroyed = false;

  $effect(() => () => {
    destroyed = true;
  });

  const isOnline = $derived(node.state === "online");
  const supportsSettings = $derived(node.supportsNodeSettings === true);
  const readOnly = $derived(!isOnline || !supportsSettings || !canSaveToNode);
  const defIcon = $derived(defaultNodeIcon(node.platform, isLocal));
  const savedIcon = $derived<NodeIconId | "">(
    confirmedIcon !== null ? confirmedIcon : normalizeNodeIconId(node.icon),
  );
  const activeIcon = $derived<NodeIconId>(
    savedIcon || resolveNodeIcon({ ...node, icon: undefined }, localNodeId),
  );
  const savedColor = $derived<NodeColorId | "">(
    confirmedColor !== null ? confirmedColor : normalizeNodeColorId(node.color),
  );
  const savedCustomName = $derived(
    confirmedDisplayName !== null ? confirmedDisplayName : (node.displayName?.trim() || ""),
  );
  const nameDirty = $derived(nameDraft.trim() !== savedCustomName);
  const duplicateTwins = $derived(
    findDuplicateNodeIdentities(node.nodeId, activeIcon, savedColor, allNodes, localNodeId),
  );

  let lastNodeId = "";
  let lastPropDisplay = "";
  let lastPropIcon = "";
  let lastPropColor = "";
  let saveSeq = 0;

  $effect(() => {
    const id = node.nodeId;
    const propDisplay = node.displayName?.trim() || "";
    const propIcon = node.icon ?? "";
    const propColor = node.color ?? "";
    untrack(() => {
      if (id !== lastNodeId) {
        lastNodeId = id;
        lastPropDisplay = propDisplay;
        lastPropIcon = propIcon;
        lastPropColor = propColor;
        saveSeq += 1;
        confirmedDisplayName = null;
        confirmedIcon = null;
        confirmedColor = null;
        nameDraft = propDisplay;
        saving = false;
        identityError = null;
        savedNote = null;
        return;
      }
      if (propDisplay !== lastPropDisplay) {
        const wasDirty =
          nameDraft.trim() !==
          (confirmedDisplayName !== null ? confirmedDisplayName : lastPropDisplay);
        lastPropDisplay = propDisplay;
        confirmedDisplayName = null;
        if (!wasDirty) nameDraft = propDisplay;
      }
      if (propIcon !== lastPropIcon) {
        lastPropIcon = propIcon;
        confirmedIcon = null;
      }
      if (propColor !== lastPropColor) {
        lastPropColor = propColor;
        confirmedColor = null;
      }
    });
  });

  async function savePatch(patch: {
    readonly displayName?: string;
    readonly icon?: NodeIconId | "";
    readonly color?: NodeColorId | "";
  }): Promise<void> {
    if (readOnly || saving) return;
    const targetId = node.nodeId;
    const seq = ++saveSeq;
    saving = true;
    identityError = null;
    savedNote = null;
    try {
      const normalized = {
        ...(patch.displayName !== undefined ? { displayName: patch.displayName.trim() } : {}),
        ...(patch.icon !== undefined ? { icon: patch.icon } : {}),
        ...(patch.color !== undefined ? { color: patch.color } : {}),
      };
      const res = await onSaveNodeIdentity(normalized);
      if (destroyed || seq !== saveSeq || targetId !== node?.nodeId) return;
      if (!res.ok) {
        identityError = res.error ?? "Не удалось сохранить имя и иконку узла.";
      } else {
        if (normalized.displayName !== undefined) {
          confirmedDisplayName = normalized.displayName;
          nameDraft = normalized.displayName;
        }
        if (normalized.icon !== undefined) confirmedIcon = normalized.icon;
        if (normalized.color !== undefined) confirmedColor = normalized.color;
        savedNote = "Сохранено на узле.";
      }
    } finally {
      if (!destroyed && seq === saveSeq && targetId === node?.nodeId) saving = false;
    }
  }

  function handlePickIcon(nextId: NodeIconId): void {
    if (readOnly || saving) return;
    const stored: NodeIconId | "" = nextId === defIcon ? "" : nextId;
    if (stored === savedIcon) return;
    void savePatch({ icon: stored });
  }

  function handlePickColor(nextColor: NodeColorId | ""): void {
    if (readOnly || saving || nextColor === savedColor) return;
    void savePatch({ color: nextColor });
  }

  function handleIconKeydown(event: KeyboardEvent, idx: number): void {
    if (readOnly) return;
    const count = NODE_ICON_OPTIONS.length;
    let nextIdx: number | null = null;
    if (event.key === "ArrowRight" || event.key === "ArrowDown") nextIdx = (idx + 1) % count;
    else if (event.key === "ArrowLeft" || event.key === "ArrowUp") nextIdx = (idx - 1 + count) % count;
    else if (event.key === "Home") nextIdx = 0;
    else if (event.key === "End") nextIdx = count - 1;
    if (nextIdx === null) return;
    event.preventDefault();
    const target = NODE_ICON_OPTIONS[nextIdx];
    if (!target) return;
    handlePickIcon(target.id);
    const group = (event.currentTarget as HTMLElement | null)?.closest('[role="radiogroup"]');
    group?.querySelectorAll<HTMLButtonElement>('[role="radio"]')?.[nextIdx]?.focus();
  }
</script>

<div
  data-testid="settings-node-identity-section"
  data-setting-field="nodes.identity"
  class="space-y-5 {highlighted
    ? 'rounded-lg ring-1 ring-accent/60 ring-offset-4 ring-offset-bg-canvas'
    : ''}"
>
  <form
    onsubmit={(e) => {
      e.preventDefault();
      void savePatch({ displayName: nameDraft });
    }}
    class="flex items-start gap-4"
  >
    <span
      aria-hidden="true"
      data-testid="settings-node-identity-tile"
      style={nodeTileStyle(savedColor)}
      class="inline-flex h-14 w-14 shrink-0 items-center justify-center rounded-2xl border border-border-default bg-bg-surface text-text-primary"
    >
      <NodeIcon icon={activeIcon} color={savedColor} size={26} dim={!isOnline} />
    </span>

    <div class="min-w-0 flex-1 space-y-1.5">
      <div class="flex flex-wrap items-center gap-2">
        <input
          id="zvs-node-alias"
          type="text"
          maxlength="80"
          bind:value={nameDraft}
          disabled={readOnly || saving}
          aria-label="Имя узла"
          data-testid="settings-node-name-input"
          placeholder={node.name}
          class="min-w-[9rem] flex-1 rounded-md border border-border-default bg-bg-field px-3 py-1.5 text-[0.9375rem] font-semibold text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none disabled:opacity-45 {isPhone
            ? 'min-h-[44px] text-base'
            : 'h-9'}"
        />
        <Button
          type="submit"
          variant="primary"
          size="sm"
          disabled={readOnly || saving || !nameDirty}
          data-testid="settings-node-name-save-btn"
        >
          {saving ? "Сохранение…" : "Сохранить"}
        </Button>
        {#if savedCustomName && !readOnly}
          <Tooltip text={`Вернуть исходное имя (${node.name})`} placement="top">
            <button
              type="button"
              disabled={saving}
              aria-label="Вернуть исходное имя узла"
              onclick={() => {
                nameDraft = "";
                void savePatch({ displayName: "" });
              }}
              class="inline-flex items-center justify-center rounded-sm text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-8 w-8'}"
            >
              <Icon name="rotate-ccw" size={13} />
            </button>
          </Tooltip>
        {/if}
      </div>
      <p class="text-xs text-text-muted">{roleSubtitle}</p>
    </div>
  </form>

  <SettingsSection
    title="Иконка и цвет"
    subtitle="по ним узел узнаётся в списке сессий"
    cardClass="divide-y-0 space-y-4 p-4"
  >
    <div
      role="radiogroup"
      aria-label="Иконка узла {preferences.getNodeDisplayName(node)}"
      aria-busy={saving}
      class="grid gap-1 {isPhone
        ? 'grid-cols-[repeat(auto-fill,minmax(2.75rem,1fr))]'
        : 'grid-cols-[repeat(auto-fill,minmax(2.375rem,1fr))]'}"
    >
      {#each NODE_ICON_OPTIONS as opt, idx (opt.id)}
        {@const selected = opt.id === activeIcon}
        <Tooltip text={opt.label} placement="top">
          <button
            type="button"
            role="radio"
            aria-checked={selected}
            aria-label="Иконка: {opt.label}"
            tabindex={selected ? 0 : -1}
            disabled={readOnly}
            data-testid="settings-node-icon-{opt.id}"
            onclick={() => handlePickIcon(opt.id)}
            onkeydown={(e) => handleIconKeydown(e, idx)}
            class="inline-flex aspect-square w-full items-center justify-center rounded-lg border transition-colors cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed {selected
              ? 'border-card-active-border bg-bg-elevated text-text-primary'
              : 'border-border-subtle bg-bg-field text-text-muted hover:border-border-default hover:text-text-primary disabled:opacity-45'}"
          >
            <NodeIcon icon={opt.id} color={selected ? savedColor : ""} size={17} />
          </button>
        </Tooltip>
      {/each}
    </div>

    <div
      role="radiogroup"
      aria-label="Цвет узла"
      class="flex flex-wrap items-center {isPhone ? 'gap-1' : 'gap-2'}"
    >
      <Tooltip text="Нейтральный" placement="top">
        <button
          type="button"
          role="radio"
          aria-checked={savedColor === ""}
          aria-label="Цвет: Нейтральный"
          disabled={readOnly}
          data-testid="settings-node-color-neutral"
          onclick={() => handlePickColor("")}
          class="inline-flex items-center justify-center rounded-full transition-transform cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
            ? 'h-11 w-11'
            : 'h-6 w-6'}"
        >
          <span
            aria-hidden="true"
            class="inline-block rounded-full border border-border-strong bg-text-muted/35 {isPhone
              ? 'h-7 w-7'
              : 'h-6 w-6'} {savedColor === '' ? 'outline-2 outline-offset-2 outline-text-primary' : ''}"
          ></span>
          <span class="sr-only">Нейтральный</span>
        </button>
      </Tooltip>
      {#each NODE_COLOR_OPTIONS as opt (opt.id)}
        {@const selected = savedColor === opt.id}
        <Tooltip text={opt.label} placement="top">
          <button
            type="button"
            role="radio"
            aria-checked={selected}
            aria-label="Цвет: {opt.label}"
            disabled={readOnly}
            data-testid="settings-node-color-{opt.id}"
            onclick={() => handlePickColor(opt.id)}
            class="inline-flex items-center justify-center rounded-full transition-transform cursor-pointer focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 {isPhone
              ? 'h-11 w-11'
              : 'h-6 w-6'}"
          >
            <span
              aria-hidden="true"
              style:background-color={nodeColorCssVar(opt.id)}
              class="inline-block rounded-full shadow-[inset_0_0_0_1px_rgba(240,236,224,0.16)] {isPhone
                ? 'h-7 w-7'
                : 'h-6 w-6'} {selected ? 'outline-2 outline-offset-2 outline-text-primary' : ''}"
            ></span>
            <span class="sr-only">{opt.label}</span>
          </button>
        </Tooltip>
      {/each}
    </div>

    {#if duplicateTwins.length > 0}
      <div
        role="status"
        data-testid="settings-node-identity-duplicate-warning"
        class="flex items-start gap-2 text-xs text-status-warning"
      >
        <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
        <span>
          Так же выглядит «{duplicateTwins.map((t) => preferences.getNodeDisplayName(t)).join("», «")}» — в списке сессий их не различить.
        </span>
      </div>
    {/if}

    {#if identityError || identitySyncNotice}
      <div
        role={identityError ? "alert" : "status"}
        class="flex flex-wrap items-center justify-between gap-2 text-xs {identityError
          ? 'text-status-danger'
          : 'text-text-muted'}"
      >
        <span>{identityError ?? identitySyncNotice}</span>
        {#if onReloadNodeSettings && (identityError || !canSaveToNode)}
          <Button
            variant="secondary"
            size="xs"
            data-testid="settings-node-identity-reload-btn"
            onclick={() => {
              identityError = null;
              void onReloadNodeSettings();
            }}
          >
            Обновить настройки
          </Button>
        {/if}
      </div>
    {:else if savedNote}
      <div role="status" class="text-xs text-status-online">{savedNote}</div>
    {/if}
  </SettingsSection>
</div>
