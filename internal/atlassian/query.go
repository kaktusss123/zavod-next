package atlassian

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	JiraSearch           = "jira_search"
	JiraMyIssues         = "jira_my_issues"
	JiraIssue            = "jira_get_issue"
	JiraComments         = "jira_list_comments"
	JiraAttachment       = "jira_download_attachment"
	JiraCreateIssue      = "jira_create_issue"
	JiraUpdateIssue      = "jira_update_issue"
	JiraTransitionIssue  = "jira_transition_issue"
	JiraComment          = "jira_comment"
	JiraLinkIssues       = "jira_link_issues"
	JiraGetMeta          = "jira_get_meta"
	ConfluenceSearch     = "confluence_search"
	ConfluencePage       = "confluence_get_page"
	ConfluenceAttachment = "confluence_download_attachment"

	pageSize           = 10
	maxChunk           = 32000
	maxPreviewChunk    = 12000
	maxLinkedItems     = 50
	maxHeadings        = 200
	maxHeadingsBytes   = 16 << 10
	maxAttachmentBytes = 20 << 20
	maxResultBytes     = 160 << 10
)

type Query struct {
	Operation          string `json:"operation"`
	Text               string `json:"text,omitempty"`
	Scope              string `json:"scope,omitempty"`
	Key                string `json:"key,omitempty"`
	PageID             string `json:"pageId,omitempty"`
	AttachmentID       string `json:"attachmentId,omitempty"`
	Cursor             string `json:"cursor,omitempty"`
	EpicKey            string `json:"epicKey,omitempty"`
	IssueType          string `json:"issueType,omitempty"`
	Status             string `json:"status,omitempty"`
	Assignee           string `json:"assignee,omitempty"`
	Priority           string `json:"priority,omitempty"`
	Label              string `json:"label,omitempty"`
	FixVersion         string `json:"fixVersion,omitempty"`
	Sprint             string `json:"sprint,omitempty"`
	UpdatedAfter       string `json:"updatedAfter,omitempty"`
	IncludeTransitions bool   `json:"includeTransitions,omitempty"`
	Format             string `json:"format,omitempty"`
	Section            string `json:"section,omitempty"`

	// Only the composer pins the site and Cloud tenant chosen when the picker opened.
	expectedSite    string
	expectedCloudID string
	maxChunk        int
	previewOnly     bool
}

type IssueRef struct {
	Key            string `json:"key"`
	Title          string `json:"title,omitempty"`
	IssueType      string `json:"issueType,omitempty"`
	Status         string `json:"status,omitempty"`
	StatusCategory string `json:"statusCategory,omitempty"`
	Assignee       string `json:"assignee,omitempty"`
	URL            string `json:"url,omitempty"`
}

type IssueLink struct {
	ID       string `json:"id,omitempty"`
	Relation string `json:"relation"`
	IssueRef
}

type JiraAllowedValue struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

type JiraFieldSpec struct {
	Key           string             `json:"key"`
	Name          string             `json:"name"`
	Required      bool               `json:"required,omitempty"`
	Type          string             `json:"type,omitempty"`
	AllowedValues []JiraAllowedValue `json:"allowedValues,omitempty"`
}

type JiraTransition struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	ToStatus         string          `json:"toStatus"`
	ToStatusCategory string          `json:"toStatusCategory,omitempty"`
	RequiredFields   []JiraFieldSpec `json:"requiredFields,omitempty"`

	fieldOptions map[string][]JiraAllowedValue `json:"-"`
}

type Attachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MimeType string `json:"mimeType,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Created  string `json:"created,omitempty"`
	Author   string `json:"author,omitempty"`
}

type AttachmentDownload struct {
	Path         string `json:"path"`
	IssueKey     string `json:"issueKey,omitempty"`
	PageID       string `json:"pageId,omitempty"`
	AttachmentID string `json:"attachmentId"`
	Filename     string `json:"filename"`
	MimeType     string `json:"mimeType,omitempty"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
}

