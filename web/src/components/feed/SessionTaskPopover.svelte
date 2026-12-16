<script lang="ts">
  import { Popover } from "bits-ui";
  import type { Snippet } from "svelte";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import type { AtlassianApi } from "../../lib/api.js";
  import { safeExternalHttpUrl } from "../../lib/crq.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import AtlassianMark from "../ui/AtlassianMark.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import JiraIssuePicker from "./JiraIssuePicker.svelte";

  type SessionTask = Schemas["SessionTask"];

  interface Props {
    open?: boolean;
    task: SessionTask | null;
    fallbackTaskRef?: string | null;
    nodeId: string | null;
    atlassian?: Pick<AtlassianApi, "status" | "lookupJiraIssues">;
    disabled?: boolean;
    disabledReason?: string;
    side?: "top" | "bottom";
    align?: "start" | "end";
    isPhone?: boolean;
    triggerSnippet: Snippet<
      [Record<string, unknown>, (el: HTMLButtonElement | null) => void]
    >;
    onSaveTask: (task: SessionTask | null) => void | Promise<void>;
    onOpenJiraSettings?: (nodeId: string, triggerEl: HTMLElement | null) => void;
  }

  let {
    open = $bindable(false),
    task,
    fallbackTaskRef = null,
    nodeId,
    atlassian,
    disabled = false,
    disabledReason,
    side = "bottom",
    align = "start",
    isPhone = false,
    triggerSnippet,
    onSaveTask,
    onOpenJiraSettings,
  }: Props = $props();

  let triggerEl = $state<HTMLButtonElement | null>(null);
  let manualKeyInput = $state<HTMLInputElement | null>(null);
  let manualMode = $state(false);
  let jiraUnavailable = $state(false);
  let manualKey = $state("");
  let manualUrl = $state("");
  let manualError = $state("");
  let saveError = $state("");
  let saving = $state(false);

  const canUseJira = $derived(Boolean(atlassian && nodeId));
  const showJiraPicker = $derived(canUseJira && !manualMode && !jiraUnavailable);
  const currentHref = $derived(safeExternalHttpUrl(task?.url));

  $effect(() => {
    if (!open) return;
    untrack(() => {
      manualMode = !canUseJira;
      jiraUnavailable = false;
      manualKey = task?.key ?? "";
      manualUrl = task?.url ?? "";
      manualError = "";
      saveError = "";
      if (!canUseJira) {
        void tick().then(() => manualKeyInput?.focus());
      }
    });
  });

  async function commit(next: SessionTask | null): Promise<void> {
    if (saving || disabled) return;
    saving = true;
    saveError = "";
    try {
      await onSaveTask(next);
      open = false;
    } catch (err) {
      saveError =
        err instanceof Error && err.message.trim()
          ? err.message
          : "Не удалось сохранить задачу сессии.";
    } finally {
      saving = false;
    }
  }

  function submitManual(event: SubmitEvent): void {
    event.preventDefault();
    manualError = "";
    const key = manualKey.trim();
    if (!key || /[\s`]/.test(key) || key.length > 128) {
      manualError = "Укажите ключ задачи без пробелов и обратных кавычек (например, TEAM-123).";
      return;
    }
    const url = manualUrl.trim();
    if (url) {
      const safe = safeExternalHttpUrl(url);
      if (!safe) {
        manualError = "Ссылка должна начинаться с http:// или https://.";
        return;
      }
    }
    const preserveTitle =
      task && task.key === key && task.title ? task.title : undefined;
    void commit({
      key,
      ...(preserveTitle ? { title: preserveTitle } : {}),
      ...(url ? { url } : {}),
      source: "manual",
    });
  }

  function handleOpenJiraSettings(): void {
    open = false;
    if (nodeId) onOpenJiraSettings?.(nodeId, triggerEl);
  }
</script>

<Tooltip
  text={disabledReason ?? ""}
  disabled={!disabled || !disabledReason || open}
  placement={side}
>
  <Popover.Root bind:open>
    <Popover.Trigger {disabled}>
      {#snippet child({ props })}
        {@render triggerSnippet(props, (el) => {
          triggerEl = el;
        })}
      {/snippet}
    </Popover.Trigger>

    <Popover.Portal>
      <Popover.Content
        {side}
        {align}
        sideOffset={6}
        collisionPadding={8}
        avoidCollisions={true}
        sticky="always"
        onOpenAutoFocus={(e) => {
          if (showJiraPicker) e.preventDefault();
        }}
        onCloseAutoFocus={(e) => {
          e.preventDefault();
          restoreFocusWithoutTooltip(triggerEl);
        }}
        data-testid="session-task-popover"
        style="z-index: var(--zavod-z-menu);"
        class="z-[var(--zavod-z-menu)] flex w-[min(372px,calc(100vw-16px))] max-h-[min(460px,calc(100dvh-24px))] flex-col overflow-hidden rounded-[0.8125rem] border border-border-default bg-[#151513] text-text-primary shadow-[0_12px_36px_rgba(0,0,0,0.48),0_2px_6px_rgba(0,0,0,0.31)] focus:outline-none"
      >
        {#if task}
          <div class="stpCurrent">
            <div class="stpCurrentTop">
              <div class="stpCurrentId">
                {#if task.source === "jira"}
                  <AtlassianMark product="jira" size={13} class="stpMark" />
                {:else}
                  <Icon name="circle-dot" size={13} class="stpMark" />
                {/if}
                <strong class="stpCurrentKey">{task.key}</strong>
                {#if currentHref}
                  <a
                    class="stpExtLink"
                    href={currentHref}
                    target="_blank"
                    rel="noopener noreferrer"
                    aria-label={`Открыть ${task.key}`}
                  >
                    <span>Открыть</span>
                    <Icon name="external-link" size={11} />
                  </a>
                {/if}
              </div>
              <button
                type="button"
                class="stpClearBtn"
                data-testid="session-task-clear"
                disabled={saving}
                onclick={() => void commit(null)}
              >
                Отвязать
              </button>
            </div>
            {#if task.title}
              <p class="stpCurrentTitle">{task.title}</p>
            {/if}
          </div>
        {:else if fallbackTaskRef}
          <div class="stpDetectedNote">
            <span>Определена из ветки: <code class="stpMono">{fallbackTaskRef}</code>. Выберите задачу, чтобы закрепить за сессией.</span>
          </div>
        {/if}

        {#if saveError}
          <div class="stpError" role="alert">
            <Icon name="circle-alert" size={13} class="shrink-0" />
            <span>{saveError}</span>
          </div>
        {/if}

        {#if showJiraPicker}
          <div class="stpJiraWrap">
            {#key nodeId}
              <JiraIssuePicker
                api={atlassian}
                {nodeId}
                mode="session-task"
                hideFooter={true}
                currentTaskKey={task?.key ?? null}
                onSelectTask={(next) => void commit(next)}
                onNotConnected={() => {
                  jiraUnavailable = true;
                  manualMode = true;
                  void tick().then(() => manualKeyInput?.focus());
                }}
                onSettings={onOpenJiraSettings && nodeId ? handleOpenJiraSettings : undefined}
              />
            {/key}
          </div>
          <div class="stpModeBar">
            <button
              type="button"
              class="stpModeLink"
              data-testid="session-task-switch-manual"
              onclick={() => {
                manualMode = true;
                manualError = "";
                void tick().then(() => manualKeyInput?.focus());
              }}
            >
              Указать ключ вручную
            </button>
            {#if onOpenJiraSettings && nodeId}
              <button type="button" class="stpSettingsLink" onclick={handleOpenJiraSettings}>
                <Icon name="settings" size={12} />
                <span>Настройки</span>
              </button>
            {/if}
          </div>
        {:else}
          <form class="stpManual" onsubmit={submitManual} autocomplete="off">
            <div class="stpManualHead">
              <span class="stpManualTitle">Задача сессии</span>
              {#if canUseJira && !jiraUnavailable}
                <button
                  type="button"
                  class="stpModeLink"
                  onclick={() => {
                    manualMode = false;
                    manualError = "";
                  }}
                >
                  Выбрать из Jira
                </button>
              {/if}
            </div>

            <div class="stpField">
              <label class="stpLabel" for="stp-key-input">Ключ задачи</label>
              <input
                bind:this={manualKeyInput}
                id="stp-key-input"
                data-testid="session-task-manual-key"
                class="stpInput stpMono"
                type="text"
                maxlength="128"
                placeholder="TEAM-123"
                bind:value={manualKey}
                disabled={saving}
                required
              />
            </div>

            <div class="stpField">
              <label class="stpLabel" for="stp-url-input">Ссылка (необязательно)</label>
              <input
                id="stp-url-input"
                data-testid="session-task-manual-url"
                class="stpInput stpMono"
                type="url"
                maxlength="2048"
                placeholder="https://jira.example.org/browse/TEAM-123"
                bind:value={manualUrl}
                disabled={saving}
              />
            </div>

            {#if manualError}
              <p class="stpManualError" role="alert">{manualError}</p>
            {/if}

            <div class="stpManualFoot">
              {#if jiraUnavailable && onOpenJiraSettings && nodeId}
                <button
                  type="button"
                  class="stpModeLink"
                  data-testid="session-task-connect-jira"
                  onclick={handleOpenJiraSettings}
                >
                  Подключить Jira…
                </button>
              {:else}
                <span></span>
              {/if}
              <button
                type="submit"
                data-testid="session-task-manual-save"
                class="stpPrimaryBtn"
                class:isPhone
                disabled={saving || !manualKey.trim()}
              >
                {saving ? "Сохраняем…" : "Сохранить"}
              </button>
            </div>
          </form>
        {/if}
      </Popover.Content>
    </Popover.Portal>
  </Popover.Root>
</Tooltip>

<style>
  .stpCurrent {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    padding: 0.5625rem 0.75rem;
    border-bottom: 1px solid rgba(240, 236, 224, 0.08);
    background: #10100f;
  }

  .stpCurrentTop {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .stpCurrentId {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    min-width: 0;
  }

  .stpCurrent :global(.stpMark) {
    color: var(--zavod-accent);
    flex: none;
  }

  .stpCurrentKey {
    font-family: var(--font-mono);
    font-size: 0.78125rem;
    font-weight: 550;
    color: var(--zavod-text-primary);
  }

  .stpExtLink {
    display: inline-flex;
    align-items: center;
    gap: 0.1875rem;
    font-size: 0.71875rem;
    color: var(--zavod-accent);
    text-decoration: none;
  }

  .stpExtLink:hover {
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .stpClearBtn {
    border: 0;
    border-radius: 0.3125rem;
    background: transparent;
    padding: 0.125rem 0.375rem;
    color: #9c9b95;
    font: inherit;
    font-size: 0.71875rem;
    cursor: pointer;
  }

  .stpClearBtn:hover:enabled {
    background: rgba(239, 107, 96, 0.14);
    color: var(--zavod-status-danger);
  }

  .stpCurrentTitle {
    margin: 0;
    font-size: 0.75rem;
    line-height: 1.35;
    color: var(--zavod-text-secondary);
    display: -webkit-box;
    line-clamp: 2;
    -webkit-line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }

  .stpDetectedNote {
    padding: 0.4375rem 0.75rem;
    border-bottom: 1px solid rgba(240, 236, 224, 0.08);
    background: #10100f;
    font-size: 0.71875rem;
    line-height: 1.4;
    color: #9c9b95;
  }

  .stpError {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.4375rem 0.75rem;
    background: var(--zavod-status-danger-soft);
    color: var(--zavod-status-danger);
    font-size: 0.75rem;
  }

  .stpJiraWrap {
    display: flex;
    flex-direction: column;
    min-height: 0;
    max-height: 22rem;
    padding: 0.5rem 0.5rem 0.25rem;
  }

  .stpModeBar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.375rem 0.75rem 0.5rem;
    border-top: 1px solid rgba(240, 236, 224, 0.08);
  }

  .stpSettingsLink {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    border: 0;
    border-radius: 0.3125rem;
    padding: 0.125rem 0.375rem;
    background: transparent;
    color: #9c9b95;
    font: inherit;
    font-size: 0.71875rem;
    cursor: pointer;
  }

  .stpSettingsLink:hover {
    background: #282828;
    color: #eeeeee;
  }

  .stpModeLink {
    border: 0;
    padding: 0.125rem 0;
    background: transparent;
    color: var(--zavod-accent);
    font: inherit;
    font-size: 0.71875rem;
    cursor: pointer;
  }

  .stpModeLink:hover {
    text-decoration: underline;
    text-underline-offset: 2px;
  }

  .stpManual {
    display: flex;
    flex-direction: column;
    gap: 0.625rem;
    padding: 0.75rem;
  }

  .stpManualHead {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .stpManualTitle {
    font-size: 0.78125rem;
    font-weight: 550;
    color: var(--zavod-text-primary);
  }

  .stpField {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .stpLabel {
    font-size: 0.71875rem;
    color: var(--zavod-text-secondary);
  }

  .stpInput {
    width: 100%;
    height: 2rem;
    padding: 0 0.625rem;
    border-radius: 0.4375rem;
    border: 1px solid var(--zavod-border-default);
    background: #10100f;
    color: var(--zavod-text-primary);
    font: inherit;
    font-size: 0.78125rem;
  }

  .stpInput:focus {
    outline: none;
    border-color: var(--zavod-border-strong);
  }

  .stpInput:focus-visible {
    outline: 2px solid var(--zavod-focus-ring);
    outline-offset: 1px;
  }

  .stpMono {
    font-family: var(--font-mono);
  }

  .stpManualError {
    margin: 0;
    font-size: 0.71875rem;
    color: var(--zavod-status-danger);
  }

  .stpManualFoot {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding-top: 0.125rem;
  }

  .stpPrimaryBtn {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    height: 1.875rem;
    padding: 0 0.75rem;
    border: 0;
    border-radius: 0.4375rem;
    background: var(--zavod-primary-bg);
    color: var(--zavod-primary-fg);
    font: inherit;
    font-size: 0.78125rem;
    font-weight: 500;
    cursor: pointer;
  }

  .stpPrimaryBtn:hover:enabled {
    background: #ffffff;
  }

  .stpPrimaryBtn:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  .stpPrimaryBtn.isPhone {
    min-height: 2.5rem;
  }
</style>
