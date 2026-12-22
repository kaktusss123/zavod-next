<script lang="ts">
  import ChevronDown from "lucide-svelte/icons/chevron-down";
  import ChevronUp from "lucide-svelte/icons/chevron-up";
  import {
    computeMarkPercent,
    computeMaxVisibleMarks,
    computeMinimapScale,
    MINIMAP_PITCH_PX,
    resolveMinimapMode,
    resolveMinimapWidthPx,
    resolvePointerMarkIndex,
    sliceVisibleMinimapWindow,
    type MinimapMark,
  } from "../../lib/minimap.js";

  interface Props {
    marks: readonly MinimapMark[];
    inViewTurnIds: ReadonlySet<string>;
    gutterWidth: number;
    availableHeight: number;
    onJump: (mark: MinimapMark) => void;
    onWheelForward?: (event: WheelEvent) => void;
  }

  let {
    marks,
    inViewTurnIds,
    gutterWidth,
    availableHeight,
    onJump,
    onWheelForward,
  }: Props = $props();

  let stripEl = $state<HTMLDivElement | null>(null);
  let hoveredIndex = $state<number | null>(null);
  const uid = $props.id();

  const mode = $derived(resolveMinimapMode(gutterWidth));
  const mapWidthPx = $derived(resolveMinimapWidthPx(gutterWidth));

  // Resolve the current in-view mark index in the full marks list (first visible mark,
  // or last mark if nothing is currently matched).
  const currentFullIndex = $derived.by<number | null>(() => {
    if (marks.length === 0) return null;
    for (let i = 0; i < marks.length; i += 1) {
      if (inViewTurnIds.has(marks[i]!.turnId)) return i;
    }
    return marks.length - 1;
  });

  const maxVisible = $derived(computeMaxVisibleMarks(availableHeight));
  const windowData = $derived(
    sliceVisibleMinimapWindow(marks, currentFullIndex, maxVisible),
  );
  const visibleMarks = $derived(windowData.visible);
  const spanPx = $derived(Math.max(0, visibleMarks.length - 1) * MINIMAP_PITCH_PX);

  const activeVisibleIndex = $derived(
    hoveredIndex !== null && hoveredIndex >= 0 && hoveredIndex < visibleMarks.length
      ? hoveredIndex
      : null,
  );
  const activeMark = $derived(
    activeVisibleIndex !== null ? (visibleMarks[activeVisibleIndex] ?? null) : null,
  );
  const previewId = $derived(`${uid}-mm-preview-${activeVisibleIndex ?? "x"}`);
  const previewTopPct = $derived(
    activeVisibleIndex === null
      ? "0%"
      : `${computeMarkPercent(activeVisibleIndex, visibleMarks.length)}%`,
  );
  const previewTranslateY = $derived.by(() => {
    const idx = activeVisibleIndex;
    const len = visibleMarks.length;
    if (idx === null || len <= 1) return "-50%";
    if (idx === 0) return "0%";
    if (idx === len - 1) return "-100%";
    return "-50%";
  });

  function handleMouseMove(event: MouseEvent): void {
    const el = stripEl;
    if (!el || visibleMarks.length === 0) return;
    const rect = el.getBoundingClientRect();
    hoveredIndex = resolvePointerMarkIndex({
      count: visibleMarks.length,
      railTop: rect.top,
      railHeight: rect.height,
      pointerY: event.clientY,
    });
  }

  function handleMouseLeave(): void {
    hoveredIndex = null;
  }

  function handleMarkClick(mark: MinimapMark, event: MouseEvent): void {
    onJump(mark);
    if (event.detail > 0 && event.currentTarget instanceof HTMLElement) {
      event.currentTarget.blur();
    }
  }

  function handleStep(delta: -1 | 1): void {
    if (currentFullIndex === null) return;
    const target = marks[currentFullIndex + delta];
    if (target) {
      onJump(target);
    }
  }

  function handleKeydown(event: KeyboardEvent): void {
    const buttons = Array.from(
      stripEl?.querySelectorAll<HTMLButtonElement>(".mm-mark") ?? [],
    );
    if (buttons.length === 0) return;
    if (event.key === "Home" || event.key === "End") {
      event.preventDefault();
      (event.key === "Home" ? buttons[0] : buttons[buttons.length - 1])?.focus();
      return;
    }
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
    const idx = buttons.indexOf(document.activeElement as HTMLButtonElement);
    if (idx === -1) return;
    event.preventDefault();
    const nextIdx =
      event.key === "ArrowDown"
        ? Math.min(idx + 1, buttons.length - 1)
        : Math.max(idx - 1, 0);
    buttons[nextIdx]?.focus();
  }

  function formatMarkAriaLabel(mark: MinimapMark): string {
    return mark.answer
      ? `Перейти к сообщению: ${mark.question} — ответ: ${mark.answer}`
      : `Перейти к сообщению: ${mark.question}`;
  }
