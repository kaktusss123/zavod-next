package codex

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

// JSON-RPC wire models for Codex app-server, including async questions from 0.177.3.

type clientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

type initializeCapabilities struct {
	ExperimentalAPI    bool `json:"experimentalApi"`
	RequestAttestation bool `json:"requestAttestation"`
}

type initializeParams struct {
	ClientInfo   clientInfo             `json:"clientInfo"`
	Capabilities initializeCapabilities `json:"capabilities"`
}

type initializeResponse struct {
	UserAgent      string `json:"userAgent"`
	CodexHome      string `json:"codexHome"`
	PlatformFamily string `json:"platformFamily"`
	PlatformOS     string `json:"platformOs"`
}

type threadStartParams struct {
	Config            map[string]any `json:"config,omitempty"`
	Model             string         `json:"model,omitempty"`
	ServiceTier       string         `json:"serviceTier,omitempty"`
	Cwd               string         `json:"cwd,omitempty"`
	ApprovalPolicy    string         `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer string         `json:"approvalsReviewer,omitempty"`
	Sandbox           string         `json:"sandbox,omitempty"`
}

type threadResumeParams struct {
	Config            map[string]any `json:"config,omitempty"`
	ThreadID          string         `json:"threadId"`
	Model             string         `json:"model,omitempty"`
	ServiceTier       string         `json:"serviceTier,omitempty"`
	Cwd               string         `json:"cwd,omitempty"`
	ApprovalPolicy    string         `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer string         `json:"approvalsReviewer,omitempty"`
	Sandbox           string         `json:"sandbox,omitempty"`
	ExcludeTurns      bool           `json:"excludeTurns,omitempty"`
}

type threadWire struct {
	ID              string  `json:"id"`
	ParentThreadID  *string `json:"parentThreadId,omitempty"`
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoningEffort,omitempty"`
	Effort          *string `json:"effort,omitempty"`
	AgentNickname   *string `json:"agentNickname,omitempty"`
	AgentRole       *string `json:"agentRole,omitempty"`
	Name            *string `json:"name,omitempty"`
	Preview         string  `json:"preview,omitempty"`
}

type threadOpenResponse struct {
	Thread threadWire `json:"thread"`
	Model  string     `json:"model,omitempty"`
}

type userInput struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	TextElements []any  `json:"text_elements,omitempty"`
	URL          string `json:"url,omitempty"`
}

type sandboxPolicy struct {
	Type            string   `json:"type"`
	WritableRoots   []string `json:"writableRoots,omitempty"`
	NetworkAccess   bool     `json:"networkAccess,omitempty"`
	ExcludeTmpdir   bool     `json:"excludeTmpdirEnvVar,omitempty"`
	ExcludeSlashTmp bool     `json:"excludeSlashTmp,omitempty"`
}

