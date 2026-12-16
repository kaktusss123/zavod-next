package atlassian

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	JiraSearch       = "jira_search"
	JiraMyIssues     = "jira_my_issues"
	JiraIssue        = "jira_get_issue"
	JiraComments     = "jira_list_comments"
	JiraAttachment   = "jira_download_attachment"
	ConfluenceSearch = "confluence_search"
	ConfluencePage   = "confluence_get_page"

	pageSize           = 10
	maxChunk           = 12000
	maxLinkedItems     = 50
	maxAttachmentBytes = 20 << 20
)

type Query struct {
	Operation    string `json:"operation"`
	Text         string `json:"text,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Key          string `json:"key,omitempty"`
	PageID       string `json:"pageId,omitempty"`
	AttachmentID string `json:"attachmentId,omitempty"`
	Cursor       string `json:"cursor,omitempty"`

	// Only the composer pins the site and Cloud tenant chosen when the picker opened.
	expectedSite    string
	expectedCloudID string
}

type IssueRef struct {
	Key            string `json:"key"`
	Title          string `json:"title,omitempty"`
	Status         string `json:"status,omitempty"`
	StatusCategory string `json:"statusCategory,omitempty"`
	URL            string `json:"url,omitempty"`
}

type IssueLink struct {
	Relation string `json:"relation"`
	IssueRef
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
	IssueKey     string `json:"issueKey"`
	AttachmentID string `json:"attachmentId"`
	Filename     string `json:"filename"`
	MimeType     string `json:"mimeType,omitempty"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
}

