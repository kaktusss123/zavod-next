package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type linkedWorktreeInspector interface {
	ListLinkedWorktrees(ctx context.Context, p domain.ProjectRef) ([]domain.WorkspaceWorktreeStatus, error)
	InspectWorktree(ctx context.Context, wt domain.ProjectRef, baseBranch string) domain.WorkspaceWorktreeStatus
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

func (e *Engine) resolveSessionWorktrees(
	ctx context.Context,
	sessionID string,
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

	type candidateGroup struct {
		parent     domain.ProjectRef
		candidates []domain.WorkspaceWorktreeStatus
	}
	var groups []candidateGroup
	totalCandidates := 0
	for _, p := range projects {
		if p.Kind != domain.ProjectKindRepo {
			continue
		}
		wts, err := lwi.ListLinkedWorktrees(ctx, p)
		if err != nil {
			return empty, err
		}
		filtered := make([]domain.WorkspaceWorktreeStatus, 0, len(wts))
		for _, wt := range wts {
			cleanPath := filepath.Clean(wt.Path)
			if _, attached := attachedPaths[cleanPath]; attached {
				continue
			}
			wt.Path = cleanPath
			filtered = append(filtered, wt)
		}
		if len(filtered) > 0 {
			groups = append(groups, candidateGroup{parent: p, candidates: filtered})
			totalCandidates += len(filtered)
		}
	}
	if totalCandidates == 0 {
		return empty, nil
	}

	events, _, err := e.store.ReadEventsAfter(ctx, sessionID, 0, 0)
	if err != nil {
		return empty, err
	}
	texts := extractToolCallSearchTexts(events)
	if len(texts) == 0 {
		return empty, nil
	}

	res := sessionWorktreeResolution{
		byParentKey:   make(map[string][]resolvedWorktree, len(groups)),
		parentByChild: make(map[string]domain.ProjectRef, totalCandidates),
	}
	seenMatched := make(map[string]struct{}, totalCandidates)

	for _, g := range groups {
		parentKey := projectBindingKey(g.parent)
		for _, wt := range g.candidates {
			if _, dup := seenMatched[wt.Path]; dup {
				continue
			}
			needles := worktreePathNeedles(g.parent.CanonicalPath, wt.Path)
			if !anyTextMentionsPath(texts, needles) {
				continue
			}
			seenMatched[wt.Path] = struct{}{}

			// Prefer the porcelain branch or directory name for a human-readable, single-segment filter name
			// without spawning per-worktree `git status` during resolution.
			label := strings.TrimSpace(wt.Branch)
			if label == "" {
				label = filepath.Base(wt.Path)
			}
			wtRef := domain.ProjectRef{
				Name:          uniqueWorktreeFilterName(g.parent.Name, label, usedNames),
				CanonicalPath: wt.Path,
				Kind:          domain.ProjectKindWorktree,
			}

			entry := resolvedWorktree{ref: wtRef, parent: g.parent}
			res.byParentKey[parentKey] = append(res.byParentKey[parentKey], entry)
			res.parentByChild[wtRef.CanonicalPath] = g.parent
			res.allRefs = append(res.allRefs, wtRef)
		}
	}
	return res, nil
}

func extractToolCallSearchTexts(events []domain.StreamEvent) []string {
	var texts []string
	for _, ev := range events {
		if ev.Kind != domain.StreamEventKindToolCall || len(ev.PayloadJSON) == 0 {
			continue
		}
		var payload domain.ToolCallEventPayload
		if json.Unmarshal(ev.PayloadJSON, &payload) != nil {
			continue
		}
		for _, s := range []string{payload.Cwd, payload.Summary, payload.RawArguments, payload.Output} {
			if strings.TrimSpace(s) != "" {
				texts = append(texts, s)
			}
		}
	}
	return texts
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
		for _, needle := range needles {
			if containsPathAtBoundary(normalized, needle) {
				return true
			}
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