type additionalContextEntry struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type turnStartParams struct {
	ThreadID            string         `json:"threadId"`
	ClientUserMessageID string         `json:"clientUserMessageId,omitempty"`
	Input               []userInput    `json:"input"`
	Cwd                 string         `json:"cwd,omitempty"`
	ApprovalPolicy      string         `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer   string         `json:"approvalsReviewer,omitempty"`
	SandboxPolicy       *sandboxPolicy `json:"sandboxPolicy,omitempty"`
	Model               string         `json:"model,omitempty"`
	Effort              string         `json:"effort,omitempty"`
	ServiceTier         string         `json:"serviceTier,omitempty"`

	// Use application context to preserve the user's configured developer instructions.
	AdditionalContext map[string]additionalContextEntry `json:"additionalContext,omitempty"`
}

func newTurnStartParams(spec domain.LaunchSpec, items []userInput, threadID, messageID, model string) turnStartParams {
	cwd := effectiveCodexCwd(spec)
	approvalPolicy, _, approvalsReviewer, policy := resolveApprovalAndSandbox(spec.PermissionMode, cwd, spec.WorkspaceDir, spec.Projects)
	return turnStartParams{
		ThreadID:            threadID,
		ClientUserMessageID: messageID,
		Input:               items,
		Cwd:                 cwd,
		ApprovalPolicy:      approvalPolicy,
		ApprovalsReviewer:   approvalsReviewer,
		SandboxPolicy:       policy,
		Model:               model,
		Effort:              spec.ThinkingLevel,
		ServiceTier:         spec.ServiceTier,
		AdditionalContext: map[string]additionalContextEntry{
			"zavod": {
				Kind: "application",
				Value: "Ask all user questions, including scope clarifications and decisions, through the ZAVOD question form. " +
					"Prefer request_user_input (in code mode call tools.message_user__request_user_input via functions.exec). " +
					"If unavailable or the question needs free text or more options, use request_user_input_async. " +
					"Never put questions or choices in chat or repeat a pending question. Keep the turn open until the user answers any required question. " +
					"Never create Codex automations or emit genui automation widgets inside ZAVOD; use ZAVOD schedules (zavod_schedules / zavod_schedule_change) when available, and if a PR or MR is missing from discussionTargets, ask the user to link it in ZAVOD instead of creating an external automation.",
			},
		},
	}
}

type turnWire struct {
	ID     string         `json:"id"`
	Status string         `json:"status"`
	Error  *turnErrorWire `json:"error,omitempty"`
}

type turnErrorWire struct {
	Message           string          `json:"message"`
	CodexErrorInfo    json.RawMessage `json:"codexErrorInfo,omitempty"`
	AdditionalDetails *string         `json:"additionalDetails,omitempty"`
}

type turnStartResponse struct {
	Turn turnWire `json:"turn"`
}

type turnSteerParams struct {
	ThreadID            string      `json:"threadId"`
	ClientUserMessageID string      `json:"clientUserMessageId,omitempty"`
	Input               []userInput `json:"input"`
	ExpectedTurnID      string      `json:"expectedTurnId"`
}

type turnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

// Notification payloads.

type threadStartedNotification struct {
	Thread threadWire `json:"thread"`
}

type threadStatusWire struct {
	Type string `json:"type"`
}

type threadStatusChangedNotification struct {
	ThreadID string           `json:"threadId"`
	Status   threadStatusWire `json:"status"`
}

type threadClosedNotification struct {
	ThreadID string `json:"threadId"`
}

type turnNotification struct {
	ThreadID string   `json:"threadId"`
	Turn     turnWire `json:"turn"`
}

type itemNotification struct {
	ThreadID string          `json:"threadId"`
	TurnID   string          `json:"turnId"`
	Item     json.RawMessage `json:"item"`
}

type deltaNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Delta    string `json:"delta"`
}

type tokenUsageBreakdown struct {
	InputTokens           *int64 `json:"inputTokens,omitempty"`
	CachedInputTokens     *int64 `json:"cachedInputTokens,omitempty"`
	CacheWriteInputTokens *int64 `json:"cacheWriteInputTokens,omitempty"`
	OutputTokens          *int64 `json:"outputTokens,omitempty"`
	TotalTokens           *int64 `json:"totalTokens,omitempty"`
}

func (b *tokenUsageBreakdown) hasCounts() bool {
	return b != nil && (b.InputTokens != nil || b.OutputTokens != nil || b.TotalTokens != nil ||
		b.CachedInputTokens != nil || b.CacheWriteInputTokens != nil)
}

type threadTokenUsageNotification struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		Total              *tokenUsageBreakdown `json:"total,omitempty"`
		Last               *tokenUsageBreakdown `json:"last,omitempty"`
		ModelContextWindow *int64               `json:"modelContextWindow,omitempty"`
	} `json:"tokenUsage"`
}

type planStepWire struct {
	ID     string `json:"id,omitempty"`
	Step   string `json:"step,omitempty"`
	Text   string `json:"text,omitempty"`
	Status string `json:"status,omitempty"`
}

type turnPlanUpdatedNotification struct {
	ThreadID    string          `json:"threadId"`
	TurnID      string          `json:"turnId"`
	Explanation *string         `json:"explanation,omitempty"`
	Plan        json.RawMessage `json:"plan"`
}

type errorNotification struct {
	Error     turnErrorWire `json:"error"`
	WillRetry bool          `json:"willRetry"`
	ThreadID  string        `json:"threadId"`
	TurnID    string        `json:"turnId"`
}

type serverRequestResolvedNotification struct {
	ThreadID  string          `json:"threadId"`
	RequestID json.RawMessage `json:"requestId"`
}

// ThreadItem variants.

type commandActionWire struct {
	Type    string `json:"type"`
	Command string `json:"command,omitempty"`
	Name    string `json:"name,omitempty"`
	Path    string `json:"path,omitempty"`
	Query   string `json:"query,omitempty"`
}

type fileUpdateChangeWire struct {
	Path string          `json:"path"`
	Kind json.RawMessage `json:"kind"`
	Diff string          `json:"diff"`
}

type mcpToolCallResultWire struct {
	Content           []json.RawMessage `json:"content,omitempty"`
	StructuredContent json.RawMessage   `json:"structuredContent,omitempty"`
}

type mcpToolCallErrorWire struct {
	Message string `json:"message"`
}

type collabAgentStateWire struct {
	Status  string  `json:"status"`
	Message *string `json:"message,omitempty"`
}

type threadItemWire struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	StartedAtMs *int64 `json:"startedAtMs,omitempty"`

	// agentMessage / plan
	Text      string          `json:"text,omitempty"`
	Phase     string          `json:"phase,omitempty"`
	Delivery  string          `json:"delivery,omitempty"`
	Questions json.RawMessage `json:"questions,omitempty"`

	// reasoning
	Summary []string `json:"summary,omitempty"`
	Content []string `json:"content,omitempty"`

	// commandExecution
	Command          string              `json:"command,omitempty"`
	Cwd              string              `json:"cwd,omitempty"`
	Status           string              `json:"status,omitempty"`
	CommandActions   []commandActionWire `json:"commandActions,omitempty"`
	AggregatedOutput *string             `json:"aggregatedOutput,omitempty"`
	ExitCode         *int                `json:"exitCode,omitempty"`

	// fileChange
	Changes []fileUpdateChangeWire `json:"changes,omitempty"`

	// mcpToolCall / dynamicToolCall
	Server       string                 `json:"server,omitempty"`
	Tool         string                 `json:"tool,omitempty"`
	Arguments    json.RawMessage        `json:"arguments,omitempty"`
	Result       *mcpToolCallResultWire `json:"result,omitempty"`
	Error        *mcpToolCallErrorWire  `json:"error,omitempty"`
	ContentItems []json.RawMessage      `json:"contentItems,omitempty"`
	Success      *bool                  `json:"success,omitempty"`

	// webSearch
	Query   string            `json:"query,omitempty"`
	Action  json.RawMessage   `json:"action,omitempty"`
	Results []json.RawMessage `json:"results,omitempty"`

	// imageView
	Path string `json:"path,omitempty"`

	// collabAgentToolCall
	SenderThreadID    string                          `json:"senderThreadId,omitempty"`
	ReceiverThreadIDs []string                        `json:"receiverThreadIds,omitempty"`
	Prompt            *string                         `json:"prompt,omitempty"`
	Model             *string                         `json:"model,omitempty"`
	ReasoningEffort   *string                         `json:"reasoningEffort,omitempty"`
	Effort            *string                         `json:"effort,omitempty"`
	AgentsStates      map[string]collabAgentStateWire `json:"agentsStates,omitempty"`

	// subAgentActivity
	Kind          string `json:"kind,omitempty"`
	AgentThreadID string `json:"agentThreadId,omitempty"`
	AgentPath     string `json:"agentPath,omitempty"`
}

// ServerRequest approval params (minimal shared fields for routing).

type serverRequestThreadHint struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

type inputFrameBudget struct {
	remaining       int
	hasItems        bool
	totalImageBytes int64
}

func newInputFrameBudget(method string, params any, limit int) (inputFrameBudget, error) {
	if limit <= 0 {
		limit = transport.DefaultMaxWriteFrameBytes
	}
	size, err := transport.RequestFrameSize(method, params)
	if err != nil {
		return inputFrameBudget{}, err
	}
	if size > limit {
		return inputFrameBudget{}, inputFrameTooLarge()
	}
	return inputFrameBudget{remaining: limit - size}, nil
}

func (b *inputFrameBudget) add(item userInput, base64Bytes int, rawImageBytes int64) error {
	if rawImageBytes > 0 {
		if rawImageBytes > domain.MaxInlineImageBytes {
			return fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
		}
		if b.totalImageBytes+rawImageBytes > domain.MaxTurnInlineImageBytes {
			return fmt.Errorf("%w: total inline image attachments are limited to %d bytes per message", domain.ErrPayloadTooLarge, domain.MaxTurnInlineImageBytes)
		}
	}
	// Account for JSON escaping in text, path and data URL metadata. The
	// base64 alphabet itself needs no JSON escaping.
	if len(item.Text) > b.remaining || base64Bytes > b.remaining {
		return inputFrameTooLarge()
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	size := len(raw) + base64Bytes
	if b.hasItems {
		size++ // The array's brackets are already included in the envelope.
	}
	if size > b.remaining {
		return inputFrameTooLarge()
	}
	b.remaining -= size
	b.hasItems = true
	b.totalImageBytes += rawImageBytes
	return nil
}

func inputFrameTooLarge() error {
	return fmt.Errorf("%w: message and attachments exceed the Codex request size limit; shorten the message or remove attachments", domain.ErrPayloadTooLarge)
}

func textUserInput(text string) userInput {
	return userInput{Type: "text", Text: text}
}

func buildUserInputs(input domain.TurnInput, workspaceDir string, budget inputFrameBudget) ([]userInput, error) {
	items := make([]userInput, 0)
	if input.Text != "" || len(input.Attachments) == 0 {
		item := textUserInput(input.Text)
		if err := budget.add(item, 0, 0); err != nil {
			return nil, err
		}
		items = append(items, item)
	}

	for _, att := range input.Attachments {
		if att.IsImage() {
			// The driver can also be called directly. Size the actual bytes
			// and detected MIME type before building the full data URL.
			detectedMime := http.DetectContentType(att.Data)
			if len(att.Data) == 0 {
				return nil, fmt.Errorf("%w: image attachment %q missing verified image bytes", domain.ErrForbidden, att.RelativePath)
			}
			if !strings.HasPrefix(detectedMime, "image/") {
				return nil, fmt.Errorf("%w: image attachment %q content type %q is not an image", domain.ErrForbidden, att.RelativePath, detectedMime)
			}
			att.MimeType = detectedMime
			att.SizeBytes = int64(len(att.Data))
		}
		item, encodedSize, err := attachmentUserInput(att, workspaceDir)
		if err != nil {
			return nil, err
		}
		if item.Type == "" {
			continue
		}
		var rawImageBytes int64
		if att.IsImage() {
			rawImageBytes = att.SizeBytes
		}
		if err := budget.add(item, encodedSize, rawImageBytes); err != nil {
			return nil, err
		}
		if encodedSize != 0 {
			item.URL += base64.StdEncoding.EncodeToString(att.Data)
		}
		items = append(items, item)
	}
	return items, nil
}

func attachmentUserInput(att domain.AttachmentRef, workspaceDir string) (userInput, int, error) {
	var cleaned string
	if att.RelativePath != "" {
		var err error
		cleaned, err = validateAttachmentRelativePath(att.RelativePath)
		if err != nil {
			return userInput{}, 0, err
		}
	}

	if att.IsImage() {
		if att.SizeBytes > domain.MaxInlineImageBytes {
			return userInput{}, 0, fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
		}
		if att.SizeBytes <= 0 {
			return userInput{}, 0, fmt.Errorf("%w: image attachment %q missing verified image bytes", domain.ErrForbidden, att.RelativePath)
		}
		return userInput{Type: "image", URL: "data:" + att.MimeType + ";base64,"},
			base64.StdEncoding.EncodedLen(int(att.SizeBytes)), nil
	}

	if cleaned == "" {
		return userInput{}, 0, nil
	}
	if workspaceDir == "" {
		return userInput{}, 0, fmt.Errorf("%w: workspace directory required for attachment %q", domain.ErrForbidden, att.RelativePath)
	}
	root, err := os.OpenRoot(workspaceDir)
	if err != nil {
		return userInput{}, 0, fmt.Errorf("open workspace for attachment: %w", attachmentPathError(err))
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(cleaned)
	if err != nil {
		return userInput{}, 0, fmt.Errorf("stat attachment %q: %w", att.RelativePath, attachmentPathError(err))
	}
	if !info.Mode().IsRegular() {
		return userInput{}, 0, fmt.Errorf("%w: attachment %q must be a regular file inside uploads/", domain.ErrForbidden, att.RelativePath)
	}
	absPath := filepath.Join(workspaceDir, filepath.FromSlash(cleaned))
	return textUserInput("[Attachment: " + absPath + "]"), 0, nil
}

func attachmentPathError(err error) error {
	var pathErr *os.PathError
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) ||
		(errors.As(err, &pathErr) && pathErr.Err.Error() == "path escapes from parent") {
		return fmt.Errorf("%w: %w", domain.ErrForbidden, err)
	}
	return err
}

func validateAttachmentRelativePath(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) || strings.Contains(raw, "\\") {
		return "", fmt.Errorf("%w: invalid attachment path %q", domain.ErrForbidden, raw)
	}
	if filepath.IsAbs(raw) || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("%w: absolute attachment path not allowed: %q", domain.ErrForbidden, raw)
	}
	segments := strings.Split(raw, "/")
	if len(segments) < 2 || segments[0] != "uploads" {
		return "", fmt.Errorf("%w: attachment path must be under uploads/: %q", domain.ErrForbidden, raw)
	}
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: path traversal not allowed in attachment path: %q", domain.ErrForbidden, raw)
		}
	}
	cleaned := path.Clean(raw)
	if !strings.HasPrefix(cleaned, "uploads/") || cleaned == "uploads" {
		return "", fmt.Errorf("%w: attachment path escaped uploads/: %q", domain.ErrForbidden, raw)
	}
	return cleaned, nil
}

func resolveApprovalAndSandbox(mode string, cwd string, workspaceDir string, projects []domain.ProjectRef) (string, string, string, *sandboxPolicy) {
	roots := collectWritableRoots(workspaceDir, projects)

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
		// Preserve Codex's native config.toml approval_policy and sandbox_mode
		// unless extra project paths beyond cwd need explicit writable roots.
		if hasExtraProjectPaths(cwd, projects) {
			return "", "", "", &sandboxPolicy{
				Type:          "workspaceWrite",
				WritableRoots: roots,
			}
		}
		return "", "", "", nil
	case "never", "full-access", "danger-full-access":
		return "never", "danger-full-access", "", &sandboxPolicy{
			Type: "dangerFullAccess",
		}
	case "read-only", "readonly":
		return "on-request", "read-only", "user", &sandboxPolicy{
			Type:          "readOnly",
			NetworkAccess: false,
		}
	case "auto":
		return "on-request", "workspace-write", "auto_review", &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: roots,
		}
	case "untrusted":
		// Legacy persisted session compatibility only; never advertised in Capabilities.
		return "untrusted", "workspace-write", "", &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: roots,
		}
	default:
		// "on-request", "workspace-write", or unrecognized explicit mode.
		return "on-request", "workspace-write", "user", &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: roots,
		}
	}
}

func hasExtraProjectPaths(cwd string, projects []domain.ProjectRef) bool {
	cleanCwd := cleanPathKey(cwd)
	for _, proj := range projects {
		p := cleanPathKey(proj.CanonicalPath)
		if p != "" && p != cleanCwd {
			return true
		}
		if commonGitDir := cleanPathKey(transport.ResolveWorktreeCommonGitDir(proj.CanonicalPath)); commonGitDir != "" && commonGitDir != cleanCwd {
			return true
		}
	}
	return false
}

func cleanPathKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	return cleaned
}

func collectWritableRoots(workspaceDir string, projects []domain.ProjectRef) []string {
	seen := make(map[string]struct{}, 1+len(projects))
	roots := make([]string, 0, 1+len(projects))

	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		seen[p] = struct{}{}
		roots = append(roots, p)
	}

	add(workspaceDir)
	for _, proj := range projects {
		add(proj.CanonicalPath)
		add(transport.ResolveWorktreeCommonGitDir(proj.CanonicalPath))
	}
	return roots
}
