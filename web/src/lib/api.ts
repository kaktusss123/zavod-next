import {
  createApiClient,
  type ApiClient,
  type AttachmentRef,
  type ErrorCode,
  type ErrorResponse,
  type FileContent,
  type NodeQuotasResponse,
  type NodeUpdateStatus,
  type QueuedMessage,
  type ResumeQueueGuardedRequest,
  type Schemas,
  type Session,
  type ToolCallDetails,
  type WorkspaceDiff,
  type WorkspaceView,
} from "../gen/client.js";
import {
  validateAttachmentRef,
  validateKnownProjectsResponse,
  type ValidatedCreateSessionResponse,
  type ValidatedSubmitInputResponse,
  type ValidationResult,
} from "./firstSendApi.js";
import {
  IntakeRouteError,
  type CommandIntake,
  type IntakeAddress,
  type IntakeReceipt,
  type IntakeRequest,
} from "./commandIntake.svelte.js";
import { createIntakeApiAdapter } from "./commandIntakeTransport.js";

export type { ValidatedCreateSessionResponse, ValidatedSubmitInputResponse };

export type ApiErrorCode =
  | ErrorCode
  | "network_error"
  | "invalid_response"
  | "node_catalog_pending"
  | "node_intake_unsupported";

export interface PeerLocalNode {
  nodeId: string;
  name: string;
  role: "local" | "hub" | "node";
}

export interface InboundPeerInfo {
  bindingId?: string;
  peerId: string;
  name: string;
  online: boolean;
  lastSeenAt?: string;
}

export interface OutboundPeerInfo {
  bindingId?: string;
  id: string;
  peerId: string;
  hubNodeId: string;
  name: string;
  hubUrl: string;
  online: boolean;
  lastError: string;
}

export interface PeersListResponse {
  direct?: { url: string; pin: string };
  publicUrl?: string;
  localNode: PeerLocalNode;
  inbound: InboundPeerInfo[];
  outbound: OutboundPeerInfo[];
}

export interface CreatePeerInviteResponse {
  id: string;
  name: string;
  token: string;
  expiresAt: string;
}

export type ConnectPeerRequest = Schemas["ConnectPeerCommandBody"];

export class ApiError extends Error {
  readonly status: number;
  readonly code: ApiErrorCode;
  readonly details?: Record<string, unknown>;

  constructor(
    status: number,
    code: ApiErrorCode,
    message: string,
    details?: Record<string, unknown>,
    readonly preparation?: Schemas["ProjectPreparationError"],
  ) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.details = details;
  }

  get isUncertain(): boolean {
    return (
      this.status === 502 ||
      this.status === 504 ||
      this.code === "peer_outcome_uncertain" ||
      this.code === "network_error" ||
      this.code === "invalid_response"
    );
  }

  get isNodeOffline(): boolean {
    return this.status === 503 || this.code === "node_offline";
  }

  get isConflict(): boolean {
    return this.status === 409 || this.code === "conflict";
  }

  get isNotFound(): boolean {
    return this.status === 404 || this.code === "not_found";
  }

  get isForbidden(): boolean {
    return this.status === 403 || this.code === "forbidden";
  }
}

/**
 * Classifies non-definite failures of mutating requests whose write may have
 * been committed before the response was lost, keeping `node_offline`,
 * `node_catalog_pending`, and `node_intake_unsupported` distinct.
 */
export function isUncertainWriteError(err: ApiError): boolean {
  if (
    err.code === "node_catalog_pending" ||
    err.code === "node_intake_unsupported" ||
    err.code === "node_offline"
  ) {
    return false;
  }
  return (
    err.isUncertain ||
    err.status === 0 ||
    err.status === 408 ||
    err.status === 429 ||
    err.status >= 500 ||
    err.code === "internal_error"
  );
}

export type SessionMutationResult = Pick<Session, "id" | "archiveRevision" | "archivedAt"> & {
  readonly seq?: number;
  readonly nodeEpoch?: string;
};

export interface LocalDiffQuery {
  project?: string;
  cursor?: string;
  limit?: number;
  mode?: Schemas["DiffMode"];
  base?: string;
  commit?: string;
}

export interface AgySharedApi {
  getAgySharedPermissions?(nodeId: string): Promise<Schemas["AgySharedPermissions"]>;
  updateAgySharedPermissions?(
    nodeId: string,
    body: Schemas["UpdateAgySharedPermissionsRequest"],
  ): Promise<Schemas["AgySharedPermissions"]>;
}

export interface AtlassianApi {
  status(nodeId: string, signal?: AbortSignal): Promise<Schemas["AtlassianStatus"]>;
  lookupJiraIssues(nodeId: string, body: Schemas["JiraLookup"], signal?: AbortSignal): Promise<Schemas["JiraLookupResult"]>;
  connect(nodeId: string, product: Schemas["AtlassianProduct"], body: Schemas["AtlassianLogin"]): Promise<Schemas["AtlassianStatus"]>;
  disconnect(nodeId: string, product: Schemas["AtlassianProduct"]): Promise<Schemas["AtlassianStatus"]>;
}

