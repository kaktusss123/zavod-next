<script lang="ts">
  import {
    Check,
    PanelRightOpen,
    Pencil,
    Square,
    Trash2,
    X,
  } from "lucide-svelte";
  import type { Capabilities, NodeInfo, Session } from "../../gen/client.js";
  import type { SessionStore } from "../../stores/session.svelte.js";
  import Badge from "../ui/Badge.svelte";
  import Button from "../ui/Button.svelte";
  import StatusBadge from "../ui/StatusBadge.svelte";

  interface Props {
    session: Session;
    sessionStore: SessionStore;
    node?: NodeInfo;
    writeEnabled: boolean;
    capabilities?: Capabilities;
    inspectorOpen: boolean;
    onToggleInspector: () => void;
  }

  let {
    session,
    sessionStore,
    node,
    writeEnabled,
    capabilities,
    inspectorOpen,
    onToggleInspector,
  }: Props = $props();

  let editingTitle = $state(false);
  let titleDraft = $state("");
  let busy = $state(false);
  let confirmingDelete = $state(false);

  let activeModel = $derived(
    capabilities?.models.find((m) => m.id === session.modelId) ??
      capabilities?.models[0],
  );
  let thinkingLevels = $derived<string[]>(
    capabilities?.supportsThinking ? (activeModel?.thinkingLevels ?? []) : [],
  );
  let permissionModes = $derived<string[]>(capabilities?.permissionModes ?? []);

  let canStop = $derived(
    writeEnabled &&
      (sessionStore.restarting ||
        session.status === "running" ||
        session.status === "stopping" ||
        session.status === "waiting_input"),
  );

  function startEditTitle(): void {
    titleDraft = session.title;
    editingTitle = true;
  }

  async function saveTitle(): Promise<void> {
    if (!writeEnabled || busy) return;
    const trimmed = titleDraft.trim();
    if (!trimmed || trimmed === session.title) {
      editingTitle = false;
      return;
    }
    busy = true;
    try {
      await sessionStore.patchSession({ title: trimmed });
      editingTitle = false;
    } finally {
      busy = false;
    }
  }

  async function handleModelChange(modelId: string): Promise<void> {
    if (!writeEnabled || busy) return;
    busy = true;
    try {
      await sessionStore.patchSession({ modelId });
    } finally {
      busy = false;
    }
  }

  async function handleThinkingChange(thinkingLevel: string): Promise<void> {
    if (!writeEnabled || busy) return;
    busy = true;
    try {
      await sessionStore.patchSession({ thinkingLevel });
    } finally {
      busy = false;
    }
  }

  async function handlePermissionChange(permissionMode: string): Promise<void> {
    if (!writeEnabled || busy) return;
    busy = true;
    try {
      await sessionStore.patchSession({ permissionMode });
    } finally {
      busy = false;
    }
  }

  async function handleStop(): Promise<void> {
    if (!canStop || busy) return;
    busy = true;
    try {
      await sessionStore.stop();
    } finally {
      busy = false;
    }
  }

  async function handleDelete(): Promise<void> {
    if (!writeEnabled || busy) return;
    busy = true;
    try {
      await sessionStore.deleteActiveSession();
      confirmingDelete = false;
    } finally {
      busy = false;
    }
  }
</script>

