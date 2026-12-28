package zavodmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultMCPSessionListLimit      = 20
	defaultMCPSessionMessagesTail   = 10
	maxNodeKnownProjects            = 50
	maxDialogSummaryRunes           = 300
	maxSubagentDepth                = 3
	sessionBridgeSchedulesPath      = "/sessions/schedules"
	sessionBridgeScheduleChangePath = "/sessions/schedules/change"
	sessionBridgeNodesPath          = "/sessions/nodes"
	sessionBridgeListPath           = "/sessions/list"
	sessionBridgeGetPath            = "/sessions/get"
	sessionBridgeCreatePath         = "/sessions/create"
	sessionBridgeSendPath           = "/sessions/send"
	sessionBridgeCtrlPath           = "/sessions/control"
)

type sessionEnvelope[T any] struct {
	SessionDir string `json:"sessionDir"`
	Args       T      `json:"args"`
}

type scheduleChangeInput struct {
	Action      string             `json:"action" jsonschema:"propose_discussion to offer one-click PR/MR watch with proactive review assessment. create for a timed missing-review check. notify_only for timers and ongoing review watches. run_agent for future work in this session. Also check, edit, pause, resume or cancel."`
	ExpectedSeq int64              `json:"expectedSeq" jsonschema:"Use seq from the latest schedule listing."`
	RuleID      string             `json:"ruleId,omitempty" jsonschema:"Required except for propose_discussion, run_agent, notify_only and create."`
	Spec        *scheduleSpecInput `json:"spec,omitempty" jsonschema:"Required for propose_discussion, run_agent, notify_only, create and edit only."`
}

// MCP permits an omitted deadline. Keep the stored spec stable, including false
// and empty timing fields.
type scheduleSpecInput struct {
	Condition string `json:"condition,omitempty" jsonschema:"Optional for propose_discussion. Overrides the default filter (PR/MR approvals and substantive review comments/questions from humans or review bots; ignores CI status reports and automated noise; failed CI checks/pipelines always pass directly), up to 1000 characters."`
	Reason    string `json:"reason,omitempty" jsonschema:"Optional for propose_discussion (short one-line summary in the user's language of what you will report or assess on new approvals, review comments, or failed CI checks, without editing files before confirmation). For direct tasks omit if this message is one complete task. For confirmations, edits or multiple tasks, quote the relevant instruction and constraints verbatim, maximum 4000 characters."`
	At        string `json:"at,omitempty" jsonschema:"Only for a requested time or deadline. Local YYYY-MM-DDTHH:MM:SS or daily HH:MM:SS. Seconds are optional."`
	Zone      string `json:"zone,omitempty" jsonschema:"IANA time zone. Required with at."`
	Daily     bool   `json:"daily,omitempty"`
	ReviewURL string `json:"reviewUrl,omitempty" jsonschema:"For propose_discussion use discussionTargets. Otherwise exact URL from reviewTargets. create + at + zone checks once for a missing review. notify_only watches for new reviews, optionally with a one-time deadline. Never use daily for PRs."`
}

type listNodesInput struct {
	NodeID          string `json:"nodeId,omitempty" jsonschema:"Optional target node ID or 'local' to filter to a single node."`
	Harness         string `json:"harness,omitempty" jsonschema:"Optional harness name (e.g. codex, agy, pi) to filter harnesses. Implies includeModels=true unless includeModels is explicitly false."`
	IncludeModels   *bool  `json:"includeModels,omitempty" jsonschema:"Include full per-harness model catalogs (default false; defaults to true when harness is specified)."`
	IncludeProjects *bool  `json:"includeProjects,omitempty" jsonschema:"Include known project paths on each online node (default true)."`
	Refresh         bool   `json:"refresh,omitempty" jsonschema:"Re-probe live harness capabilities instead of using cached catalogs (default false)."`
}

type listSessionsInput struct {
	NodeID           string `json:"nodeId,omitempty" jsonschema:"Target node ID or 'local'. Omit to list across the local node and all online peers."`
	Status           string `json:"status,omitempty" jsonschema:"Filter by status: idle, running, stopping, waiting_input, interrupted, or error."`
	IncludeArchived  bool   `json:"includeArchived,omitempty" jsonschema:"Include archived sessions when true (default false)."`
	IncludeSubagents bool   `json:"includeSubagents,omitempty" jsonschema:"Include hidden subagent sessions when true (default false)."`
	IncludePreview   bool   `json:"includePreview,omitempty" jsonschema:"Include last-turn result preview text for each session (default false)."`
	ParentSessionID  string `json:"parentSessionId,omitempty" jsonschema:"Filter to subagent sessions spawned by this parent session ID (implies includeSubagents)."`
	Query            string `json:"query,omitempty" jsonschema:"Search text matching session title, projects, task key, or messages."`
	Limit            int    `json:"limit,omitempty" jsonschema:"Maximum sessions to return (default 20, max 200)."`
}

type getSessionInput struct {
	NodeID             string `json:"nodeId,omitempty" jsonschema:"Target node ID (defaults to local)."`
	SessionID          string `json:"sessionId" jsonschema:"Target session ID."`
	Tail               int    `json:"tail,omitempty" jsonschema:"Return the last N dialogue entries (default 10, max 100). Mutually exclusive with afterSeq."`
	AfterSeq           *int64 `json:"afterSeq,omitempty" jsonschema:"Return dialogue entries strictly after this sequence number for polling (use 0 to read from the beginning). Mutually exclusive with tail."`
	IncludeTools       bool   `json:"includeTools,omitempty" jsonschema:"Include compact redacted tool-call summaries without output payloads (default false)."`
	IncludeToolOutputs bool   `json:"includeToolOutputs,omitempty" jsonschema:"Include bounded tool-call output payloads in dialogue entries (default false; implies includeTools)."`
	Limit              int    `json:"limit,omitempty" jsonschema:"Maximum entries to return when using afterSeq (default 50, max 100)."`
}

type createSessionInput struct {
	NodeID           string              `json:"nodeId,omitempty" jsonschema:"Target node ID (defaults to local)."`
	Kind             string              `json:"kind,omitempty" jsonschema:"Session kind: 'standard' (default, visible in sidebar) or 'subagent' (hidden child session that automatically wakes this parent session on completion)."`
	Harness          string              `json:"harness" jsonschema:"Harness name (e.g. codex, agy, pi). Call zavod_list_nodes to see available harnesses."`
	Title            string              `json:"title,omitempty" jsonschema:"Optional session title."`
	Task             *domain.SessionTask `json:"task,omitempty" jsonschema:"Optional primary task to bind in ZAVOD. Set key (e.g. ENG-42) and source='jira' for a Jira issue or omit source for a manual task. Title and URL are optional. Does not modify Jira."`
	ModelID          string              `json:"modelId,omitempty" jsonschema:"Optional model ID supported by the harness (exact id from zavod_list_nodes, e.g. 'provider/model' for Pi)."`
	ThinkingLevel    string              `json:"thinkingLevel,omitempty" jsonschema:"Optional thinking level supported by the model."`
	ServiceTier      string              `json:"serviceTier,omitempty" jsonschema:"Optional service tier supported by the model."`
	PermissionMode   string              `json:"permissionMode,omitempty" jsonschema:"Optional permission mode supported by the harness. Omit for pi, which runs without permission prompts."`
	ProjectPaths     []string            `json:"projectPaths,omitempty" jsonschema:"Optional absolute directory paths on the target node to attach."`
	InheritProjects  *bool               `json:"inheritProjects,omitempty" jsonschema:"For kind='subagent', inherit the caller session's projects when projectPaths is empty (default true on local node, false on remote nodes)."`
	ParentToolCallID string              `json:"parentToolCallId,omitempty" jsonschema:"Optional parent tool call ID linking a subagent stream card in the parent feed."`
	WorktreeBranch   string              `json:"worktreeBranch,omitempty" jsonschema:"Optional git branch name for creating session worktrees."`
	SyncRepos        bool                `json:"syncRepos,omitempty" jsonschema:"Fetch bases for new worktrees or fast-forward clean primary checkouts before launch. Off by default."`
	Prompt           string              `json:"prompt,omitempty" jsonschema:"Optional initial user prompt sent immediately after session creation."`
}

