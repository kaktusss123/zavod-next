<script lang="ts">
  import type { Schemas } from "../../gen/client.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import Icon from "./Icon.svelte";
  import SessionTaskMark from "./SessionTaskMark.svelte";
  import Tooltip from "./Tooltip.svelte";

  let { task, disabled, isPhone, onDetach }: {
    task: Schemas["SessionTask"];
    disabled: boolean;
    isPhone: boolean;
    onDetach: () => Promise<void>;
  } = $props();

  const href = $derived(safeExternalHttpUrl(task.url));
  const label = $derived(`${task.source === "jira" ? "Jira" : "Задача"} ${task.key}`);
  let detaching = $state(false);
  let error = $state("");

  async function detach() {
    if (disabled || detaching) return;
    detaching = true;
    error = "";
    try {
      await onDetach();
    } catch (err) {
      error = err instanceof Error && err.message ? err.message : "Не удалось отвязать задачу.";
    } finally {
      detaching = false;
    }
  }
</script>

{#snippet key()}
  <SessionTaskMark {task} />
  <span class={isPhone ? "min-w-0 line-clamp-2 leading-tight [overflow-wrap:anywhere]" : "truncate"}>{task.key}</span>
  {#if href && !isPhone}
    <Icon name="external-link" size={12} class="shrink-0 text-[#b5c3ce]" />
  {/if}
{/snippet}

<div role="group" aria-label={label} class="inline-flex items-center rounded-[7px] border border-[#30393f] bg-[#1b2025] text-[#d3e7f7]">
  <Tooltip text={label} detail={task.title} placement="bottom">
    {#if href}
      <a
        {href}
        target="_blank"
        rel="noopener noreferrer"
        data-testid="header-task-badge"
        aria-label={`Открыть ${label} в новой вкладке`}
        class="task-key hover:bg-white/5"
      >
        {@render key()}
      </a>
    {:else}
      <span data-testid="header-task-badge" class="task-key">
        {@render key()}
      </span>
    {/if}
  </Tooltip>
  <Tooltip text={disabled ? "Сессия сейчас недоступна для изменения" : "Отвязать задачу от сессии"} placement="bottom">
    <button
      type="button"
      data-testid="header-task-remove"
      aria-label={`Отвязать ${task.key} от сессии`}
      disabled={disabled || detaching}
      onclick={detach}
      class="inline-flex items-center justify-center rounded-r-[6px] border-l border-[#343d44] text-[#c6d6e4] hover:bg-white/5 hover:text-white disabled:opacity-45 disabled:cursor-default cursor-pointer {isPhone ? 'size-11' : 'size-7'}"
    >
      <Icon name="x" size={14} />
    </button>
  </Tooltip>
</div>
{#if error}
  <div role="alert" class="absolute right-0 top-full mt-2 flex w-max max-w-[min(20rem,calc(100vw-24px))] items-center gap-2 rounded-lg border border-border-default bg-bg-elevated px-3 py-2 text-sm text-status-danger shadow-lg">
    <span class="min-w-0 [overflow-wrap:anywhere]">{error}</span>
    <button type="button" aria-label="Закрыть сообщение" class="inline-flex shrink-0 cursor-pointer items-center justify-center {isPhone ? 'size-11' : 'size-6'}" onclick={() => (error = "")}>
      <Icon name="x" size={14} />
    </button>
  </div>
{/if}

<style>
  .task-key {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    max-width: 10rem;
    height: 1.75rem;
    padding: 0 0.5rem;
    border-radius: 6px 0 0 6px;
    font-size: 0.75rem;
    color: inherit;
    text-decoration: none;
  }

  @media (max-width: 960px) {
    .task-key {
      height: 44px;
      min-width: 44px;
      max-width: clamp(80px, calc(100vw - 242px), 10rem);
      padding: 0 6px;
      gap: 4px;
    }
  }
</style>
