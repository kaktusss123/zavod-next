<script lang="ts">
  import { renderMarkdown } from "../../lib/markdown.js";

  interface Props {
    content: string;
    class?: string;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
  }

  let { content, class: className = "", onOpenFileLink }: Props = $props();

  let html = $derived(renderMarkdown(content));

  function handleClick(event: MouseEvent): void {
    if (!onOpenFileLink) return;
    const target = event.target;
    if (!(target instanceof Element)) return;
    const anchor = target.closest<HTMLAnchorElement>("a[data-zavod-file-href]");
    if (!anchor) return;
    const fileHref = anchor.getAttribute("data-zavod-file-href");
    if (!fileHref) return;
    event.preventDefault();
    onOpenFileLink(fileHref, anchor);
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events -->
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  onclick={handleClick}
  class="markdown-body break-words [overflow-wrap:anywhere] font-[var(--font-sans)] text-[16px] leading-[1.64] {className || 'text-[#ecebe6]'}"
>
  {@html html}
</div>

<style>
  .markdown-body > :global(*:first-child) {
    margin-top: 0;
  }

  .markdown-body > :global(*:last-child) {
    margin-bottom: 0;
  }

  .markdown-body :global(p) {
    margin: 0 0 10px;
  }

  .markdown-body :global(h1),
  .markdown-body :global(h2),
  .markdown-body :global(h3),
  .markdown-body :global(h4),
  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    color: #ecebe6;
  }

  .markdown-body :global(h1) {
    margin: 20px 0 10px;
    font-size: 24px;
    line-height: 1.22;
    font-weight: 700;
    letter-spacing: -0.025em;
  }

  .markdown-body :global(h2),
  .markdown-body :global(h3) {
    margin: 20px 0 10px;
    font-size: 22px;
    line-height: 1.25;
    font-weight: 690;
    letter-spacing: -0.025em;
  }

  .markdown-body :global(h4) {
    margin: 20px 0 10px;
    font-size: 17px;
    line-height: 1.35;
    font-weight: 670;
    letter-spacing: -0.01em;
  }

  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    margin: 16px 0 8px;
    font-size: 15px;
    line-height: 1.4;
    font-weight: 650;
  }

  .markdown-body :global(strong) {
    font-weight: 800;
    color: #ecebe6;
  }

  .markdown-body :global(em) {
    font-style: italic;
  }

  .markdown-body :global(del) {
    color: var(--zavod-text-muted);
  }

  .markdown-body :global(a) {
    color: #53d19a;
    text-decoration: none;
    text-underline-offset: 3px;
    transition: color 120ms ease, text-decoration-color 120ms ease;
  }

  .markdown-body :global(a:hover) {
    color: #72e0b0;
    text-decoration: underline;
    text-decoration-color: color-mix(in srgb, #72e0b0 65%, transparent);
  }

  .markdown-body :global(:not(pre) > code) {
    font-family: var(--font-mono);
    font-size: 0.88em;
    padding: 1px 5px;
    border-radius: 4px;
    background-color: rgba(240, 236, 224, 0.065);
    border: 0;
    color: #dcdbd4;
    white-space: normal;
    overflow-wrap: anywhere;
  }

  .markdown-body :global(a[data-zavod-file-href]) {
    background-color: transparent;
    border: 0;
    padding: 0;
    border-radius: 0;
    font-family: inherit;
    font-size: inherit;
    color: #53d19a;
    text-decoration: underline;
    text-decoration-color: rgba(83, 209, 154, 0.48);
    text-underline-offset: 3px;
  }

  .markdown-body :global(a[data-zavod-file-href] > code) {
    background-color: transparent;
    border: 0;
    padding: 0;
    border-radius: 0;
    font-family: inherit;
    font-size: inherit;
    color: inherit;
  }

  .markdown-body :global(a[data-zavod-file-href]:hover),
  .markdown-body :global(a[data-zavod-file-href]:hover > code) {
    color: #72e0b0;
    text-decoration-color: rgba(114, 224, 176, 0.78);
  }

  .markdown-body :global(pre) {
    margin: 0 0 12px;
    padding: 10px 12px;
    max-width: 100%;
    overflow-x: auto;
    border-radius: 8px;
    background-color: var(--well, #080807);
    border: 1px solid rgba(240, 236, 224, 0.07);
    font-family: var(--font-mono);
    font-size: 13.5px;
    line-height: 1.55;
    color: #ecebe6;
  }

  .markdown-body :global(pre code) {
    padding: 0;
    border: 0;
    background: transparent;
    font-size: inherit;
    white-space: pre;
  }

  .markdown-body :global(ul) {
    list-style-type: disc;
    padding-left: 1.35rem;
    margin: 0 0 10px;
  }

  .markdown-body :global(ol) {
    list-style-type: decimal;
    padding-left: 1.35rem;
    margin: 0 0 10px;
  }

  .markdown-body :global(li) {
    margin: 0.2rem 0;
  }

  .markdown-body :global(li > ul),
  .markdown-body :global(li > ol) {
    margin: 0.2rem 0;
  }

  .markdown-body :global(input[type="checkbox"]) {
    margin-right: 0.4rem;
    accent-color: var(--zavod-accent);
    vertical-align: middle;
  }

  .markdown-body :global(blockquote) {
    margin: 0 0 12px;
    padding: 0.3rem 0.85rem;
    border-left: 2px solid var(--zavod-border-strong);
    color: var(--zavod-text-secondary);
    background-color: color-mix(in srgb, var(--zavod-bg-surface) 50%, transparent);
    border-radius: 0 6px 6px 0;
  }

  .markdown-body :global(blockquote > :first-child) {
    margin-top: 0;
  }

  .markdown-body :global(blockquote > :last-child) {
    margin-bottom: 0;
  }

  .markdown-body :global(hr) {
    margin: 14px 0;
    border: 0;
    border-top: 1px solid rgba(240, 236, 224, 0.07);
  }

  .markdown-body :global(table) {
    display: block;
    overflow-x: auto;
    max-width: 100%;
    border-collapse: collapse;
    margin: 0 0 12px;
    font-size: 14px;
    font-variant-numeric: tabular-nums;
    color: #ecebe6;
  }

  .markdown-body :global(th),
  .markdown-body :global(td) {
    border: 1px solid rgba(240, 236, 224, 0.07);
    padding: 8px 12px;
    text-align: left;
  }

  .markdown-body :global(th) {
    background-color: rgba(240, 236, 224, 0.04);
    font-size: 14px;
    font-weight: 650;
    color: #ecebe6;
  }
</style>
