package atlassian

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	maxLookupProjectProbes = 8
	maxLookupProbeWorkers  = 5
	lookupMineTargetSlots  = 6
	recentProjectsTTL      = 10 * time.Minute
)

var numericIssuePattern = regexp.MustCompile(`^#?([1-9][0-9]{0,9})$`)

// LookupJiraIssues resolves issues for the interactive Jira picker using the
// same connection pinning, scope enforcement, and credential checks as MCP.
// The supplied site is a precondition, never a destination.
func (s *Service) LookupJiraIssues(ctx context.Context, req domain.JiraLookup) (domain.JiraLookupResult, error) {
	var out domain.JiraLookupResult
	text := strings.TrimSpace(req.Query)
	if req.Site == "" || len(text) > 4096 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return out, domain.ErrBadRequest
	}

	var directKey string
	switch {
	case text == "":
	case strings.Contains(text, "://") || strings.HasPrefix(text, "//"):
		directKey = jiraURLKey(req.Site, text)
		if domain.JiraProjectKey(directKey) == "" {
			return out, domain.ErrBadRequest
		}
	case domain.JiraProjectKey(strings.ToUpper(text)) != "":
		directKey = strings.ToUpper(text)
	case len(text) > 512:
		return out, domain.ErrBadRequest
	}

	s.mu.Lock()
	c, err := s.load(jira)
	s.mu.Unlock()
	if err != nil {
		return out, mapLookupError(errStorage)
	}
	if c == nil || req.Site != c.BaseURL || req.CloudID != c.CloudID {
		return out, mapLookupError(errRevoked)
	}

	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	switch {
	case text == "":
		res, err := s.myOpenIssues(ctx, c, cursor{})
		if err != nil {
			return out, mapLookupError(err)
		}
		c.recordMyProjects(res.Items)
		out.Issues = make([]domain.JiraIssue, 0, len(res.Items))
		out.Truncated = res.NextCursor != ""
		for _, item := range res.Items {
			out.Issues = append(out.Issues, toLookupIssue(item, true, false))
		}
	case directKey != "":
		res, err := s.issue(ctx, c, Query{
			Operation:   JiraIssue,
			Key:         directKey,
			maxChunk:    maxPreviewChunk,
			previewOnly: true,
		}, cursor{})
		if err != nil {
			return out, mapLookupError(err)
		}
		out.Issues = make([]domain.JiraIssue, 0, len(res.Items))
		out.Truncated = res.NextCursor != ""
		for _, item := range res.Items {
			out.Issues = append(out.Issues, toLookupIssue(item, c.isAssignedToSelf(item), true))
		}
	default:
		if m := numericIssuePattern.FindStringSubmatch(text); m != nil {
			out, err = s.lookupByNumber(ctx, c, m[1])
		} else {
			out, err = s.lookupByText(ctx, c, text)
		}
		if err != nil {
			return out, mapLookupError(err)
		}
	}

	if err := s.verifyLookupResult(c, out); err != nil {
		return domain.JiraLookupResult{}, mapLookupError(err)
	}
	return out, nil
}

func mapLookupError(err error) error {
	switch {
	case errors.Is(err, errBadQuery), errors.Is(err, errAmbiguousOR):
		return domain.ErrBadRequest
	case errors.Is(err, errCredentials), errors.Is(err, errRevoked), errors.Is(err, errStorage):
		// A Jira login failure must not invalidate the browser's Zavod session.
		return domain.ErrConflict
	case errors.Is(err, errUnavailable):
		return domain.ErrNotFound
	default:
		return err
	}
}

func (s *Service) verifyLookupResult(c *connection, out domain.JiraLookupResult) error {
	encoded, err := json.Marshal(out)
	if err != nil || len(encoded) > maxResultBytes {
		return errResultTooLarge
	}
	quoted, _ := json.Marshal(c.Token)
	if bytes.Contains(encoded, quoted[1:len(quoted)-1]) || c.containsCredential(string(encoded)) {
		return errMalformed
	}
	if !s.current(c) {
		return errRevoked
	}
	return nil
}

func toLookupIssue(item Item, mine, includeDesc bool) domain.JiraIssue {
	issue := domain.JiraIssue{
		Key:            item.Key,
		Title:          item.Title,
		URL:            item.URL,
		Status:         item.Status,
		StatusCategory: item.StatusCategory,
		Assignee:       item.Assignee,
		Mine:           mine,
	}
	if includeDesc {
		body := item.Body
		issue.Description = &body
	}
	return issue
}

