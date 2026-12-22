<script lang="ts">
  import { Dialog } from "bits-ui";
  import { untrack } from "svelte";
  import type { Capabilities } from "../../gen/client.js";
  import type { XRayMessage } from "../../lib/xray.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  export interface ForkModalTarget {
    readonly nodeId: string;
    readonly sessionId: string;
    readonly message: XRayMessage;
    readonly isTip: boolean;
  }

  interface Props {
    target: ForkModalTarget | null;
    sourceTitle: string;
    sourceHarness: string;
    capabilities?: readonly Capabilities[];
    submitting: boolean;
    error: string | null;
    isPhone?: boolean;
    onConfirm: (params: { title: string; harness: string }) => void;
    onCancel: () => void;
    onAfterClose?: () => void;
  }

  let {
    target,
    sourceTitle,
    sourceHarness,
    capabilities = [],
    submitting,
    error,
    isPhone = false,
    onConfirm,
    onCancel,
    onAfterClose,
  }: Props = $props();

  let titleDraft = $state("");
  let selectedHarness = $state("");

  const open = $derived(target !== null);

  const readyHarnesses = $derived.by(() => {
    const names = capabilities
      .filter((c) => c.availability === "ready")
      .map((c) => c.harness);
    if (sourceHarness && !names.includes(sourceHarness)) {
      return [sourceHarness, ...names];
    }
    return names;
  });

  const isUserAnchor = $derived(target?.message.role === "user");

  const previewText = $derived.by(() => {
    const raw = (target?.message.text ?? "").replace(/\s+/g, " ").trim();
    if (!raw) return "";
    return raw.length > 160 ? `${raw.slice(0, 159)}…` : raw;
  });

  const transferHint = $derived.by(() => {
    if (!target) return "";
    const targetHarness = selectedHarness || sourceHarness;
    if (targetHarness !== sourceHarness) {
      return "Контекст будет перенесён через сводку и транскрипт в выбранный исполнитель.";
    }
    if (targetHarness === "pi") {
      return "Будет создана нативная ветка Pi с точным сохранением контекста до выбранной точки.";
    }
    if (targetHarness === "agy") {
      return target.isTip && !isUserAnchor
        ? "Будет выполнен нативный форк Antigravity от последнего ответа."
        : "Контекст до выбранной точки будет перенесён через сводку и транскрипт (нативный форк Antigravity доступен только от последнего ответа).";
    }
    if (targetHarness === "codex") {
      return "По границе хода используется нативный форк Codex; при необходимости — перенос через сводку и транскрипт.";
    }
    return "Контекст до выбранной точки будет перенесён в новую сессию.";
  });

  $effect(() => {
    if (!target) return;
    untrack(() => {
      const base = sourceTitle.trim() || "Новая сессия";
      titleDraft = `${base} (ветка)`;
      selectedHarness = sourceHarness;
    });
  });

  function handleSubmit(event: SubmitEvent): void {
    event.preventDefault();
    if (!target || submitting) return;
    onConfirm({
      title: titleDraft.trim(),
      harness: selectedHarness || sourceHarness,
    });
  }
</script>

<Dialog.Root
  {open}
  onOpenChange={(next) => {
    if (!next && !submitting) onCancel();
  }}