type Item struct {
	ID             string       `json:"id"`
	Key            string       `json:"key,omitempty"`
	Title          string       `json:"title,omitempty"`
	URL            string       `json:"url,omitempty"`
	Status         string       `json:"status,omitempty"`
	StatusCategory string       `json:"statusCategory,omitempty"`
	Assignee       string       `json:"assignee,omitempty"`
	Updated        string       `json:"updated,omitempty"`
	Author         string       `json:"author,omitempty"`
	Space          string       `json:"space,omitempty"`
	Version        int          `json:"version,omitempty"`
	Body           string       `json:"body,omitempty"`
	Parent         *IssueRef    `json:"parent,omitempty"`
	Subtasks       []IssueRef   `json:"subtasks,omitempty"`
	Links          []IssueLink  `json:"links,omitempty"`
	Attachments    []Attachment `json:"attachments,omitempty"`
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
	idPattern  = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	errCursor  = errors.New("invalid cursor, restart the request")
	errChanged = errors.New("content changed, restart the request")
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
		result, err = s.page(ctx, c, q.PageID, pos)
	}
	if err != nil {
		return Result{}, err
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > 96<<10 {
		return Result{}, errors.New("result exceeds the Atlassian response limit")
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

// Keep the native storage format intact. A continuation must refer to the same
// text and revision, even if a comment shifts to a different list position.
func (c *connection) chunk(item Item, pos cursor, budget int) (Item, string, error) {
	// A credential may straddle two fragments. Check before cutting the text.
	if c.containsCredential(item.Body) {
		return Item{}, "", errMalformed
	}
	if pos.Offset > 0 || len(item.Body) > budget {
		data, _ := json.Marshal(item)
		hash := fmt.Sprintf("%x", sha256.Sum256(data))
		if pos.Offset > 0 && (pos.Revision != hash || pos.Offset >= len(item.Body) || !utf8.RuneStart(item.Body[pos.Offset])) {
			return Item{}, "", errChanged
		}
		pos.Revision = hash
		item.Body = item.Body[pos.Offset:]
		if len(item.Body) > budget {
			n := budget
			for !utf8.RuneStart(item.Body[n]) {
				n--
			}
			item.Body = item.Body[:n]
			pos.Offset += n
			return item, pos.encode(), nil
		}
	}
	return item, "", nil
}

func (c *connection) document(item Item, pos cursor) (Result, error) {
	part, next, err := c.chunk(item, pos, maxChunk)
	if err != nil {
		return Result{}, err
	}
	return Result{Items: []Item{part}, NextCursor: next}, nil
}

func (s *Service) search(ctx context.Context, c *connection, q Query, pos cursor) (Result, error) {
	text := strings.TrimSpace(q.Text)
	if len(text) > 512 || strings.IndexFunc(text, unicode.IsControl) >= 0 || pos.Offset != 0 {
		return Result{}, errors.New("invalid search text or cursor")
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
	if text != "" {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text)
		filters = append(filters, `text ~ "`+escaped+`"`)
	}
	if len(filters) == 0 {
		return Result{}, errors.New("provide text or a project/space key")
	}
	if c.Product == jira {
		return s.searchIssues(ctx, c, strings.Join(filters, " AND "), pos)
	}
	return s.searchPages(ctx, c, "type = page AND "+strings.Join(filters, " AND "), pos)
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

type jiraStatus struct {
	Name           string
	StatusCategory struct{ Key string }
}

type jiraLinkedIssue struct {
	Key    string
	Fields struct {
		Summary string
		Status  jiraStatus
	}
}

type jiraIssueLink struct {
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

type jiraIssue struct {
	ID, Key string
	Fields  struct {
		Summary, Description, Updated string
		Project                       struct{ Key string }
		Status                        jiraStatus
		Assignee                      struct{ DisplayName string }
		Parent                        *jiraLinkedIssue
		Subtasks                      []jiraLinkedIssue
		IssueLinks                    []jiraIssueLink
		Attachment                    []jiraAttachment
	}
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
		Status:         strings.TrimSpace(raw.Fields.Status.Name),
		StatusCategory: strings.TrimSpace(raw.Fields.Status.StatusCategory.Key),
		URL:            c.site() + "/browse/" + key,
	}, true
}

func (issue jiraIssue) item(c *connection) (Item, error) {
	fields := issue.Fields
	if !idPattern.MatchString(issue.ID) || domain.JiraProjectKey(issue.Key) == "" || strings.TrimSpace(fields.Summary) == "" {
		return Item{}, errMalformed
	}
	if !c.allows(fields.Project.Key) {
		return Item{}, errUnavailable
	}
	item := Item{
		ID:             issue.ID,
		Key:            issue.Key,
		Title:          fields.Summary,
		Status:         fields.Status.Name,
		StatusCategory: strings.TrimSpace(fields.Status.StatusCategory.Key),
		Assignee:       fields.Assignee.DisplayName,
		Updated:        fields.Updated,
		Body:           fields.Description,
		URL:            c.site() + "/browse/" + issue.Key,
	}
	if ref, ok := fields.Parent.issueRef(c); ok {
		item.Parent = &ref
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
		if link.OutwardIssue != nil {
			if ref, ok := link.OutwardIssue.issueRef(c); ok {
				rel := strings.TrimSpace(link.Type.Outward)
				if rel == "" {
					rel = strings.TrimSpace(link.Type.Name)
				}
				item.Links = append(item.Links, IssueLink{Relation: rel, IssueRef: ref})
			}
		} else if link.InwardIssue != nil {
			if ref, ok := link.InwardIssue.issueRef(c); ok {
				rel := strings.TrimSpace(link.Type.Inward)
				if rel == "" {
					rel = strings.TrimSpace(link.Type.Name)
				}
				item.Links = append(item.Links, IssueLink{Relation: rel, IssueRef: ref})
			}
		}
	}
	for _, att := range fields.Attachment {
		if len(item.Attachments) >= maxLinkedItems {
			break
		}
		name := strings.TrimSpace(att.Filename)
		if !idPattern.MatchString(att.ID) || name == "" {
			continue
		}
		item.Attachments = append(item.Attachments, Attachment{
			ID:       att.ID,
			Filename: name,
			MimeType: strings.TrimSpace(att.MimeType),
			Size:     att.Size,
			Created:  strings.TrimSpace(att.Created),
			Author:   strings.TrimSpace(att.Author.DisplayName),
		})
	}
	return item, nil
}

func (s *Service) searchIssues(ctx context.Context, c *connection, jql string, pos cursor) (Result, error) {
	payload := map[string]any{"jql": jql + " ORDER BY updated DESC, key ASC", "maxResults": pageSize, "fields": []string{"project", "summary", "status", "assignee", "updated"}}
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

func (s *Service) getIssue(ctx context.Context, c *connection, key string, details bool) (Item, error) {
	fields := "project,summary,status,assignee,updated"
	if details {
		fields += ",description,parent,subtasks,issuelinks,attachment"
	}
	var issue jiraIssue
	if err := s.request(ctx, c, "/rest/api/2/issue/"+key, url.Values{"fields": {fields}}, nil, &issue); err != nil {
		return Item{}, err
	}
	return issue.item(c)
}

func (s *Service) issue(ctx context.Context, c *connection, q Query, pos cursor) (Result, error) {
	key := strings.ToUpper(strings.TrimSpace(q.Key))
	if !c.allows(domain.JiraProjectKey(key)) {
		return Result{}, errUnavailable
	}
	item, err := s.getIssue(ctx, c, key, q.Operation == JiraIssue)
	if err != nil {
		return Result{}, err
	}
	if q.Operation == JiraIssue {
		return c.document(item, pos)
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
		current, err := s.getIssue(ctx, c, item.ID, false)
		if err != nil {
			return Result{}, err
		}
		if current.ID != item.ID || current.Key != item.Key {
			return Result{}, errUnavailable
		}
	}
	res := Result{Items: []Item{}}
	budget := maxChunk
	for _, comment := range page.Comments {
		if !idPattern.MatchString(comment.ID) {
			return Result{}, errMalformed
		}
		part, next, err := c.chunk(Item{ID: comment.ID, Author: comment.Author.DisplayName, Updated: comment.Updated, Body: comment.Body}, pos, budget)
		if err != nil {
			return Result{}, err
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
