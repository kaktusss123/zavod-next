<script lang="ts" module>
  import type { Schemas } from "../../gen/client.js";

  export type HandoffDividerData =
    | {
        readonly mode: "committed";
        readonly payload: Schemas["HandoffEventPayload"];
      }
    | {
        readonly mode: "preview";
        readonly fromHarness: string;
        readonly fromModelLabel: string | null;
        readonly toHarness: string;
        readonly toModelLabel: string | null;
      };
</script>

<script lang="ts">
  import ExecutorIcon from "../ui/ExecutorIcon.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  const EXECUTOR_LABELS: Readonly<Record<string, string>> = {
    codex: "Codex",
    agy: "agy",
    pi: "Pi",
    claude: "Claude",
  };

  function formatExecutorLabel(harness: string): string {
    const trimmed = harness.trim();
    const key = trimmed.toLowerCase();
    return Object.prototype.hasOwnProperty.call(EXECUTOR_LABELS, key)
      ? EXECUTOR_LABELS[key]
      : trimmed;
  }

  interface Props {
    handoff: HandoffDividerData;
    onCancel?: () => void;
  }

  let { handoff, onCancel }: Props = $props();

  const fromHarness = $derived(
    handoff.mode === "committed" ? handoff.payload.fromHarness : handoff.fromHarness,
  );
  const toHarness = $derived(
    handoff.mode === "committed" ? handoff.payload.toHarness : handoff.toHarness,
  );
  const fromLabel = $derived(formatExecutorLabel(fromHarness));
  const toLabel = $derived(formatExecutorLabel(toHarness));
  const strategyLabel = $derived(
    handoff.mode === "committed"
      ? handoff.payload.strategy === "delta"
        ? "дельта"
        : "полный"
      : null,
  );
  const fromModel = $derived(
    handoff.mode === "preview" ? handoff.fromModelLabel : null,
  );
  const toModel = $derived(
    handoff.mode === "preview" ? handoff.toModelLabel : null,
  );
  const fromText = $derived(fromModel ? `${fromLabel} · ${fromModel}` : fromLabel);
  const toText = $derived(toModel ? `${toLabel} · ${toModel}` : toLabel);
  const accessibleLabel = $derived(
    handoff.mode === "committed"
      ? `${fromLabel} → ${toLabel} · Передача контекста (${strategyLabel})`
      : `${fromText} → ${toText} · Переход при отправке`,
  );
</script>

<div
  role="separator"
  aria-label={accessibleLabel}
  data-testid={handoff.mode === "committed" ? "handoff-divider" : "handoff-preview-divider"}
  data-handoff-mode={handoff.mode}
  data-handoff-strategy={handoff.mode === "committed" ? handoff.payload.strategy : undefined}
  class="flex w-full min-w-0 items-center gap-3.5 py-3 text-[0.8125rem] leading-[1.35] text-text-secondary"
>
  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>

  <span class="flex min-w-0 flex-wrap items-center justify-center gap-x-2 gap-y-1 text-center">
    <span
      data-handoff-side="from"
      class="inline-flex min-w-0 max-w-full items-center gap-1.5"
    >
      <Tooltip text={fromLabel} placement="top">
        <span
          role="img"
          aria-label={fromHarness}
          class="inline-flex shrink-0 items-center"
        >
          <ExecutorIcon harness={fromHarness} size={16} />
        </span>
      </Tooltip>
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {fromText}
      </span>
    </span>

    <span aria-hidden="true" class="inline-flex shrink-0 items-center text-text-muted">
      <Icon name="arrow-right" size={13} strokeWidth={1.5} />
    </span>

    <span
      data-handoff-side="to"
      class="inline-flex min-w-0 max-w-full items-center gap-1.5 text-text-primary/90"
    >
      <Tooltip text={toLabel} placement="top">
        <span
          role="img"
          aria-label={toHarness}
          class="inline-flex shrink-0 items-center"
        >
          <ExecutorIcon harness={toHarness} size={16} />
        </span>
      </Tooltip>
      <span class="min-w-0 break-words [overflow-wrap:anywhere]">
        {toText}
      </span>
    </span>

    <span aria-hidden="true" class="text-text-muted">·</span>

    {#if handoff.mode === "committed"}
      <span class="text-text-muted">
        Передача контекста ({strategyLabel})
      </span>
    {:else}
      <span class="text-text-muted">Переход при отправке</span>
      {#if onCancel}
        <button
          type="button"
          data-testid="handoff-preview-cancel"
          onclick={onCancel}
          class="ml-0.5 rounded px-1.5 py-0.5 text-[0.75rem] font-medium text-text-secondary transition-colors hover:bg-surface-hover hover:text-text-primary cursor-pointer"
        >
          Отменить
        </button>
      {/if}
    {/if}
  </span>

  <span aria-hidden="true" class="h-px min-w-4 flex-1 bg-[rgba(240,236,224,0.09)]"></span>
</div>
