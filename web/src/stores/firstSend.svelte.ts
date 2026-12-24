import type {
  AttachmentRef,
  Capabilities,
  NodeInfo,
  Schemas,
  Session,
  SessionSummary,
} from "../gen/client.js";
import { ApiError, type ZavodApi } from "../lib/api.js";
import {
  validateInlineImageBudget,
  type InlineImageBudgetItem,
  type InlineImageBudgetResult,
} from "../lib/attachmentBudget.js";
import type {
  IntakeAddress,
  IntakeReceipt,
  NodeIntakeRoute,
} from "../lib/commandIntakeModel.js";
import { isNonEmptyString } from "../lib/firstSendApi.js";
import {
  isOptimizableImageFile,
  optimizeImageForUpload,
} from "../lib/imageOptimize.js";
import { reduceCoveredProjectPaths } from "../lib/projectPaths.js";
import {
  createEmptyFirstSendDraft,
  createPendingFile,
  deduplicatePaths,
  findDraftCapabilityConflicts,
  freezePendingInput,
  getAllowedServiceTierIds,
  getAllowedThinkingLevels,
  hasUnverifiedActiveFiles,
  populateMissingDraftCapabilities,
  reconcileDraftWithCapabilities,
  requiresExplicitRemoval,
  resolveServiceTierForModel,
  resolveThinkingLevelForModel,
  validateLaunchDraft,
  type FirstSendActionResult,
  type FirstSendAttempt,
  type FirstSendDraft,
  type FirstSendFile,
  type FirstSendHandoff,
  type NewSessionDefaults,
  type PendingLaunchPhase,
  type PersistedFirstSendAttemptLink,
  type SidebarPendingLaunch,
  type TextSelection,
} from "../lib/firstSendState.js";
import {
  acceptedDeliveryIssue,
  applyCreateFailure,
  applyInputFailure,
  applyUploadFailure,
  assertCreateSessionResponse,
  assertSubmitInputResponse,
  assertUploadResponse,
  classifyFirstSendError,
  findContinuationBlocker,
  INTEGRITY_CONFLICT_MESSAGE,
  readConflictReason,
} from "../lib/firstSendTransitions.js";
import { KnownProjectsCatalog } from "../lib/knownProjectsCatalog.svelte.js";
import {
  getPermissionModeKind,
  isPermissionModeKind,
} from "../lib/permissionModes.js";
import { UPLOAD_CANCELED_MESSAGE } from "../lib/sessionUploads.js";
import { sessionAddressKey } from "../lib/sessionList.js";
import { uuidv7 } from "../lib/uuidv7.js";

export const FIRST_SEND_DRAFT_STORAGE_KEY = "zavod.firstSendDraft.v1";

function readSyncPreference(mode: string): boolean {
  try {
    return window.localStorage.getItem("zavod.syncRepos." + mode) === "1";
  } catch {
    return false;
  }
}

function projectBases(
  input: unknown,
  paths: readonly string[],
): Record<string, string> {
  if (!input || typeof input !== "object") return {};
  const { effective } = reduceCoveredProjectPaths(paths);
  return Object.fromEntries(
    Object.entries(input).filter(([path, value]) =>
      effective.includes(path) && typeof value === "string" &&
        (value === "skip" || /^refs\/(heads|remotes)\//.test(value)),
    ),
  );
}

export type FirstSendStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;

export interface FirstSendStoreOptions {
  readonly api: ZavodApi;
  readonly getNode: (nodeId: string) => NodeInfo | undefined;
  readonly isConnected?: () => boolean;
  readonly generateId?: () => string;
  readonly getPreferredPermissionModes?: () => Readonly<Record<string, string>>;
  /** Per-node preferred harness/model for new sessions (`NodeInfo.newSessionDefaults`). */
  readonly getNewSessionDefaults?: (nodeId: string) => NewSessionDefaults | undefined;
  /** Optional callback to synchronize Git pull/fetch toggle back to node workspace settings. */
  readonly onSyncReposChanged?: (
    nodeId: string,
    mode: "worktree" | "checkout",
    enabled: boolean,
  ) => void;
  readonly storage?: FirstSendStorage | null;
  readonly knownProjects?: KnownProjectsCatalog;
  readonly lookupReceipt?: (address: IntakeAddress) => Promise<IntakeReceipt | undefined>;
  readonly getRoute?: (nodeId: string) => NodeIntakeRoute;
  readonly optimizeImage?: (file: File) => Promise<File>;
}

function getDefaultStorage(): FirstSendStorage | null {
  try {
    if (typeof window !== "undefined" && window.sessionStorage) {
      return window.sessionStorage;
    }
  } catch {
    // Restricted environments may block sessionStorage access.
  }
  return null;
}

interface PersistedFirstSendPayload {
  readonly draft: FirstSendDraft;
  readonly pendingAttachmentNames: string[];
  readonly restoredAttachmentNames: string[];
  readonly attempt: PersistedFirstSendAttemptLink | null;
}

function filePersistedName(item: FirstSendFile): string {
  return item.ref?.name ?? item.file?.name ?? item.restoredName ?? "";
}

function parsePersistedAttemptLink(raw: unknown): PersistedFirstSendAttemptLink | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const obj = raw as Record<string, unknown>;
  const nodeId = typeof obj.nodeId === "string" ? obj.nodeId.trim() : "";
  const createCommandId =
    typeof obj.createCommandId === "string" ? obj.createCommandId.trim() : "";
  if (!nodeId || !createCommandId) return null;
  const nodeEpoch = typeof obj.nodeEpoch === "string" ? obj.nodeEpoch.trim() : "";
  const sessionId =
    typeof obj.sessionId === "string" && obj.sessionId.trim().length > 0
      ? obj.sessionId.trim()
      : null;
  const attachmentIds: string[] = [];
  if (Array.isArray(obj.attachmentIds)) {
    for (const item of obj.attachmentIds) {
      if (typeof item === "string") {
        const trimmed = item.trim();
        if (trimmed && !attachmentIds.includes(trimmed)) {
          attachmentIds.push(trimmed);
        }
      }
    }
  }
  const inputCommandId =
    typeof obj.inputCommandId === "string" && obj.inputCommandId.trim().length > 0
      ? obj.inputCommandId.trim()
      : null;
  return {
    nodeId,
    nodeEpoch,
    createCommandId,
    sessionId,
    attachmentIds,
    inputCommandId,
  };
}

