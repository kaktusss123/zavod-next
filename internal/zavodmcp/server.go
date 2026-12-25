// Package zavodmcp serves tools scoped to one running agent over its stdio pipes.
package zavodmcp

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/workspace"
)

//go:embed SKILL.md
var guide string

const (
	instructions                = "Use zavod_visualize_guide for interactive diagrams, charts and design comparisons inside the conversation. Publish each view with zavod_visualize and place its returned marker verbatim in its own paragraph in your answer. Prefer this over client-specific visualization paths."
	sessionInstructions         = "ZAVOD session tools are available: use zavod_list_nodes to inspect local/paired nodes and harnesses (pass harness or includeModels=true to inspect models); zavod_list_sessions and zavod_get_session to list sessions and read projected dialogue; zavod_create_session, zavod_send_message, and zavod_control_session to create, message, stop, restart, archive, or update sessions. For delegated work, call zavod_create_session with kind='subagent' (hidden from the main sidebar) and an initial prompt. " + subagentInstructions
	readOnlySessionInstructions = "ZAVOD session read tools are available (read-only mode): use zavod_list_nodes to inspect local/paired nodes and harnesses (pass harness or includeModels=true to inspect models), zavod_list_sessions or zavod_get_session to list sessions and read projected dialogue, and zavod_schedules to inspect session reminders and schedules."
	subagentInstructions        = "ZAVOD delivers the summary to your active turn when possible or queues it for a later turn. Continue other work if available. If only waiting remains, end your turn so queued results can start the next one. Do not poll zavod_get_session in a loop."
)

type page struct {
	Title string `json:"title" jsonschema:"Plain accessible title in the reader's language (1–120 characters; no brackets or backslashes)."`
	HTML  string `json:"html,omitempty" jsonschema:"Self-contained HTML fragment with inline styles and optional script, up to 1 MiB UTF-8. Provide exactly one of html or file."`
	File  string `json:"file,omitempty" jsonschema:"Path to a .html or .htm file inside the session directory (relative to it or absolute within it, outside uploads/, no symlinks), up to 1 MiB UTF-8. Provide exactly one of html or file."`
	Mode  string `json:"mode,omitempty" jsonschema:"inline (default) or wide for an expanded view."`
}

func text(value string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: value}}}
}

func renderGuide(sessionDir string) string {
	trimmed := strings.TrimSpace(sessionDir)
	if trimmed == "" {
		return guide
	}
	return strings.TrimRight(guide, "\n") + "\n\nSession directory for `file` drafts: `" + trimmed + "`\n"
}

func NewServer(sessionDir string) *mcp.Server {
	return newServer(sessionDir, domain.MCPSessionAccessDisabled)
}

func newServer(sessionDir string, sessionAccess domain.MCPSessionAccessMode) *mcp.Server {
	inst := instructions
	switch sessionAccess {
	case domain.MCPSessionAccessFull:
		// Some clients show only the beginning of the instructions before tool discovery.
		inst = "For MR/PR approvals, review comments, and failed CI checks, use zavod_schedules then zavod_schedule_change action=propose_discussion with spec.reviewUrl (and optionally a short one-line spec.reason on what you will assess when review, approval, or failed CI arrives). The user confirms in one click above the composer. Always prefer ZAVOD schedules over client-native timers or automations; never schedule work proactively. " +
			"For GitHub PRs use action=create for a timed missing-review check, action=notify_only for new review notices, action=run_agent for work. Never promise a task without a saved rule. " +
			"For a direct timer or GitHub review task only, omit spec.reason when this message is one complete task. Zavod saves the message itself. Watches need no date. " + instructions + "\n" + sessionInstructions
	case domain.MCPSessionAccessReadOnly:
		inst = instructions + "\n" + readOnlySessionInstructions
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "zavod", Version: "1"}, &mcp.ServerOptions{Instructions: inst})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "zavod_visualize_guide",
		Description: "Read before creating an interactive visual inside a Zavod reply. Use when a chart, diagram or working UI mockup makes a comparison or explanation clearer. No setup required.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return text(renderGuide(sessionDir)), nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{
		Name:        "zavod_visualize",
		Description: "Publish interactive HTML to this conversation from inline html or a session .html file. Read zavod_visualize_guide first. Copy the returned marker exactly, on its own line between blank lines, where the visual belongs in your reply.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, p page) (*mcp.CallToolResult, any, error) {
		title := strings.TrimSpace(p.Title)
		if title == "" || utf8.RuneCountInString(title) > 120 || strings.ContainsAny(p.Title, "[]\\\u2028\u2029") || strings.IndexFunc(p.Title, unicode.IsControl) >= 0 {
			return nil, nil, errors.New("use a single-line title of 1–120 characters without brackets or backslashes")
		}
		if p.Mode != "" && p.Mode != "inline" && p.Mode != "wide" {
			return nil, nil, errors.New("mode must be inline or wide")
		}
		hasHTML := p.HTML != ""
		hasFile := p.File != ""
		if hasHTML == hasFile {
			return nil, nil, errors.New("provide exactly one of html or file")
		}
		var (
			key string
			err error
		)
		if hasFile {
			key, err = workspace.PublishVisualizationFile(ctx, sessionDir, p.File)
			if err != nil {
				switch {
				case ctx.Err() != nil:
					return nil, nil, ctx.Err()
				case errors.Is(err, domain.ErrNotFound):
					return nil, nil, fmt.Errorf("visualization file not found inside session directory %s", sessionDir)
				case errors.Is(err, domain.ErrForbidden):
					return nil, nil, fmt.Errorf("visualization file must be a regular .html/.htm file inside session directory %s (outside uploads/, no symlinks)", sessionDir)
				default:
					return nil, nil, errors.New("could not publish visualization file; provide a non-empty UTF-8 .html/.htm file up to 1 MiB inside the session directory")
				}
			}
		} else {
			key, err = workspace.PublishVisualization(sessionDir, p.HTML)
			if err != nil {
				return nil, nil, errors.New("could not save visualization; provide non-empty UTF-8 HTML up to 1 MiB in an available session")
			}
		}
		if p.Mode == "wide" {
			key += "?wide"
		}
		return text(fmt.Sprintf("![%s](%s)", title, key)), nil, nil
	})
	return s
}

func Serve(ctx context.Context, sessionDir, socket string) error {
	return SessionServer(ctx, sessionDir, socket).Run(ctx, &mcp.StdioTransport{MaxLineLength: 8 << 20})
}