type sendMessageInput struct {
	NodeID         string `json:"nodeId,omitempty" jsonschema:"Target node ID (defaults to local)."`
	SessionID      string `json:"sessionId" jsonschema:"Target session ID."`
	Text           string `json:"text" jsonschema:"Message text to send."`
	Mode           string `json:"mode,omitempty" jsonschema:"Delivery mode: 'send' (default), 'queue', or 'steer'."`
	ExpectedTurnID string `json:"expectedTurnId,omitempty" jsonschema:"Optional active turn ID guard when mode is 'steer'."`
}

type controlSessionInput struct {
	NodeID         string  `json:"nodeId,omitempty" jsonschema:"Target node ID (defaults to local)."`
	SessionID      string  `json:"sessionId" jsonschema:"Target session ID."`
	Action         string  `json:"action" jsonschema:"Control action: 'stop', 'restart', 'archive', 'unarchive', or 'patch'."`
	Title          *string `json:"title,omitempty" jsonschema:"New session title (only valid with action='patch')."`
	ModelID        *string `json:"modelId,omitempty" jsonschema:"New model ID (only valid with action='patch'; exact id from zavod_list_nodes, applied on the next turn)."`
	ThinkingLevel  *string `json:"thinkingLevel,omitempty" jsonschema:"New thinking level (only valid with action='patch')."`
	ServiceTier    *string `json:"serviceTier,omitempty" jsonschema:"New service tier (only valid with action='patch')."`
	PermissionMode *string `json:"permissionMode,omitempty" jsonschema:"Rejected with forbidden: permissionMode cannot be changed via MCP."`
}

type mcpModelSummary struct {
	ID                 string                     `json:"id"`
	DisplayName        string                     `json:"displayName,omitempty"`
	Provider           string                     `json:"provider,omitempty"`
	ThinkingLevels     []string                   `json:"thinkingLevels,omitempty"`
	ServiceTiers       []domain.ServiceTierOption `json:"serviceTiers,omitempty"`
	DefaultServiceTier string                     `json:"defaultServiceTier,omitempty"`
	IsDefault          bool                       `json:"isDefault,omitempty"`
}

type mcpHarnessSummary struct {
	Harness               string            `json:"harness"`
	Availability          string            `json:"availability,omitempty"`
	SupportsSteer         bool              `json:"supportsSteer,omitempty"`
	SupportsThinking      bool              `json:"supportsThinking,omitempty"`
	DefaultModelID        string            `json:"defaultModelId,omitempty"`
	DefaultThinkingLevel  string            `json:"defaultThinkingLevel,omitempty"`
	DefaultServiceTier    string            `json:"defaultServiceTier,omitempty"`
	DefaultPermissionMode string            `json:"defaultPermissionMode,omitempty"`
	PermissionModes       []string          `json:"permissionModes,omitempty"`
	ModelCount            int               `json:"modelCount"`
	Models                []mcpModelSummary `json:"models,omitempty"`
}

type mcpNodeSummary struct {
	NodeID                   string              `json:"nodeId"`
	Name                     string              `json:"name"`
	DisplayName              string              `json:"displayName,omitempty"`
	Platform                 string              `json:"platform,omitempty"`
	Role                     domain.NodeRole     `json:"role"`
	State                    domain.NodeState    `json:"state"`
	IsLocal                  bool                `json:"isLocal,omitempty"`
	SupportsSessionReadAPI   bool                `json:"supportsSessionReadApi,omitempty"`
	SupportsSubagentSessions bool                `json:"supportsSubagentSessions,omitempty"`
	Harnesses                []mcpHarnessSummary `json:"harnesses"`
	KnownProjects            []string            `json:"knownProjects,omitempty"`
}

type mcpListNodesResponse struct {
	LocalNodeID string           `json:"localNodeId"`
	Nodes       []mcpNodeSummary `json:"nodes"`
}

type mcpResultPreview struct {
	TurnID string                     `json:"turnId,omitempty"`
	Status domain.SessionResultStatus `json:"status"`
	Text   string                     `json:"text"`
}

type mcpProjectRef struct {
	Name string             `json:"name"`
	Path string             `json:"path"`
	Kind domain.ProjectKind `json:"kind,omitempty"`
}

type mcpSessionSummary struct {
	NodeID              string               `json:"nodeId"`
	ID                  string               `json:"id"`
	Title               string               `json:"title"`
	Harness             string               `json:"harness"`
	Kind                domain.SessionKind   `json:"kind,omitempty"`
	ParentSessionID     string               `json:"parentSessionId,omitempty"`
	Status              domain.SessionStatus `json:"status"`
	Archived            bool                 `json:"archived,omitempty"`
	Projects            []string             `json:"projects"`
	PendingDialogsCount int                  `json:"pendingDialogsCount"`
	QueuedCount         int                  `json:"queuedCount"`
	ResultPreview       *mcpResultPreview    `json:"resultPreview,omitempty"`
	UpdatedAt           time.Time            `json:"updatedAt"`
}

type mcpNodeWarning struct {
	NodeID string `json:"nodeId"`
	Error  string `json:"error"`
}

type mcpListSessionsResponse struct {
	Sessions []mcpSessionSummary `json:"sessions"`
	Warnings []mcpNodeWarning    `json:"warnings,omitempty"`
}

type mcpSessionMeta struct {
	ID                     string               `json:"id"`
	Title                  string               `json:"title"`
	Task                   *domain.SessionTask  `json:"task,omitempty"`
	Harness                string               `json:"harness"`
	Kind                   domain.SessionKind   `json:"kind,omitempty"`
	ParentNodeID           string               `json:"parentNodeId,omitempty"`
	ParentSessionID        string               `json:"parentSessionId,omitempty"`
	SubagentDepth          int                  `json:"subagentDepth,omitempty"`
	Status                 domain.SessionStatus `json:"status"`
	ModelID                string               `json:"modelId,omitempty"`
	ThinkingLevel          string               `json:"thinkingLevel,omitempty"`
	ServiceTier            string               `json:"serviceTier,omitempty"`
	PermissionMode         string               `json:"permissionMode,omitempty"`
	WorkspaceDir           string               `json:"workspaceDir,omitempty"`
	QueuePaused            bool                 `json:"queuePaused,omitempty"`
	HasUncertain           bool                 `json:"hasUncertain,omitempty"`
	SandboxRestartRequired bool                 `json:"sandboxRestartRequired,omitempty"`
	ArchivedAt             *time.Time           `json:"archivedAt,omitempty"`
	CreatedAt              time.Time            `json:"createdAt"`
	UpdatedAt              time.Time            `json:"updatedAt"`
}

type mcpPendingDialogSummary struct {
	RequestID string             `json:"requestId"`
	StreamID  string             `json:"streamId,omitempty"`
	Kind      string             `json:"kind"`
	State     domain.DialogState `json:"state"`
	IsSecret  bool               `json:"isSecret,omitempty"`
	Summary   string             `json:"summary,omitempty"`
	CreatedAt time.Time          `json:"createdAt"`
}

