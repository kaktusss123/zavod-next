package engine

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"mvdan.cc/sh/v3/syntax"
)

// Keep URL recognition separate from attribution. This parser only accepts a
// single target, never an arbitrary string that happens to contain a URL.
type crqHosts struct{ github, gitlab map[string]struct{} }

func (h crqHosts) link(raw string) (domain.ChangeRequestRef, bool) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawPath != "" || strings.ContainsAny(raw, " \t\r\n") {
		return domain.ChangeRequestRef{}, false
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	refs := domain.ExtractChangeRequestRefs(u.String(), h.github, h.gitlab)
	if len(refs) != 1 {
		return domain.ChangeRequestRef{}, false
	}
	r := refs[0]
	// Accept deep links to an individual diff, discussion, or check.
	path := strings.TrimSuffix(u.Path, "/")
	if !strings.HasPrefix(path, "/"+r.RepoPath+"/") {
		return domain.ChangeRequestRef{}, false
	}
	tail := strings.TrimPrefix(path, "/"+r.RepoPath+"/")
	prefix := "pull/"
	if r.Provider == domain.ForgeProviderGitLab {
		tail = strings.TrimPrefix(tail, "-/")
		prefix = "merge_requests/"
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(tail, prefix), "/")
	return r, strings.HasPrefix(tail, prefix) && id == strconv.Itoa(r.Number)
}

// Only an unambiguous, successful operation can establish a tool link.
// In particular, reading a PR, its checks, or a list is not evidence.
func (h crqHosts) action(p domain.ToolCallEventPayload) (domain.ChangeRequestRef, bool) {
	if !isToolCallSucceeded(p) || p.Error != "" {
		return domain.ChangeRequestRef{}, false
	}
	if p.Category != domain.ToolCallCategoryBash {
		switch strings.ToLower(p.Name) {
		case "bash", "shell", "exec", "run_command", "terminal", "exec_command":
		default:
			return h.structuredAction(p)
		}
	}
	cmd, _ := extractBashCommandAndCwd(p.RawArguments, p.Summary)
	if !strings.Contains(cmd, "gh") && !strings.Contains(cmd, "glab") {
		return domain.ChangeRequestRef{}, false
	}
	output := p.Output
	if strings.HasPrefix(strings.TrimSpace(output), "{") {
		// Pi carries the command output as typed content blocks. Only text blocks
		// are stdout; metadata may include unrelated URLs.
		var envelope struct {
			Content []struct {
				Type string
				Text string
			}
			IsError bool
		}
		if json.Unmarshal([]byte(output), &envelope) == nil && envelope.Content != nil {
			if envelope.IsError {
				return domain.ChangeRequestRef{}, false
			}
			var text strings.Builder
			for _, block := range envelope.Content {
				if block.Type == "text" {
					text.WriteString(block.Text)
					text.WriteByte('\n')
				}
			}
			output = text.String()
		}
	}
	args, hostOverride := forgeArgs(cmd, output)
	if len(args) < 3 {
		return domain.ChangeRequestRef{}, false
	}
	provider := domain.ForgeProviderGitHub
	if filepath.Base(args[0]) == "glab" && args[1] == "mr" {
		provider = domain.ForgeProviderGitLab
	} else if filepath.Base(args[0]) != "gh" || args[1] != "pr" {
		return domain.ChangeRequestRef{}, false
	}
	op := args[2]
	args = args[3:]
	// Help, previews and browser redirects can succeed without acting on a PR.
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		switch flag {
		case "--help", "-h", "--dry-run", "--web", "-w", "--preview", "--print":
			return domain.ChangeRequestRef{}, false
		}
	}
	switch op {
	case "create":
		if p.OutputTruncated {
			return domain.ChangeRequestRef{}, false
		}
		// Both CLIs print a standalone result URL. Never scan a description,
		// echoed command line, JSON array, warning, or hint for additional URLs.
		var result domain.ChangeRequestRef
		for line := range strings.SplitSeq(output, "\n") {
			ref, ok := h.link(line)
			if !ok || ref.Provider != provider {
				continue
			}
			if result.Number != 0 && result != ref {
				return domain.ChangeRequestRef{}, false
			}
			result = ref
		}
		return result, result.Number != 0
	case "merge", "review", "approve", "revoke", "edit", "update", "comment", "note", "close", "reopen", "ready", "checkout":
		if len(args) == 0 {
			return domain.ChangeRequestRef{}, false
		}
		if r, ok := h.link(args[0]); ok {
			return r, r.Provider == provider
		}
		n, err := strconv.Atoi(strings.TrimPrefix(args[0], "!"))
		if err != nil || n <= 0 || hostOverride {
			return domain.ChangeRequestRef{}, false
		}
		if repo := singleForgeRepo(args[1:]); repo != "" {
			return h.numbered(provider, repo, n)
		}
	}
	return domain.ChangeRequestRef{}, false
}

// A bare number needs exactly one literal repository. Do not guess precedence
// for repeated flags, bundled short options, or shell expansions.
func singleForgeRepo(args []string) string {
	var repo string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--body", "-b", "--message", "-m", "--title", "-t":
			i++
			continue
		case "", "--":
			return ""
		case "--repo", "-R":
			i++
			if i >= len(args) || repo != "" || args[i] == "" {
				return ""
			}
			repo = args[i]
		default:
			if value, ok := strings.CutPrefix(arg, "--repo="); ok {
				if repo != "" || value == "" {
					return ""
				}
				repo = value
			} else if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "R") {
				return ""
			}
		}
	}
	return repo
}

