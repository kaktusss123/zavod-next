package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// worktreeCreationClockSlack absorbs coarse filesystem mtime granularity when a
// worktree is created immediately after the session starts.
const worktreeCreationClockSlack = 2 * time.Second

type linkedWorktreeInspector interface {
	ListLinkedWorktrees(ctx context.Context, p domain.ProjectRef) ([]domain.WorkspaceWorktreeStatus, error)
	InspectWorktree(ctx context.Context, wt domain.ProjectRef, baseBranch string) domain.WorkspaceWorktreeStatus
}

type lazyLinkedWorktreeInspector interface {
	ListLinkedWorktreeCandidates(ctx context.Context, p domain.ProjectRef) ([]domain.WorkspaceWorktreeStatus, error)
	VerifyLinkedWorktree(ctx context.Context, parent domain.ProjectRef, candidate domain.WorkspaceWorktreeStatus) (domain.WorkspaceWorktreeStatus, bool, error)
}

type sessionWorktreeCreator interface {
	CreateSessionWorktrees(ctx context.Context, sessionDir string, projects []domain.ProjectRef, branch string) ([]domain.ProjectRef, func(), error)
}

type sessionProjectPreparer interface {
	PrepareSessionProjects(context.Context, string, []domain.ProjectRef, string, domain.SessionGitOptions) ([]domain.ProjectRef, func(), error)
}

type resolvedWorktree struct {
	ref    domain.ProjectRef
	parent domain.ProjectRef
}

type sessionWorktreeResolution struct {
	byParentKey   map[string][]resolvedWorktree
	parentByChild map[string]domain.ProjectRef
	allRefs       []domain.ProjectRef
}

func (r sessionWorktreeResolution) parentFor(p domain.ProjectRef) domain.ProjectRef {
	if parent, ok := r.parentByChild[p.CanonicalPath]; ok {
		return parent
	}
	return p
}

func projectBindingKey(p domain.ProjectRef) string {
	if p.BindingID != "" {
		return "id:" + p.BindingID
	}
	return p.Name + "\x00" + p.CanonicalPath
}

func appendProjectRefs(base, extra []domain.ProjectRef) []domain.ProjectRef {
	if len(extra) == 0 {
		return base
	}
	out := make([]domain.ProjectRef, 0, len(base)+len(extra))
	out = append(out, base...)
	out = append(out, extra...)
	return out
}

type toolCallEventReader interface {
	ReadToolCallEventsAfter(ctx context.Context, sessionID string, afterSeq int64) ([]domain.StreamEvent, error)
}

type sessionWorktreeScanCache struct {
	scannedSeq      int64
	matchedPaths    map[string]struct{}
	knownCandidates map[string]struct{}
}

func (e *Engine) forgetWorktreeScanCache(sessionID string) {
	e.worktreeCacheMu.Lock()
	delete(e.worktreeCache, sessionID)
	e.worktreeCacheMu.Unlock()
}

