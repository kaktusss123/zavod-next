<script lang="ts">
  import { renderMarkdown, type MarkdownSource } from "../../lib/markdown.js";

  interface Props {
    content: MarkdownSource;
    streaming?: boolean;
    class?: string;
    onOpenFileLink?: (href: string, triggerEl: HTMLElement | null) => void;
  }

  let { content, streaming = false, class: className = "", onOpenFileLink }: Props = $props();

  // A new projection replaces message objects even when their text is unchanged.
  const source = $derived(content);
  const isStreaming = $derived(streaming);
  const html = $derived(renderMarkdown(source, isStreaming));

  function handleClick(event: MouseEvent): void {
    const target = event.target;
    if (!(target instanceof Element)) return;

    const copyBtn = target.closest<HTMLButtonElement>("button[data-zavod-code-copy]");
    if (copyBtn) {
      const block = copyBtn.closest(".zavod-code-block");
      const codeEl = block?.querySelector("pre code");
      const text = codeEl?.textContent ?? "";
      if (text && typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
        void navigator.clipboard
          .writeText(text)
          .then(() => {
            copyBtn.textContent = "Copied";
            window.setTimeout(() => {
              if (copyBtn.isConnected) copyBtn.textContent = "Copy";
            }, 1500);
          })
          .catch(() => {});
      }
      return;
    }

    const anchor = target.closest<HTMLAnchorElement>("a[data-zavod-file-href]");
    if (!anchor) return;
    event.preventDefault();
    const fileHref = anchor.getAttribute("data-zavod-file-href");
    if (!fileHref || !onOpenFileLink) return;
    onOpenFileLink(fileHref, anchor);
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events -->
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  onclick={handleClick}
  class="markdown-body break-words [overflow-wrap:anywhere] [font-family:var(--zavod-reading-font,var(--font-sans))] [font-size:var(--zavod-reading-font-size,1rem)] leading-[1.64] {className || 'text-text-primary'}"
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
    margin: 0 0 0.625rem;
  }

  .markdown-body :global(h1),
  .markdown-body :global(h2),
  .markdown-body :global(h3),
  .markdown-body :global(h4),
  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(h1) {
    margin: 1.25rem 0 0.625rem;
    font-size: 1.5rem;
    line-height: 1.22;
    font-weight: 700;
    letter-spacing: -0.025em;
  }

  .markdown-body :global(h2),
  .markdown-body :global(h3) {
    margin: 1.25rem 0 0.625rem;
    font-size: 1.375rem;
    line-height: 1.25;
    font-weight: 690;
    letter-spacing: -0.025em;
  }

  .markdown-body :global(h4) {
    margin: 1.25rem 0 0.625rem;
    font-size: 1.0625rem;
    line-height: 1.35;
    font-weight: 670;
    letter-spacing: -0.01em;
  }

  .markdown-body :global(h5),
  .markdown-body :global(h6) {
    margin: 1rem 0 0.5rem;
    font-size: 0.9375rem;
    line-height: 1.4;
    font-weight: 650;
  }

  .markdown-body :global(strong) {
    font-weight: 800;
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(em) {
    font-style: italic;
  }

  .markdown-body :global(del) {
    color: var(--zavod-text-muted);
  }

  .markdown-body :global(a) {
    color: var(--zavod-status-running-text);
    text-decoration: underline;
    text-decoration-color: color-mix(in srgb, var(--zavod-status-running-text) 45%, transparent);
    text-underline-offset: 3px;
    transition: color 120ms ease, text-decoration-color 120ms ease;
  }

  .markdown-body :global(a strong),
  .markdown-body :global(a code) {
    color: inherit;
  }

  .markdown-body :global(a:hover) {
    color: var(--zavod-text-primary);
    text-decoration: underline;
    text-decoration-color: color-mix(in srgb, var(--zavod-status-running-text) 72%, transparent);
  }

  .markdown-body :global(:not(pre) > code) {
    font-family: var(--font-mono);
    font-size: 0.88em;
    padding: 1px 0.3125rem;
    border-radius: var(--zavod-radius-xs);
    background-color: var(--zavod-bg-active);
    border: 0;
    color: var(--zavod-text-primary);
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
    color: var(--zavod-status-running-text);
    text-decoration: underline;
    text-decoration-color: color-mix(in srgb, var(--zavod-status-running-text) 45%, transparent);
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
    color: var(--zavod-text-primary);
    text-decoration-color: color-mix(in srgb, var(--zavod-status-running-text) 72%, transparent);
  }

  .markdown-body :global(.zavod-code-block) {
    margin: 0 0 0.75rem;
    border-radius: var(--zavod-radius-md);
    background-color: var(--zavod-bg-code);
    border: 1px solid var(--zavod-border-subtle);
    overflow: hidden;
  }

  .markdown-body :global(.zavod-code-head) {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    height: 2.0625rem;
    padding: 0 0.5rem 0 0.75rem;
    border-bottom: 1px solid var(--zavod-border-subtle);
    background-color: rgba(240, 236, 224, 0.025);
  }

  .markdown-body :global(.zavod-code-lang) {
    font-family: var(--font-mono);
    font-size: 0.65625rem;
    line-height: 1.07625rem;
    letter-spacing: 0.42px;
    text-transform: lowercase;
    color: var(--zavod-text-muted);
  }

  .markdown-body :global(.zavod-code-copy) {
    border: 0;
    border-radius: var(--zavod-radius-sm);
    background: transparent;
    height: 1.375rem;
    padding: 0 0.4375rem;
    font-family: var(--font-sans);
    font-size: 0.6875rem;
    line-height: 1.375rem;
    color: var(--zavod-text-muted);
    cursor: pointer;
    transition: background-color 120ms ease, color 120ms ease;
  }

  .markdown-body :global(.zavod-code-copy:hover) {
    background: var(--zavod-border-subtle);
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(.tok-comment) {
    color: #7c7e77;
  }

  .markdown-body :global(.tok-keyword) {
    color: #79b8ff;
  }

  .markdown-body :global(.tok-string) {
    color: #9ecfa8;
  }

  .markdown-body :global(.tok-number) {
    color: #e3b36b;
  }

  .markdown-body :global(.tok-flag) {
    color: #c9b2e8;
  }

  .markdown-body :global(pre) {
    margin: 0 0 0.75rem;
    padding: 0.625rem 0.75rem;
    max-width: 100%;
    overflow-x: auto;
    border-radius: var(--zavod-radius-md);
    background-color: var(--zavod-bg-code);
    border: 1px solid var(--zavod-border-subtle);
    font-family: var(--font-mono);
    font-size: 0.78125rem;
    line-height: 1.210938rem;
    color: var(--zavod-text-secondary);
  }

  .markdown-body :global(.zavod-code-block pre) {
    margin: 0;
    border: 0;
    border-radius: 0;
    background: transparent;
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
    margin: 0 0 0.625rem;
  }

  .markdown-body :global(ol) {
    list-style-type: decimal;
    padding-left: 1.35rem;
    margin: 0 0 0.625rem;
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
    margin: 0 0 0.75rem;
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
    margin: 0.875rem 0;
    border: 0;
    border-top: 1px solid var(--zavod-border-subtle);
  }

  .markdown-body :global(table) {
    display: block;
    overflow-x: auto;
    max-width: 100%;
    border-collapse: collapse;
    margin: 0 0 0.75rem;
    font-size: 0.875rem;
    font-variant-numeric: tabular-nums;
    color: var(--zavod-text-primary);
  }

  .markdown-body :global(th),
  .markdown-body :global(td) {
    border: 1px solid var(--zavod-border-subtle);
    padding: 0.5rem 0.75rem;
    text-align: left;
  }

  .markdown-body :global(th) {
    background-color: var(--zavod-bg-hover);
    font-size: 0.875rem;
    font-weight: 650;
    color: var(--zavod-text-primary);
  }
</style>