func (c *connection) isAssignedToSelf(item Item) bool {
	c.selfMu.Lock()
	accountID := c.SelfAccountID
	username := c.SelfUsername
	account := c.Account
	c.selfMu.Unlock()

	if c.Edition == cloud && accountID != "" && item.assigneeAccountID != "" {
		return item.assigneeAccountID == accountID
	}
	if c.Edition == datacenter && username != "" {
		if item.assigneeName != "" && strings.EqualFold(item.assigneeName, username) {
			return true
		}
		if item.assigneeKey != "" && strings.EqualFold(item.assigneeKey, username) {
			return true
		}
		if item.assigneeName != "" || item.assigneeKey != "" {
			return false
		}
	}
	return account != "" && item.Assignee != "" && strings.EqualFold(strings.TrimSpace(item.Assignee), strings.TrimSpace(account))
}

func (c *connection) recordMyProjects(items []Item) {
	if len(items) == 0 {
		return
	}
	c.selfMu.Lock()
	defer c.selfMu.Unlock()
	merged := make([]string, 0, maxLookupProjectProbes)
	seen := make(map[string]struct{}, maxLookupProjectProbes)
	add := func(proj string) {
		proj = strings.ToUpper(strings.TrimSpace(proj))
		if proj == "" || !c.allows(proj) || len(merged) >= maxLookupProjectProbes {
			return
		}
		if _, dup := seen[proj]; dup {
			return
		}
		seen[proj] = struct{}{}
		merged = append(merged, proj)
	}
	for _, item := range items {
		add(domain.JiraProjectKey(strings.ToUpper(item.Key)))
	}
	for _, proj := range c.myProjects {
		add(proj)
	}
	c.myProjects = merged
}

func (c *connection) knownUserProjects() []string {
	c.selfMu.Lock()
	my := slices.Clone(c.myProjects)
	recent := slices.Clone(c.recentProjects)
	c.selfMu.Unlock()
	var preferred []string
	if c.DefaultProject != "" {
		preferred = []string{c.DefaultProject}
	}
	return mergeProjectLists(c, preferred, my, recent)
}

func mergeProjectLists(c *connection, lists ...[]string) []string {
	out := make([]string, 0, maxLookupProjectProbes)
	seen := make(map[string]struct{}, maxLookupProjectProbes)
	for _, list := range lists {
		for _, raw := range list {
			proj := strings.ToUpper(strings.TrimSpace(raw))
			if proj == "" || proj == "*" || !c.allows(proj) {
				continue
			}
			if _, dup := seen[proj]; dup {
				continue
			}
			seen[proj] = struct{}{}
			out = append(out, proj)
			if len(out) >= maxLookupProjectProbes {
				return out
			}
		}
	}
	return out
}

func (s *Service) recentJiraProjects(ctx context.Context, c *connection) []string {
	c.selfMu.Lock()
	if !c.recentProjectsAt.IsZero() && time.Since(c.recentProjectsAt) < recentProjectsTTL {
		cached := slices.Clone(c.recentProjects)
		c.selfMu.Unlock()
		return cached
	}
	c.selfMu.Unlock()

	var raw []struct {
		Key string `json:"key"`
	}
	err := s.request(ctx, c, "/rest/api/2/project", url.Values{"recent": {"10"}}, nil, &raw)
	if err != nil {
		// Degrade quietly on 403/404 or transient errors without poisoning future lookups.
		return nil
	}
	keys := make([]string, 0, min(len(raw), maxLookupProjectProbes))
	for _, p := range raw {
		key := strings.ToUpper(strings.TrimSpace(p.Key))
		if key == "" || !scopeKey.MatchString(key) || !c.allows(key) || c.containsCredential(key) {
			continue
		}
		keys = append(keys, key)
	}
	keys = mergeProjectLists(c, keys)

	c.selfMu.Lock()
	c.recentProjects = keys
	c.recentProjectsAt = time.Now()
	c.selfMu.Unlock()
	return slices.Clone(keys)
}

func (s *Service) lookupCandidateProjects(ctx context.Context, c *connection) []string {
	c.selfMu.Lock()
	my := slices.Clone(c.myProjects)
	c.selfMu.Unlock()

	var preferred []string
	if c.DefaultProject != "" {
		preferred = []string{c.DefaultProject}
	}
	if c.Scope[0] != "*" {
		return mergeProjectLists(c, preferred, my, c.Scope)
	}
	recent := s.recentJiraProjects(ctx, c)
	if len(my) == 0 && len(recent) == 0 {
		// Cold node before any empty-query load: probe open issues once to learn user projects.
		if res, err := s.myOpenIssues(ctx, c, cursor{}); err == nil && len(res.Items) > 0 {
			c.recordMyProjects(res.Items)
			c.selfMu.Lock()
			my = slices.Clone(c.myProjects)
			c.selfMu.Unlock()
		}
	}
	return mergeProjectLists(c, preferred, my, recent)
}