type mcpGetSessionResponse struct {
	NodeID         string                        `json:"nodeId"`
	NodeEpoch      string                        `json:"nodeEpoch"`
	Session        mcpSessionMeta                `json:"session"`
	Projects       []mcpProjectRef               `json:"projects"`
	PendingDialogs []mcpPendingDialogSummary     `json:"pendingDialogs"`
	QueuedCount    int                           `json:"queuedCount"`
	Result         *mcpResultPreview             `json:"result,omitempty"`
	LastSeq        int64                         `json:"lastSeq"`
	HasMore        bool                          `json:"hasMore"`
	NextAfterSeq   int64                         `json:"nextAfterSeq"`
	Messages       []domain.SessionDialogueEntry `json:"messages"`
}

type mcpDeliveryResult struct {
	CommandID         string                `json:"commandId"`
	Mode              domain.InputMode      `json:"mode"`
	Accepted          bool                  `json:"accepted"`
	Replayed          bool                  `json:"replayed,omitempty"`
	DeliveryAttemptID string                `json:"deliveryAttemptId,omitempty"`
	DeliveryState     domain.DeliveryState  `json:"deliveryState,omitempty"`
	QueuedMessage     *domain.QueuedMessage `json:"queuedMessage,omitempty"`
	Seq               int64                 `json:"seq,omitempty"`
}

type mcpCreateSessionResponse struct {
	NodeID          string             `json:"nodeId"`
	Session         mcpSessionMeta     `json:"session"`
	Kind            domain.SessionKind `json:"kind,omitempty"`
	StreamID        string             `json:"streamId,omitempty"`
	ParentSessionID string             `json:"parentSessionId,omitempty"`
	InitialTurn     *mcpDeliveryResult `json:"initialTurn,omitempty"`
}

type mcpSendMessageResponse struct {
	NodeID    string `json:"nodeId"`
	SessionID string `json:"sessionId"`
	mcpDeliveryResult
}

type mcpControlSessionResponse struct {
	NodeID    string          `json:"nodeId"`
	SessionID string          `json:"sessionId"`
	Action    string          `json:"action"`
	OK        bool            `json:"ok"`
	Session   *mcpSessionMeta `json:"session,omitempty"`
}

func addSessionTool[T any](
	server *mcp.Server,
	client bridgeClient,
	name, description, path string,
	annotations *mcp.ToolAnnotations,
) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        name,
		Description: description,
		Annotations: annotations,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, args T) (*mcp.CallToolResult, any, error) {
		raw, err := client.callSession(ctx, path, sessionEnvelope[T]{
			SessionDir: client.sessionDir,
			Args:       args,
		})
		if err != nil {
			return nil, nil, err
		}
		return text(string(raw)), nil, nil
	})
}

func registerSessionTools(server *mcp.Server, client bridgeClient, allowWrite bool) {
	readOnly := &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: new(false),
		IdempotentHint:  true,
		OpenWorldHint:   new(false),
	}
	mutating := &mcp.ToolAnnotations{
		ReadOnlyHint:    false,
		DestructiveHint: new(false),
		IdempotentHint:  false,
		OpenWorldHint:   new(false),
	}

	addSessionTool[struct{}](server, client, "zavod_schedules",
		"Read this session's tasks, results, seq and targets. For GitHub review-only rules use confirmed PRs from reviewTargets. For reviewCandidates, ask the user to confirm the matching PR in «Автоматизации» and re-read. Never guess between multiple matches. "+
			"Watches count published reviews by someone other than the PR author on the current commit, up to 100 reviews per PR. Use discussionTargets for approvals, review comments (humans and review bots), and failed CI checks/pipelines on open PRs or MRs linked manually, by branch, by action, or in user messages. "+
			"Use zavod_schedule_change even at seq=0. If disabled, ask the operator to select «Автоматизации» → «Включить автоматизации». Keep results in this session.",
		sessionBridgeSchedulesPath, readOnly)
	addSessionTool[listNodesInput](server, client, "zavod_list_nodes", "List reachable ZAVOD nodes (local and paired peers), online/offline state, available harnesses (with defaults, permission modes, and modelCount), subagent support, and known project paths. Full model lists (with provider, thinking levels, and service tiers) are omitted by default to keep responses compact; pass harness (optionally with nodeId) or includeModels=true to inspect available models.", sessionBridgeNodesPath, readOnly)
	addSessionTool[listSessionsInput](server, client, "zavod_list_sessions", "List ZAVOD sessions across the local node and online peers (or a specific nodeId) with optional status, archived, includeSubagents, parentSessionId, query, includePreview, and limit filters (default limit 20).", sessionBridgeListPath, readOnly)
	addSessionTool[getSessionInput](server, client, "zavod_get_session", "Read a ZAVOD session's metadata, attached projects, redacted pending dialog summaries, queue count, and projected root-stream dialogue messages (default tail 10; use tail or afterSeq for pagination, includeTools for compact tool summaries, and includeToolOutputs to also include tool outputs).", sessionBridgeGetPath, readOnly)
	if !allowWrite {
		return
	}
	addSessionTool[scheduleChangeInput](server, client, "zavod_schedule_change",
		"Read zavod_schedules first. To offer watching approvals, review comments (from humans or review bots), and failed CI checks/pipelines on a linked PR or MR, use action=propose_discussion with spec.reviewUrl from discussionTargets and optionally a short one-line spec.reason in the user's language describing what you will report or assess (report approvals, evaluate findings or failed CI logs, and suggest fixes/replies without editing files until confirmed); spec.condition is optional (approvals and substantive human/bot review comments are selected by default while CI status noise is filtered, and failed CI checks/pipelines always trigger directly). "+
			"This only shows a one-click prompt above the composer. If the target PR or MR is missing from discussionTargets, ask the user to link it in ZAVOD instead of creating a client-native timer or automation. Do not activate, repeat a declined offer or ask separately. Never schedule work or snooze on your own initiative. Use other actions only on explicit user instruction. "+
			"For direct timers and review tasks only, if this message is one complete task, omit spec.reason. The server saves it exactly and keeps chat history. "+
			"After a confirmation or clarification, set spec.reason to the original instruction with all constraints, or ask for it if unclear. "+
			"Use action=run_agent for timed work or a GitHub review with this chat's tools and permissions. Verify continuation=here in the saved rule. "+
			"For review-only tasks use the exact GitHub URL from reviewTargets. 'Remind me at T if the PR lacks review': action=create with spec.reviewUrl, spec.at and spec.zone. Check ONCE at T. Any qualifying review on the current commit, even a pre-existing one, suppresses the notice. "+
			"'Notify me of new reviews': action=notify_only with spec.reviewUrl. Watch until cancelled, ignoring existing reviews. Omit time unless also asked to remind if nothing new arrives by T: add spec.at and spec.zone to that same watch. This fallback fires at most once. "+
			"Use notify_only without a source for a simple reminder. "+
			"Direct tasks snooze this chat after your reply. Of the direct actions only run_agent resumes you. Quote the saved spec.reason verbatim and confirm which mode was saved. "+
			"For a timer use spec.at and spec.zone, optionally spec.daily. Preserve requested seconds. If the complete request cannot fit in 4000 characters, say it was not saved and ask the user to shorten it. "+
			"Check, edit, pause, resume or cancel by ruleId. Missed daily checks run once. No permission changes, acknowledgement or dismissal.",
		sessionBridgeScheduleChangePath, mutating)
	addSessionTool[createSessionInput](server, client, "zavod_create_session", "Create a new ZAVOD session on the local or a paired peer node. Use kind='subagent' (with an initial prompt) for delegated work hidden from the main sidebar. "+subagentInstructions, sessionBridgeCreatePath, mutating)
	addSessionTool[sendMessageInput](server, client, "zavod_send_message", "Send, queue, or steer a text message into a ZAVOD session on the local or a paired peer node. Follow-up messages sent to your own subagent automatically re-arm completion wake delivery.", sessionBridgeSendPath, mutating)
	addSessionTool[controlSessionInput](server, client, "zavod_control_session", "Control a ZAVOD session: stop, restart, archive, unarchive, or patch metadata (title, modelId, thinkingLevel, serviceTier). Changing permissionMode, deleting sessions, and answering dialogs are not permitted via MCP. Archiving/unarchiving is not allowed for subagent sessions.", sessionBridgeCtrlPath, mutating)
}

