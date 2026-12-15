<script lang="ts">
  import { Dialog } from "bits-ui";
  import { untrack } from "svelte";
  import { changeRequestUrl, formatChangeRequestNumber, storedChangeRequestUrl, type ChangeRequestEdit } from "../../lib/crq.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import Button from "./Button.svelte";

  interface Props {
    edit: ChangeRequestEdit;
    disabledReason: string | null;
    onSave: (url: string, linked: boolean) => Promise<void>;
    onCancel: () => void;
  }

  let { edit, disabledReason, onSave, onCancel }: Props = $props();
  const unlink = $derived("unlink" in edit ? edit.unlink : null);
  const urls = $derived("urls" in edit ? edit.urls : []);
  let url = $state(untrack(() => unlink?.url ?? urls[0] ?? ""));
  let pending = $state(false);
  let error = $state("");

  async function submit(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    if (pending || disabledReason) return;
    const href = unlink ? storedChangeRequestUrl(unlink) : changeRequestUrl(url);
    if (!href) {
      error = "Укажите ссылку на PR в GitHub или MR в GitLab.";
      return;
    }
    error = "";
    pending = true;
    try {
      await onSave(href, !unlink);
    } catch (err) {
      error = err instanceof Error ? err.message : "Не удалось сохранить связь. Попробуйте ещё раз.";
    } finally {
      pending = false;
    }
  }
</script>

<Dialog.Root open={true} onOpenChange={(open) => { if (!open) onCancel(); }}>
  <Dialog.Portal>
    <Dialog.Overlay style="z-index: var(--zavod-z-modal)" class="fixed inset-0 bg-black/60" />
    <Dialog.Content
      style="z-index: var(--zavod-z-modal)"
      class="fixed top-1/2 left-1/2 max-h-[calc(100dvh-2rem)] w-[min(26rem,calc(100vw-2rem))] -translate-x-1/2 -translate-y-1/2 overflow-y-auto rounded-xl border border-border-default bg-bg-panel p-4 text-text-primary shadow-2xl"
      onCloseAutoFocus={(event) => {
        event.preventDefault();
        restoreFocusWithoutTooltip(
          edit.trigger?.isConnected
            ? edit.trigger
            : document.querySelector<HTMLElement>(
                '[data-testid="workspace-attach-toggle"], [data-testid="details-toggle-btn"]',
              ),
        );
      }}
    >
      <form class="space-y-3" onsubmit={submit} novalidate>
        <Dialog.Title class="text-sm font-semibold [overflow-wrap:anywhere]">
          {#if unlink}
            Отвязать {unlink.repoPath} {formatChangeRequestNumber(unlink)} от сессии?
          {:else}
            Связать PR или MR с сессией
          {/if}
        </Dialog.Title>
        {#if unlink}
          <Dialog.Description class="text-sm text-text-secondary">
            Связь исчезнет только в этой сессии. Сам запрос останется без изменений.
          </Dialog.Description>
        {:else if urls.length > 1}
          <fieldset class="space-y-1" disabled={pending}>
            <legend class="mb-1 text-xs text-text-secondary">Выберите ссылку из сообщения</legend>
            {#each urls as href (href)}
              <label class="flex cursor-pointer items-center gap-2 rounded-md p-2 text-xs [overflow-wrap:anywhere] hover:bg-bg-hover has-checked:bg-bg-active">
                <input type="radio" name="link" value={href} bind:group={url} class="shrink-0 accent-status-online" />
                {href}
              </label>
            {/each}
          </fieldset>
        {:else}
          <label class="block space-y-1.5 text-xs text-text-secondary">
            <span>Ссылка на PR в GitHub или MR в GitLab</span>
            <input
              type="url"
              required
              bind:value={url}
              oninput={() => (error = "")}
              disabled={pending}
              autocomplete="off"
              spellcheck="false"
              placeholder="https://…"
              class="block w-full rounded-md border border-border-default bg-bg-field px-2.5 py-2 text-sm text-text-primary focus-visible:outline-2 focus-visible:outline-status-online"
            />
          </label>
        {/if}
        {#if error || disabledReason}
          <div role="alert" class="text-xs text-status-danger [overflow-wrap:anywhere]">{disabledReason ?? error}</div>
        {/if}
        <div class="flex justify-end gap-2 pt-1">
          <Button variant="ghost" size="md" class="pointer-coarse:min-h-11" onclick={onCancel}>
            {pending ? "Закрыть" : "Отмена"}
          </Button>
          <Button type="submit" variant="primary" size="md" class="pointer-coarse:min-h-11" disabled={pending || !!disabledReason || !url.trim()}>
            {pending ? "Сохранение…" : unlink ? "Отвязать" : "Связать"}
          </Button>
        </div>
      </form>
    </Dialog.Content>
  </Dialog.Portal>
</Dialog.Root>
