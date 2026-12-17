package atlassian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	if got.AttachmentsTotal != 1 || got.AttachmentsTruncated {
		t.Fatalf("attachmentsTotal=%d truncated=%v, want 1/false", got.AttachmentsTotal, got.AttachmentsTruncated)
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

func TestDownloadJiraAttachmentBeyondFirstFiftyAndGuards(t *testing.T) {
	type attJSON struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
		MimeType string `json:"mimeType"`
		Size     int64  `json:"size"`
	}
	attachments := make([]attJSON, 0, 52)
	for i := 1; i <= 51; i++ {
		attachments = append(attachments, attJSON{
			ID:       fmt.Sprintf("%d", 50000+i),
			Filename: fmt.Sprintf("file-%02d.txt", i),
			MimeType: "text/plain",
			Size:     13,
		})
	}
	// Include one invalid entry with an empty filename to verify it is neither
	// counted in AttachmentsTotal nor accepted for download.
	attachments = append(attachments, attJSON{ID: "59999", Filename: "   ", MimeType: "text/plain", Size: 5})
	rawAtts, err := json.Marshal(attachments)
	if err != nil {
		t.Fatal(err)
	}
	issue50 := fmt.Sprintf(`{"id":"500","key":"APP-50","fields":{"project":{"key":"APP"},"summary":"Many attachments","attachment":%s}}`, rawAtts)
	issue51 := fmt.Sprintf(`{"id":"501","key":"APP-51","fields":{"project":{"key":"APP"},"summary":"Other issue","attachment":[{"id":"90001","filename":"foreign.txt","mimeType":"text/plain","size":7},{"id":"90002","filename":"huge.bin","mimeType":"application/octet-stream","size":%d}]}}`, maxAttachmentBytes+1)
	movedIssue := `{"id":"502","key":"APP-99","fields":{"project":{"key":"OTHER"},"summary":"Moved out of scope","attachment":[{"id":"50051","filename":"file-51.txt","mimeType":"text/plain","size":13}]}}`

	var blockDownload atomic.Bool
	downloadStarted := make(chan struct{})
	downloadRelease := make(chan struct{})
	var forbiddenDownloads atomic.Int32

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-50":
			_, _ = fmt.Fprint(w, issue50)
		case "/rest/api/2/issue/APP-51":
			_, _ = fmt.Fprint(w, issue51)
		case "/rest/api/2/issue/APP-99":
			_, _ = fmt.Fprint(w, movedIssue)
		case "/secure/attachment/50050/file-50.txt":
			_, _ = fmt.Fprint(w, "payload-50050")
		case "/secure/attachment/50051/file-51.txt":
			if blockDownload.Load() {
				close(downloadStarted)
				select {
				case <-downloadRelease:
				case <-r.Context().Done():
					return
				}
			}
			_, _ = fmt.Fprint(w, "payload-50051")
		default:
			if strings.HasPrefix(r.URL.Path, "/secure/attachment/") {
				forbiddenDownloads.Add(1)
			}
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	// jira_get_issue keeps the rendered attachment list bounded to 50 while
	// explicitly reporting the true valid count and truncation state.
	got := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-50"}).Items[0]
	if len(got.Attachments) != maxLinkedItems {
		t.Fatalf("len(attachments) = %d, want %d", len(got.Attachments), maxLinkedItems)
	}
	if got.AttachmentsTotal != 51 || !got.AttachmentsTruncated {
		t.Fatalf("attachmentsTotal=%d truncated=%v, want 51/true", got.AttachmentsTotal, got.AttachmentsTruncated)
	}

	sessionDir := t.TempDir()
	// Both attachment 50 and attachment 51 (beyond the 50-item summary cap) must download.
	for _, tc := range []struct {
		id, want string
	}{
		{"50050", "payload-50050"},
		{"50051", "payload-50051"},
	} {
		dl, err := s.DownloadJiraAttachment(t.Context(), "APP-50", tc.id, sessionDir)
		if err != nil {
			t.Fatalf("DownloadJiraAttachment(%s): %v", tc.id, err)
		}
		raw, err := os.ReadFile(dl.Path)
		if err != nil || string(raw) != tc.want {
			t.Fatalf("downloaded %s = %q, err=%v, want %q", tc.id, string(raw), err, tc.want)
		}
	}

	// Non-existent ID (52nd), foreign attachment ID, invalid empty-filename
	// entry, >20 MiB attachment, and disallowed project (by key or moved project)
	// must all be rejected before downloading bytes.
	for _, tc := range []struct {
		key, attID string
		wantErr    error
		wantSubstr string
	}{
		{"APP-50", "50052", errUnavailable, ""},
		{"APP-50", "90001", errUnavailable, ""},
		{"APP-50", "59999", errUnavailable, ""},
		{"APP-51", "90002", nil, "20 MiB"},
		{"OTHER-1", "50051", errUnavailable, ""},
		{"APP-99", "50051", errUnavailable, ""},
	} {
		_, err := s.DownloadJiraAttachment(t.Context(), tc.key, tc.attID, sessionDir)
		if err == nil {
			t.Errorf("expected error for (%s, %s)", tc.key, tc.attID)
			continue
		}
		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Errorf("DownloadJiraAttachment(%s, %s) err = %v, want %v", tc.key, tc.attID, err, tc.wantErr)
		}
		if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
			t.Errorf("DownloadJiraAttachment(%s, %s) err = %q, want substring %q", tc.key, tc.attID, err.Error(), tc.wantSubstr)
		}
	}
	if forbiddenDownloads.Load() != 0 {
		t.Fatalf("rejected requests triggered %d attachment downloads", forbiddenDownloads.Load())
	}

	// Revoking the connection mid-download must reject the result and leave no file.
	revokedDir := t.TempDir()
	blockDownload.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.DownloadJiraAttachment(ctx, "APP-50", "50051", revokedDir)
		done <- err
	}()
	select {
	case <-downloadStarted:
	case err := <-done:
		t.Fatalf("download did not reach server: %v", err)
	}
	if err := s.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	close(downloadRelease)
	if err := <-done; !errors.Is(err, errRevoked) {
		t.Fatalf("mid-download revocation err = %v, want %v", err, errRevoked)
	}
	if entries, err := os.ReadDir(revokedDir); err != nil || len(entries) != 0 {
		t.Fatalf("revoked download created files in session dir: %v %v", entries, err)
	}
}