func (s *Service) lookupByNumber(ctx context.Context, c *connection, digits string) (domain.JiraLookupResult, error) {
	projects := s.lookupCandidateProjects(ctx, c)
	if len(projects) > 0 {
		type probeResult struct {
			idx  int
			item Item
			ok   bool
			err  error
		}
		results := make([]probeResult, len(projects))
		sem := make(chan struct{}, maxLookupProbeWorkers)
		var wg sync.WaitGroup
		for i, proj := range projects {
			wg.Add(1)
			go func(idx int, key string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				item, err := s.getIssue(ctx, c, key, false, false)
				if err != nil {
					if errors.Is(err, errUnavailable) {
						return
					}
					results[idx] = probeResult{idx: idx, err: err}
					return
				}
				results[idx] = probeResult{idx: idx, item: item, ok: true}
			}(i, proj+"-"+digits)
		}
		wg.Wait()

		var hits []probeResult
		for _, r := range results {
			if r.err != nil {
				if errors.Is(r.err, errCredentials) || errors.Is(r.err, errRevoked) {
					return domain.JiraLookupResult{}, r.err
				}
				continue
			}
			if r.ok {
				hits = append(hits, r)
			}
		}
		if len(hits) > 0 {
			type rankedHit struct {
				issue domain.JiraIssue
				open  bool
				order int
			}
			// Deduplicate by canonical key: Jira returns HTTP 200 with the new key when
			// an issue was moved between two candidate projects (e.g. OLD-11442 -> NEW-11442).
			seenKeys := make(map[string]struct{}, len(hits))
			ranked := make([]rankedHit, 0, len(hits))
			for _, h := range hits {
				canonical := strings.ToUpper(h.item.Key)
				if _, dup := seenKeys[canonical]; dup {
					continue
				}
				seenKeys[canonical] = struct{}{}
				mine := c.isAssignedToSelf(h.item)
				ranked = append(ranked, rankedHit{
					issue: toLookupIssue(h.item, mine, false),
					open:  !isDoneCategory(h.item.StatusCategory),
					order: h.idx,
				})
			}
			slices.SortStableFunc(ranked, func(a, b rankedHit) int {
				if r := compareBoolDesc(a.issue.Mine, b.issue.Mine); r != 0 {
					return r
				}
				if r := compareBoolDesc(a.open, b.open); r != 0 {
					return r
				}
				return cmp.Compare(a.order, b.order)
			})
			out := domain.JiraLookupResult{Issues: make([]domain.JiraIssue, 0, min(len(ranked), pageSize))}
			for _, r := range ranked {
				if len(out.Issues) >= pageSize {
					out.Truncated = true
					break
				}
				out.Issues = append(out.Issues, r.issue)
			}
			return out, nil
		}
	}
	return s.lookupByText(ctx, c, digits)
}

func (s *Service) lookupByText(ctx context.Context, c *connection, text string) (domain.JiraLookupResult, error) {
	if hasAmbiguousUnparenthesizedOR(text) {
		return domain.JiraLookupResult{}, errAmbiguousOR
	}
	escaped := escapeJQLString(text)
	var baseFilters []string
	if c.Scope[0] != "*" {
		baseFilters = append(baseFilters, `project in ("`+strings.Join(c.Scope, `","`)+`")`)
	}
	mineJQL := strings.Join(append(slices.Clone(baseFilters), "assignee = currentUser()", "statusCategory != Done", `text ~ "`+escaped+`"`), " AND ")
	summaryJQL := strings.Join(append(slices.Clone(baseFilters), `summary ~ "`+escaped+`"`), " AND ")

	var (
		mineRes, summaryRes Result
		mineErr, summaryErr error
		wg                  sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		mineRes, mineErr = s.searchIssues(ctx, c, mineJQL, cursor{})
	}()
	go func() {
		defer wg.Done()
		summaryRes, summaryErr = s.searchIssues(ctx, c, summaryJQL, cursor{})
	}()
	wg.Wait()

	if err := firstPriorityError(mineErr, summaryErr); err != nil {
		return domain.JiraLookupResult{}, err
	}

	c.recordMyProjects(mineRes.Items)

	if len(mineRes.Items) == 0 && len(summaryRes.Items) == 0 {
		fallbackJQL := strings.Join(append(slices.Clone(baseFilters), `text ~ "`+escaped+`"`), " AND ")
		fbRes, fbErr := s.searchIssues(ctx, c, fallbackJQL, cursor{})
		if fbErr != nil {
			return domain.JiraLookupResult{}, fbErr
		}
		summaryRes = fbRes
	}

	issues, truncated := mergeLookupResults(text, mineRes, summaryRes, c.isAssignedToSelf, c.knownUserProjects())
	return domain.JiraLookupResult{Issues: issues, Truncated: truncated}, nil
}

