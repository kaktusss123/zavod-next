package atlassian

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"unicode"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// LookupJiraIssues uses the same bounded reads and scope checks as the MCP
// tools. The supplied site is a precondition, never a destination.
func (s *Service) LookupJiraIssues(ctx context.Context, req domain.JiraLookup) (domain.JiraLookupResult, error) {
	var out domain.JiraLookupResult
	text := strings.TrimSpace(req.Query)
	if req.Site == "" || len(text) > 4096 || strings.IndexFunc(text, unicode.IsControl) >= 0 {
		return out, domain.ErrBadRequest
	}
	q := Query{Operation: JiraSearch, Text: text, expectedSite: req.Site, expectedCloudID: req.CloudID, maxChunk: maxPreviewChunk, previewOnly: true}
	switch {
	case text == "":
		q.Operation = JiraMyIssues
	case strings.Contains(text, "://") || strings.HasPrefix(text, "//"):
		key := jiraURLKey(req.Site, text)
		if domain.JiraProjectKey(key) == "" {
			return out, domain.ErrBadRequest
		}
		q.Operation, q.Key = JiraIssue, key
	case domain.JiraProjectKey(strings.ToUpper(text)) != "":
		q.Operation, q.Key = JiraIssue, text
	case len(text) > 512:
		return out, domain.ErrBadRequest
	}

	result, err := s.Query(ctx, q)
	switch {
	case errors.Is(err, errBadQuery), errors.Is(err, errAmbiguousOR):
		return out, domain.ErrBadRequest
	case errors.Is(err, errCredentials), errors.Is(err, errRevoked), errors.Is(err, errStorage):
		// A Jira login failure must not invalidate the browser's Zavod session.
		return out, domain.ErrConflict
	case errors.Is(err, errUnavailable):
		return out, domain.ErrNotFound
	case err != nil:
		return out, err
	}
	out.Issues = make([]domain.JiraIssue, 0, len(result.Items))
	out.Truncated = result.NextCursor != ""
	for _, item := range result.Items {
		issue := domain.JiraIssue{
			Key:            item.Key,
			Title:          item.Title,
			URL:            item.URL,
			Status:         item.Status,
			StatusCategory: item.StatusCategory,
		}
		if q.Operation == JiraIssue {
			issue.Description = &item.Body
		}
		out.Issues = append(out.Issues, issue)
	}
	return out, nil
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
