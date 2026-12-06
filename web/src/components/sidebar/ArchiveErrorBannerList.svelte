<script lang="ts">
  import { sessionAddressKey } from "../../lib/sessionList.js";
  import type {
    ArchiveStore,
    ScopedArchiveError,
  } from "../../stores/archive.svelte.js";
  import type { ShellStore } from "../../stores/shell.svelte.js";
  import ArchiveErrorAlert from "./ArchiveErrorAlert.svelte";

  interface Props {
    errors: readonly ScopedArchiveError[];
    shell: ShellStore;
    archive: ArchiveStore;
    isPhone?: boolean;
    slotTestId: string;
    itemTestIdPrefix?: string;
    class?: string;
  }

  let {
    errors,
    shell,
    archive,
    isPhone = false,
    slotTestId,
    itemTestIdPrefix = "archive-detached-error",
    class: className = "",
  }: Props = $props();

  function formatContextLabel(error: ScopedArchiveError): string {
    const liveTitle = shell.getSessionSummary(
      error.nodeId,
      error.sessionId,
    )?.title;
    const title = liveTitle || error.title || error.sessionId;
    const nodeName = shell.getNode(error.nodeId)?.name ?? error.nodeId;
    return `${title} · ${nodeName}`;
  }
</script>

{#if errors.length > 0}
  <div data-testid={slotTestId} class="space-y-1.5 {className}">
    {#each errors as err (sessionAddressKey(err.nodeId, err.sessionId))}
      <ArchiveErrorAlert
        error={err}
        reconciling={archive.isReconciling(err.nodeId, err.sessionId)}
        {isPhone}
        contextLabel={formatContextLabel(err)}
        testId="{itemTestIdPrefix}-{err.nodeId}-{err.sessionId}"
        dismissTestId="archive-error-dismiss-{err.nodeId}-{err.sessionId}"
        onDismiss={() => archive.clearError(err.nodeId, err.sessionId)}
      />
    {/each}
  </div>
{/if}
