import createClient, { type ClientOptions } from "openapi-fetch";
import type { components, operations, paths } from "./schema.js";

export type { components, operations, paths };
export type Schemas = components["schemas"];

export type ErrorCode = Schemas["ErrorCode"];
export type ErrorResponse = Schemas["ErrorResponse"];
export type NodeInfo = Schemas["NodeInfo"];
export type UpdateChannel = Schemas["UpdateChannel"];
export type UpdateState = Schemas["UpdateState"];
export type UpdateBuildInfo = Schemas["UpdateBuildInfo"];
export type UpdateRelease = Schemas["UpdateRelease"];
export type UpdateProgress = Schemas["UpdateProgress"];
export type UpdateActivity = Schemas["UpdateActivity"];
export type NodeUpdateStatus = Schemas["NodeUpdateStatus"];
export type QuotaStatus = Schemas["QuotaStatus"];
export type QuotaWindowKind = Schemas["QuotaWindowKind"];
export type QuotaWindow = Schemas["QuotaWindow"];
export type QuotaPool = Schemas["QuotaPool"];
export type HarnessQuota = Schemas["HarnessQuota"];
export type NodeQuotasResponse = Schemas["NodeQuotasResponse"];
export type MessageOrigin = Schemas["MessageOrigin"];
export type Capabilities = Schemas["Capabilities"];
export type Session = Schemas["Session"];
export type SessionSummary = Schemas["SessionSummary"];
export type Stream = Schemas["Stream"];
export type QueuedMessage = Schemas["QueuedMessage"];
export type Dialog = Schemas["Dialog"];
export type ProjectRef = Schemas["ProjectRef"];
export type ProjectCloneState = Schemas["ProjectCloneState"];
export type ProjectClonePhase = Schemas["ProjectClonePhase"];
export type ProjectCloneProgress = Schemas["ProjectCloneProgress"];
export type ProjectCloneJob = Schemas["ProjectCloneJob"];
export type AttachmentRef = Schemas["AttachmentRef"];
export type WorkspaceView = Schemas["WorkspaceView"];
export type WorkspaceDiff = Schemas["WorkspaceDiff"];
export type FileContent = Schemas["FileContent"];

export type StreamEvent = Schemas["StreamEvent"];
export type StreamEventPayload = Schemas["StreamEventPayload"];
export type ExecutionSettings = Schemas["ExecutionSettings"];
export type RuntimeSettings = Schemas["RuntimeSettings"];
export type RuntimeSettingsScope = Schemas["RuntimeSettingsScope"];
export type MessageEventPayload = Schemas["MessageEventPayload"];
export type ThinkingEventPayload = Schemas["ThinkingEventPayload"];
export type ToolCallEventPayload = Schemas["ToolCallEventPayload"];
export type ToolCallDetails = Schemas["ToolCallDetailsResponse"];
export type TurnEventPayload = Schemas["TurnEventPayload"];
export type StreamLifecycleEventPayload = Schemas["StreamLifecycleEventPayload"];
export type DialogEventPayload = Schemas["DialogEventPayload"];
export type QueueEventPayload = Schemas["QueueEventPayload"];
export type SessionEventPayload = Schemas["SessionEventPayload"];

export type NodeCursor = Schemas["NodeCursor"];
export type ResumeQueueGuardedRequest = Schemas["ResumeQueueGuardedRequest"];
export type SessionSnapshotState = Schemas["SessionSnapshotState"];
export type ResyncReason = Schemas["ResyncReason"];
export type WSClientFrame = Schemas["WSClientFrame"];
export type SubscribeShellFrame = Schemas["SubscribeShellFrame"];
export type SubscribeSessionFrame = Schemas["SubscribeSessionFrame"];
export type UnsubscribeSessionFrame = Schemas["UnsubscribeSessionFrame"];
export type WSServerFrame = Schemas["WSServerFrame"];
export type ShellSnapshotFrame = Schemas["ShellSnapshotFrame"];
export type ShellDeltaFrame = Schemas["ShellDeltaFrame"];
export type NodeStatusFrame = Schemas["NodeStatusFrame"];
export type NodeUpdateFrame = Schemas["NodeUpdateFrame"];
export type NodeProjectClonesFrame = Schemas["NodeProjectClonesFrame"];
export type SessionTitleStateFrame = Schemas["SessionTitleStateFrame"];
export type SessionSnapshotFrame = Schemas["SessionSnapshotFrame"];
export type SessionEventsFrame = Schemas["SessionEventsFrame"];
export type SessionResyncRequiredFrame = Schemas["SessionResyncRequiredFrame"];

export function createApiClient(options: ClientOptions = {}) {
  return createClient<paths>({
    baseUrl: "",
    ...options,
  });
}

export type ApiClient = ReturnType<typeof createApiClient>;
