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
		activeTexts, outputTexts := extractToolCallSearchTexts(events)
		if len(outputTexts) > 0 {
			// Output text may contain multi-worktree listings (`git worktree list`,
			// `agent-kit task status`). Only accept an output-only match when that single
			// output names exactly one candidate worktree AND that worktree was created
			// during this session (absorbing coarse filesystem mtime granularity).
			var minOutputModTime time.Time
			if !sessionCreatedAt.IsZero() {
				minOutputModTime = sessionCreatedAt.Add(-worktreeCreationClockSlack)
			}
			for _, out := range outputTexts {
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
		if len(activeTexts) > 0 {
			for _, c := range candidates {
				if _, already := matchedPaths[c.wt.Path]; already {
					continue
				}
				if anyTextMentionsPath(activeTexts, c.needles) {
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
			(maxSeq == cur.scannedSeq && len(nextKnown) >= len(cur.knownCandidates)) {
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

func extractToolCallSearchTexts(events []domain.StreamEvent) (activeTexts, outputTexts []string) {
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindToolCall || len(ev.PayloadJSON) == 0 {
			continue
		}
		var payload domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &payload) != nil {
			continue
		}
		for _, s := range []string{payload.Cwd, payload.Summary, payload.RawArguments} {
			if strings.TrimSpace(s) != "" {
				activeTexts = append(activeTexts, s)
			}
		}
		if strings.TrimSpace(payload.Output) != "" {
			outputTexts = append(outputTexts, payload.Output)
		}
	}
	return activeTexts, outputTexts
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
