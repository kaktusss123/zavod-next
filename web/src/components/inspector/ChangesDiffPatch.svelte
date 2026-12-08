<script lang="ts">
  import { tick, untrack } from "svelte";
  import {
    diffSideLabel,
    parseUnifiedDiffPatch,
    unifiedDiffLineClass,
    type DiffFile,
    type FileLineTarget,
    type UnifiedDiffLine,
  } from "../../lib/diffFiles.js";
  import type { ChangesDiffStore } from "../../stores/changesDiff.svelte.js";
  import Badge from "../ui/Badge.svelte";

  interface Props {
    file: DiffFile;
    fileKey: string;
    nodeId: string | null;
    sessionId: string | null;
    changes: ChangesDiffStore;
    active: boolean;
    onOpenLine?: (
      file: DiffFile,
      target: FileLineTarget,
      triggerEl: HTMLElement | null,
    ) => void;
  }

  let {
    file,
    fileKey,
    nodeId,
    sessionId,
    changes,
    active,
    onOpenLine,
  }: Props = $props();

  let preEl = $state<HTMLElement | null>(null);
  let restoring = false;

  const parsedLines = $derived(
    file.patch ? parseUnifiedDiffPatch(file.patch) : [],
  );
  const sideLabel = $derived(diffSideLabel(file));

  function buildLineTarget(idx: number, line: UnifiedDiffLine): FileLineTarget | null {
    if (line.newLine === null || file.status === "deleted") return null;
    let contextBefore: string | undefined;
    for (let j = idx - 1; j >= 0; j--) {
      const prev = parsedLines[j]!;
      if (prev.newLine !== null) {
        contextBefore = prev.content;
        break;
      }
      if (prev.kind === "hunk" || prev.kind === "meta") break;
    }
    let contextAfter: string | undefined;
    for (let j = idx + 1; j < parsedLines.length; j++) {
      const next = parsedLines[j]!;
      if (next.newLine !== null) {
        contextAfter = next.content;
        break;
      }
      if (next.kind === "hunk" || next.kind === "meta") break;
    }
    return {
      line: line.newLine,
      expectedText: line.content,
      ...(contextBefore !== undefined ? { contextBefore } : {}),
      ...(contextAfter !== undefined ? { contextAfter } : {}),
      sourceSide: file.staged ? "staged_index" : "working_tree",
    };
  }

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
  <div class="flex flex-wrap items-center justify-between gap-1.5 border-b border-border-subtle/70 px-2.5 py-1 text-[10px] text-text-muted">
    <div class="flex min-w-0 flex-wrap items-center gap-1.5">
      <span class="font-mono">{file.projectName}</span>
      <Badge tone={file.staged ? "accent" : "neutral"}>{sideLabel}</Badge>
      {#if file.oldPath && file.oldPath !== file.path}
        <span class="truncate font-mono text-text-secondary" data-testid="changes-old-path">
          {file.oldPath} → {file.path}
        </span>
      {/if}
    </div>
    {#if file.truncated}
      <Badge tone="warning">patch truncated</Badge>
    {/if}
  </div>
  {#if file.binary}
    <div class="px-3 py-2 text-[11px] text-text-muted">Binary file changed.</div>
  {:else if file.patch}
    <div
      bind:this={preEl}
      data-horizontal-scroll
      data-testid="changes-patch-pre"
      onscroll={handleScroll}
      class="max-h-80 overflow-auto p-2 font-mono text-[11px] leading-4.5"
    >
      {#each parsedLines as line, idx (idx)}
        {@const canOpenLine = Boolean(
          onOpenLine && line.newLine !== null && file.status !== "deleted",
        )}
        <div class="flex items-start gap-1.5 px-1 {unifiedDiffLineClass(line.kind)}">
          <span
            class="w-8 shrink-0 select-none text-right text-[10px] text-text-faint tabular-nums"
            data-old-line={line.oldLine ?? ""}
          >
            {line.oldLine ?? ""}
          </span>
          {#if canOpenLine}
            <button
              type="button"
              data-new-line={line.newLine ?? ""}
              aria-label="Open {file.path} at line {line.newLine}"
              onclick={(event) => {
                const target = buildLineTarget(idx, line);
                if (target) onOpenLine?.(file, target, event.currentTarget);
              }}
              class="w-8 shrink-0 select-none text-right text-[10px] text-text-muted tabular-nums hover:text-accent hover:underline cursor-pointer"
            >
              {line.newLine}
            </button>
          {:else}
            <span
              class="w-8 shrink-0 select-none text-right text-[10px] text-text-faint tabular-nums"
              data-new-line={line.newLine ?? ""}
            >
              {line.newLine ?? ""}
            </span>
          {/if}
          <span
            class="min-w-0 flex-1 whitespace-pre-wrap break-all {line.kind === 'del'
              ? 'line-through decoration-current/45'
              : ''}"
          >{line.text}</span>
        </div>
      {/each}
    </div>
  {:else}
    <div class="px-3 py-2 text-[11px] text-text-muted">No patch body available.</div>
  {/if}
</div>
