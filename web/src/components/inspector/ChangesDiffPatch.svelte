<script lang="ts">
  import { tick, untrack } from "svelte";
  import { diffLineClass, type DiffFile } from "../../lib/diffFiles.js";
  import type { ChangesDiffStore } from "../../stores/changesDiff.svelte.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    file: DiffFile;
    fileKey: string;
    nodeId: string | null;
    sessionId: string | null;
    changes: ChangesDiffStore;
    active: boolean;
  }

  let { file, fileKey, nodeId, sessionId, changes, active }: Props = $props();

  let preEl = $state<HTMLPreElement | null>(null);
  let restoring = false;

  // Restore both scroll axes once per mount/activation/target without overwriting saved offsets on teardown.
  $effect(() => {
    const el = preEl;
    const targetNodeId = nodeId;
    const targetSessionId = sessionId;
    const targetFileKey = fileKey;
    const isActive = active;
    if (!el || !isActive || !targetNodeId || !targetSessionId) return;

    let cancelled = false;
    const saved = untrack(() =>
      changes.getPatchScroll(targetNodeId, targetSessionId, targetFileKey),
    );
    const needsApply =
      saved.scrollTop > 0 ||
      saved.scrollLeft > 0 ||
      el.scrollTop !== 0 ||
      el.scrollLeft !== 0;

    if (!needsApply) {
      restoring = false;
    } else {
      restoring = true;
      el.scrollTop = saved.scrollTop;
      el.scrollLeft = saved.scrollLeft;
      void tick().then(() => {
        if (cancelled) return;
        if (preEl === el && active && el.isConnected) {
          el.scrollTop = saved.scrollTop;
          el.scrollLeft = saved.scrollLeft;
        }
        restoring = false;
      });
    }

    return () => {
      cancelled = true;
      restoring = true;
    };
  });

  function handleScroll(): void {
    if (!preEl || !preEl.isConnected || !active || restoring || !nodeId || !sessionId) {
      return;
    }
    changes.setPatchScroll(
      nodeId,
      sessionId,
      fileKey,
      preEl.scrollTop,
      preEl.scrollLeft,
    );
  }
</script>

<div class="border-t border-border-subtle bg-bg-code">
  <div class="flex items-center justify-between border-b border-border-subtle/70 px-2.5 py-1 text-[10px] text-text-muted">
    <span class="font-mono">{file.projectName}</span>
    {#if file.truncated}
      <Badge tone="warning">patch truncated</Badge>
    {/if}
  </div>
  {#if file.binary}
    <div class="px-3 py-2 text-[11px] text-text-muted">Binary file changed.</div>
  {:else if file.patch}
    <pre
      bind:this={preEl}
      data-horizontal-scroll
      data-testid="changes-patch-pre"
      onscroll={handleScroll}
      class="max-h-80 overflow-auto p-2 font-mono text-[11px] leading-4.5"
    >{#each file.patch.split("\n") as line, idx (idx)}<span class="block px-1 {diffLineClass(line)}">{line}</span>{/each}</pre>
  {:else}
    <div class="px-3 py-2 text-[11px] text-text-muted">No patch body available.</div>
  {/if}
</div>