func TestJiraIssueContinuationOmitsListMetadata(t *testing.T) {
	longDesc := strings.Repeat("d", 36000)
	richLong := fmt.Sprintf(`{
		"id":"201",
		"key":"APP-201",
		"fields":{
			"project":{"key":"APP"},
			"summary":"Long description issue",
			"description":%q,
			"status":{"name":"Open"},
			"fixVersions":[{"name":"v1"}],
			"subtasks":[{"key":"APP-202","fields":{"summary":"Sub"}}],
			"issuelinks":[{"type":{"name":"Blocks","outward":"blocks"},"outwardIssue":{"key":"APP-203","fields":{"summary":"Link"}}}],
			"attachment":[{"id":"701","filename":"a.txt","mimeType":"text/plain","size":10}]
		}
	}`, longDesc)
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-201":
			_, _ = fmt.Fprint(w, richLong)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	first := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-201"})
	if first.NextCursor == "" {
		t.Fatal("expected Jira issue description to paginate")
	}
	if len(first.Items[0].FixVersions) != 1 || len(first.Items[0].Subtasks) != 1 || len(first.Items[0].Links) != 1 || len(first.Items[0].Attachments) != 1 {
		t.Fatalf("chunk 1 missing list metadata: %+v", first.Items[0])
	}
	second := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-201", Cursor: first.NextCursor})
	if second.NextCursor != "" {
		t.Fatalf("expected final chunk, got cursor %q", second.NextCursor)
	}
	if first.Items[0].Body+second.Items[0].Body != longDesc {
		t.Fatalf("reassembled description len=%d, want %d", len(first.Items[0].Body+second.Items[0].Body), len(longDesc))
	}
	if len(second.Items[0].FixVersions) != 0 || len(second.Items[0].Subtasks) != 0 || len(second.Items[0].Links) != 0 || len(second.Items[0].Attachments) != 0 || second.Items[0].AttachmentsTotal != 0 {
		t.Fatalf("continuation must omit list metadata: %+v", second.Items[0])
	}
}
