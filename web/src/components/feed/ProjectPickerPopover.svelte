<script lang="ts">
  import { Dialog, Popover } from "bits-ui";
  import { tick, untrack, type Snippet } from "svelte";
  import type { ProjectCloneJob, Schemas } from "../../gen/client.js";
  import { ApiError } from "../../lib/api.js";
  import {
    deriveCloneFolderName,
    formatCloneProjectError,
    isLikelyGitCloneUrl,
    parentDirectoryOfPath,
    type FormattedCloneError,
  } from "../../lib/cloneUrl.js";
  import type {
    CloneAttachIntent,
    ProjectClonesStore,
  } from "../../stores/projectClones.svelte.js";
  type ProjectKind = Schemas["ProjectKind"];
  import {
    formatProjectBasenameDisplay,
    formatProjectsSummary,
    hasDuplicateProjectBasename,
  } from "../../lib/firstSendTarget.js";
  import { restoreFocusWithoutTooltip } from "../../lib/focus.js";
  import type {
    DirectoryEntry,
    DirectoryListing,
    KnownProjectsEntry,
    ProjectCatalogItem,
  } from "../../lib/knownProjectsCatalog.svelte.js";
  import {
    buildDirectoryBreadcrumbs,
    countTrailingWhitespace,
    formatCompactProjectPath,
    isPathInputQuery,
    matchesProjectSearch,
    normalizePathForManualAdd,
    parsePathQuery,
    reduceCoveredProjectPaths,
  } from "../../lib/projectPaths.js";
  import Button from "../ui/Button.svelte";
  import Icon from "../ui/Icon.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import ProjectCloneJobCard from "./ProjectCloneJobCard.svelte";

  interface Props {
    open?: boolean;
    mode?: "draft" | "session";
    nodeId: string | null;
    sessionId?: string | null;
    nodeDisplayName: string;
    selectedPaths: readonly string[];
    pendingPaths?: readonly string[];
    catalog: KnownProjectsEntry;
    projectClones?: ProjectClonesStore;
    mutationError?: string | null;
    disabled: boolean;
    disabledReason?: string;
    isPhone?: boolean;
    popoverAlign?: "start" | "end";
    popoverSideOffset?: number;
    testIdPrefix?: string;
    triggerSnippet?: Snippet<
      [Record<string, unknown>, (el: HTMLButtonElement | null) => void]
    >;
    onLoadCatalog: (nodeId: string) => void;
    onListDirectories?: (
      nodeId: string,
      path?: string,
      includeHidden?: boolean,
    ) => Promise<DirectoryListing>;
    onCloneProject?: (
      nodeId: string,
      request: Schemas["CloneProjectRequest"],
      signal?: AbortSignal,
    ) => Promise<ProjectCatalogItem>;
    onTogglePath: (
      path: string,
      nextSelected: boolean,
    ) => boolean | void | Promise<boolean | void>;
    onClearAll?: () => void;
  }

  let {
    open = $bindable(false),
    mode = "draft",
    nodeId,
    sessionId = null,
    nodeDisplayName,
    selectedPaths,
    pendingPaths = [],
    catalog,
    projectClones,
    mutationError = null,
    disabled,
    disabledReason,
    isPhone = false,
    popoverAlign = "start",
    popoverSideOffset = 6,
    testIdPrefix = "draft-projects",
    triggerSnippet,
    onLoadCatalog,
    onListDirectories,
    onCloneProject,
    onTogglePath,
    onClearAll,
  }: Props = $props();

  type ListRowItem =
    | {
        readonly rowType: "catalog";
        readonly path: string;
        readonly name: string;
        readonly kind: ProjectKind;
        readonly exists: boolean;
        readonly section: "selected" | "recent" | "discovered";
      }
    | {
        readonly rowType: "dir";
        readonly entry: DirectoryEntry;
      }
    | {
        readonly rowType: "manual";
        readonly raw: string;
        readonly normalizedPath: string | null;
        readonly validationError: string | null;
      };

  let triggerEl = $state<HTMLButtonElement | null>(null);
  let inputEl = $state<HTMLInputElement | null>(null);
  let cloneUrlInputEl = $state<HTMLInputElement | null>(null);
  let cloneErrorEl = $state<HTMLDivElement | null>(null);
  let listEl = $state<HTMLDivElement | null>(null);
  let selectedDrawerEl = $state<HTMLDivElement | null>(null);

  let query = $state("");
  let pathError = $state<string | null>(null);
  let expandedSelected = $state(false);
  let browseMode = $state(false);
  let cloneMode = $state(false);
  let cloneUrl = $state("");
  let cloneTargetDir = $state("");
  let cloneFolderName = $state("");
  let cloneLoading = $state(false);
  let cloneError = $state<FormattedCloneError | null>(null);
  let cloneActionError = $state<string | null>(null);
  let cloneRequestSeq = 0;
  let cloneAbortController: AbortController | null = null;
  let preferredPopoverSide = $state<"top" | "bottom">("bottom");
  let userExitedBrowse = $state(false);
  let browseIncludeHidden = $state(false);
  let activeIndex = $state(0);

  let dirListing = $state<DirectoryListing | null>(null);
  let dirLoading = $state(false);
  let dirError = $state<string | null>(null);
  let lastDirRequestPath = $state<string | undefined>(undefined);
  let dirRequestSeq = 0;
  let inFlightDirKey: string | null = null;
  let pathDebounceTimer: ReturnType<typeof setTimeout> | null = null;
  let dirCache: Record<string, DirectoryListing> = Object.create(null);

  let lastNodeId = $state<string | null>(null);
  let restoreFocusOnClose = false;

  const canBrowseFs = $derived(
    Boolean(catalog.supportsFsBrowse && onListDirectories),
  );
  const canClone = $derived(
    Boolean(
      (projectClones || onCloneProject) &&
        nodeId &&
        !disabled &&
        (catalog.supportsFsBrowse || !catalog.loaded),
    ),
  );
  const cloneJobs = $derived(projectClones ? projectClones.getJobs(nodeId) : []);
  const runningCloneCount = $derived(
    cloneJobs.filter((job) => job.state === "running").length,
  );
  const cloneNodeOffline = $derived(
    projectClones ? projectClones.isNodeOffline(nodeId) : false,
  );
  const pathMode = $derived(isPathInputQuery(query));
  const queryLooksLikeGitUrl = $derived(
    !cloneMode && !pathMode && canClone && isLikelyGitCloneUrl(query),
  );
  const cloneDerivedFolder = $derived(deriveCloneFolderName(cloneUrl));
  const cloneRootChips = $derived(
    catalog.roots.filter((r) => r.path !== "/").slice(0, 5),
  );
  const cloneResolvedTargetFull = $derived.by<string | null>(() => {
    const raw = cloneTargetDir.trim();
    const home = catalog.homeDir;
    if (!raw) {
      if (home) {
        const cleanHome = home.replace(/\/+$/, "");
        const stdNames = ["repos", "projects", "Projects", "work", "code", "src", "dev", "workspace"];
        for (const name of stdNames) {
          const match = catalog.roots.find((r) => r.path === `${cleanHome}/${name}`);
          if (match) return match.path;
        }
        return `${cleanHome}/repos`;
      }
      const fallbackRoot = catalog.roots.find((r) => r.path !== "/");
      return fallbackRoot ? fallbackRoot.path : null;
    }
    if (raw === "~" && home) return home;
    if (raw.startsWith("~/") && home) {
      return `${home.replace(/\/+$/, "")}${raw.slice(1)}`;
    }
    return raw.replace(/\/+$/, "") || "/";
  });
  const cloneEffectiveFolder = $derived(
    cloneFolderName.trim() || cloneDerivedFolder || "",
  );
  const cloneDestinationFullPath = $derived.by<string | null>(() => {
    if (!cloneResolvedTargetFull || !cloneEffectiveFolder) return null;
    const base =
      cloneResolvedTargetFull === "/"
        ? ""
        : cloneResolvedTargetFull.replace(/\/+$/, "");
    return `${base}/${cloneEffectiveFolder}`;
  });
  const cloneDestinationPreview = $derived(
    cloneDestinationFullPath
      ? formatCompactProjectPath(cloneDestinationFullPath, catalog.homeDir)
      : null,
  );
  const matchingRunningClone = $derived.by<ProjectCloneJob | null>(() => {
    if (!cloneDestinationFullPath || cloneJobs.length === 0) return null;
    return (
      cloneJobs.find(
        (job) =>
          job.state === "running" &&
          job.destination === cloneDestinationFullPath,
      ) ?? null
    );
  });
  const parsedPath = $derived(pathMode ? parsePathQuery(query) : null);
  const pendingSet = $derived(new Set(pendingPaths));

  const reduced = $derived(
    mode === "draft"
      ? reduceCoveredProjectPaths(selectedPaths)
      : { effective: [...selectedPaths], covered: [] },
  );
  const coveredMap = $derived(
    new Map(reduced.covered.map((entry) => [entry.path, entry.coveredBy])),
  );

  const recoveryParentPath = $derived.by<string | null>(() => {
    const raw = lastDirRequestPath;
    if (!raw) return null;
    const home = catalog.homeDir;
    let expanded = raw;
    if (raw === "~" && home) {
      expanded = home;
    } else if (raw.startsWith("~/") && home) {
      const cleanHome = home.length > 1 && home.endsWith("/") ? home.slice(0, -1) : home;
      expanded = `${cleanHome}${raw.slice(1)}`;
    }
    if (!expanded.startsWith("/") || expanded === "/") return null;
    const trimmed =
      expanded.length > 1 && expanded.endsWith("/") ? expanded.slice(0, -1) : expanded;
    const idx = trimmed.lastIndexOf("/");
    if (idx < 0) return null;
    return idx === 0 ? "/" : trimmed.slice(0, idx);
  });

  function clearPathDebounce(): void {
    if (pathDebounceTimer !== null) {
      clearTimeout(pathDebounceTimer);
      pathDebounceTimer = null;
    }
  }

  function abortInFlightClone(): void {
    cloneRequestSeq += 1;
    if (cloneAbortController) {
      cloneAbortController.abort();
      cloneAbortController = null;
    }
    cloneLoading = false;
  }

  function updatePreferredPopoverSide(): void {
    if (isPhone || !triggerEl || typeof window === "undefined") {
      preferredPopoverSide = "bottom";
      return;
    }
    const rect = triggerEl.getBoundingClientRect();
    const spaceAbove = rect.top;
    const spaceBelow = window.innerHeight - rect.bottom;
    preferredPopoverSide = spaceAbove > spaceBelow && spaceBelow < 430 ? "top" : "bottom";
  }

  $effect(() => {
    return () => {
      abortInFlightClone();
    };
  });

  // Reset transient picker state when switching nodes.
  $effect(() => {
    const currentNodeId = nodeId;
    if (currentNodeId !== lastNodeId) {
      lastNodeId = currentNodeId;
      clearPathDebounce();
      abortInFlightClone();
      open = false;
      query = "";
      pathError = null;
      expandedSelected = false;
      browseMode = false;
      cloneMode = false;
      cloneUrl = "";
      cloneTargetDir = "";
      cloneFolderName = "";
      cloneError = null;
      cloneActionError = null;
      userExitedBrowse = false;
      browseIncludeHidden = false;
      activeIndex = 0;
      dirListing = null;
      dirLoading = false;
      dirError = null;
      lastDirRequestPath = undefined;
      inFlightDirKey = null;
      dirRequestSeq += 1;
      dirCache = Object.create(null);
    }
  });

  // Initialize state and load catalog when opened.
  let wasOpen = false;
  $effect(() => {
    const isOpen = open;
    if (isOpen && !wasOpen) {
      clearPathDebounce();
      abortInFlightClone();
      updatePreferredPopoverSide();
      query = "";
      pathError = null;
      expandedSelected = false;
      browseMode = false;
      cloneMode = false;
      cloneUrl = "";
      cloneTargetDir = "";
      cloneFolderName = "";
      cloneError = null;
      cloneActionError = null;
      userExitedBrowse = false;
      browseIncludeHidden = false;
      activeIndex = 0;
      dirListing = null;
      dirLoading = false;
      dirError = null;
      lastDirRequestPath = undefined;
      inFlightDirKey = null;
      dirCache = Object.create(null);
      restoreFocusOnClose = false;
      untrack(() => {
        if (nodeId && !catalog.loading && (!catalog.loaded || catalog.error)) {
          onLoadCatalog(nodeId);
        }
        if (nodeId && projectClones) {
          void projectClones.refreshNode(nodeId);
        }
      });
      void tick().then(() => {
        inputEl?.focus();
      });
    } else if (!isOpen && wasOpen) {
      clearPathDebounce();
      abortInFlightClone();
      inFlightDirKey = null;
      dirRequestSeq += 1;
      dirCache = Object.create(null);
    }
    wasOpen = isOpen;
  });

  // On a fresh/empty node with FS discovery, enter inline FS browse at $HOME automatically.
  $effect(() => {
    if (
      open &&
      !cloneMode &&
      !browseMode &&
      !userExitedBrowse &&
      !pathMode &&
      canBrowseFs &&
      catalog.loaded &&
      !catalog.loading &&
      !catalog.error &&
      catalog.recent.length === 0 &&
      catalog.discovered.length === 0 &&
      selectedPaths.length === 0
    ) {
      untrack(() => {
        enterBrowseMode(catalog.homeDir ?? undefined);
      });
    }
  });

  // Fetch directory listing reactively while typing a valid `/` or `~` path on capable nodes
  // (debounced on cache misses, deduplicated for in-flight requests, immediate on cache hit).
  $effect(() => {
    if (!open || !pathMode || !canBrowseFs || !nodeId || !parsedPath) {
      untrack(() => {
        clearPathDebounce();
        if (inFlightDirKey === null) {
          dirLoading = false;
        }
        if (
          open &&
          browseMode &&
          canBrowseFs &&
          !dirListing &&
          !dirError &&
          inFlightDirKey === null
        ) {
          void loadDirectory(
            lastDirRequestPath ?? resolveSmartInitialBrowseDir(),
            browseIncludeHidden,
          );
        }
      });
      return;
    }
    const targetDir = parsedPath.dirPath;
    const includeHidden = parsedPath.includeHidden;
    if (targetDir === null) {
      untrack(() => {
        clearPathDebounce();
        dirRequestSeq += 1;
        inFlightDirKey = null;
        dirListing = null;
        dirLoading = false;
        dirError = null;
      });
      return;
    }
    const cacheKey = `${nodeId}::${targetDir}::${includeHidden ? "1" : "0"}`;
    const cached = untrack(() => dirCache[cacheKey]);
    if (cached) {
      untrack(() => {
        clearPathDebounce();
        void loadDirectory(targetDir, includeHidden);
      });
      return;
    }
    if (untrack(() => inFlightDirKey === cacheKey)) {
      return;
    }
    untrack(() => {
      clearPathDebounce();
      dirListing = null;
      dirError = null;
      dirLoading = true;
    });
    const timer = setTimeout(() => {
      pathDebounceTimer = null;
      void loadDirectory(targetDir, includeHidden, true);
    }, 120);
    pathDebounceTimer = timer;
    return () => {
      clearTimeout(timer);
      if (pathDebounceTimer === timer) {
        pathDebounceTimer = null;
      }
    };
  });

  // Catalog rows for search/default view.
  const catalogSections = $derived.by(() => {
    const recentPaths = new Set(catalog.recent.map((item) => item.path));
    const discoveredPaths = new Set(catalog.discovered.map((item) => item.path));

    const customSelected: ProjectCatalogItem[] = selectedPaths
      .filter((p) => !recentPaths.has(p) && !discoveredPaths.has(p))
      .map((p) => ({
        path: p,
        name: formatProjectBasenameDisplay(p),
        kind: "dir",
        exists: true,
      }));

    const filterItem = (item: ProjectCatalogItem) =>
      matchesProjectSearch(item.path, query, catalog.homeDir);

    const selectedItems = customSelected.filter(filterItem);
    const recentItems = catalog.recent.filter(filterItem);
    const discoveredItems = catalog.discovered.filter(filterItem);
    const allCatalogPaths = [
      ...customSelected.map((i) => i.path),
      ...catalog.recent.map((i) => i.path),
      ...catalog.discovered.map((i) => i.path),
    ];

    return {
      selectedItems,
      recentItems,
      discoveredItems,
      allCatalogPaths,
      totalCount:
        selectedItems.length + recentItems.length + discoveredItems.length,
    };
  });

  // Filtered directory entries in path mode or browse mode.
  const visibleDirEntries = $derived.by<readonly DirectoryEntry[]>(() => {
    if (!dirListing) return [];
    const rawNeedle =
      pathMode && parsedPath ? parsedPath.leafFilter : query.trim();
    const needle = rawNeedle.toLowerCase();
    if (!needle) return dirListing.entries;
    const prefixMatches: DirectoryEntry[] = [];
    const substringMatches: DirectoryEntry[] = [];
    for (const entry of dirListing.entries) {
      const lower = entry.name.toLowerCase();
      if (lower.startsWith(needle)) {
        prefixMatches.push(entry);
      } else if (lower.includes(needle)) {
        substringMatches.push(entry);
      }
    }
    return [...prefixMatches, ...substringMatches];
  });

  // Flat list of keyboard-navigable rows in the current view.
  const flatRows = $derived.by<readonly ListRowItem[]>(() => {
    if (pathMode) {
      const rows: ListRowItem[] = [];
      if (canBrowseFs) {
        for (const entry of visibleDirEntries) {
          rows.push({ rowType: "dir", entry });
        }
      }
      const norm = normalizePathForManualAdd(query, catalog.homeDir);
      const exactDirMatch =
        norm.ok && rows.some((r) => r.rowType === "dir" && r.entry.path === norm.path);
      if (!exactDirMatch && query.trim().length > 0) {
        rows.push({
          rowType: "manual",
          raw: query,
          normalizedPath: norm.ok ? norm.path : null,
          validationError: norm.ok ? null : norm.reason,
        });
      }
      return rows;
    }

    if (browseMode) {
      return visibleDirEntries.map((entry) => ({ rowType: "dir", entry }));
    }

    const rows: ListRowItem[] = [];
    for (const item of catalogSections.selectedItems) {
      rows.push({
        rowType: "catalog",
        path: item.path,
        name: item.name,
        kind: item.kind,
        exists: item.exists,
        section: "selected",
      });
    }
    for (const item of catalogSections.recentItems) {
      rows.push({
        rowType: "catalog",
        path: item.path,
        name: item.name,
        kind: item.kind,
        exists: item.exists,
        section: "recent",
      });
    }
    for (const item of catalogSections.discoveredItems) {
      rows.push({
        rowType: "catalog",
        path: item.path,
        name: item.name,
        kind: item.kind,
        exists: item.exists,
        section: "discovered",
      });
    }
    return rows;
  });

  // Clamp active highlight whenever visible rows change.
  $effect(() => {
    const count = flatRows.length;
    if (count === 0) {
      activeIndex = -1;
    } else if (activeIndex < 0 || activeIndex >= count) {
      activeIndex = 0;
    }
  });

  const breadcrumbs = $derived(
    dirListing
      ? buildDirectoryBreadcrumbs(dirListing.currentPath, catalog.homeDir ?? dirListing.homeDir)
      : [],
  );

  function setTriggerRef(el: HTMLButtonElement | null): void {
    triggerEl = el;
  }

  function resolveSmartInitialBrowseDir(): string | undefined {
    const firstExistingRecent = catalog.recent.find((item) => item.exists);
    if (firstExistingRecent) {
      const idx = firstExistingRecent.path.lastIndexOf("/");
      if (idx > 0) {
        const parent = firstExistingRecent.path.slice(0, idx);
        if (parent && parent !== "/") return parent;
      }
    }
    const devRoot = catalog.roots.find(
      (r) => r.path !== "/" && r.path !== catalog.homeDir,
    );
    if (devRoot) return devRoot.path;
    return catalog.homeDir ?? undefined;
  }

  function enterBrowseMode(initialPath?: string): void {
    if (!canBrowseFs) return;
    browseMode = true;
    pathError = null;
    if (pathMode) query = "";
    const target = initialPath ?? resolveSmartInitialBrowseDir();
    void loadDirectory(target, browseIncludeHidden);
  }

  function exitBrowseMode(): void {
    browseMode = false;
    userExitedBrowse = true;
    dirError = null;
    activeIndex = 0;
    void tick().then(() => inputEl?.focus());
  }

  function resolveDefaultCloneTarget(): string {
    if (browseMode && dirListing?.currentPath) {
      return formatCompactProjectPath(dirListing.currentPath, catalog.homeDir);
    }
    const home = catalog.homeDir;
    const devRoot = catalog.roots.find((r) => r.path !== "/" && r.path !== home);
    if (devRoot) {
      return formatCompactProjectPath(devRoot.path, home);
    }
    // On a fresh node without an existing dev root, leave blank so backend
    // uses/creates the default ~/repos directory cleanly without 404.
    return "";
  }

  function currentCloneAttachIntent(targetNodeId: string): CloneAttachIntent | undefined {
    if (mode === "session") {
      if (!sessionId) return undefined;
      return { mode: "session", nodeId: targetNodeId, sessionId };
    }
    return { mode: "draft", nodeId: targetNodeId };
  }

  function enterCloneMode(
    prefillUrl = "",
    prefillTargetDir?: string,
    prefillFolderName = "",
  ): void {
    if (!canClone) return;
    abortInFlightClone();
    cloneMode = true;
    cloneError = null;
    cloneUrl = prefillUrl.trim();
    cloneFolderName = prefillFolderName.trim();
    cloneTargetDir =
      prefillTargetDir !== undefined
        ? formatCompactProjectPath(prefillTargetDir, catalog.homeDir)
        : resolveDefaultCloneTarget();
    pathError = null;
    void tick().then(() => cloneUrlInputEl?.focus());
  }

  function exitCloneMode(): void {
    abortInFlightClone();
    cloneMode = false;
    cloneError = null;
    void tick().then(() => inputEl?.focus());
  }

  function customFolderForJob(job: ProjectCloneJob): string {
    const derived = deriveCloneFolderName(job.url);
    return derived && derived === job.folderName ? "" : job.folderName;
  }

  async function handleStopCloneJob(job: ProjectCloneJob): Promise<void> {
    if (!nodeId || !projectClones) return;
    cloneActionError = null;
    try {
      await projectClones.cancelOrDismiss(nodeId, job.id);
      if (open) {
        enterCloneMode(
          job.url,
          parentDirectoryOfPath(job.destination),
          customFolderForJob(job),
        );
      }
    } catch (err) {
      cloneActionError = formatCloneProjectError(err, job.destination).message;
    }
  }

  function handleDismissCloneJob(job: ProjectCloneJob): void {
    if (!nodeId || !projectClones) return;
    cloneActionError = null;
    void projectClones.cancelOrDismiss(nodeId, job.id).catch((err) => {
      cloneActionError = formatCloneProjectError(err, job.destination).message;
    });
  }

  function handleAttachFromCloneJob(path: string, job: ProjectCloneJob): void {
    if (!path || disabled) return;
    if (!isPathSelected(path)) {
      onTogglePath(path, true);
    }
    if (nodeId && projectClones) {
      void projectClones.cancelOrDismiss(nodeId, job.id).catch(() => {
        // Best-effort dismissal after attaching; ignore 404/TTL expiry.
      });
    }
    cloneMode = false;
    cloneError = null;
  }

  async function handleRetryCloneJob(job: ProjectCloneJob): Promise<void> {
    if (!nodeId || !projectClones || cloneLoading) return;
    const reqNodeId = nodeId;
    const seq = ++cloneRequestSeq;
    const targetDir = parentDirectoryOfPath(job.destination);
    const req: Schemas["CloneProjectRequest"] = {
      url: job.url,
      ...(targetDir ? { targetDir } : {}),
      ...(job.folderName ? { folderName: job.folderName } : {}),
    };
    cloneLoading = true;
    cloneActionError = null;
    try {
      await projectClones.startClone(
        reqNodeId,
        req,
        currentCloneAttachIntent(reqNodeId),
      );
      if (seq !== cloneRequestSeq || nodeId !== reqNodeId || !open) {
        return;
      }
      cloneLoading = false;
      cloneMode = false;
      cloneError = null;
    } catch (err) {
      if (seq !== cloneRequestSeq || nodeId !== reqNodeId || !open) {
        return;
      }
      cloneLoading = false;
      enterCloneMode(job.url, targetDir, customFolderForJob(job));
      cloneError = formatCloneProjectError(err, job.destination);
    }
  }

  function handleEditCloneJob(job: ProjectCloneJob): void {
    enterCloneMode(
      job.url,
      parentDirectoryOfPath(job.destination),
      customFolderForJob(job),
    );
  }

  async function submitClone(event: SubmitEvent): Promise<void> {
    event.preventDefault();
    event.stopPropagation();
    if (!nodeId || (!projectClones && !onCloneProject) || cloneLoading) return;
    const trimmedUrl = cloneUrl.trim();
    if (!trimmedUrl) {
      cloneError = { message: "Введите URL репозитория для клонирования." };
      cloneUrlInputEl?.focus();
      return;
    }
    if (matchingRunningClone) {
      cloneMode = false;
      cloneError = null;
      return;
    }

    const reqNodeId = nodeId;
    const seq = ++cloneRequestSeq;
    const req: Schemas["CloneProjectRequest"] = {
      url: trimmedUrl,
      ...(cloneTargetDir.trim() ? { targetDir: cloneTargetDir.trim() } : {}),
      ...(cloneFolderName.trim() ? { folderName: cloneFolderName.trim() } : {}),
    };

    if (projectClones) {
      cloneLoading = true;
      cloneError = null;
      try {
        await projectClones.startClone(
          reqNodeId,
          req,
          currentCloneAttachIntent(reqNodeId),
        );
        if (seq !== cloneRequestSeq || nodeId !== reqNodeId || !open) {
          return;
        }
        cloneLoading = false;
        cloneMode = false;
        cloneUrl = "";
        cloneFolderName = "";
        cloneError = null;
        browseMode = false;
        query = "";
        void tick().then(() => inputEl?.focus());
      } catch (err) {
        if (seq !== cloneRequestSeq || nodeId !== reqNodeId || !open) {
          return;
        }
        cloneLoading = false;
        cloneError = formatCloneProjectError(err, cloneDestinationFullPath);
        if (
          err instanceof ApiError &&
          (err.code === "conflict" || err.status === 409) &&
          err.message.toLowerCase().includes("already in progress")
        ) {
          void projectClones.refreshNode(reqNodeId);
        }
        void tick().then(() => {
          cloneErrorEl?.scrollIntoView?.({ block: "nearest" });
        });
      }
      return;
    }

    if (!onCloneProject) return;
    const controller = new AbortController();
    cloneAbortController = controller;
    cloneLoading = true;
    cloneError = null;

    try {
      const project = await onCloneProject(reqNodeId, req, controller.signal);
      if (seq !== cloneRequestSeq || controller.signal.aborted || nodeId !== reqNodeId || !open) {
        return;
      }
      cloneAbortController = null;
      cloneLoading = false;
      cloneMode = false;
      cloneUrl = "";
      cloneFolderName = "";
      cloneError = null;
      browseMode = false;
      query = "";
      if (!isPathSelected(project.path)) {
        onTogglePath(project.path, true);
      }
      void tick().then(() => inputEl?.focus());
    } catch (err) {
      if (seq !== cloneRequestSeq || controller.signal.aborted || nodeId !== reqNodeId || !open) {
        return;
      }
      cloneAbortController = null;
      cloneLoading = false;
      cloneError = formatCloneProjectError(err, cloneDestinationFullPath);
      void tick().then(() => {
        cloneErrorEl?.scrollIntoView?.({ block: "nearest" });
      });
    }
  }

  function selectConflictExistingPath(existingPath: string): void {
    if (!existingPath || disabled) return;
    cloneMode = false;
    cloneError = null;
    browseMode = false;
    query = "";
    if (!isPathSelected(existingPath)) {
      onTogglePath(existingPath, true);
    }
    void tick().then(() => inputEl?.focus());
  }

  function classifyDirError(err: unknown): string {
    if (err instanceof ApiError) {
      if (err.isForbidden) return "Нет доступа к этой папке на машине.";
      if (err.isNotFound) return "Папка не найдена на машине.";
      if (err.code === "bad_request") return "Некорректный путь или указан файл вместо папки.";
      if (err.isNodeOffline) return "Машина не в сети.";
      return err.message;
    }
    return err instanceof Error ? err.message : "Не удалось открыть папку.";
  }

  async function loadDirectory(
    targetPath: string | undefined,
    includeHidden: boolean,
    clearStaleBeforeFetch = false,
  ): Promise<void> {
    if (!nodeId || !onListDirectories) return;
    const reqNodeId = nodeId;
    const cacheKey = `${reqNodeId}::${targetPath ?? ""}::${includeHidden ? "1" : "0"}`;
    lastDirRequestPath = targetPath;

    const cached = dirCache[cacheKey];
    if (cached) {
      inFlightDirKey = null;
      dirListing = cached;
      dirLoading = false;
      dirError = null;
      activeIndex = 0;
      return;
    }

    if (inFlightDirKey === cacheKey) {
      return;
    }

    const seq = ++dirRequestSeq;
    inFlightDirKey = cacheKey;
    if (clearStaleBeforeFetch) {
      dirListing = null;
    }
    dirLoading = true;
    dirError = null;

    try {
      const listing = await onListDirectories(reqNodeId, targetPath, includeHidden);
      if (seq !== dirRequestSeq || nodeId !== reqNodeId || !open) return;
      inFlightDirKey = null;
      dirCache[cacheKey] = listing;
      dirListing = listing;
      dirLoading = false;
      dirError = null;
      activeIndex = 0;
    } catch (err) {
      if (seq !== dirRequestSeq || nodeId !== reqNodeId || !open) return;
      inFlightDirKey = null;
      dirListing = null;
      dirLoading = false;
      dirError = classifyDirError(err);
    }
  }

  function handleOpenChange(next: boolean): void {
    if (next && disabled) return;
    open = next;
  }

  $effect(() => {
    if (disabled && open) {
      open = false;
    }
  });

  function closeWithFocusRestore(): void {
    restoreFocusOnClose = true;
    open = false;
  }

  function isPathSelected(path: string): boolean {
    return selectedPaths.includes(path);
  }

  function togglePathLive(path: string): void {
    if (disabled || pendingSet.has(path)) return;
    pathError = null;
    const currentlySelected = isPathSelected(path);
    onTogglePath(path, !currentlySelected);
  }

  function submitManualPath(raw: string): boolean {
    if (disabled) return false;
    const validated = normalizePathForManualAdd(raw, catalog.homeDir);
    if (!validated.ok) {
      pathError = validated.reason;
      return false;
    }
    pathError = null;
    if (isPathSelected(validated.path)) {
      query = "";
      return true;
    }
    const result = onTogglePath(validated.path, true);
    if (mode === "session" && result && typeof (result as Promise<unknown>).then === "function") {
      void (result as Promise<boolean | void>).then((ok) => {
        if (ok !== false && query === raw) {
          query = "";
        }
      });
    } else if (result !== false) {
      query = "";
    }
    return true;
  }

  function navigateIntoDir(entry: DirectoryEntry): void {
    pathError = null;
    if (pathMode) {
      const compact = formatCompactProjectPath(
        entry.path,
        catalog.homeDir ?? dirListing?.homeDir,
      );
      query = compact === "/" ? "/" : `${compact}/`;
      void tick().then(() => inputEl?.focus());
    } else {
      browseMode = true;
      void loadDirectory(entry.path, browseIncludeHidden);
    }
  }

  function completeDirInPathMode(entry: DirectoryEntry): void {
    const compact = formatCompactProjectPath(
      entry.path,
      catalog.homeDir ?? dirListing?.homeDir,
    );
    query = compact === "/" ? "/" : `${compact}/`;
    pathError = null;
    void tick().then(() => inputEl?.focus());
  }

  function isGitKind(kind: ProjectKind): boolean {
    return kind === "repo" || kind === "worktree";
  }

  function handleKeydown(event: KeyboardEvent): void {
    if (cloneMode) {
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        exitCloneMode();
      }
      return;
    }

    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      closeWithFocusRestore();
      return;
    }

    if (event.key === "ArrowDown") {
      if (flatRows.length === 0) return;
      event.preventDefault();
      activeIndex = (activeIndex + 1 + flatRows.length) % flatRows.length;
      scrollActiveRowIntoView();
      return;
    }

    if (event.key === "ArrowUp") {
      if (flatRows.length === 0) return;
      event.preventDefault();
      activeIndex =
        activeIndex <= 0 ? flatRows.length - 1 : activeIndex - 1;
      scrollActiveRowIntoView();
      return;
    }

    if (event.key === "Tab" && (pathMode || browseMode)) {
      const row = flatRows[activeIndex];
      if (row && row.rowType === "dir") {
        event.preventDefault();
        if (pathMode) {
          completeDirInPathMode(row.entry);
        } else {
          navigateIntoDir(row.entry);
        }
      }
      return;
    }

    if (
      event.key === "Backspace" &&
      browseMode &&
      !pathMode &&
      query.length === 0 &&
      dirListing?.parentPath &&
      document.activeElement === inputEl
    ) {
      event.preventDefault();
      void loadDirectory(dirListing.parentPath, browseIncludeHidden);
      return;
    }

    if (
      event.key === " " &&
      query.length === 0 &&
      document.activeElement === inputEl
    ) {
      const row = flatRows[activeIndex];
      if (!row) return;
      event.preventDefault();
      if (row.rowType === "catalog") {
        if (row.exists || isPathSelected(row.path)) {
          togglePathLive(row.path);
        }
      } else if (row.rowType === "dir") {
        togglePathLive(row.entry.path);
      }
      return;
    }

    if (event.key === "Enter") {
      // Only handle Enter from the search/path input; button focus handles its own click.
      if (document.activeElement !== inputEl) return;
      event.preventDefault();
      const row = flatRows[activeIndex];
      if (!row) {
        if (queryLooksLikeGitUrl) {
          enterCloneMode(query);
          return;
        }
        if (pathMode) submitManualPath(query);
        return;
      }
      if (row.rowType === "catalog") {
        if (row.exists || isPathSelected(row.path)) {
          togglePathLive(row.path);
        }
      } else if (row.rowType === "dir") {
        if (isGitKind(row.entry.kind)) {
          togglePathLive(row.entry.path);
        } else {
          navigateIntoDir(row.entry);
        }
      } else if (row.rowType === "manual") {
        submitManualPath(row.raw);
      }
    }
  }

  function scrollActiveRowIntoView(): void {
    void tick().then(() => {
      const el = listEl?.querySelector<HTMLElement>(
        `[data-picker-row-index="${activeIndex}"]`,
      );
      el?.scrollIntoView?.({ block: "nearest" });
    });
  }

  function toggleExpandedSelected(): void {
    expandedSelected = !expandedSelected;
    if (expandedSelected) {
      void tick().then(() => {
        selectedDrawerEl?.scrollIntoView?.({ block: "nearest" });
      });
    }
  }

  function handleOpenAutoFocus(event: Event): void {
    event.preventDefault();
    inputEl?.focus();
  }

  function handleCloseAutoFocus(event: Event): void {
    event.preventDefault();
    if (restoreFocusOnClose) {
      restoreFocusOnClose = false;
      restoreFocusWithoutTooltip(triggerEl);
    }
  }

  function handleToggleHidden(): void {
    browseIncludeHidden = !browseIncludeHidden;
    void loadDirectory(dirListing?.currentPath ?? lastDirRequestPath, browseIncludeHidden);
  }
