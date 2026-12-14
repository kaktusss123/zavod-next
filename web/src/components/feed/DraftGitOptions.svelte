<script lang="ts">
  import { Popover } from "bits-ui";
  import { tick, untrack } from "svelte";
  import type { Schemas } from "../../gen/client.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import { formatProjectChipLabel } from "../../lib/projectPaths.js";
  import type { FirstSendStore } from "../../stores/firstSend.svelte.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";

  type Branches = Schemas["ProjectBranches"];
  type GitTab = "checkout" | "worktree";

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
  const syncCheckout = $derived(firstSend.syncCheckout);
  const syncWorktree = $derived(firstSend.syncWorktree);
  const storeBases = $derived(firstSend.draft.baseByProject);
  const problem = $derived(firstSend.preparationError);
  const repoPaths = $derived(paths.filter((p) => !kindByPath[p] || kindByPath[p] === "repo"));
  // Edits to the prompt, task branch, or sync flags must not reload the same branch catalogs.
  const pathKey = $derived(JSON.stringify(repoPaths));

  let catalogs = $state.raw<Record<string, Branches | null>>({});
  let refresh = $state(0);
  let open = $state(false);
  let activeTab = $state<GitTab>("checkout");
  let draftBranch = $state("");
  let pendingBases = $state<Record<string, string>>({});
  let branchError = $state<string | null>(null);
  let editing = $state("");
  let query = $state("");
  let triggerEl = $state<HTMLButtonElement | null>(null);
  let branchInputEl = $state<HTMLInputElement>();
  let searchEl = $state<HTMLInputElement>();
  let listEl = $state<HTMLDivElement>();

  $effect(() => {
    const owner = nodeId;
    const currentPathKey = pathKey;
    void refresh;
    catalogs = {};
    const pending: string[] = JSON.parse(currentPathKey);
    if (pending.length === 0) {
      open = false;
      return;
    }
    const controller = new AbortController();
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

  // Drop pending base overrides for projects that were removed from selection.
  $effect(() => {
    const allowed = new Set(paths);
    untrack(() => {
      const next = Object.fromEntries(
        Object.entries(pendingBases).filter(([p]) => allowed.has(p)),
      );
      if (Object.keys(next).length !== Object.keys(pendingBases).length) {
        pendingBases = next;
      }
      if (editing && !allowed.has(editing)) {
        editing = "";
        query = "";
      }
    });
  });

  function short(ref: string): string {
    return ref.replace(/^refs\/(heads|remotes)\//, "");
  }

  function project(path: string): string {
    return formatProjectChipLabel(path, paths);
  }

  function isRepoPath(path: string): boolean {
    const info = catalogs[path];
    if (info) return info.kind === "repo";
    return repoPaths.includes(path);
  }

  function effectiveBase(path: string): string | undefined {
    return task ? storeBases[path] : pendingBases[path];
  }

  function defaultWorktreeRef(info: Branches): string {
    if (syncWorktree) return info.upstream || "";
    return info.current ? "refs/heads/" + info.current : "";
  }

  function defaultWorktreeLabel(info: Branches): string {
    return syncWorktree ? short(info.upstream) || "Не задана" : info.current || "HEAD";
  }

  interface WorktreeRow {
    readonly path: string;
    readonly kind: "repo" | "non_repo";
    readonly status: "loading" | "error" | "continue_local" | "continue_remote" | "create";
    readonly label: string;
    readonly manual: boolean;
    readonly editable: boolean;
  }

  function buildWorktreeRow(path: string, branchName: string): WorktreeRow {
    const info = catalogs[path];
    if (!isRepoPath(path)) {
      return { path, kind: "non_repo", status: "create", label: "", manual: false, editable: false };
    }
    const ref = effectiveBase(path);
    if (!info) {
      return {
        path,
        kind: "repo",
        status: info === null ? "error" : "loading",
        label: ref ? short(ref) : "",
        manual: Boolean(ref),
        editable: false,
      };
    }
    if (branchName && info.branches.includes("refs/heads/" + branchName)) {
      return {
        path,
        kind: "repo",
        status: "continue_local",
        label: branchName,
        manual: false,
        editable: false,
      };
    }
    const remoteTask =
      Boolean(branchName) &&
      Boolean(ref?.startsWith("refs/remotes/")) &&
      ref!.split("/").slice(3).join("/") === branchName;
    const localHint = ref?.startsWith("refs/heads/") && syncWorktree ? " (лок.)" : "";
    const label = ref ? short(ref) + localHint : defaultWorktreeLabel(info);
    return {
      path,
      kind: "repo",
      status: remoteTask ? "continue_remote" : "create",
      label,
      manual: Boolean(ref),
      editable: true,
    };
  }

  const previewBranch = $derived(open && activeTab === "worktree" ? draftBranch.trim() : task);
  const worktreeRows = $derived(paths.map((p) => buildWorktreeRow(p, previewBranch)));
  const worktreeRepoRows = $derived(worktreeRows.filter((r) => r.kind === "repo"));
  const committedWorktreeRows = $derived(
    task ? paths.map((p) => buildWorktreeRow(p, task)).filter((r) => r.kind === "repo") : [],
  );

  const checkoutRepoRows = $derived.by(() =>
    paths.map((path) => {
      const info = catalogs[path];
      const repo = isRepoPath(path);
      const skipped = storeBases[path] === "skip";
      return {
        path,
        repo,
        skipped,
        loading: repo && info === undefined,
        error: repo && info === null,
        current: info?.current || "HEAD",
      };
    }),
  );

  const repoOnlyCheckoutRows = $derived(checkoutRepoRows.filter((r) => r.repo));
  const totalRepoCount = $derived(repoOnlyCheckoutRows.length);
  const activePullCount = $derived(
    repoOnlyCheckoutRows.filter((r) => !r.skipped).length,
  );
  const singleCheckoutRow = $derived(
    totalRepoCount === 1 ? repoOnlyCheckoutRows[0] : null,
  );

  const worktreeSummaryMeta = $derived.by(() => {
    if (!task || committedWorktreeRows.length === 0) return "";
    if (committedWorktreeRows.length === 1) {
      const only = committedWorktreeRows[0];
      if (only.status === "continue_local" || only.status === "continue_remote") {
        return "продолжить";
      }
      if (only.status === "loading") return "…";
      if (only.status === "error") return "ошибка";
      return only.label === "Не задана" ? "без базы" : `← ${only.label}`;
    }
    let createCount = 0;
    let continueCount = 0;
    for (const r of committedWorktreeRows) {
      if (r.status === "continue_local" || r.status === "continue_remote") continueCount += 1;
      else createCount += 1;
    }
    const parts: string[] = [];
    if (createCount > 0 && continueCount > 0) {
      parts.push(`создать ${createCount}`);
      parts.push(`продолжить ${continueCount}`);
    } else if (continueCount > 0) {
      parts.push(`продолжить ${continueCount}`);
    } else {
      parts.push(formatBaseCount(committedWorktreeRows.length));
    }
    return parts.join(" · ");
  });

  function formatBaseCount(count: number): string {
    const mod10 = count % 10;
    const mod100 = count % 100;
    if (mod10 === 1 && mod100 !== 11) return `${count} база`;
    if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} базы`;
    return `${count} баз`;
  }

  const triggerAriaLabel = $derived.by(() => {
    if (task) {
      const fetchNote = syncWorktree ? ", git fetch" : "";
      return `Worktree ${task} (${worktreeSummaryMeta}${fetchNote})`;
    }
    if (singleCheckoutRow) {
      const branchText = singleCheckoutRow.loading ? "загрузка ветки" : singleCheckoutRow.current;
      if (!syncCheckout) return `Рабочая копия ${branchText}`;
      return singleCheckoutRow.skipped
        ? `Рабочая копия ${branchText}, git pull пропущен`
        : `Рабочая копия ${branchText}, git pull --ff-only перед запуском`;
    }
    return syncCheckout
      ? `Рабочие копии: git pull --ff-only для ${activePullCount} из ${totalRepoCount} репозиториев`
      : `Рабочие копии: ${totalRepoCount} репозиториев`;
  });

  const selectedCatalog = $derived(editing ? catalogs[editing] : undefined);
  const defaultEditingRef = $derived(selectedCatalog ? defaultWorktreeRef(selectedCatalog) : "");
  const filteredBranches = $derived.by(() => {
    if (!selectedCatalog) return [];
    const q = query.trim().toLowerCase();
    return selectedCatalog.branches.filter((ref) => {
      if (defaultEditingRef && ref === defaultEditingRef) return false;
      return short(ref).toLowerCase().includes(q);
    });
  });
  const showDefaultBranchRow = $derived.by(() => {
    if (!selectedCatalog) return false;
    const q = query.trim().toLowerCase();
    if (!q) return true;
    return defaultWorktreeLabel(selectedCatalog).toLowerCase().includes(q);
  });

  function handleOpenChange(nextOpen: boolean): void {
    open = nextOpen;
    if (nextOpen) {
      editing = "";
      query = "";
      branchError = null;
      activeTab = task ? "worktree" : "checkout";
      if (task) {
        draftBranch = task;
      }
      if (activeTab === "worktree") {
        void tick().then(() => branchInputEl?.focus());
      }
    } else {
      editing = "";
      query = "";
      branchError = null;
    }
  }

  function switchTab(next: GitTab): void {
    if (activeTab === next) return;
    activeTab = next;
    branchError = null;
    editing = "";
    query = "";
    if (next === "checkout" && task) {
      // Preserve both branch name and manual base overrides locally so accidental tab switching is reversible.
      draftBranch = task;
      pendingBases = Object.fromEntries(
        Object.entries(storeBases).filter(([, ref]) => ref !== "skip"),
      );
      firstSend.setWorktreeBranch("");
    }
    if (next === "worktree") {
      void tick().then(() => branchInputEl?.focus());
    }
  }

  function openBranchEditor(path: string): void {
    editing = path;
    query = "";
    void tick().then(() => searchEl?.focus());
  }

  function closeBranchEditor(): void {
    const path = editing;
    editing = "";
    query = "";
    void tick().then(() => {
      Array.from(listEl?.querySelectorAll<HTMLButtonElement>("button[data-path]") ?? [])
        .find((button) => button.dataset.path === path)
        ?.focus();
    });
  }

  function chooseBase(ref: string): void {
    if (!editing) return;
    if (task) {
      firstSend.setProjectBase(editing, ref);
    } else if (ref) {
      pendingBases = { ...pendingBases, [editing]: ref };
    } else {
      const next = { ...pendingBases };
      delete next[editing];
      pendingBases = next;
    }
    closeBranchEditor();
  }

  function applyWorktree(): void {
    const trimmed = draftBranch.trim();
    if (!trimmed) {
      branchError = "Укажите имя ветки";
      void tick().then(() => branchInputEl?.focus());
      return;
    }
    const hadTask = Boolean(task);
    const savedPending = { ...pendingBases };
    branchError = null;
    firstSend.setWorktreeBranch(trimmed);
    if (!hadTask) {
      for (const [path, ref] of Object.entries(savedPending)) {
        if (paths.includes(path)) {
          firstSend.setProjectBase(path, ref);
        }
      }
      pendingBases = {};
    }
    open = false;
    editing = "";
    query = "";
  }

  function clearWorktree(): void {
    draftBranch = "";
    pendingBases = {};
    branchError = null;
    editing = "";
    query = "";
    firstSend.setWorktreeBranch("");
    open = false;
  }

  const messages: Record<string, string> = {
    fetch_failed: "Не удалось выполнить git fetch с сервера.",
    no_upstream: "У ветки нет отслеживаемой удалённой ветки (upstream).",
    diverged: "Локальная и удалённая ветки разошлись — fast-forward невозможен.",
    ahead: "В локальной ветке есть неопубликованные коммиты.",
    dirty: "В рабочей копии есть незавершённые изменения — git pull --ff-only невозможен.",
    base_missing: "Базовая ветка недоступна. Выберите другую.",
    remote_exists: "Ветка задачи уже есть на сервере. Продолжите её или измените имя.",
    changed: "Состояние репозитория изменилось. Проверьте ветки перед повтором.",
    update_failed: "Не удалось выполнить git pull --ff-only.",
  };
</script>

{#if totalRepoCount > 0}
  <Popover.Root {open} onOpenChange={handleOpenChange}>
    <span
      data-testid={task ? "draft-worktree-active-pill" : undefined}
      class="inline-flex max-w-full items-center rounded-[0.4375rem] border transition-colors {isPhone
        ? 'min-h-[44px]'
        : 'min-h-[1.75rem]'} {task
        ? 'border-accent/30 bg-accent/[0.08]'
        : 'border-border-subtle bg-white/[0.025] hover:border-border-default hover:bg-bg-surface'}"
    >
      <Popover.Trigger {disabled}>
        {#snippet child({ props })}
          <!-- Keep a single persistent trigger <button> across checkout <-> worktree transitions
               so bits-ui Popover.Trigger never retains a detached triggerNode/anchorNode. -->
          <Tooltip text="Worktree {task}" placement="bottom" disabled={open || !task}>
            <button
              {...props}
              bind:this={triggerEl}
              type="button"
              {disabled}
              data-testid="draft-bases"
              aria-label={triggerAriaLabel}
              class="inline-flex min-w-0 max-w-full items-center gap-1.5 text-left text-[0.75rem] leading-[1.125rem] transition-colors disabled:cursor-not-allowed disabled:opacity-50 cursor-pointer {isPhone
                ? 'min-h-[44px]'
                : 'min-h-[1.6875rem]'} {task
                ? 'rounded-l-[0.375rem] pl-2 pr-1.5 text-text-primary hover:bg-accent/[0.09]'
                : 'rounded-[0.375rem] px-2 text-text-secondary hover:text-text-primary data-[state=open]:text-text-primary'}"
            >
              <Icon
                name="git-branch"
                size={12}
                class="shrink-0 {task ? 'text-accent' : 'text-text-muted'}"
              />
              {#if task}
                <span class="max-w-[10.5rem] truncate font-mono text-[0.72rem] text-accent">
                  {task}
                </span>
                {#if worktreeSummaryMeta}
                  <span class="shrink-0 text-[0.72rem] text-text-secondary tabular-nums">
                    {worktreeSummaryMeta}
                  </span>
                {/if}
                {#if syncWorktree}
                  <span class="inline-flex shrink-0 items-center gap-0.5 font-mono text-[0.6875rem] text-status-online">
                    <Icon name="refresh-cw" size={10} />
                    <span>fetch</span>
                  </span>
                {/if}
              {:else}
                {#if singleCheckoutRow}
                  <span class="max-w-[9rem] truncate font-mono text-[0.72rem] text-text-primary">
                    {singleCheckoutRow.loading ? "…" : singleCheckoutRow.error ? "ветка" : singleCheckoutRow.current}
                  </span>
                  {#if syncCheckout && !singleCheckoutRow.skipped}
                    <span class="inline-flex shrink-0 items-center gap-0.5 font-mono text-[0.6875rem] text-status-online">
                      <Icon name="refresh-cw" size={10} />
                      <span>pull</span>
                    </span>
                  {:else if syncCheckout && singleCheckoutRow.skipped}
                    <span class="shrink-0 text-[0.6875rem] text-text-muted">без pull</span>
                  {/if}
                {:else}
                  <span class="font-mono text-[0.72rem] text-text-primary tabular-nums">
                    {syncCheckout ? `${activePullCount}/${totalRepoCount}` : `${totalRepoCount} репо`}
                  </span>
                  {#if syncCheckout}
                    <span class="inline-flex shrink-0 items-center gap-0.5 font-mono text-[0.6875rem] text-status-online">
                      <Icon name="refresh-cw" size={10} />
                      <span>pull</span>
                    </span>
                  {/if}
                {/if}
              {/if}
              <Icon name="chevron-down" size={11} class="shrink-0 text-text-muted" />
            </button>
          </Tooltip>
        {/snippet}
      </Popover.Trigger>
      {#if task}
        <Tooltip text="Убрать worktree (вернуться в рабочую копию)" placement="bottom">
          <button
            type="button"
            {disabled}
            data-testid="draft-worktree-branch-clear"
            aria-label="Убрать worktree"
            onclick={clearWorktree}
            class="inline-flex shrink-0 items-center justify-center border-l border-accent/20 rounded-r-[0.375rem] text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px] w-9'
              : 'min-h-[1.6875rem] w-6'}"
          >
            <Icon name="x" size={11} />
          </button>
        </Tooltip>
      {/if}
    </span>

    <Popover.Portal>
      <Popover.Content
        side="bottom"
        align="start"
        sideOffset={6}
        collisionPadding={8}
        avoidCollisions={true}
        sticky="always"
        aria-label="Настройки Git"
        data-testid="draft-git-popover"
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          restoreFocusWithoutTooltip(triggerEl);
        }}
        onEscapeKeydown={(event) => {
          if (editing) {
            event.preventDefault();
            closeBranchEditor();
          }
        }}
        style="z-index: var(--zavod-z-menu);"
        class="z-[var(--zavod-z-menu)] flex w-[min(410px,calc(100vw-24px))] max-h-[min(440px,var(--bits-popover-content-available-height,calc(100dvh-20px)))] flex-col gap-2.5 rounded-[0.875rem] border border-border-default bg-[#151513] p-2.5 text-xs text-text-primary shadow-[0_16px_42px_rgba(0,0,0,0.56),0_2px_6px_rgba(0,0,0,0.34)] focus:outline-none"
      >
        {#if editing}
          <div class="flex items-center gap-1.5">
            <button
              type="button"
              aria-label="Назад к настройкам Git"
              onclick={closeBranchEditor}
              class="inline-flex shrink-0 items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
                ? 'min-h-[44px] min-w-[44px]'
                : 'h-6 w-6'}"
            >
              <Icon name="arrow-left" size={14} />
            </button>
            <span class="min-w-0 truncate text-[0.8125rem] font-medium text-text-primary">
              База · {project(editing)}
            </span>
            <Tooltip text="Перечитать ветки с диска" placement="left">
              <button
                type="button"
                aria-label="Перечитать ветки с диска"
                onclick={() => refresh++}
                class="ml-auto inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] min-w-[44px]'
                  : 'h-6 w-6'}"
              >
                <Icon name="refresh-cw" size={12} />
              </button>
            </Tooltip>
          </div>

          {#if selectedCatalog === undefined}
            <div role="status" class="px-2 py-3 text-text-muted">Загрузка веток…</div>
          {:else if selectedCatalog === null}
            <div role="alert" class="flex items-center justify-between gap-2 px-2 py-2 text-status-warning">
              <span>Не удалось прочитать ветки репозитория.</span>
              <Button variant="secondary" size="xs" onclick={() => refresh++}>Повторить</Button>
            </div>
          {:else}
            <input
              bind:this={searchEl}
              bind:value={query}
              type="search"
              aria-label="Поиск ветки"
              placeholder="Поиск ветки…"
              class="min-w-0 shrink-0 rounded-lg border border-border-default bg-bg-code px-2.5 py-1.5 text-xs text-text-primary placeholder:text-text-faint focus:border-accent focus:outline-none {isPhone
                ? 'min-h-[44px] text-base'
                : 'h-8'}"
              onkeydown={(e) => {
                if (e.key === "Enter" && !e.isComposing) {
                  if (!showDefaultBranchRow && filteredBranches.length === 1) {
                    e.preventDefault();
                    chooseBase(filteredBranches[0]);
                  } else if (showDefaultBranchRow && filteredBranches.length === 0 && query.trim().length > 0) {
                    e.preventDefault();
                    chooseBase("");
                  }
                }
              }}
            />

            <div class="min-h-0 overflow-y-auto space-y-0.5">
              {#if showDefaultBranchRow}
                {@const isDefaultActive = !effectiveBase(editing)}
                <button
                  type="button"
                  class="git-row branch-option"
                  class:touch={isPhone}
                  aria-pressed={isDefaultActive}
                  onclick={() => chooseBase("")}
                >
                  <span class="min-w-0 truncate font-mono text-accent">
                    {defaultWorktreeLabel(selectedCatalog)}
                  </span>
                  <span class="git-row-meta">
                    <span>{syncWorktree ? "Отслеживаемая" : "Текущая"}</span>
                    {#if isDefaultActive}
                      <Icon name="check" size={12} class="text-accent" />
                    {/if}
                  </span>
                </button>
                {#if filteredBranches.length > 0}
                  <div class="my-1 h-px bg-border-subtle"></div>
                {/if}
              {/if}

              {#each filteredBranches as ref (ref)}
                {@const isSelected = effectiveBase(editing) === ref}
                <button
                  type="button"
                  class="git-row branch-option"
                  class:touch={isPhone}
                  aria-pressed={isSelected}
                  onclick={() => chooseBase(ref)}
                >
                  <span class="min-w-0 truncate font-mono text-text-primary">{short(ref)}</span>
                  <span class="git-row-meta">
                    <span>
                      {ref.startsWith("refs/heads/")
                        ? "Локальная"
                        : syncWorktree
                          ? "Удалённая"
                          : "Без fetch"}
                    </span>
                    {#if isSelected}
                      <Icon name="check" size={12} class="text-accent" />
                    {/if}
                  </span>
                </button>
              {:else}
                {#if !showDefaultBranchRow}
                  <div class="px-2 py-2 text-text-muted">
                    {query ? "Совпадений нет. Измените запрос." : "Веток пока нет."}
                  </div>
                {/if}
              {/each}

              {#if selectedCatalog.truncated}
                <p class="px-2 py-1.5 text-status-warning">Показана только часть известных веток.</p>
              {/if}
            </div>
          {/if}
        {:else}
          <div class="flex items-center justify-between gap-2">
            <div
              role="group"
              aria-label="Режим Git"
              class="inline-flex items-center gap-0.5 rounded-lg border border-border-subtle bg-bg-code p-0.5"
            >
              <button
                type="button"
                data-testid="draft-git-mode-checkout"
                aria-pressed={activeTab === "checkout"}
                onclick={() => switchTab("checkout")}
                class="rounded-[0.375rem] px-2.5 text-xs transition-colors cursor-pointer {isPhone
                  ? 'min-h-[38px]'
                  : 'py-1'} {activeTab === 'checkout'
                  ? 'bg-[#22221f] font-medium text-text-primary shadow-[inset_0_0_0_1px_rgba(240,236,224,0.08)]'
                  : 'text-text-muted hover:text-text-secondary'}"
              >
                Рабочая копия
              </button>
              <button
                type="button"
                data-testid="draft-git-mode-worktree"
                aria-pressed={activeTab === "worktree"}
                onclick={() => switchTab("worktree")}
                class="rounded-[0.375rem] px-2.5 text-xs transition-colors cursor-pointer {isPhone
                  ? 'min-h-[38px]'
                  : 'py-1'} {activeTab === 'worktree'
                  ? 'bg-[#22221f] font-medium text-text-primary shadow-[inset_0_0_0_1px_rgba(240,236,224,0.08)]'
                  : 'text-text-muted hover:text-text-secondary'}"
              >
                Worktree
              </button>
            </div>
            <Tooltip text="Перечитать ветки с диска" placement="left">
              <button
                type="button"
                aria-label="Перечитать ветки с диска"
                onclick={() => refresh++}
                class="inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer {isPhone
                  ? 'min-h-[44px] min-w-[44px]'
                  : 'h-7 w-7'}"
              >
                <Icon name="refresh-cw" size={12} />
              </button>
            </Tooltip>
          </div>

          {#if activeTab === "checkout"}
            <button
              type="button"
              role="switch"
              data-testid="draft-git-sync-switch"
              aria-checked={syncCheckout}
              {disabled}
              onclick={() => firstSend.setSyncRepos(!syncCheckout, "checkout")}
              class="git-switch {isPhone ? 'min-h-[44px]' : ''}"
            >
              <span class="git-switch-track" data-checked={syncCheckout ? "true" : "false"}>
                <span class="git-switch-thumb"></span>
              </span>
              <span class="text-left">
                <span class="font-mono text-text-primary">git pull --ff-only</span>
                <span class="text-text-muted"> перед запуском</span>
              </span>
            </button>

            <div class="h-px bg-border-subtle"></div>

            <div class="min-h-0 overflow-y-auto space-y-0.5">
              {#each checkoutRepoRows as row (row.path)}
                {#if !row.repo}
                  <div class="git-row static dimmed">
                    <span class="min-w-0 truncate">{project(row.path)}</span>
                    <span class="git-row-meta"><span>папка</span></span>
                  </div>
                {:else if syncCheckout && (totalRepoCount > 1 || row.skipped)}
                  <button
                    type="button"
                    class="git-row"
                    class:dimmed={row.skipped}
                    class:touch={isPhone}
                    data-path={row.path}
                    aria-pressed={!row.skipped}
                    onclick={() => firstSend.setProjectBase(row.path, row.skipped ? "" : "skip")}
                  >
                    <span class="flex min-w-0 items-center gap-2">
                      <span
                        class="inline-flex h-[15px] w-[15px] shrink-0 items-center justify-center rounded-[4px] border {row.skipped
                          ? 'border-border-default bg-bg-code'
                          : 'border-status-online bg-status-online text-[#101010]'}"
                      >
                        {#if !row.skipped}
                          <Icon name="check" size={10} strokeWidth={2.75} />
                        {/if}
                      </span>
                      <span class="min-w-0 truncate">{project(row.path)}</span>
                    </span>
                    <span class="git-row-meta">
                      <span class="font-mono text-accent">
                        {row.loading ? "…" : row.error ? "ошибка" : row.current}
                      </span>
                      {#if row.skipped}
                        <span>пропустить</span>
                      {/if}
                    </span>
                  </button>
                {:else}
                  <div class="git-row static">
                    <span class="min-w-0 truncate">{project(row.path)}</span>
                    <span class="git-row-meta">
                      <span class="font-mono text-accent">
                        {row.loading ? "…" : row.error ? "ошибка чтения" : row.current}
                      </span>
                    </span>
                  </div>
                {/if}
              {/each}
            </div>
          {:else}
            <div class="space-y-1">
              <label for="draft-wt-branch-input" class="block text-[0.6875rem] font-medium text-text-muted">
                Ветка задачи
              </label>
              <div
                class="flex items-center gap-1.5 rounded-lg border bg-bg-code px-2.5 transition-colors {branchError
                  ? 'border-status-danger'
                  : 'border-border-default focus-within:border-accent'} {isPhone
                  ? 'min-h-[44px]'
                  : 'h-9'}"
              >
                <Icon
                  name="git-branch"
                  size={13}
                  class="shrink-0 {branchError ? 'text-status-danger' : 'text-accent'}"
                />
                <input
                  id="draft-wt-branch-input"
                  bind:this={branchInputEl}
                  type="text"
                  data-testid="draft-worktree-branch-input"
                  aria-label="Ветка задачи для worktree"
                  aria-invalid={branchError ? "true" : undefined}
                  placeholder="feat/my-branch"
                  {disabled}
                  value={draftBranch}
                  oninput={(e) => {
                    draftBranch = e.currentTarget.value;
                    if (branchError && draftBranch.trim()) {
                      branchError = null;
                    }
                  }}
                  onkeydown={(e) => {
                    if (e.key === "Enter" && !e.isComposing) {
                      e.preventDefault();
                      applyWorktree();
                    }
                  }}
                  class="min-w-0 flex-1 bg-transparent font-mono text-xs text-text-primary placeholder:text-text-faint focus:outline-none disabled:opacity-50 {isPhone
                    ? 'text-base'
                    : ''}"
                />
                {#if draftBranch.length > 0}
                  <button
                    type="button"
                    aria-label="Очистить имя ветки"
                    onclick={() => {
                      draftBranch = "";
                      branchInputEl?.focus();
                    }}
                    class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-text-muted transition-colors hover:bg-bg-active hover:text-text-primary cursor-pointer"
                  >
                    <Icon name="x" size={11} />
                  </button>
                {/if}
              </div>
              {#if branchError}
                <p role="alert" data-testid="draft-worktree-branch-error" class="text-[0.72rem] text-status-danger">
                  {branchError}
                </p>
              {/if}
            </div>

            <div class="min-h-0 space-y-1">
              <span class="block text-[0.6875rem] font-medium text-text-muted">
                {worktreeRepoRows.length === 1 ? "Базовая ветка" : "Репозитории и базовые ветки"}
              </span>
              <div bind:this={listEl} class="max-h-[10.5rem] overflow-y-auto space-y-0.5">
                {#each worktreeRows as row (row.path)}
                  {#if row.kind === "non_repo"}
                    <div class="git-row static dimmed">
                      <span class="min-w-0 truncate">{project(row.path)}</span>
                      <span class="git-row-meta"><span>без worktree</span></span>
                    </div>
                  {:else}
                    <button
                      type="button"
                      class="git-row"
                      class:touch={isPhone}
                      data-path={row.path}
                      disabled={!row.editable}
                      onclick={() => openBranchEditor(row.path)}
                    >
                      <span class="min-w-0 truncate">{project(row.path)}</span>
                      <span class="git-row-meta">
                        {#if row.status === "continue_local"}
                          <span class="rounded bg-status-online-soft px-1.5 py-0.5 text-[0.6875rem] text-status-online">
                            продолжит локальную
                          </span>
                        {:else if row.status === "loading"}
                          <span>проверка…</span>
                        {:else if row.status === "error"}
                          <span class="text-status-warning">ошибка чтения</span>
                        {:else}
                          <span class="font-mono text-accent">{row.label}</span>
                          {#if row.status === "continue_remote"}
                            <span class="rounded bg-status-online-soft px-1.5 py-0.5 text-[0.6875rem] text-status-online">
                              продолжит
                            </span>
                          {:else if row.manual}
                            <span class="rounded bg-accent-soft px-1.5 py-0.5 text-[0.65rem] text-accent">
                              вручную
                            </span>
                          {/if}
                          <Icon name="chevron-right" size={13} />
                        {/if}
                      </span>
                    </button>
                  {/if}
                {/each}
              </div>
            </div>

            <div class="h-px bg-border-subtle"></div>

            <button
              type="button"
              role="switch"
              data-testid="draft-git-sync-switch"
              aria-checked={syncWorktree}
              {disabled}
              onclick={() => firstSend.setSyncRepos(!syncWorktree, "worktree")}
              class="git-switch {isPhone ? 'min-h-[44px]' : ''}"
            >
              <span class="git-switch-track" data-checked={syncWorktree ? "true" : "false"}>
                <span class="git-switch-thumb"></span>
              </span>
              <span class="text-left">
                <span class="font-mono text-text-primary">git fetch</span>
                <span class="text-text-muted"> базовых веток перед запуском</span>
              </span>
            </button>

            <div class="flex items-center justify-between gap-2 border-t border-border-subtle pt-2">
              {#if task}
                <Button
                  variant="ghost"
                  size="sm"
                  class={isPhone ? "min-h-[44px]" : ""}
                  onclick={clearWorktree}
                >
                  Убрать worktree
                </Button>
              {:else}
                <Button
                  variant="ghost"
                  size="sm"
                  class={isPhone ? "min-h-[44px]" : ""}
                  onclick={() => handleOpenChange(false)}
                >
                  Отмена
                </Button>
              {/if}
              <Button
                variant="primary"
                size="sm"
                data-testid="draft-worktree-apply"
                class={isPhone ? "min-h-[44px] px-4" : ""}
                onclick={applyWorktree}
              >
                Готово
              </Button>
            </div>
          {/if}
        {/if}
      </Popover.Content>
    </Popover.Portal>
  </Popover.Root>
{/if}

{#if firstSend.busy && firstSend.attempt?.sessionId === null && (task || syncCheckout)}
  <span role="status" class="text-xs text-text-muted">Подготовка репозиториев…</span>
{/if}

{#if problem}
  {@const info = catalogs[problem.path]}
  <div
    role="alert"
    data-testid="draft-git-preparation-error"
    class="mt-1 flex basis-full flex-col gap-2 rounded-xl border border-status-warning/35 bg-status-warning-soft px-3 py-2.5 text-xs text-status-warning [overflow-wrap:anywhere]"
  >
    <div class="flex items-start gap-2">
      <Icon name="triangle-alert" size={14} class="mt-0.5 shrink-0" />
      <div class="min-w-0 space-y-0.5">
        <div>
          <strong class="font-medium text-text-primary">{project(problem.path)}</strong> · {messages[problem.reason] ?? "Не удалось подготовить репозиторий."}
        </div>
        {#if problem.updated?.length}
          <div class="text-text-secondary">
            Уже выполнены для: {problem.updated.map(project).join(", ")}.
          </div>
        {/if}
      </div>
    </div>
    <div class="flex flex-wrap items-center gap-1.5 pl-5">
      {#if !task}
        <Button
          variant="primary"
          size="xs"
          class={isPhone ? "min-h-[44px] px-3 text-xs" : ""}
          {disabled}
          onclick={() => firstSend.setProjectBase(problem.path, "skip")}
        >
          Пропустить git pull
        </Button>
      {:else if problem.reason === "remote_exists" && problem.ref}
        <Button
          variant="primary"
          size="xs"
          class={isPhone ? "min-h-[44px] px-3 text-xs" : ""}
          {disabled}
          onclick={() => firstSend.setProjectBase(problem.path, problem.ref!)}
        >
          Продолжить {short(problem.ref)}
        </Button>
      {:else if info?.current}
        <Button
          variant="primary"
          size="xs"
          class={isPhone ? "min-h-[44px] px-3 text-xs" : ""}
          {disabled}
          onclick={() => firstSend.setProjectBase(problem.path, "refs/heads/" + info.current)}
        >
          Взять локальную {info.current}
        </Button>
        {#if info.upstream && ["ahead", "diverged"].includes(problem.reason)}
          <Button
            variant="secondary"
            size="xs"
            class={isPhone ? "min-h-[44px] px-3 text-xs" : ""}
            {disabled}
            onclick={() => firstSend.setProjectBase(problem.path, info.upstream)}
          >
            Взять {short(info.upstream)}
          </Button>
        {/if}
      {/if}
      <Button
        variant="secondary"
        size="xs"
        class={isPhone ? "min-h-[44px] px-3 text-xs" : ""}
        {disabled}
        onclick={onRetry}
      >
        Повторить запуск
      </Button>
    </div>
  </div>
{/if}

<style>
  .git-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    width: 100%;
    padding: 7px 8px;
    border-radius: 8px;
    overflow-wrap: anywhere;
    text-align: left;
    color: var(--zavod-text-primary);
    cursor: pointer;
    transition: background-color 120ms ease;
  }
  .git-row:hover:enabled {
    background: rgba(240, 236, 224, 0.06);
  }
  .git-row.branch-option[aria-pressed="true"] {
    background: var(--zavod-accent-soft);
  }
  .git-row.static,
  .git-row:disabled {
    cursor: default;
  }
  .git-row.dimmed {
    opacity: 0.56;
  }
  .git-row.touch {
    min-height: 44px;
  }
  .git-row-meta {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
    font-size: 0.72rem;
    color: var(--zavod-text-muted);
  }

  .git-switch {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 2px;
    border-radius: 6px;
    color: var(--zavod-text-secondary);
    cursor: pointer;
    transition: color 120ms ease;
  }
  .git-switch:hover:not(:disabled) {
    color: var(--zavod-text-primary);
  }
  .git-switch:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }
  .git-switch-track {
    position: relative;
    width: 28px;
    height: 16px;
    border-radius: 999px;
    background: rgba(240, 236, 224, 0.17);
    transition: background-color 150ms ease;
    flex-shrink: 0;
  }
  .git-switch-track[data-checked="true"] {
    background: var(--zavod-status-online);
  }
  .git-switch-thumb {
    position: absolute;
    top: 2px;
    left: 2px;
    width: 12px;
    height: 12px;
    border-radius: 999px;
    background: #0f0f0e;
    transition: transform 150ms cubic-bezier(0.23, 1, 0.32, 1);
  }
  .git-switch-track[data-checked="true"] .git-switch-thumb {
    transform: translateX(12px);
  }

  @media (pointer: coarse) {
    .git-row {
      min-height: 44px;
    }
  }
</style>
