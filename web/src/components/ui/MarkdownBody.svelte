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
  class="markdown-body break-words text-[16px] leading-[1.64] text-text-primary {className}"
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
    margin: 0.5rem 0;
  }

  .markdown-body :global(h1),
  .markdown-body :global(h2),
  .markdown-body :global(h3),
  .markdown-body :global(h4),
  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    margin: 1rem 0 0.4rem;
    font-weight: 600;
    line-height: 1.35;
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(h1) {
    font-size: 1.15rem;
    padding-bottom: 0.25rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
  }

  .markdown-body :global(h2) {
    font-size: 1.05rem;
    padding-bottom: 0.2rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
  }

  .markdown-body :global(h3) {
    font-size: 0.95rem;
  }

  .markdown-body :global(h4),
  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    font-size: 0.875rem;
    color: var(--zavod-text-secondary);
  }

  .markdown-body :global(strong) {
    font-weight: 600;
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(em) {
    font-style: italic;
  }

  .markdown-body :global(del) {
    color: var(--zavod-text-muted);
  }

  .markdown-body :global(a) {
    color: var(--zavod-accent);
    text-decoration: underline;
    text-underline-offset: 2px;
    text-decoration-color: color-mix(in srgb, var(--zavod-accent) 45%, transparent);
  }

  .markdown-body :global(a:hover) {
    text-decoration-color: var(--zavod-accent);
  }

  .markdown-body :global(:not(pre) > code) {
    font-family: var(--font-mono);
    font-size: 0.85em;
    padding: 0.1rem 0.35rem;
    border-radius: 0.25rem;
    background-color: var(--zavod-bg-code);
    border: 1px solid var(--zavod-border-subtle);
    color: var(--zavod-text-primary);
    overflow-wrap: anywhere;
  }

  .markdown-body :global(pre) {
    margin: 0.65rem 0;
    padding: 10px 12px;
    overflow-x: auto;
    border-radius: 0.5rem;
    background-color: var(--zavod-bg-code);
    border: 1px solid var(--zavod-border-subtle);
    font-family: var(--font-mono);
    font-size: 12px;
    line-height: 1.55;
    color: var(--zavod-text-primary);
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
    margin: 0.5rem 0;
  }

  .markdown-body :global(ol) {
    list-style-type: decimal;
    padding-left: 1.35rem;
    margin: 0.5rem 0;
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
    margin: 0.65rem 0;
    padding: 0.3rem 0.85rem;
    border-left: 2px solid var(--zavod-border-strong);
    color: var(--zavod-text-secondary);
    background-color: color-mix(in srgb, var(--zavod-bg-surface) 50%, transparent);
    border-radius: 0 0.375rem 0.375rem 0;
  }

  .markdown-body :global(blockquote > :first-child) {
    margin-top: 0;
  }

  .markdown-body :global(blockquote > :last-child) {
    margin-bottom: 0;
  }

  .markdown-body :global(hr) {
    margin: 0.85rem 0;
    border: 0;
    border-top: 1px solid var(--zavod-border-subtle);
  }

  .markdown-body :global(table) {
    display: block;
    overflow-x: auto;
    max-width: 100%;
    border-collapse: collapse;
    margin: 0.65rem 0;
    font-size: 12px;
  }

  .markdown-body :global(th),
  .markdown-body :global(td) {
    border: 1px solid var(--zavod-border-subtle);
    padding: 0.375rem 0.625rem;
    text-align: left;
  }

  .markdown-body :global(th) {
    background-color: var(--zavod-bg-surface);
    font-weight: 600;
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(tbody tr:nth-child(even)) {
    background-color: color-mix(in srgb, var(--zavod-bg-surface) 35%, transparent);
  }
</style>
