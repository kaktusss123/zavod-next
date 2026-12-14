<script lang="ts">
  import Link2 from "lucide-svelte/icons/link-2";
  import { getContext } from "svelte";
  import { changeRequestEditor, changeRequestUrl, type ChangeRequestEditor } from "../../lib/crq.js";
  import Tooltip from "../ui/Tooltip.svelte";

  let { text, markdown = false }: { text: string; markdown?: boolean } = $props();
  const editor = getContext<ChangeRequestEditor | undefined>(changeRequestEditor);
  const label = "Связать PR или MR из сообщения с сессией";
  let container = $state<HTMLElement>();
  let urls = $state.raw<string[]>([]);

  $effect(() => {
    if (!container || !editor) return;
    // Assistant messages use the links that survived Markdown sanitization.
    // User messages render as plain text, so only extract literal web URLs there.
    void text;
    const candidates = markdown
      ? Array.from(
          container.closest("[data-message-id]")?.querySelectorAll<HTMLAnchorElement>('.markdown-body a[target="_blank"]') ?? [],
          (a) => a.href,
        )
      : (text.match(/https?:\/\/[^\s<>"'`\])]+/gi) ?? []).map((url) => url.replace(/[.,:;!?]+$/, ""));
    urls = [...new Set(candidates.map(changeRequestUrl).filter((url) => url !== null))];
  });
</script>

{#if editor && (text.includes("/pull/") || text.includes("/merge_requests/"))}
  <span bind:this={container} class="contents">
    {#if urls.length}
      <Tooltip text={label} detail={editor.disabledReason ?? undefined} placement="top">
        <button
          type="button"
          data-testid="message-crq-link-btn"
          aria-label={label}
          disabled={!!editor.disabledReason}
          onclick={(e) => editor.open({ trigger: e.currentTarget, urls })}
          class="inline-flex size-6 cursor-pointer items-center justify-center rounded-md text-text-muted hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-accent active:bg-bg-active disabled:cursor-not-allowed disabled:opacity-45 pointer-coarse:size-11"
        >
          <Link2 size={14} />
        </button>
      </Tooltip>
    {/if}
  </span>
{/if}