func (e *Engine) resolveSessionWorktrees(
	ctx context.Context,
	sessionID string,
	sessionCreatedAt time.Time,
	projects []domain.ProjectRef,
) (sessionWorktreeResolution, error) {
	empty := sessionWorktreeResolution{}
	lwi, ok := e.workspace.(linkedWorktreeInspector)
	if !ok || len(projects) == 0 {
		return empty, nil
	}

	attachedPaths := make(map[string]struct{}, len(projects))
	usedNames := make(map[string]struct{}, len(projects))
	for _, p := range projects {
		if p.CanonicalPath != "" {
			attachedPaths[filepath.Clean(p.CanonicalPath)] = struct{}{}
		}
		if p.Name != "" {
			usedNames[p.Name] = struct{}{}
		}
	}

	type worktreeCandidate struct {
		parent   domain.ProjectRef
		wt       domain.WorkspaceWorktreeStatus
		needles  []string
		verified bool
		rejected bool
	}
	lazyLWI, useLazyVerify := e.workspace.(lazyLinkedWorktreeInspector)
	var candidates []worktreeCandidate
	seenCandidate := make(map[string]struct{})
	for _, p := range projects {
		if p.Kind != domain.ProjectKindRepo {
			continue
		}
		var (
			wts []domain.WorkspaceWorktreeStatus
			err error
		)
		if useLazyVerify {
			wts, err = lazyLWI.ListLinkedWorktreeCandidates(ctx, p)
		} else {
			wts, err = lwi.ListLinkedWorktrees(ctx, p)
		}
		if err != nil {
			return empty, err
		}
		for _, wt := range wts {
			cleanPath := filepath.Clean(wt.Path)
			if _, attached := attachedPaths[cleanPath]; attached {
				continue
			}
			if _, dup := seenCandidate[cleanPath]; dup {
				continue
			}
			seenCandidate[cleanPath] = struct{}{}
			wt.Path = cleanPath
			needles := worktreePathNeedles(p.CanonicalPath, wt.Path)
			if len(needles) == 0 {
				continue
			}
			candidates = append(candidates, worktreeCandidate{
				parent:   p,
				wt:       wt,
				needles:  needles,
				verified: !useLazyVerify,
			})
		}
	}
	if len(candidates) == 0 {
		return empty, nil
	}

	verifyCandidate := func(idx int) (bool, error) {
		c := &candidates[idx]
		if c.verified {
			return true, nil
		}
		if c.rejected {
			return false, nil
		}
		verifiedWT, ok, vErr := lazyLWI.VerifyLinkedWorktree(ctx, c.parent, c.wt)
		if vErr != nil {
			return false, vErr
		}
		if !ok {
			c.rejected = true
			return false, nil
		}
		verifiedWT.Path = filepath.Clean(verifiedWT.Path)
		c.wt = verifiedWT
		c.verified = true
		return true, nil
	}

	// Check incremental per-session scan cache; any new candidate forces a full rescan.
	var (
		scanFromSeq  int64
		priorMatched map[string]struct{}
	)
	e.worktreeCacheMu.Lock()
	if cached := e.worktreeCache[sessionID]; cached != nil {
		allKnown := true
		for _, c := range candidates {
			if _, known := cached.knownCandidates[c.wt.Path]; !known {
				allKnown = false
				break
			}
		}
		if allKnown {
			scanFromSeq = cached.scannedSeq
			priorMatched = make(map[string]struct{}, len(cached.matchedPaths))
			for path := range cached.matchedPaths {
				priorMatched[path] = struct{}{}
			}
		}
	}
	e.worktreeCacheMu.Unlock()

	var (
		events []domain.StreamEvent
		err    error
	)
	if reader, ok := e.store.(toolCallEventReader); ok {
		events, err = reader.ReadToolCallEventsAfter(ctx, sessionID, scanFromSeq)
	} else {
		events, _, err = e.store.ReadEventsAfter(ctx, sessionID, scanFromSeq, 0)
	}
	if err != nil {
		return empty, err
	}

	maxSeq := scanFromSeq
	for _, ev := range events {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
	}

	matchedPaths := priorMatched
	if matchedPaths == nil {
		matchedPaths = make(map[string]struct{}, len(candidates))
	}
	if len(events) > 0 {
		signals := extractWorktreeToolSignals(events)

		// 1. Fresh stdout-only matches (e.g. `git worktree add` or creation scripts):
		// accept only when a single non-listing bash output names exactly one candidate
		// AND that worktree was created during this session.
		if len(signals.freshOutputs) > 0 {
			var minOutputModTime time.Time
			if !sessionCreatedAt.IsZero() {
				minOutputModTime = sessionCreatedAt.Add(-worktreeCreationClockSlack)
			}
			for _, out := range signals.freshOutputs {
				normalized := strings.ReplaceAll(out, "\\", "/")
				matchIdx := -1
				matchCount := 0
				for idx, c := range candidates {
					if !textMentionsAnyNeedle(normalized, c.needles) {
						continue
					}
					ok, vErr := verifyCandidate(idx)
					if vErr != nil {
						return empty, vErr
					}
					if !ok {
						continue
					}
					matchIdx = idx
					matchCount++
					if matchCount > 1 {
						break
					}
				}
				if matchCount != 1 {
					continue
				}
				modTime := candidates[matchIdx].wt.DotGitModTime
				if !minOutputModTime.IsZero() && (modTime.IsZero() || modTime.Before(minOutputModTime)) {
					continue
				}
				matchedPaths[candidates[matchIdx].wt.Path] = struct{}{}
			}
		}

		// 2. Explicit `agent-kit task ensure` / Pi `ensure_task_repo` outputs:
		//    require an allowlisted success status with a structured `worktree` path
		//    (works for reused existing worktrees and rejects refusals like `branch_in_use`).
		for _, out := range signals.ensureOutputs {
			if wtPath := parseEnsureOutputWorktree(out); wtPath != "" {
				for _, c := range candidates {
					if isOwnedPathMatch(wtPath, c.needles) {
						matchedPaths[c.wt.Path] = struct{}{}
					}
				}
			}
		}

		// 3. Direct target paths (write/edit targets, bash/write/edit cwd, cd/pushd,
		//    mutating git -C, completed `git worktree add`, and `agent-kit task commit`).
		if len(signals.ownedPaths) > 0 {
			for _, c := range candidates {
				if _, already := matchedPaths[c.wt.Path]; already {
					continue
				}
				if anyOwnedPathMatches(signals.ownedPaths, c.needles) {
					matchedPaths[c.wt.Path] = struct{}{}
				}
			}
		}
	}

	// Persist incremental scan watermark and matched paths (bounded to current candidates).
	if maxSeq > 0 || len(events) == 0 {
		nextKnown := make(map[string]struct{}, len(candidates))
		nextMatched := make(map[string]struct{}, len(matchedPaths))
		for _, c := range candidates {
			nextKnown[c.wt.Path] = struct{}{}
			if _, ok := matchedPaths[c.wt.Path]; ok {
				nextMatched[c.wt.Path] = struct{}{}
			}
		}
		e.worktreeCacheMu.Lock()
		if cur := e.worktreeCache[sessionID]; cur == nil || maxSeq > cur.scannedSeq ||
			(maxSeq == cur.scannedSeq && scanFromSeq == 0) {
			e.worktreeCache[sessionID] = &sessionWorktreeScanCache{
				scannedSeq:      maxSeq,
				matchedPaths:    nextMatched,
				knownCandidates: nextKnown,
			}
		}
		e.worktreeCacheMu.Unlock()
	}

	if len(matchedPaths) == 0 {
		return empty, nil
	}

	res := sessionWorktreeResolution{
		byParentKey:   make(map[string][]resolvedWorktree, len(projects)),
		parentByChild: make(map[string]domain.ProjectRef, len(candidates)),
	}

	for idx := range candidates {
		if _, matched := matchedPaths[candidates[idx].wt.Path]; !matched {
			continue
		}
		ok, vErr := verifyCandidate(idx)
		if vErr != nil {
			return empty, vErr
		}
		if !ok {
			continue
		}
		c := candidates[idx]

		// Prefer the porcelain branch or directory name for a human-readable, single-segment filter name
		// without spawning per-worktree `git status` during resolution.
		label := strings.TrimSpace(c.wt.Branch)
		if label == "" {
			label = filepath.Base(c.wt.Path)
		}
		wtRef := domain.ProjectRef{
			Name:          uniqueWorktreeFilterName(c.parent.Name, label, usedNames),
			CanonicalPath: c.wt.Path,
			Kind:          domain.ProjectKindWorktree,
		}

		parentKey := projectBindingKey(c.parent)
		entry := resolvedWorktree{ref: wtRef, parent: c.parent}
		res.byParentKey[parentKey] = append(res.byParentKey[parentKey], entry)
		res.parentByChild[wtRef.CanonicalPath] = c.parent
		res.allRefs = append(res.allRefs, wtRef)
	}
	return res, nil
}