func isSessionWriteAction(action sessionAction) bool {
	switch action {
	case actionScheduleChange, actionCreateSession, actionSendMessage, actionControlSession:
		return true
	default:
		return false
	}
}

type sessionDeps struct {
	router    SessionRouter
	subagents SubagentCoordinator
	caller    domain.Session
}

func serveSessionEndpoint[Req, Resp any](
	b *Bridge,
	w http.ResponseWriter,
	r *http.Request,
	router SessionRouter,
	subagents SubagentCoordinator,
	action sessionAction,
	revalidateCaller bool,
	target func(Req) sessionTarget,
	fn func(context.Context, sessionDeps, Req) (Resp, error),
) {
	var req sessionEnvelope[Req]
	if err := decodeBridgeBody(w, r, maxSessionRequestBytes, &req); err != nil {
		writeBridgeDecodeError(w, err)
		return
	}
	ctx := r.Context()
	caller, ok := b.validateCaller(ctx, req.SessionDir)
	if !ok {
		http.Error(w, "session unavailable", http.StatusForbidden)
		return
	}
	var tgt sessionTarget
	if target != nil {
		tgt = target(req.Args)
	}
	if err := validateSessionAccess(caller, action, tgt); err != nil {
		writeBridgeError(w, err)
		return
	}
	mode := b.getSessionAccessMode()
	if mode == domain.MCPSessionAccessDisabled {
		writeBridgeError(w, fmt.Errorf("%w: MCP session tools are disabled on this node", domain.ErrForbidden))
		return
	}
	if mode == domain.MCPSessionAccessReadOnly && isSessionWriteAction(action) {
		writeBridgeError(w, fmt.Errorf("%w: MCP session tools are restricted to read-only mode on this node", domain.ErrForbidden))
		return
	}
	resp, err := fn(ctx, sessionDeps{
		router:    router,
		subagents: subagents,
		caller:    caller,
	}, req.Args)
	if err != nil {
		writeBridgeError(w, err)
		return
	}
	if revalidateCaller {
		if _, ok := b.validateCaller(ctx, req.SessionDir); !ok {
			http.Error(w, "session unavailable", http.StatusForbidden)
			return
		}
	}
	writeBridgeJSON(w, resp)
}

func ownSchedules(ctx context.Context, d sessionDeps, c *domain.ScheduleChange) (domain.SessionSchedules, error) {
	svc, ok := d.router.(domain.OwnScheduleService)
	if !ok {
		return domain.SessionSchedules{}, domain.ErrUnsupportedCapability
	}
	// A source on notify_only means a subscription, even with a deadline.
	// A timed presence check arrives as create and stays a timer.
	if c != nil && c.Action == "notify_only" {
		if c.Spec == nil {
			return domain.SessionSchedules{}, domain.ErrBadRequest
		}
		c.Action = "create"
		if c.Spec.ReviewURL != "" {
			c.Action = "watch"
		}
	}
	return svc.OwnSchedules(ctx, d.caller.ID, c)
}

func (b *Bridge) serveSessionRoute(w http.ResponseWriter, r *http.Request) {
	router := b.getRouter()
	if router == nil {
		http.Error(w, "session tools unavailable", http.StatusServiceUnavailable)
		return
	}
	subagents := b.getSubagentCoordinator()

	switch r.URL.Path {
	case sessionBridgeSchedulesPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionSchedules, true, nil, func(ctx context.Context, d sessionDeps, _ struct{}) (domain.SessionSchedules, error) {
			return ownSchedules(ctx, d, nil)
		})
	case sessionBridgeScheduleChangePath:
		serveSessionEndpoint(b, w, r, router, subagents, actionScheduleChange, true, nil, func(ctx context.Context, d sessionDeps, c domain.ScheduleChange) (domain.SessionSchedules, error) {
			return ownSchedules(ctx, d, &c)
		})
	case sessionBridgeNodesPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionListNodes, true, nil, handleListNodes)
	case sessionBridgeListPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionListSessions, true, func(a listSessionsInput) sessionTarget {
			return sessionTarget{NodeID: a.NodeID}
		}, handleListSessions)
	case sessionBridgeGetPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionGetSession, true, func(a getSessionInput) sessionTarget {
			return sessionTarget{NodeID: a.NodeID, SessionID: a.SessionID}
		}, handleGetSession)
	case sessionBridgeCreatePath:
		serveSessionEndpoint(b, w, r, router, subagents, actionCreateSession, false, func(a createSessionInput) sessionTarget {
			return sessionTarget{NodeID: a.NodeID}
		}, handleCreateSession)
	case sessionBridgeSendPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionSendMessage, false, func(a sendMessageInput) sessionTarget {
			return sessionTarget{NodeID: a.NodeID, SessionID: a.SessionID}
		}, handleSendMessage)
	case sessionBridgeCtrlPath:
		serveSessionEndpoint(b, w, r, router, subagents, actionControlSession, false, func(a controlSessionInput) sessionTarget {
			return sessionTarget{NodeID: a.NodeID, SessionID: a.SessionID, ControlAction: a.Action}
		}, handleControlSession)
	default:
		http.NotFound(w, r)
	}
}

func handleListNodes(ctx context.Context, deps sessionDeps, args listNodesInput) (mcpListNodesResponse, error) {
	router := deps.router
	localID, nodes, err := router.ListNodes(ctx, args.Refresh)
	if err != nil {
		return mcpListNodesResponse{}, err
	}
	if trimmedNode := strings.TrimSpace(args.NodeID); trimmedNode != "" {
		targetID := trimmedNode
		if strings.EqualFold(trimmedNode, "local") {
			targetID = localID
		}
		var filtered []domain.NodeInfo
		for _, n := range nodes {
			if n.NodeID == targetID {
				filtered = append(filtered, n)
				break
			}
		}
		if len(filtered) == 0 {
			return mcpListNodesResponse{}, fmt.Errorf("%w: node %q not found", domain.ErrNotFound, trimmedNode)
		}
		nodes = filtered
	}

	harnessFilter := strings.TrimSpace(args.Harness)
	includeModels := harnessFilter != ""
	if args.IncludeModels != nil {
		includeModels = *args.IncludeModels
	}
	includeProjects := args.IncludeProjects == nil || *args.IncludeProjects

	out := make([]mcpNodeSummary, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		out[i] = mcpNodeSummary{
			NodeID:                   n.NodeID,
			Name:                     n.Name,
			DisplayName:              n.DisplayName,
			Platform:                 n.Platform,
			Role:                     n.Role,
			State:                    n.State,
			IsLocal:                  n.NodeID == localID,
			SupportsSessionReadAPI:   n.SupportsSessionReadAPI,
			SupportsSubagentSessions: n.SupportsSubagentSessions,
			Harnesses:                compactHarnesses(n.Capabilities, harnessFilter, includeModels),
		}
		if includeProjects && n.State == domain.NodeStateOnline {
			wg.Add(1)
			go func(idx int, nodeID string) {
				defer wg.Done()
				paths, pErr := router.ListProjectPaths(ctx, nodeID)
				if pErr != nil || len(paths) == 0 {
					return
				}
				if len(paths) > maxNodeKnownProjects {
					paths = paths[:maxNodeKnownProjects]
				}
				out[idx].KnownProjects = paths
			}(i, n.NodeID)
		}
	}
	wg.Wait()

	return mcpListNodesResponse{
		LocalNodeID: localID,
		Nodes:       out,
	}, nil
}

