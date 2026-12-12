<script lang="ts">
  import { getContext } from "svelte";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type { Visualization } from "../../lib/markdown.js";
  import {
    visualizationDocument,
    visualizationReader,
    type VisualizationReader,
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
  const path = $derived(page.path);
  const deferred = $derived(page.deferred);
  let attempt = $state(0);
  let restart = $state(0);
  let height = $state(240);
  let frame = $state<HTMLIFrameElement>();
  let panel = $state<HTMLDialogElement>();
  let expanded = $state(false);
  let toggleButton = $state<HTMLButtonElement>();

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
    if (event.origin !== "null" || !frame?.contentWindow || event.source !== frame.contentWindow) return;
    if (event.data?.type === "zavod-viz-height" && Number.isFinite(event.data.height) && !expanded) {
      height = Math.max(64, Math.min(1200, Math.ceil(event.data.height)));
    }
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

<svelte:window onmessage={onMessage} />

<div class="visualization" style:--frame-height={height + "px"} class:expanded>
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
        {#key restart}
          <iframe
            bind:this={frame}
            title={page.title}
            sandbox="allow-scripts"
            referrerpolicy="no-referrer"
            loading="lazy"
            srcdoc={source}
          ></iframe>
        {/key}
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
    height: calc(var(--frame-height) + 2.5rem);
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
  iframe {
    display: block;
    width: 100%;
    height: var(--frame-height);
    border: none;
  }
  dialog:modal iframe {
    flex: 1;
    min-height: 0;
  }
  button {
    display: grid;
    place-items: center;
    flex: none;
    width: 2.5rem;
    height: 2.5rem;
    border-radius: 0.375rem;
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