type worktreeToolSignals struct {
	ownedPaths    []string
	ensureOutputs []string
	freshOutputs  []string
}

func isToolCallSucceeded(payload domain.ToolCallEventPayload) bool {
	if payload.Status != domain.ToolCallStatusCompleted {
		return false
	}
	return payload.ExitCode == nil || *payload.ExitCode == 0
}

func extractWorktreeToolSignals(events []domain.StreamEvent) worktreeToolSignals {
	var sig worktreeToolSignals
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindToolCall || len(ev.PayloadJSON) == 0 {
			continue
		}
		var payload domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &payload) != nil {
			continue
		}
		switch payload.Category {
		case domain.ToolCallCategoryWrite, domain.ToolCallCategoryEdit:
			if cwd := strings.TrimSpace(payload.Cwd); cwd != "" {
				sig.ownedPaths = append(sig.ownedPaths, cwd)
			}
			targetPaths, parsedJSON := extractWriteTargetPaths(payload.RawArguments)
			sig.ownedPaths = append(sig.ownedPaths, targetPaths...)
			if !parsedJSON {
				// Large write/edit calls may have truncated RawArguments JSON; recover
				// target path fields from the unclipped prefix and/or Summary fallback.
				sig.ownedPaths = append(sig.ownedPaths, extractClippedJSONTargetPaths(payload.RawArguments)...)
				sig.ownedPaths = append(sig.ownedPaths, extractWriteSummaryPaths(payload.Summary)...)
			}

		case domain.ToolCallCategoryBash:
			if cwd := strings.TrimSpace(payload.Cwd); cwd != "" {
				sig.ownedPaths = append(sig.ownedPaths, cwd)
			}
			cmd, argCwd := extractBashCommandAndCwd(payload.RawArguments, payload.Summary)
			if argCwd != "" {
				sig.ownedPaths = append(sig.ownedPaths, argCwd)
			}
			succeeded := isToolCallSucceeded(payload)
			isEnsure, isReadOnlyOrListing := inspectBashCommandForWorktrees(cmd, succeeded, &sig, 0)
			if out := strings.TrimSpace(payload.Output); out != "" && succeeded {
				switch {
				case isEnsure:
					sig.ensureOutputs = append(sig.ensureOutputs, out)
				case !isReadOnlyOrListing:
					sig.freshOutputs = append(sig.freshOutputs, out)
				}
			}

		case domain.ToolCallCategoryOther:
			switch strings.ToLower(strings.TrimSpace(payload.Name)) {
			case "ensure_task_repo":
				if isToolCallSucceeded(payload) {
					if out := strings.TrimSpace(payload.Output); out != "" {
						sig.ensureOutputs = append(sig.ensureOutputs, out)
					}
				}
			case "checkpoint_commit":
				sig.ownedPaths = append(sig.ownedPaths, extractJSONStringFields(payload.RawArguments, "repo")...)
			}
		}
	}
	return sig
}