export interface ZavodApi extends AgySharedApi {
  atlassian?: AtlassianApi;
  listNodes(options?: { readonly refresh?: boolean }): Promise<Schemas["ListNodesResponse"]>;
  listKnownProjects(nodeId: string): Promise<Schemas["KnownProjectsResponse"]>;
  getProjectCatalog?(nodeId: string): Promise<Schemas["ProjectCatalogResponse"]>;
  getProjectBranches?(
    nodeId: string,
    path: string,
    signal?: AbortSignal,
  ): Promise<Schemas["ProjectBranches"]>;
  listNodeDirectories?(
    nodeId: string,
    options?: { readonly path?: string; readonly includeHidden?: boolean },
  ): Promise<Schemas["DirectoryListingResponse"]>;
  cloneProject?(
    nodeId: string,
    body: Schemas["CloneProjectRequest"],
    options?: { readonly signal?: AbortSignal },
  ): Promise<Schemas["CloneProjectResponse"]>;
  listProjectClones?(nodeId: string): Promise<Schemas["ProjectCloneJobsResponse"]>;
  startProjectClone?(
    nodeId: string,
    body: Schemas["CloneProjectRequest"],
  ): Promise<Schemas["ProjectCloneJobResponse"]>;
  cancelProjectClone?(
    nodeId: string,
    jobId: string,
  ): Promise<Schemas["ProjectCloneJobResponse"]>;
  searchNodeSessions?(
    nodeId: string,
    options: {
      readonly q: string;
      readonly limit?: number;
      readonly includeArchived?: boolean;
      readonly signal?: AbortSignal;
    },
  ): Promise<Schemas["SessionSearchResponse"]>;
  getNodeSettings?(nodeId: string): Promise<Schemas["NodeSettingsResponse"]>;
  updateNodeSettings?(
    nodeId: string,
    body: Schemas["UpdateNodeSettingsRequest"],
  ): Promise<Schemas["NodeSettingsResponse"]>;
  getNodeUpdate?(nodeId: string): Promise<NodeUpdateStatus>;
  checkNodeUpdate?(nodeId: string): Promise<NodeUpdateStatus>;
  setNodeUpdateChannel?(
    nodeId: string,
    channel: "edge" | "stable",
  ): Promise<NodeUpdateStatus>;
  applyNodeUpdate?(
    nodeId: string,
    options?: { readonly allowDowngrade?: boolean },
  ): Promise<NodeUpdateStatus>;
  getHarnessLaunchConfig?(
    nodeId: string,
  ): Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
  updateHarnessLaunchConfig?(
    nodeId: string,
    body: Schemas["UpdateHarnessLaunchConfigRequest"],
  ): Promise<Schemas["NodeHarnessLaunchConfigResponse"]>;
  getForgeStatus?(
    nodeId: string,
    force?: boolean,
  ): Promise<Schemas["NodeForgeStatusResponse"]>;
  getNodeQuotas?(
    nodeId: string,
    force?: boolean,
  ): Promise<NodeQuotasResponse>;
  updateForgeConfig?(
    nodeId: string,
    body: Schemas["UpdateForgeConfigRequest"],
  ): Promise<Schemas["NodeForgeStatusResponse"]>;
  loginForgeHost?(
    nodeId: string,
    body: Schemas["ForgeAuthLoginRequest"],
  ): Promise<Schemas["NodeForgeStatusResponse"]>;
  logoutForgeHost?(
    nodeId: string,
    body: Schemas["ForgeAuthLogoutRequest"],
  ): Promise<Schemas["NodeForgeStatusResponse"]>;
  refreshSessionChangeRequests?(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["RefreshSessionChangeRequestsResponse"]>;
  getSessionSchedules?(nodeId: string, sessionId: string, before?: number): Promise<Schemas["SessionSchedules"]>;
  changeSchedule?(nodeId: string, sessionId: string, body: Schemas["ScheduleChange"]): Promise<unknown>;
  setSessionChangeRequestLink?(
    nodeId: string,
    sessionId: string,
    body: Schemas["SetSessionChangeRequestLinkRequest"],
  ): Promise<Schemas["RefreshSessionChangeRequestsResponse"]>;
  getSessionUpload(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
  ): Promise<AttachmentRef>;
  getSessionUploadContent?(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
  ): Promise<Blob>;
  putSessionUpload(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
    file: File,
    options?: { readonly signal?: AbortSignal },
  ): Promise<AttachmentRef>;
  listSecretFiles?(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["SecretFile"][]>;
  createSecretFile?(
    nodeId: string,
    sessionId: string,
    body: Schemas["CreateSecretFileCommandBody"],
    commandId?: string,
  ): Promise<IntakeReceipt>;
  updateSecretFileRetention?(
    nodeId: string,
    sessionId: string,
    secretId: string,
    keepUntilDeleted: boolean,
  ): Promise<IntakeReceipt>;
  deleteSecretFile?(
    nodeId: string,
    sessionId: string,
    secretId: string,
  ): Promise<IntakeReceipt>;
  createSession(
    nodeId: string,
    idempotencyKey: string,
    body: Schemas["CreateSessionRequest"],
  ): Promise<ValidatedCreateSessionResponse>;
  patchSession(
    nodeId: string,
    sessionId: string,
    body: Schemas["PatchSessionRequest"],
  ): Promise<SessionMutationResult>;
  regenerateSessionTitle?(
    nodeId: string,
    sessionId: string,
  ): Promise<Session>;
  deleteSession(
    nodeId: string,
    sessionId: string,
  ): Promise<Schemas["DeleteSessionResponse"]>;
  submitInput(
    nodeId: string,
    sessionId: string,
    idempotencyKey: string,
    body: Schemas["SubmitInputRequest"],
  ): Promise<ValidatedSubmitInputResponse>;
  steerSession(
    nodeId: string,
    sessionId: string,
    idempotencyKey: string,
    body: Schemas["SteerSessionRequest"],
  ): Promise<ValidatedSubmitInputResponse>;
  updateQueuedMessageVersion(
    nodeId: string,
    sessionId: string,
    msgId: string,
    version: number,
    text: string,
  ): Promise<QueuedMessage | IntakeReceipt>;
  deleteQueuedMessageVersion(
    nodeId: string,
    sessionId: string,
    msgId: string,
    version: number,
  ): Promise<Schemas["AckResponse"]>;
  resumeQueueGuarded(
    nodeId: string,
    sessionId: string,
    body: ResumeQueueGuardedRequest,
  ): Promise<Schemas["AckResponse"]>;
  stopSession(nodeId: string, sessionId: string): Promise<Schemas["AckResponse"]>;
  restartSession(nodeId: string, sessionId: string): Promise<Schemas["AckResponse"]>;
  handoffSession?(
    nodeId: string,
    sessionId: string,
    body: Schemas["HandoffSessionRequest"],
  ): Promise<Schemas["HandoffSessionResponse"]>;
  forkSession?(
    nodeId: string,
    sessionId: string,
    body: Schemas["ForkSessionRequest"],
  ): Promise<Schemas["ForkSessionResponse"]>;
  respondDialog(
    nodeId: string,
    sessionId: string,
    requestId: string,
    idempotencyKey: string,
    answer: Record<string, unknown>,
    exactAnswerJson?: string,
  ): Promise<Schemas["RespondDialogResponse"]>;
  attachProject(
    nodeId: string,
    sessionId: string,
    path: string,
  ): Promise<Schemas["ProjectMutationResponse"] | IntakeReceipt>;
  detachProject(
    nodeId: string,
    sessionId: string,
    name: string,
    bindingId?: string,
  ): Promise<Schemas["DetachProjectResponse"] | IntakeReceipt>;
  inspectWorkspace(nodeId: string, sessionId: string): Promise<WorkspaceView>;
  inspectWorkspaceWithSignal?(
    nodeId: string,
    sessionId: string,
    signal?: AbortSignal,
  ): Promise<WorkspaceView>;
  getLocalDiff(
    nodeId: string,
    sessionId: string,
    opts?: LocalDiffQuery,
  ): Promise<WorkspaceDiff>;
  getLocalDiffWithSignal?(
    nodeId: string,
    sessionId: string,
    opts?: LocalDiffQuery,
    signal?: AbortSignal,
  ): Promise<WorkspaceDiff>;
  readSessionFile(
    nodeId: string,
    sessionId: string,
    path: string,
    ref?: string,
  ): Promise<FileContent>;
  resolveSessionFile?(
    nodeId: string,
    sessionId: string,
    path: string,
    signal?: AbortSignal,
  ): Promise<Schemas["ResolveSessionFileResponse"]>;
  getToolCallDetails?(
    nodeId: string,
    sessionId: string,
    params: { streamId: string; turnId?: string; toolCallId: string },
    signal?: AbortSignal,
  ): Promise<ToolCallDetails>;
  searchSessionFiles?(
    nodeId: string,
    sessionId: string,
    opts?: { q?: string; limit?: number },
  ): Promise<Schemas["ProjectFileSearchResponse"]>;
  searchProjectFiles?(
    nodeId: string,
    opts?: { path?: string[]; q?: string; limit?: number },
  ): Promise<Schemas["ProjectFileSearchResponse"]>;
  listHarnessCommands?(
    nodeId: string,
    opts: { harness: string; sessionId?: string; path?: string[] },
  ): Promise<Schemas["HarnessCommandCatalogResponse"]>;
  listPeers(): Promise<PeersListResponse>;
  createPeerInvite(body: {
    name: string;
    ttlSeconds?: number;
  }): Promise<CreatePeerInviteResponse>;
  revokePeerInvite?(
    inviteId: string,
    owner?: IntakeAddress,
  ): Promise<void>;
  connectPeer(body: ConnectPeerRequest): Promise<OutboundPeerInfo>;
  removePeer(
    peerId: string,
    direction?: "inbound" | "outbound",
    bindingId?: string,
  ): Promise<{ ok: boolean }>;
}

const DIALOG_RECEIPT_STATE = {
  accepted: "answering",
  applied: "answered",
  failed: "failed",
  uncertain: "uncertain",
} as const;

function toApiError(
  error: ErrorResponse | undefined,
  response?: Response,
): ApiError {
  const status = response?.status ?? 0;
  if (error && typeof error === "object" && "code" in error) {
    return new ApiError(status, error.code, error.message, error.details, error.preparation);
  }
  if (status === 502 || status === 504) {
    return new ApiError(
      status,
      "peer_outcome_uncertain",
      status === 504
        ? "Gateway timeout: outcome uncertain."
        : "Peer outcome uncertain: connection dropped before confirmation.",
    );
  }
  if (status === 503) {
    return new ApiError(503, "node_offline", "Target node is offline.");
  }
  if (status === 409) {
    return new ApiError(409, "conflict", "Conflict with current state or idempotency key.");
  }
  return new ApiError(
    status,
    status === 0 ? "network_error" : "internal_error",
    response?.statusText || "Request failed",
  );
}

function wrapNetworkError(err: unknown): ApiError {
  if (err instanceof ApiError) {
    return err;
  }
  if (err instanceof IntakeRouteError) {
    switch (err.kind) {
      case "unknown_node":
        return new ApiError(0, "node_catalog_pending", err.message);
      case "unsupported_node":
        return new ApiError(400, "node_intake_unsupported", err.message);
      case "stale_epoch":
      case "command_uncertain":
        return new ApiError(409, "conflict", err.message);
      case "command_conflict":
        return new ApiError(409, "conflict", err.message, {
          reason: "idempotency_key_conflict",
        });
      case "unverified_receipt":
        return new ApiError(400, "bad_request", err.message);
    }
  }
  const message =
    err instanceof Error ? err.message : "Network error while contacting server";
  return new ApiError(0, "network_error", message);
}

function unwrap<T>(res: {
  data?: T;
  error?: ErrorResponse;
  response: Response;
}): T {
  if (res.error !== undefined || !res.response.ok) {
    throw toApiError(res.error, res.response);
  }
  if (res.data === undefined) {
    throw new ApiError(
      res.response.status,
      "invalid_response",
      "Invalid or empty success response from server.",
    );
  }
  return res.data;
}

function unwrapValidated<T>(
  res: {
    data?: unknown;
    error?: ErrorResponse;
    response: Response;
  },
  validate: (data: unknown) => ValidationResult<T>,
): T {
  const raw = unwrap(res);
  const checked = validate(raw);
  if (!checked.ok) {
    throw new ApiError(res.response.status, "invalid_response", checked.reason);
  }
  return checked.value;
}

function validateSharedPermissions(raw: unknown): ValidationResult<Schemas["AgySharedPermissions"]> {
  const profile = raw as Partial<Schemas["AgySharedPermissions"]> | null;
  if (
    typeof profile?.version !== "string" || !profile.version ||
    ![profile.allow, profile.ask, profile.deny].every(
      (list) => Array.isArray(list) && list.every((rule) => typeof rule === "string"),
    )
  ) return { ok: false, reason: "Invalid agy Shared permissions" };
  return { ok: true, value: profile as Schemas["AgySharedPermissions"] };
}

function unknownNodeError(): IntakeRouteError {
  return new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
}

function unsupportedNodeError(): IntakeRouteError {
  return new IntakeRouteError(
    "unsupported_node",
    "Выбранная машина не поддерживает защищённый приём команд. Обновите узел.",
  );
}

export function createZavodApi(
  client: ApiClient = createApiClient(),
  baseUrl = "",
  fetchImpl?: typeof fetch,
  intake?: CommandIntake,
): ZavodApi {
  const normalizedBaseUrl = baseUrl.replace(/\/+$/, "");
  const getFetch = (): typeof fetch => fetchImpl ?? globalThis.fetch;
  let localNodeId: string | undefined;

  async function requestJson<T>(path: string, init?: RequestInit): Promise<T> {
    const url = `${normalizedBaseUrl}${path}`;
    try {
      const response = await getFetch()(url, init);
      if (!response.ok) {
        let errBody: ErrorResponse | undefined;
        try {
          errBody = (await response.json()) as ErrorResponse;
        } catch {
          errBody = undefined;
        }
        throw toApiError(errBody, response);
      }
      try {
        return (await response.json()) as T;
      } catch {
        throw new ApiError(
          response.status,
          "invalid_response",
          "Invalid JSON response from server.",
        );
      }
    } catch (err) {
      throw wrapNetworkError(err);
    }
  }

  const intakeAdapter = intake
    ? createIntakeApiAdapter(intake, {
        requestJson,
        errorStatus: (error) => (error instanceof ApiError ? error.status : 0),
        createConflictError: (message) => new ApiError(409, "conflict", message),
        createUncertainError: (message) => new ApiError(502, "peer_outcome_uncertain", message),
      })
    : undefined;

  async function run<T>(fn: () => Promise<T>): Promise<T> {
    try {
      return await fn();
    } catch (err) {
      throw wrapNetworkError(err);
    }
  }

  function requireIntake(): CommandIntake {
    if (!intake) throw unknownNodeError();
    return intake;
  }

  function requireAddressedRoute(nodeId: string | undefined): CommandIntake {
    const activeIntake = requireIntake();
    if (!nodeId) {
      throw unknownNodeError();
    }
    const route = activeIntake.routeFor(nodeId);
    if (route.kind === "unknown") {
      throw unknownNodeError();
    }
    if (route.kind === "unsupported") {
      throw unsupportedNodeError();
    }
    return activeIntake;
  }

  function submitCommand(
    nodeId: string,
    request: IntakeRequest,
    commandId?: string,
  ): Promise<IntakeReceipt> {
    return requireIntake().submit(nodeId, request, commandId);
  }

  async function applyCommand(
    nodeId: string,
    request: IntakeRequest,
    commandId?: string,
    options?: { readonly maxWaitMs?: number },
  ): Promise<IntakeReceipt> {
    return intakeAdapter!.applied(
      await submitCommand(nodeId, request, commandId),
      options,
    );
  }

  async function fetchSessionUpload(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
  ): Promise<AttachmentRef> {
    return unwrapValidated(
      await client.GET("/api/nodes/{nodeId}/sessions/{id}/uploads/{attachmentId}", {
        params: { path: { nodeId, id: sessionId, attachmentId } },
      }),
      (data) => validateAttachmentRef(data, attachmentId),
    );
  }

  return {
    listNodes(options) {
      return run(async () => {
        const catalog = unwrap(
          options?.refresh
            ? await client.GET("/api/nodes", { params: { query: { refresh: true } } })
            : await client.GET("/api/nodes"),
        );
        localNodeId = catalog.localNodeId;
        return catalog;
      });
    },

    listKnownProjects(nodeId) {
      return run(async () =>
        unwrapValidated(
          await client.GET("/api/nodes/{nodeId}/known-projects", {
            params: { path: { nodeId } },
          }),
          validateKnownProjectsResponse,
        ),
      );
    },

    getProjectCatalog(nodeId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/project-catalog", {
            params: { path: { nodeId } },
          }),
        ),
      );
    },

    getProjectBranches(nodeId, path, signal) {
      return run(async () => {
        const info = unwrap(
          await client.GET("/api/nodes/{nodeId}/projects/branches", {
            params: { path: { nodeId }, query: { path } },
            cache: "no-store",
            signal,
          }),
        );
        if (!info || typeof info.current !== "string" || typeof info.upstream !== "string" ||
            !["repo", "worktree", "dir"].includes(info.kind) ||
            !Array.isArray(info.branches) || !info.branches.every((ref) => typeof ref === "string")) {
          throw new ApiError(200, "invalid_response", "Invalid project branch catalog");
        }
        return info;
      });
    },

    listNodeDirectories(nodeId, options) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/fs/dirs", {
            params: {
              path: { nodeId },
              query: {
                ...(options?.path ? { path: options.path } : {}),
                ...(options?.includeHidden ? { includeHidden: true } : {}),
              },
            },
          }),
        ),
      );
    },

    cloneProject(nodeId, body, options) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/projects/clone", {
            params: { path: { nodeId } },
            body,
            ...(options?.signal ? { signal: options.signal } : {}),
          }),
        ),
      );
    },

    listProjectClones(nodeId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/projects/clones", {
            params: { path: { nodeId } },
          }),
        ),
      );
    },

    startProjectClone(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/projects/clones", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    cancelProjectClone(nodeId, jobId) {
      return run(async () =>
        unwrap(
          await client.DELETE("/api/nodes/{nodeId}/projects/clones/{jobId}", {
            params: { path: { nodeId, jobId } },
          }),
        ),
      );
    },

    searchNodeSessions(nodeId, options) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/search", {
            params: {
              path: { nodeId },
              query: {
                q: options.q,
                ...(options.limit !== undefined ? { limit: options.limit } : {}),
                ...(options.includeArchived !== undefined
                  ? { includeArchived: options.includeArchived }
                  : {}),
              },
            },
            ...(options.signal ? { signal: options.signal } : {}),
          }),
        ),
      );
    },

    getAgySharedPermissions(nodeId) {
      return run(async () =>
        unwrapValidated(
          await client.GET("/api/nodes/{nodeId}/agy/shared-permissions", {
            params: { path: { nodeId } },
          }),
          validateSharedPermissions,
        ),
      );
    },

    updateAgySharedPermissions(nodeId, body) {
      return run(async () =>
        unwrapValidated(
          await client.PUT("/api/nodes/{nodeId}/agy/shared-permissions", {
            params: { path: { nodeId } },
            body,
          }),
          validateSharedPermissions,
        ),
      );
    },

    getNodeSettings(nodeId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/settings", {
            params: { path: { nodeId } },
          }),
        ),
      );
    },

    updateNodeSettings(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.PUT("/api/nodes/{nodeId}/settings", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    getNodeUpdate(nodeId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/update", {
            params: { path: { nodeId } },
            cache: "no-store",
          }),
        ),
      );
    },

    checkNodeUpdate(nodeId) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/update/check", {
            params: { path: { nodeId } },
          }),
        ),
      );
    },

    setNodeUpdateChannel(nodeId, channel) {
      return run(async () =>
        unwrap(
          await client.PUT("/api/nodes/{nodeId}/update/channel", {
            params: { path: { nodeId } },
            body: { channel },
          }),
        ),
      );
    },

    applyNodeUpdate(nodeId, options) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/update/apply", {
            params: { path: { nodeId } },
            ...(options?.allowDowngrade
              ? { body: { allowDowngrade: true } }
              : {}),
          }),
        ),
      );
    },

    getHarnessLaunchConfig(nodeId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/harness-launch-config", {
            params: { path: { nodeId } },
          }),
        ),
      );
    },

    updateHarnessLaunchConfig(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.PUT("/api/nodes/{nodeId}/harness-launch-config", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    atlassian: {
      status(nodeId, signal) {
        return run(async () => unwrap(await client.GET("/api/nodes/{nodeId}/atlassian", {
          params: { path: { nodeId } }, signal,
        })));
      },
      lookupJiraIssues(nodeId, body, signal) {
        return run(async () => unwrap(await client.POST("/api/nodes/{nodeId}/atlassian/jira/issues", {
          params: { path: { nodeId } }, body, signal,
        })));
      },
      connect(nodeId, product, body) {
        return run(async () => unwrap(await client.PUT("/api/nodes/{nodeId}/atlassian/{product}", {
          params: { path: { nodeId, product } },
          body,
        })));
      },
      disconnect(nodeId, product) {
        return run(async () => unwrap(await client.DELETE("/api/nodes/{nodeId}/atlassian/{product}", {
          params: { path: { nodeId, product } },
        })));
      },
    },

    getForgeStatus(nodeId, force) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/forge/status", {
            params: {
              path: { nodeId },
              query: force ? { force: true } : {},
            },
          }),
        ),
      );
    },

    getNodeQuotas(nodeId, force) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/quotas", {
            params: {
              path: { nodeId },
              query: force ? { force: true } : {},
            },
          }),
        ),
      );
    },

    updateForgeConfig(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.PUT("/api/nodes/{nodeId}/forge/config", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    loginForgeHost(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/forge/auth/login", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    logoutForgeHost(nodeId, body) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/forge/auth/logout", {
            params: { path: { nodeId } },
            body,
          }),
        ),
      );
    },

    refreshSessionChangeRequests(nodeId, sessionId) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/crqs/refresh", {
            params: { path: { nodeId, id: sessionId } },
          }),
        ),
      );
    },

    getSessionSchedules(nodeId, sessionId, before) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/schedules", {
            params: { path: { nodeId, id: sessionId }, query: { before } },
          }),
        ),
      );
    },


    changeSchedule(nodeId, sessionId, body) {
      return run(() => applyCommand(nodeId, { operation: "change_schedule", sessionId, body }));
    },

    setSessionChangeRequestLink(nodeId, sessionId, body) {
      return run(async () =>
        unwrap(
          await client.PUT("/api/nodes/{nodeId}/sessions/{id}/crqs/link", {
            params: { path: { nodeId, id: sessionId } },
            body,
          }),
        ),
      );
    },

    createSession(nodeId, idempotencyKey, body) {
      return run(async () => {
        const current = await applyCommand(
          nodeId,
          { operation: "create_session", body },
          idempotencyKey,
          body.worktreeBranch || body.syncRepos ? { maxWaitMs: 35_000 } : undefined,
        );
        if (!current.sessionId || current.targetDeleted) {
          throw new ApiError(404, "not_found", "Созданная задача удалена.");
        }
        return {
          commandId: idempotencyKey,
          created: !current.replayed,
          session: { id: current.sessionId },
        };
      });
    },

    patchSession(nodeId, sessionId, body) {
      return run(async () => {
        const current = await applyCommand(nodeId, { operation: "patch_session", sessionId, body });
        return {
          id: sessionId,
          seq: current.seq,
          nodeEpoch: current.nodeEpoch,
          ...(body.guardedArchive ? { archiveRevision: current.seq } : {}),
          ...(body.guardedArchive?.action === "hide" ? { archivedAt: current.acceptedAt } : {}),
        };
      });
    },

    regenerateSessionTitle(nodeId, sessionId) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/regenerate-title", {
            params: { path: { nodeId, id: sessionId } },
          }),
        ),
      );
    },

    deleteSession(nodeId, sessionId) {
      return run(async () => {
        const current = await applyCommand(nodeId, { operation: "delete_session", sessionId });
        return { sessionId, deleted: current.targetDeleted === true, seq: current.seq };
      });
    },

    submitInput(nodeId, sessionId, idempotencyKey, body) {
      return run(async () => {
        const receipt = await submitCommand(
          nodeId,
          { operation: "submit_input", sessionId, body },
          idempotencyKey,
        );
        return intakeAdapter!.submissionReceipt(receipt, body.mode);
      });
    },

    steerSession(nodeId, sessionId, idempotencyKey, body) {
      return run(async () => {
        const receipt = await submitCommand(
          nodeId,
          { operation: "steer_session", sessionId, body },
          idempotencyKey,
        );
        return intakeAdapter!.submissionReceipt(receipt, "steer");
      });
    },

    updateQueuedMessageVersion(nodeId, sessionId, msgId, version, text) {
      return run(() =>
        applyCommand(nodeId, {
          operation: "edit_queued_message",
          sessionId,
          body: { id: msgId, version, text },
        }),
      );
    },

    deleteQueuedMessageVersion(nodeId, sessionId, msgId, version) {
      return run(async () => {
        await applyCommand(nodeId, {
          operation: "delete_queued_message",
          sessionId,
          body: { id: msgId, version },
        });
        return { ok: true };
      });
    },

    resumeQueueGuarded(nodeId, sessionId, body) {
      return run(async () => {
        await applyCommand(nodeId, { operation: "resume_queue", sessionId, body });
        return { ok: true };
      });
    },

    stopSession(nodeId, sessionId) {
      return run(async () => {
        await applyCommand(nodeId, { operation: "stop_session", sessionId });
        return { ok: true };
      });
    },

    restartSession(nodeId, sessionId) {
      return run(async () => {
        await applyCommand(
          nodeId,
          { operation: "restart_session", sessionId },
          undefined,
          { maxWaitMs: 35_000 },
        );
        return { ok: true };
      });
    },

    handoffSession(nodeId, sessionId, body) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/handoff", {
            params: { path: { nodeId, id: sessionId } },
            body,
          }),
        ),
      );
    },

    forkSession(nodeId, sessionId, body) {
      return run(async () =>
        unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/fork", {
            params: { path: { nodeId, id: sessionId } },
            body,
          }),
        ),
      );
    },

    respondDialog(nodeId, sessionId, requestId, idempotencyKey, answer, exactAnswerJson) {
      return run(async () => {
        const receipt = await submitCommand(
          nodeId,
          {
            operation: "respond_dialog",
            sessionId,
            body: { requestId, answerJson: exactAnswerJson ?? JSON.stringify(answer) },
          },
          idempotencyKey,
        );
        return {
          commandId: receipt.commandId,
          requestId,
          replayed: receipt.replayed,
          state: DIALOG_RECEIPT_STATE[receipt.state],
          deliveryAttemptId: receipt.deliveryAttemptId,
          deliveryState: receipt.deliveryState,
        };
      });
    },

    attachProject(nodeId, sessionId, path) {
      return run(() =>
        applyCommand(nodeId, { operation: "attach_project", sessionId, body: { path } }),
      );
    },

    detachProject(nodeId, sessionId, _name, bindingId) {
      return run(() => {
        requireAddressedRoute(nodeId);
        if (!bindingId) {
          throw new ApiError(409, "conflict", "Обновите список привязок проекта.");
        }
        return applyCommand(nodeId, {
          operation: "detach_project",
          sessionId,
          body: { bindingId },
        });
      });
    },

    inspectWorkspace(nodeId, sessionId) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/workspace", {
            params: { path: { nodeId, id: sessionId } },
          }),
        ),
      );
    },

    inspectWorkspaceWithSignal(nodeId, sessionId, signal) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/workspace", {
            params: { path: { nodeId, id: sessionId } },
            signal,
          }),
        ),
      );
    },

    getLocalDiff(nodeId, sessionId, opts) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/diff", {
            params: { path: { nodeId, id: sessionId }, query: opts },
          }),
        ),
      );
    },

    getLocalDiffWithSignal(nodeId, sessionId, opts, signal) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/diff", {
            params: { path: { nodeId, id: sessionId }, query: opts },
            signal,
          }),
        ),
      );
    },

    readSessionFile(nodeId, sessionId, path, ref) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/file", {
            params: {
              path: { nodeId, id: sessionId },
              query: ref ? { path, ref } : { path },
            },
          }),
        ),
      );
    },

    resolveSessionFile(nodeId, sessionId, path, signal) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/file/resolve", {
            params: {
              path: { nodeId, id: sessionId },
              query: { path },
            },
            ...(signal ? { signal } : {}),
          }),
        ),
      );
    },

    getToolCallDetails(nodeId, sessionId, params, signal) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/tool-call", {
            params: {
              path: { nodeId, id: sessionId },
              query: {
                streamId: params.streamId,
                ...(params.turnId ? { turnId: params.turnId } : {}),
                toolCallId: params.toolCallId,
              },
            },
            ...(signal ? { signal } : {}),
          }),
        ),
      );
    },

    searchSessionFiles(nodeId, sessionId, opts) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/files", {
            params: {
              path: { nodeId, id: sessionId },
              query: opts,
            },
          }),
        ),
      );
    },

    searchProjectFiles(nodeId, opts) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/projects/files", {
            params: {
              path: { nodeId },
              query: opts,
            },
          }),
        ),
      );
    },

    listHarnessCommands(nodeId, opts) {
      return run(async () =>
        unwrap(
          await client.GET("/api/nodes/{nodeId}/commands", {
            params: {
              path: { nodeId },
              query: opts,
            },
          }),
        ),
      );
    },

    getSessionUpload(nodeId, sessionId, attachmentId) {
      return run(() => fetchSessionUpload(nodeId, sessionId, attachmentId));
    },

    getSessionUploadContent(nodeId, sessionId, attachmentId) {
      return run(async () => {
        const path = `/api/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(sessionId)}/uploads/${encodeURIComponent(attachmentId)}/content`;
        const response = await getFetch()(`${normalizedBaseUrl}${path}`);
        if (!response.ok) {
          let errBody: ErrorResponse | undefined;
          try {
            errBody = (await response.json()) as ErrorResponse;
          } catch {
            errBody = undefined;
          }
          throw toApiError(errBody, response);
        }
        return response.blob();
      });
    },

    putSessionUpload(nodeId, sessionId, attachmentId, file, options) {
      return run(async () => {
        const receipt = await requireIntake().upload(
          nodeId,
          { sessionId, attachmentId, file },
          attachmentId,
          options?.signal,
        );
        await intakeAdapter!.applied(receipt);
        return fetchSessionUpload(nodeId, sessionId, attachmentId);
      });
    },

    listSecretFiles(nodeId, sessionId) {
      return run(async () => {
        const res = unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/secrets", {
            params: { path: { nodeId, id: sessionId } },
          }),
        );
        return res.items ?? [];
      });
    },

    createSecretFile(nodeId, sessionId, body, commandId) {
      return run(async () =>
        applyCommand(
          nodeId,
          {
            operation: "create_secret_file",
            sessionId,
            body,
          },
          commandId,
        ),
      );
    },

    updateSecretFileRetention(nodeId, sessionId, secretId, keepUntilDeleted) {
      return run(async () =>
        applyCommand(nodeId, {
          operation: "update_secret_file",
          sessionId,
          body: { secretId, keepUntilDeleted },
        }),
      );
    },

    deleteSecretFile(nodeId, sessionId, secretId) {
      return run(async () =>
        applyCommand(nodeId, {
          operation: "delete_secret_file",
          sessionId,
          body: { secretId },
        }),
      );
    },

    async listPeers() {
      const peers = await requestJson<PeersListResponse>("/api/peers", { method: "GET" });
      localNodeId = peers.localNode.nodeId;
      return peers;
    },

    createPeerInvite(body) {
      return run(async () => {
        if (!localNodeId) throw unknownNodeError();
        const receipt = await submitCommand(localNodeId, { operation: "create_peer_invite", body });
        await intakeAdapter!.applied(receipt);
        if (receipt.peerInvite) return receipt.peerInvite;
        throw new ApiError(
          502,
          "peer_outcome_uncertain",
          "Приглашение выдано. Утерянный секрет можно отозвать из квитанции.",
        );
      });
    },

    revokePeerInvite(inviteId, owner) {
      return run(async () => {
        const activeIntake = requireIntake();
        const receipt = owner
          ? await activeIntake.revokeRecoveredInvite(inviteId, owner)
          : await submitCommand(
              localNodeId ?? (() => { throw unknownNodeError(); })(),
              { operation: "revoke_peer_invite", body: { inviteId } },
            );
        await intakeAdapter!.applied(receipt);
      });
    },

    connectPeer(body) {
      return run(async () => {
        if (!localNodeId) throw unknownNodeError();
        // The remote join can take 15 s, followed by a 2 s initial tunnel attempt.
        const current = await applyCommand(
          localNodeId,
          { operation: "connect_peer", body },
          undefined,
          { maxWaitMs: 20_000 },
        );
        const peers = await requestJson<PeersListResponse>("/api/peers", { method: "GET" });
        const saved = peers.outbound.find((entry) => entry.id === current.resultId);
        if (!saved) throw new ApiError(409, "conflict", "Это подключение уже изменилось.");
        return saved;
      });
    },

    removePeer(peerId, direction, bindingId) {
      return run(async () => {
        requireAddressedRoute(localNodeId);
        if (!direction || !bindingId) {
          throw new ApiError(409, "conflict", "Обновите список подключений.");
        }
        await applyCommand(localNodeId!, {
          operation: "disconnect_peer",
          body: { peerId, direction, bindingId },
        });
        return { ok: true };
      });
    },
  };
}