func firstPriorityError(errs ...error) error {
	for _, err := range errs {
		if errors.Is(err, errCredentials) || errors.Is(err, errRevoked) || errors.Is(err, errStorage) {
			return err
		}
	}
	for _, err := range errs {
		if errors.Is(err, errBadQuery) {
			return err
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func mergeLookupResults(
	query string,
	mineRes Result,
	broadRes Result,
	isSelf func(Item) bool,
	activeProjects []string,
) ([]domain.JiraIssue, bool) {
	tokens := strings.Fields(strings.ToLower(query))
	activeSet := make(map[string]struct{}, len(activeProjects))
	for _, p := range activeProjects {
		activeSet[strings.ToUpper(p)] = struct{}{}
	}

	type entry struct {
		issue         domain.JiraIssue
		open          bool
		titleRank     int
		activeProject bool
		order         int
	}

	seen := make(map[string]struct{}, len(mineRes.Items)+len(broadRes.Items))
	mineList := make([]entry, 0, len(mineRes.Items))
	otherList := make([]entry, 0, len(broadRes.Items))
	seq := 0

	addEntry := func(item Item, forceMine bool) {
		key := strings.ToUpper(item.Key)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		mine := forceMine || isSelf(item)
		_, inActive := activeSet[domain.JiraProjectKey(key)]
		e := entry{
			issue:         toLookupIssue(item, mine, false),
			open:          !isDoneCategory(item.StatusCategory),
			titleRank:     matchTitleRank(item.Key, item.Title, tokens),
			activeProject: inActive,
			order:         seq,
		}
		seq++
		if mine {
			mineList = append(mineList, e)
		} else {
			otherList = append(otherList, e)
		}
	}

	for _, item := range mineRes.Items {
		addEntry(item, true)
	}
	for _, item := range broadRes.Items {
		addEntry(item, false)
	}

	slices.SortStableFunc(mineList, func(a, b entry) int {
		if r := compareBoolDesc(a.open, b.open); r != 0 {
			return r
		}
		if r := cmp.Compare(b.titleRank, a.titleRank); r != 0 {
			return r
		}
		return cmp.Compare(a.order, b.order)
	})
	slices.SortStableFunc(otherList, func(a, b entry) int {
		if r := compareBoolDesc(a.activeProject, b.activeProject); r != 0 {
			return r
		}
		if r := compareBoolDesc(a.open, b.open); r != 0 {
			return r
		}
		if r := cmp.Compare(b.titleRank, a.titleRank); r != 0 {
			return r
		}
		return cmp.Compare(a.order, b.order)
	})

	myQuota := max(lookupMineTargetSlots, pageSize-len(otherList))
	takeMine := min(len(mineList), myQuota)
	takeOther := min(len(otherList), pageSize-takeMine)

	out := make([]domain.JiraIssue, 0, takeMine+takeOther)
	for _, e := range mineList[:takeMine] {
		out = append(out, e.issue)
	}
	for _, e := range otherList[:takeOther] {
		out = append(out, e.issue)
	}

	truncated := mineRes.NextCursor != "" || broadRes.NextCursor != "" || len(mineList)+len(otherList) > len(out)
	return out, truncated
}

func matchTitleRank(key, title string, tokens []string) int {
	if len(tokens) == 0 {
		return 0
	}
	hay := strings.ToLower(key + " " + title)
	matched := 0
	for _, tok := range tokens {
		if strings.Contains(hay, tok) {
			matched++
		}
	}
	if matched == len(tokens) {
		return 2
	}
	if matched > 0 {
		return 1
	}
	return 0
}

func isDoneCategory(cat string) bool {
	return strings.EqualFold(strings.TrimSpace(cat), "done")
}

func compareBoolDesc(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	default:
		return 1
	}
}

func jiraURLKey(site, text string) string {
	base, err := url.Parse(site)
	if err != nil {
		return ""
	}
	u, err := url.Parse(text)
	if err != nil || u.User != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, base.Host) {
		return ""
	}
	path, ok := strings.CutPrefix(u.Path, base.Path+"/")
	if !ok {
		return ""
	}
	if key, ok := strings.CutPrefix(path, "browse/"); ok {
		return strings.ToUpper(strings.TrimSuffix(key, "/"))
	}
	// Board links identify the open issue in the query string.
	return strings.ToUpper(u.Query().Get("selectedIssue"))
}
