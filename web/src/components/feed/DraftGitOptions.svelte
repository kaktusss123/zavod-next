<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { formatProjectChipLabel } from "../../lib/projectPaths.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";

  type Branches = Schemas["ProjectBranches"];
  interface Props {
    firstSend: FirstSendStore;
    nodeId: string;
    paths: readonly string[];
    kindByPath: Record<string, Schemas["ProjectKind"]>;
    isPhone: boolean;
    disabled: boolean;
    onRetry: () => void;
  }

  let { firstSend, nodeId, paths, kindByPath, isPhone, disabled, onRetry }: Props = $props();

  const task = $derived(firstSend.draft.worktreeBranch.trim());
  const sync = $derived(firstSend.syncRepos);
  const bases = $derived(firstSend.draft.baseByProject);
  const problem = $derived(firstSend.preparationError);
  const needsBranches = $derived(Boolean(task || sync));
  const repoPaths = $derived(paths.filter((p) => !kindByPath[p] || kindByPath[p] === "repo"));
  // Edits to the prompt or task name must not reload the same branch catalogs.
  const pathKey = $derived(JSON.stringify(repoPaths));
  let catalogs = $state.raw<Record<string, Branches | null>>({});
  let refresh = $state(0);
  let open = $state(false);
  let editing = $state("");
  let query = $state("");
  let search = $state<HTMLInputElement>();
  let list = $state<HTMLDivElement>();

  $effect(() => {
    const owner = nodeId;
    void refresh;
    catalogs = {};
    open = false;
    if (!needsBranches) return;
    const controller = new AbortController();
    const pending: string[] = JSON.parse(pathKey);
    const workers = Math.min(4, pending.length);
    async function load() {
      while (pending.length && !controller.signal.aborted) {
        const path = pending.shift()!;
        const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(12_000)]);
        const info = await firstSend.getProjectBranches(owner, path, signal).catch(() => null);
        if (controller.signal.aborted) return;
        catalogs = { ...catalogs, [path]: info };
      }
    }
    for (let i = 0; i < workers; i++) void load();
    return () => controller.abort();
  });

  function short(ref: string): string {
    return ref.replace(/^refs\/(heads|remotes)\//, "");
  }

  function project(path: string) {
    return formatProjectChipLabel(path, paths);
  }

  function preview(path: string) {
    const info = catalogs[path];
    const ref = bases[path];
    if (ref === "skip" || (info && info.kind !== "repo") || !repoPaths.includes(path))
      return { path, action: "Пропустить", label: "", editable: false };
    if (!info)
      return { path, action: info === null ? "Ошибка чтения" : "Проверка…", label: ref ? short(ref) : "", editable: false };
    if (!task)
      return { path, action: "Обновить", label: info.current || "HEAD", editable: false };
    if (info.branches.includes("refs/heads/" + task))
      return { path, action: "Продолжить", label: task, editable: false };
    const remoteTask = ref?.startsWith("refs/remotes/") && ref.split("/").slice(3).join("/") === task;
    const defaultLabel = sync ? short(info.upstream) : info.current || "HEAD";
    const localHint = ref?.startsWith("refs/heads/") && sync ? " (локально)" : "";
    const label = ref ? short(ref) + localHint : defaultLabel || "Не задана";
    return { path, action: remoteTask ? "Продолжить" : "Создать", label, editable: true };
  }

  const rows = $derived(paths.map(preview));
  const single = $derived(rows.length === 1 ? rows[0] : null);
  const summary = $derived.by(() => {
    if (single) {
      if (!single.label) return single.action;
      if (single.label === "Не задана") return "База не задана";
      return (single.action === "Создать" ? "От" : single.action) + " " + single.label;
    }
    const counts: Record<string, number> = {};
    for (const { action } of rows) counts[action] = (counts[action] ?? 0) + 1;
    const parts = Object.entries(counts).map(([action, n]) => action + " " + n);
    const exceptions = rows.filter((row) => row.editable && bases[row.path]).length;
    if (exceptions) parts.push("Вручную " + exceptions);
    return parts.join(" · ");
  });
  const selected = $derived(catalogs[editing]);
  const matches = $derived(
    selected?.branches.filter((ref) => short(ref).toLowerCase().includes(query.trim().toLowerCase())) ?? [],
  );

  function edit(path: string) {
    editing = path;
    query = "";
    void tick().then(() => search?.focus());
  }

  function finish() {
    if (single) open = false;
    else {
      const path = editing;
      editing = "";
      void tick().then(() => Array.from(list?.querySelectorAll("button") ?? [])
        .find((button) => button.dataset.path === path)?.focus());
    }
  }

  function choose(ref: string) {
    firstSend.setProjectBase(editing, ref);
    finish();
  }

  const messages: Record<string, string> = {
    fetch_failed: "Не удалось получить изменения с сервера.",
    no_upstream: "У ветки нет отслеживаемой удалённой ветки.",
    diverged: "История локальной и удалённой веток разошлась.",
    ahead: "В локальной ветке есть неопубликованные коммиты.",
    dirty: "В рабочей копии есть незавершённые изменения.",
    base_missing: "База недоступна. Выберите другую ветку.",
    remote_exists: "Ветка задачи есть на сервере. Продолжите её или измените имя.",
    changed: "Состояние репозитория изменилось. Проверьте ветки перед повтором.",
    update_failed: "Не удалось обновить рабочую копию.",
  };
</script>

<div class="flex w-full min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs">
  {#if needsBranches}
    <Popover.Root
      {open}
      onOpenChange={(value) => {
        open = value;
        edit(value && single?.editable ? single.path : "");
      }}
    >
      <Popover.Trigger
        {disabled}
        data-testid="draft-bases"
        aria-label={(task ? "Базы веток" : "Обновление проектов") + " · " + summary}
        class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-[#3f3f3f] bg-[#262626] px-2 py-1 text-left text-[#ededed] hover:border-[#555555] focus-visible:outline-2 focus-visible:outline-[#9ebce3] disabled:opacity-50 cursor-pointer {isPhone ? 'min-h-[44px]' : 'min-h-7'}"
      >
        <Icon name="git-branch" size={12} class="text-[#9ebce3]" />
        <span class="min-w-0 break-words [overflow-wrap:anywhere] tabular-nums">{summary}</span>
        <Icon name="chevron-down" size={12} />
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          align="start"
          sideOffset={6}
          collisionPadding={8}
          aria-label={task ? "Базы веток" : "Обновление проектов"}
          onEscapeKeydown={(event) => {
            if (editing && !single) {
              event.preventDefault();
              finish();
            }
          }}
          class="z-[var(--zavod-z-menu)] flex w-[min(420px,calc(100vw-24px))] max-h-[min(400px,var(--bits-popover-content-available-height,calc(100dvh-16px)))] flex-col rounded-xl border border-[#383838] bg-[#151515] p-2 text-xs text-[#ededed] focus:outline-none"
        >
          {#if editing && selected}
            <div class="flex items-center gap-2 px-1 pb-2">
              {#if !single}
                <Button variant="ghost" aria-label="К проектам" onclick={finish} class={isPhone ? "min-h-11" : ""}><Icon name="arrow-left" size={14} /></Button>
              {/if}
              <span class="min-w-0 break-words [overflow-wrap:anywhere]">База · {project(editing)}</span>
              <Button variant="ghost" class="ml-auto shrink-0 {isPhone ? 'min-h-11' : ''}" onclick={() => refresh++}>Перечитать</Button>
            </div>
            <input
              bind:this={search}
              bind:value={query}
              type="search"
              aria-label="Поиск ветки"
              placeholder="Поиск ветки"
              class="mb-1 min-w-0 shrink-0 rounded-lg border border-[#393939] bg-[#1e1e1e] px-3 py-2 focus:outline-2 focus:outline-[#9ebce3] {isPhone ? 'min-h-11 text-base' : ''}"
              onkeydown={(e) => {
                if (e.key === "Enter" && !e.isComposing && matches.length === 1) {
                  e.preventDefault();
                  choose(matches[0]);
                }
              }}
            />
            <div class="min-h-0 overflow-y-auto">
              {#if !query}
                <button type="button" class="option" class:touch={isPhone} aria-pressed={!bases[editing]} onclick={() => choose("")}>
                  <span>{sync ? "Отслеживаемая" : "Текущая"}</span>
                  <span class="font-mono">{sync ? short(selected.upstream) || "Не задана" : selected.current || "HEAD"}</span>
                </button>
              {/if}
              {#each matches as ref (ref)}
                <button type="button" class="option" class:touch={isPhone} aria-pressed={bases[editing] === ref} onclick={() => choose(ref)}>
                  <span class="font-mono">{short(ref)}</span>
                  <span class="muted">{ref.startsWith("refs/heads/") ? "Локальная" : sync ? "Удалённая" : "Без обновления"}</span>
                </button>
              {:else}
                <div class="p-2 text-[#b2b2ab]">{query ? "Совпадений нет. Измените запрос." : "Веток пока нет."}</div>
              {/each}
              {#if selected.truncated}
                <p class="p-2 text-status-warning">Показана только часть известных веток.</p>
              {/if}
            </div>
          {:else}
            <div class="flex items-center justify-between gap-2 p-1">
              <span>{task ? "Базы по проектам" : "Рабочие копии"}</span>
              <Button variant="ghost" class={isPhone ? "min-h-11" : ""} onclick={() => refresh++}>Перечитать</Button>
            </div>
            <div bind:this={list} class="min-h-0 overflow-y-auto">
              {#each rows as row (row.path)}
                <button
                  type="button"
                  class="option project-row"
                  class:touch={isPhone}
                  disabled={!row.editable && (task !== "" || catalogs[row.path]?.kind !== "repo")}
                  aria-pressed={!task && catalogs[row.path]?.kind === "repo" ? !bases[row.path] : undefined}
                  data-path={row.path}
                  onclick={() => task ? edit(row.path) : firstSend.setProjectBase(row.path, bases[row.path] ? "" : "skip")}
                >
                  <span>{project(row.path)}</span>
                  <span class="font-mono text-[#9ebce3]">{row.label}</span>
                  <span class="muted">{row.action}</span>
                  {#if row.editable}<Icon name="chevron-right" size={13} />
                  {:else if !task && !bases[row.path] && catalogs[row.path]?.kind === "repo"}
                    <Icon name="check" size={13} />
                  {/if}
                </button>
              {/each}
            </div>
          {/if}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  {/if}
  <label class="inline-flex cursor-pointer items-center gap-1.5 hover:text-[#ededed] {isPhone ? 'min-h-11' : 'min-h-7'}">
    <input
      type="checkbox"
      class="size-3.5 accent-[#9ebce3]"
      checked={sync}
      {disabled}
      onchange={(e) => firstSend.setSyncRepos(e.currentTarget.checked)}
    />
    {task ? "Обновить базы перед запуском" : "Обновить рабочие копии перед запуском"}
  </label>
  {#if firstSend.busy && firstSend.attempt?.sessionId === null && needsBranches}
    <span role="status">Подготовка репозиториев…</span>
  {/if}
  {#if problem}
    {@const info = catalogs[problem.path]}
    <div role="alert" class="flex w-full flex-wrap items-center gap-2 py-1 text-status-warning [overflow-wrap:anywhere] [&_button]:h-auto [&_button]:min-h-7 [&_button]:max-w-full {isPhone ? '[&_button]:min-h-11' : ''}">
      <span class="w-full">{project(problem.path)} · {messages[problem.reason] ?? "Не удалось подготовить репозиторий."}</span>
      {#if problem.updated?.length}
        <span class="w-full">Уже обновлены: {problem.updated.map(project).join(", ")}.</span>
      {/if}
      <Button {disabled} onclick={onRetry}>Повторить запуск</Button>
      {#if !task}
        <Button {disabled} onclick={() => firstSend.setProjectBase(problem.path, "skip")}>Пропустить обновление</Button>
      {:else if problem.reason === "remote_exists" && problem.ref}
        <Button {disabled} onclick={() => firstSend.setProjectBase(problem.path, problem.ref!)}>Продолжить {short(problem.ref)}</Button>
      {:else if info?.current}
        <Button {disabled} onclick={() => firstSend.setProjectBase(problem.path, "refs/heads/" + info.current)}>Взять локальную {info.current}</Button>
        {#if info.upstream && ["ahead", "diverged"].includes(problem.reason)}
          <Button {disabled} onclick={() => firstSend.setProjectBase(problem.path, info.upstream)}>Взять {short(info.upstream)}</Button>
        {/if}
      {/if}
    </div>
  {/if}
</div>

<style>
  .option {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    width: 100%;
    padding: 8px;
    border-radius: 6px;
    overflow-wrap: anywhere;
    text-align: left;
    cursor: pointer;
  }
  .option:hover:enabled { background: #2a2a2a; }
  .option:focus-visible { outline: 2px solid #9ebce3; outline-offset: -2px; }
  .option[aria-pressed="true"] { background: #293747; }
  .project-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1.6fr) 6.25em 13px;
  }
  .option.touch { min-height: 44px; }
  .option:disabled { cursor: default; }
  .muted { color: #b2b2ab; flex-shrink: 0; }
  @media (pointer: coarse) { .option { min-height: 44px; } }
</style>
