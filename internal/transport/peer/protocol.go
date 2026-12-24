package peer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// FrameType identifies the kind of control or data frame sent over /api/peer/connect.
type FrameType string

const (
	FrameHello             FrameType = "hello"
	FrameHelloAck          FrameType = "hello.ack"
	FrameRPCRequest        FrameType = "rpc.req"
	FrameRPCResponse       FrameType = "rpc.resp"
	FrameSubShellStart     FrameType = "sub.shell.start"
	FrameSubShellStop      FrameType = "sub.shell.stop"
	FrameShellSnapshot     FrameType = "shell.snapshot"
	FrameShellDelta        FrameType = "shell.delta"
	FrameNodeUpdate        FrameType = "node.update"
	FrameNodeProjectClones FrameType = "node.project_clones"
	FrameNodeCapabilities  FrameType = "node.capabilities"
	FrameSessionTitleState FrameType = "session.title_state"
	FrameSubSessionStart   FrameType = "sub.session.start"
	FrameSubSessionStop    FrameType = "sub.session.stop"
	FrameSessionHistory    FrameType = "session.history"
	FrameSessionHistoryAck FrameType = "session.history_ack"
	FrameSessionSnapshot   FrameType = "session.snapshot"
	FrameSessionEvents     FrameType = "session.events"
	FrameSessionResync     FrameType = "session.resync"
	FrameSessionClosed     FrameType = "session.closed"
	FrameSessionError      FrameType = "session.error"
	FrameStreamOpen        FrameType = "stream.open"
	FrameStreamReady       FrameType = "stream.ready"
	FrameStreamData        FrameType = "stream.data"
	FrameStreamCredit      FrameType = "stream.credit"
	FrameStreamClose       FrameType = "stream.close"
)

// RPC method names proxied from Hub to remote Node EngineService.
const (
	MethodNodeInfo                   = "node_info"
	MethodListProjectPaths           = "list_project_paths"
	MethodGetProjectCatalog          = "get_project_catalog"
	MethodGetProjectBranches         = "get_project_branches"
	MethodListDirectories            = "list_directories"
	MethodCloneProject               = "clone_project"
	MethodStartProjectClone          = "start_project_clone"
	MethodListProjectClones          = "list_project_clones"
	MethodCancelProjectClone         = "cancel_project_clone"
	MethodShellSnapshot              = "shell_snapshot"
	MethodCreateSession              = "create_session"
	MethodCreatePreparedSession      = "create_prepared_session"
	MethodLookupCreateReceipt        = "lookup_create_receipt"
	MethodPatchSession               = "patch_session"
	MethodGuardedArchive             = "guarded_archive"
	MethodDeleteSession              = "delete_session"
	MethodSubmitInput                = "submit_input"
	MethodSteerSession               = "steer_session"
	MethodLookupInputReceipt         = "lookup_input_receipt"
	MethodUpdateQueuedMessage        = "update_queued_message"
	MethodUpdateQueuedMessageVersion = "update_queued_message_version"
	MethodDeleteQueuedMessage        = "delete_queued_message"
	MethodDeleteQueuedMessageVersion = "delete_queued_message_version"
	MethodResumeQueue                = "resume_queue"
	MethodResumeQueueGuarded         = "resume_queue_guarded"
	MethodStopSession                = "stop_session"
	MethodRestartSession             = "restart_session"
	MethodRespondDialog              = "respond_dialog"
	MethodAttachProject              = "attach_project"
	MethodDetachProject              = "detach_project"
	MethodInspectWorkspace           = "inspect_workspace"
	MethodLocalDiff                  = "local_diff"
	MethodReadFile                   = "read_file"
	MethodReadFileAtRef              = "read_file_at_ref"
	MethodReadFileContent            = "read_file_content"
	MethodResolveSessionFile         = "resolve_session_file"
	MethodSaveUpload                 = "save_upload"
	MethodGetUpload                  = "get_upload"
	MethodReadUploadContent          = "read_upload_content"
	MethodPutUpload                  = "put_upload"
	MethodListSecretFiles            = "list_secret_files"
	MethodGetHarnessLaunchConfig     = "get_harness_launch_config"
	MethodSetHarnessLaunchConfig     = "set_harness_launch_config"
	MethodGetForgeStatus             = "get_forge_status"
	MethodUpdateForgeConfig          = "update_forge_config"
	MethodLoginForgeHost             = "login_forge_host"
	MethodLogoutForgeHost            = "logout_forge_host"
	MethodSessionSchedules           = "session_schedules"
	MethodRefreshSessionCRQs         = "refresh_session_crqs"
	MethodSetSessionCRQLink          = "set_session_crq_link"
	MethodSearchSessionFiles         = "search_session_files"
	MethodSearchProjectFiles         = "search_project_files"
	MethodListHarnessCommands        = "list_harness_commands"
	MethodSearchSessions             = "search_sessions"
	MethodListSessions               = "list_sessions"
	MethodGetSessionDetail           = "get_session_detail"
	MethodReadSessionMessages        = "read_session_messages"
	MethodGetToolCallDetails         = "get_tool_call_details"
	MethodGetNodeSettings            = "get_node_settings"
	MethodUpdateNodeSettings         = "update_node_settings"
	MethodRegenerateSessionTitle     = "regenerate_session_title"
	MethodGetAgySharedPermissions    = "get_agy_shared_permissions"
	MethodUpdateAgySharedPermissions = "update_agy_shared_permissions"
	MethodGetUpdateStatus            = "get_update_status"
	MethodCheckUpdates               = "check_updates"
	MethodSetUpdateChannel           = "set_update_channel"
	MethodApplyUpdate                = "apply_update"
	MethodGetNodeQuotas              = "get_node_quotas"
	MethodHandoffSession             = "handoff_session"
	MethodForkSession                = "fork_session"
)