func compactHarnesses(caps []domain.Capabilities, harnessFilter string, includeModels bool) []mcpHarnessSummary {
	out := make([]mcpHarnessSummary, 0, len(caps))
	for _, c := range caps {
		if harnessFilter != "" && !strings.EqualFold(c.Harness, harnessFilter) {
			continue
		}
		var models []mcpModelSummary
		if includeModels {
			models = make([]mcpModelSummary, 0, len(c.Models))
			for _, m := range c.Models {
				models = append(models, mcpModelSummary{
					ID:                 m.ID,
					DisplayName:        m.DisplayName,
					Provider:           m.Provider,
					ThinkingLevels:     slices.Clone(m.ThinkingLevels),
					ServiceTiers:       slices.Clone(m.ServiceTiers),
					DefaultServiceTier: m.DefaultServiceTier,
					IsDefault:          m.IsDefault,
				})
			}
		}
		out = append(out, mcpHarnessSummary{
			Harness:               c.Harness,
			Availability:          c.Availability,
			SupportsSteer:         c.SupportsSteer,
			SupportsThinking:      c.SupportsThinking,
			DefaultModelID:        c.DefaultModelID,
			DefaultThinkingLevel:  c.DefaultThinkingLevel,
			DefaultServiceTier:    c.DefaultServiceTier,
			DefaultPermissionMode: c.DefaultPermissionMode,
			PermissionModes:       slices.Clone(c.PermissionModes),
			ModelCount:            len(c.Models),
			Models:                models,
		})
	}
	return out
}

func handleListSessions(ctx context.Context, deps sessionDeps, args listSessionsInput) (mcpListSessionsResponse, error) {
	router := deps.router
	limit := args.Limit
	if limit == 0 {
		limit = defaultMCPSessionListLimit
	}
	filter, err := domain.SessionListFilter{
		Status:           args.Status,
		IncludeArchived:  args.IncludeArchived,
		IncludeSubagents: args.IncludeSubagents,
		ParentSessionID:  args.ParentSessionID,
		Query:            args.Query,
		Limit:            limit,
	}.NormalizeAndValidate()
	if err != nil {
		return mcpListSessionsResponse{}, err
	}

	if trimmedNode := strings.TrimSpace(args.NodeID); trimmedNode != "" {
		items, err := router.ListSessions(ctx, trimmedNode, filter)
		if err != nil {
			return mcpListSessionsResponse{}, err
		}
		return mcpListSessionsResponse{
			Sessions: compactSessionSummaries(items, args.IncludePreview),
		}, nil
	}

	localID, nodes, err := router.ListKnownNodes(ctx)
	if err != nil {
		return mcpListSessionsResponse{}, err
	}

	type nodeResult struct {
		nodeID string
		items  []domain.SessionSummary
		err    error
	}
	var targets []string
	var warnings []mcpNodeWarning
	for _, n := range nodes {
		if n.State != domain.NodeStateOnline {
			continue
		}
		if n.NodeID != localID && !n.SupportsSessionReadAPI {
			warnings = append(warnings, mcpNodeWarning{
				NodeID: n.NodeID,
				Error:  "peer does not support session read API",
			})
			continue
		}
		targets = append(targets, n.NodeID)
	}

	results := make([]nodeResult, len(targets))
	var wg sync.WaitGroup
	for i, nodeID := range targets {
		wg.Add(1)
		go func(idx int, id string) {
			defer wg.Done()
			items, lErr := router.ListSessions(ctx, id, filter)
			results[idx] = nodeResult{nodeID: id, items: items, err: lErr}
		}(i, nodeID)
	}
	wg.Wait()

	merged := make([]domain.SessionSummary, 0)
	for _, res := range results {
		if res.err != nil {
			if res.nodeID == localID {
				return mcpListSessionsResponse{}, res.err
			}
			warnings = append(warnings, mcpNodeWarning{
				NodeID: res.nodeID,
				Error:  res.err.Error(),
			})
			continue
		}
		merged = append(merged, res.items...)
	}

	sort.Slice(merged, func(i, j int) bool {
		if !merged[i].UpdatedAt.Equal(merged[j].UpdatedAt) {
			return merged[i].UpdatedAt.After(merged[j].UpdatedAt)
		}
		if merged[i].ID != merged[j].ID {
			return merged[i].ID < merged[j].ID
		}
		return merged[i].NodeID < merged[j].NodeID
	})
	if len(merged) > filter.Limit {
		merged = merged[:filter.Limit]
	}

	return mcpListSessionsResponse{
		Sessions: compactSessionSummaries(merged, args.IncludePreview),
		Warnings: warnings,
	}, nil
}

func compactSessionSummaries(items []domain.SessionSummary, includePreview bool) []mcpSessionSummary {
	out := make([]mcpSessionSummary, 0, len(items))
	for _, s := range items {
		projects := slices.Clone(s.ProjectNames)
		if len(projects) == 0 && s.FirstProjectName != nil && *s.FirstProjectName != "" {
			projects = []string{*s.FirstProjectName}
		}
		if projects == nil {
			projects = []string{}
		}
		var preview *mcpResultPreview
		if includePreview {
			preview = toMCPResultPreview(s.Result)
		}
		out = append(out, mcpSessionSummary{
			NodeID:              s.NodeID,
			ID:                  s.ID,
			Title:               s.Title,
			Harness:             s.Harness,
			Kind:                s.Kind,
			ParentSessionID:     s.ParentSessionID,
			Status:              s.Status,
			Archived:            s.ArchivedAt != nil,
			Projects:            projects,
			PendingDialogsCount: s.PendingDialogsCount,
			QueuedCount:         s.QueuedCount,
			ResultPreview:       preview,
			UpdatedAt:           s.UpdatedAt,
		})
	}
	return out
}

func handleGetSession(ctx context.Context, deps sessionDeps, args getSessionInput) (mcpGetSessionResponse, error) {
	router := deps.router
	sessionID := strings.TrimSpace(args.SessionID)
	tail := args.Tail
	if args.AfterSeq == nil && tail == 0 && args.Limit == 0 {
		tail = defaultMCPSessionMessagesTail
	}
	includeTools := args.IncludeTools || args.IncludeToolOutputs
	opts, err := domain.ReadSessionMessagesOpts{
		AfterSeq:     args.AfterSeq,
		Tail:         tail,
		IncludeTools: includeTools,
		Limit:        args.Limit,
	}.NormalizeAndValidate()
	if err != nil {
		return mcpGetSessionResponse{}, err
	}

	detail, err := router.GetSessionDetail(ctx, args.NodeID, sessionID)
	if err != nil {
		return mcpGetSessionResponse{}, err
	}
	page, err := router.ReadSessionMessages(ctx, args.NodeID, sessionID, opts)
	if err != nil {
		return mcpGetSessionResponse{}, err
	}

	messages := compactDialogueMessages(page.Messages, args.IncludeToolOutputs)
	var result *mcpResultPreview
	if len(messages) == 0 {
		result = toMCPResultPreview(detail.Result)
	}

	return mcpGetSessionResponse{
		NodeID:         detail.NodeID,
		NodeEpoch:      page.NodeEpoch,
		Session:        toMCPSessionMeta(detail.Session),
		Projects:       toMCPProjects(detail.Projects),
		PendingDialogs: summarizePendingDialogs(detail.PendingDialogs),
		QueuedCount:    detail.QueuedCount,
		Result:         result,
		LastSeq:        page.LastSeq,
		HasMore:        page.HasMore,
		NextAfterSeq:   page.NextAfterSeq,
		Messages:       messages,
	}, nil
}