<header class="flex flex-wrap items-center justify-between gap-2 border-b border-border-subtle bg-bg-panel px-4 py-2">
  <div class="flex min-w-0 items-center gap-2">
    {#if editingTitle}
      <form
        onsubmit={(e) => {
          e.preventDefault();
          void saveTitle();
        }}
        class="flex items-center gap-1"
      >
        <input
          type="text"
          bind:value={titleDraft}
          class="w-56 rounded border border-accent bg-bg-surface px-2 py-0.5 text-xs text-text-primary focus:outline-none"
        />
        <Button type="submit" variant="primary" size="xs" disabled={!writeEnabled || busy}>
          <Check class="h-3 w-3" />
        </Button>
        <Button variant="ghost" size="xs" onclick={() => (editingTitle = false)}>
          <X class="h-3 w-3" />
        </Button>
      </form>
    {:else}
      <h1 class="truncate text-sm font-semibold text-text-primary">
        {session.title || session.id}
      </h1>
      {#if writeEnabled}
        <button
          type="button"
          onclick={startEditTitle}
          class="rounded p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary cursor-pointer"
          title="Rename session"
        >
          <Pencil class="h-3 w-3" />
        </button>
      {/if}
    {/if}

    <StatusBadge status={session.status} />
    {#if node}
      <Badge tone={node.state === "online" ? "online" : "danger"} mono>{node.name}</Badge>
    {/if}
    <Badge tone="neutral" mono>{session.harness}</Badge>
  </div>

  <div class="flex flex-wrap items-center gap-1.5">
    {#if capabilities && capabilities.models.length > 0}
      <select
        aria-label="Session model"
        value={session.modelId ?? ""}
        disabled={!writeEnabled || busy}
        onchange={(e) => handleModelChange(e.currentTarget.value)}
        class="h-7 rounded-md border border-border-default bg-bg-surface px-2 text-[11px] text-text-secondary focus:border-accent focus:outline-none disabled:opacity-50"
      >
        {#each capabilities.models as m (m.id)}
          <option value={m.id}>{m.displayName}</option>
        {/each}
      </select>
    {/if}

    {#if thinkingLevels.length > 0}
      <select
        aria-label="Thinking level"
        value={session.thinkingLevel ?? thinkingLevels[0]}
        disabled={!writeEnabled || busy}
        onchange={(e) => handleThinkingChange(e.currentTarget.value)}
        class="h-7 rounded-md border border-border-default bg-bg-surface px-2 text-[11px] text-text-secondary focus:border-accent focus:outline-none disabled:opacity-50"
      >
        {#each thinkingLevels as level (level)}
          <option value={level}>think: {level}</option>
        {/each}
      </select>
    {/if}

    {#if permissionModes.length > 0}
      <select
        aria-label="Permission mode"
        value={session.permissionMode ?? permissionModes[0]}
        disabled={!writeEnabled || busy}
        onchange={(e) => handlePermissionChange(e.currentTarget.value)}
        class="h-7 rounded-md border border-border-default bg-bg-surface px-2 text-[11px] text-text-secondary focus:border-accent focus:outline-none disabled:opacity-50"
      >
        {#each permissionModes as mode (mode)}
          <option value={mode}>perm: {mode}</option>
        {/each}
      </select>
    {/if}

    {#if canStop}
      <Button variant="danger" size="xs" onclick={handleStop} disabled={busy}>
        <Square class="h-3 w-3" />
        Stop
      </Button>
    {/if}

    {#if confirmingDelete}
      <div class="inline-flex items-center gap-1 rounded border border-status-danger/35 bg-status-danger-soft px-1.5 py-0.5">
        <span class="text-[11px] text-status-danger">Delete?</span>
        <Button variant="danger" size="xs" onclick={handleDelete} disabled={!writeEnabled || busy}>
          Yes
        </Button>
        <Button variant="ghost" size="xs" onclick={() => (confirmingDelete = false)}>
          No
        </Button>
      </div>
    {:else if writeEnabled}
      <Button
        variant="ghost"
        size="xs"
        onclick={() => (confirmingDelete = true)}
        title="Delete session"
      >
        <Trash2 class="h-3.5 w-3.5 text-text-muted hover:text-status-danger" />
      </Button>
    {/if}

    {#if !inspectorOpen}
      <Button variant="secondary" size="xs" onclick={onToggleInspector} title="Open right inspector">
        <PanelRightOpen class="h-3.5 w-3.5" />
        Inspector
      </Button>
    {/if}
  </div>
</header>