// Envelope is the JSON frame exchanged over the peer WebSocket tunnel.
type Envelope struct {
	Type    FrameType       `json:"type"`
	ID      string          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError preserves domain error categories across the peer tunnel.
type RPCError struct {
	Code        string                          `json:"code"`
	Message     string                          `json:"message"`
	Reason      string                          `json:"reason,omitempty"`
	Preparation *domain.ProjectPreparationError `json:"preparation,omitempty"`
}

type helloPayload struct {
	ScheduleVersion int             `json:"scheduleVersion,omitempty"`
	NodeInfo        domain.NodeInfo `json:"nodeInfo"`
	BinaryFrames    bool            `json:"binaryFrames,omitempty"`
	HistoryPages    bool            `json:"historyPages,omitempty"`
	FileStreams     bool            `json:"fileStreams,omitempty"`
	Bidirectional   bool            `json:"bidirectional,omitempty"`
}

type helloAckPayload struct {
	ScheduleVersion int              `json:"scheduleVersion,omitempty"`
	PeerID          string           `json:"peerId"`
	HubNodeID       string           `json:"hubNodeId,omitempty"`
	NodeInfo        *domain.NodeInfo `json:"nodeInfo,omitempty"`
	BinaryFrames    bool             `json:"binaryFrames,omitempty"`
	HistoryPages    bool             `json:"historyPages,omitempty"`
	FileStreams     bool             `json:"fileStreams,omitempty"`
	Bidirectional   bool             `json:"bidirectional,omitempty"`
}

type sessionIDReq struct {
	SessionID string `json:"sessionId"`
}

type nodeInfoReq struct {
	Refresh bool `json:"refresh,omitempty"`
}

type guardedArchiveReq struct {
	SessionID      string                   `json:"sessionId"`
	GuardedArchive domain.GuardedArchiveCmd `json:"guardedArchive"`
}

type updateQueuedReq struct {
	SessionID string `json:"sessionId"`
	MsgID     string `json:"msgId"`
	Text      string `json:"text"`
}

type updateQueuedVersionReq struct {
	SessionID       string `json:"sessionId"`
	MsgID           string `json:"msgId"`
	ExpectedVersion int64  `json:"expectedVersion"`
	Text            string `json:"text"`
}

type deleteQueuedReq struct {
	SessionID string `json:"sessionId"`
	MsgID     string `json:"msgId"`
}

type deleteQueuedVersionReq struct {
	SessionID       string `json:"sessionId"`
	MsgID           string `json:"msgId"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

type attachProjectReq struct {
	SessionID string `json:"sessionId"`
	RawPath   string `json:"rawPath"`
}

type detachProjectReq struct {
	SessionID   string `json:"sessionId"`
	ProjectName string `json:"projectName"`
}

type localDiffReq struct {
	SessionID string          `json:"sessionId"`
	Opts      domain.DiffOpts `json:"opts"`
}

type readFileReq struct {
	SessionID string `json:"sessionId"`
	ReqPath   string `json:"reqPath"`
	Ref       string `json:"ref,omitempty"`
}

type resolveSessionFileReq struct {
	SessionID string `json:"sessionId"`
	ReqPath   string `json:"reqPath"`
}

type searchSessionFilesReq struct {
	SessionID string `json:"sessionId"`
	Query     string `json:"query,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type searchProjectFilesReq struct {
	ProjectPaths []string `json:"projectPaths,omitempty"`
	Query        string   `json:"query,omitempty"`
	Limit        int      `json:"limit,omitempty"`
}

type listHarnessCommandsReq struct {
	Harness      string   `json:"harness"`
	SessionID    string   `json:"sessionId,omitempty"`
	ProjectPaths []string `json:"projectPaths,omitempty"`
}

type saveUploadReq struct {
	SessionID    string `json:"sessionId"`
	AttachmentID string `json:"attachmentId,omitempty"`
	Filename     string `json:"filename"`
	MimeType     string `json:"mimeType"`
	Data         []byte `json:"data,omitempty"`
}

type knownProjectsResp struct {
	Paths []string `json:"paths"`
}

type listDirectoriesReq struct {
	Path          string `json:"path,omitempty"`
	IncludeHidden bool   `json:"includeHidden,omitempty"`
}

type createReceiptReq struct {
	CommandID string `json:"commandId"`
}

type createReceiptResp struct {
	SessionID string `json:"sessionId"`
}

type inputReceiptReq struct {
	SessionID string `json:"sessionId"`
	CommandID string `json:"commandId"`
}

type getUploadReq struct {
	SessionID    string `json:"sessionId"`
	AttachmentID string `json:"attachmentId"`
}

type uploadContentResp struct {
	Attachment domain.AttachmentRef `json:"attachment"`
	Data       []byte               `json:"data"`
}

func isBinaryUploadRPC(header binaryHeader) bool {
	return header.Type == FrameRPCRequest &&
		(header.Method == MethodSaveUpload || header.Method == MethodPutUpload || header.Method == methodAcceptCommandUpload) &&
		header.Total == 0 && header.Offset == 0
}

// A negotiated binary message is a JSON header, a newline, and raw bytes.
type binaryHeader struct {
	Envelope
	Offset int `json:"offset,omitempty"`
	Total  int `json:"total,omitempty"`
}

const (
	sessionChunkBytes      = 1 << 20
	maxSessionInitBytes    = 128 << 20
	maxHubSessionInitBytes = 256 << 20
)

func encodeBinaryFrame(header binaryHeader, data []byte) ([]byte, error) {
	raw, err := json.Marshal(header)
	if err != nil {
		return nil, err
	}
	if len(raw)+1+len(data) > defaultTunnelReadLimit {
		return nil, domain.ErrPayloadTooLarge
	}
	frame := make([]byte, 0, len(raw)+1+len(data))
	frame = append(frame, raw...)
	frame = append(frame, '\n')
	return append(frame, data...), nil
}

func decodeBinaryFrame(raw []byte) (binaryHeader, []byte, error) {
	var header binaryHeader
	line, data, ok := bytes.Cut(raw, []byte{'\n'})
	if !ok {
		return header, nil, errors.New("missing binary frame header")
	}
	if err := json.Unmarshal(line, &header); err != nil {
		return header, nil, err
	}
	return header, data, nil
}

type subSessionStartReq struct {
	SessionID       string `json:"sessionId"`
	AfterEpoch      string `json:"afterEpoch,omitempty"`
	AfterSeq        int64  `json:"afterSeq,omitempty"`
	HistoryPages    bool   `json:"historyPages,omitempty"`
	DeferToolBodies bool   `json:"deferToolBodies,omitempty"`
}

type sessionEventsPayload struct {
	NodeID    string               `json:"nodeId"`
	NodeEpoch string               `json:"nodeEpoch"`
	Events    []domain.StreamEvent `json:"events"`
}

type sessionResyncPayload struct {
	NodeID    string              `json:"nodeId"`
	NodeEpoch string              `json:"nodeEpoch"`
	Reason    domain.ResyncReason `json:"reason"`
}

func encodeRPCError(err error) *RPCError {
	if err == nil {
		return nil
	}
	code := "internal_error"
	var reason string
	switch {
	case errors.Is(err, domain.ErrBadRequest):
		code = "bad_request"
	case errors.Is(err, domain.ErrUnsupportedCapability):
		code = "unsupported_capability"
	case errors.Is(err, domain.ErrUnauthorized):
		code = "unauthorized"
	case errors.Is(err, domain.ErrForbidden):
		code = "forbidden"
	case errors.Is(err, domain.ErrNotFound):
		code = "not_found"
	case errors.Is(err, domain.ErrConflict):
		code = "conflict"
		reason = string(domain.ConflictReasonOf(err))
	case errors.Is(err, domain.ErrQueuePaused):
		code = "queue_paused"
	case errors.Is(err, domain.ErrLaunchSuperseded):
		code = "launch_superseded"
	case errors.Is(err, domain.ErrPayloadTooLarge):
		code = "payload_too_large"
	case errors.Is(err, domain.ErrNodeOffline):
		code = "node_offline"
	case errors.Is(err, domain.ErrPeerUncertain):
		code = "peer_outcome_uncertain"
	}
	var preparation *domain.ProjectPreparationError
	errors.As(err, &preparation)
	return &RPCError{Code: code, Message: err.Error(), Reason: reason, Preparation: preparation}
}

func decodeRPCError(e *RPCError) error {
	if e == nil {
		return nil
	}
	var sentinel error
	switch e.Code {
	case "bad_request":
		if e.Preparation != nil {
			return e.Preparation
		}
		sentinel = domain.ErrBadRequest
	case "unsupported_capability":
		sentinel = domain.ErrUnsupportedCapability
	case "unauthorized":
		sentinel = domain.ErrUnauthorized
	case "forbidden":
		sentinel = domain.ErrForbidden
	case "not_found":
		sentinel = domain.ErrNotFound
	case "conflict":
		if reason, ok := domain.ParseConflictReason(e.Reason); ok {
			msg := e.Message
			if msg == domain.ErrConflict.Error() {
				msg = ""
			} else {
				msg = strings.TrimPrefix(msg, domain.ErrConflict.Error()+": ")
			}
			return &domain.ConflictError{Reason: reason, Message: msg}
		}
		sentinel = domain.ErrConflict
	case "queue_paused":
		sentinel = domain.ErrQueuePaused
	case "launch_superseded":
		sentinel = domain.ErrLaunchSuperseded
	case "payload_too_large":
		sentinel = domain.ErrPayloadTooLarge
	case "node_offline":
		sentinel = domain.ErrNodeOffline
	case "peer_outcome_uncertain":
		sentinel = domain.ErrPeerUncertain
	default:
		return errors.New(e.Message)
	}
	if e.Message == "" || e.Message == sentinel.Error() {
		return sentinel
	}
	return fmt.Errorf("%w: %s", sentinel, strings.TrimPrefix(e.Message, sentinel.Error()+": "))
}

func marshalPayload(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(raw), nil
}
