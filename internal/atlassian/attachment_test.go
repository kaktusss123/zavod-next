package atlassian

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestJiraIssueMetadataLinksAndScopeFiltering(t *testing.T) {
	richIssue := `{
		"id":"101",
		"key":"APP-10",
		"fields":{
			"project":{"key":"APP"},
			"summary":"Main task",
			"description":"Investigate incident",
			"status":{"name":"In Progress","statusCategory":{"key":"indeterminate"}},
			"assignee":{"displayName":"Alice"},
			"parent":{"key":"APP-1","fields":{"summary":"Epic","status":{"name":"Open","statusCategory":{"key":"new"}}}},
			"subtasks":[
				{"key":"APP-11","fields":{"summary":"Sub 1","status":{"name":"Done","statusCategory":{"key":"done"}}}},
				{"key":"SEC-2","fields":{"summary":"Secret sub","status":{"name":"Open"}}}
			],
			"issuelinks":[
				{"type":{"name":"Blocks","outward":"blocks","inward":"is blocked by"},"outwardIssue":{"key":"APP-12","fields":{"summary":"Downstream","status":{"name":"To Do","statusCategory":{"key":"new"}}}}},
				{"type":{"name":"Relates","outward":"relates to","inward":"relates to"},"inwardIssue":{"key":"OPS-9","fields":{"summary":"Upstream incident","status":{"name":"Done","statusCategory":{"key":"done"}}}}}
			],
			"attachment":[
				{"id":"501","filename":"stack trace.log","mimeType":"text/plain","size":42,"created":"2026-06-01T10:00:00Z","author":{"displayName":"Bob"}}
			]
		}
	}`
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/issue/APP-10":
			if !strings.Contains(r.URL.Query().Get("fields"), "issuelinks") || !strings.Contains(r.URL.Query().Get("fields"), "attachment") {
				t.Errorf("missing links/attachment fields: %s", r.URL.RawQuery)
			}
			_, _ = fmt.Fprint(w, richIssue)
		default:
			http.NotFound(w, r)
		}
	})

	// Restricted scope ["APP"] filters out SEC-2 and OPS-9 links.
	mustConnect(t, s, jira, login)
	res := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-10"})
	got := res.Items[0]
	if got.StatusCategory != "indeterminate" {
		t.Fatalf("statusCategory = %q, want indeterminate", got.StatusCategory)
	}
	if got.Parent == nil || got.Parent.Key != "APP-1" {
		t.Fatalf("parent = %+v", got.Parent)
	}
	if len(got.Subtasks) != 1 || got.Subtasks[0].Key != "APP-11" {
		t.Fatalf("subtasks with restricted scope = %+v", got.Subtasks)
	}
	if len(got.Links) != 1 || got.Links[0].Key != "APP-12" || got.Links[0].Relation != "blocks" {
		t.Fatalf("links with restricted scope = %+v", got.Links)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].ID != "501" || got.Attachments[0].Filename != "stack trace.log" {
		t.Fatalf("attachments = %+v", got.Attachments)
	}

	// Wildcard scope ["*"] exposes the full cross-project dependency chain.
	login.Scope = []string{"*"}
	mustConnect(t, s, jira, login)
	allRes := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-10"})
	allItem := allRes.Items[0]
	if len(allItem.Subtasks) != 2 || len(allItem.Links) != 2 || allItem.Links[1].Key != "OPS-9" || allItem.Links[1].Relation != "relates to" {
		t.Fatalf("wildcard scope should include cross-project chain: subtasks=%+v links=%+v", allItem.Subtasks, allItem.Links)
	}
}