func extractWriteTargetPaths(rawArgs string) ([]string, bool) {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" || trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]any
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return nil, false
	}
	var paths []string
	collectTargetPathFields(obj, &paths)
	for _, listKey := range []string{"changes", "Changes", "files", "Files", "edits", "Edits"} {
		items, ok := obj[listKey].([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				collectTargetPathFields(m, &paths)
			}
		}
	}
	return paths, true
}

func collectTargetPathFields(obj map[string]any, out *[]string) {
	for k, v := range obj {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			continue
		}
		switch strings.ToLower(k) {
		case "path", "file_path", "filepath", "targetfile", "target_file",
			"destination", "dest", "new_path", "newpath", "old_path", "oldpath":
			*out = append(*out, s)
		}
	}
}

func extractClippedJSONTargetPaths(rawArgs string) []string {
	return extractJSONStringFields(
		rawArgs,
		"path", "file_path", "filepath", "targetfile", "target_file",
		"destination", "dest", "new_path", "newpath", "old_path", "oldpath",
	)
}

func extractWriteSummaryPaths(summary string) []string {
	trimmed := strings.TrimSpace(summary)
	if trimmed == "" {
		return nil
	}
	for _, prefix := range []string{"File ", "Edit ", "Write ", "Update ", "Create ", "Delete "} {
		if strings.HasPrefix(trimmed, prefix) {
			trimmed = strings.TrimSpace(trimmed[len(prefix):])
			break
		}
	}
	parts := strings.Split(trimmed, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// extractJSONStringFields extracts string values for matching JSON keys even inside
// heredoc bodies, shell-wrapped JSON, or clipped RawArguments payloads.
func extractJSONStringFields(text string, wantedKeys ...string) []string {
	if strings.TrimSpace(text) == "" || len(wantedKeys) == 0 {
		return nil
	}
	want := make(map[string]struct{}, len(wantedKeys))
	for _, k := range wantedKeys {
		want[strings.ToLower(k)] = struct{}{}
	}
	var out []string
	for i := 0; i < len(text); i++ {
		if text[i] != '"' {
			continue
		}
		key, nextIdx, ok, eof := readJSONStringLiteral(text, i)
		if eof {
			break
		}
		if !ok {
			i = nextIdx - 1
			continue
		}
		i = nextIdx - 1
		if _, match := want[strings.ToLower(key)]; !match {
			continue
		}
		j := nextIdx
		for j < len(text) && isASCIIWhitespace(text[j]) {
			j++
		}
		if j >= len(text) || text[j] != ':' {
			continue
		}
		j++
		for j < len(text) && isASCIIWhitespace(text[j]) {
			j++
		}
		if j >= len(text) || text[j] != '"' {
			continue
		}
		val, endIdx, ok, eof := readJSONStringLiteral(text, j)
		if eof {
			break
		}
		if !ok {
			i = endIdx - 1
			continue
		}
		if strings.TrimSpace(val) != "" {
			out = append(out, val)
		}
		i = endIdx - 1
	}
	return out
}

func readJSONStringLiteral(s string, start int) (decoded string, nextIdx int, ok bool, eof bool) {
	if start >= len(s) || s[start] != '"' {
		return "", start, false, false
	}
	escaped := false
	for i := start + 1; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '"' {
			if err := json.Unmarshal([]byte(s[start:i+1]), &decoded); err != nil {
				// Step back onto the closing quote so it can still open a following JSON string
				// without re-scanning the interior bytes (strictly linear overall).
				return "", i, false, false
			}
			return decoded, i + 1, true, false
		}
	}
	return "", len(s), false, true
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func extractBashCommandAndCwd(rawArgs, summary string) (cmd, cwd string) {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed != "" && trimmed[0] == '{' {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			for k, v := range obj {
				s, ok := v.(string)
				if !ok || strings.TrimSpace(s) == "" {
					continue
				}
				switch strings.ToLower(k) {
				case "commandline", "command", "cmd", "script":
					if cmd == "" {
						cmd = s
					}
				case "cwd", "workdir", "working_directory":
					if cwd == "" {
						cwd = s
					}
				}
			}
		}
	}
	if cmd == "" {
		cmd = strings.TrimSpace(summary)
	}
	return cmd, strings.TrimSpace(cwd)
}

// inspectBashCommandForWorktrees parses shell segments for explicit worktree ownership
// signals (cd/pushd, git worktree add, mutating git -C, agent-kit task ensure/commit)
// and reports whether the command is `agent-kit task ensure` or a read-only/listing command.
func inspectBashCommandForWorktrees(cmd string, succeeded bool, sig *worktreeToolSignals, depth int) (isEnsure, isReadOnlyOrListing bool) {
	if strings.TrimSpace(cmd) == "" || depth > 2 {
		return false, false
	}
	type cdTarget struct {
		path          string
		firstNonSetup bool
	}
	segments := splitShellCommandSegments(cmd)
	allReadOnly := len(segments) > 0
	var (
		cdTargets    []cdTarget
		seenNonSetup bool
	)
	for _, segTokens := range segments {
		tokens := skipLeadingShellEnvAndWrappers(segTokens)
		if len(tokens) == 0 {
			continue
		}
		bin := filepath.Base(tokens[0])
		switch bin {
		case "export", "unset", "set", "true", ":":
			// Shell env/setup statements (e.g. `export PATH=...; <cmd>`) do not confer
			// ownership and do not turn a following read-only command into a mutator.

		case "false":
			// Always exits non-zero without mutating anything; counts as a non-setup
			// segment so a short-circuited trailing `cd` cannot claim ownership.
			seenNonSetup = true

		case "sh", "bash", "zsh", "dash":
			seenNonSetup = true
			if inner, ok := extractShellDashCCommand(tokens[1:]); ok {
				innerEnsure, innerReadOnly := inspectBashCommandForWorktrees(inner, succeeded, sig, depth+1)
				if innerEnsure {
					isEnsure = true
				}
				if !innerReadOnly {
					allReadOnly = false
				}
			} else {
				allReadOnly = false
			}

		case "cd", "pushd":
			if target := firstDirArg(tokens[1:]); target != "" {
				cdTargets = append(cdTargets, cdTarget{path: target, firstNonSetup: !seenNonSetup})
			}
			seenNonSetup = true

		case "agent-kit":
			seenNonSetup = true
			if len(tokens) >= 3 && tokens[1] == "task" {
				switch tokens[2] {
				case "ensure":
					isEnsure = true
					allReadOnly = false
				case "commit":
					allReadOnly = false
					// Extract `"repo"` from the full command text to handle inline JSON,
					// stdin heredocs (`agent-kit task commit - <<'JSON'`), and piped JSON.
					sig.ownedPaths = append(sig.ownedPaths, extractJSONStringFields(cmd, "repo")...)
				case "status", "current":
					// Read-only listing: keep allReadOnly as-is.
				default:
					allReadOnly = false
				}
			} else {
				allReadOnly = false
			}

		case "git":
			seenNonSetup = true
			dir, subcmd, nextArgs := parseGitCommand(tokens[1:])
			switch {
			case subcmd == "worktree" && len(nextArgs) > 0 && nextArgs[0] == "add":
				allReadOnly = false
				if succeeded {
					if wtPath := gitWorktreeAddPath(nextArgs[1:]); wtPath != "" {
						sig.ownedPaths = append(sig.ownedPaths, wtPath)
					}
				}
			case subcmd == "worktree" && len(nextArgs) > 0 && nextArgs[0] == "list":
				// Read-only listing.
			case isMutatingGitSubcommand(subcmd):
				allReadOnly = false
				if dir != "" {
					sig.ownedPaths = append(sig.ownedPaths, dir)
				}
			case isReadOnlyGitSubcommand(subcmd):
				// Read-only git inspection (log, show, diff, status, rev-parse, etc.).
			default:
				allReadOnly = false
			}

		case "cat", "head", "tail", "less", "more", "rg", "grep", "egrep", "fgrep",
			"find", "fd", "ls", "stat", "wc", "file", "which", "echo", "printf",
			"sqlite3", "curl", "jq", "sed", "awk":
			// Read-only / inspection utilities never grant worktree ownership via stdout.
			seenNonSetup = true

		default:
			seenNonSetup = true
			allReadOnly = false
		}
	}
	if !allReadOnly {
		for _, target := range cdTargets {
			if succeeded || target.firstNonSetup {
				sig.ownedPaths = append(sig.ownedPaths, target.path)
			}
		}
	}
	return isEnsure, allReadOnly
}

// splitShellCommandSegments performs a single quote/escape-aware pass splitting a
// shell command on unquoted `;`, `&&`, `||`, `|`, and `\n` into tokenized segments.
func splitShellCommandSegments(cmd string) [][]string {
	var (
		out      [][]string
		tokens   []string
		tokBuf   strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
		hasToken bool
	)
	flushToken := func() {
		if hasToken {
			tokens = append(tokens, tokBuf.String())
			tokBuf.Reset()
			hasToken = false
		}
	}
	flushSegment := func() {
		flushToken()
		if len(tokens) > 0 {
			out = append(out, tokens)
		}
		tokens = nil
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			tokBuf.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if ch == '\\' && !inSingle {
			escaped = true
			hasToken = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			hasToken = true
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			hasToken = true
			continue
		}
		if !inSingle && !inDouble {
			if ch == '#' && !hasToken {
				for i+1 < len(cmd) && cmd[i+1] != '\n' {
					i++
				}
				continue
			}
			if ch == '\n' || ch == ';' {
				flushSegment()
				continue
			}
			if (ch == '&' || ch == '|') && i+1 < len(cmd) && cmd[i+1] == ch {
				flushSegment()
				i++
				continue
			}
			if ch == '|' {
				flushSegment()
				continue
			}
			if ch == ' ' || ch == '\t' || ch == '\r' {
				flushToken()
				continue
			}
		}
		tokBuf.WriteByte(ch)
		hasToken = true
	}
	flushSegment()
	return out
}

func extractShellDashCCommand(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return "", false
		}
		if len(a) < 2 || (a[0] != '-' && a[0] != '+') {
			return "", false
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		if a[0] == '-' && strings.ContainsRune(a[1:], 'c') {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
		if strings.ContainsRune(a[1:], 'o') {
			i++
		}
	}
	return "", false
}

func gitWorktreeAddPath(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case a == "-b" || a == "-B" || a == "--reason":
			i++
		case strings.HasPrefix(a, "-"):
			continue
		default:
			return a
		}
	}
	return ""
}

