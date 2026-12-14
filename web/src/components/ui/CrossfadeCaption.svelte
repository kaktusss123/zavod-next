<script lang="ts">
  import { onDestroy, tick, untrack, type Snippet } from "svelte";

  const CAPTION_FADE_MS = 320;

  function prefersReducedMotion(): boolean {
    if (typeof window === "undefined" || typeof window.matchMedia !== "function") {
      return false;
    }
    return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  }

  interface Props {
    text: string;
    inline?: boolean;
    testId?: string;
    dataToolId?: string;
    class?: string;
    renderText?: Snippet<[string]>;
  }

  let {
    text,
    inline = false,
    testId,
    dataToolId,
    class: className = "",
    renderText,
  }: Props = $props();

  let incomingEl = $state<HTMLSpanElement | null>(null);
  let outgoingEl = $state<HTMLSpanElement | null>(null);
  let outgoingText = $state<string | null>(null);
  let lastAnimatedText: string | null = null;
  let fadeGen = 0;
  let activeIncomingAnim: Animation | null = null;
  let activeOutgoingAnim: Animation | null = null;

  function cancelFade(): void {
    fadeGen += 1;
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
    cancelFade();
  });

  // 320ms WAAPI cross-fade on real displayed text changes only
  // (never on initial mount or identical text; skipped under reduced motion).
  $effect(() => {
    const nextText = text;
    if (!nextText) {
      untrack(() => {
        lastAnimatedText = null;
        cancelFade();
      });
      return;
    }
    if (lastAnimatedText === null) {
      lastAnimatedText = nextText;
      return;
    }
    if (lastAnimatedText === nextText) {
      return;
    }
    const prevText = lastAnimatedText;
    lastAnimatedText = nextText;

    untrack(() => {
      cancelFade();
      if (prefersReducedMotion() || typeof incomingEl?.animate !== "function") {
        return;
      }
      const gen = ++fadeGen;
      outgoingText = prevText;
      void tick().then(() => {
        if (gen !== fadeGen || !incomingEl) {
          return;
        }
        if (typeof incomingEl.animate !== "function") {
          outgoingText = null;
          return;
        }
        activeIncomingAnim = incomingEl.animate(
          [
            { opacity: 0, offset: 0 },
            { opacity: 0, offset: 0.26 },
            { opacity: 1, offset: 1 },
          ],
          { duration: CAPTION_FADE_MS, easing: "linear" },
        );
        if (outgoingEl && typeof outgoingEl.animate === "function") {
          activeOutgoingAnim = outgoingEl.animate(
            [
              { opacity: 1, offset: 0 },
              { opacity: 0, offset: 0.52 },
              { opacity: 0, offset: 1 },
            ],
            { duration: CAPTION_FADE_MS, easing: "linear", fill: "forwards" },
          );
        }
        const clearOutgoing = () => {
          if (gen === fadeGen) {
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
  data-testid={testId}
  data-tool-id={dataToolId}
  class="relative min-w-0 {inline ? 'inline-grid' : 'grid w-full grid-cols-1'} {className}"
>
  {#if outgoingText !== null}
    <span
      bind:this={outgoingEl}
      aria-hidden="true"
      class="col-start-1 row-start-1 min-w-0 truncate pointer-events-none"
    >
      {#if renderText}
        {@render renderText(outgoingText)}
      {:else}
        {outgoingText}
      {/if}
    </span>
  {/if}
  <span
    bind:this={incomingEl}
    class="col-start-1 row-start-1 min-w-0 truncate"
  >
    {#if renderText}
      {@render renderText(text)}
    {:else}
      {text}
    {/if}
  </span>
</span>
