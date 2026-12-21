<script lang="ts">
  import { onDestroy, tick, untrack } from "svelte";
  import { syncWaveAnimation } from "../../lib/waveSync.js";

  const SWAP_OUT_MS = 170;
  const SWAP_IN_MS = 340;
  const SWAP_IN_DELAY_MS = 70;
  const SWAP_EASE = "cubic-bezier(0.23, 1, 0.32, 1)";

  function prefersReducedMotion(): boolean {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  interface Props {
    text: string;
    sessionKey: string;
    generating?: boolean;
    inline?: boolean;
    multiline?: boolean;
    testId?: string;
    class?: string;
    textClass?: string;
  }

  let {
    text,
    sessionKey,
    generating = false,
    inline = false,
    multiline = false,
    testId,
    class: className = "",
    textClass = "",
  }: Props = $props();

  let incomingEl = $state<HTMLSpanElement | null>(null);
  let outgoingEl = $state<HTMLSpanElement | null>(null);
  let outgoingText = $state<string | null>(null);
  let lastSessionKey: string | null = null;
  let lastText: string | null = null;
  let swapGen = 0;
  let activeIncomingAnim: Animation | null = null;
  let activeOutgoingAnim: Animation | null = null;

  function cancelSwap(): void {
    swapGen += 1;
    if (activeIncomingAnim) {
      try {
        activeIncomingAnim.cancel();
      } catch {
        // Ignore already-finished animations.
      }
      activeIncomingAnim = null;
    }
    if (activeOutgoingAnim) {
      try {
        activeOutgoingAnim.cancel();
      } catch {
        // Ignore already-finished animations.
      }
      activeOutgoingAnim = null;
    }
    outgoingText = null;
  }

  onDestroy(() => {
    cancelSwap();
  });

  // Animate real title changes for the same session only (never on mount,
  // session switch, or identical text; skipped under reduced motion).
  $effect(() => {
    const nextKey = sessionKey;
    const nextText = text;
    if (lastSessionKey === null || lastSessionKey !== nextKey) {
      lastSessionKey = nextKey;
      lastText = nextText || null;
      untrack(() => cancelSwap());
      return;
    }
    if (!nextText) {
      lastText = null;
      untrack(() => cancelSwap());
      return;
    }
    if (lastText === null) {
      lastText = nextText;
      return;
    }
    if (lastText === nextText) {
      return;
    }
    const prevText = lastText;
    lastText = nextText;

    untrack(() => {
      cancelSwap();
      if (prefersReducedMotion() || typeof incomingEl?.animate !== "function") {
        return;
      }
      const gen = ++swapGen;
      outgoingText = prevText;
      void tick().then(() => {
        if (gen !== swapGen || !incomingEl) {
          return;
        }
        if (typeof incomingEl.animate !== "function") {
          outgoingText = null;
          return;
        }
        if (outgoingEl && typeof outgoingEl.animate === "function") {
          activeOutgoingAnim = outgoingEl.animate(
            [
              { opacity: 1, transform: "translateY(0)", filter: "blur(0px)" },
              { opacity: 0, transform: "translateY(-5px)", filter: "blur(2px)" },
            ],
            {
              duration: SWAP_OUT_MS,
              easing: SWAP_EASE,
              fill: "forwards",
            },
          );
        }
        activeIncomingAnim = incomingEl.animate(
          [
            {
              opacity: 0,
              transform: "translateY(6px)",
              filter: "blur(2px)",
              color: "#fffefa",
              offset: 0,
            },
            {
              opacity: 1,
              transform: "translateY(0)",
              filter: "blur(0px)",
              color: "#fffefa",
              offset: 0.62,
            },
            {
              opacity: 1,
              transform: "translateY(0)",
              filter: "blur(0px)",
              offset: 1,
            },
          ],
          {
            duration: SWAP_IN_MS,
            delay: SWAP_IN_DELAY_MS,
            easing: SWAP_EASE,
            fill: "backwards",
          },
        );
        const clearOutgoing = () => {
          if (gen === swapGen) {
            outgoingText = null;
            activeIncomingAnim = null;
            activeOutgoingAnim = null;
          }
        };
        if (activeIncomingAnim && "onfinish" in activeIncomingAnim) {
          activeIncomingAnim.onfinish = clearOutgoing;
          activeIncomingAnim.oncancel = clearOutgoing;
        } else {
          clearOutgoing();
        }
      });
    });
  });
</script>

<span
  use:syncWaveAnimation={{
    active: generating,
    animationName: "zavod-title-sweep",
    count: 1,
  }}
  data-testid={testId}
  data-multiline={multiline ? "true" : "false"}
  data-title-generating={generating ? "true" : "false"}
  data-title-swapping={outgoingText !== null ? "true" : "false"}
  aria-busy={generating ? "true" : undefined}
  class="zavod-animated-title {inline ? 'is-inline' : 'is-block'} {className}"
>
  {#if outgoingText !== null}
    <span
      bind:this={outgoingEl}
      aria-hidden="true"
      class="zavod-animated-title-layer is-outgoing {multiline ? 'is-multiline' : 'is-single'} {textClass}"
    >
      {outgoingText}
    </span>
  {/if}
  <span
    bind:this={incomingEl}
    class="zavod-animated-title-layer is-current {multiline ? 'is-multiline' : 'is-single'} {generating ? 'zavod-title-generating' : ''} {textClass}"
  >
    {text}
  </span>
</span>

<style>
  .zavod-animated-title {
    position: relative;
    min-width: 0;
    max-width: 100%;
    align-items: start;
    padding-block: 2px;
    margin-block: -2px;
  }

  .zavod-animated-title.is-inline {
    display: inline-grid;
    grid-template-columns: minmax(0, 1fr);
    overflow-x: hidden;
  }

  .zavod-animated-title.is-block {
    display: grid;
    width: 100%;
    grid-template-columns: minmax(0, 1fr);
  }

  .zavod-animated-title-layer {
    grid-area: 1 / 1;
    min-width: 0;
    overflow: hidden;
  }

  .zavod-animated-title-layer.is-single {
    display: block;
    white-space: nowrap;
    text-overflow: ellipsis;
  }

  .zavod-animated-title-layer.is-multiline {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .zavod-animated-title-layer.is-outgoing {
    pointer-events: none;
  }
</style>
