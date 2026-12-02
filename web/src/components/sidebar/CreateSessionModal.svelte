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
    onCreated: (nodeId: string, sessionId: string) => void;
  }

  let { open = $bindable(), shell, composer, onClose, onCreated }: Props = $props();

  let selectedNodeId = $state("");
  let selectedHarness = $state("");
  let selectedModelId = $state("");
  let selectedThinking = $state("");
  let selectedPermission = $state("");
  let title = $state("");
  let projectPathsRaw = $state("");
  let submitting = $state(false);
  let errorMessage = $state<string | null>(null);

  let onlineNodes = $derived<NodeInfo[]>(
    shell.nodeList.filter((n) => n.state === "online"),
  );

  let activeNode = $derived<NodeInfo | undefined>(
    onlineNodes.find((n) => n.nodeId === selectedNodeId) ?? onlineNodes[0],
  );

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
    if (activeNode && selectedNodeId !== activeNode.nodeId) {
      selectedNodeId = activeNode.nodeId;
    }
  });

  $effect(() => {
    if (activeCapability && selectedHarness !== activeCapability.harness) {
      selectedHarness = activeCapability.harness;
    }
  });

  $effect(() => {
    if (activeModel && selectedModelId !== activeModel.id) {
      selectedModelId = activeModel.id;
    } else if (!activeModel) {
      selectedModelId = "";
    }
  });

  $effect(() => {
    if (availableThinking.length === 0) {
      selectedThinking = "";
    } else if (!availableThinking.includes(selectedThinking)) {
      selectedThinking = availableThinking[0];
    }
  });

  $effect(() => {
    if (availablePermissions.length === 0) {
      selectedPermission = "";
    } else if (!availablePermissions.includes(selectedPermission)) {
      selectedPermission = availablePermissions[0];
    }
  });

  async function handleSubmit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (!activeNode || !activeCapability || submitting) return;

    submitting = true;
    errorMessage = null;
    try {
      const projectPaths = projectPathsRaw
        .split(/\r?\n/)
        .map((line) => line.trim())
        .filter((line) => line.length > 0);

      const res = await composer.createSession(activeNode.nodeId, {
        harness: activeCapability.harness,
        ...(title.trim() ? { title: title.trim() } : {}),
        ...(selectedModelId ? { modelId: selectedModelId } : {}),
        ...(selectedThinking ? { thinkingLevel: selectedThinking } : {}),
        ...(selectedPermission ? { permissionMode: selectedPermission } : {}),
        ...(projectPaths.length > 0 ? { projectPaths } : {}),
      });

      title = "";
      projectPathsRaw = "";
      open = false;
      onCreated(activeNode.nodeId, res.session.id);
    } catch (err) {
      errorMessage =
        err instanceof Error ? err.message : "Failed to create session";
    } finally {
      submitting = false;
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
      class="fixed top-1/2 left-1/2 z-50 w-full max-w-md -translate-x-1/2 -translate-y-1/2 rounded-lg border border-border-default bg-bg-panel p-5 shadow-2xl"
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
            disabled={onlineNodes.length === 0}
            class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 text-xs text-text-primary focus:border-accent focus:outline-none"
          >
            {#if onlineNodes.length === 0}
              <option value="">No online nodes available</option>
            {:else}
              {#each onlineNodes as node (node.nodeId)}
                <option value={node.nodeId}>
                  {node.name} ({node.role})
                </option>
              {/each}
            {/if}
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
              disabled={capabilities.length === 0}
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
              disabled={availableModels.length === 0}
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
            placeholder="/path/to/worktree"
            class="mt-1 w-full rounded-md border border-border-default bg-bg-surface px-2.5 py-1.5 font-mono text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none"
          ></textarea>
        </div>

        {#if errorMessage}
          <div class="rounded-md border border-status-danger/30 bg-status-danger-soft px-3 py-2 text-xs text-status-danger">
            {errorMessage}
          </div>
        {/if}

        <div class="flex items-center justify-end gap-2 pt-2">
          <Button variant="ghost" onclick={onClose}>Cancel</Button>
          <Button
            type="submit"
            variant="primary"
            disabled={submitting || !activeNode || !activeCapability}
          >
            <Plus class="h-3.5 w-3.5" />
            {submitting ? "Creating..." : "Create session"}
          </Button>
        </div>
      </form>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