func skipLeadingShellEnvAndWrappers(tokens []string) []string {
	for len(tokens) > 0 {
		t := tokens[0]
		if isShellEnvAssignment(t) || t == "env" {
			tokens = tokens[1:]
			continue
		}
		break
	}
	return tokens
}

func isShellEnvAssignment(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isIdent := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !isIdent {
			return false
		}
	}
	return true
}

func firstDirArg(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

func parseGitCommand(args []string) (dir, subcmd string, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C":
			if i+1 < len(args) {
				dir = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			dir = a[2:]
		case a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace" || a == "--super-prefix":
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(a, "-"):
			continue
		default:
			return dir, a, args[i+1:]
		}
	}
	return dir, "", nil
}

func isMutatingGitSubcommand(subcmd string) bool {
	switch subcmd {
	case "add", "am", "apply", "bisect", "checkout", "cherry-pick", "clean",
		"commit", "fetch", "merge", "mv", "pull", "push", "rebase", "reset",
		"restore", "revert", "rm", "stash", "switch", "tag":
		return true
	default:
		return false
	}
}

func isReadOnlyGitSubcommand(subcmd string) bool {
	switch subcmd {
	case "branch", "cat-file", "describe", "diff", "for-each-ref", "grep",
		"log", "ls-files", "ls-tree", "merge-base", "name-rev", "reflog",
		"rev-list", "rev-parse", "shortlog", "show", "status", "symbolic-ref":
		return true
	default:
		return false
	}
}