</script>

{#snippet defaultTriggerButton(triggerProps: Record<string, unknown>)}
  <button
    {...triggerProps}
    bind:this={triggerEl}
    type="button"
    {disabled}
    data-testid={testIdPrefix}
    aria-label={selectedPaths.length > 0
      ? `Проекты сессии: ${formatProjectsSummary(selectedPaths)}`
      : "Выбрать проекты сессии"}
    class="inline-flex max-w-full items-center gap-[0.375rem] rounded-md px-[0.5625rem] py-[0.375rem] text-[0.8125rem] leading-[1.125rem] font-normal text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary data-[state=open]:bg-bg-elevated data-[state=open]:hover:bg-bg-elevated-hover data-[state=open]:text-text-primary disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
      ? 'min-h-[44px]'
      : 'min-h-[1.875rem]'}"
  >
    <Icon name="folder" size={14} class="shrink-0" />
    <span class="truncate">Проекты</span>
    <Icon name="chevron-down" size={12} class="shrink-0 text-text-muted" />
  </button>
{/snippet}

{#snippet kindIcon(kind: ProjectKind, selected: boolean)}
  <Icon
    name={isGitKind(kind) ? "git-branch" : "folder"}
    size={13}
    class="shrink-0 {selected ? 'text-text-primary' : 'text-text-muted'}"
  />
{/snippet}

{#snippet cloneJobsStack()}
  {#if projectClones && (cloneJobs.length > 0 || cloneActionError)}
    <div
      data-testid="projects-clone-jobs"
      class="space-y-1.5"
    >
      {#if cloneActionError}
        <div
          role="alert"
          data-testid="projects-clone-action-error"
          class="flex items-start justify-between gap-2 rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-xs leading-snug text-status-danger"
        >
          <span class="min-w-0 break-words">{cloneActionError}</span>
          <button
            type="button"
            aria-label="Скрыть ошибку"
            onclick={() => {
              cloneActionError = null;
            }}
            class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-status-danger/80 hover:bg-bg-active hover:text-status-danger cursor-pointer"
          >
            <Icon name="x" size={11} />
          </button>
        </div>
      {/if}
      {#each cloneJobs as job (job.id)}
        {@const elapsedMs = projectClones.getElapsedMs(job, projectClones.nowMs)}
        {@const silentMs = projectClones.getSilentMs(job, projectClones.nowMs)}
        {@const stalled = projectClones.isStalled(job, projectClones.nowMs)}
        {@const jobSelected = Boolean(
          job.project?.path && isPathSelected(job.project.path),
        )}
        {@const jobPending = Boolean(
          job.project?.path && pendingSet.has(job.project.path),
        )}
        <ProjectCloneJobCard
          {job}
          homeDir={catalog.homeDir}
          {elapsedMs}
          {silentMs}
          {stalled}
          nodeOffline={cloneNodeOffline}
          cancelling={projectClones.isCancelling(job.id)}
          isSelected={jobSelected}
          isPending={jobPending}
          {isPhone}
          onStop={handleStopCloneJob}
          onDismiss={handleDismissCloneJob}
          onAttach={handleAttachFromCloneJob}
          onRetry={handleRetryCloneJob}
          onEdit={handleEditCloneJob}
        />
      {/each}
    </div>
  {/if}
{/snippet}

{#snippet pickerBody()}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="picker-main flex min-h-0 flex-auto flex-col"
    onkeydown={handleKeydown}
  >
    <!-- Header -->
    <div class="flex shrink-0 items-center justify-between gap-2 px-3.5 pt-2.5 pb-1.5">
      <div class="flex min-w-0 items-center gap-1.5">
        {#if cloneMode}
          <button
            type="button"
            data-testid="projects-clone-back"
            onclick={exitCloneMode}
            class="inline-flex items-center gap-1 rounded-md px-1.5 py-1 text-xs font-medium text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'min-h-[44px] px-2.5'
              : ''}"
          >
            <Icon name="arrow-left" size={13} />
            <span>К проектам</span>
          </button>
        {:else if browseMode && !pathMode}
          <button
            type="button"
            data-testid="projects-browse-back"
            onclick={exitBrowseMode}
            class="inline-flex items-center gap-1 rounded-md px-1.5 py-1 text-xs font-medium text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'min-h-[44px] px-2.5'
              : ''}"
          >
            <Icon name="arrow-left" size={13} />
            <span>К проектам</span>
          </button>
        {:else}
          <span class="shrink-0 text-sm font-[550] text-text-primary">
            Проекты
          </span>
        {/if}
        {#if nodeDisplayName && !cloneMode}
          <span class="truncate text-xs text-text-muted">
            {nodeDisplayName}
          </span>
        {/if}
      </div>

      <div class="flex shrink-0 items-center gap-1">
        {#if canClone && !cloneMode}
          <button
            type="button"
            data-testid="projects-clone-toggle"
            onclick={() => enterCloneMode(queryLooksLikeGitUrl ? query : "")}
            class="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-surface px-2 text-xs text-text-secondary transition-colors hover:border-border-strong hover:bg-bg-elevated hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'min-h-[44px] px-2.5'
              : 'h-7'}"
          >
            <Icon name="git-branch" size={12} />
            <span>{isPhone && canBrowseFs ? "Клон" : "Клонировать"}</span>
          </button>
        {/if}
        {#if canBrowseFs && !browseMode && !pathMode && !cloneMode}
          <Tooltip text="Обзор папок" placement="bottom">
            <button
              type="button"
              data-testid="projects-browse-toggle"
              aria-label="Обзор папок"
              onclick={() => enterBrowseMode()}
              class="inline-flex items-center gap-1 rounded-md border border-border-default bg-bg-elevated px-2 text-xs text-text-secondary transition-colors hover:border-border-strong hover:bg-bg-elevated-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                ? 'min-h-[44px] px-2.5'
                : 'h-7'}"
            >
              <Icon name="folder" size={12} />
              <span>Папки</span>
            </button>
          </Tooltip>
        {/if}
        <button
          type="button"
          onclick={closeWithFocusRestore}
          aria-label="Закрыть выбор проектов"
          class="inline-flex items-center justify-center rounded-md text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
            ? 'h-11 w-11'
            : 'h-7 w-7'}"
        >
          <Icon name="x" size={15} />
        </button>
      </div>
    </div>

    {#if cloneMode}
      <form
        data-testid="projects-clone-form"
        onsubmit={submitClone}
        class="flex min-h-0 flex-1 flex-col overflow-hidden"
      >
        <div class="min-h-0 flex-1 space-y-2.5 overflow-y-auto overscroll-contain px-3.5 pt-1 pb-2.5">
          {@render cloneJobsStack()}
          <div class="space-y-1">
            <label
              for="{testIdPrefix}-clone-url"
              class="block text-xs font-medium text-text-secondary"
            >
              URL репозитория
            </label>
            <input
              id="{testIdPrefix}-clone-url"
              bind:this={cloneUrlInputEl}
              type="text"
              autocomplete="off"
              spellcheck="false"
              disabled={cloneLoading}
              data-testid="projects-clone-url-input"
              bind:value={cloneUrl}
              oninput={() => {
                if (cloneError) cloneError = null;
              }}
              placeholder="https://github.com/org/repo.git или git@host:org/repo.git"
              class="w-full min-w-0 rounded-lg border border-border-default bg-bg-elevated px-2.5 text-[0.8125rem] text-text-primary placeholder:text-text-muted focus:border-focus-ring focus:outline-2 focus:outline-offset-[-1px] focus:outline-focus-ring disabled:opacity-55 {isPhone
                ? 'min-h-[44px] py-2'
                : 'h-[2.125rem]'}"
            />
          </div>

          <div class="space-y-1">
            <label
              for="{testIdPrefix}-clone-target"
              class="block text-xs font-medium text-text-secondary"
            >
              Куда клонировать
            </label>
            {#if cloneRootChips.length > 0}
              <div class="flex flex-wrap items-center gap-1" data-testid="projects-clone-roots">
                {#each cloneRootChips as root (root.path)}
                  {@const chipLabel = formatCompactProjectPath(root.path, catalog.homeDir)}
                  {@const isActiveRoot =
                    cloneTargetDir.trim() === chipLabel || cloneTargetDir.trim() === root.path}
                  <button
                    type="button"
                    disabled={cloneLoading}
                    onclick={() => {
                      cloneTargetDir = chipLabel;
                      if (cloneError) cloneError = null;
                    }}
                    class="inline-flex items-center justify-center rounded-md px-2 text-[0.6875rem] transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring disabled:opacity-50 cursor-pointer {isPhone
                      ? 'min-h-[44px] min-w-[44px] px-2.5'
                      : 'py-0.5'} {isActiveRoot
                      ? 'bg-bg-elevated font-medium text-text-primary'
                      : 'bg-bg-surface text-text-secondary hover:bg-bg-elevated hover:text-text-primary'}"
                  >
                    {root.label}
                  </button>
                {/each}
              </div>
            {/if}
            <input
              id="{testIdPrefix}-clone-target"
              type="text"
              autocomplete="off"
              spellcheck="false"
              disabled={cloneLoading}
              data-testid="projects-clone-target-input"
              bind:value={cloneTargetDir}
              oninput={() => {
                if (cloneError) cloneError = null;
              }}
              placeholder={catalog.homeDir ? "~/repos (по умолчанию)" : "/path/to/repos"}
              class="w-full min-w-0 rounded-lg border border-border-default bg-bg-elevated px-2.5 font-mono text-xs text-text-primary placeholder:text-text-muted focus:border-focus-ring focus:outline-2 focus:outline-offset-[-1px] focus:outline-focus-ring disabled:opacity-55 {isPhone
                ? 'min-h-[44px] py-2'
                : 'h-[2rem]'}"
            />
          </div>

          <div class="space-y-1">
            <label
              for="{testIdPrefix}-clone-folder"
              class="block text-xs font-medium text-text-secondary"
            >
              Имя папки <span class="font-normal text-text-muted">(опционально)</span>
            </label>
            <input
              id="{testIdPrefix}-clone-folder"
              type="text"
              autocomplete="off"
              spellcheck="false"
              disabled={cloneLoading}
              data-testid="projects-clone-folder-input"
              bind:value={cloneFolderName}
              oninput={() => {
                if (cloneError) cloneError = null;
              }}
              placeholder={cloneDerivedFolder ?? "Определится из URL"}
              class="w-full min-w-0 rounded-lg border border-border-default bg-bg-elevated px-2.5 font-mono text-xs text-text-primary placeholder:text-text-muted focus:border-focus-ring focus:outline-2 focus:outline-offset-[-1px] focus:outline-focus-ring disabled:opacity-55 {isPhone
                ? 'min-h-[44px] py-2'
                : 'h-[2rem]'}"
            />
          </div>

          {#if cloneDestinationPreview}
            <div
              data-testid="projects-clone-preview"
              class="flex items-center gap-1.5 rounded-md bg-bg-surface px-2.5 py-1.5 text-xs text-text-secondary"
            >
              <Icon name="folder" size={12} class="shrink-0 text-text-muted" />
              <span class="min-w-0 truncate font-mono text-text-primary">
                {cloneDestinationPreview}
              </span>
            </div>
          {/if}

          {#if matchingRunningClone}
            <div
              data-testid="projects-clone-already-running-hint"
              class="rounded-md border border-accent/30 bg-accent-soft px-2.5 py-1.5 text-xs leading-snug text-text-primary"
            >
              Клонирование в эту папку уже идёт — прогресс показан выше. Чтобы запустить другое клонирование, укажите другое имя папки.
            </div>
          {/if}

          {#if cloneError}
            <div
              bind:this={cloneErrorEl}
              role="alert"
              data-testid="projects-clone-error"
              class="space-y-2 rounded-md border {cloneError.conflictPath
                ? 'border-status-warning/35 bg-status-warning-soft text-status-warning'
                : 'border-status-danger/35 bg-status-danger-soft text-status-danger'} px-2.5 py-2 text-xs leading-snug"
            >
              <div class="break-words">{cloneError.message}</div>
              {#if cloneError.hint}
                <div class="text-[0.6875rem] opacity-90">{cloneError.hint}</div>
              {/if}
              {#if cloneError.conflictPath}
                <button
                  type="button"
                  data-testid="projects-clone-use-existing"
                  onclick={() => selectConflictExistingPath(cloneError!.conflictPath!)}
                  class="inline-flex items-center gap-1.5 rounded-md bg-bg-elevated px-2.5 py-1 text-xs font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''}"
                >
                  <Icon name="check" size={12} />
                  <span>Выбрать существующую папку</span>
                </button>
              {/if}
            </div>
          {/if}
        </div>

        <div class="flex shrink-0 items-center justify-end gap-2 border-t border-border-subtle bg-bg-surface px-3.5 py-2">
          <button
            type="button"
            onclick={runningCloneCount > 0 ? closeWithFocusRestore : exitCloneMode}
            class="rounded-md px-3 text-xs font-medium text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-8'}"
          >
            {runningCloneCount > 0 ? "Свернуть" : "Назад"}
          </button>
          <button
            type="submit"
            disabled={cloneLoading || !cloneUrl.trim() || Boolean(matchingRunningClone)}
            data-testid="projects-clone-submit"
            class="inline-flex items-center gap-1.5 rounded-md bg-primary-bg px-3 text-xs font-medium text-primary-fg transition-colors hover:bg-primary-bg-hover focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
              ? 'min-h-[44px]'
              : 'h-8'}"
          >
            {#if cloneLoading}
              <Icon name="loader-circle" size={13} class="animate-spin" />
              <span>Клонировать</span>
            {:else}
              <Icon name="git-branch" size={13} />
              <span>Клонировать</span>
            {/if}
          </button>
        </div>
      </form>
    {:else}
    <!-- Active & recent clone jobs (always visible on reopen) -->
    {#if projectClones && (cloneJobs.length > 0 || cloneActionError)}
      <div class="shrink-0 max-h-[11.5rem] overflow-y-auto px-3 pb-2">
        {@render cloneJobsStack()}
      </div>
    {/if}

    <!-- Unified search / path input -->
    <div class="shrink-0 space-y-1.5 px-3 pb-2">
      <div class="relative flex items-center">
        <Icon
          name={pathMode ? "folder" : "search"}
          size={13}
          class="pointer-events-none absolute left-2.5 text-text-muted"
        />
        <input
          autocomplete="off"
          bind:this={inputEl}
          type="text"
          bind:value={query}
          oninput={() => {
            if (pathError) pathError = null;
          }}
          placeholder={canBrowseFs
            ? "Найти проект или ввести путь (~ / …)"
            : "Найти или ввести /путь/к/папке"}
          aria-label="Поиск проекта по имени или пути"
          aria-invalid={pathError ? "true" : undefined}
          class="w-full min-w-0 rounded-lg border {pathError
            ? 'border-status-danger'
            : 'border-border-default'} bg-bg-elevated pl-8 text-[0.8125rem] text-text-primary placeholder:text-text-muted focus:border-focus-ring focus:outline-2 focus:outline-offset-[-1px] focus:outline-focus-ring {isPhone
            ? 'min-h-[44px] py-2 pr-11'
            : 'h-[2.125rem] pr-7'}"
        />
        {#if query}
          <button
            type="button"
            onclick={() => {
              query = "";
              pathError = null;
              inputEl?.focus();
            }}
            aria-label="Очистить поиск"
            class="absolute inline-flex items-center justify-center rounded text-text-secondary hover:text-text-primary cursor-pointer {isPhone
              ? 'right-0 h-11 w-11'
              : 'right-1.5 h-6 w-6'}"
          >
            <Icon name="x" size={12} />
          </button>
        {/if}
      </div>

      <!-- Inline FS Browse toolbar (roots + breadcrumbs + select current folder) -->
      {#if browseMode && !pathMode}
        <div class="space-y-1.5 pt-0.5">
          {#if catalog.roots.length > 0}
            <div class="flex flex-wrap items-center gap-1" data-testid="projects-browse-roots">
              {#each catalog.roots as root (root.path)}
                {@const isCurrentRoot = dirListing?.currentPath === root.path}
                <button
                  type="button"
                  onclick={() => void loadDirectory(root.path, browseIncludeHidden)}
                  class="rounded-md px-2 text-[0.6875rem] transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                    ? 'min-h-[44px] px-2.5'
                    : 'py-0.5'} {isCurrentRoot
                    ? 'bg-bg-elevated font-medium text-text-primary'
                    : 'bg-bg-surface text-text-secondary hover:bg-bg-elevated hover:text-text-primary'}"
                >
                  {root.label}
                </button>
              {/each}
              <Tooltip text="Показать скрытые папки" placement="bottom" class="ml-auto">
                <button
                  type="button"
                  aria-pressed={browseIncludeHidden}
                  data-testid="projects-browse-hidden-toggle"
                  onclick={handleToggleHidden}
                  class="rounded-md px-1.5 text-[0.6875rem] transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                    ? 'min-h-[44px] px-2.5'
                    : 'py-0.5'} {browseIncludeHidden
                    ? 'bg-bg-active text-text-primary'
                    : 'text-text-muted hover:bg-bg-hover hover:text-text-secondary'}"
                >
                  Скрытые
                </button>
              </Tooltip>
            </div>
          {/if}

          {#if dirListing}
            {@const currentSelected = isPathSelected(dirListing.currentPath)}
            {@const currentPending = pendingSet.has(dirListing.currentPath)}
            <div class="flex items-center justify-between gap-2 rounded-md bg-bg-surface px-2 py-1">
              <nav
                aria-label="Путь каталога"
                data-testid="projects-browse-breadcrumbs"
                class="flex min-w-0 flex-1 flex-wrap items-center gap-0.5 text-xs text-text-secondary"
              >
                {#each breadcrumbs as crumb, idx (crumb.path)}
                  {#if idx > 0}
                    <span class="text-text-faint">/</span>
                  {/if}
                  <button
                    type="button"
                    onclick={() => void loadDirectory(crumb.path, browseIncludeHidden)}
                    class="max-w-[8.75rem] truncate rounded px-1 transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
                      ? 'min-h-[44px] px-2'
                      : 'py-0.5'} {idx ===
                    breadcrumbs.length - 1
                      ? 'font-medium text-text-primary'
                      : 'text-text-secondary'}"
                  >
                    {crumb.label}
                  </button>
                {/each}
              </nav>

              <button
                type="button"
                disabled={currentPending}
                data-testid="projects-select-current-dir"
                aria-pressed={currentSelected}
                onclick={() => togglePathLive(dirListing!.currentPath)}
                class="inline-flex shrink-0 items-center gap-1 rounded-md px-2 text-[0.6875rem] font-medium transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring disabled:opacity-50 cursor-pointer {isPhone
                  ? 'min-h-[44px] px-2.5'
                  : 'py-1'} {currentSelected
                  ? 'bg-primary-bg text-primary-fg'
                  : 'bg-bg-elevated text-text-primary hover:bg-bg-elevated-hover'}"
              >
                {#if currentPending}
                  <Icon name="loader-circle" size={11} class="animate-spin" />
                {:else if currentSelected}
                  <Icon name="check" size={11} />
                {:else}
                  <Icon name="plus" size={11} />
                {/if}
                <span>{currentSelected ? "Выбрана" : "Выбрать эту папку"}</span>
              </button>
            </div>
          {/if}
        </div>
      {/if}

      {#if pathError}
        <div
          role="alert"
          data-testid="project-path-error"
          class="rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-[0.6875rem] leading-snug text-status-danger"
        >
          {pathError}
        </div>
      {/if}

      {#if mutationError}
        <div
          role="alert"
          data-testid="projects-mutation-error"
          class="rounded-md border border-status-danger/35 bg-status-danger-soft px-2.5 py-1.5 text-[0.6875rem] leading-snug text-status-danger"
        >
          {mutationError}
        </div>
      {/if}

      {#if catalog.error && !browseMode && !pathMode}
        <div
          role="alert"
          data-testid="projects-load-error"
          class="flex items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-[0.6875rem] leading-snug text-status-warning"
        >
          <span class="min-w-0 flex-1 break-words">{catalog.error}</span>
          {#if nodeId}
            <Button
              variant="ghost"
              size="xs"
              class={isPhone ? "min-h-[44px] shrink-0 px-2.5" : "shrink-0"}
              disabled={catalog.loading}
              onclick={() => onLoadCatalog(nodeId)}
            >
              Повторить
            </Button>
          {/if}
        </div>
      {/if}

      {#if dirError && (browseMode || pathMode)}
        <div
          role="alert"
          data-testid="projects-dir-error"
          class="flex flex-wrap items-center justify-between gap-2 rounded-md border border-status-warning/30 bg-status-warning-soft px-2.5 py-1.5 text-[0.6875rem] leading-snug text-status-warning"
        >
          <span class="min-w-0 flex-1 break-words">{dirError}</span>
          <div class="flex shrink-0 items-center gap-1">
            {#if recoveryParentPath}
              <Button
                variant="ghost"
                size="xs"
                class={isPhone ? "min-h-[44px] px-2.5" : ""}
                onclick={() => {
                  if (pathMode) {
                    const compact = formatCompactProjectPath(
                      recoveryParentPath,
                      catalog.homeDir,
                    );
                    query = compact === "/" ? "/" : `${compact}/`;
                  } else {
                    void loadDirectory(recoveryParentPath, browseIncludeHidden);
                  }
                }}
              >
                В родительскую
              </Button>
            {/if}
            {#if catalog.homeDir}
              <Button
                variant="ghost"
                size="xs"
                class={isPhone ? "min-h-[44px] px-2.5" : ""}
                onclick={() => {
                  if (pathMode) query = "~/";
                  else void loadDirectory(catalog.homeDir!, browseIncludeHidden);
                }}
              >
                В домашнюю
              </Button>
            {/if}
          </div>
        </div>
      {/if}
    </div>

    <!-- Scrollable list -->
    <div
      bind:this={listEl}
      data-testid="projects-list"
      class="picker-list min-h-0 flex-1 overflow-y-auto overscroll-contain px-2 pb-1.5"
    >
      {#if pathMode || browseMode}
        {#if dirLoading && flatRows.length === 0}
          <div class="px-2.5 py-3 text-xs text-text-muted">Открытие папки…</div>
        {:else if flatRows.length === 0}
          {@const activeDirFilter = pathMode
            ? (parsedPath?.leafFilter ?? "")
            : query.trim()}
          <div class="space-y-2 px-2.5 py-3 text-xs text-text-muted">
            {#if queryLooksLikeGitUrl}
              <button
                type="button"
                data-testid="projects-clone-from-query"
                onclick={() => enterCloneMode(query)}
                class="flex w-full items-center gap-2 rounded-md bg-bg-elevated px-2.5 py-2 text-left text-[0.8125rem] font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                  ? 'min-h-[44px]'
                  : ''}"
              >
                <Icon name="git-branch" size={13} class="shrink-0 text-text-secondary" />
                <span class="min-w-0 flex-1 truncate">
                  Клонировать «{deriveCloneFolderName(query) ?? query.trim()}»…
                </span>
              </button>
            {:else}
              <p>
                {activeDirFilter
                  ? `Нет папок по шаблону «${activeDirFilter}».`
                  : "В этой папке нет подпапок."}
              </p>
            {/if}
            {#if browseMode && !browseIncludeHidden}
              <button
                type="button"
                onclick={handleToggleHidden}
                class="text-text-secondary underline-offset-2 hover:text-text-primary hover:underline cursor-pointer"
              >
                Показать скрытые папки
              </button>
            {/if}
          </div>
        {:else}
          <div class="space-y-0.5">
            {#each flatRows as row, idx (row.rowType === "dir" ? `dir:${row.entry.path}:${row.entry.name}` : row.rowType === "manual" ? `manual:${row.raw}` : `cat:${row.path}`)}
              {@const isActive = idx === activeIndex}
              {#if row.rowType === "dir"}
                {@const entry = row.entry}
                {@const checked = isPathSelected(entry.path)}
                {@const pending = pendingSet.has(entry.path)}
                {@const isGit = isGitKind(entry.kind)}
                {@const coveredBy = coveredMap.get(entry.path)}
                <div
                  data-picker-row-index={idx}
                  data-project-path={entry.path}
                  class="flex items-center gap-1 rounded-md pr-1 transition-colors {isActive
                    ? 'bg-bg-elevated'
                    : checked
                      ? 'bg-bg-elevated'
                      : 'hover:bg-bg-hover'}"
                >
                  {#if !isGit}
                    <button
                      type="button"
                      disabled={pending}
                      data-testid="dir-row-checkbox"
                      aria-label="Выбрать папку {entry.name}"
                      aria-pressed={checked}
                      onclick={() => togglePathLive(entry.path)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md focus-visible:outline-2 focus-visible:outline-focus-ring disabled:opacity-50 cursor-pointer {isPhone
                        ? 'h-11 w-11'
                        : 'h-8 w-8'}"
                    >
                      {#if pending}
                        <Icon name="loader-circle" size={13} class="animate-spin text-text-secondary" />
                      {:else}
                        <span
                          class="inline-flex h-[0.9375rem] w-[0.9375rem] items-center justify-center rounded-sm border {checked
                            ? 'border-card-active-border bg-primary-bg text-primary-fg'
                            : 'border-border-strong bg-bg-elevated'}"
                        >
                          {#if checked}
                            <Icon name="check" size={11} />
                          {/if}
                        </span>
                      {/if}
                    </button>
                    <button
                      type="button"
                      data-testid="dir-row-open"
                      onclick={() => navigateIntoDir(entry)}
                      class="flex min-w-0 flex-1 items-center justify-between gap-2 rounded-md py-1.5 pr-1.5 text-left focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                        ? 'min-h-[44px]'
                        : 'min-h-[2.125rem]'}"
                    >
                      <span class="flex min-w-0 items-center gap-2">
                        {@render kindIcon(entry.kind, checked)}
                        <span class="truncate text-[0.8125rem] text-text-primary {entry.hidden ? 'opacity-75' : ''}">
                          {entry.name}
                        </span>
                        {#if coveredBy}
                          <span class="shrink-0 rounded bg-bg-elevated px-1.5 py-0.5 text-[0.625rem] text-text-secondary">
                            Входит в {formatProjectBasenameDisplay(coveredBy)}
                          </span>
                        {/if}
                      </span>
                      <Icon name="chevron-right" size={13} class="shrink-0 text-text-muted" />
                    </button>
                  {:else}
                    <button
                      type="button"
                      disabled={pending}
                      data-testid="dir-repo-toggle"
                      aria-pressed={checked}
                      onclick={() => togglePathLive(entry.path)}
                      class="flex min-w-0 flex-1 items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left focus-visible:outline-2 focus-visible:outline-focus-ring disabled:opacity-50 cursor-pointer {isPhone
                        ? 'min-h-[44px]'
                        : 'min-h-[2.125rem]'}"
                    >
                      {#if pending}
                        <Icon name="loader-circle" size={14} class="shrink-0 animate-spin text-text-secondary" />
                      {:else}
                        <span
                          class="inline-flex h-[0.9375rem] w-[0.9375rem] shrink-0 items-center justify-center rounded-sm border {checked
                            ? 'border-card-active-border bg-primary-bg text-primary-fg'
                            : 'border-border-strong bg-bg-elevated'}"
                        >
                          {#if checked}
                            <Icon name="check" size={11} />
                          {/if}
                        </span>
                      {/if}
                      {@render kindIcon(entry.kind, checked)}
                      <span class="min-w-0 flex-1 truncate text-[0.8125rem] font-medium text-text-primary">
                        {entry.name}
                      </span>
                      {#if coveredBy}
                        <span class="shrink-0 rounded bg-bg-elevated px-1.5 py-0.5 text-[0.625rem] text-text-secondary">
                          Входит в {formatProjectBasenameDisplay(coveredBy)}
                        </span>
                      {/if}
                    </button>
                    <button
                      type="button"
                      data-testid="dir-repo-enter"
                      aria-label="Открыть папку {entry.name}"
                      onclick={() => navigateIntoDir(entry)}
                      class="inline-flex shrink-0 items-center justify-center rounded-md text-text-muted transition-colors hover:bg-bg-hover hover:text-text-primary focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                        ? 'h-11 w-11'
                        : 'h-7 w-7'}"
                    >
                      <Icon name="chevron-right" size={13} />
                    </button>
                  {/if}
                </div>
              {:else if row.rowType === "manual"}
                <button
                  type="button"
                  data-picker-row-index={idx}
                  data-testid="projects-manual-add-row"
                  onclick={() => submitManualPath(row.raw)}
                  class="flex w-full items-center gap-2 rounded-md px-2.5 py-2 text-left text-[0.8125rem] transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : ''} {isActive ? 'bg-bg-elevated text-text-primary' : 'text-text-primary hover:bg-bg-hover'}"
                >
                  <Icon name="plus" size={13} class="shrink-0 text-text-secondary" />
                  <span class="min-w-0 flex-1 truncate">
                    {row.normalizedPath
                      ? `Выбрать путь «${formatCompactProjectPath(row.normalizedPath, catalog.homeDir)}»`
                      : `Проверить путь «${row.raw}»`}
                  </span>
                </button>
              {/if}
            {/each}
          </div>

          {#if dirListing?.truncated}
            <div class="mt-1.5 px-2.5 py-1 text-[0.6875rem] text-text-muted">
              Показаны первые 250 папок. Уточните путь в поле выше.
            </div>
          {/if}
        {/if}
      {:else}
        <!-- Catalog / search view -->
        {#if catalog.loading && flatRows.length === 0}
          <div class="px-2.5 py-3 text-xs text-text-muted">Загрузка проектов…</div>
        {:else if flatRows.length === 0 && query.trim().length > 0}
          <div class="space-y-2 px-2.5 py-3 text-xs text-text-muted">
            {#if queryLooksLikeGitUrl}
              <button
                type="button"
                data-testid="projects-clone-from-query"
                onclick={() => enterCloneMode(query)}
                class="flex w-full items-center gap-2 rounded-md bg-bg-elevated px-2.5 py-2 text-left text-[0.8125rem] font-medium text-text-primary transition-colors hover:bg-bg-elevated-hover focus-visible:outline-2 focus-visible:outline-focus-ring cursor-pointer {isPhone
                  ? 'min-h-[44px]'
                  : ''}"
              >
                <Icon name="git-branch" size={13} class="shrink-0 text-text-secondary" />
                <span class="min-w-0 flex-1 truncate">
                  Клонировать «{deriveCloneFolderName(query) ?? query.trim()}»…
                </span>
              </button>
            {:else}
              <p>Ничего не найдено по запросу «{query.trim()}».</p>
            {/if}
            <div class="flex flex-wrap items-center gap-3">
              <button
                type="button"
                onclick={() => {
                  query = "";
                  inputEl?.focus();
                }}
                class="text-text-primary underline-offset-2 hover:text-text-primary hover:underline cursor-pointer"
              >
                Очистить поиск
              </button>
              {#if canBrowseFs}
                <button
                  type="button"
                  onclick={() => enterBrowseMode()}
                  class="text-text-primary underline-offset-2 hover:text-text-primary hover:underline cursor-pointer"
                >
                  Обзор папок…
                </button>
              {/if}
            </div>
          </div>
        {:else if flatRows.length === 0}
          <div class="space-y-2 px-2.5 py-3 text-xs leading-relaxed text-text-muted">
            <p>
              {canBrowseFs
                ? "На этой машине ещё нет сохранённых проектов."
                : "По умолчанию сессия запускается без проекта. Введите абсолютный путь, начинающийся с «/», в поле выше."}
            </p>
            {#if canBrowseFs}
              <button
                type="button"
                onclick={() => enterBrowseMode()}
                class="inline-flex items-center gap-1.5 rounded-md bg-bg-elevated px-2.5 py-1.5 text-xs font-medium text-text-primary hover:bg-bg-elevated-hover cursor-pointer"
              >
                <Icon name="folder" size={13} />
                <span>Открыть обзор папок</span>
              </button>
            {/if}
          </div>
        {:else}
          <div class="space-y-0.5">
            {#each flatRows as row, idx (row.rowType === "catalog" ? `cat:${row.path}` : `other:${idx}`)}
              {#if row.rowType === "catalog"}
                {@const prevRow = idx > 0 ? flatRows[idx - 1] : null}
                {@const showSectionHeader =
                  !prevRow ||
                  prevRow.rowType !== "catalog" ||
                  prevRow.section !== row.section}
                {#if showSectionHeader}
                  <div class="px-2 pt-2 pb-1 text-[0.6875rem] font-medium tracking-wide text-text-muted first:pt-1">
                    {row.section === "selected"
                      ? "Выбранные"
                      : row.section === "recent"
                        ? "Недавние"
                        : "На машине"}
                  </div>
                {/if}
                {@const checked = isPathSelected(row.path)}
                {@const pending = pendingSet.has(row.path)}
                {@const coveredBy = coveredMap.get(row.path)}
                {@const showFull = hasDuplicateProjectBasename(
                  row.path,
                  catalogSections.allCatalogPaths,
                )}
                {@const trailingSpaces = countTrailingWhitespace(row.path)}
                {@const missingDisabled = !row.exists && !checked}
                {@const isActive = idx === activeIndex}
                {@const compactPath = formatCompactProjectPath(row.path, catalog.homeDir)}
                <button
                  type="button"
                  data-picker-row-index={idx}
                  data-project-path={row.path}
                  disabled={pending || missingDisabled}
                  onclick={() => togglePathLive(row.path)}
                  aria-pressed={checked}
                  class="flex w-full items-start gap-2.5 rounded-md px-[0.5625rem] py-[0.375rem] text-left transition-colors focus-visible:outline-2 focus-visible:outline-focus-ring disabled:cursor-not-allowed disabled:opacity-45 cursor-pointer {isPhone
                    ? 'min-h-[44px]'
                    : 'min-h-[2.25rem]'} {isActive
                    ? 'bg-bg-elevated text-text-primary'
                    : checked
                      ? 'bg-bg-elevated text-text-primary'
                      : 'bg-transparent text-text-primary hover:bg-bg-hover'}"
                >
                  {#if pending}
                    <Icon
                      name="loader-circle"
                      size={14}
                      class="mt-0.5 shrink-0 animate-spin text-text-secondary"
                    />
                  {:else}
                    <span
                      class="mt-0.5 inline-flex h-[0.9375rem] w-[0.9375rem] shrink-0 items-center justify-center rounded-sm border {checked
                        ? 'border-card-active-border bg-primary-bg text-primary-fg'
                        : 'border-border-strong bg-bg-elevated'}"
                    >
                      {#if checked}
                        <Icon name="check" size={11} />
                      {/if}
                    </span>
                  {/if}

                  <span class="min-w-0 flex-1">
                    <span class="flex min-w-0 flex-wrap items-center gap-1.5">
                      {@render kindIcon(row.kind, checked)}
                      <span class="truncate text-[0.8125rem] font-medium leading-[1.125rem] text-text-primary">
                        {formatProjectBasenameDisplay(row.path)}
                      </span>
                      {#if !row.exists}
                        <span class="shrink-0 rounded bg-bg-elevated px-1.5 py-0.5 text-[0.625rem] text-status-warning">
                          не найдена
                        </span>
                      {/if}
                      {#if trailingSpaces > 0}
                        <span class="shrink-0 rounded bg-bg-elevated px-1 py-0.5 text-[0.625rem] text-status-warning">
                          пробел в конце
                        </span>
                      {/if}
                      {#if coveredBy}
                        <span class="max-w-full shrink-0 truncate rounded bg-bg-elevated px-1.5 py-0.5 text-[0.625rem] text-text-secondary">
                          Входит в {formatProjectBasenameDisplay(coveredBy)}
                        </span>
                      {/if}
                    </span>
                    <span
                      class="block break-all whitespace-pre-wrap text-xs leading-[1rem] {showFull
                        ? 'text-text-secondary'
                        : 'text-text-muted'}"
                    >
                      {compactPath}{#if trailingSpaces > 0}<span
                          aria-hidden="true"
                          class="select-none text-status-warning">{"␣".repeat(trailingSpaces)}</span
                        >{/if}
                    </span>
                  </span>
                </button>
              {/if}
            {/each}
          </div>
        {/if}
      {/if}
    </div>
    {/if}

    <!-- Covered nested paths notice (draft mode) -->
    {#if mode === "draft" && reduced.covered.length > 0}
      <div
        data-testid="projects-covered-notice"
        class="shrink-0 border-t border-border-default bg-bg-surface px-3.5 py-1.5 text-[0.6875rem] leading-snug text-text-secondary"
      >
        В запрос пойдёт только родитель (исключено вложенных: {reduced.covered.length}). Для внешней символической ссылки выберите целевую папку отдельно.
      </div>
    {/if}

    <!-- Expandable selected drawer -->
    {#if expandedSelected && reduced.effective.length > 0}
      <div
        bind:this={selectedDrawerEl}
        data-testid="projects-selected-drawer"
        class="picker-selected-drawer shrink-0 max-h-[min(120px,24dvh)] space-y-1 overflow-y-auto overscroll-contain border-t border-border-default bg-bg-surface px-3 py-2"
      >
        <div class="flex items-center justify-between gap-2 text-[0.6875rem] text-text-secondary">
          <span>
            {mode === "session" ? "Привязано" : "В запрос"} ({reduced.effective.length})
          </span>
          {#if mode === "draft" && onClearAll}
            <button
              type="button"
              onclick={() => {
                onClearAll();
                expandedSelected = false;
              }}
              class="text-text-secondary hover:text-text-primary cursor-pointer {isPhone
                ? 'inline-flex min-h-[44px] items-center px-1.5 text-xs'
                : 'text-[0.6875rem]'}"
            >
              Без проекта
            </button>
          {/if}
        </div>
        {#each reduced.effective as path (path)}
          {@const trailingSpaces = countTrailingWhitespace(path)}
          {@const pending = pendingSet.has(path)}
          <div class="flex items-center justify-between gap-2 rounded-md bg-bg-elevated px-2 py-1 text-xs">
            <div class="min-w-0 flex-1">
              <div class="truncate font-medium text-text-primary">
                {formatProjectBasenameDisplay(path)}
              </div>
              <div class="truncate whitespace-pre text-[0.6875rem] leading-[0.9375rem] text-text-muted">
                {formatCompactProjectPath(path, catalog.homeDir)}{#if trailingSpaces > 0}<span
                    aria-hidden="true"
                    class="select-none text-status-warning">{"␣".repeat(trailingSpaces)}</span
                  >{/if}
              </div>
            </div>
            <button
              type="button"
              disabled={pending}
              onclick={() => togglePathLive(path)}
              aria-label="Убрать проект {path}"
              class="inline-flex shrink-0 items-center justify-center rounded text-text-secondary hover:bg-bg-hover hover:text-status-danger disabled:opacity-40 cursor-pointer {isPhone
                ? 'h-11 w-11'
                : 'h-6 w-6'}"
            >
              {#if pending}
                <Icon name="loader-circle" size={11} class="animate-spin" />
              {:else}
                <Icon name="x" size={12} />
              {/if}
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Compact live footer (no Apply button) -->
  <div class="picker-footer flex shrink-0 items-center justify-between gap-2 border-t border-border-subtle bg-bg-surface px-3 py-1.5">
    <div class="min-w-0">
      {#if reduced.effective.length === 0}
        <span data-testid="projects-footer-summary" class="text-xs text-text-muted">
          {mode === "session" ? "Нет привязанных проектов" : "Без проекта"}
        </span>
      {:else}
        <button
          type="button"
          data-testid="projects-footer-summary"
          aria-expanded={expandedSelected}
          onclick={toggleExpandedSelected}
          class="inline-flex max-w-full items-center gap-1 rounded-md px-1.5 py-1 text-xs text-text-primary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
            ? 'min-h-[44px]'
            : ''}"
        >
          <span>
            {mode === "session" ? "Привязано" : "Выбрано"}: {reduced.effective.length}
            {#if reduced.covered.length > 0}
              <span class="text-text-muted"> (+{reduced.covered.length} влож.)</span>
            {/if}
          </span>
          <Icon
            name={expandedSelected ? "chevron-down" : "chevron-up"}
            size={12}
            class="shrink-0"
          />
        </button>
      {/if}
    </div>

    {#if runningCloneCount > 0}
      <span
        data-testid="projects-footer-cloning"
        class="shrink-0 text-xs font-medium tabular-nums text-accent"
      >
        Клонируется: {runningCloneCount}
      </span>
    {:else if mode === "draft" && reduced.effective.length > 0 && onClearAll}
      <button
        type="button"
        data-testid="projects-clear-all"
        onclick={() => {
          onClearAll();
          expandedSelected = false;
        }}
        class="rounded-md px-2 py-1 text-xs text-text-secondary transition-colors hover:bg-bg-hover hover:text-text-primary cursor-pointer {isPhone
          ? 'min-h-[44px] px-3'
          : ''}"
      >
        Без проекта
      </button>
    {/if}
  </div>
{/snippet}

<Tooltip
  text={mode === "session" ? "Привязать проект" : "Проекты сессии"}
  detail={disabledReason}
  disabled={open || (!disabledReason && mode === "draft")}
  placement={mode === "session" ? "left" : "bottom"}
>
  {#if isPhone}
    <Dialog.Root {open} onOpenChange={handleOpenChange}>
      <Dialog.Trigger {disabled}>
        {#snippet child({ props })}
          {#if triggerSnippet}
            {@render triggerSnippet(props, setTriggerRef)}
          {:else}
            {@render defaultTriggerButton(props)}
          {/if}
        {/snippet}
      </Dialog.Trigger>
      <Dialog.Portal>
        <Dialog.Overlay
          style="z-index: var(--zavod-z-scrim);"
          class="fixed inset-0 z-[var(--zavod-z-scrim)] bg-[var(--zavod-bg-scrim)]"
        />
        <Dialog.Content
          aria-label="Проекты"
          data-testid="{testIdPrefix}-menu"
          onEscapeKeydown={(e) => {
            if (cloneMode) {
              e.preventDefault();
              exitCloneMode();
              return;
            }
            restoreFocusOnClose = true;
          }}
          onOpenAutoFocus={handleOpenAutoFocus}
          onCloseAutoFocus={handleCloseAutoFocus}
          style="z-index: var(--zavod-z-menu);"
          class="zavod-project-picker-sheet fixed inset-x-0 bottom-0 z-[var(--zavod-z-menu)] flex max-h-[min(86dvh,calc(100dvh-16px))] w-full flex-col overflow-hidden rounded-t-[0.8125rem] border-t border-border-default bg-bg-surface text-text-primary shadow-popover focus:outline-none"
        >
          {@render pickerBody()}
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  {:else}
    <Popover.Root {open} onOpenChange={handleOpenChange}>
      <Popover.Trigger {disabled}>
        {#snippet child({ props })}
          {#if triggerSnippet}
            {@render triggerSnippet(props, setTriggerRef)}
          {:else}
            {@render defaultTriggerButton(props)}
          {/if}
        {/snippet}
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          side={preferredPopoverSide}
          align={popoverAlign}
          sideOffset={popoverSideOffset}
          collisionPadding={8}
          avoidCollisions={true}
          sticky="always"
          trapFocus={false}
          data-testid="{testIdPrefix}-menu"
          onEscapeKeydown={(e) => {
            if (cloneMode) {
              e.preventDefault();
              exitCloneMode();
              return;
            }
            restoreFocusOnClose = true;
          }}
          onOpenAutoFocus={handleOpenAutoFocus}
          onCloseAutoFocus={handleCloseAutoFocus}
          style="z-index: var(--zavod-z-menu);"
          class="z-[var(--zavod-z-menu)] flex w-[min(468px,calc(100vw-24px))] max-h-[min(460px,var(--bits-popover-content-available-height,calc(100dvh-16px)))] flex-col overflow-hidden rounded-xl border border-border-default bg-bg-surface text-text-primary shadow-popover focus:outline-none"
        >
          {@render pickerBody()}
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  {/if}
</Tooltip>

<style>
  @media (max-height: 520px) {
    :global(.zavod-project-picker-sheet) {
      max-height: calc(100dvh - 12px);
    }

    .picker-main {
      display: block;
      overflow-y: auto;
      overflow-x: hidden;
      overscroll-behavior: contain;
    }

    .picker-list {
      overflow-y: visible;
    }

    .picker-selected-drawer {
      max-height: none;
      overflow-y: visible;
    }

    .picker-footer {
      padding-block: 0.375rem;
    }
  }
</style>