function loadPersistedDraft(
  storage: FirstSendStorage | null,
): PersistedFirstSendPayload | null {
  if (!storage) return null;
  let raw: string | null = null;
  try {
    raw = storage.getItem(FIRST_SEND_DRAFT_STORAGE_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as Record<string, unknown> | null;
    if (!parsed || typeof parsed !== "object") return null;
    const rawDraft =
      parsed.draft && typeof parsed.draft === "object"
        ? (parsed.draft as Record<string, unknown>)
        : parsed;
    const text = typeof rawDraft.text === "string" ? rawDraft.text : "";
    let selection: TextSelection | null = null;
    if (rawDraft.selection && typeof rawDraft.selection === "object") {
      const sel = rawDraft.selection as Record<string, unknown>;
      if (
        typeof sel.start === "number" &&
        typeof sel.end === "number" &&
        Number.isFinite(sel.start) &&
        Number.isFinite(sel.end)
      ) {
        const start = Math.max(0, Math.min(text.length, Math.trunc(sel.start)));
        const end = Math.max(start, Math.min(text.length, Math.trunc(sel.end)));
        selection = { start, end };
      }
    }
    const readOptionalString = (value: unknown): string | null =>
      typeof value === "string" && value.length > 0 ? value : null;
    const rawKind = rawDraft.permissionModeKind;
    const permissionModeKind = isPermissionModeKind(rawKind) ? rawKind : null;
    const projectPaths = Array.isArray(rawDraft.projectPaths)
      ? deduplicatePaths(
          rawDraft.projectPaths.filter((p): p is string => typeof p === "string"),
        )
      : [];
    const readOptionalTask = (value: unknown): Schemas["SessionTask"] | null => {
      if (!value || typeof value !== "object") return null;
      const obj = value as Record<string, unknown>;
      const key = typeof obj.key === "string" ? obj.key.trim() : "";
      if (!key || /\s/.test(key)) return null;
      const title = typeof obj.title === "string" ? obj.title.trim() : "";
      const url = typeof obj.url === "string" ? obj.url.trim() : "";
      const source = obj.source === "jira" || obj.source === "manual" ? obj.source : undefined;
      return {
        key,
        ...(title ? { title } : {}),
        ...(url ? { url } : {}),
        ...(source ? { source } : {}),
      };
    };
    const draft: FirstSendDraft = {
      text,
      selection,
      nodeId: readOptionalString(rawDraft.nodeId),
      projectPaths,
      baseByProject: projectBases(rawDraft.baseByProject, projectPaths),
      worktreeBranch:
        typeof rawDraft.worktreeBranch === "string" ? rawDraft.worktreeBranch : "",
      harness: readOptionalString(rawDraft.harness),
      modelId: readOptionalString(rawDraft.modelId),
      thinkingLevel: readOptionalString(rawDraft.thinkingLevel),
      serviceTier: readOptionalString(rawDraft.serviceTier),
      permissionMode: readOptionalString(rawDraft.permissionMode),
      permissionModeKind,
      inheritedPermissionPreference: rawDraft.inheritedPermissionPreference === null ||
        typeof rawDraft.inheritedPermissionPreference === "string" ? rawDraft.inheritedPermissionPreference : undefined,
      ...(rawDraft.launchChoiceExplicit === true ? { launchChoiceExplicit: true } : {}),
      title: typeof rawDraft.title === "string" ? rawDraft.title : "",
      task: readOptionalTask(rawDraft.task),
    };
    const restoredAttachmentNames = Array.isArray(parsed.pendingAttachmentNames)
      ? parsed.pendingAttachmentNames.map((name) =>
          typeof name === "string" ? name.trim() : "",
        )
      : [];
    const pendingAttachmentNames = restoredAttachmentNames.filter((name) => name.length > 0);
    const attempt = parsePersistedAttemptLink(parsed.attempt);
    return { draft, pendingAttachmentNames, restoredAttachmentNames, attempt };
  } catch {
    return null;
  }
}

const DISCONNECTED_REASON =
  "Нет связи с сервером. Текст остался в этой вкладке, повторите после восстановления связи.";

const REPLACEABLE_STATUSES = new Set<FirstSendFile["status"]>([
  "failed",
  "needs_node_confirmation",
  "integrity_conflict",
  "uncertain",
]);

function nowIso(): string {
  return new Date(Date.now()).toISOString();
}

function derivePendingLaunchTitle(
  explicitTitle: string | undefined,
  text: string,
): string {
  const trimmedTitle = explicitTitle?.trim();
  if (trimmedTitle) return trimmedTitle;
  const compact = text.trim().replace(/\s+/g, " ");
  if (compact) {
    return compact.length > 60 ? `${compact.slice(0, 60).trimEnd()}…` : compact;
  }
  return "Новая сессия";
}

function projectPathBasename(path: string | undefined): string | undefined {
  if (!path) return undefined;
  const trimmed = path.replace(/[\\/]+$/, "");
  if (!trimmed) return undefined;
  const parts = trimmed.split(/[\\/]/);
  return parts[parts.length - 1] || trimmed;
}

interface BackgroundLaunchRecord {
  readonly createCommandId: string;
  readonly nodeId: string;
  readonly createRequest: Readonly<Schemas["CreateSessionRequest"]>;
  readonly text: string;
  readonly files: FirstSendFile[];
  readonly createdAt: string;
  attempt: FirstSendAttempt;
  phase: PendingLaunchPhase;
  error: string | null;
  preparationError: Schemas["ProjectPreparationError"] | null;
}

/**
 * Single in-memory owner of the home first-send draft and sequential
 * create -> upload -> send pipeline. Cross-reload command reconciliation is
 * owned solely by `CommandIntake`.
 */
export class FirstSendStore {
  draft = $state<FirstSendDraft>(createEmptyFirstSendDraft());
  files = $state<FirstSendFile[]>([]);
  pendingAttachmentNames = $state<string[]>([]);
  attempt = $state<FirstSendAttempt | null>(null);
  attemptCreatedAt = $state<string | null>(null);
  activity = $state<"idle" | "submitting" | "reconciling">("idle");
  onHomeView = $state(true);
  lastCompletedHandoff = $state.raw<FirstSendHandoff | null>(null);
  recoveryNotice = $state<string | null>(null);
  preparationError = $state<Schemas["ProjectPreparationError"] | null>(null);
  backgroundLaunches = $state<BackgroundLaunchRecord[]>([]);
  recentlyDispatchedKeys = $state<Record<string, true>>({});
  private readonly recentlyDispatchedTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  private readonly backgroundCleanupTimers: Record<string, ReturnType<typeof setTimeout>> =
    Object.create(null);
  private readonly backgroundUploadControllers: Record<string, AbortController> =
    Object.create(null);
  private syncPreferences = $state({
    worktree: readSyncPreference("worktree"),
    checkout: readSyncPreference("checkout"),
  });
  private syncOverrides = $state.raw<{
    worktree?: {
      readonly value: boolean;
      readonly workspaceRef: NodeInfo["workspace"];
    };
    checkout?: {
      readonly value: boolean;
      readonly workspaceRef: NodeInfo["workspace"];
    };
  }>({});
  private gitMode = $derived<"worktree" | "checkout">(
    this.draft.worktreeBranch.trim() ? "worktree" : "checkout",
  );
  readonly knownProjects: KnownProjectsCatalog;

  private attemptNeedsRecovery = $state(false);
  private readonly api: ZavodApi;
  private readonly getNode: (nodeId: string) => NodeInfo | undefined;
  private readonly isConnected: () => boolean;
  private readonly generateId: () => string;
  private readonly getPreferredPermissionModes: () => Readonly<Record<string, string>>;
  private readonly getNewSessionDefaults: (nodeId: string) => NewSessionDefaults | undefined;
  private readonly onSyncReposChanged?: (
    nodeId: string,
    mode: "worktree" | "checkout",
    enabled: boolean,
  ) => void;
  private readonly storage: FirstSendStorage | null;

  defaultGitMode = $derived.by<"worktree" | "checkout">(() =>
    this.draft.nodeId &&
      this.getNode(this.draft.nodeId)?.workspace?.defaultGitMode === "worktree"
      ? "worktree"
      : "checkout",
  );
  private resolveSyncMode(mode: "worktree" | "checkout"): boolean {
    const workspace = this.draft.nodeId
      ? this.getNode(this.draft.nodeId)?.workspace
      : undefined;
    const nodeVal =
      mode === "worktree"
        ? workspace?.syncReposWorktree
        : workspace?.syncReposCheckout;
    const override = this.syncOverrides[mode];
    if (override !== undefined && override.workspaceRef === workspace) {
      return override.value;
    }
    return nodeVal ?? this.syncPreferences[mode];
  }

  syncCheckout = $derived(this.resolveSyncMode("checkout"));
  syncWorktree = $derived(this.resolveSyncMode("worktree"));
  syncRepos = $derived(
    this.gitMode === "worktree" ? this.syncWorktree : this.syncCheckout,
  );
  private readonly lookupReceipt?: (address: IntakeAddress) => Promise<IntakeReceipt | undefined>;
  private readonly getRoute?: (nodeId: string) => NodeIntakeRoute;
  private readonly optimizeImage: (file: File) => Promise<File>;
  private readonly optimizedFiles = new WeakSet<File>();
  private readonly uploadControllers: Record<string, AbortController> = Object.create(null);
  private restoredAttemptLink: PersistedFirstSendAttemptLink | null = null;
  private attemptEpoch = 0;

  constructor(options: FirstSendStoreOptions) {
    this.api = options.api;
    this.getNode = options.getNode;
    this.isConnected = options.isConnected ?? (() => true);
    this.generateId = options.generateId ?? uuidv7;
    this.getPreferredPermissionModes = options.getPreferredPermissionModes ?? (() => ({}));
    this.getNewSessionDefaults = options.getNewSessionDefaults ?? (() => undefined);
    this.onSyncReposChanged = options.onSyncReposChanged;
    this.storage =
      options.storage === undefined ? getDefaultStorage() : options.storage;
    this.lookupReceipt = options.lookupReceipt;
    this.getRoute = options.getRoute;
    this.optimizeImage = options.optimizeImage ?? optimizeImageForUpload;
    const restored = loadPersistedDraft(this.storage);
    if (restored) {
      this.draft = restored.draft;
      if (restored.attempt) {
        this.pendingAttachmentNames = [];
        this.hydrateRestoredAttempt(restored.attempt, restored.restoredAttachmentNames);
      } else {
        this.pendingAttachmentNames = restored.pendingAttachmentNames;
      }
    }
    this.knownProjects =
      options.knownProjects ?? new KnownProjectsCatalog(this.api, this.getNode);
  }

  busy = $derived(this.activity !== "idle");
  isLaunchLocked = $derived(this.busy || this.attempt !== null);
  needsRestoredReconciliation = $derived(
    Boolean(
      this.attempt?.restored && this.attempt.reconciliationState === "pending",
    ),
  );
  showRecoveryPanel = $derived(
    this.attempt !== null &&
      (this.attemptNeedsRecovery || this.activity !== "submitting"),
  );

  pendingSidebarLaunches = $derived.by<readonly SidebarPendingLaunch[]>(() => {
    const out: SidebarPendingLaunch[] = [];
    const cur = this.attempt;
    if (cur && (this.activity === "submitting" || this.showRecoveryPanel)) {
      const hasError =
        this.showRecoveryPanel &&
        Boolean(cur.issue || this.recoveryNotice || this.preparationError);
      const phase: PendingLaunchPhase = hasError
        ? "error"
        : cur.input.kind === "accepted"
          ? "dispatching"
          : "creating";
      const projectPaths = cur.createRequest?.projectPaths ?? this.draft.projectPaths;
      out.push({
        key: cur.createCommandId,
        createCommandId: cur.createCommandId,
        nodeId: cur.nodeId,
        sessionId: cur.sessionId,
        title: derivePendingLaunchTitle(
          cur.createRequest?.title ?? this.draft.title,
          this.draft.text,
        ),
        harness: cur.createRequest?.harness ?? this.draft.harness ?? "",
        projectCount: projectPaths.length,
        firstProjectName: projectPathBasename(projectPaths[0]),
        createdAt: this.attemptCreatedAt ?? nowIso(),
        phase,
        error: hasError
          ? (cur.issue?.message ?? this.recoveryNotice ?? "Не удалось запустить сессию.")
          : null,
        canRetry: hasError && findContinuationBlocker(cur, this.files) === null,
        source: "primary",
      });
    }
    for (const launch of this.backgroundLaunches) {
      const projectPaths = launch.createRequest.projectPaths ?? [];
      out.push({
        key: launch.createCommandId,
        createCommandId: launch.createCommandId,
        nodeId: launch.nodeId,
        sessionId: launch.attempt.sessionId,
        title: derivePendingLaunchTitle(launch.createRequest.title, launch.text),
        harness: launch.createRequest.harness,
        projectCount: projectPaths.length,
        firstProjectName: projectPathBasename(projectPaths[0]),
        createdAt: launch.createdAt,
        phase: launch.phase,
        error: launch.error,
        canRetry:
          launch.phase === "error" &&
          findContinuationBlocker(launch.attempt, launch.files) === null,
        source: "background",
      });
    }
    return out;
  });

  isInputFrozen = $derived.by<boolean>(() => {
    const cur = this.attempt;
    return Boolean(
      cur &&
        (cur.reconciliationState === "pending" ||
          cur.reconciliationState === "checking" ||
          cur.input.kind === "uncertain" ||
          (cur.input.kind === "accepted" && cur.input.deliveryState !== "not_sent")),
    );
  });

  isTextLocked = $derived.by<boolean>(() => {
    if (this.busy) return true;
    const cur = this.attempt;
    if (!cur) return false;
    if (cur.reconciliationState === "pending" || cur.reconciliationState === "checking") {
      return true;
    }
    if (cur.sessionId === null) return true;
    if (cur.input.kind === "uncertain") return cur.input.pending !== null;
    if (cur.input.kind === "accepted") return cur.input.deliveryState !== "not_sent";
    return false;
  });

  getNodeIntakeRoute(nodeId: string): NodeIntakeRoute | undefined {
    return this.getRoute?.(nodeId);
  }

  acceptedAttachments = $derived.by<AttachmentRef[]>(() =>
    this.files.flatMap((item) =>
      item.status === "accepted" && item.ref !== null ? [item.ref] : [],
    ),
  );

  capabilityConflicts = $derived.by<string[]>(() => {
    if (this.attempt !== null || !this.draft.nodeId) return [];
    const node = this.getNode(this.draft.nodeId);
    if (!node || node.state !== "online") return [];
    return findDraftCapabilityConflicts(this.draft, node.capabilities);
  });

  setOnHomeView(active: boolean): void {
    this.onHomeView = active;
  }

  setText(text: string): void {
    if (!this.isTextLocked) {
      this.draft = { ...this.draft, text };
      this.persistDraft();
    }
  }

  setSelection(selection: TextSelection | null): void {
    this.draft = { ...this.draft, selection };
    this.persistDraft();
  }

  setTitle(title: string): void {
    if (!this.isLaunchLocked) {
      this.draft = { ...this.draft, title };
      this.persistDraft();
    }
  }

  setTask(task: Schemas["SessionTask"] | null): void {
    if (this.isLaunchLocked) return;
    if (!task) {
      this.draft = { ...this.draft, task: null };
      this.persistDraft();
      return;
    }
    const key = task.key.trim();
    if (!key) return;
    const title = task.title?.trim() ?? "";
    const url = task.url?.trim() ?? "";
    this.draft = {
      ...this.draft,
      task: {
        key,
        ...(title ? { title } : {}),
        ...(url ? { url } : {}),
        source: task.source ?? "manual",
      },
    };
    this.persistDraft();
  }

  setNodeId(nodeId: string | null): void {
    if (this.isLaunchLocked || this.draft.nodeId === nodeId) return;
    const isInitialAutoSelect =
      this.draft.nodeId === null &&
      this.draft.text.length === 0 &&
      this.draft.title.length === 0 &&
      this.draft.projectPaths.length === 0 &&
      this.draft.worktreeBranch.length === 0 &&
      this.files.length === 0 &&
      this.pendingAttachmentNames.length === 0;
    this.knownProjects.cancel(this.draft.nodeId);
    this.preparationError = null;
    this.syncOverrides = {};
    const node = nodeId ? this.getNode(nodeId) : undefined;
    const defaults = nodeId ? this.getNewSessionDefaults(nodeId) : undefined;
    // A launch selection carried over from another node was not chosen for
    // this one: let the target node's new-session defaults decide instead.
    const resetLaunch = defaults !== undefined && !this.draft.launchChoiceExplicit;
    const base: FirstSendDraft = {
      ...this.draft,
      nodeId,
      projectPaths: [],
      worktreeBranch: "",
      baseByProject: {},
      ...(resetLaunch
        ? { harness: null, modelId: null, thinkingLevel: null, serviceTier: null }
        : {}),
    };
    this.draft = node
      ? reconcileDraftWithCapabilities(
          base,
          node.capabilities,
          this.getPreferredPermissionModes(),
          defaults,
        )
      : {
          ...base,
          harness: null,
          modelId: null,
          thinkingLevel: null,
          serviceTier: null,
          permissionMode: null,
          permissionModeKind: null,
        };
    if (nodeId !== null && this.files.length > 0) {
      this.files = this.files.map((item) =>
        item.status === "removed"
          ? item
          : { ...item, status: "needs_node_confirmation", issue: null },
      );
    }
    if (!isInitialAutoSelect) {
      this.persistDraft();
    }
  }

  setProjectPaths(paths: readonly string[]): void {
    if (!this.isLaunchLocked) {
      const nextPaths = deduplicatePaths(paths);
      this.preparationError = null;
      this.draft = {
        ...this.draft,
        projectPaths: nextPaths,
        baseByProject: projectBases(this.draft.baseByProject, nextPaths),
        worktreeBranch: nextPaths.length === 0 ? "" : this.draft.worktreeBranch,
      };
      this.persistDraft();
    }
  }

  setWorktreeBranch(branch: string): void {
    if (!this.isLaunchLocked) {
      this.preparationError = null;
      const previous = this.draft.worktreeBranch.trim();
      const next = branch.trim();
      const bases = { ...this.draft.baseByProject };
      for (const [path, ref] of Object.entries(bases)) {
        // Continuing a remote task branch is specific to its original name.
        if (Boolean(previous) !== Boolean(next) ||
            (previous !== next && ref.startsWith("refs/remotes/") &&
              ref.split("/").slice(3).join("/") === previous)) {
          delete bases[path];
        }
      }
      this.draft = { ...this.draft, worktreeBranch: branch, baseByProject: bases };
      this.persistDraft();
    }
  }

  setSyncRepos(enabled: boolean, mode: "worktree" | "checkout" = this.gitMode): void {
    if (this.isLaunchLocked) return;
    this.preparationError = null;
    this.syncPreferences[mode] = enabled;
    const workspaceRef = this.draft.nodeId
      ? this.getNode(this.draft.nodeId)?.workspace
      : undefined;
    this.syncOverrides = {
      ...this.syncOverrides,
      [mode]: { value: enabled, workspaceRef },
    };
    if (mode === "checkout" && !enabled && !this.draft.worktreeBranch.trim()) {
      this.draft = { ...this.draft, baseByProject: {} };
      this.persistDraft();
    }
    try {
      window.localStorage.setItem("zavod.syncRepos." + mode, enabled ? "1" : "0");
    } catch {
      // The preference remains usable in memory.
    }
    if (this.draft.nodeId) {
      this.onSyncReposChanged?.(this.draft.nodeId, mode, enabled);
    }
  }

  setProjectBase(path: string, ref: string): void {
    if (this.isLaunchLocked || !this.draft.projectPaths.includes(path)) return;
    const bases = { ...this.draft.baseByProject };
    if (ref) bases[path] = ref;
    else delete bases[path];
    this.draft = { ...this.draft, baseByProject: bases };
    if (this.preparationError?.path === path) this.preparationError = null;
    this.persistDraft();
  }

  async getProjectBranches(nodeId: string, path: string, signal: AbortSignal) {
    if (!this.api.getProjectBranches) throw new Error("Branch discovery unavailable");
    return this.api.getProjectBranches(nodeId, path, signal);
  }

  setHarness(harness: string | null): void {
    if (this.isLaunchLocked) return;
    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    this.draft =
      node && harness
        ? reconcileDraftWithCapabilities(
            { ...this.draft, harness, launchChoiceExplicit: true },
            node.capabilities,
            this.getPreferredPermissionModes(),
            this.getNewSessionDefaults(node.nodeId),
          )
        : {
            ...this.draft,
            harness,
            launchChoiceExplicit: true,
            modelId: null,
            thinkingLevel: null,
            serviceTier: null,
            permissionMode: null,
            permissionModeKind: null,
          };
    this.persistDraft();
  }

  setModelId(modelId: string | null): void {
    if (this.isLaunchLocked) return;
    if (modelId === null) {
      this.draft = {
        ...this.draft,
        modelId: null,
        thinkingLevel: null,
        serviceTier: null,
        launchChoiceExplicit: true,
      };
      this.persistDraft();
      return;
    }
    const cap = this.selectedCapability();
    const model = cap?.models.find((m) => m.id === modelId);
    if (!cap || !model) return;
    this.draft = {
      ...this.draft,
      launchChoiceExplicit: true,
      modelId: model.id,
      thinkingLevel: resolveThinkingLevelForModel(cap, model, this.draft.thinkingLevel),
      serviceTier: resolveServiceTierForModel(cap, model, this.draft.serviceTier),
    };
    this.persistDraft();
  }

  setThinkingLevel(thinkingLevel: string | null): void {
    if (this.isLaunchLocked) return;
    if (
      thinkingLevel !== null &&
      !getAllowedThinkingLevels(this.selectedCapability(), this.draft.modelId).includes(
        thinkingLevel,
      )
    ) {
      return;
    }
    this.draft = { ...this.draft, thinkingLevel, launchChoiceExplicit: true };
    this.persistDraft();
  }

  setServiceTier(serviceTier: string | null): void {
    if (this.isLaunchLocked) return;
    if (
      serviceTier !== null &&
      !getAllowedServiceTierIds(this.selectedCapability(), this.draft.modelId).includes(
        serviceTier,
      )
    ) {
      return;
    }
    this.draft = { ...this.draft, serviceTier, launchChoiceExplicit: true };
    this.persistDraft();
  }

  setPermissionMode(permissionMode: string | null): void {
    if (this.isLaunchLocked) return;
    if (permissionMode === null) {
      this.draft = {
        ...this.draft,
        permissionMode: null,
        permissionModeKind: null,
      };
      this.persistDraft();
      return;
    }
    const cap = this.selectedCapability();
    if (!cap || !cap.permissionModes.includes(permissionMode)) return;
    this.draft = {
      ...this.draft,
      permissionMode,
      permissionModeKind: getPermissionModeKind(cap.permissionModeKinds, permissionMode),
      inheritedPermissionPreference: undefined,
    };
    this.persistDraft();
  }

  syncCapabilities(nodeId: string, capabilities: readonly Capabilities[]): void {
    if (this.isLaunchLocked || this.draft.nodeId !== nodeId) return;
    const next = populateMissingDraftCapabilities(
      this.draft,
      capabilities,
      this.getPreferredPermissionModes(),
      this.getNewSessionDefaults(nodeId),
    );
    if (next !== this.draft) {
      this.draft = next;
      this.persistDraft();
    }
  }

  addFiles(newFiles: readonly File[]): void {
    if (this.busy || newFiles.length === 0 || this.isInputFrozen) return;
    this.pendingAttachmentNames = [];
    this.files = [
      ...this.files,
      ...newFiles.map((file) => createPendingFile(this.generateId(), file)),
    ];
    this.persistDraft();
  }

  clearRecoveryNotice(): void {
    this.recoveryNotice = null;
  }

  clearPendingAttachmentNames(): void {
    if (this.pendingAttachmentNames.length === 0) return;
    this.pendingAttachmentNames = [];
    this.persistDraft();
  }

  confirmFileForCurrentNode(attachmentId: string): boolean {
    if (this.busy || this.attempt !== null) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || item.status !== "needs_node_confirmation") return false;
    this.updateFile(attachmentId, { status: "pending", issue: null });
    return true;
  }

  confirmAllFilesForCurrentNode(): void {
    if (this.busy || this.attempt !== null) return;
    this.files = this.files.map((item) =>
      item.status === "needs_node_confirmation"
        ? { ...item, status: "pending", issue: null }
        : item,
    );
  }

  removeFile(attachmentId: string): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || requiresExplicitRemoval(item)) return false;
    if (this.attempt) {
      this.updateFile(attachmentId, {
        status: "removed",
        file: null,
        ref: null,
        restoredName: null,
        issue: null,
      });
      this.clearPayloadTooLargeAttemptIssue();
      this.persistDraft();
      return true;
    }
    this.files = this.files.filter((f) => f.attachmentId !== attachmentId);
    this.persistDraft();
    return true;
  }

  acknowledgeAndRemoveFile(attachmentId: string): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || !requiresExplicitRemoval(item)) return false;
    this.updateFile(attachmentId, {
      status: "removed",
      file: null,
      ref: null,
      restoredName: null,
      issue: null,
    });
    this.clearPayloadTooLargeAttemptIssue();
    this.persistDraft();
    return true;
  }

  replaceFile(attachmentId: string, newFile: File): boolean {
    if (this.busy || this.isInputFrozen) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || !REPLACEABLE_STATUSES.has(item.status)) return false;
    const replacement = createPendingFile(this.generateId(), newFile);
    this.files = this.files.map((f) => (f.attachmentId === attachmentId ? replacement : f));
    this.clearPayloadTooLargeAttemptIssue();
    this.persistDraft();
    return true;
  }

  cancelUpload(attachmentId: string): boolean {
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || item.status !== "uploading") return false;
    const controller = this.uploadControllers[attachmentId];
    if (!controller) return false;
    controller.abort();
    return true;
  }

  async reconcileFile(attachmentId: string): Promise<boolean> {
    if (this.activity !== "idle") return false;
    const cur = this.attempt;
    if (!cur?.sessionId) return false;
    const item = this.files.find((f) => f.attachmentId === attachmentId);
    if (!item || item.status !== "uncertain") return false;
    const targetError = this.checkTargetOnline(cur.nodeId);
    if (targetError) {
      this.updateFile(attachmentId, {
        issue: { code: "node_offline", message: targetError },
      });
      return false;
    }
    const sessionId = cur.sessionId;
    const epoch = this.attemptEpoch;
    this.activity = "reconciling";
    try {
      const rawRef = await this.api.getSessionUpload(cur.nodeId, sessionId, attachmentId);
      if (!this.isActive(epoch)) return false;
      const ref = assertUploadResponse(rawRef, attachmentId);
      this.updateFile(attachmentId, { status: "accepted", ref, issue: null });
      this.persistDraft();
      return true;
    } catch (err) {
      if (!this.isActive(epoch)) return false;
      const classified = classifyFirstSendError(err, "upload_reconcile");
      if (classified.isIntegrityConflict) {
        this.updateFile(attachmentId, {
          status: "integrity_conflict",
          ref: null,
          issue: classified.issue,
        });
      } else if (classified.isNotFound && item.file === null) {
        this.updateFile(attachmentId, {
          status: "failed",
          ref: null,
          issue: {
            code: "not_found",
            message: "Файл не найден на машине. Выберите файл заново или уберите его.",
          },
        });
      } else {
        this.updateFile(attachmentId, {
          status: "uncertain",
          ref: null,
          issue: classified.issue,
        });
      }
      return false;
    } finally {
      if (epoch === this.attemptEpoch) {
        this.activity = "idle";
      }
    }
  }

  async submit(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    if (this.attempt) return this.continueAttempt();
    if (!this.isConnected()) return { kind: "invalid", reason: DISCONNECTED_REASON };

    let node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    let route = node ? this.getRoute?.(node.nodeId) : undefined;
    let checked = validateLaunchDraft(this.draft, node, this.files, this.syncRepos, route);
    if (!checked.ok) return { kind: "invalid", reason: checked.reason };

    if (this.hasUnoptimizedPendingImages()) {
      const epoch = this.attemptEpoch;
      this.activity = "submitting";
      this.recoveryNotice = null;
      this.preparationError = null;
      let precheckFailure: FirstSendActionResult | null = null;
      try {
        const stillCurrent = await this.optimizePendingFiles(epoch, false);
        if (!stillCurrent) return { kind: "aborted" };
        const budget = this.checkInlineImageBudget();
        if (!budget.ok) {
          precheckFailure = { kind: "invalid", reason: budget.message };
        }
      } finally {
        if (epoch === this.attemptEpoch) {
          this.activity = "idle";
        }
      }
      if (precheckFailure) return precheckFailure;

      if (!this.isConnected()) return { kind: "invalid", reason: DISCONNECTED_REASON };
      node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
      route = node ? this.getRoute?.(node.nodeId) : undefined;
      checked = validateLaunchDraft(this.draft, node, this.files, this.syncRepos, route);
      if (!checked.ok) return { kind: "invalid", reason: checked.reason };
    } else {
      const budget = this.checkInlineImageBudget();
      if (!budget.ok) {
        return { kind: "invalid", reason: budget.message };
      }
    }

    const nodeEpoch =
      route?.kind === "addressed"
        ? route.nodeEpoch
        : (node?.nodeEpoch?.trim() ?? "");
    this.attempt = {
      nodeId: node!.nodeId,
      nodeEpoch: nodeEpoch || null,
      createCommandId: this.generateId(),
      createRequest: checked.request,
      sessionId: null,
      createUncertain: false,
      createConflict: null,
      input: { kind: "idle" },
      issue: null,
    };
    this.attemptCreatedAt = nowIso();
    this.pendingAttachmentNames = [];
    this.restoredAttemptLink = null;
    this.recoveryNotice = null;
    this.preparationError = null;
    this.persistDraft();
    return this.continueAttempt();
  }

  /**
   * Freezes the current draft into an independent background launch, clears
   * the home form immediately so the user can queue the next session without
   * waiting, and drives create -> upload -> input asynchronously.
   */
  async submitInBackground(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle" || this.attempt !== null) {
      return { kind: "busy" };
    }
    if (!this.isConnected()) return { kind: "invalid", reason: DISCONNECTED_REASON };

    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    const route = node ? this.getRoute?.(node.nodeId) : undefined;
    const checked = validateLaunchDraft(this.draft, node, this.files, this.syncRepos, route);
    if (!checked.ok) return { kind: "invalid", reason: checked.reason };

    if (!this.hasUnoptimizedPendingImages()) {
      const budget = this.checkInlineImageBudget();
      if (!budget.ok) {
        return { kind: "invalid", reason: budget.message };
      }
    }

    const nodeEpoch =
      route?.kind === "addressed"
        ? route.nodeEpoch
        : (node?.nodeEpoch?.trim() ?? "");
    const createCommandId = this.generateId();
    const record: BackgroundLaunchRecord = {
      createCommandId,
      nodeId: node!.nodeId,
      createRequest: checked.request,
      text: this.draft.text,
      files: this.files
        .filter((f) => f.status !== "removed")
        .map((f) => ({ ...f })),
      createdAt: nowIso(),
      attempt: {
        nodeId: node!.nodeId,
        nodeEpoch: nodeEpoch || null,
        createCommandId,
        createRequest: checked.request,
        sessionId: null,
        createUncertain: false,
        createConflict: null,
        input: { kind: "idle" },
        issue: null,
      },
      phase: "creating",
      error: null,
      preparationError: null,
    };

    this.backgroundLaunches = [record, ...this.backgroundLaunches];
    this.resetAttemptState(true, node!.nodeId);
    this.clearPersistedDraft();
    void this.runBackgroundLaunch(createCommandId);
    return { kind: "background_started", createCommandId };
  }

  getBackgroundLaunch(createCommandId: string): BackgroundLaunchRecord | undefined {
    return this.backgroundLaunches.find((item) => item.createCommandId === createCommandId);
  }

  retryBackgroundLaunch(createCommandId: string): void {
    const existing = this.getBackgroundLaunch(createCommandId);
    if (!existing || existing.phase !== "error") return;
    if (findContinuationBlocker(existing.attempt, existing.files) !== null) return;
    this.clearBackgroundCleanupTimer(createCommandId);
    this.patchBackgroundLaunch(createCommandId, {
      phase: "creating",
      error: null,
      preparationError: null,
      attempt: {
        ...existing.attempt,
        issue: null,
      },
    });
    void this.runBackgroundLaunch(createCommandId);
  }

  dismissBackgroundLaunch(createCommandId: string): void {
    this.clearBackgroundCleanupTimer(createCommandId);
    const existing = this.getBackgroundLaunch(createCommandId);
    if (!existing) return;
    for (const file of existing.files) {
      const ctrlKey = `${createCommandId}\u0000${file.attachmentId}`;
      const ctrl = this.backgroundUploadControllers[ctrlKey];
      if (ctrl) {
        delete this.backgroundUploadControllers[ctrlKey];
        ctrl.abort();
      }
    }
    this.backgroundLaunches = this.backgroundLaunches.filter(
      (item) => item.createCommandId !== createCommandId,
    );
  }

  dismissBackgroundLaunchForSession(nodeId: string, sessionId: string): void {
    const matches = this.backgroundLaunches.filter(
      (item) => item.nodeId === nodeId && item.attempt.sessionId === sessionId,
    );
    for (const item of matches) {
      this.dismissBackgroundLaunch(item.createCommandId);
    }
  }

  reconcileBackgroundLaunchesWithShell(
    sessionsByNode: Readonly<Record<string, readonly SessionSummary[]>>,
  ): void {
    if (this.backgroundLaunches.length > 0) {
      const toDismiss: string[] = [];
      for (const launch of this.backgroundLaunches) {
        const sid = launch.attempt.sessionId;
        if (!sid) continue;
        const summary = sessionsByNode[launch.nodeId]?.find((item) => item.id === sid);
        if (!summary) continue;
        if (launch.phase === "dispatching") {
          toDismiss.push(launch.createCommandId);
        } else if (
          launch.phase === "error" &&
          ((summary.status !== "idle" && summary.status !== "error") ||
            Boolean(summary.result) ||
            summary.archive?.blockedBy === "delivery")
        ) {
          toDismiss.push(launch.createCommandId);
        }
      }
      for (const cmdId of toDismiss) {
        this.dismissBackgroundLaunch(cmdId);
      }
    }
    const dispatchedKeys = Object.keys(this.recentlyDispatchedKeys);
    if (dispatchedKeys.length > 0) {
      let changed = false;
      const next = { ...this.recentlyDispatchedKeys };
      for (const key of dispatchedKeys) {
        for (const items of Object.values(sessionsByNode)) {
          const found = items.find(
            (item) => sessionAddressKey(item.nodeId, item.id) === key,
          );
          if (found) {
            if (
              found.status !== "idle" ||
              Boolean(found.result) ||
              found.archive?.blockedBy === "delivery"
            ) {
              delete next[key];
              const timer = this.recentlyDispatchedTimers[key];
              if (timer !== undefined) {
                clearTimeout(timer);
                delete this.recentlyDispatchedTimers[key];
              }
              changed = true;
            }
            break;
          }
        }
      }
      if (changed) {
        this.recentlyDispatchedKeys = next;
      }
    }
  }

  private clearBackgroundCleanupTimer(createCommandId: string): void {
    const timer = this.backgroundCleanupTimers[createCommandId];
    if (timer !== undefined) {
      clearTimeout(timer);
      delete this.backgroundCleanupTimers[createCommandId];
    }
  }

  restoreBackgroundLaunchToDraft(createCommandId: string): boolean {
    const existing = this.getBackgroundLaunch(createCommandId);
    if (!existing || existing.phase !== "error") return false;
    if (
      this.activity !== "idle" ||
      this.attempt !== null ||
      this.draft.text.trim().length > 0 ||
      this.files.some((f) => f.status !== "removed")
    ) {
      return false;
    }
    const req = existing.createRequest;
    const node = this.getNode(existing.nodeId);
    const baseDraft: FirstSendDraft = {
      ...createEmptyFirstSendDraft(),
      text: existing.text,
      nodeId: existing.nodeId,
      projectPaths: [...(req.projectPaths ?? [])],
      baseByProject: { ...(req.baseByProject ?? {}) },
      worktreeBranch: req.worktreeBranch ?? "",
      harness: req.harness,
      modelId: req.modelId ?? null,
      thinkingLevel: req.thinkingLevel ?? null,
      serviceTier: req.serviceTier ?? null,
      permissionMode: req.permissionMode ?? null,
      title: req.title ?? "",
      task: req.task ? { ...req.task } : null,
      launchChoiceExplicit: true,
    };
    this.draft = node
      ? reconcileDraftWithCapabilities(
          baseDraft,
          node.capabilities,
          this.getPreferredPermissionModes(),
          this.getNewSessionDefaults(node.nodeId),
        )
      : baseDraft;
    this.files = existing.files.map((f) => ({ ...f }));
    this.pendingAttachmentNames = [];
    if (
      existing.attempt.sessionId !== null ||
      existing.attempt.createUncertain ||
      existing.attempt.createConflict !== null
    ) {
      this.attempt = { ...existing.attempt };
      this.attemptCreatedAt = existing.createdAt;
      this.attemptNeedsRecovery = true;
      this.recoveryNotice = null;
      this.preparationError = null;
    } else {
      this.attempt = null;
      this.attemptCreatedAt = null;
      this.attemptNeedsRecovery = false;
      this.preparationError = existing.preparationError;
      this.recoveryNotice = existing.preparationError ? null : existing.error;
    }
    this.dismissBackgroundLaunch(createCommandId);
    this.persistDraft();
    return true;
  }

  private patchBackgroundLaunch(
    createCommandId: string,
    patch: Partial<BackgroundLaunchRecord>,
  ): void {
    this.backgroundLaunches = this.backgroundLaunches.map((item) =>
      item.createCommandId === createCommandId ? { ...item, ...patch } : item,
    );
  }

  private markRecentlyDispatched(nodeId: string, sessionId: string): void {
    const key = sessionAddressKey(nodeId, sessionId);
    const prevTimer = this.recentlyDispatchedTimers[key];
    if (prevTimer !== undefined) {
      clearTimeout(prevTimer);
    }
    this.recentlyDispatchedKeys = { ...this.recentlyDispatchedKeys, [key]: true };
    if (typeof setTimeout === "undefined") return;
    this.recentlyDispatchedTimers[key] = setTimeout(() => {
      delete this.recentlyDispatchedTimers[key];
      if (key in this.recentlyDispatchedKeys) {
        const next = { ...this.recentlyDispatchedKeys };
        delete next[key];
        this.recentlyDispatchedKeys = next;
      }
    }, 3000);
  }

  private async runBackgroundLaunch(createCommandId: string): Promise<void> {
    const current = () => this.getBackgroundLaunch(createCommandId);
    let record = current();
    if (!record) return;

    const offlineReason = this.checkTargetOnline(record.nodeId);
    if (offlineReason) {
      this.patchBackgroundLaunch(createCommandId, {
        phase: "error",
        error: offlineReason,
      });
      return;
    }

    const blocker = findContinuationBlocker(record.attempt, record.files);
    if (blocker) {
      this.patchBackgroundLaunch(createCommandId, {
        phase: "error",
        error: blocker,
      });
      return;
    }

    // Optimize images if needed and verify inline image budget before creating.
    const nextFiles = [...record.files];
    for (let i = 0; i < nextFiles.length; i++) {
      const item = nextFiles[i]!;
      if (
        item.status === "pending" &&
        item.file !== null &&
        isOptimizableImageFile(item.file) &&
        !this.optimizedFiles.has(item.file)
      ) {
        try {
          const optimized = await this.optimizeImage(item.file);
          if (!current()) return;
          this.optimizedFiles.add(optimized);
          nextFiles[i] = { ...item, file: optimized };
        } catch {
          // Keep original file if optimization fails.
        }
      }
    }
    this.patchBackgroundLaunch(createCommandId, { files: nextFiles });
    const budgetItems: InlineImageBudgetItem[] = [];
    for (const item of nextFiles) {
      if (item.status === "removed") continue;
      if (item.status === "accepted" && item.ref) {
        budgetItems.push({
          name: item.ref.name,
          sizeBytes: item.ref.sizeBytes,
          mimeType: item.ref.mimeType,
        });
      } else if (item.file) {
        budgetItems.push({
          name: item.file.name || "Вложение",
          sizeBytes: item.file.size,
          mimeType: item.file.type || "application/octet-stream",
        });
      }
    }
    const budget = validateInlineImageBudget(budgetItems);
    if (!budget.ok) {
      this.patchBackgroundLaunch(createCommandId, {
        phase: "error",
        error: budget.message,
      });
      return;
    }

    record = current();
    if (!record) return;

    // Step 1: Create session if not yet confirmed.
    let sessionId = record.attempt.sessionId;
    if (!sessionId) {
      try {
        const res = await this.api.createSession(
          record.nodeId,
          record.attempt.createCommandId,
          record.createRequest,
        );
        if (!current()) return;
        sessionId = assertCreateSessionResponse(res, record.attempt.createCommandId);
        if (record.createRequest.projectPaths && record.createRequest.projectPaths.length > 0) {
          this.knownProjects.promoteRecent(record.nodeId, record.createRequest.projectPaths);
        }
        const latest = current();
        if (!latest) return;
        this.patchBackgroundLaunch(createCommandId, {
          attempt: {
            ...latest.attempt,
            sessionId,
            createUncertain: false,
            createConflict: null,
            issue: null,
          },
          error: null,
        });
      } catch (err) {
        const latest = current();
        if (!latest) return;
        const { nextAttempt, reason } = applyCreateFailure(latest.attempt, err);
        const problem =
          err instanceof ApiError && err.status === 400
            ? (err.preparation ?? null)
            : null;
        this.patchBackgroundLaunch(createCommandId, {
          phase: "error",
          attempt: nextAttempt ?? {
            ...latest.attempt,
            createUncertain: false,
            createConflict: null,
            issue: classifyFirstSendError(err, "create", latest.attempt.createUncertain).issue,
          },
          error: reason,
          preparationError: problem,
        });
        return;
      }
    }

    // Step 2: Upload pending files.
    record = current();
    if (!record || !sessionId) return;
    const uploadedFiles = [...record.files];
    for (let i = 0; i < uploadedFiles.length; i++) {
      const item = uploadedFiles[i]!;
      if (item.status === "removed" || item.status === "accepted") continue;
      if (!item.file) {
        this.patchBackgroundLaunch(createCommandId, {
          phase: "error",
          error: "Отсутствует локальный файл для загрузки.",
        });
        return;
      }
      const ctrlKey = `${createCommandId}\u0000${item.attachmentId}`;
      const controller = new AbortController();
      this.backgroundUploadControllers[ctrlKey] = controller;
      try {
        const rawRef = await this.api.putSessionUpload(
          record.nodeId,
          sessionId,
          item.attachmentId,
          item.file,
          { signal: controller.signal },
        );
        if (!current()) return;
        const ref = assertUploadResponse(rawRef, item.attachmentId);
        uploadedFiles[i] = { ...item, status: "accepted", ref, issue: null };
        this.patchBackgroundLaunch(createCommandId, { files: [...uploadedFiles] });
      } catch (err) {
        if (!current()) return;
        const failure = applyUploadFailure(item.status, err);
        uploadedFiles[i] = { ...item, ...failure.patch };
        this.patchBackgroundLaunch(createCommandId, {
          files: [...uploadedFiles],
          phase: "error",
          error: failure.reason,
        });
        return;
      } finally {
        if (this.backgroundUploadControllers[ctrlKey] === controller) {
          delete this.backgroundUploadControllers[ctrlKey];
        }
      }
    }

    // Step 3: Submit first input.
    record = current();
    if (!record || !sessionId) return;
    const prevInput = record.attempt.input;
    const acceptedAttachments = record.files.flatMap((item) =>
      item.status === "accepted" && item.ref ? [item.ref] : [],
    );
    const pending =
      prevInput.kind === "uncertain" && prevInput.pending !== null
        ? prevInput.pending
        : freezePendingInput(
            this.generateId(),
            record.text,
            acceptedAttachments,
          );
    try {
      const res = await this.api.submitInput(
        record.nodeId,
        sessionId,
        pending.commandId,
        pending.request,
      );
      const latest = current();
      if (!latest) return;
      assertSubmitInputResponse(res, pending.commandId);
      const deliveryState = res.deliveryState ?? null;
      if (deliveryState === "delivered" || deliveryState === "dispatching") {
        this.markRecentlyDispatched(latest.nodeId, sessionId);
        this.patchBackgroundLaunch(createCommandId, {
          phase: "dispatching",
          attempt: {
            ...latest.attempt,
            input: {
              kind: "accepted",
              commandId: pending.commandId,
              deliveryAttemptId: res.deliveryAttemptId ?? null,
              deliveryState: deliveryState === "dispatching" ? "dispatching" : null,
              sentText: latest.text,
            },
            issue: null,
          },
          error: null,
        });
        this.clearBackgroundCleanupTimer(createCommandId);
        if (typeof setTimeout !== "undefined") {
          this.backgroundCleanupTimers[createCommandId] = setTimeout(() => {
            delete this.backgroundCleanupTimers[createCommandId];
            const afterWait = this.getBackgroundLaunch(createCommandId);
            if (afterWait?.phase === "dispatching") {
              this.backgroundLaunches = this.backgroundLaunches.filter(
                (item) => item.createCommandId !== createCommandId,
              );
            }
          }, 3000);
        } else {
          this.backgroundLaunches = this.backgroundLaunches.filter(
            (item) => item.createCommandId !== createCommandId,
          );
        }
        return;
      }
      const deliveryIssue = acceptedDeliveryIssue(deliveryState);
      this.patchBackgroundLaunch(createCommandId, {
        phase: "error",
        attempt: {
          ...latest.attempt,
          input: {
            kind: "accepted",
            commandId: pending.commandId,
            deliveryAttemptId: res.deliveryAttemptId ?? null,
            deliveryState,
            sentText: latest.text,
          },
          issue: deliveryIssue,
        },
        error:
          deliveryIssue?.message ??
          "Не удалось доставить первое сообщение.",
      });
    } catch (err) {
      const latest = current();
      if (!latest) return;
      const { nextAttempt, reason } = applyInputFailure(
        latest.attempt,
        prevInput,
        pending,
        err,
      );
      this.patchBackgroundLaunch(createCommandId, {
        phase: "error",
        attempt: nextAttempt,
        error: reason,
      });
    }
  }

  async reconcileRestoredAttempt(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    const cur = this.attempt;
    const link = this.restoredAttemptLink;
    if (!cur?.restored || !link) {
      return { kind: "invalid", reason: "Нет восстановленной попытки для проверки." };
    }
    const stopWith = (
      code: FirstSendAttempt["issue"] extends infer I ? (I extends { code: infer C } ? C : never) : never,
      reason: string,
      patch: Partial<FirstSendAttempt> = {},
      sessionId: string | null = this.attempt?.sessionId ?? null,
    ): FirstSendActionResult => {
      this.attempt = {
        ...this.attempt!,
        reconciliationState: "needs_choice",
        ...patch,
        issue: patch.issue ?? { code, message: reason },
      };
      return { kind: "needs_action", reason, sessionId };
    };

    if (!this.isConnected()) {
      return stopWith("network_error", DISCONNECTED_REASON, { reconciliationState: "pending" }, cur.sessionId);
    }
    const node = this.getNode(link.nodeId);
    const route = this.getRoute?.(link.nodeId);
    if (!node) {
      return stopWith(
        "not_found",
        "Исходная машина не найдена в списке узлов. Проверьте подключение или нажмите «Начать заново».",
      );
    }
    if (node.state !== "online") {
      return stopWith(
        "node_offline",
        "Исходная машина не в сети. Повторите проверку после возвращения связи или нажмите «Начать заново».",
        { reconciliationState: "pending" },
      );
    }
    if (route?.kind === "unknown") {
      return stopWith("node_catalog_pending", "Ожидаем подтверждение каталога машины…", {
        reconciliationState: "pending",
      });
    }
    if (route?.kind === "unsupported") {
      return stopWith(
        "node_intake_unsupported",
        "Выбранная машина не поддерживает защищённый приём команд. Нажмите «Начать заново».",
      );
    }
    if (!link.nodeEpoch) {
      return stopWith(
        "conflict",
        "Поколение машины для прежней попытки неизвестно. Проверьте список сессий или нажмите «Начать заново».",
      );
    }

    const epoch = this.attemptEpoch;
    this.activity = "reconciling";
    this.attempt = { ...cur, reconciliationState: "checking", issue: null };
    try {
      let verifiedSessionId: string | null = link.sessionId;

      // 1. Verify session creation receipt before binding or advancing steps.
      if (this.lookupReceipt) {
        try {
          const createReceipt = await this.lookupReceipt({
            nodeId: link.nodeId,
            nodeEpoch: link.nodeEpoch,
            commandId: link.createCommandId,
          });
          if (!this.isActive(epoch)) return { kind: "aborted" };
          if (createReceipt) {
            if (createReceipt.operation !== "create_session") {
              return stopWith(
                "conflict",
                "Квитанция на машине относится к другой операции. Нажмите «Начать заново».",
                {
                  createConflict: "confirmed",
                  issue: {
                    code: "conflict",
                    message: "Квитанция на машине относится к другой операции. Нажмите «Начать заново».",
                    conflictReason: "idempotency_key_conflict",
                  },
                },
                null,
              );
            }
            if (createReceipt.targetDeleted === true) {
              return stopWith(
                "not_found",
                "Созданная ранее сессия была удалена. Нажмите «Начать заново», чтобы создать новую.",
                { sessionId: null, createUncertain: false },
                null,
              );
            }
            if (createReceipt.state === "applied" && isNonEmptyString(createReceipt.sessionId)) {
              if (link.sessionId && link.sessionId !== createReceipt.sessionId) {
                return stopWith(
                  "conflict",
                  "Идентификатор сессии в квитанции не совпал с сохранённой ссылкой. Нажмите «Начать заново».",
                  { createConflict: "confirmed" },
                  null,
                );
              }
              verifiedSessionId = createReceipt.sessionId;
              this.restoredAttemptLink = { ...link, sessionId: verifiedSessionId };
              this.attempt = {
                ...this.attempt!,
                sessionId: verifiedSessionId,
                createUncertain: false,
                createConflict: null,
              };
              this.persistDraft();
            } else if (createReceipt.state === "accepted") {
              return stopWith(
                "peer_outcome_uncertain",
                "Создание сессии ещё выполняется на машине. Нажмите «Проверить статус» позже или «Начать заново».",
                {},
                verifiedSessionId,
              );
            } else if (createReceipt.state === "failed") {
              return stopWith(
                "conflict",
                "Машина подтвердила, что прежняя сессия не была создана. Нажмите «Начать заново», чтобы запустить снова.",
                { sessionId: null, createUncertain: false },
                null,
              );
            } else {
              return stopWith(
                "peer_outcome_uncertain",
                "Исход создания сессии на машине неизвестен. Проверьте список задач или нажмите «Начать заново».",
                { createUncertain: true },
                verifiedSessionId,
              );
            }
          }
        } catch (err) {
          if (!this.isActive(epoch)) return { kind: "aborted" };
          if (err instanceof ApiError && err.isNotFound) {
            // 404 on lookup never authorizes automatic session recreation.
            return stopWith(
              "not_found",
              "Квитанция создания сессии на машине не найдена. Автоматическое пересоздание запрещено — проверьте статус ещё раз или нажмите «Начать заново».",
              { createUncertain: true },
              verifiedSessionId,
            );
          }
          if (err instanceof ApiError && err.isConflict) {
            const conflictReason = readConflictReason(err);
            const reason =
              "Машина перезапустилась в новом поколении или вернула конфликт (409). Проверьте список сессий или нажмите «Начать заново».";
            return stopWith(
              "conflict",
              reason,
              {
                createUncertain: true,
                createConflict: conflictReason === "idempotency_key_conflict" ? "confirmed" : "opaque",
                issue: { code: "conflict", message: reason, ...(conflictReason ? { conflictReason } : {}) },
              },
              verifiedSessionId,
            );
          }
          const classified = classifyFirstSendError(err, "upload_reconcile");
          return stopWith(classified.issue.code, classified.issue.message, { issue: classified.issue }, verifiedSessionId);
        }
      }

      if (!verifiedSessionId) {
        return stopWith(
          "not_found",
          "Не удалось подтвердить созданную сессию на машине. Повторите проверку или нажмите «Начать заново».",
          {},
          null,
        );
      }

      // 2. Verify each still-active persisted attachment ID via GET without re-uploading bytes.
      for (const attachmentId of link.attachmentIds) {
        if (!this.isActive(epoch)) return { kind: "aborted" };
        const current = this.files.find((f) => f.attachmentId === attachmentId);
        if (!current || current.status === "removed" || current.file !== null) {
          continue;
        }
        try {
          const rawRef = await this.api.getSessionUpload(link.nodeId, verifiedSessionId, attachmentId);
          if (!this.isActive(epoch)) return { kind: "aborted" };
          const ref = assertUploadResponse(rawRef, attachmentId);
          this.updateFile(attachmentId, { status: "accepted", file: null, ref, issue: null });
        } catch (err) {
          if (!this.isActive(epoch)) return { kind: "aborted" };
          const classified = classifyFirstSendError(err, "upload_reconcile");
          if (classified.isIntegrityConflict) {
            this.updateFile(attachmentId, { status: "integrity_conflict", file: null, ref: null, issue: classified.issue });
          } else if (classified.isNotFound) {
            this.updateFile(attachmentId, {
              status: "failed",
              file: null,
              ref: null,
              issue: {
                code: "not_found",
                message: "Файл не был загружен до перезагрузки. Выберите его заново или уберите.",
              },
            });
          } else {
            this.updateFile(attachmentId, { status: "uncertain", file: null, ref: null, issue: classified.issue });
          }
        }
      }

      // 3. Verify input command receipt if input dispatch had started before reload.
      if (link.inputCommandId) {
        const inputUncertain = (conflict?: "confirmed" | "opaque") => ({
          sessionId: verifiedSessionId,
          input: {
            kind: "uncertain" as const,
            commandId: link.inputCommandId!,
            pending: null,
            ...(conflict ? { conflict } : {}),
          },
        });
        if (!this.lookupReceipt) {
          return stopWith(
            "peer_outcome_uncertain",
            "Невозможно проверить прежнюю отправку сообщения. Откройте сессию и сверьте ленту.",
            inputUncertain(),
            verifiedSessionId,
          );
        }
        try {
          const inputReceipt = await this.lookupReceipt({
            nodeId: link.nodeId,
            nodeEpoch: link.nodeEpoch,
            commandId: link.inputCommandId,
          });
          if (!this.isActive(epoch)) return { kind: "aborted" };
          if (!inputReceipt) {
            return stopWith(
              "not_found",
              "Квитанция отправки сообщения не найдена. Откройте сессию и сверьте ленту.",
              inputUncertain(),
              verifiedSessionId,
            );
          }
          if (inputReceipt.operation !== "submit_input" || inputReceipt.sessionId !== verifiedSessionId) {
            const reason =
              "Квитанция отправки относится к другой операции или сессии. Откройте сессию или нажмите «Начать заново».";
            return stopWith(
              "conflict",
              reason,
              {
                ...inputUncertain("confirmed"),
                issue: { code: "conflict", message: reason, conflictReason: "idempotency_key_conflict" },
              },
              verifiedSessionId,
            );
          }
          if (inputReceipt.targetDeleted === true) {
            return stopWith(
              "not_found",
              "Созданная ранее сессия была удалена. Нажмите «Начать заново».",
              { sessionId: null },
              null,
            );
          }

          const rawDelivery = inputReceipt.deliveryState;
          if (inputReceipt.state === "applied" && rawDelivery === "delivered") {
            return this.applyAcceptedInput(
              link.nodeId,
              verifiedSessionId,
              link.inputCommandId,
              inputReceipt.deliveryAttemptId ?? null,
              "delivered",
              this.draft.text,
            );
          }
          const mappedDelivery =
            inputReceipt.state === "failed" || rawDelivery === "not_sent"
              ? "not_sent"
              : inputReceipt.state === "uncertain" || rawDelivery === "uncertain"
                ? "uncertain"
                : rawDelivery === "delivered"
                  ? null
                  : (rawDelivery ?? null);
          const issue =
            mappedDelivery === "not_sent" || mappedDelivery === "uncertain"
              ? acceptedDeliveryIssue(mappedDelivery)
              : null;
          this.attempt = {
            ...this.attempt!,
            sessionId: verifiedSessionId,
            input: {
              kind: "accepted",
              commandId: link.inputCommandId,
              deliveryAttemptId: inputReceipt.deliveryAttemptId ?? null,
              deliveryState: mappedDelivery,
              sentText: null,
            },
            reconciliationState: "ready",
            issue,
          };
          this.persistDraft();
          return {
            kind: "accepted_not_delivered",
            target: { nodeId: link.nodeId, sessionId: verifiedSessionId },
            deliveryState: mappedDelivery,
            deliveryAttemptId: inputReceipt.deliveryAttemptId ?? null,
          };
        } catch (err) {
          if (!this.isActive(epoch)) return { kind: "aborted" };
          if (err instanceof ApiError && err.isNotFound) {
            return stopWith(
              "not_found",
              "Квитанция отправки сообщения не найдена на машине. Откройте созданную сессию и проверьте ленту перед новой отправкой.",
              inputUncertain(),
              verifiedSessionId,
            );
          }
          if (err instanceof ApiError && err.isConflict) {
            const conflictReason = readConflictReason(err);
            const reason =
              "Конфликт или смена поколения при проверке отправки сообщения. Откройте сессию или нажмите «Начать заново».";
            return stopWith(
              "conflict",
              reason,
              {
                ...inputUncertain(conflictReason === "idempotency_key_conflict" ? "confirmed" : "opaque"),
                issue: { code: "conflict", message: reason, ...(conflictReason ? { conflictReason } : {}) },
              },
              verifiedSessionId,
            );
          }
          const classified = classifyFirstSendError(err, "upload_reconcile");
          return stopWith(
            classified.issue.code,
            classified.issue.message,
            { ...inputUncertain(), issue: classified.issue },
            verifiedSessionId,
          );
        }
      }

      // Session confirmed and input has not been sent yet: ready for explicit user continuation.
      this.attempt = {
        ...this.attempt!,
        sessionId: verifiedSessionId,
        createUncertain: false,
        createConflict: null,
        input: { kind: "idle" },
        reconciliationState: "ready",
        issue: null,
      };
      this.persistDraft();
      return {
        kind: "needs_action",
        reason: "Сессия подтверждена. Нажмите «Продолжить в сессии» для отправки сообщения.",
        sessionId: verifiedSessionId,
      };
    } finally {
      if (epoch === this.attemptEpoch) {
        this.activity = "idle";
      }
    }
  }

  async continueAttempt(): Promise<FirstSendActionResult> {
    if (this.activity !== "idle") return { kind: "busy" };
    const cur = this.attempt;
    if (!cur) return { kind: "invalid", reason: "Нет активной попытки запуска." };
    const targetError = this.checkTargetOnline(cur.nodeId);
    if (targetError) return { kind: "needs_action", reason: targetError, sessionId: cur.sessionId };
    const blocker = findContinuationBlocker(cur, this.files);
    if (blocker) return { kind: "needs_action", reason: blocker, sessionId: cur.sessionId };

    return this.runActivity(async (epoch) => {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      if (this.hasUnoptimizedPendingImages()) {
        const optimized = await this.optimizePendingFiles(epoch, true);
        if (!optimized || !this.isActive(epoch)) return { kind: "aborted" };
      }
      const budget = this.checkInlineImageBudget();
      if (!budget.ok) {
        this.attempt = {
          ...this.attempt!,
          issue: { code: "payload_too_large", message: budget.message },
        };
        this.persistDraft();
        return {
          kind: "needs_action",
          reason: budget.message,
          sessionId: this.attempt!.sessionId,
        };
      }
      if (this.attempt!.sessionId === null) {
        const stop = await this.executeCreateStep(epoch);
        if (stop) return stop;
      }
      if (!this.isActive(epoch) || !this.attempt!.sessionId) return { kind: "aborted" };
      const uploadStop = await this.executeUploadSteps(epoch);
      if (uploadStop) return uploadStop;
      if (!this.isActive(epoch) || !this.attempt!.sessionId) return { kind: "aborted" };
      return this.executeInputStep(epoch);
    });
  }

  abandonAttempt(options?: { readonly clearDraft?: boolean }): boolean {
    if (this.busy) return false;
    this.attemptEpoch++;
    this.abortAllUploads();
    const clearDraft = Boolean(options?.clearDraft);
    this.resetAttemptState(clearDraft);
    if (clearDraft) {
      this.clearPersistedDraft();
    } else {
      this.persistDraft();
    }
    return true;
  }

  reset(): void {
    if (this.busy) return;
    this.attemptEpoch++;
    this.abortAllUploads();
    this.resetAttemptState(true);
    this.clearPersistedDraft();
  }

  get hasDraftContent(): boolean {
    const draft = this.draft;
    return Boolean(
      draft.text || draft.title || draft.task || draft.projectPaths.length ||
      draft.worktreeBranch || draft.launchChoiceExplicit ||
      (draft.permissionMode && draft.inheritedPermissionPreference === undefined) ||
      this.files.some((file) => file.status !== "removed") || this.pendingAttachmentNames.length
    );
  }

  startDraftFromSession(nodeId: string, session: Session, projects: readonly Schemas["ProjectRef"][]): void {
    if (this.isLaunchLocked) return;
    this.knownProjects.cancel(this.draft.nodeId);
    this.reset();
    this.syncOverrides = {};
    const cap = this.getNode(nodeId)?.capabilities.find((c) => c.harness === session.harness);
    this.draft = {
      ...createEmptyFirstSendDraft(),
      nodeId,
      projectPaths: projects.map((project) => project.canonicalPath),
      task: session.task ? { ...session.task } : null,
      harness: session.harness,
      modelId: session.modelId ?? null,
      thinkingLevel: session.thinkingLevel ?? null,
      serviceTier: session.serviceTier ?? null,
      permissionMode: session.permissionMode ?? null,
      permissionModeKind: getPermissionModeKind(cap?.permissionModeKinds, session.permissionMode),
      launchChoiceExplicit: true,
    };
    this.persistDraft();
  }

  startNewDraft(): void {
    this.reset();
  }

  /** Clears active attempt on confirmed session deletion. */
  clearSessions(nodeId: string, removedIds: readonly string[]): void {
    if (removedIds.length === 0) return;
    if (
      this.attempt?.nodeId === nodeId &&
      this.attempt.sessionId !== null &&
      removedIds.includes(this.attempt.sessionId)
    ) {
      this.attemptEpoch++;
      this.abortAllUploads();
      this.activity = "idle";
      this.resetAttemptState(false);
      this.persistDraft();
      this.recoveryNotice = "Созданная сессия была удалена. Текст остался в этой вкладке.";
    }
    if (
      this.backgroundLaunches.some(
        (item) =>
          item.nodeId === nodeId &&
          item.attempt.sessionId !== null &&
          removedIds.includes(item.attempt.sessionId),
      )
    ) {
      for (const item of this.backgroundLaunches) {
        if (
          item.nodeId === nodeId &&
          item.attempt.sessionId !== null &&
          removedIds.includes(item.attempt.sessionId)
        ) {
          this.dismissBackgroundLaunch(item.createCommandId);
        }
      }
    }
  }

  destroy(): void {
    this.attemptEpoch++;
    this.abortAllUploads();
    for (const ctrl of Object.values(this.backgroundUploadControllers)) {
      ctrl.abort();
    }
    for (const key of Object.keys(this.backgroundUploadControllers)) {
      delete this.backgroundUploadControllers[key];
    }
    for (const timer of Object.values(this.backgroundCleanupTimers)) {
      clearTimeout(timer);
    }
    for (const key of Object.keys(this.backgroundCleanupTimers)) {
      delete this.backgroundCleanupTimers[key];
    }
    for (const timer of Object.values(this.recentlyDispatchedTimers)) {
      clearTimeout(timer);
    }
    for (const key of Object.keys(this.recentlyDispatchedTimers)) {
      delete this.recentlyDispatchedTimers[key];
    }
    this.activity = "idle";
    this.knownProjects.destroy();
  }

  private abortAllUploads(): void {
    for (const id of Object.keys(this.uploadControllers)) {
      const controller = this.uploadControllers[id];
      delete this.uploadControllers[id];
      controller?.abort();
    }
  }

  private hydrateRestoredAttempt(
    link: PersistedFirstSendAttemptLink,
    restoredAttachmentNames: readonly string[],
  ): void {
    this.restoredAttemptLink = link;
    this.attempt = {
      nodeId: link.nodeId,
      nodeEpoch: link.nodeEpoch || null,
      createCommandId: link.createCommandId,
      createRequest: null,
      sessionId: link.sessionId,
      createUncertain: link.sessionId === null,
      createConflict: null,
      input: link.inputCommandId
        ? {
            kind: "uncertain",
            commandId: link.inputCommandId,
            pending: null,
          }
        : { kind: "idle" },
      issue: null,
      restored: true,
      reconciliationState: "pending",
    };
    this.attemptNeedsRecovery = true;
    this.files = link.attachmentIds.map((attachmentId, idx) => {
      const restoredName = restoredAttachmentNames[idx] ?? "";
      return {
        attachmentId,
        file: null,
        ref: null,
        ...(restoredName ? { restoredName } : {}),
        status: "uncertain",
        issue: null,
      };
    });
  }

  private selectedCapability(): Capabilities | undefined {
    const node = this.draft.nodeId ? this.getNode(this.draft.nodeId) : undefined;
    return node?.capabilities.find((c) => c.harness === this.draft.harness);
  }

  private isActive(epoch: number): boolean {
    return epoch === this.attemptEpoch && this.attempt !== null;
  }

  private clearPayloadTooLargeAttemptIssue(): void {
    if (this.attempt?.issue?.code === "payload_too_large") {
      this.attempt = { ...this.attempt, issue: null };
    }
  }

  private hasUnoptimizedPendingImages(): boolean {
    return this.files.some(
      (item) =>
        item.status !== "removed" &&
        item.status !== "accepted" &&
        item.file !== null &&
        isOptimizableImageFile(item.file) &&
        !this.optimizedFiles.has(item.file),
    );
  }

  private async optimizePendingFiles(
    epoch: number,
    requireAttempt: boolean,
  ): Promise<boolean> {
    const snapshot = [...this.files];
    let changed = false;
    for (const item of snapshot) {
      if (
        item.status === "removed" ||
        item.status === "accepted" ||
        item.file === null ||
        !isOptimizableImageFile(item.file) ||
        this.optimizedFiles.has(item.file)
      ) {
        continue;
      }
      const original = item.file;
      const optimized = await this.optimizeImage(original);
      this.optimizedFiles.add(original);
      this.optimizedFiles.add(optimized);
      if (epoch !== this.attemptEpoch || (requireAttempt && this.attempt === null)) {
        return false;
      }
      if (optimized !== original) {
        this.updateFile(item.attachmentId, { file: optimized });
        changed = true;
      }
    }
    if (changed) {
      this.persistDraft();
    }
    return epoch === this.attemptEpoch && (!requireAttempt || this.attempt !== null);
  }

  private checkInlineImageBudget(): InlineImageBudgetResult {
    const items: InlineImageBudgetItem[] = [];
    for (const item of this.files) {
      if (item.status === "removed") continue;
      if (item.ref) {
        items.push({
          name: item.ref.name,
          sizeBytes: item.ref.sizeBytes,
          mimeType: item.ref.mimeType,
        });
      } else if (item.file) {
        items.push({
          name: item.file.name || "Вложение",
          sizeBytes: item.file.size,
          mimeType: item.file.type || "application/octet-stream",
        });
      }
    }
    return validateInlineImageBudget(items);
  }

  private checkTargetOnline(nodeId: string): string | null {
    if (!this.isConnected()) return DISCONNECTED_REASON;
    const node = this.getNode(nodeId);
    if (!node) return "Исходная машина недоступна.";
    if (node.state !== "online") {
      return "Исходная машина не в сети. Текст остался в этой вкладке.";
    }
    if (this.getRoute?.(nodeId).kind === "unsupported") {
      return "Выбранная машина не поддерживает защищённый приём команд — доступен только просмотр.";
    }
    return null;
  }

  private serializeAttemptLink(): PersistedFirstSendAttemptLink | undefined {
    const cur = this.attempt;
    if (!cur) return undefined;
    const route = this.getRoute?.(cur.nodeId);
    const node = this.getNode(cur.nodeId);
    const nodeEpoch =
      cur.nodeEpoch?.trim() ||
      (route?.kind === "addressed" ? route.nodeEpoch : node?.nodeEpoch?.trim() ?? "");
    const attachmentIds = this.files
      .filter((f) => f.status !== "removed")
      .map((f) => f.attachmentId);
    const inputCommandId =
      cur.input.kind === "uncertain" || cur.input.kind === "accepted"
        ? cur.input.commandId
        : null;
    return {
      nodeId: cur.nodeId,
      nodeEpoch,
      createCommandId: cur.createCommandId,
      sessionId: cur.sessionId,
      attachmentIds,
      inputCommandId,
    };
  }

  private persistDraft(): void {
    if (!this.storage) return;
    const activeFiles = this.files.filter((f) => f.status !== "removed");
    let pendingAttachmentNames: string[];
    if (this.attempt !== null) {
      const activeFileNames = activeFiles.map(filePersistedName);
      pendingAttachmentNames = activeFileNames.some((name) => name.length > 0)
        ? activeFileNames
        : [];
    } else {
      const liveFileNames = activeFiles
        .map(filePersistedName)
        .filter((name) => name.length > 0);
      pendingAttachmentNames = [...this.pendingAttachmentNames, ...liveFileNames];
    }
    const attemptLink = this.serializeAttemptLink();
    const payload: Record<string, unknown> = {
      draft: this.draft,
      pendingAttachmentNames,
      ...(attemptLink ? { attempt: attemptLink } : {}),
    };
    try {
      this.storage.setItem(FIRST_SEND_DRAFT_STORAGE_KEY, JSON.stringify(payload));
    } catch {
      // Ignore storage quota or security restrictions; never enable auto-retry.
    }
  }

  private clearPersistedDraft(): void {
    if (!this.storage) return;
    try {
      this.storage.removeItem(FIRST_SEND_DRAFT_STORAGE_KEY);
    } catch {
      // Ignore storage access errors in restricted environments.
    }
  }

  private resetAttemptState(
    clearDraft: boolean,
    preservedNodeId?: string | null,
  ): void {
    this.attempt = null;
    this.attemptCreatedAt = null;
    this.restoredAttemptLink = null;
    this.attemptNeedsRecovery = false;
    this.recoveryNotice = null;
    this.preparationError = null;
    if (clearDraft) {
      const nextNodeId =
        preservedNodeId !== undefined ? preservedNodeId : this.draft.nodeId;
      const base: FirstSendDraft = { ...createEmptyFirstSendDraft(), nodeId: nextNodeId };
      const node = nextNodeId ? this.getNode(nextNodeId) : undefined;
      this.draft = node
        ? reconcileDraftWithCapabilities(
            base,
            node.capabilities,
            this.getPreferredPermissionModes(),
            this.getNewSessionDefaults(node.nodeId),
          )
        : base;
      this.files = [];
      this.pendingAttachmentNames = [];
    } else {
      const lostAttachmentNames = this.files
        .filter((item) => item.status !== "removed" && item.file === null)
        .map(filePersistedName)
        .filter((name) => name.length > 0);
      this.files = this.files.flatMap((item) =>
        item.status !== "removed" && item.file !== null
          ? [createPendingFile(this.generateId(), item.file)]
          : [],
      );
      this.pendingAttachmentNames = lostAttachmentNames;
    }
  }

  private async runActivity(
    fn: (epoch: number) => Promise<FirstSendActionResult>,
  ): Promise<FirstSendActionResult> {
    const epoch = this.attemptEpoch;
    this.activity = "submitting";
    try {
      return await fn(epoch);
    } finally {
      if (epoch === this.attemptEpoch) {
        if (this.attempt !== null) this.attemptNeedsRecovery = true;
        this.activity = "idle";
      }
    }
  }

  private async executeCreateStep(epoch: number): Promise<FirstSendActionResult | null> {
    const cur = this.attempt;
    if (!cur) return null;
    if (!cur.createRequest) {
      const reason =
        "Сессия не подтверждена после перезагрузки. Проверьте статус или нажмите «Начать заново».";
      return { kind: "needs_action", reason, sessionId: null };
    }
    this.attempt = { ...cur, issue: null };
    try {
      const res = await this.api.createSession(cur.nodeId, cur.createCommandId, cur.createRequest);
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const sessionId = assertCreateSessionResponse(res, cur.createCommandId);
      if (cur.createRequest.projectPaths && cur.createRequest.projectPaths.length > 0) {
        this.knownProjects.promoteRecent(cur.nodeId, cur.createRequest.projectPaths);
      }
      this.attempt = {
        ...this.attempt!,
        sessionId,
        createUncertain: false,
        createConflict: null,
        issue: null,
      };
      this.persistDraft();
      return null;
    } catch (err) {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const outcome = applyCreateFailure(this.attempt!, err);
      if (outcome.nextAttempt) {
        this.attempt = outcome.nextAttempt;
        this.persistDraft();
      } else {
        this.attempt = null;
        this.restoredAttemptLink = null;
        this.attemptNeedsRecovery = false;
        this.persistDraft();
        const problem = err instanceof ApiError && err.status === 400
          ? err.preparation : undefined;
        if (problem && cur.createRequest.projectPaths?.includes(problem.path) &&
            typeof problem.reason === "string" &&
            (problem.ref === undefined || typeof problem.ref === "string") &&
            (problem.updated === undefined || (Array.isArray(problem.updated) &&
              problem.updated.every((path) => cur.createRequest!.projectPaths?.includes(path))))) {
          this.preparationError = problem;
        } else {
          this.recoveryNotice = outcome.reason;
        }
      }
      return { kind: "needs_action", reason: outcome.reason, sessionId: null };
    }
  }

  private async executeUploadSteps(epoch: number): Promise<FirstSendActionResult | null> {
    const cur = this.attempt;
    if (!cur?.sessionId) return null;
    const sessionId = cur.sessionId;

    for (const item of this.files) {
      if (item.status === "removed" || item.status === "accepted") continue;
      if (item.status === "integrity_conflict") {
        return {
          kind: "needs_action",
          reason: item.issue?.message ?? INTEGRITY_CONFLICT_MESSAGE,
          sessionId,
        };
      }
      if (!item.file) {
        return { kind: "needs_action", reason: "Отсутствует локальный файл для загрузки.", sessionId };
      }
      const prevStatus = item.status;
      this.updateFile(item.attachmentId, { status: "uploading", issue: null });
      const controller = new AbortController();
      this.uploadControllers[item.attachmentId] = controller;
      try {
        const rawRef = await this.api.putSessionUpload(
          cur.nodeId,
          sessionId,
          item.attachmentId,
          item.file,
          { signal: controller.signal },
        );
        if (!this.isActive(epoch)) return { kind: "aborted" };
        const ref = assertUploadResponse(rawRef, item.attachmentId);
        this.updateFile(item.attachmentId, {
          status: "accepted",
          ref,
          issue: null,
        });
        this.persistDraft();
      } catch (err) {
        if (!this.isActive(epoch)) return { kind: "aborted" };
        if (controller.signal.aborted) {
          this.updateFile(item.attachmentId, {
            status: "uncertain",
            ref: null,
            issue: { code: "network_error", message: UPLOAD_CANCELED_MESSAGE },
          });
          return { kind: "needs_action", reason: UPLOAD_CANCELED_MESSAGE, sessionId };
        }
        const failure = applyUploadFailure(prevStatus, err);
        this.updateFile(item.attachmentId, failure.patch);
        return { kind: "needs_action", reason: failure.reason, sessionId };
      } finally {
        if (this.uploadControllers[item.attachmentId] === controller) {
          delete this.uploadControllers[item.attachmentId];
        }
      }
    }
    return null;
  }

  private async executeInputStep(epoch: number): Promise<FirstSendActionResult> {
    const cur = this.attempt;
    if (!cur?.sessionId) {
      return { kind: "invalid", reason: "Сессия ещё не готова к отправке сообщения." };
    }
    const sessionId = cur.sessionId;
    if (hasUnverifiedActiveFiles(this.files)) {
      return {
        kind: "needs_action",
        reason: "Не все вложения подтверждены. Сверьте файлы перед отправкой сообщения.",
        sessionId,
      };
    }

    const pending =
      cur.input.kind === "uncertain" && cur.input.pending !== null
        ? cur.input.pending
        : freezePendingInput(
            this.generateId(),
            this.draft.text,
            this.acceptedAttachments,
          );
    if (!pending.request.text.trim() && (pending.request.attachments?.length ?? 0) === 0) {
      return { kind: "invalid", reason: "Введите сообщение или прикрепите файл перед отправкой." };
    }

    const prevInput = cur.input;
    this.attempt = {
      ...cur,
      input: {
        kind: "uncertain",
        commandId: pending.commandId,
        pending,
      },
      issue: null,
    };
    this.persistDraft();

    try {
      const res = await this.api.submitInput(
        cur.nodeId,
        sessionId,
        pending.commandId,
        pending.request,
      );
      if (!this.isActive(epoch)) return { kind: "aborted" };
      assertSubmitInputResponse(res, pending.commandId);
      return this.applyAcceptedInput(
        cur.nodeId,
        sessionId,
        pending.commandId,
        res.deliveryAttemptId ?? null,
        res.deliveryState ?? null,
        pending.request.text,
      );
    } catch (err) {
      if (!this.isActive(epoch)) return { kind: "aborted" };
      const failure = applyInputFailure(this.attempt!, prevInput, pending, err);
      this.attempt = failure.nextAttempt;
      this.persistDraft();
      return { kind: "needs_action", reason: failure.reason, sessionId };
    }
  }

  private applyAcceptedInput(
    nodeId: string,
    sessionId: string,
    commandId: string,
    deliveryAttemptId: string | null,
    deliveryState: "dispatching" | "delivered" | "not_sent" | "uncertain" | null,
    confirmedText: string,
  ): FirstSendActionResult {
    const cur = this.attempt;

    if (deliveryState === "delivered" || deliveryState === "dispatching") {
      const shouldNavigate = this.onHomeView;
      const attachments = this.acceptedAttachments.map((att) => ({ ...att }));
      this.lastCompletedHandoff = {
        text: confirmedText,
        attachments,
        harness: cur?.createRequest?.harness ?? this.draft.harness,
        projectPaths: [
          ...(cur?.createRequest?.projectPaths ?? this.draft.projectPaths),
        ],
        uploadedCount: attachments.length,
      };
      this.markRecentlyDispatched(nodeId, sessionId);
      this.resetAttemptState(true, nodeId);
      this.clearPersistedDraft();
      return {
        kind: "completed",
        target: { nodeId, sessionId },
        shouldNavigate,
        deliveryState,
      };
    }

    if (cur) {
      this.attempt = {
        ...cur,
        input: {
          kind: "accepted",
          commandId,
          deliveryAttemptId,
          deliveryState,
          sentText: confirmedText,
        },
        issue: acceptedDeliveryIssue(deliveryState),
      };
      this.persistDraft();
    }
    return {
      kind: "accepted_not_delivered",
      target: { nodeId, sessionId },
      deliveryState,
      deliveryAttemptId,
    };
  }

  private updateFile(attachmentId: string, patch: Partial<FirstSendFile>): void {
    this.files = this.files.map((item) =>
      item.attachmentId === attachmentId ? { ...item, ...patch } : item,
    );
  }
}
