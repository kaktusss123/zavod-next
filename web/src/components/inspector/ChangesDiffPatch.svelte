<script lang="ts">
  import { tick, untrack } from "svelte";
  import {
    diffSideLabel,
    parseUnifiedDiffPatch,
    type DiffFile,
    type FileLineTarget,
    type UnifiedDiffLine,
  } from "../../lib/diffFiles.js";
  import {
    detectSyntaxLanguage,
    syntaxTokenColorClass,
    tokenizeCodeLine,
  } from "../../lib/syntaxHighlight.js";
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
  const syntaxLang = $derived(detectSyntaxLanguage(file.path));
  const sideLabel = $derived(diffSideLabel(file));

  const HUNK_HEADER_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(?:\s*(.*))?$/;

  function formatHunkHeader(raw: string): string {
    const match = HUNK_HEADER_RE.exec(raw.trim());
    if (!match) return raw;
    const oldStart = Number.parseInt(match[1]!, 10);
    const oldCount = match[2] !== undefined ? Number.parseInt(match[2], 10) : 1;
    const newStart = Number.parseInt(match[3]!, 10);
    const newCount = match[4] !== undefined ? Number.parseInt(match[4], 10) : 1;
    const context = (match[5] ?? "").trim();
    let rangeLabel: string;
    if (newCount === 0 || newStart === 0) {
      rangeLabel =
        oldCount <= 1
          ? `Удалена строка ${oldStart}`
          : `Удалены строки ${oldStart}–${oldStart + oldCount - 1}`;
    } else {
      rangeLabel =
        newCount <= 1
          ? `Строка ${newStart}`
          : `Строки ${newStart}–${newStart + newCount - 1}`;
    }
    return context ? `${rangeLabel} · ${context}` : rangeLabel;
  }
  const showMetaBar = $derived(
    Boolean(
      file.staged ||
        file.truncated ||
        (file.oldPath && file.oldPath !== file.path),
    ),
  );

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

<div class="border-t border-white/[0.07] bg-[#0e0e0d]">
  {#if showMetaBar}
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-white/[0.05] bg-[#141413] px-3.5 py-1.5 text-[0.6875rem] text-[#999992]">
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        {#if file.staged}
          <Badge tone="accent">{sideLabel}</Badge>
        {/if}
        {#if file.oldPath && file.oldPath !== file.path}
          <span class="truncate font-mono text-[#999992]" data-testid="changes-old-path">
            {file.oldPath} → {file.path}
          </span>
        {/if}
      </div>
      {#if file.truncated}
        <Badge tone="warning">patch truncated</Badge>
      {/if}
    </div>
  {/if}

  {#if file.binary}
    <div class="px-4 py-3 text-[0.75rem] text-[#767670]">Binary file changed.</div>
  {:else if file.patch}
    <div
      bind:this={preEl}
      data-horizontal-scroll
      data-testid="changes-patch-pre"
      onscroll={handleScroll}
      class="max-h-[42rem] overflow-auto bg-[#10100f] pb-2 font-mono text-[0.8125rem] leading-[1.3125rem] zavod-diff-scroll"
    >
      {#each parsedLines as line, idx (idx)}
        {#if line.kind === "hunk"}
          <div class="mt-2 rounded-t-[0.3125rem] bg-[#181817] px-[0.625rem] py-[0.3125rem] font-sans text-[0.75rem] leading-[1.125rem] text-[#8e8e88]">
            {formatHunkHeader(line.text)}
          </div>
        {:else if line.kind === "meta"}
          <div class="px-3.5 py-0.5 text-[0.6875rem] text-[#666660]">
            {line.text}
          </div>
        {:else if line.kind === "no_newline"}
          <div class="px-3.5 py-0.5 text-[0.6875rem] italic text-[#666660]">
            {line.text}
          </div>
        {:else}
          {@const canOpenLine = Boolean(
            onOpenLine && line.newLine !== null && file.status !== "deleted",
          )}
          {@const rowClass =
            line.kind === "add"
              ? "bg-[#173329] text-[#e6f2eb] py-[1px]"
              : line.kind === "del"
                ? "bg-[#372120] text-[#f3e1df] py-[1px]"
                : "text-[#d6d5cf]"}
          {@const oldNumClass =
            line.kind === "del" ? "text-[#efaaa4] opacity-72" : "text-[#999992] opacity-72"}
          {@const newNumClass =
            line.kind === "add" ? "text-[#a2e5bd] opacity-72" : "text-[#999992] opacity-72"}
          {@const tokens = tokenizeCodeLine(line.content, syntaxLang)}
          <div class="flex items-start px-2 {rowClass}">
            <span
              class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums {oldNumClass}"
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
                class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums hover:text-[#4fd69c] hover:underline cursor-pointer {newNumClass}"
              >
                {line.newLine}
              </button>
            {:else}
              <span
                class="w-9 shrink-0 select-none pr-2 text-right text-[0.75rem] leading-[1.3125rem] tabular-nums {newNumClass}"
                data-new-line={line.newLine ?? ""}
              >
                {line.newLine ?? ""}
              </span>
            {/if}
            <span class="min-w-0 flex-1 whitespace-pre-wrap break-words pr-3">{#if line.kind === "add"}<span class="inline-block w-4 select-none text-[#a2e5bd]">+</span>{:else if line.kind === "del"}<span class="inline-block w-4 select-none text-[#efaaa4]">-</span>{:else}<span class="inline-block w-4 select-none"> </span>{/if}{#each tokens as tok, tIdx (tIdx)}{#if tok.kind === "plain"}{tok.text}{:else}<span class={syntaxTokenColorClass(tok.kind)}>{tok.text}</span>{/if}{/each}</span>
          </div>
        {/if}
      {/each}
    </div>
  {:else}
    <div class="px-4 py-3 text-[0.75rem] text-[#767670]">No patch body available.</div>
  {/if}
</div>

<style>
  .zavod-diff-scroll {
    scrollbar-width: thin;
    scrollbar-color: rgba(240, 236, 224, 0.14) transparent;
  }
</style>
