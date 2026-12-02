package codex

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// JSON-RPC request/response wire models matching codex-cli 0.166.0 app-server protocol.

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
	Model          string `json:"model,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
	Sandbox        string `json:"sandbox,omitempty"`
}

type threadResumeParams struct {
	ThreadID       string `json:"threadId"`
	Model          string `json:"model,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
	Sandbox        string `json:"sandbox,omitempty"`
	ExcludeTurns   bool   `json:"excludeTurns,omitempty"`
}

type threadWire struct {
	ID             string  `json:"id"`
	ParentThreadID *string `json:"parentThreadId,omitempty"`
	Model          *string `json:"model,omitempty"`
	AgentNickname  *string `json:"agentNickname,omitempty"`
	AgentRole      *string `json:"agentRole,omitempty"`
	Name           *string `json:"name,omitempty"`
	Preview        string  `json:"preview,omitempty"`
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

type turnStartParams struct {
	ThreadID            string         `json:"threadId"`
	ClientUserMessageID string         `json:"clientUserMessageId,omitempty"`
	Input               []userInput    `json:"input"`
	Cwd                 string         `json:"cwd,omitempty"`
	ApprovalPolicy      string         `json:"approvalPolicy,omitempty"`
	SandboxPolicy       *sandboxPolicy `json:"sandboxPolicy,omitempty"`
	Model               string         `json:"model,omitempty"`
	Effort              string         `json:"effort,omitempty"`
}

func newTurnStartParams(spec domain.LaunchSpec, items []userInput, threadID, messageID, model string) turnStartParams {
	approvalPolicy, _, policy := resolveApprovalAndSandbox(spec.PermissionMode, spec.WorkspaceDir, spec.Projects)
	return turnStartParams{
		ThreadID:            threadID,
		ClientUserMessageID: messageID,
		Input:               items,
		Cwd:                 spec.WorkspaceDir,
		ApprovalPolicy:      approvalPolicy,
		SandboxPolicy:       policy,
		Model:               model,
		Effort:              spec.ThinkingLevel,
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
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
}

type threadTokenUsageNotification struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		Total tokenUsageBreakdown `json:"total"`
		Last  tokenUsageBreakdown `json:"last"`
	} `json:"tokenUsage"`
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
	Type string `json:"type"`
	ID   string `json:"id"`

	// agentMessage / plan
	Text string `json:"text,omitempty"`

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

func buildUserInputs(input domain.TurnInput, workspaceDir string) ([]userInput, error) {
	items := make([]userInput, 0, 1+len(input.Attachments))
	if input.Text != "" || len(input.Attachments) == 0 {
		items = append(items, userInput{
			Type:         "text",
			Text:         input.Text,
			TextElements: []any{},
		})
	}

	var root *os.Root
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()

	for _, att := range input.Attachments {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(att.MimeType)), "image/") {
			if att.RelativePath != "" {
				if _, err := validateAttachmentRelativePath(att.RelativePath); err != nil {
					return nil, err
				}
			}
			if len(att.Data) > domain.MaxInlineImageBytes {
				return nil, fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
			}
			if len(att.Data) == 0 {
				return nil, fmt.Errorf("%w: image attachment %q missing verified image bytes", domain.ErrForbidden, att.RelativePath)
			}
			detectedMime := http.DetectContentType(att.Data)
			mediaType := strings.TrimSpace(strings.Split(detectedMime, ";")[0])
			if !strings.HasPrefix(strings.ToLower(mediaType), "image/") {
				return nil, fmt.Errorf("%w: image attachment %q content type %q is not an image", domain.ErrForbidden, att.RelativePath, detectedMime)
			}
			items = append(items, userInput{
				Type: "image",
				URL:  "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(att.Data),
			})
			continue
		}

		if att.RelativePath == "" {
			continue
		}
		cleaned, err := validateAttachmentRelativePath(att.RelativePath)
		if err != nil {
			return nil, err
		}
		if workspaceDir == "" {
			return nil, fmt.Errorf("%w: workspace directory required for attachment %q", domain.ErrForbidden, att.RelativePath)
		}
		if root == nil {
			opened, openErr := os.OpenRoot(workspaceDir)
			if openErr != nil {
				return nil, fmt.Errorf("%w: open workspace root: %w", domain.ErrForbidden, openErr)
			}
			root = opened
		}
		info, statErr := root.Stat(cleaned)
		if statErr != nil || info.IsDir() {
			return nil, fmt.Errorf("%w: attachment %q is not an accessible file inside uploads/", domain.ErrForbidden, att.RelativePath)
		}

		absPath := filepath.Join(workspaceDir, filepath.FromSlash(cleaned))
		items = append(items, userInput{
			Type:         "text",
			Text:         "[Attachment: " + absPath + "]",
			TextElements: []any{},
		})
	}
	return items, nil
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

func resolveApprovalAndSandbox(mode string, workspaceDir string, projects []domain.ProjectRef) (string, string, *sandboxPolicy) {
	roots := collectWritableRoots(workspaceDir, projects)

	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "never", "full-access", "danger-full-access":
		return "never", "danger-full-access", &sandboxPolicy{
			Type: "dangerFullAccess",
		}
	case "read-only", "readonly":
		return "untrusted", "read-only", &sandboxPolicy{
			Type:          "readOnly",
			NetworkAccess: false,
		}
	case "untrusted":
		return "untrusted", "workspace-write", &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: roots,
		}
	default:
		// "on-request", "workspace-write", or empty default.
		return "on-request", "workspace-write", &sandboxPolicy{
			Type:          "workspaceWrite",
			WritableRoots: roots,
		}
	}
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
	}
	return roots
}