func (h crqHosts) numbered(provider domain.ForgeProvider, repo string, n int) (domain.ChangeRequestRef, bool) {
	host, path := "github.com", "/pull/"
	if provider == domain.ForgeProviderGitLab {
		host, path = "gitlab.com", "/-/merge_requests/"
	}
	if first, rest, ok := strings.Cut(repo, "/"); ok && strings.Contains(rest, "/") && (strings.Contains(first, ".") || strings.Contains(first, ":")) {
		host, repo = first, rest
	}
	if strings.ContainsAny(repo, "?#@\\") || n <= 0 {
		return domain.ChangeRequestRef{}, false
	}
	ref, ok := h.link("https://" + host + "/" + repo + path + strconv.Itoa(n))
	return ref, ok && ref.Provider == provider && ref.RepoPath == repo && ref.Number == n
}

func (h crqHosts) structuredAction(p domain.ToolCallEventPayload) (domain.ChangeRequestRef, bool) {
	name := strings.ToLower(p.Name)
	for _, ns := range []string{"codex_apps/github.", "mcp__github__", "github/", "github."} {
		op, ok := strings.CutPrefix(name, ns)
		if !ok {
			continue
		}
		switch op {
		case "create_pull_request":
			type result struct {
				HTMLURL    string `json:"html_url"`
				DisplayURL string `json:"display_url"`
				URL        string `json:"url"`
			}
			var envelope struct {
				result
				Structured *result `json:"structuredContent"`
				Failed     bool    `json:"isError"`
			}
			if p.OutputTruncated || json.Unmarshal([]byte(p.Output), &envelope) != nil || envelope.Failed {
				break
			}
			target := envelope.result
			if envelope.Structured != nil {
				target = *envelope.Structured
			}
			for _, link := range []string{target.HTMLURL, target.DisplayURL, target.URL} {
				if r, ok := h.link(link); ok && r.Provider == domain.ForgeProviderGitHub {
					return r, true
				}
			}
		case "merge_pull_request", "update_pull_request", "submit_pull_request_review", "create_pull_request_review", "mark_pull_request_ready_for_review":
			var args struct {
				Repo   string `json:"repository_full_name"`
				Number int    `json:"pr_number"`
			}
			if json.Unmarshal([]byte(p.RawArguments), &args) == nil {
				return h.numbered(domain.ForgeProviderGitHub, args.Repo, args.Number)
			}
		}
	}
	return domain.ChangeRequestRef{}, false
}

// Parse syntax, without evaluating expansions. A compound script has a shared
// stdout and exit status, so its output cannot be attributed to one command.
func forgeArgs(cmd, output string) (argv []string, hostOverride bool) {
	for depth := 0; depth < 3; depth++ {
		script, err := syntax.NewParser().Parse(strings.NewReader(cmd), "")
		if err != nil || len(script.Stmts) == 0 {
			return nil, false
		}
		if len(script.Stmts) > 1 {
			// Some runners append an exit-code marker after the command.
			if len(script.Stmts) != 2 || strings.TrimSpace(cmd[script.Stmts[1].Pos().Offset():]) != "echo \"exit=$?\"" || !strings.HasSuffix(strings.TrimSpace(output), "\nexit=0") {
				return nil, false
			}
		}
		stmt := script.Stmts[0]
		call, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || stmt.Background || stmt.Negated || stmt.Coprocess || stmt.Disown {
			return nil, false
		}
		// A host selected by the caller also affects commands in a shell
		// wrapper. A complete target URL remains self-contained.
		for _, assign := range call.Assigns {
			if assign.Name != nil {
				switch assign.Name.Value {
				case "GH_HOST", "GITLAB_HOST", "GITLAB_API_HOST", "GLAB_HOST":
					hostOverride = true
				}
			}
		}
		var words []string
		for _, arg := range call.Args {
			words = append(words, shellLiteral(arg.Parts))
		}
		if len(words) == 0 {
			return nil, false
		}
		switch filepath.Base(words[0]) {
		case "sh", "bash", "zsh", "dash":
			// Unknown shell options may run syntax checks only (e.g. bash -n).
			if len(words) != 3 || (words[1] != "-c" && words[1] != "-lc" && words[1] != "-cl") {
				return nil, false
			}
			cmd = words[2]
		default:
			return words, hostOverride
		}
	}
	return nil, false
}

func shellLiteral(parts []syntax.WordPart) string {
	var b strings.Builder
	for _, part := range parts {
		switch v := part.(type) {
		case *syntax.Lit:
			b.WriteString(v.Value)
		case *syntax.SglQuoted:
			b.WriteString(v.Value)
		case *syntax.DblQuoted:
			for _, sub := range v.Parts {
				lit, ok := sub.(*syntax.Lit)
				if !ok {
					return ""
				}
				b.WriteString(strings.NewReplacer("\\\"", "\"", "\\\\", "\\", "\\$", "$").Replace(lit.Value))
			}
		default:
			return ""
		}
	}
	return b.String()
}
