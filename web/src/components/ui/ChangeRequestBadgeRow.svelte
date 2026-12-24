<script lang="ts">
  import {
    CHANGE_REQUEST_CI_ICONS,
    CHANGE_REQUEST_CI_LABELS,
    CHANGE_REQUEST_STATE_LABELS,
    crqCIColorClass,
    displayCIState,
    crqStateColorClass,
    formatChangeRequestNumber,
    formatProviderDisplayName,
    safeExternalHttpUrl,
    type ChangeRequest,
  } from "../../lib/crq.js";
  import ForgeMark from "./ForgeMark.svelte";
  import Icon from "./Icon.svelte";
  import Tooltip from "./Tooltip.svelte";

  interface Props {
    crq: ChangeRequest;
    showTitle?: boolean;
    compact?: boolean;
  }

  let { crq, showTitle = false, compact = false }: Props = $props();

  const prHref = $derived(safeExternalHttpUrl(crq.url));
  const ciHref = $derived(safeExternalHttpUrl(crq.ciUrl));
  const numberLabel = $derived(formatChangeRequestNumber(crq));
  const providerName = $derived(formatProviderDisplayName(crq.provider));
  const stateLabel = $derived(CHANGE_REQUEST_STATE_LABELS[crq.state]);
  const ciState = $derived(displayCIState(crq));
  const ciLabel = $derived(CHANGE_REQUEST_CI_LABELS[ciState]);
  const prAria = $derived(
    `${providerName} ${crq.repoPath} ${numberLabel} · ${stateLabel}${crq.title ? ` · ${crq.title}` : ""} · новая вкладка`,
  );
  const ciAria = $derived(
    `${providerName} ${numberLabel} · CI · ${ciLabel}${ciHref ? ` · Открыть запуск${crq.ciRunId ? ` #${crq.ciRunId}` : ""} в новой вкладке` : ""}`,
  );
  const showCI = $derived((ciState !== "unknown" && ciState !== "none") || Boolean(ciHref));
</script>

<span
  class="zavod-crq-inline inline-flex min-w-0 items-center {compact ? 'gap-1.5' : 'gap-2'}"
  data-testid="crq-badge-{crq.provider}-{crq.number}"
>
  <span class="zavod-crq-req inline-flex min-w-0 items-center gap-1 tabular-nums {crqStateColorClass(crq.state)}">
    {#if prHref}
      <a
        href={prHref}
        target="_blank"
        rel="noopener noreferrer"
        aria-label={prAria}
        onclick={(e) => e.stopPropagation()}
        class="zavod-crq-link inline-flex min-w-0 items-center gap-1 rounded-sm px-1 py-0.5 -mx-1 -my-0.5 text-inherit no-underline hover:bg-bg-hover hover:underline hover:underline-offset-[3px] focus-visible:outline-2 focus-visible:outline-focus-ring focus-visible:outline-offset-2"
      >
        <ForgeMark providers={[crq.provider]} state={crq.state} size={compact ? 13 : 15} />
        <span class="shrink-0 font-medium">{numberLabel}</span>
        {#if showTitle && crq.title}
          <span class="truncate text-text-secondary font-normal">{crq.title}</span>
        {/if}
      </a>
    {:else}
      <span class="inline-flex min-w-0 items-center gap-1">
        <ForgeMark providers={[crq.provider]} state={crq.state} size={compact ? 13 : 15} />
        <span class="shrink-0 font-medium">{numberLabel}</span>
        {#if showTitle && crq.title}
          <span class="truncate text-text-secondary font-normal">{crq.title}</span>
        {/if}
      </span>
    {/if}
  </span>

  {#if showCI}
    <Tooltip text={ciLabel} placement="top">
      {#if ciHref}
        <a
          href={ciHref}
          target="_blank"
          rel="noopener noreferrer"
          aria-label={ciAria}
          onclick={(e) => e.stopPropagation()}
          class="zavod-crq-ci-link group/ci inline-flex shrink-0 items-center justify-end text-xs leading-none no-underline {crqCIColorClass(ciState)}"
        >
          <span class="zavod-crq-ci-label inline-flex items-center gap-1 rounded-sm px-1 py-0.5 whitespace-nowrap group-hover/ci:bg-bg-hover group-hover/ci:underline group-hover/ci:underline-offset-[3px]">
            <Icon
              name={CHANGE_REQUEST_CI_ICONS[ciState]}
              size={12}
              class={ciState === "running" ? "animate-spin" : ""}
            />
            <span>CI</span>
          </span>
        </a>
      {:else}
        <span
          aria-label={ciAria}
          class="inline-flex shrink-0 items-center gap-1 text-xs leading-none whitespace-nowrap {crqCIColorClass(ciState)}"
        >
          <Icon
            name={CHANGE_REQUEST_CI_ICONS[ciState]}
            size={12}
            class={ciState === "running" ? "animate-spin" : ""}
          />
          <span>CI</span>
        </span>
      {/if}
    </Tooltip>
  {/if}
</span>

<style>
  .zavod-crq-ci-link {
    min-width: 2.625rem;
    min-height: 1.625rem;
    padding: 0.1875rem 0.25rem;
    margin: -0.1875rem -0.25rem -0.1875rem 0;
  }

  .zavod-crq-ci-link:focus-visible {
    outline: none;
  }

  .zavod-crq-ci-link:focus-visible .zavod-crq-ci-label {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 1px;
  }

  @media (pointer: coarse) {
    .zavod-crq-link {
      min-height: 36px;
    }
    .zavod-crq-ci-link {
      min-width: 44px;
      min-height: 44px;
      margin-block: 0;
    }
  }
</style>
