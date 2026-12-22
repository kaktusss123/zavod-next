<script lang="ts">
  import { getContext } from "svelte";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { Visualization } from "../../lib/markdown.js";
  import {
    feedDisplayPrefsContext,
    visualizationDocument,
    visualizationReader,
    visualizationThemeVars,
    visualizationToggle,
    type FeedDisplayPrefsReader,
    type VisualizationReader,
    type VisualizationToggle,
  } from "../../lib/visualization.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  interface Props {
    nodeId: string;
    sessionId: string;
    page: Visualization;
  }

  let { nodeId, sessionId, page }: Props = $props();
  const read = getContext<VisualizationReader>(visualizationReader);
  const onToggleHeight = getContext<VisualizationToggle | undefined>(visualizationToggle);
  const feedDisplayPrefs = getContext<FeedDisplayPrefsReader | undefined>(
    feedDisplayPrefsContext,
  );
  const viewportId = $props.id();
  const path = $derived(page.path);
  const vizMode = $derived(feedDisplayPrefs?.getVisualizationMode() ?? "auto");
  const deferred = $derived(
    vizMode === "collapsed" ? true : vizMode === "expanded" ? false : page.deferred,
  );
  let attempt = $state(0);
  let restart = $state(0);
  let height = $state(240);
  let windowHeight = $state(0);
  let manualUnfolded = $state<boolean | null>(null);
  const unfolded = $derived(manualUnfolded ?? (vizMode === "expanded"));
  let viewport = $state<HTMLDivElement>();
  const foldThreshold = 2048;
  const controlHeight = 56;
  const fadeHeight = 120;
  const previewHeight = $derived(Math.min(560, Math.max(320, Math.round(windowHeight / 2))));
  const foldable = $derived(height > foldThreshold);
  const folded = $derived(foldable && !unfolded);
  const visibleHeight = $derived(folded ? previewHeight : height + (foldable ? controlHeight : 0));
  let frame = $state<HTMLIFrameElement>();
  let panel = $state<HTMLDialogElement>();
  let expanded = $state(false);
  let toggleButton = $state<HTMLButtonElement>();
  let lastSyncedTheme = "";

  function syncTheme(force = false) {
    const target = frame?.contentWindow;
    if (!target) return;
    const vars = visualizationThemeVars();
    const signature = JSON.stringify(vars);
    if (!force && signature === lastSyncedTheme) return;
    lastSyncedTheme = signature;
    target.postMessage({ type: "zavod-viz-theme", vars }, "*");
  }

  $effect(() => {
    if (!frame || typeof document === "undefined") return;
    lastSyncedTheme = "";
    const observer = new MutationObserver(() => syncTheme());
    observer.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["style", "class"],
    });
    const onResize = () => syncTheme();
    window.addEventListener("resize", onResize);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", onResize);
    };
  });

  async function load(node: string, session: string, expected: string) {
    const file = await read(node, session, expected);
    if (
      file.path !== expected ||
      file.binary ||
      file.truncated ||
      !file.content?.trim() ||
      file.sizeBytes > 1024 * 1024
    ) {
      throw new Error("Incomplete visualization");
    }
    return visualizationDocument(file.content);
  }

  const content = $derived(attempt === 0 && deferred ? null : load(nodeId, sessionId, path));

  function onMessage(event: MessageEvent) {
    if (expanded || event.origin !== "null" || !frame?.contentWindow || event.source !== frame.contentWindow) return;
    const { type, height: next, bottom } = event.data ?? {};
    if (type === "zavod-viz-height" && Number.isFinite(next) && next >= 0) {
      // Bound pathological reports from sandboxed scripts independently of the preview.
      height = Math.max(64, Math.min(100_000, Math.ceil(next)));
    } else if (type === "zavod-viz-focus" && folded && document.activeElement === frame &&
      Number.isFinite(bottom) && bottom > previewHeight - fadeHeight && bottom <= height) {
      toggleHeight(bottom);
    }
  }

  function toggleHeight(focusBottom?: number) {
    const next = !unfolded;
    manualUnfolded = next;
    if (viewport) onToggleHeight?.(viewport, next, focusBottom);
  }

  // Changing a dialog's mode keeps its iframe mounted, including edited fields.
  function toggle() {
    if (!panel) return;
    panel.close();
    if (expanded) {
      panel.open = true;
    } else {
      panel.showModal();
    }
    expanded = !expanded;
    restoreFocusWithoutTooltip(toggleButton);
  }
</script>

<svelte:window bind:innerHeight={windowHeight} onmessage={onMessage} />

<div
  class="visualization"
  style:--frame-height={height + "px"}
  style:--visible-height={visibleHeight + "px"}
  style:--fade-height={fadeHeight + "px"}
  class:expanded