type Item struct {
	ID                     string           `json:"id"`
	Key                    string           `json:"key,omitempty"`
	Title                  string           `json:"title,omitempty"`
	URL                    string           `json:"url,omitempty"`
	IssueType              string           `json:"issueType,omitempty"`
	Status                 string           `json:"status,omitempty"`
	StatusCategory         string           `json:"statusCategory,omitempty"`
	Priority               string           `json:"priority,omitempty"`
	Assignee               string           `json:"assignee,omitempty"`
	Reporter               string           `json:"reporter,omitempty"`
	Created                string           `json:"created,omitempty"`
	Updated                string           `json:"updated,omitempty"`
	Resolution             string           `json:"resolution,omitempty"`
	DueDate                string           `json:"dueDate,omitempty"`
	Labels                 []string         `json:"labels,omitempty"`
	Components             []string         `json:"components,omitempty"`
	FixVersions            []string         `json:"fixVersions,omitempty"`
	StoryPoints            *float64         `json:"storyPoints,omitempty"`
	Sprints                []SprintRef      `json:"sprints,omitempty"`
	Transitions            []JiraTransition `json:"transitions,omitempty"`
	Author                 string           `json:"author,omitempty"`
	Space                  string           `json:"space,omitempty"`
	Version                int              `json:"version,omitempty"`
	Headings               []string         `json:"headings,omitempty"`
	HeadingsTotal          int              `json:"headingsTotal,omitempty"`
	HeadingsTruncated      bool             `json:"headingsTruncated,omitempty"`
	Body                   string           `json:"body,omitempty"`
	Epic                   *IssueRef        `json:"epic,omitempty"`
	EpicIssues             []IssueRef       `json:"epicIssues,omitempty"`
	EpicIssuesTotal        int              `json:"epicIssuesTotal,omitempty"`
	EpicIssuesTruncated    bool             `json:"epicIssuesTruncated,omitempty"`
	Parent                 *IssueRef        `json:"parent,omitempty"`
	Subtasks               []IssueRef       `json:"subtasks,omitempty"`
	Links                  []IssueLink      `json:"links,omitempty"`
	Attachments            []Attachment     `json:"attachments,omitempty"`
	AttachmentsTotal       int              `json:"attachmentsTotal,omitempty"`
	AttachmentsTruncated   bool             `json:"attachmentsTruncated,omitempty"`
	AttachmentsUnavailable bool             `json:"attachmentsUnavailable,omitempty"`

	assigneeAccountID string
	assigneeName      string
	assigneeKey       string
}