// parseEnsureOutputWorktree extracts the confirmed worktree path from an
// `agent-kit task ensure` / Pi `ensure_task_repo` output, handling raw JSON,
// `agy` stdout prefixes ("Command exited with code 0.\n\nCommand output:\n{...}"),
// and Pi JSON envelopes (`{"content":[{"type":"text","text":"..."}]}` / `{"details":...}`).
// Only explicit allowlisted success statuses return a worktree path.
func parseEnsureOutputWorktree(out string) string {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return ""
	}
	// 1. Direct JSON object or Pi envelope (`details` / `content[].text`).
	if wt, ok := extractAllowlistedEnsureWorktree(trimmed); ok {
		return wt
	}
	// 2. Embedded JSON after `agy` / shell framing prefix (e.g. "Command output:\n{...}").
	for idx := strings.IndexByte(trimmed, '{'); idx >= 0; {
		if wt, ok := extractAllowlistedEnsureWorktree(trimmed[idx:]); ok {
			return wt
		}
		next := strings.IndexByte(trimmed[idx+1:], '{')
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return ""
}

func extractAllowlistedEnsureWorktree(raw string) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return "", false
	}
	if status, ok := obj["status"].(string); ok {
		if isAllowedEnsureStatus(status) {
			if wt, ok := obj["worktree"].(string); ok && strings.TrimSpace(wt) != "" {
				return strings.TrimSpace(wt), true
			}
		}
		return "", true
	}
	// Pi native tool output envelope: {"details": {"status": ..., "worktree": ...}}
	// or {"content": [{"type": "text", "text": "{...}"}]}.
	if details, ok := obj["details"].(map[string]any); ok {
		if status, ok := details["status"].(string); ok {
			if isAllowedEnsureStatus(status) {
				if wt, ok := details["worktree"].(string); ok && strings.TrimSpace(wt) != "" {
					return strings.TrimSpace(wt), true
				}
			}
			return "", true
		}
	}
	if content, ok := obj["content"].([]any); ok {
		for _, item := range content {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := m["text"].(string); ok && strings.TrimSpace(text) != "" {
				if wt := parseEnsureOutputWorktree(text); wt != "" {
					return wt, true
				}
			}
		}
	}
	return "", false
}

func isAllowedEnsureStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "created", "created_from_remote", "reused", "attached", "ok":
		return true
	default:
		return false
	}
}

func anyOwnedPathMatches(paths, needles []string) bool {
	for _, p := range paths {
		if isOwnedPathMatch(p, needles) {
			return true
		}
	}
	return false
}

func isOwnedPathMatch(rawPath string, needles []string) bool {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(trimmed, "\\", "/")))
	for _, needle := range needles {
		if clean == needle || strings.HasPrefix(clean, needle+"/") {
			return true
		}
	}
	return false
}

func worktreePathNeedles(parentRoot, wtPath string) []string {
	cleanWT := filepath.ToSlash(filepath.Clean(wtPath))
	if cleanWT == "" || cleanWT == "." || cleanWT == "/" {
		return nil
	}
	needles := []string{cleanWT}
	if strings.TrimSpace(parentRoot) != "" {
		if rel, err := filepath.Rel(filepath.Clean(parentRoot), filepath.Clean(wtPath)); err == nil {
			relSlash := filepath.ToSlash(filepath.Clean(rel))
			if relSlash != "" && relSlash != "." && relSlash != ".." && relSlash != cleanWT {
				needles = append(needles, relSlash)
			}
		}
	}
	return needles
}

func textMentionsAnyNeedle(normalizedText string, needles []string) bool {
	for _, needle := range needles {
		if containsPathAtBoundary(normalizedText, needle) {
			return true
		}
	}
	return false
}