func compactDialogueMessages(messages []domain.SessionDialogueEntry, includeToolOutputs bool) []domain.SessionDialogueEntry {
	if len(messages) == 0 {
		return []domain.SessionDialogueEntry{}
	}
	if includeToolOutputs {
		return messages
	}
	out := make([]domain.SessionDialogueEntry, len(messages))
	for i, m := range messages {
		if m.ToolCall != nil && (m.ToolCall.Output != "" || m.ToolCall.OutputTruncated) {
			tc := *m.ToolCall
			tc.Output = ""
			tc.OutputTruncated = false
			m.ToolCall = &tc
		}
		out[i] = m
	}
	return out
}

func toMCPProjects(items []domain.ProjectRef) []mcpProjectRef {
	out := make([]mcpProjectRef, 0, len(items))
	for _, p := range items {
		out = append(out, mcpProjectRef{
			Name: p.Name,
			Path: p.CanonicalPath,
			Kind: p.Kind,
		})
	}
	return out
}

func toMCPResultPreview(r *domain.SessionResultPreview) *mcpResultPreview {
	if r == nil {
		return nil
	}
	return &mcpResultPreview{
		TurnID: r.TurnID,
		Status: r.Status,
		Text:   r.Text,
	}
}

func summarizePendingDialogs(dialogs []domain.Dialog) []mcpPendingDialogSummary {
	out := make([]mcpPendingDialogSummary, 0, len(dialogs))
	for _, d := range dialogs {
		isSecret := domain.HasSecretMarkerJSON(d.PayloadJSON) ||
			domain.HasSecretMarkerJSON(d.SchemaJSON) ||
			domain.HasSecretMarkerJSON(d.AnswerJSON)
		summary := ""
		if !isSecret {
			summary = extractNonSecretDialogSummary(d.Kind, d.PayloadJSON)
		}
		out = append(out, mcpPendingDialogSummary{
			RequestID: d.RequestID,
			StreamID:  d.StreamID,
			Kind:      d.Kind,
			State:     d.State,
			IsSecret:  isSecret,
			Summary:   summary,
			CreatedAt: d.CreatedAt,
		})
	}
	return out
}

func extractNonSecretDialogSummary(kind string, raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return ""
	}
	for _, key := range []string{"title", "message", "description", "toolName", "command"} {
		if s, ok := obj[key].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return truncateRunes(trimmed, maxDialogSummaryRunes)
			}
		}
	}
	if kind == "user_input" {
		questions, _ := obj["questions"].([]any)
		return summarizeQuestions(questions)
	}
	return ""
}

// Only project visible prompts and labels. Keep question IDs and other tool
// metadata out of the cross-session summary.
func summarizeQuestions(questions []any) string {
	var lines []string
	for _, raw := range questions {
		q, _ := raw.(map[string]any)
		prompt, _ := q["question"].(string)
		if strings.TrimSpace(prompt) == "" {
			continue
		}
		if domain.HasSecretMarkerJSON([]byte(prompt)) {
			return ""
		}
		lines = append(lines, strings.TrimSpace(prompt))
		options, _ := q["options"].([]any)
		for _, option := range options {
			label, _ := option.(string)
			if obj, ok := option.(map[string]any); ok {
				label, _ = obj["label"].(string)
			}
			if domain.HasSecretMarkerJSON([]byte(label)) {
				return ""
			}
			if label = strings.TrimSpace(label); label != "" {
				lines = append(lines, "- "+label)
			}
		}
	}
	return truncateRunes(strings.Join(lines, "\n"), maxDialogSummaryRunes)
}

