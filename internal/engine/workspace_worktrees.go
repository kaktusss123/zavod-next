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

type sessionWorktreeCreator interface {
	CreateSessionWorktrees(ctx context.Context, sessionDir string, projects []domain.ProjectRef, branch string) ([]domain.ProjectRef, func(), error)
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
		parent  domain.ProjectRef
		wt      domain.WorkspaceWorktreeStatus
		needles []string
	}
	var candidates []worktreeCandidate
	seenCandidate := make(map[string]struct{})
	for _, p := range projects {
		if p.Kind != domain.ProjectKindRepo {
			continue
		}
		wts, err := lwi.ListLinkedWorktrees(ctx, p)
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
				parent:  p,
				wt:      wt,
				needles: needles,
			})
		}
	}
	if len(candidates) == 0 {
		return empty, nil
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
					if textMentionsAnyNeedle(normalized, c.needles) {
						matchIdx = idx
						matchCount++
						if matchCount > 1 {
							break
						}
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

		// 2. Explicit `agent-kit task ensure` outputs (including reused existing worktrees).
		for _, out := range signals.ensureOutputs {
			if wtPath, parsed := parseEnsureOutputWorktree(out); parsed {
				if wtPath != "" {
					for _, c := range candidates {
						if isOwnedPathMatch(wtPath, c.needles) {
							matchedPaths[c.wt.Path] = struct{}{}
						}
					}
				}
				continue
			}
			normalized := strings.ReplaceAll(out, "\\", "/")
			matchIdx := -1
			matchCount := 0
			for idx, c := range candidates {
				if textMentionsAnyNeedle(normalized, c.needles) {
					matchIdx = idx
					matchCount++
					if matchCount > 1 {
						break
					}
				}
			}
			if matchCount == 1 {
				matchedPaths[candidates[matchIdx].wt.Path] = struct{}{}
			}
		}

		// 3. Direct target paths (write/edit targets, bash/write/edit cwd, cd/pushd, mutating git -C)
		//    and explicit worktree-owning commands (`git worktree add`, `agent-kit task commit`).
		if len(signals.ownedPaths) > 0 || len(signals.ownedCommands) > 0 {
			for _, c := range candidates {
				if _, already := matchedPaths[c.wt.Path]; already {
					continue
				}
				if anyOwnedPathMatches(signals.ownedPaths, c.needles) || anyTextMentionsPath(signals.ownedCommands, c.needles) {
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

	for _, c := range candidates {
		if _, matched := matchedPaths[c.wt.Path]; !matched {
			continue
		}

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
	ownedCommands []string
	ensureOutputs []string
	freshOutputs  []string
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
			if !parsedJSON && strings.TrimSpace(payload.RawArguments) == "" {
				if summary := strings.TrimSpace(payload.Summary); summary != "" {
					sig.ownedPaths = append(sig.ownedPaths, summary)
				}
			}

		case domain.ToolCallCategoryBash:
			if cwd := strings.TrimSpace(payload.Cwd); cwd != "" {
				sig.ownedPaths = append(sig.ownedPaths, cwd)
			}
			cmd, argCwd := extractBashCommandAndCwd(payload.RawArguments, payload.Summary)
			if argCwd != "" {
				sig.ownedPaths = append(sig.ownedPaths, argCwd)
			}
			isEnsure, isReadOnlyOrListing := inspectBashCommandForWorktrees(cmd, &sig)
			if out := strings.TrimSpace(payload.Output); out != "" && payload.Status != domain.ToolCallStatusFailed {
				switch {
				case isEnsure:
					sig.ensureOutputs = append(sig.ensureOutputs, out)
				case !isReadOnlyOrListing:
					sig.freshOutputs = append(sig.freshOutputs, out)
				}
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
func inspectBashCommandForWorktrees(cmd string, sig *worktreeToolSignals) (isEnsure, isReadOnlyOrListing bool) {
	if strings.TrimSpace(cmd) == "" {
		return false, false
	}
	segments := splitShellSegments(cmd)
	allReadOnly := len(segments) > 0
	for _, seg := range segments {
		tokens := tokenizeShellWords(seg)
		tokens = skipLeadingShellEnvAndWrappers(tokens)
		if len(tokens) == 0 {
			continue
		}
		bin := filepath.Base(tokens[0])
		switch bin {
		case "cd", "pushd":
			allReadOnly = false
			if target := firstDirArg(tokens[1:]); target != "" {
				sig.ownedPaths = append(sig.ownedPaths, target)
			}

		case "agent-kit":
			if len(tokens) >= 3 && tokens[1] == "task" {
				switch tokens[2] {
				case "ensure":
					isEnsure = true
					allReadOnly = false
					sig.ownedCommands = append(sig.ownedCommands, seg)
				case "commit":
					allReadOnly = false
					sig.ownedCommands = append(sig.ownedCommands, seg)
				case "status", "current":
					// Read-only listing: keep allReadOnly as-is.
				default:
					allReadOnly = false
				}
			} else {
				allReadOnly = false
			}

		case "git":
			dir, subcmd, nextArgs := parseGitCommand(tokens[1:])
			switch {
			case subcmd == "worktree" && len(nextArgs) > 0 && nextArgs[0] == "add":
				allReadOnly = false
				sig.ownedCommands = append(sig.ownedCommands, seg)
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

		default:
			allReadOnly = false
		}
	}
	return isEnsure, allReadOnly
}

func splitShellSegments(cmd string) []string {
	var (
		out      []string
		cur      strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
	)
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && !inSingle {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if ch == '\n' || ch == ';' {
				flush()
				continue
			}
			if (ch == '&' || ch == '|') && i+1 < len(cmd) && cmd[i+1] == ch {
				flush()
				i++
				continue
			}
			if ch == '|' {
				flush()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	flush()
	return out
}

func tokenizeShellWords(seg string) []string {
	var (
		tokens   []string
		cur      strings.Builder
		inSingle bool
		inDouble bool
		escaped  bool
		hasToken bool
	)
	flush := func() {
		if hasToken {
			tokens = append(tokens, cur.String())
			cur.Reset()
			hasToken = false
		}
	}
	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if escaped {
			cur.WriteByte(ch)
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
		if !inSingle && !inDouble && (ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n') {
			flush()
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	flush()
	return tokens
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

func parseEnsureOutputWorktree(out string) (string, bool) {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" || trimmed[0] != '{' {
		return "", false
	}
	var payload struct {
		Status   string `json:"status"`
		Worktree string `json:"worktree"`
	}
	if json.Unmarshal([]byte(trimmed), &payload) != nil {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(payload.Status)) {
	case "error", "blocked", "refused", "base_selection_required", "remote_selection_required", "branch_in_use":
		return "", true
	}
	return strings.TrimSpace(payload.Worktree), true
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

func anyTextMentionsPath(texts, needles []string) bool {
	for _, text := range texts {
		normalized := strings.ReplaceAll(text, "\\", "/")
		if textMentionsAnyNeedle(normalized, needles) {
			return true
		}
	}
	return false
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
