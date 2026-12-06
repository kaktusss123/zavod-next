<script lang="ts">
  import { Dialog } from "bits-ui";
  import { Plus, X } from "lucide-svelte";
  import type { Capabilities, NodeInfo } from "../../gen/client.js";
  import type { ComposerStore } from "../../stores/composer.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import Button from "../ui/Button.svelte";

  interface Props {
    open: boolean;
    shell: ShellStore;
    composer: ComposerStore;
    onClose: () => void;
    onAfterClose?: () => void;
    onCreated: (nodeId: string, sessionId: string) => void;
  }

  let {
    open = $bindable(),
    shell,
    composer,
    onClose,
    onAfterClose,
    onCreated,
  }: Props = $props();

  let selectedNodeId = $state("");
  let selectedHarness = $state("");
  let selectedModelId = $state("");
  let selectedThinking = $state("");
  let selectedPermission = $state("");
  let title = $state("");
  let projectPathsRaw = $state("");
  let errorMessage = $state<string | null>(null);

  let onlineNodes = $derived<NodeInfo[]>(
    shell.nodeList.filter((n) => n.state === "online"),
  );

  let targetNodeId = $derived(composer.pendingCreationNodeId ?? selectedNodeId);
  let activeNode = $derived(shell.getNode(targetNodeId));
  let targetOffline = $derived(Boolean(targetNodeId) && activeNode?.state !== "online");
  let formLocked = $derived(composer.pendingCreationNodeId !== null);
  let submitting = $derived(composer.creating);

  let capabilities = $derived<Capabilities[]>(activeNode?.capabilities ?? []);

  let activeCapability = $derived<Capabilities | undefined>(
    capabilities.find((c) => c.harness === selectedHarness) ?? capabilities[0],
  );

  let availableModels = $derived(activeCapability?.models ?? []);

  let activeModel = $derived(
    availableModels.find((m) => m.id === selectedModelId) ?? availableModels[0],
  );

  let availableThinking = $derived<string[]>(
    activeCapability?.supportsThinking
      ? (activeModel?.thinkingLevels ?? [])
      : [],
  );

  let availablePermissions = $derived<string[]>(
    activeCapability?.permissionModes ?? [],
  );

  $effect(() => {
    if (!open) return;
    if (!selectedNodeId && onlineNodes[0]) {
      selectedNodeId = onlineNodes[0].nodeId;
    }
  });

  $effect(() => {
    if (formLocked) return;
    if (activeCapability && selectedHarness !== activeCapability.harness) {
      selectedHarness = activeCapability.harness;
    }
  });

  $effect(() => {
    if (formLocked) return;
    if (activeModel && selectedModelId !== activeModel.id) {
      selectedModelId = activeModel.id;
    } else if (!activeModel) {
      selectedModelId = "";
    }
  });

  $effect(() => {
    if (formLocked) return;
    if (availableThinking.length === 0) {
      selectedThinking = "";
    } else if (!availableThinking.includes(selectedThinking)) {
      selectedThinking = availableThinking[0];
    }
  });

  $effect(() => {
    if (formLocked) return;
    if (availablePermissions.length === 0) {
      selectedPermission = "";
    } else if (!availablePermissions.includes(selectedPermission)) {
      selectedPermission = availablePermissions[0];
    }
  });

  function submitForm() {
    if (!activeCapability) return null;
    const projectPaths = projectPathsRaw
      .split(/\r?\n/)
      .map((line) => line.trim())
      .filter((line) => line.length > 0);

    return composer.createSession(targetNodeId, {
      harness: activeCapability.harness,
      ...(title.trim() ? { title: title.trim() } : {}),
      ...(activeModel ? { modelId: activeModel.id } : {}),
      ...(selectedThinking ? { thinkingLevel: selectedThinking } : {}),
      ...(selectedPermission ? { permissionMode: selectedPermission } : {}),
      ...(projectPaths.length > 0 ? { projectPaths } : {}),
    });
  }

  async function handleSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (submitting || targetOffline) return;
    errorMessage = null;
    try {
      const result = formLocked
        ? await composer.retryCreateSession()
        : await submitForm();
      if (!result) return;

      title = "";
      projectPathsRaw = "";
      if (open) {
        open = false;
        onCreated(result.nodeId, result.sessionId);
      }
    } catch (err) {
      errorMessage =
        err instanceof Error ? err.message : "Failed to create session";
    }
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
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      class="fixed top-1/2 left-1/2 z-50 max-h-[calc(100dvh_-_24px)] w-[min(28rem,calc(100vw_-_24px))] -translate-x-1/2 -translate-y-1/2 overflow-y-auto rounded-lg border border-border-default bg-bg-panel p-5 shadow-2xl"
    >
      <div class="flex items-start justify-between gap-3 border-b border-border-subtle pb-3">
        <div>
          <Dialog.Title class="text-sm font-semibold text-text-primary">
            New task session
          </Dialog.Title>
          <Dialog.Description class="mt-0.5 text-xs text-text-muted">
            Options are derived directly from target node capabilities.
          </Dialog.Description>
        </div>
        <Dialog.Close
          class="rounded p-1 text-text-muted hover:bg-bg-hover hover:text-text-primary"
          aria-label="Close"
        >
          <X class="h-4 w-4" />
        </Dialog.Close>
      </div>

      <form onsubmit={handleSubmit} class="mt-4 space-y-3.5">
        <div>
          <label class="block text-[11px] font-medium text-text-secondary" for="create-node">
            Target node
          </label>
          <select
            id="create-node"
            bind:value={selectedNodeId}
            disabled={formLocked || (onlineNodes.length === 0 && !targetNodeId)}
            class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
          >
            {#if targetOffline}
              <option value={targetNodeId}>{activeNode?.name ?? targetNodeId} (offline)</option>
            {:else if onlineNodes.length === 0}
              <option value="">No online nodes available</option>
            {/if}
            {#each onlineNodes as node (node.nodeId)}
              <option value={node.nodeId}>
                {node.name} ({node.role})
              </option>
            {/each}
          </select>
        </div>

        <div>
          <label class="block text-[11px] font-medium text-text-secondary" for="create-title">
            Title (optional)
          </label>
          <input
            id="create-title"
            type="text"
            bind:value={title}
            disabled={formLocked}
            placeholder="e.g. Fix peer reconnect cursor race"
            class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
          />
        </div>

        <div class="grid grid-cols-2 gap-3">
          <div>
            <label class="block text-[11px] font-medium text-text-secondary" for="create-harness">
              Harness
            </label>
            <select
              id="create-harness"
              bind:value={selectedHarness}
              disabled={formLocked || capabilities.length === 0}
              class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
            >
              {#if capabilities.length === 0}
                <option value="">None reported</option>
              {:else}
                {#each capabilities as cap (cap.harness)}
                  <option value={cap.harness}>{cap.harness}</option>
                {/each}
              {/if}
            </select>
          </div>

          <div>
            <label class="block text-[11px] font-medium text-text-secondary" for="create-model">
              Model
            </label>
            <select
              id="create-model"
              bind:value={selectedModelId}
              disabled={formLocked || availableModels.length === 0}
              class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
            >
              {#if availableModels.length === 0}
                <option value="">Default</option>
              {:else}
                {#each availableModels as model (model.id)}
                  <option value={model.id}>{model.displayName}</option>
                {/each}
              {/if}
            </select>
          </div>
        </div>

        <div class="grid grid-cols-2 gap-3">
          {#if availableThinking.length > 0}
            <div>
              <label class="block text-[11px] font-medium text-text-secondary" for="create-thinking">
                Thinking level
              </label>
              <select
                id="create-thinking"
                bind:value={selectedThinking}
                disabled={formLocked}
                class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
              >
                {#each availableThinking as level (level)}
                  <option value={level}>{level}</option>
                {/each}
              </select>
            </div>
          {/if}

          {#if availablePermissions.length > 0}
            <div>
              <label class="block text-[11px] font-medium text-text-secondary" for="create-permission">
                Permission mode
              </label>
              <select
                id="create-permission"
                bind:value={selectedPermission}
                disabled={formLocked}
                class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
              >
                {#each availablePermissions as mode (mode)}
                  <option value={mode}>{mode}</option>
                {/each}
              </select>
            </div>
          {/if}
        </div>

        <div>
          <label class="block text-[11px] font-medium text-text-secondary" for="create-projects">
            Initial project paths (one per line, optional)
          </label>
          <textarea
            id="create-projects"
            rows="2"
            bind:value={projectPathsRaw}
            disabled={formLocked}
            placeholder="/path/to/worktree"
            class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
          ></textarea>
        </div>

        {#if errorMessage || targetOffline}
          <div role="alert" class="space-y-1 rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
            {#if errorMessage}<p>{errorMessage}</p>{/if}
            {#if composer.creationUncertain}
              <p>Creation on {activeNode?.name ?? targetNodeId} may have succeeded. Retry to recover the result.</p>
            {/if}
            {#if targetOffline}<p>{activeNode?.name ?? targetNodeId} is offline.</p>{/if}
          </div>
        {/if}

        <div class="flex flex-wrap items-center justify-end gap-2 pt-2">
          {#if formLocked && !submitting}
            <Button variant="ghost" onclick={() => {
              composer.discardPendingCreation();
              errorMessage = null;
            }}>{composer.creationUncertain ? "Discard retry" : "Change request"}</Button>
          {/if}
          <Button variant="ghost" onclick={onClose}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            disabled={submitting || targetOffline || (!formLocked && !activeCapability)}
          >
            <Plus class="h-3.5 w-3.5" />
            {submitting ? "Creating..." : formLocked ? "Retry creation" : "Create session"}
          </Button>
        </div>
      </form>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