>
  <Dialog.Portal>
    <Dialog.Overlay
      style="z-index: var(--zavod-z-modal);"
      class="fixed inset-0 bg-bg-scrim backdrop-blur-[1px]"
    />
    <Dialog.Content
      data-testid="fork-session-modal"
      style="z-index: var(--zavod-z-modal);"
      onCloseAutoFocus={onAfterClose
        ? (event) => {
            event.preventDefault();
            onAfterClose();
          }
        : undefined}
      class="fixed top-1/2 left-1/2 flex max-h-[calc(100dvh-16px)] w-[min(440px,calc(100vw-16px))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface text-text-primary shadow-modal"
    >
      {#if target}
        <form onsubmit={handleSubmit} class="flex min-h-0 flex-1 flex-col">
          <div
            class="flex shrink-0 items-start justify-between gap-2 border-b border-border-subtle px-4 pt-3 pb-2.5"
          >
            <div class="flex min-w-0 items-start gap-2 pt-0.5">
              <Icon
                name="git-branch"
                size={16}
                class="mt-0.5 shrink-0 text-accent"
              />
              <Dialog.Title
                class="min-w-0 text-sm font-medium leading-snug text-text-primary break-words [overflow-wrap:anywhere]"
              >
                Создать ответвление
              </Dialog.Title>
            </div>
            <button
              type="button"
              aria-label="Закрыть"
              disabled={submitting}
              onclick={onCancel}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer disabled:opacity-50 {isPhone
                ? 'h-11 w-11'
                : 'h-7 w-7'}"
            >
              <Icon name="x" size={14} />
            </button>
          </div>

          <div
            class="min-h-0 flex-1 space-y-3 overflow-y-auto overscroll-contain px-4 py-3"
          >
            {#if error}
              <div
                role="alert"
                data-testid="fork-session-error"
                class="rounded-md border border-status-danger-border bg-status-danger-soft px-2.5 py-2 text-xs leading-snug text-status-danger-text break-words [overflow-wrap:anywhere]"
              >
                {error}
              </div>
            {/if}

            <div class="rounded-lg border border-border-subtle bg-bg-elevated/60 px-3 py-2 text-xs space-y-1">
              <div class="font-medium text-text-primary">
                {isUserAnchor ? "От вашего сообщения" : "От ответа агента"}
              </div>
              <Dialog.Description class="text-text-secondary leading-relaxed">
                {isUserAnchor
                  ? "История до этого сообщения будет перенесена в новую сессию, а текст сообщения подставится в поле ввода."
                  : "История до этого ответа включительно будет перенесена в новую сессию."}
              </Dialog.Description>
              {#if previewText}
                <p
                  data-testid="fork-anchor-preview"
                  class="mt-1 line-clamp-2 border-l-2 border-border-strong pl-2 text-[0.75rem] text-text-muted break-words [overflow-wrap:anywhere]"
                >
                  {previewText}
                </p>
              {/if}
            </div>

            <div class="space-y-1">
              <label
                for="zavod-fork-title"
                class="block text-xs font-medium text-text-secondary"
              >
                Название новой сессии
              </label>
              <input
                id="zavod-fork-title"
                data-testid="fork-title-input"
                type="text"
                bind:value={titleDraft}
                disabled={submitting}
                class="w-full rounded-lg border border-border-default bg-bg-field px-2.5 py-1.5 text-sm text-text-primary placeholder:text-text-muted focus:border-accent focus:outline-none disabled:opacity-60"
              />
            </div>

            {#if readyHarnesses.length > 1}
              <div class="space-y-1">
                <label
                  for="zavod-fork-harness"
                  class="block text-xs font-medium text-text-secondary"
                >
                  Исполнитель
                </label>
                <select
                  id="zavod-fork-harness"
                  data-testid="fork-harness-select"
                  bind:value={selectedHarness}
                  disabled={submitting}
                  class="w-full rounded-lg border border-border-default bg-bg-field px-2.5 py-1.5 text-sm text-text-primary focus:border-accent focus:outline-none disabled:opacity-60"
                >
                  {#each readyHarnesses as h (h)}
                    <option value={h}>{h}</option>
                  {/each}
                </select>
              </div>
            {/if}

            <p
              data-testid="fork-transfer-hint"
              class="text-[0.75rem] leading-relaxed text-text-muted"
            >
              {transferHint}
            </p>
          </div>

          <div
            class="flex shrink-0 items-center justify-end gap-2 border-t border-border-subtle px-4 py-2.5"
          >
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={submitting}
              onclick={onCancel}
            >
              Отмена
            </Button>
            <Button
              type="submit"
              variant="primary"
              size="sm"
              disabled={submitting}
              data-testid="fork-confirm-btn"
            >
              {submitting ? "Создание…" : "Создать ветку"}
            </Button>
          </div>
        </form>
      {/if}
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