>
  {#if content === null}
    <Button variant="ghost" class="min-h-10 max-w-full" onclick={() => attempt++}>
      <span class="truncate">Показать {page.title}</span>
    </Button>
  {:else}
    {#await content}
      <div role="status" class="py-3 text-xs text-text-muted">Загружаем визуализацию…</div>
    {:then source}
      {@const label = expanded ? "Свернуть" : "Развернуть"}
      <dialog
        open
        bind:this={panel}
        aria-modal={expanded}
        aria-label={page.title}
        class:wide={page.wide}
        oncancel={(event) => {
          event.preventDefault();
          toggle();
        }}
      >
        <div class="flex h-10 items-center text-text-muted">
          <span class="mr-auto truncate text-xs">{page.title}</span>
          <Tooltip text="Запустить заново" portalTarget={panel}>
            <button
              type="button"
              aria-label="Запустить заново"
              onclick={() => restart++}
            ><Icon name="rotate-ccw" /></button>
          </Tooltip>
          <Tooltip text={label} portalTarget={panel}>
            <button
              type="button"
              bind:this={toggleButton}
              aria-label={label}
              aria-expanded={expanded}
              onclick={toggle}
            ><Icon name={expanded ? "minimize-2" : "maximize-2"} /></button>
          </Tooltip>
        </div>
        <div
          class="viewport"
          class:foldable
          class:folded
          bind:this={viewport}
        >
          {#key restart}
            <iframe
              id={viewportId}
              bind:this={frame}
              title={page.title}
              sandbox="allow-scripts"
              referrerpolicy="no-referrer"
              loading="lazy"
              srcdoc={source}
              onload={() => syncTheme(true)}
            ></iframe>
          {/key}
          {#if foldable && !expanded}
            <button
              type="button"
              class="disclosure"
              aria-controls={viewportId}
              aria-expanded={unfolded}
              onclick={() => toggleHeight()}
            >
              {unfolded ? "Свернуть" : "Показать полностью"}
              <Icon name="chevron-down" rotate={unfolded ? 180 : 0} />
            </button>
          {/if}
        </div>
      </dialog>
    {:catch}
      <div role="status" class="flex min-h-10 items-center gap-2 text-xs text-text-muted">
        <Icon name="triangle-alert" />
        Не удалось открыть визуализацию
        <Button variant="ghost" class="min-h-10" onclick={() => attempt++}>Повторить</Button>
      </div>
    {/await}
  {/if}
</div>

<style>
  .visualization {
    margin-block: 0.75rem;
  }
  .expanded {
    height: calc(var(--visible-height) + 2.5rem);
  }
  dialog {
    position: static;
    width: 100%;
    max-width: none;
    max-height: none;
    color: inherit;
    background: transparent;
    padding: 0;
    margin: 0;
    border: 0;
  }
  dialog:modal {
    position: fixed;
    inset: 0;
    margin: auto;
    width: min(100%, 64rem);
    height: 100dvh;
    padding: env(safe-area-inset-top) 1rem env(safe-area-inset-bottom);
    background: var(--zavod-bg-canvas);
    display: flex;
    flex-direction: column;
  }
  dialog.wide:modal {
    width: 100%;
  }
  dialog::backdrop {
    background: var(--zavod-bg-scrim);
  }
  /* Clip the full-size document here, so wheel and touch scroll the conversation. */
  .viewport {
    position: relative;
    height: var(--visible-height);
    overflow: clip;
  }
  .foldable {
    transition: height var(--zavod-panel-duration) var(--zavod-panel-ease);
  }
  .foldable::after {
    content: "";
    position: absolute;
    inset: auto 0 0;
    height: var(--fade-height);
    background: linear-gradient(transparent, var(--zavod-bg-canvas) 85%);
    opacity: 0;
    pointer-events: none;
    transition: opacity var(--zavod-panel-duration) ease;
  }
  .folded::after {
    opacity: 1;
    pointer-events: auto;
  }
  button.disclosure {
    overflow-anchor: none;
    position: absolute;
    z-index: 1;
    bottom: 4px;
    left: 50%;
    transform: translateX(-50%);
    display: flex;
    align-items: center;
    gap: 0.375rem;
    width: max-content;
    height: 44px;
    padding-inline: 1rem 0.75rem;
    border: 1px solid var(--zavod-border-default);
    border-radius: 9999px;
    font-size: 0.8125rem;
    font-weight: 500;
    color: var(--zavod-text-secondary);
    background: var(--zavod-bg-surface);
  }
  button.disclosure:is(:hover, :focus-visible) {
    background: var(--zavod-bg-elevated);
    border-color: var(--zavod-border-strong);
  }
  button.disclosure:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 2px;
  }
  dialog:modal .viewport {
    flex: 1;
    min-height: 0;
    transition: none;
  }
  dialog:modal .viewport::after {
    display: none;
  }
  iframe {
    display: block;
    width: 100%;
    height: var(--frame-height);
    border: none;
  }
  dialog:modal iframe {
    height: 100%;
  }
  button {
    display: grid;
    place-items: center;
    flex: none;
    width: 2.5rem;
    height: 2.5rem;
    border-radius: var(--zavod-radius-sm);
    cursor: pointer;
  }
  button:is(:hover, :focus-visible) {
    color: var(--zavod-text-primary);
    background: var(--zavod-bg-hover);
  }
  button:active {
    background: var(--zavod-bg-active);
  }
</style>
