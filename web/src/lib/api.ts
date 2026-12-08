import {
  createApiClient,
  type ApiClient,
  type AttachmentRef,
  type ErrorCode,
  type ErrorResponse,
  type FileContent,
  type NodeInfo,
  type QueuedMessage,
  type ResumeQueueGuardedRequest,
  type Schemas,
  type Session,
  type WorkspaceDiff,
  type WorkspaceView,
} from "../gen/client.js";
import {
  supportsFirstSendRecovery,
  validateAttachmentRef,
  validateCreateSessionResponse,
  validateCreationReceipt,
  validateInputReceipt,
  validateKnownProjectsResponse,
  validateSubmitInputResponse,
  type ValidatedCreateSessionResponse,
  type ValidatedSubmitInputResponse,
  type ValidationResult,
} from "./firstSendApi.js";

import {
  IntakeRouteError,
  type CommandIntake,
  type IntakeAddress,
  type IntakeReceipt,
} from "./commandIntake.svelte.js";
import { createIntakeApiAdapter } from "./commandIntakeTransport.js";
import { uuidv7 } from "./uuidv7.js";
import { supportsGuardedDelivery } from "./steerTarget.js";

/**
 * Capability check for guarded queue resume (`POST /queue/resume-guarded`).
 * Never inferred from harness name, network state, or error responses.
 */
export function supportsGuardedResume(
  node: Pick<NodeInfo, "supportsGuardedResume"> | null | undefined,
): boolean {
  return node?.supportsGuardedResume === true;
}

export {
  supportsFirstSendRecovery,
  supportsGuardedDelivery,
  type ValidatedCreateSessionResponse,
  type ValidatedSubmitInputResponse,
};

export type ApiErrorCode =
  | ErrorCode
  | "network_error"
  | "invalid_response"
  | "node_catalog_pending";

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

export interface ConnectPeerRequest {
  hubUrl: string;
  token: string;
  name?: string;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: ApiErrorCode;
  readonly details?: Record<string, unknown>;