</script>

{#if marks.length > 0 && mode !== "hidden"}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <nav
    class="feed-minimap"
    data-minimap="true"
    data-testid="feed-minimap"
    data-mode={mode}
    aria-label="Карта разговора — {marks.length} сообщений"
    style="--map-width: {mapWidthPx}px; --pitch: {MINIMAP_PITCH_PX}px; --span: {spanPx}px;"
    onkeydown={handleKeydown}
    onwheel={(e) => onWheelForward?.(e)}
  >
    {#if currentFullIndex !== null && currentFullIndex > 0}
      <button
        type="button"
        class="mm-step mm-step-prev"
        data-mm-nav="prev"
        data-testid="minimap-prev"
        aria-label="Предыдущее сообщение"
        onclick={() => handleStep(-1)}
      >
        <ChevronUp size={16} strokeWidth={1.75} aria-hidden="true" />
      </button>
    {/if}

    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      bind:this={stripEl}
      class="mm-strip"
      onmousemove={handleMouseMove}
      onmouseleave={handleMouseLeave}
    >
      {#if windowData.before > 0}
        <span
          class="mm-clip"
          data-mm-clip="before"
          aria-label="Ещё {windowData.before} ранних сообщений выше"
        >…</span>
      {/if}

      <span class="mm-line" aria-hidden="true"></span>

      {#each visibleMarks as mark, index (mark.turnId)}
        {@const inView = inViewTurnIds.has(mark.turnId)}
        {@const isActive = activeVisibleIndex === index}
        {@const scale = computeMinimapScale(
          activeVisibleIndex === null ? null : Math.abs(index - activeVisibleIndex),
        )}
        <button
          type="button"
          class="mm-mark"
          data-testid="minimap-mark"
          data-entry-id={mark.turnId}
          data-in-view={inView ? "true" : undefined}
          data-active={isActive ? "true" : undefined}
          style="top: {computeMarkPercent(index, visibleMarks.length)}%; --mm-scale: {scale};"
          aria-describedby={isActive ? previewId : undefined}
          aria-label={formatMarkAriaLabel(mark)}
          onfocus={() => (hoveredIndex = index)}
          onblur={() => {
            if (hoveredIndex === index) hoveredIndex = null;
          }}
          onclick={(e) => handleMarkClick(mark, e)}
        ></button>
      {/each}

      {#if windowData.after > 0}
        <span
          class="mm-clip"
          data-mm-clip="after"
          aria-label="Ещё {windowData.after} поздних сообщений ниже"
        >…</span>
      {/if}

      {#if activeMark}
        <div
          id={previewId}
          class="mm-preview"
          data-mm-preview="true"
          data-testid="minimap-preview"
          role="tooltip"
          style="top: {previewTopPct}; transform: translateY({previewTranslateY});"
        >
          <p class="mm-preview-q">{activeMark.question}</p>
          {#if activeMark.answer}
            <p class="mm-preview-a">{activeMark.answer}</p>
          {/if}
        </div>
      {/if}
    </div>

    {#if currentFullIndex !== null && currentFullIndex < marks.length - 1}
      <button
        type="button"
        class="mm-step mm-step-next"
        data-mm-nav="next"
        data-testid="minimap-next"
        aria-label="Следующее сообщение"
        onclick={() => handleStep(1)}
      >
        <ChevronDown size={16} strokeWidth={1.75} aria-hidden="true" />
      </button>
    {/if}
  </nav>
{/if}

<style>
  .feed-minimap {
    position: absolute;
    left: 0;
    top: 50%;
    transform: translateY(-50%);
    z-index: 5;
    width: var(--map-width, 36px);
    padding-block: calc(var(--pitch, 8px) / 2);
    display: flex;
    flex-direction: column;
    align-items: center;
    pointer-events: none;
    user-select: none;
    -webkit-user-select: none;
    transition: opacity 150ms;
  }

  .feed-minimap[data-mode="reveal"] {
    opacity: 0;
  }

  .feed-minimap[data-mode="reveal"]:hover,
  .feed-minimap[data-mode="reveal"]:focus-within {
    opacity: 1;
  }

  .mm-strip {
    position: relative;
    flex: none;
    width: 100%;
    height: var(--span, 0px);
    pointer-events: auto;
  }

  .mm-line {
    position: absolute;
    top: 0;
    bottom: 0;
    left: 1rem;
    width: 1px;
    background: var(--zavod-border-subtle);
    pointer-events: none;
  }

  .mm-mark {
    position: absolute;
    left: 0;
    width: 100%;
    height: var(--pitch, 8px);
    transform: translateY(-50%);
    background: transparent;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    padding: 0;
    cursor: pointer;
    pointer-events: auto;
    display: flex;
    align-items: center;
    justify-content: flex-start;
    box-shadow: none;
  }

  .mm-mark::before {
    content: "";
    margin-left: 0.5rem;
    width: 1.5rem;
    height: 2px;
    border-radius: 2px;
    background: var(--zavod-text-faint);
    transform-origin: left;
    transform: scaleX(var(--mm-scale, 0.333));
    transition: transform 130ms ease-out, background 120ms ease;
  }

  .mm-mark[data-in-view="true"]::before {
    background: var(--zavod-text-secondary);
  }

  .mm-mark:is(:hover, :focus-visible, [data-active="true"])::before {
    background: var(--zavod-text-primary);
  }

  .mm-mark:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .mm-mark:first-of-type::after,
  .mm-mark:last-of-type::after {
    content: "";
    position: absolute;
    inset: 0;
  }

  .mm-mark:first-of-type::after {
    top: -2px;
  }

  .mm-mark:last-of-type::after {
    bottom: -2px;
  }

  .mm-clip {
    position: absolute;
    left: 0.625rem;
    min-width: 0;
    color: var(--zavod-text-muted);
    font-size: 0.5625rem;
    line-height: 0.5rem;
    pointer-events: none;
  }

  .mm-clip[data-mm-clip="before"] {
    top: 0;
    transform: translateY(-100%);
  }

  .mm-clip[data-mm-clip="after"] {
    bottom: 0;
    transform: translateY(100%);
  }

  .mm-step {
    position: absolute;
    left: 0;
    width: 100%;
    height: 1.75rem;
    box-sizing: border-box;
    padding: 0;
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    color: var(--zavod-text-secondary);
    opacity: 0;
    cursor: pointer;
    pointer-events: auto;
    display: flex;
    justify-content: center;
    align-items: center;
    transition: opacity 120ms, color 120ms;
  }

  .mm-step-prev {
    bottom: calc(100% + 2px);
    padding-top: 0.875rem;
  }

  .mm-step-next {
    top: calc(100% + 2px);
    padding-bottom: 0.875rem;
  }

  .feed-minimap:hover .mm-step,
  .feed-minimap:focus-within .mm-step {
    opacity: 1;
  }

  .mm-step:is(:hover, :active, :focus) {
    background: transparent;
    box-shadow: none;
  }

  .mm-step:hover {
    color: var(--zavod-text-primary);
    opacity: 1;
  }

  .mm-step:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: -2px;
  }

  .mm-preview {
    position: absolute;
    left: calc(100% + 0.625rem);
    z-index: 10;
    width: 20rem;
    min-width: 0;
    max-width: min(20rem, calc(100vw - 120px));
    padding: 0.5625rem 0.6875rem;
    border: 1px solid var(--zavod-border-default);
    border-radius: var(--zavod-radius-md);
    background: var(--zavod-bg-surface);
    text-align: left;
    pointer-events: none;
    box-shadow: var(--zavod-shadow-popover);
  }

  .mm-preview-q {
    margin: 0;
    color: var(--zavod-text-primary);
    font-size: 0.78125rem;
    line-height: 1.35;
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .mm-preview-a {
    margin: 0.25rem 0 0;
    color: var(--zavod-text-secondary);
    font-size: 0.71875rem;
    line-height: 1.45;
    display: -webkit-box;
    -webkit-line-clamp: 3;
    line-clamp: 3;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  @media (pointer: coarse) {
    .feed-minimap[data-mode="reveal"],
    .mm-step {
      opacity: 1;
    }
    .mm-mark::before {
      height: 3px;
    }
  }

  @media (prefers-reduced-motion: reduce) {
    .feed-minimap,
    .mm-mark::before,
    .mm-step {
      transition: none;
    }
  }
</style>