func truncateRunes(s string, maxRunes int) string {
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// Pi runs without permission prompts. Allow this delegation only for a verified
// Pi subagent, never for arbitrary harnesses with missing capability data.
func allowsPiSubagent(source domain.Capabilities, mode string, target domain.Capabilities) bool {
	if target.Harness != "pi" || target.Availability != domain.HarnessReady ||
		len(target.PermissionModes) != 0 || target.DefaultPermissionMode != "" {
		return false
	}
	if (source.Harness != "agy" && source.Harness != "codex") || source.Availability != domain.HarnessReady {
		return false
	}
	// A catalog default does not establish the mode of an existing session.
	mode = strings.TrimSpace(mode)
	if mode == "" || !slices.Contains(source.PermissionModes, mode) {
		return false
	}
	switch source.PermissionModeKinds[mode] {
	case domain.PermissionModeKindAutomatic, domain.PermissionModeKindZavodAutoApprove, domain.PermissionModeKindUnrestricted:
		return true
	}
	return false
}

func handleCreateSession(ctx context.Context, deps sessionDeps, args createSessionInput) (mcpCreateSessionResponse, error) {
	router := deps.router
	harness := strings.TrimSpace(args.Harness)
	if harness == "" {
		return mcpCreateSessionResponse{}, fmt.Errorf("%w: harness is required", domain.ErrBadRequest)
	}
	rawKind := strings.TrimSpace(strings.ToLower(args.Kind))
	isSubagent := false
	switch rawKind {
	case "", "standard":
	case "subagent":
		isSubagent = true
	default:
		return mcpCreateSessionResponse{}, fmt.Errorf("%w: unsupported session kind %q", domain.ErrBadRequest, args.Kind)
	}

	if deps.caller.SubagentDepth >= maxSubagentDepth {
		return mcpCreateSessionResponse{}, fmt.Errorf("%w: maximum subagent nesting depth (%d) exceeded", domain.ErrBadRequest, maxSubagentDepth)
	}
	if !isSubagent && (deps.caller.Kind == domain.SessionKindSubagent || deps.caller.SubagentDepth > 0) {
		return mcpCreateSessionResponse{}, fmt.Errorf("%w: subagent sessions may only create kind='subagent' sessions", domain.ErrForbidden)
	}

	targetNodeID, isLocal, err := router.ResolveNodeID(ctx, args.NodeID)
	if err != nil {
		return mcpCreateSessionResponse{}, err
	}

	localID, nodes, listErr := router.ListNodes(ctx, false)
	if listErr != nil {
		return mcpCreateSessionResponse{}, listErr
	}

	title := strings.TrimSpace(args.Title)
	projectPaths := slices.Clone(args.ProjectPaths)
	if isSubagent {
		if deps.subagents == nil {
			return mcpCreateSessionResponse{}, fmt.Errorf("%w: subagent sessions are not available", domain.ErrUnsupportedCapability)
		}
		if !isLocal {
			supported := false
			found := false
			for _, n := range nodes {
				if n.NodeID == targetNodeID {
					found = true
					supported = n.SupportsSubagentSessions
					break
				}
			}
			if found && !supported {
				return mcpCreateSessionResponse{}, fmt.Errorf("%w: target node %q does not support subagent sessions", domain.ErrUnsupportedCapability, targetNodeID)
			}
			if args.InheritProjects != nil && *args.InheritProjects && len(projectPaths) == 0 {
				return mcpCreateSessionResponse{}, fmt.Errorf("%w: inheritProjects cannot be true for a remote node without explicit projectPaths", domain.ErrBadRequest)
			}
		}
	}

	callerCaps, _ := findHarnessCapabilities(nodes, localID, deps.caller.Harness)
	targetCaps, targetFound := findHarnessCapabilities(nodes, targetNodeID, harness)
	if !targetFound {
		return mcpCreateSessionResponse{}, fmt.Errorf("%w: harness %q is not available on target node %q", domain.ErrBadRequest, harness, targetNodeID)
	}
	requestedMode := strings.TrimSpace(args.PermissionMode)
	sameLocalDefault := isLocal &&
		strings.EqualFold(harness, deps.caller.Harness) &&
		requestedMode == "" &&
		strings.TrimSpace(deps.caller.PermissionMode) == ""
	if !sameLocalDefault {
		if requestedMode == "" && len(targetCaps.PermissionModes) > 0 {
			if strings.TrimSpace(targetCaps.DefaultPermissionMode) == "" ||
				domain.PermissionModeExceeds("", targetCaps, deps.caller.PermissionMode, callerCaps) {
				callerEffectiveMode := strings.TrimSpace(deps.caller.PermissionMode)
				if callerEffectiveMode == "" {
					callerEffectiveMode = strings.TrimSpace(callerCaps.DefaultPermissionMode)
				}
				requestedMode = domain.ResolveHandoffPermissionMode("", callerEffectiveMode, callerCaps, targetCaps)
			}
		}
		if requestedMode != "" && !slices.Contains(targetCaps.PermissionModes, requestedMode) {
			return mcpCreateSessionResponse{}, fmt.Errorf("%w: unsupported permissionMode %q for harness %q", domain.ErrBadRequest, requestedMode, harness)
		}
		piDelegation := isSubagent && allowsPiSubagent(callerCaps, deps.caller.PermissionMode, targetCaps)
		if !piDelegation && domain.PermissionModeExceeds(requestedMode, targetCaps, deps.caller.PermissionMode, callerCaps) {
			return mcpCreateSessionResponse{}, fmt.Errorf("%w: permissionMode %q exceeds caller session permission level", domain.ErrForbidden, requestedMode)
		}
	}

	cmd := domain.CreateSessionCmd{
		CommandID:      uuid.NewString(),
		Title:          title,
		TitleManual:    title != "",
		Task:           args.Task,
		Harness:        harness,
		ModelID:        strings.TrimSpace(args.ModelID),
		ThinkingLevel:  strings.TrimSpace(args.ThinkingLevel),
		ServiceTier:    strings.TrimSpace(args.ServiceTier),
		PermissionMode: requestedMode,
		ProjectPaths:   projectPaths,
		WorktreeBranch: strings.TrimSpace(args.WorktreeBranch),
		SessionGitOptions: domain.SessionGitOptions{
			SyncRepos: args.SyncRepos,
		},
	}

	if isSubagent {
		if isLocal && len(projectPaths) == 0 && (args.InheritProjects == nil || *args.InheritProjects) {
			detail, detailErr := router.GetSessionDetail(ctx, localID, deps.caller.ID)
			if detailErr != nil {
				return mcpCreateSessionResponse{}, detailErr
			}
			for _, p := range detail.Projects {
				if trimmed := strings.TrimSpace(p.CanonicalPath); trimmed != "" {
					projectPaths = append(projectPaths, trimmed)
				}
			}
		}
		if title == "" {
			title = harness + " subagent"
		}
		cmd.Title = title
		cmd.TitleManual = true
		cmd.Kind = domain.SessionKindSubagent
		cmd.ParentNodeID = localID
		cmd.ParentSessionID = deps.caller.ID
		cmd.SubagentDepth = deps.caller.SubagentDepth + 1
		cmd.ProjectPaths = projectPaths
	}

	created, err := router.CreateSession(ctx, targetNodeID, cmd)
	if err != nil {
		return mcpCreateSessionResponse{}, err
	}

	resp := mcpCreateSessionResponse{
		NodeID:  targetNodeID,
		Session: toMCPSessionMeta(created.Session),
		Kind:    created.Session.Kind,
	}

	hasPrompt := strings.TrimSpace(args.Prompt) != ""
	var streamID string
	if isSubagent {
		streamID, err = deps.subagents.RegisterExternalSubagent(ctx, domain.ExternalSubagentSpec{
			ParentSessionID:  deps.caller.ID,
			TargetNodeID:     targetNodeID,
			TargetSessionID:  created.Session.ID,
			Title:            created.Session.Title,
			Harness:          created.Session.Harness,
			ModelID:          created.Session.ModelID,
			ThinkingLevel:    created.Session.ThinkingLevel,
			ParentToolCallID: args.ParentToolCallID,
			HasInitialPrompt: hasPrompt,
		})
		if err != nil {
			return mcpCreateSessionResponse{}, fmt.Errorf("created session %s, failed to register parent subagent stream: %w", created.Session.ID, err)
		}
		resp.StreamID = streamID
		resp.Kind = domain.SessionKindSubagent
		resp.ParentSessionID = deps.caller.ID
	}

	if hasPrompt {
		turnRes, sendErr := router.SubmitInput(ctx, targetNodeID, domain.SubmitInputCmd{
			CommandID: uuid.NewString(),
			SessionID: created.Session.ID,
			Mode:      domain.InputModeSend,
			Text:      args.Prompt,
		})
		if sendErr != nil {
			if isSubagent && streamID != "" {
				_ = deps.subagents.MarkSubagentLaunchFailed(ctx, deps.caller.ID, streamID)
			}
			return mcpCreateSessionResponse{}, fmt.Errorf("created session %s, failed to send initial prompt: %w", created.Session.ID, sendErr)
		}
		if isSubagent && streamID != "" && turnRes.DeliveryState == domain.DeliveryStateNotSent {
			_ = deps.subagents.MarkSubagentLaunchFailed(ctx, deps.caller.ID, streamID)
		}
		dr := toMCPDeliveryResult(turnRes)
		resp.InitialTurn = &dr
	}
	return resp, nil
}

func handleSendMessage(ctx context.Context, deps sessionDeps, args sendMessageInput) (mcpSendMessageResponse, error) {
	router := deps.router
	sessionID := strings.TrimSpace(args.SessionID)
	if sessionID == "" {
		return mcpSendMessageResponse{}, fmt.Errorf("%w: sessionId is required", domain.ErrBadRequest)
	}
	if strings.TrimSpace(args.Text) == "" {
		return mcpSendMessageResponse{}, fmt.Errorf("%w: text is required", domain.ErrBadRequest)
	}
	mode := strings.TrimSpace(strings.ToLower(args.Mode))
	if mode == "" {
		mode = string(domain.InputModeSend)
	}
	switch domain.InputMode(mode) {
	case domain.InputModeSend, domain.InputModeQueue, domain.InputModeSteer:
	default:
		return mcpSendMessageResponse{}, fmt.Errorf("%w: unsupported mode %q", domain.ErrBadRequest, args.Mode)
	}
	expectedTurnID := strings.TrimSpace(args.ExpectedTurnID)
	if expectedTurnID != "" && domain.InputMode(mode) != domain.InputModeSteer {
		return mcpSendMessageResponse{}, fmt.Errorf("%w: expectedTurnId is only valid when mode is 'steer'", domain.ErrBadRequest)
	}

	targetNodeID, _, err := router.ResolveNodeID(ctx, args.NodeID)
	if err != nil {
		return mcpSendMessageResponse{}, err
	}

	var res domain.SubmitInputResult
	if domain.InputMode(mode) == domain.InputModeSteer && expectedTurnID != "" {
		textVal := args.Text
		res, err = router.SteerSession(ctx, targetNodeID, domain.SteerSessionCmd{
			CommandID:      uuid.NewString(),
			SessionID:      sessionID,
			ExpectedTurnID: expectedTurnID,
			Text:           &textVal,
		})
	} else {
		res, err = router.SubmitInput(ctx, targetNodeID, domain.SubmitInputCmd{
			CommandID: uuid.NewString(),
			SessionID: sessionID,
			Mode:      domain.InputMode(mode),
			Text:      args.Text,
		})
	}
	if err != nil {
		return mcpSendMessageResponse{}, err
	}

	if deps.subagents != nil && res.DeliveryState != domain.DeliveryStateNotSent {
		_, _ = deps.subagents.RewatchSubagent(ctx, deps.caller.ID, targetNodeID, sessionID)
	}

	return mcpSendMessageResponse{
		NodeID:            targetNodeID,
		SessionID:         sessionID,
		mcpDeliveryResult: toMCPDeliveryResult(res),
	}, nil
}

func handleControlSession(ctx context.Context, deps sessionDeps, args controlSessionInput) (mcpControlSessionResponse, error) {
	router := deps.router
	sessionID := strings.TrimSpace(args.SessionID)
	action := strings.TrimSpace(strings.ToLower(args.Action))
	hasPatchFields := args.Title != nil ||
		args.ModelID != nil ||
		args.ThinkingLevel != nil ||
		args.ServiceTier != nil ||
		args.PermissionMode != nil

	if action != "patch" && hasPatchFields {
		return mcpControlSessionResponse{}, fmt.Errorf("%w: metadata patch fields are only valid when action is 'patch'", domain.ErrBadRequest)
	}
	if action == "patch" && !hasPatchFields {
		return mcpControlSessionResponse{}, fmt.Errorf("%w: at least one metadata field is required when action is 'patch'", domain.ErrBadRequest)
	}
	if action == "patch" && args.PermissionMode != nil {
		return mcpControlSessionResponse{}, fmt.Errorf("%w: changing permissionMode is not permitted via MCP", domain.ErrForbidden)
	}

	targetNodeID, _, err := router.ResolveNodeID(ctx, args.NodeID)
	if err != nil {
		return mcpControlSessionResponse{}, err
	}

	switch action {
	case "stop":
		if err := router.StopSession(ctx, targetNodeID, sessionID); err != nil {
			return mcpControlSessionResponse{}, err
		}
		return mcpControlSessionResponse{
			NodeID:    targetNodeID,
			SessionID: sessionID,
			Action:    action,
			OK:        true,
		}, nil

	case "restart":
		if err := router.RestartSession(ctx, targetNodeID, sessionID); err != nil {
			return mcpControlSessionResponse{}, err
		}
		return mcpControlSessionResponse{
			NodeID:    targetNodeID,
			SessionID: sessionID,
			Action:    action,
			OK:        true,
		}, nil

	case "archive", "unarchive":
		cmd, err := buildSafeArchivePatch(ctx, router, targetNodeID, sessionID, action == "archive")
		if err != nil {
			return mcpControlSessionResponse{}, err
		}
		sess, err := router.PatchSession(ctx, targetNodeID, cmd)
		if err != nil {
			return mcpControlSessionResponse{}, err
		}
		meta := toMCPSessionMeta(sess)
		return mcpControlSessionResponse{
			NodeID:    targetNodeID,
			SessionID: sessionID,
			Action:    action,
			OK:        true,
			Session:   &meta,
		}, nil

	case "patch":
		sess, err := router.PatchSession(ctx, targetNodeID, domain.PatchSessionCmd{
			SessionID:     sessionID,
			Title:         args.Title,
			ModelID:       args.ModelID,
			ThinkingLevel: args.ThinkingLevel,
			ServiceTier:   args.ServiceTier,
		})
		if err != nil {
			return mcpControlSessionResponse{}, err
		}
		meta := toMCPSessionMeta(sess)
		return mcpControlSessionResponse{
			NodeID:    targetNodeID,
			SessionID: sessionID,
			Action:    action,
			OK:        true,
			Session:   &meta,
		}, nil

	default:
		return mcpControlSessionResponse{}, fmt.Errorf("%w: unsupported control action %q", domain.ErrBadRequest, args.Action)
	}
}

// buildSafeArchivePatch prefers guardedArchive using the current Archive.Revision so
// concurrent activity or unconfirmed warnings fail with ErrConflict. On older peers
// lacking session detail reads, it falls back to legacy Archived, which still enforces
// the owning node's archive block and confirmation rules.
func buildSafeArchivePatch(
	ctx context.Context,
	router SessionRouter,
	nodeID, sessionID string,
	hide bool,
) (domain.PatchSessionCmd, error) {
	detail, err := router.GetSessionDetail(ctx, nodeID, sessionID)
	if err == nil && detail.Archive != nil && detail.Archive.Revision >= 1 {
		act := domain.GuardedArchiveActionRestore
		if hide {
			act = domain.GuardedArchiveActionHide
		}
		return domain.PatchSessionCmd{
			SessionID: sessionID,
			GuardedArchive: &domain.GuardedArchiveCmd{
				Action:           act,
				ExpectedRevision: detail.Archive.Revision,
				Confirm:          false,
			},
		}, nil
	}
	if err != nil && !errors.Is(err, domain.ErrUnsupportedCapability) {
		return domain.PatchSessionCmd{}, err
	}
	return domain.PatchSessionCmd{
		SessionID: sessionID,
		Archived:  &hide,
	}, nil
}

func findHarnessCapabilities(nodes []domain.NodeInfo, nodeID, harness string) (domain.Capabilities, bool) {
	for _, n := range nodes {
		if n.NodeID != nodeID {
			continue
		}
		for _, c := range n.Capabilities {
			if strings.EqualFold(c.Harness, harness) {
				return c, true
			}
		}
	}
	return domain.Capabilities{Harness: harness}, false
}

func toMCPSessionMeta(s domain.Session) mcpSessionMeta {
	return mcpSessionMeta{
		ID:                     s.ID,
		Title:                  s.Title,
		Task:                   s.Task,
		Harness:                s.Harness,
		Kind:                   s.Kind,
		ParentNodeID:           s.ParentNodeID,
		ParentSessionID:        s.ParentSessionID,
		SubagentDepth:          s.SubagentDepth,
		Status:                 s.Status,
		ModelID:                s.ModelID,
		ThinkingLevel:          s.ThinkingLevel,
		ServiceTier:            s.ServiceTier,
		PermissionMode:         s.PermissionMode,
		WorkspaceDir:           s.WorkspaceDir,
		QueuePaused:            s.QueuePaused,
		HasUncertain:           s.HasUncertain,
		SandboxRestartRequired: s.SandboxRestartRequired,
		ArchivedAt:             s.ArchivedAt,
		CreatedAt:              s.CreatedAt,
		UpdatedAt:              s.UpdatedAt,
	}
}

func toMCPDeliveryResult(r domain.SubmitInputResult) mcpDeliveryResult {
	return mcpDeliveryResult{
		CommandID:         r.CommandID,
		Mode:              r.Mode,
		Accepted:          r.Accepted,
		Replayed:          r.Replayed,
		DeliveryAttemptID: r.DeliveryAttemptID,
		DeliveryState:     r.DeliveryState,
		QueuedMessage:     r.QueuedMessage,
		Seq:               r.Seq,
	}
}