  constructor(
    status: number,
    code: ApiErrorCode,
    message: string,
    details?: Record<string, unknown>,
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

export type SessionMutationResult = Pick<Session, "id" | "archiveRevision" | "archivedAt">;

export interface ZavodApi {
  listNodes(): Promise<Schemas["ListNodesResponse"]>;
  listKnownProjects(nodeId: string): Promise<Schemas["KnownProjectsResponse"]>;
  getCreationReceipt(
    nodeId: string,
    commandId: string,
  ): Promise<Schemas["CreationReceipt"]>;
  getInputReceipt(
    nodeId: string,
    sessionId: string,
    commandId: string,
  ): Promise<Schemas["InputReceipt"]>;
  getSessionUpload(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
  ): Promise<AttachmentRef>;
  putSessionUpload(
    nodeId: string,
    sessionId: string,
    attachmentId: string,
    file: File,
  ): Promise<AttachmentRef>;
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
  getLocalDiff(
    nodeId: string,
    sessionId: string,
    opts?: { project?: string; cursor?: string; limit?: number },
  ): Promise<WorkspaceDiff>;
  readSessionFile(
    nodeId: string,
    sessionId: string,
    path: string,
  ): Promise<FileContent>;
  uploadSessionFile(
    nodeId: string,
    sessionId: string,
    file: File,
  ): Promise<AttachmentRef>;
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

function toApiError(
  error: ErrorResponse | undefined,
  response?: Response,
): ApiError {
  const status = response?.status ?? 0;
  if (error && typeof error === "object" && "code" in error) {
    return new ApiError(status, error.code, error.message, error.details);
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
    return err.kind === "unknown_node"
      ? new ApiError(0, "node_catalog_pending", err.message)
      : new ApiError(400, "bad_request", err.message);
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
      return (await response.json()) as T;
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
  const applied = (receipt: IntakeReceipt) => intakeAdapter!.applied(receipt);
  const submissionReceipt = (receipt: IntakeReceipt, mode: Schemas["InputMode"]) =>
    intakeAdapter!.submissionReceipt(receipt, mode);

  function useAddressedRoute(nodeId: string | undefined): boolean {
    if (!intake) return false;
    if (!nodeId) {
      throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
    }
    const route = intake.routeFor(nodeId);
    if (route.kind === "unknown") {
      throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
    }
    if (route.kind === "addressed") return true;
    intake.legacyWarning = true;
    return false;
  }

  async function addressedUpload(nodeId: string, sessionId: string, attachmentId: string, file: File): Promise<AttachmentRef | undefined> {
    const receipt = await intake?.upload(nodeId, { sessionId, attachmentId, file }, attachmentId);
    if (!receipt) return undefined;
    await applied(receipt);
    return unwrapValidated(await client.GET("/api/nodes/{nodeId}/sessions/{id}/uploads/{attachmentId}", {
      params: { path: { nodeId, id: sessionId, attachmentId } },
    }), (data) => validateAttachmentRef(data, attachmentId));
  }

  return {
    async listNodes() {
      try {
        const catalog = unwrap(await client.GET("/api/nodes"));
        localNodeId = catalog.localNodeId;
        return catalog;
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async listKnownProjects(nodeId) {
      try {
        return unwrapValidated(
          await client.GET("/api/nodes/{nodeId}/known-projects", {
            params: { path: { nodeId } },
          }),
          validateKnownProjectsResponse,
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async getCreationReceipt(nodeId, commandId) {
      try {
        const addressed = await intake?.lookupKnown(nodeId, commandId);
        if (addressed) {
          if (addressed.operation !== "create_session" || !addressed.sessionId || addressed.targetDeleted) {
            throw new ApiError(404, "not_found", "Созданная задача недоступна.");
          }
          return { sessionId: addressed.sessionId };
        }
        return unwrapValidated(
          await client.GET("/api/nodes/{nodeId}/creation-receipts/{commandId}", {
            params: { path: { nodeId, commandId } },
          }),
          validateCreationReceipt,
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async createSession(nodeId, idempotencyKey, body) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "create_session", body }, idempotencyKey);
        if (addressed) {
          const current = await applied(addressed);
          if (!current.sessionId || current.targetDeleted) throw new ApiError(404, "not_found", "Созданная задача удалена.");
          return { commandId: idempotencyKey, created: !current.replayed, session: { id: current.sessionId } };
        }
        return unwrapValidated(
          await client.POST("/api/nodes/{nodeId}/sessions", {
            params: {
              path: { nodeId },
              header: { "Idempotency-Key": idempotencyKey },
            },
            body,
          }),
          (data) => validateCreateSessionResponse(data, idempotencyKey),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async patchSession(nodeId, sessionId, body) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "patch_session", sessionId, body });
        if (addressed) {
          const current = await applied(addressed);
          return {
            id: sessionId,
            ...(body.guardedArchive ? { archiveRevision: current.seq } : {}),
            ...(body.guardedArchive?.action === "hide" ? { archivedAt: current.acceptedAt } : {}),
          };
        }
        return unwrap(
          await client.PATCH("/api/nodes/{nodeId}/sessions/{id}", {
            params: { path: { nodeId, id: sessionId } },
            body,
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async deleteSession(nodeId, sessionId) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "delete_session", sessionId });
        if (addressed) {
          const current = await applied(addressed);
          return { sessionId, deleted: current.targetDeleted === true, seq: current.seq };
        }
        return unwrap(
          await client.DELETE("/api/nodes/{nodeId}/sessions/{id}", {
            params: { path: { nodeId, id: sessionId } },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async submitInput(nodeId, sessionId, idempotencyKey, body) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "submit_input", sessionId, body }, idempotencyKey);
        if (addressed) return submissionReceipt(addressed, body.mode);
        return unwrapValidated(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/input", {
            params: {
              path: { nodeId, id: sessionId },
              header: { "Idempotency-Key": idempotencyKey },
            },
            body,
          }),
          (data) => validateSubmitInputResponse(data, idempotencyKey, body.mode),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async steerSession(nodeId, sessionId, idempotencyKey, body) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "steer_session", sessionId, body }, idempotencyKey);
        if (addressed) return submissionReceipt(addressed, "steer");
        return unwrapValidated(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/steer", {
            params: {
              path: { nodeId, id: sessionId },
              header: { "Idempotency-Key": idempotencyKey },
            },
            body,
          }),
          (data) => validateSubmitInputResponse(data, idempotencyKey, "steer"),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async getInputReceipt(nodeId, sessionId, commandId) {
      try {
        const addressed = await intake?.lookupKnown(nodeId, commandId);
        if (addressed) {
          if (addressed.sessionId !== sessionId || !addressed.deliveryAttemptId || !addressed.deliveryState) {
            throw new ApiError(200, "invalid_response", "Неполная квитанция ввода.");
          }
          return {
            sessionId,
            deliveryAttemptId: addressed.deliveryAttemptId,
            deliveryState: addressed.deliveryState,
          };
        }
        return unwrapValidated(
          await client.GET(
            "/api/nodes/{nodeId}/sessions/{id}/input-receipts/{commandId}",
            {
              params: { path: { nodeId, id: sessionId, commandId } },
            },
          ),
          (data) => validateInputReceipt(data, sessionId),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async updateQueuedMessageVersion(nodeId, sessionId, msgId, version, text) {
      try {
        const addressed = await intake?.submit(nodeId, {
          operation: "edit_queued_message", sessionId, body: { id: msgId, version, text },
        });
        if (addressed) return applied(addressed);
        return unwrap(
          await client.PATCH(
            "/api/nodes/{nodeId}/sessions/{id}/queue/{msgId}/versions/{version}",
            {
              params: { path: { nodeId, id: sessionId, msgId, version } },
              body: { text },
            },
          ),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async deleteQueuedMessageVersion(nodeId, sessionId, msgId, version) {
      try {
        const addressed = await intake?.submit(nodeId, {
          operation: "delete_queued_message", sessionId, body: { id: msgId, version },
        });
        if (addressed) {
          await applied(addressed);
          return { ok: true };
        }
        return unwrap(
          await client.DELETE(
            "/api/nodes/{nodeId}/sessions/{id}/queue/{msgId}/versions/{version}",
            {
              params: { path: { nodeId, id: sessionId, msgId, version } },
            },
          ),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async resumeQueueGuarded(nodeId, sessionId, body) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "resume_queue", sessionId, body });
        if (addressed) {
          await applied(addressed);
          return { ok: true };
        }
        return unwrap(
          await client.POST(
            "/api/nodes/{nodeId}/sessions/{id}/queue/resume-guarded",
            {
              params: { path: { nodeId, id: sessionId } },
              body,
            },
          ),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async stopSession(nodeId, sessionId) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "stop_session", sessionId });
        if (addressed) {
          await applied(addressed);
          return { ok: true };
        }
        return unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/stop", {
            params: { path: { nodeId, id: sessionId } },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async restartSession(nodeId, sessionId) {
      try {
        const addressed = await intake?.submit(nodeId, { operation: "restart_session", sessionId });
        if (addressed) {
          await applied(addressed);
          return { ok: true };
        }
        return unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/restart", {
            params: { path: { nodeId, id: sessionId } },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async respondDialog(
      nodeId,
      sessionId,
      requestId,
      idempotencyKey,
      answer,
      exactAnswerJson,
    ) {
      try {
        const addressed = await intake?.submit(nodeId, {
          operation: "respond_dialog",
          sessionId,
          body: { requestId, answerJson: exactAnswerJson ?? JSON.stringify(answer) },
        }, idempotencyKey);
        if (addressed) {
          const state = {
            accepted: "answering",
            applied: "answered",
            failed: "failed",
            uncertain: "uncertain",
          } as const;
          return {
            commandId: addressed.commandId,
            requestId,
            replayed: addressed.replayed,
            state: state[addressed.state],
            deliveryAttemptId: addressed.deliveryAttemptId,
            deliveryState: addressed.deliveryState,
          };
        }
        return unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/dialogs/{requestId}", {
            params: {
              path: { nodeId, id: sessionId, requestId },
              header: { "Idempotency-Key": idempotencyKey },
            },
            body:
              exactAnswerJson !== undefined
                ? { answerJson: exactAnswerJson }
                : { answer },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async attachProject(nodeId, sessionId, path) {
      try {
        const addressed = await intake?.submit(nodeId, {
          operation: "attach_project", sessionId, body: { path },
        });
        if (addressed) return applied(addressed);
        return unwrap(
          await client.POST("/api/nodes/{nodeId}/sessions/{id}/projects", {
            params: { path: { nodeId, id: sessionId } },
            body: { path },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async detachProject(nodeId, sessionId, name, bindingId) {
      try {
        if (useAddressedRoute(nodeId)) {
          if (!bindingId) throw new ApiError(409, "conflict", "Обновите список привязок проекта.");
          const addressed = await intake!.submit(nodeId, {
            operation: "detach_project", sessionId, body: { bindingId },
          });
          if (addressed) return applied(addressed);
        }
        return unwrap(
          await client.DELETE("/api/nodes/{nodeId}/sessions/{id}/projects", {
            params: { path: { nodeId, id: sessionId }, query: { name } },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async inspectWorkspace(nodeId, sessionId) {
      try {
        return unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/workspace", {
            params: { path: { nodeId, id: sessionId } },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async getLocalDiff(nodeId, sessionId, opts) {
      try {
        return unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/diff", {
            params: {
              path: { nodeId, id: sessionId },
              query: opts,
            },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async readSessionFile(nodeId, sessionId, path) {
      try {
        return unwrap(
          await client.GET("/api/nodes/{nodeId}/sessions/{id}/file", {
            params: {
              path: { nodeId, id: sessionId },
              query: { path },
            },
          }),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async uploadSessionFile(nodeId, sessionId, file) {
      const formData = new FormData();
      formData.append("file", file);
      const url = `${normalizedBaseUrl}/api/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(sessionId)}/uploads`;
      try {
        const addressed = await addressedUpload(nodeId, sessionId, uuidv7(), file);
        if (addressed) return addressed;
        const response = await getFetch()(url, {
          method: "POST",
          body: formData,
        });
        if (!response.ok) {
          let errBody: ErrorResponse | undefined;
          try {
            errBody = (await response.json()) as ErrorResponse;
          } catch {
            errBody = undefined;
          }
          throw toApiError(errBody, response);
        }
        let parsed: unknown;
        try {
          parsed = await response.json();
        } catch {
          throw new ApiError(
            response.status,
            "invalid_response",
            "Invalid JSON in upload response.",
          );
        }
        const checked = validateAttachmentRef(parsed);
        if (!checked.ok) {
          throw new ApiError(response.status, "invalid_response", checked.reason);
        }
        return checked.value;
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async getSessionUpload(nodeId, sessionId, attachmentId) {
      try {
        return unwrapValidated(
          await client.GET(
            "/api/nodes/{nodeId}/sessions/{id}/uploads/{attachmentId}",
            {
              params: { path: { nodeId, id: sessionId, attachmentId } },
            },
          ),
          (data) => validateAttachmentRef(data, attachmentId),
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async putSessionUpload(nodeId, sessionId, attachmentId, file) {
      const formData = new FormData();
      formData.append("file", file);
      const url = `${normalizedBaseUrl}/api/nodes/${encodeURIComponent(nodeId)}/sessions/${encodeURIComponent(sessionId)}/uploads/${encodeURIComponent(attachmentId)}`;
      try {
        const addressed = await addressedUpload(nodeId, sessionId, attachmentId, file);
        if (addressed) return addressed;
        const response = await getFetch()(url, {
          method: "PUT",
          body: formData,
        });
        if (!response.ok) {
          let errBody: ErrorResponse | undefined;
          try {
            errBody = (await response.json()) as ErrorResponse;
          } catch {
            errBody = undefined;
          }
          throw toApiError(errBody, response);
        }
        let parsed: unknown;
        try {
          parsed = await response.json();
        } catch {
          throw new ApiError(
            response.status,
            "invalid_response",
            "Invalid JSON in upload response.",
          );
        }
        const checked = validateAttachmentRef(parsed, attachmentId);
        if (!checked.ok) {
          throw new ApiError(response.status, "invalid_response", checked.reason);
        }
        return checked.value;
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async listPeers() {
      const peers = await requestJson<PeersListResponse>("/api/peers", { method: "GET" });
      localNodeId = peers.localNode.nodeId;
      return peers;
    },

    async createPeerInvite(body) {
      try {
        if (intake) {
          if (!localNodeId) throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
          const receipt = await intake.submit(localNodeId, { operation: "create_peer_invite", body });
          if (receipt) {
            await applied(receipt);
            if (receipt.peerInvite) return receipt.peerInvite;
            throw new ApiError(502, "peer_outcome_uncertain", "Приглашение выдано. Утерянный секрет можно отозвать из квитанции.");
          }
        }
        return await requestJson<CreatePeerInviteResponse>("/api/peer/invites", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        });
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async revokePeerInvite(inviteId, owner) {
      try {
        if (!intake) throw new ApiError(400, "bad_request", "Отзыв приглашения недоступен на этой машине.");
        let receipt: IntakeReceipt | undefined;
        if (owner) {
          receipt = await intake.revokeRecoveredInvite(inviteId, owner);
        } else {
          if (!localNodeId) throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
          receipt = await intake.submit(localNodeId, {
            operation: "revoke_peer_invite",
            body: { inviteId },
          });
        }
        if (!receipt) throw new ApiError(400, "bad_request", "Отзыв приглашения недоступен на этой машине.");
        await applied(receipt);
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async connectPeer(body) {
      try {
        if (intake) {
          if (!localNodeId) throw new IntakeRouteError("unknown_node", "Сведения о выбранной машине ещё не получены.");
          const receipt = await intake.submit(localNodeId, { operation: "connect_peer", body });
          if (receipt) {
            const current = await applied(receipt);
            const peers = await requestJson<PeersListResponse>("/api/peers", { method: "GET" });
            const saved = peers.outbound.find((entry) => entry.id === current.resultId);
            if (!saved) throw new ApiError(409, "conflict", "Это подключение уже изменилось.");
            return saved;
          }
        }
        return await requestJson<OutboundPeerInfo>("/api/peers/connect", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        });
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },

    async removePeer(peerId, direction, bindingId) {
      try {
        if (useAddressedRoute(localNodeId)) {
          if (!direction || !bindingId) throw new ApiError(409, "conflict", "Обновите список подключений.");
          const receipt = await intake!.submit(localNodeId!, {
            operation: "disconnect_peer", body: { peerId, direction, bindingId },
          });
          if (receipt) {
            await applied(receipt);
            return { ok: true };
          }
        }
        const query = direction ? `?direction=${encodeURIComponent(direction)}` : "";
        return await requestJson<{ ok: boolean }>(
          `/api/peers/${encodeURIComponent(peerId)}${query}`,
          { method: "DELETE" },
        );
      } catch (err) {
        throw wrapNetworkError(err);
      }
    },
  };
}