func TestDownloadJiraAttachmentCloudRedirectStripsCredentials(t *testing.T) {
	const payload = "PNG-BINARY-CONTENT"
	var sawRedirectAuth bool
	var baseURL string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"acc-1","displayName":"Cloud User"}`)
		case "/rest/api/2/issue/APP-10":
			_, _ = fmt.Fprint(w, `{"id":"101","key":"APP-10","fields":{"project":{"key":"APP"},"summary":"Main","attachment":[{"id":"501","filename":"скриншот ошибки.png","mimeType":"image/png","size":18},{"id":"502","filename":"evil.txt","mimeType":"text/plain","size":10}]}}`)
		case "/rest/api/2/attachment/content/501":
			if _, _, ok := r.BasicAuth(); !ok {
				t.Error("expected basic auth on Cloud attachment content endpoint")
			}
			w.Header().Set("Location", baseURL+"/media/501?token=presigned")
			w.WriteHeader(http.StatusSeeOther)
		case "/rest/api/2/attachment/content/502":
			w.Header().Set("Location", "https://evil.example.invalid/steal")
			w.WriteHeader(http.StatusSeeOther)
		case "/media/501":
			if r.Header.Get("Authorization") != "" {
				sawRedirectAuth = true
			}
			_, _ = fmt.Fprint(w, payload)
		default:
			http.NotFound(w, r)
		}
	})
	baseURL = login.BaseURL
	if s.client.Timeout != 0 {
		t.Fatalf("s.client.Timeout = %v, want 0 so attachment downloads honor their 60s request context", s.client.Timeout)
	}
	login.Edition = cloud
	login.Email = "user@example.org"
	mustConnect(t, s, jira, login)

	sessionDir := t.TempDir()
	dl, err := s.DownloadJiraAttachment(t.Context(), "app-10", "501", sessionDir)
	if err != nil {
		t.Fatalf("DownloadJiraAttachment: %v", err)
	}
	if sawRedirectAuth {
		t.Fatal("Authorization header leaked to pre-signed redirect target")
	}
	if dl.IssueKey != "APP-10" || dl.AttachmentID != "501" || dl.Size != int64(len(payload)) {
		t.Fatalf("unexpected download metadata: %+v", dl)
	}
	if !strings.HasPrefix(dl.Path, filepath.Join(sessionDir, "uploads", "jira-attachments")+string(os.PathSeparator)) {
		t.Fatalf("path escaped uploads/jira-attachments: %s", dl.Path)
	}
	raw, err := os.ReadFile(dl.Path)
	if err != nil || string(raw) != payload {
		t.Fatalf("downloaded file mismatch: %q, %v", string(raw), err)
	}

	// Untrusted redirect host must be rejected.
	if _, err := s.DownloadJiraAttachment(t.Context(), "APP-10", "502", sessionDir); err == nil {
		t.Fatal("expected error for untrusted Cloud redirect host")
	}
	// Attachment not belonging to APP-10 must be rejected.
	if _, err := s.DownloadJiraAttachment(t.Context(), "APP-10", "999", sessionDir); err == nil {
		t.Fatal("expected error for unknown attachment ID")
	}
}

func TestDownloadJiraAttachmentDataCenterAndGuards(t *testing.T) {
	const logText = "line1\nline2\n"
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"dc-user"}`)
		case "/rest/api/2/issue/APP-7":
			_, _ = fmt.Fprint(w, `{"id":"77","key":"APP-7","fields":{"project":{"key":"APP"},"summary":"Bug","attachment":[{"id":"601","filename":"app log.txt","mimeType":"text/plain","size":12},{"id":"602","filename":"secret.txt","mimeType":"text/plain","size":50}]}}`)
		case "/secure/attachment/601/app log.txt":
			if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
				t.Errorf("missing Bearer auth on DC download")
			}
			_, _ = fmt.Fprint(w, logText)
		case "/secure/attachment/602/secret.txt":
			_, _ = fmt.Fprint(w, "reflected "+fixtureToken)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	sessionDir := t.TempDir()
	dl, err := s.DownloadJiraAttachment(t.Context(), "APP-7", "601", sessionDir)
	if err != nil {
		t.Fatalf("DC DownloadJiraAttachment: %v", err)
	}
	if !strings.HasSuffix(dl.Path, "APP-7-601-app_log.txt") {
		t.Fatalf("unexpected sanitized filename: %s", dl.Path)
	}
	// Credential reflection inside attachment body must be blocked.
	if _, err := s.DownloadJiraAttachment(t.Context(), "APP-7", "602", sessionDir); err == nil {
		t.Fatal("expected credential reflection in attachment to fail")
	}
	// Out-of-scope issue must be rejected.
	if _, err := s.DownloadJiraAttachment(t.Context(), "OTHER-1", "601", sessionDir); err == nil {
		t.Fatal("expected out-of-scope issue attachment download to fail")
	}
	// Ensure NormalizeSessionTask rejects invalid keys/URLs.
	if _, err := domain.NormalizeSessionTask(&domain.SessionTask{Key: "BAD KEY"}); err == nil {
		t.Fatal("expected whitespace task key to fail")
	}
}
