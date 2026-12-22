<script lang="ts">
  import {
    extractProvenResponseSettings,
    formatExecutionModel,
    hasExecutionSettings,
    presentString,
    type ExecutionSettings,
    type TurnRuntimeSettingsSnapshot,
  } from "../../lib/executionSettings.js";
  import Icon from "../ui/Icon.svelte";

  interface Props {
    runtimeSettings?: TurnRuntimeSettingsSnapshot;
    savedSettings?: ExecutionSettings;
    isSteerInput?: boolean;
    showLabel?: boolean;
  }

  let {
    runtimeSettings,
    savedSettings,
    isSteerInput = false,
    showLabel = false,
  }: Props = $props();

  let open = $state(false);
  let toggle = $state<HTMLButtonElement>();
  const panelId = $props.id();

  interface SettingsField {
    readonly label: string;
    readonly value: string;
  }

  interface SettingsSection {
    readonly key: string;
    readonly title: string;
    readonly fields: readonly SettingsField[];
    readonly note?: string;
  }

  function buildFields(
    snapshot: ExecutionSettings,
    showMissingRequired = false,
  ): SettingsField[] {
    const fields: SettingsField[] = [];
    const harness = presentString(snapshot.harness);
    const provider = presentString(snapshot.provider);
    const model = formatExecutionModel(snapshot);
    const thinkingLevel = presentString(snapshot.thinkingLevel);
    const serviceTier = presentString(snapshot.serviceTier);
    const permissionMode = presentString(snapshot.permissionMode);

    if (harness) {
      fields.push({ label: "Исполнитель", value: harness });
    } else if (showMissingRequired) {
      fields.push({ label: "Исполнитель", value: "неизвестно" });
    }

    if (model) {
      fields.push({ label: "Модель", value: model });
    } else {
      if (provider) {
        fields.push({ label: "Поставщик", value: provider });
      }
      if (showMissingRequired) {
        fields.push({ label: "Модель", value: "неизвестно" });
      }
    }

    if (thinkingLevel) {
      fields.push({ label: "Глубина", value: thinkingLevel });
    } else if (showMissingRequired) {
      fields.push({ label: "Глубина", value: "неизвестно" });
    }

    if (serviceTier) {
      fields.push({ label: "Скорость", value: serviceTier });
    }

    if (permissionMode) {
      fields.push({ label: "Доступ", value: permissionMode });
    }

    return fields;
  }

  const sections = $derived.by<SettingsSection[]>(() => {
    const saved = hasExecutionSettings(savedSettings) ? savedSettings : undefined;
    if (!runtimeSettings) {
      if (!saved) return [];
      return [
        {
          key: "input-saved",
          title: isSteerInput
            ? "Сохранённые настройки уточнения"
            : "Сохранённые настройки ввода",
          fields: buildFields(saved),
          ...(isSteerInput
            ? { note: "Не подменяет параметры уже запущенного хода." }
            : {}),
        },
      ];
    }

    const out: SettingsSection[] = [];
    const rs = runtimeSettings.settings;

    if (saved) {
      out.push({
        key: "saved",
        title: "Сохранённые настройки ввода",
        fields: buildFields(saved),
      });
    }
    if (hasExecutionSettings(rs.launch)) {
      out.push({
        key: "launch",
        title: "Запуск процесса",
        fields: buildFields(rs.launch),
      });
    }
    if (hasExecutionSettings(rs.sent)) {
      out.push({
        key: "sent",
        title: "Передано процессу",
        fields: buildFields(rs.sent),
      });
    }

    if (rs.scope === "response" && hasExecutionSettings(rs.observed)) {
      if (!runtimeSettings.final) {
        out.push({
          key: "response",
          title: "Предварительные сведения ответа",
          fields: buildFields(rs.observed),
          note: "Итог ответа ещё не подтверждён.",
        });
      } else {
        const proven = extractProvenResponseSettings(runtimeSettings);
        out.push({
          key: "response",
          title: "Подтверждено в ответе",
          fields: buildFields(rs.observed, !proven),
          ...(!proven ? { note: "Снимок ответа неполный." } : {}),
        });
      }
    } else {
      out.push({
        key: "response-unknown",
        title: "Подтверждено в ответе",
        fields: [],
      });
      if (
        (rs.scope === "thread" || rs.scope === "session") &&
        hasExecutionSettings(rs.observed)
      ) {
        out.push({
          key: `context-${rs.scope}`,
          title:
            rs.scope === "thread"
              ? "Снимок потока на момент хода"
              : "Снимок сессии на момент хода",
          fields: buildFields(rs.observed),
          note: "Не подтверждает параметры ответа.",
        });
      }
    }

    return out;
  });

  const panelLabel = $derived(
    runtimeSettings ? "Параметры запуска хода" : "Параметры ввода",
  );
</script>

{#if sections.length > 0}
  <button
    type="button"
    data-settings-toggle="true"
    bind:this={toggle}
    aria-expanded={open}
    aria-controls={panelId}
    aria-label={panelLabel}
    onclick={() => (open = !open)}
    class="zavod-settings-toggle inline-flex items-center justify-center gap-1 rounded-md px-1.5 py-0.5 text-xs text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary active:bg-bg-hover active:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-focus-ring cursor-pointer"
  >
    <Icon name="sliders-horizontal" size={12} class="shrink-0" />
    {#if showLabel}
      <span>Параметры</span>
    {/if}
  </button>

  {#if open}
    <div
      id={panelId}
      role="region"
      aria-label={panelLabel}
      data-testid="turn-settings-panel"
      class="order-last mt-1.5 grid w-full max-w-full min-w-0 basis-full grid-cols-[minmax(0,1fr)_auto] items-start gap-x-1 rounded-xl border border-border-default bg-bg-surface py-2.5 pr-0.5 pl-3 text-left font-sans text-[0.8125rem] leading-snug text-text-primary"
    >
      <div class="min-w-0 space-y-2.5">
        {#each sections as section, index (section.key)}
          <section
            data-settings-row={section.key}
            class={index > 0 ? "border-t border-border-subtle pt-2" : ""}
          >
            <div class="text-xs font-medium text-text-secondary">
              {section.title}
            </div>

            {#if section.fields.length > 0}
              <dl class="mt-1 space-y-0.5">
                {#each section.fields as field (field.label)}
                  <div class="flex flex-wrap items-baseline gap-x-1.5">
                    <dt class="shrink-0 text-xs text-text-secondary">
                      {field.label}:
                    </dt>
                    <dd class="min-w-0 break-words [overflow-wrap:anywhere] text-[0.8125rem] text-text-primary">
                      {field.value}
                    </dd>
                  </div>
                {/each}
              </dl>
            {:else}
              <p class="mt-0.5 text-[0.8125rem] text-text-primary">неизвестно</p>
            {/if}

            {#if section.note}
              <p class="mt-1 text-xs leading-snug text-text-secondary">
                {section.note}
              </p>
            {/if}
          </section>
        {/each}
      </div>
      <button
        type="button"
        aria-label="Закрыть параметры"
        class="sticky top-0.5 -mt-2 grid size-11 shrink-0 cursor-pointer place-items-center rounded-lg text-text-secondary hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent"
        onclick={() => {
          open = false;
          toggle?.focus({ preventScroll: true });
        }}
      >
        <Icon name="x" size={15} />
      </button>
    </div>
  {/if}
{/if}

<style>
  @media (pointer: coarse), (hover: none) {
    .zavod-settings-toggle {
      min-width: 44px;
      min-height: 44px;
      color: var(--color-text-secondary);
    }
  }
</style>
