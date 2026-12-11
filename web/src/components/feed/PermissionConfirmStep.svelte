<script lang="ts">
  import {
    formatOptionMeta,
    type PermissionActionOption,
    type PermissionOptionDisclosure,
  } from "../../lib/permissionDialogs.js";
  import { formatJsonSafe } from "../../lib/xray.js";
  import Button from "../ui/Button.svelte";

  export type PendingPermissionConfirmation =
    | {
        readonly kind: "option";
        readonly nodeId: string;
        readonly sessionId: string;
        readonly requestId: string;
        readonly fingerprint: string;
        readonly option: PermissionActionOption;
      }
    | {
        readonly kind: "raw_json";
        readonly nodeId: string;
        readonly sessionId: string;
        readonly requestId: string;
        readonly fingerprint: string;
        readonly answer: Readonly<Record<string, unknown>>;
        readonly summaryText: string;
      };

  const RAW_JSON_DISCLOSURE: PermissionOptionDisclosure = {
    duration: "Неизвестно",
    scope: "Неизвестно",
    matchCondition: "Передаётся введённый JSON-объект без проверки прав",
    unknownParts: "Последствия, срок и область зависят от переданного объекта",
  };

  interface Props {
    pending: PendingPermissionConfirmation;
    canWrite: boolean;
    touchBtnClass: string;
    rootEl?: HTMLElement | null;
    onConfirm: (event: MouseEvent) => void;
    onCancel: () => void;
  }

  let {
    pending,
    canWrite,
    touchBtnClass,
    rootEl = $bindable<HTMLElement | null>(null),
    onConfirm,
    onCancel,
  }: Props = $props();

  const metaText = $derived(
    pending.kind === "option" ? formatOptionMeta(pending.option.meta) : null,
  );
  const disclosure = $derived(
    pending.kind === "option" ? pending.option.disclosure : RAW_JSON_DISCLOSURE,
  );
  const answer = $derived(
    pending.kind === "option" ? pending.option.answer : pending.answer,
  );
  const payloadText = $derived(
    pending.kind === "option" && pending.option.exactAnswerJson !== undefined
      ? pending.option.exactAnswerJson
      : formatJsonSafe(answer),
  );
  const title = $derived(
    pending.kind === "option"
      ? pending.option.verified
        ? pending.option.kind === "allow_once"
          ? "Подтвердите действие"
          : "Подтвердите расширенное решение"
        : "Подтвердите непроверенное решение"
      : "Подтвердите отправку JSON",
  );
  const label = $derived(
    pending.kind === "option" ? pending.option.label : "Ручной JSON-ответ",
  );
</script>

<div
  bind:this={rootEl}
  tabindex="-1"
  data-testid="permission-confirm-step"
  class="scroll-mt-2 space-y-2 rounded-[0.625rem] border border-status-warning/45 bg-bg-elevated/80 p-3 focus:outline-none"
>
  <p class="text-xs font-medium text-text-primary break-words [overflow-wrap:anywhere]">
    {title} · {label}
  </p>

  {#if metaText}
    <p
      data-testid="permission-confirm-meta"
      class="font-mono text-xs text-text-secondary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
    >{metaText}</p>
  {/if}

  <ul class="space-y-1 text-xs text-text-secondary">
    <li class="break-words [overflow-wrap:anywhere]">
      Срок · <span class="text-text-primary">{disclosure.duration}</span>
    </li>
    <li class="break-words [overflow-wrap:anywhere]">
      Область · <span class="text-text-primary">{disclosure.scope}</span>
    </li>
    <li class="break-words [overflow-wrap:anywhere]">
      Условие совпадения · <span class="text-text-primary whitespace-pre-wrap">{disclosure.matchCondition}</span>
    </li>
    {#if disclosure.unknownParts}
      <li class="break-words [overflow-wrap:anywhere]">
        Неизвестно · <span class="text-text-primary">{disclosure.unknownParts}</span>
      </li>
    {/if}
  </ul>

  <pre
    data-testid="permission-confirm-payload"
    class="max-h-36 overflow-y-auto rounded-lg border border-border-subtle bg-bg-code p-2 font-mono text-xs leading-relaxed text-text-primary whitespace-pre-wrap break-words [overflow-wrap:anywhere]"
  >{payloadText}</pre>

  <div class="flex flex-wrap items-center gap-2 pt-0.5">
    <Button
      variant="warning"
      size="md"
      data-testid="permission-confirm-submit-btn"
      class={touchBtnClass}
      disabled={!canWrite}
      onclick={onConfirm}
    >
      Подтвердить и отправить
    </Button>
    <Button
      variant="secondary"
      size="md"
      data-testid="permission-confirm-cancel-btn"
      class={touchBtnClass}
      onclick={onCancel}
    >
      Назад к вариантам
    </Button>
  </div>
</div>