func containsPathAtBoundary(haystack, needle string) bool {
	if needle == "" || len(needle) > len(haystack) {
		return false
	}
	start := 0
	for {
		idx := strings.Index(haystack[start:], needle)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(needle)
		leftOK := pos == 0 || isPathBoundaryBefore(haystack[pos-1])
		rightOK := end == len(haystack) || isPathBoundaryAfter(haystack[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isPathBoundaryBefore(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '"', '\'', '=', ':', '(', '[', '{', ',':
		return true
	default:
		return false
	}
}

func isPathBoundaryAfter(b byte) bool {
	switch b {
	case '/', ' ', '\t', '\n', '\r', '"', '\'', ')', ']', '}', ',', ':', ';':
		return true
	default:
		return false
	}
}

func uniqueWorktreeFilterName(parentName, label string, used map[string]struct{}) string {
	sanitized := strings.NewReplacer("/", "-", "\\", "-", " ", "-", ":", "-").Replace(strings.TrimSpace(label))
	sanitized = strings.Trim(sanitized, "-")
	if sanitized == "" {
		sanitized = "worktree"
	}
	base := fmt.Sprintf("%s@%s", parentName, sanitized)
	if _, exists := used[base]; !exists {
		used[base] = struct{}{}
		return base
	}
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d", base, n)
		if _, exists := used[candidate]; !exists {
			used[candidate] = struct{}{}
			return candidate
		}
	}
}