type Result struct {
	Items      []Item `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
}

type cursor struct {
	Start    int    `json:"s,omitempty"`
	Next     string `json:"n,omitempty"`
	Offset   int    `json:"o,omitempty"`
	Revision string `json:"r,omitempty"`
}

func (p cursor) encode() string {
	raw, _ := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(raw)
}

var (
	idPattern         = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	errCursor         = errors.New("invalid cursor, restart the request")
	errChanged        = errors.New("content changed, restart the request")
	errResultTooLarge = errors.New("result exceeds the Atlassian response limit")
	errAmbiguousOR    = errors.New("ambiguous OR in search text: wrap OR alternatives in parentheses, e.g. 'service (timeout OR retry)'")
)

func (q Query) position() (cursor, error) {
	var p cursor
	if q.Cursor == "" {
		return p, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	if err != nil || len(raw) > 8192 || json.Unmarshal(raw, &p) != nil || p.Start < 0 || p.Start > 1<<31 || p.Offset < 0 || p.Offset > 8<<20 || len(p.Next) > 4096 || (p.Offset > 0) != (p.Revision != "") {
		return cursor{}, errCursor
	}
	return p, nil
}

func (s *Service) Query(ctx context.Context, q Query) (Result, error) {
	product := jira
	switch q.Operation {
	case JiraSearch, JiraMyIssues, JiraIssue, JiraComments:
	case ConfluenceSearch, ConfluencePage:
		product = confluence
	default:
		return Result{}, errors.New("unknown Atlassian operation")
	}
	pos, err := q.position()
	if err != nil {
		return Result{}, err
	}
	s.mu.Lock()
	c, err := s.load(product)
	s.mu.Unlock()
	if err != nil {
		return Result{}, errStorage
	}
	if c == nil || (q.expectedSite != "" && (q.expectedSite != c.BaseURL || q.expectedCloudID != c.CloudID)) {
		return Result{}, errRevoked
	}

	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	var result Result
	switch q.Operation {
	case JiraSearch, ConfluenceSearch:
		result, err = s.search(ctx, c, q, pos)
	case JiraMyIssues:
		result, err = s.myOpenIssues(ctx, c, pos)
	case JiraIssue, JiraComments:
		result, err = s.issue(ctx, c, q, pos)
	case ConfluencePage:
		result, err = s.page(ctx, c, q, pos)
	}
	if err != nil {
		return Result{}, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > maxResultBytes {
		return Result{}, errResultTooLarge
	}
	// Match JSON's escaping of credentials in metadata, including '&' and '<'.
	quoted, _ := json.Marshal(c.Token)
	if bytes.Contains(encoded, quoted[1:len(quoted)-1]) || c.containsCredential(string(encoded)) {
		return Result{}, errMalformed
	}
	if !s.current(c) {
		return Result{}, errRevoked
	}
	return result, nil
}

type chunkScope struct {
	operation  string
	format     string
	sectionKey string
}

func writeHashField(h io.Writer, value string) {
	var sizeBuf [8]byte
	binary.BigEndian.PutUint64(sizeBuf[:], uint64(len(value)))
	_, _ = h.Write(sizeBuf[:])
	_, _ = io.WriteString(h, value)
}

// chunkRevision binds continuation cursors to the source connection, operation,
// object identity, version/timestamp, rendering options, and actual body text
// so auxiliary metadata failures (such as attachment listing) never invalidate
// an unchanged text continuation.
func (c *connection) chunkRevision(item Item, scope chunkScope) string {
	h := sha256.New()
	writeHashField(h, c.Product)
	writeHashField(h, c.Edition)
	writeHashField(h, c.endpoint())
	writeHashField(h, scope.operation)
	writeHashField(h, item.ID)
	writeHashField(h, item.Key)
	writeHashField(h, strconv.Itoa(item.Version))
	if scope.operation == JiraComments {
		writeHashField(h, item.Updated)
	}
	writeHashField(h, scope.format)
	writeHashField(h, scope.sectionKey)
	writeHashField(h, item.Body)
	return hex.EncodeToString(h.Sum(nil))
}

func omitContinuationLists(item *Item) {
	item.Headings = nil
	item.HeadingsTotal = 0
	item.HeadingsTruncated = false
	item.Attachments = nil
	item.AttachmentsTotal = 0
	item.AttachmentsTruncated = false
	item.AttachmentsUnavailable = false
	item.Subtasks = nil
	item.Links = nil
	item.EpicIssues = nil
	item.EpicIssuesTotal = 0
	item.EpicIssuesTruncated = false
	item.FixVersions = nil
	item.Labels = nil
	item.Components = nil
	item.Sprints = nil
	item.Transitions = nil
}

func capHeadings(all []string) ([]string, int, bool) {
	if len(all) == 0 {
		return nil, 0, false
	}
	kept := make([]string, 0, min(len(all), maxHeadings))
	usedBytes := 0
	for _, h := range all {
		if len(kept) >= maxHeadings || usedBytes+len(h) > maxHeadingsBytes {
			break
		}
		kept = append(kept, h)
		usedBytes += len(h)
	}
	return kept, len(all), len(kept) < len(all)
}

func runeBoundaryAtOrBefore(s string, n int) int {
	if n <= 0 {
		return 0
	}
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// Keep the native storage format intact. A continuation must refer to the same
// text and revision, even if a comment shifts to a different list position.
// Sizes each serialized JSON response (including metadata, JSON escaping, and
// real nextCursor) to fit within maxResultBytes without splitting UTF-8 runes.
func (c *connection) chunk(prefix []Item, item Item, pos cursor, scope chunkScope, budget int, hasMoreItems bool) (Item, string, bool, error) {
	// A credential may straddle two fragments. Check before cutting the text.
	if c.containsCredential(item.Body) {
		return Item{}, "", false, errMalformed
	}
	if budget <= 0 {
		budget = maxChunk
	}
	var cachedRev string
	revision := func() string {
		if cachedRev == "" {
			cachedRev = c.chunkRevision(item, scope)
		}
		return cachedRev
	}
	if pos.Offset > 0 {
		if pos.Revision != revision() || pos.Offset >= len(item.Body) || !utf8.RuneStart(item.Body[pos.Offset]) {
			return Item{}, "", false, errChanged
		}
		omitContinuationLists(&item)
	}
	rem := item.Body[pos.Offset:]

	makeCandidate := func(cut int) (Item, string) {
		cand := item
		cand.Body = rem[:cut]
		if cut < len(rem) {
			nextPos := cursor{Start: pos.Start, Offset: pos.Offset + cut, Revision: revision()}
			return cand, nextPos.encode()
		}
		if hasMoreItems {
			return cand, cursor{Start: pos.Start + 1}.encode()
		}
		return cand, ""
	}
	fits := func(cut int) (bool, error) {
		cand, next := makeCandidate(cut)
		res := Result{Items: append(slices.Clip(prefix), cand), NextCursor: next}
		encoded, err := json.Marshal(res)
		if err != nil {
			return false, err
		}
		return len(encoded) <= maxResultBytes, nil
	}

	var searchHi int
	if len(rem) <= budget {
		ok, err := fits(len(rem))
		if err != nil {
			return Item{}, "", false, err
		}
		if ok {
			cand, _ := makeCandidate(len(rem))
			return cand, "", true, nil
		}
		if len(rem) == 0 {
			if len(prefix) > 0 {
				return Item{}, "", false, nil
			}
			return Item{}, "", false, errResultTooLarge
		}
		searchHi = runeBoundaryAtOrBefore(rem, len(rem)-1)
	} else {
		cut := smartCutOffset(rem, budget)
		if cut == 0 {
			if len(prefix) > 0 {
				return Item{}, "", false, nil
			}
			return Item{}, "", false, errResultTooLarge
		}
		ok, err := fits(cut)
		if err != nil {
			return Item{}, "", false, err
		}
		if ok {
			cand, next := makeCandidate(cut)
			return cand, next, true, nil
		}
		searchHi = runeBoundaryAtOrBefore(rem, cut-1)
	}

	lo, hi := 0, searchHi
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := runeBoundaryAtOrBefore(rem, mid)
		if cand <= lo {
			_, size := utf8.DecodeRuneInString(rem[lo:])
			cand = lo + size
			if cand > hi {
				break
			}
		}
		ok, err := fits(cand)
		if err != nil {
			return Item{}, "", false, err
		}
		if ok {
			lo = cand
		} else {
			hi = runeBoundaryAtOrBefore(rem, cand-1)
		}
	}
	if lo == 0 {
		if len(prefix) > 0 {
			return Item{}, "", false, nil
		}
		return Item{}, "", false, errResultTooLarge
	}
	finalCut := smartCutOffset(rem, lo)
	if finalCut <= 0 {
		finalCut = lo
	}
	cand, next := makeCandidate(finalCut)
	return cand, next, true, nil
}

func smartCutOffset(body string, budget int) int {
	if budget <= 0 {
		return 0
	}
	if budget >= len(body) {
		return len(body)
	}
	n := runeBoundaryAtOrBefore(body, budget)
	if n <= 0 {
		return 0
	}
	minCut := n * 3 / 4
	if idx := strings.LastIndex(body[:n], "\n\n"); idx >= minCut {
		return idx + 2
	}
	if idx := strings.LastIndexByte(body[:n], '\n'); idx >= minCut {
		return idx + 1
	}
	if idx := strings.LastIndexByte(body[:n], '>'); idx >= minCut {
		return idx + 1
	}
	return n
}

func (c *connection) document(item Item, pos cursor, budget int, scope chunkScope) (Result, error) {
	part, next, _, err := c.chunk(nil, item, pos, scope, budget, false)
	if err != nil {
		return Result{}, err
	}
	return Result{Items: []Item{part}, NextCursor: next}, nil
}

func escapeJQLString(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

func (s *Service) search(ctx context.Context, c *connection, q Query, pos cursor) (Result, error) {
	text := strings.TrimSpace(q.Text)
	if len(text) > 512 || strings.IndexFunc(text, unicode.IsControl) >= 0 || pos.Offset != 0 {
		return Result{}, errors.New("invalid search text or cursor")
	}
	epicKey := strings.ToUpper(strings.TrimSpace(q.EpicKey))
	issueType := strings.TrimSpace(q.IssueType)
	status := strings.TrimSpace(q.Status)
	assignee := strings.TrimSpace(q.Assignee)
	priority := strings.TrimSpace(q.Priority)
	label := strings.TrimSpace(q.Label)
	fixVersion := strings.TrimSpace(q.FixVersion)
	sprint := strings.TrimSpace(q.Sprint)
	updatedAfter := strings.TrimSpace(q.UpdatedAfter)
	if c.Product != jira && (epicKey != "" || issueType != "" || status != "" || assignee != "" || priority != "" || label != "" || fixVersion != "" || sprint != "" || updatedAfter != "") {
		return Result{}, errors.New("structured Jira filters are only supported for jira_search")
	}
	if c.Product == jira && text != "" && hasAmbiguousUnparenthesizedOR(text) {
		return Result{}, errAmbiguousOR
	}
	keys := c.Scope
	if q.Scope != "" {
		if !scopeKey.MatchString(q.Scope) || !c.allows(q.Scope) {
			return Result{}, errUnavailable
		}
		keys = []string{q.Scope}
	}
	var filters []string
	if keys[0] != "*" {
		field := "project"
		if c.Product == confluence {
			field = "space"
		}
		filters = append(filters, field+` in ("`+strings.Join(keys, `","`)+`")`)
	}
	if epicKey != "" {
		proj := domain.JiraProjectKey(epicKey)
		if proj == "" {
			return Result{}, errors.New("invalid epicKey: expected a Jira issue key such as TEAM-123")
		}
		if !c.allows(proj) {
			return Result{}, errUnavailable
		}
		fmap, err := s.jiraFields(ctx, c)
		if err != nil {
			return Result{}, err
		}
		filters = append(filters, epicChildrenJQL(c, fmap, epicKey))
	}
	if issueType != "" {
		if len(issueType) > 128 || strings.IndexFunc(issueType, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid issueType filter")
		}
		filters = append(filters, `issuetype = "`+escapeJQLString(issueType)+`"`)
	}
	if status != "" {
		if len(status) > 128 || strings.IndexFunc(status, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid status filter")
		}
		filters = append(filters, `status = "`+escapeJQLString(status)+`"`)
	}
	if assignee != "" {
		if len(assignee) > 128 || strings.IndexFunc(assignee, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid assignee filter")
		}
		switch strings.ToLower(assignee) {
		case "me", "self", "currentuser()":
			filters = append(filters, "assignee = currentUser()")
		case "unassigned", "none", "empty":
			filters = append(filters, "assignee is EMPTY")
		default:
			filters = append(filters, `assignee = "`+escapeJQLString(assignee)+`"`)
		}
	}
	if priority != "" {
		if len(priority) > 128 || strings.IndexFunc(priority, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid priority filter")
		}
		filters = append(filters, `priority = "`+escapeJQLString(priority)+`"`)
	}
	if label != "" {
		if len(label) > 128 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid label filter")
		}
		filters = append(filters, `labels = "`+escapeJQLString(label)+`"`)
	}
	if fixVersion != "" {
		if len(fixVersion) > 128 || strings.IndexFunc(fixVersion, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid fixVersion filter")
		}
		filters = append(filters, `fixVersion = "`+escapeJQLString(fixVersion)+`"`)
	}
	if sprint != "" {
		if len(sprint) > 128 || strings.IndexFunc(sprint, unicode.IsControl) >= 0 {
			return Result{}, errors.New("invalid sprint filter")
		}
		switch strings.ToLower(sprint) {
		case "active", "open":
			filters = append(filters, "sprint in openSprints()")
		case "future":
			filters = append(filters, "sprint in futureSprints()")
		case "backlog", "none", "empty":
			filters = append(filters, "sprint is EMPTY")
		default:
			if idPattern.MatchString(sprint) {
				filters = append(filters, "sprint = "+sprint)
			} else {
				filters = append(filters, `sprint = "`+escapeJQLString(sprint)+`"`)
			}
		}
	}
	if updatedAfter != "" {
		if len(updatedAfter) != 10 {
			return Result{}, errors.New("invalid updatedAfter filter: use YYYY-MM-DD")
		}
		if _, err := time.Parse("2006-01-02", updatedAfter); err != nil {
			return Result{}, errors.New("invalid updatedAfter filter: use YYYY-MM-DD")
		}
		filters = append(filters, `updated >= "`+updatedAfter+`"`)
	}
	if text == "" {
		if len(filters) == 0 {
			return Result{}, errors.New("provide text, a filter, or a project/space key")
		}
		if c.Product == jira {
			return s.searchIssues(ctx, c, strings.Join(filters, " AND "), pos)
		}
		return s.searchPages(ctx, c, "type = page AND "+strings.Join(filters, " AND "), pos)
	}
	escaped := escapeJQLString(text)
	if c.Product == confluence {
		filters = append(filters, `text ~ "`+escaped+`"`)
		return s.searchPages(ctx, c, "type = page AND "+strings.Join(filters, " AND "), pos)
	}
	if upper := strings.ToUpper(text); domain.JiraProjectKey(upper) != "" {
		proj := domain.JiraProjectKey(upper)
		if c.allows(proj) && (q.Scope == "" || strings.EqualFold(q.Scope, proj)) {
			keyFilters := append(slices.Clone(filters), `(key = "`+upper+`" OR text ~ "`+escaped+`")`)
			res, err := s.searchIssues(ctx, c, strings.Join(keyFilters, " AND "), pos)
			if !errors.Is(err, errBadQuery) {
				return res, err
			}
			// Jira returns HTTP 400 when key = "..." references a nonexistent issue;
			// fall back to full-text search so nonexistent keys return an empty list.
		}
	}
	filters = append(filters, `text ~ "`+escaped+`"`)
	return s.searchIssues(ctx, c, strings.Join(filters, " AND "), pos)
}

func (s *Service) myOpenIssues(ctx context.Context, c *connection, pos cursor) (Result, error) {
	if pos.Offset != 0 {
		return Result{}, errCursor
	}
	filters := []string{"assignee = currentUser()", "statusCategory != Done"}
	if c.Scope[0] != "*" {
		filters = append([]string{`project in ("` + strings.Join(c.Scope, `","`) + `")`}, filters...)
	}
	return s.searchIssues(ctx, c, strings.Join(filters, " AND "), pos)
}

type jiraIssueType struct {
	Name           string `json:"name"`
	Subtask        bool   `json:"subtask"`
	HierarchyLevel *int   `json:"hierarchyLevel"`
}

type jiraStatus struct {
	Name           string
	StatusCategory struct{ Key string }
}

type jiraLinkedIssue struct {
	Key    string
	Fields struct {
		Summary   string
		IssueType jiraIssueType
		Status    jiraStatus
		Assignee  struct{ DisplayName string }
	}
}

type jiraIssueLink struct {
	ID   string
	Type struct {
		Name    string
		Inward  string
		Outward string
	}
	InwardIssue  *jiraLinkedIssue
	OutwardIssue *jiraLinkedIssue
}

type jiraAttachment struct {
	ID       string
	Filename string
	MimeType string
	Size     int64
	Created  string
	Author   struct{ DisplayName string }
}

type jiraIssueFields struct {
	Summary     string
	Description string
	Created     string
	Updated     string
	DueDate     string
	Project     struct{ Key string }
	IssueType   jiraIssueType
	Status      jiraStatus
	Resolution  *struct{ Name string }
	Priority    struct{ Name string }
	Assignee    struct {
		AccountID   string
		Name        string
		Key         string
		DisplayName string
	}
	Reporter    struct{ DisplayName string }
	Labels      []string
	Components  []struct{ Name string }
	FixVersions []struct{ Name string }
	Parent      *jiraLinkedIssue
	Subtasks    []jiraLinkedIssue
	IssueLinks  []jiraIssueLink
	Attachment  []jiraAttachment
}

type jiraIssue struct {
	ID        string          `json:"id"`
	Key       string          `json:"key"`
	RawFields json.RawMessage `json:"fields"`
}

func (raw *jiraLinkedIssue) issueRef(c *connection) (IssueRef, bool) {
	if raw == nil {
		return IssueRef{}, false
	}
	key := strings.ToUpper(strings.TrimSpace(raw.Key))
	if !c.allows(domain.JiraProjectKey(key)) {
		return IssueRef{}, false
	}
	return IssueRef{
		Key:            key,
		Title:          strings.TrimSpace(raw.Fields.Summary),
		IssueType:      strings.TrimSpace(raw.Fields.IssueType.Name),
		Status:         strings.TrimSpace(raw.Fields.Status.Name),
		StatusCategory: strings.TrimSpace(raw.Fields.Status.StatusCategory.Key),
		Assignee:       strings.TrimSpace(raw.Fields.Assignee.DisplayName),
		URL:            c.site() + "/browse/" + key,
	}, true
}

type parsedJiraIssue struct {
	item       Item
	issueType  jiraIssueType
	epicKey    string
	epicName   string
	parentLink string
}

func (att jiraAttachment) toAttachment() (Attachment, bool) {
	name := strings.TrimSpace(att.Filename)
	if !idPattern.MatchString(att.ID) || name == "" {
		return Attachment{}, false
	}
	return Attachment{
		ID:       att.ID,
		Filename: name,
		MimeType: strings.TrimSpace(att.MimeType),
		Size:     att.Size,
		Created:  strings.TrimSpace(att.Created),
		Author:   strings.TrimSpace(att.Author.DisplayName),
	}, true
}

func (issue jiraIssue) decode(c *connection) (jiraIssueFields, error) {
	var fields jiraIssueFields
	if len(issue.RawFields) == 0 || json.Unmarshal(issue.RawFields, &fields) != nil {
		return jiraIssueFields{}, errMalformed
	}
	if !idPattern.MatchString(issue.ID) || domain.JiraProjectKey(issue.Key) == "" || strings.TrimSpace(fields.Summary) == "" {
		return jiraIssueFields{}, errMalformed
	}
	if !c.allows(fields.Project.Key) {
		return jiraIssueFields{}, errUnavailable
	}
	return fields, nil
}

func (issue jiraIssue) parse(c *connection, fmap jiraFieldMap) (parsedJiraIssue, error) {
	fields, err := issue.decode(c)
	if err != nil {
		return parsedJiraIssue{}, err
	}
	item := Item{
		ID:                issue.ID,
		Key:               issue.Key,
		Title:             fields.Summary,
		IssueType:         strings.TrimSpace(fields.IssueType.Name),
		Status:            fields.Status.Name,
		StatusCategory:    strings.TrimSpace(fields.Status.StatusCategory.Key),
		Priority:          strings.TrimSpace(fields.Priority.Name),
		Assignee:          strings.TrimSpace(fields.Assignee.DisplayName),
		assigneeAccountID: strings.TrimSpace(fields.Assignee.AccountID),
		assigneeName:      strings.TrimSpace(fields.Assignee.Name),
		assigneeKey:       strings.TrimSpace(fields.Assignee.Key),
		Reporter:          strings.TrimSpace(fields.Reporter.DisplayName),
		Created:           strings.TrimSpace(fields.Created),
		Updated:           fields.Updated,
		DueDate:           strings.TrimSpace(fields.DueDate),
		Body:              fields.Description,
		URL:               c.site() + "/browse/" + issue.Key,
	}
	if fields.Resolution != nil {
		item.Resolution = strings.TrimSpace(fields.Resolution.Name)
	}
	for _, lbl := range fields.Labels {
		if len(item.Labels) >= maxLinkedItems {
			break
		}
		if name := strings.TrimSpace(lbl); name != "" {
			item.Labels = append(item.Labels, name)
		}
	}
	for _, comp := range fields.Components {
		if len(item.Components) >= maxLinkedItems {
			break
		}
		if name := strings.TrimSpace(comp.Name); name != "" {
			item.Components = append(item.Components, name)
		}
	}
	for _, v := range fields.FixVersions {
		if len(item.FixVersions) >= maxLinkedItems {
			break
		}
		if name := strings.TrimSpace(v.Name); name != "" {
			item.FixVersions = append(item.FixVersions, name)
		}
	}
	if ref, ok := fields.Parent.issueRef(c); ok {
		item.Parent = &ref
		if isEpicIssue(fields.Parent.Fields.IssueType, "") {
			epicCopy := ref
			item.Epic = &epicCopy
		}
	}
	for i := range fields.Subtasks {
		if len(item.Subtasks) >= maxLinkedItems {
			break
		}
		if ref, ok := fields.Subtasks[i].issueRef(c); ok {
			item.Subtasks = append(item.Subtasks, ref)
		}
	}
	for i := range fields.IssueLinks {
		if len(item.Links) >= maxLinkedItems {
			break
		}
		link := fields.IssueLinks[i]
		linkID := strings.TrimSpace(link.ID)
		if !idPattern.MatchString(linkID) {
			linkID = ""
		}
		if link.OutwardIssue != nil {
			if ref, ok := link.OutwardIssue.issueRef(c); ok {
				rel := strings.TrimSpace(link.Type.Outward)
				if rel == "" {
					rel = strings.TrimSpace(link.Type.Name)
				}
				item.Links = append(item.Links, IssueLink{ID: linkID, Relation: rel, IssueRef: ref})
			}
		} else if link.InwardIssue != nil {
			if ref, ok := link.InwardIssue.issueRef(c); ok {
				rel := strings.TrimSpace(link.Type.Inward)
				if rel == "" {
					rel = strings.TrimSpace(link.Type.Name)
				}
				item.Links = append(item.Links, IssueLink{ID: linkID, Relation: rel, IssueRef: ref})
			}
		}
	}
	attachmentsTotal := 0
	for _, rawAtt := range fields.Attachment {
		att, ok := rawAtt.toAttachment()
		if !ok {
			continue
		}
		attachmentsTotal++
		if len(item.Attachments) < maxLinkedItems {
			item.Attachments = append(item.Attachments, att)
		}
	}
	item.AttachmentsTotal = attachmentsTotal
	item.AttachmentsTruncated = attachmentsTotal > len(item.Attachments)
	parsed := parsedJiraIssue{item: item, issueType: fields.IssueType}
	if len(fmap.requestIDs()) > 0 {
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(issue.RawFields, &rawMap) == nil {
			parsed.item.StoryPoints = extractCustomFloat(rawMap, fmap.storyPointsIDs)
			parsed.item.Sprints = extractCustomSprints(rawMap, fmap.sprintIDs)
			parsed.epicKey = extractCustomIssueKey(rawMap, fmap.epicLinkIDs)
			parsed.epicName = extractCustomString(rawMap, fmap.epicNameIDs)
			parsed.parentLink = extractCustomIssueKey(rawMap, fmap.parentLinkIDs)
		}
	}
	return parsed, nil
}

func (issue jiraIssue) item(c *connection) (Item, error) {
	parsed, err := issue.parse(c, jiraFieldMap{})
	return parsed.item, err
}

func (s *Service) searchIssues(ctx context.Context, c *connection, jql string, pos cursor) (Result, error) {
	payload := map[string]any{"jql": jql + " ORDER BY updated DESC, key ASC", "maxResults": pageSize, "fields": []string{"project", "summary", "status", "issuetype", "assignee", "updated"}}
	route := "/rest/api/2/search"
	if c.Edition == cloud {
		route += "/jql"
		if pos.Next != "" {
			payload["nextPageToken"] = pos.Next
		}
	} else {
		payload["startAt"] = pos.Start
	}
	var page struct {
		Issues        []jiraIssue
		Total         int
		NextPageToken string
	}
	if err := s.request(ctx, c, route, nil, payload, &page); err != nil {
		return Result{}, err
	}
	if page.Issues == nil || len(page.Issues) > pageSize {
		return Result{}, errMalformed
	}
	result := Result{Items: []Item{}}
	for _, issue := range page.Issues {
		item, err := issue.item(c)
		if err != nil {
			return Result{}, err
		}
		item.Body = ""
		result.Items = append(result.Items, item)
	}
	if c.Edition == cloud && page.NextPageToken != "" {
		if len(page.NextPageToken) > 4096 || page.NextPageToken == pos.Next || c.containsCredential(page.NextPageToken) {
			return Result{}, errMalformed
		}
		result.NextCursor = cursor{Next: page.NextPageToken}.encode()
	} else if c.Edition == datacenter && len(page.Issues) > 0 && pos.Start+len(page.Issues) < page.Total {
		result.NextCursor = cursor{Start: pos.Start + len(page.Issues)}.encode()
	}
	return result, nil
}

func (s *Service) listEpicIssues(ctx context.Context, c *connection, fmap jiraFieldMap, epicKey string) ([]IssueRef, int, bool, error) {
	clauses := []string{epicChildrenJQL(c, fmap, epicKey)}
	if c.Scope[0] != "*" {
		clauses = append([]string{`project in ("` + strings.Join(c.Scope, `","`) + `")`}, clauses...)
	}
	payload := map[string]any{
		"jql":        strings.Join(clauses, " AND ") + " ORDER BY key ASC",
		"maxResults": maxLinkedItems,
		"fields":     []string{"project", "summary", "status", "issuetype", "assignee"},
	}
	route := "/rest/api/2/search"
	if c.Edition == cloud {
		route += "/jql"
	} else {
		payload["startAt"] = 0
	}
	var page struct {
		Issues        []jiraIssue
		Total         int
		NextPageToken string
	}
	if err := s.request(ctx, c, route, nil, payload, &page); err != nil {
		return nil, 0, false, err
	}
	if page.Issues == nil || len(page.Issues) > maxLinkedItems {
		return nil, 0, false, errMalformed
	}
	refs := make([]IssueRef, 0, len(page.Issues))
	for _, issue := range page.Issues {
		item, err := issue.item(c)
		if err != nil {
			if errors.Is(err, errUnavailable) {
				continue
			}
			return nil, 0, false, err
		}
		refs = append(refs, IssueRef{
			Key:            item.Key,
			Title:          item.Title,
			IssueType:      item.IssueType,
			Status:         item.Status,
			StatusCategory: item.StatusCategory,
			Assignee:       item.Assignee,
			URL:            item.URL,
		})
	}
	var total int
	var truncated bool
	if c.Edition == cloud {
		truncated = page.NextPageToken != ""
		if page.Total > 0 {
			total = page.Total
		} else if !truncated && len(refs) > 0 {
			total = len(refs)
		}
	} else {
		total = page.Total
		truncated = page.Total > len(page.Issues)
	}
	return refs, total, truncated, nil
}

func (s *Service) resolveIssueRef(ctx context.Context, c *connection, key string) (*IssueRef, error) {
	if !c.allows(domain.JiraProjectKey(key)) {
		return nil, nil
	}
	ref := IssueRef{Key: key, URL: c.site() + "/browse/" + key}
	item, err := s.getIssue(ctx, c, key, false, false)
	if err != nil {
		if errors.Is(err, errRevoked) {
			return nil, err
		}
		return &ref, nil
	}
	ref.Title = item.Title
	ref.IssueType = item.IssueType
	ref.Status = item.Status
	ref.StatusCategory = item.StatusCategory
	ref.Assignee = item.Assignee
	return &ref, nil
}

func (s *Service) getIssue(ctx context.Context, c *connection, key string, details, enrich bool) (Item, error) {
	fieldList := []string{"project", "summary", "status", "issuetype", "assignee", "updated"}
	var fmap jiraFieldMap
	if details {
		fieldList = append(fieldList, "priority", "reporter", "created", "duedate", "resolution", "labels", "components", "fixVersions", "description", "parent", "subtasks", "issuelinks", "attachment")
		if enrich {
			var err error
			fmap, err = s.jiraFields(ctx, c)
			if err != nil {
				return Item{}, err
			}
			fieldList = append(fieldList, fmap.requestIDs()...)
		}
	}
	var issue jiraIssue
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key, url.Values{"fields": {strings.Join(fieldList, ",")}}, nil, &issue); err != nil {
		return Item{}, err
	}
	parsed, err := issue.parse(c, fmap)
	if err != nil {
		return Item{}, err
	}
	item := parsed.item
	if !details || !enrich {
		return item, nil
	}
	if item.Epic == nil && parsed.epicKey != "" && !strings.EqualFold(parsed.epicKey, item.Key) {
		epicRef, err := s.resolveIssueRef(ctx, c, parsed.epicKey)
		if err != nil {
			return Item{}, err
		}
		item.Epic = epicRef
	}
	if item.Parent == nil && parsed.parentLink != "" && !strings.EqualFold(parsed.parentLink, item.Key) {
		parentRef, err := s.resolveIssueRef(ctx, c, parsed.parentLink)
		if err != nil {
			return Item{}, err
		}
		item.Parent = parentRef
	}
	if isEpicIssue(parsed.issueType, parsed.epicName) {
		refs, total, truncated, err := s.listEpicIssues(ctx, c, fmap, item.Key)
		if err != nil {
			if errors.Is(err, errRevoked) {
				return Item{}, err
			}
		} else {
			item.EpicIssues = refs
			item.EpicIssuesTotal = total
			item.EpicIssuesTruncated = truncated
		}
	}
	return item, nil
}

func (s *Service) issue(ctx context.Context, c *connection, q Query, pos cursor) (Result, error) {
	key := strings.ToUpper(strings.TrimSpace(q.Key))
	if !c.allows(domain.JiraProjectKey(key)) {
		return Result{}, errUnavailable
	}
	item, err := s.getIssue(ctx, c, key, q.Operation == JiraIssue, !q.previewOnly)
	if err != nil {
		return Result{}, err
	}
	if q.Operation == JiraIssue {
		if q.IncludeTransitions && pos.Offset == 0 {
			transitions, err := s.listIssueTransitions(ctx, c, item.Key)
			if err != nil {
				if errors.Is(err, errRevoked) || errors.Is(err, errCredentials) {
					return Result{}, err
				}
			} else {
				item.Transitions = transitions
			}
		}
		return c.document(item, pos, q.maxChunk, chunkScope{operation: JiraIssue})
	}
	var page struct {
		Comments []struct {
			ID, Body, Updated string
			Author            struct{ DisplayName string }
		}
		Total int
	}
	params := url.Values{"startAt": {strconv.Itoa(pos.Start)}, "maxResults": {strconv.Itoa(pageSize)}, "orderBy": {"created"}}
	if err = s.request(ctx, c, "/rest/api/2/issue/"+item.ID+"/comment", params, nil, &page); err != nil {
		return Result{}, err
	}
	if page.Comments == nil || len(page.Comments) > pageSize {
		return Result{}, errMalformed
	}
	if pos.Offset > 0 && len(page.Comments) == 0 {
		return Result{}, errChanged
	}
	if c.Scope[0] != "*" {
		current, err := s.getIssue(ctx, c, item.ID, false, false)
		if err != nil {
			return Result{}, err
		}
		if current.ID != item.ID || current.Key != item.Key {
			return Result{}, errUnavailable
		}
	}
	res := Result{Items: []Item{}}
	budget := maxChunk
	for i, comment := range page.Comments {
		if !idPattern.MatchString(comment.ID) {
			return Result{}, errMalformed
		}
		hasMore := pos.Start+1 < page.Total || i+1 < len(page.Comments)
		commentItem := Item{
			ID:      comment.ID,
			Author:  comment.Author.DisplayName,
			Updated: comment.Updated,
			Body:    comment.Body,
		}
		part, next, added, err := c.chunk(res.Items, commentItem, pos, chunkScope{operation: JiraComments}, budget, hasMore)
		if err != nil {
			return Result{}, err
		}
		if !added {
			break
		}
		res.Items = append(res.Items, part)
		if next != "" {
			res.NextCursor = next
			return res, nil
		}
		pos = cursor{Start: pos.Start + 1}
		budget -= len(part.Body)
		if budget < 4 {
			break
		}
	}
	if len(res.Items) > 0 && pos.Start < page.Total {
		res.NextCursor = pos.encode()
	}
	return res, nil
}
