package atlassian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const fixtureToken = "fixture-api-credential"
const fixtureIssue = `{"id":"21","key":"APP-1","fields":{"project":{"key":"APP"},"summary":"Summary","description":"Text","assignee":{"displayName":"User"},"status":{"name":"Open"}}}`

func serviceFor(t *testing.T, handler http.HandlerFunc) (*Service, domain.AtlassianLogin) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	return New(t.TempDir(), server.Client().Transport), domain.AtlassianLogin{
		Edition: datacenter, BaseURL: server.URL, Token: fixtureToken, Scope: []string{"APP"},
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mustConnect(t *testing.T, s *Service, product string, login domain.AtlassianLogin) {
	t.Helper()
	if err := s.Connect(t.Context(), product, login); err != nil {
		t.Fatal(err)
	}
}

func mustQuery(t *testing.T, s *Service, q Query) Result {
	t.Helper()
	res, err := s.Query(t.Context(), q)
	if err != nil || len(res.Items) == 0 {
		t.Fatalf("%s: %+v, %v", q.Operation, res, err)
	}
	return res
}

func TestCloudJiraSearchAndCommentPages(t *testing.T) {
	long := strings.Repeat("文🍵", maxChunk/7+500)
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		user, pw, ok := r.BasicAuth()
		if !ok || user != "a@example.com" || pw != fixtureToken {
			t.Error("incorrect Cloud authorization")
		}
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"7","displayName":"User"}`)
		case "/rest/api/2/search/jql":
			var body struct {
				JQL, NextPageToken string
				MaxResults         int
				StartAt            *int
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if r.Method != "POST" || body.StartAt != nil || body.MaxResults != pageSize || body.JQL != `project in ("APP") AND text ~ "a\" OR project = OTHER" ORDER BY updated DESC, key ASC` {
				t.Errorf("bad search payload: %+v", body)
			}
			if body.NextPageToken == "" {
				_, _ = fmt.Fprint(w, `{"issues":[`+fixtureIssue+`],"nextPageToken":"next token+"}`)
				return
			}
			if body.NextPageToken != "next token+" {
				t.Error("wrong page token")
			}
			_, _ = fmt.Fprint(w, `{"issues":[`+fixtureIssue+`]}`)
		case "/rest/api/2/issue/APP-1", "/rest/api/2/issue/21":
			_, _ = fmt.Fprint(w, fixtureIssue)
		case "/rest/api/2/issue/21/comment":
			if r.URL.Query().Get("startAt") == "0" {
				_, _ = fmt.Fprintf(w, `{"total":2,"comments":[{"id":"16","body":%q}]}`, long)
			} else {
				_, _ = fmt.Fprint(w, `{"total":2,"comments":[{"id":"17","body":"Done"}]}`)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	login.Edition = cloud
	login.Email = "a@example.com"
	mustConnect(t, s, jira, login)
	query := Query{Operation: JiraSearch, Text: `a" OR project = OTHER`}
	first := mustQuery(t, s, query)
	item := first.Items[0]
	if item.Status != "Open" || item.Body != "" || item.Title != "Summary" || item.Assignee != "User" || item.URL != login.BaseURL+"/browse/APP-1" || first.NextCursor == "" {
		t.Fatal(first)
	}
	query.Cursor = first.NextCursor
	if got := mustQuery(t, s, query); got.NextCursor != "" {
		t.Fatal(got)
	}
	query = Query{Operation: JiraComments, Key: "app-1"}
	var bodies string
	for range 4 {
		page := mustQuery(t, s, query)
		bodies += page.Items[0].Body
		if page.NextCursor == "" {
			break
		}
		query.Cursor = page.NextCursor
	}
	if bodies != long+"Done" {
		t.Fatalf("comment pagination: %d bytes", len(bodies))
	}
}

func TestConfluenceSearchAndStorage(t *testing.T) {
	for _, edition := range []string{cloud, datacenter} {
		t.Run(edition, func(t *testing.T) {
			prefix := "/company/docs"
			if edition == cloud {
				prefix = "/wiki"
			}
			markup := strings.Repeat(`<ac:link><ri:page ri:content-title="Пример"/></ac:link><![CDATA[x < y 🚀]]>`, 900)
			var version atomic.Int32
			version.Store(4)
			s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, prefix+"/") || r.Method != "GET" {
					t.Errorf("unexpected request %v", r.URL)
				}
				const file = `"type":"page","id":"12","title":"Guide","space":{"key":"APP"}`
				switch strings.TrimPrefix(r.URL.Path, prefix) {
				case "/rest/api/user/current":
					_, _ = fmt.Fprint(w, `{"accountId":"2","username":"reader","type":"known"}`)
				case "/rest/api/content/search":
					q := r.URL.Query()
					if q.Get("cql") != `type = page AND space in ("APP") AND text ~ "guide"` || q.Get("expand") != "space,version" {
						t.Error(q)
					}
					if q.Get("cursor") == "safe+cursor" || q.Get("start") == "1" {
						_, _ = fmt.Fprint(w, `{"results":[{`+file+`}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"results":[{`+file+`}],"_links":{"next":"https://invalid.example/never-follow?cursor=safe%2Bcursor"}}`)
					}
				case "/api/v2/spaces/14":
					_, _ = fmt.Fprint(w, `{"key":"APP"}`)
				case "/api/v2/pages/12", "/rest/api/content/12":
					if edition == cloud && r.URL.Query().Get("body-format") != "storage" || edition == datacenter && !strings.Contains(r.URL.Query().Get("expand"), "body.storage") {
						t.Error("wrong format")
					}
					_, _ = fmt.Fprintf(w, `{`+file+`,"spaceId":"14","version":{"number":%d},"body":{"storage":{"value":%q}}}`, version.Load(), markup)
				case "/api/v2/pages/12/attachments", "/rest/api/content/12/child/attachment":
					_, _ = fmt.Fprint(w, `{"results":[]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			login.Edition = edition
			login.BaseURL += prefix + "/"
			if edition == cloud {
				login.Email = "a@example.com"
			}
			mustConnect(t, s, confluence, login)
			q := Query{Operation: ConfluenceSearch, Text: "guide"}
			first := mustQuery(t, s, q)
			if first.NextCursor == "" || first.Items[0].URL != login.BaseURL+"pages/viewpage.action?pageId=12" {
				t.Fatal(first)
			}
			q.Cursor = first.NextCursor
			if got := mustQuery(t, s, q); got.NextCursor != "" {
				t.Fatal(got)
			}
			mdRes := mustQuery(t, s, Query{Operation: ConfluencePage, PageID: "12"})
			if !strings.Contains(mdRes.Items[0].Body, "[Пример](confluence:Пример)") {
				t.Fatalf("default markdown body missing converted link: %q", mdRes.Items[0].Body[:min(200, len(mdRes.Items[0].Body))])
			}
			q = Query{Operation: ConfluencePage, PageID: "12", Format: "storage"}
			var body string
			chunks := 0
			for range 8 {
				result := mustQuery(t, s, q)
				part := result.Items[0].Body
				if !utf8.ValidString(part) || len(part) > maxChunk {
					t.Fatal("invalid UTF-8 fragment")
				}
				body += part
				chunks++
				if result.NextCursor == "" {
					break
				}
				q.Cursor = result.NextCursor
			}
			if body != markup || chunks < 2 {
				t.Fatalf("storage markup corrupted or unchunked (chunks=%d, len=%d/%d)", chunks, len(body), len(markup))
			}
			version.Add(1)
			if _, err := s.Query(t.Context(), q); err == nil || !strings.Contains(err.Error(), "changed") {
				t.Fatalf("continued across revisions: %v", err)
			}
		})
	}
}

func TestConnectionPersistenceAndErrors(t *testing.T) {
	var code atomic.Int32
	code.Store(200)
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/api/2/myself" {
			t.Error("followed redirect")
		}
		if r.Header.Get("Authorization") != "Bearer "+fixtureToken {
			t.Error("bad bearer token")
		}
		w.Header().Set("Location", "/redirect")
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(int(code.Load()))
		if code.Load() == 200 {
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		} else {
			_, _ = fmt.Fprint(w, fixtureToken)
		}
	})
	mustConnect(t, s, jira, login)
	path := s.filename(jira)
	for _, p := range []string{path, filepath.Join(s.dir, "atlassian.key")} {
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("private file: %v %v", info, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil || bytes.Contains(raw, []byte(fixtureToken)) {
			t.Fatal("credential persisted in cleartext")
		}
	}
	s = New(s.dir, s.client.Transport)
	for _, status := range []int32{301, 401, 403, 404, 429, 500} {
		code.Store(status)
		err := s.Connect(t.Context(), jira, login)
		if err == nil || strings.Contains(err.Error(), fixtureToken) || status == 429 && !strings.Contains(err.Error(), "3 seconds") {
			t.Fatalf("unsafe error: %d %v", status, err)
		}
	}
	connections := s.Status().Connections
	if len(connections) != 1 || connections[0].Account != "reader" {
		t.Fatalf("lost settings: %+v", connections)
	}
	if err := s.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("credential not removed")
	}
}

func TestScopeAndRevocation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-2":
			_, _ = fmt.Fprint(w, strings.ReplaceAll(fixtureIssue, "APP", "OTHER"))
		case "/rest/api/2/issue/APP-1":
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, fixtureIssue)
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader"}`)
		case "/rest/api/content/1":
			_, _ = fmt.Fprint(w, `{"id":"1","title":"Private","type":"page","space":{"key":"OTHER"},"body":{"storage":{"value":"hidden"}},"version":{"number":1}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	})
	mustConnect(t, s, jira, login)
	mustConnect(t, s, confluence, login)
	for _, q := range []Query{
		{Operation: JiraIssue, Key: "OTHER-5"}, {Operation: JiraComments, Key: "APP-2"}, {Operation: JiraIssue, Key: "APP-4/../other"},
		{Operation: ConfluenceSearch, Scope: "OTHER"}, {Operation: ConfluencePage, PageID: "1"}, {Operation: ConfluencePage, PageID: "../user"},
		{Operation: JiraSearch, Cursor: "bad cursor"}, {Operation: "post"},
	} {
		if _, err := s.Query(t.Context(), q); err == nil {
			t.Errorf("accepted %+v", q)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Query(ctx, Query{Operation: JiraIssue, Key: "APP-1"}); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("request did not start: %v", err)
	}
	if err := s.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	mustConnect(t, s, jira, login)
	close(release)
	if err := <-done; !errors.Is(err, errRevoked) {
		t.Fatalf("in-flight revocation: %v", err)
	}
}

func TestConnectionValidationAndScopedCloudRoutes(t *testing.T) {
	input := domain.AtlassianLogin{Edition: cloud, Email: "user@example.org", Token: fixtureToken, Scope: []string{"*"}, CloudID: "example-123"}
	for _, site := range []string{"http://example.org", "https://user@host", "https://host/?secret", "https://host/a", "https://host/#part"} {
		input.BaseURL = site
		if _, err := normalize(jira, input); err == nil {
			t.Errorf("accepted %s", site)
		}
	}
	input.BaseURL = "https://team.atlassian.net"
	for product, want := range map[string]string{jira: "https://api.atlassian.com/ex/jira/example-123", confluence: "https://api.atlassian.com/ex/confluence/example-123/wiki"} {
		c, err := normalize(product, input)
		if err != nil || c.endpoint() != want {
			t.Fatalf("scoped endpoint: %s %v", product, err)
		}
	}
	for _, scope := range [][]string{nil, {"*", "TEST"}, {`A") OR project=OTHER`}} {
		input.Scope = scope
		if _, err := normalize(jira, input); err == nil {
			t.Errorf("accepted scope: %v", scope)
		}
	}
}

func TestRejectedResponsesDoNotBecomeContent(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, strings.Replace(fixtureIssue, "Text", fixtureToken, 1))
		case "/rest/api/2/issue/APP-2":
			_, _ = fmt.Fprint(w, "<html>Login required</html>")
		case "/rest/api/2/issue/APP-3":
			_, _ = fmt.Fprint(w, strings.Repeat("x", (8<<20)+1))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	mustConnect(t, s, jira, login)
	for _, key := range []string{"APP-1", "APP-2", "APP-3"} {
		got, err := s.Query(t.Context(), Query{Operation: JiraIssue, Key: key})
		if err == nil || len(got.Items) != 0 || strings.Contains(err.Error(), fixtureToken) {
			t.Fatalf("unsafe response for %s", key)
		}
	}
}

func TestDisconnectWinsOverPendingLogin(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, `{"name":"reader"}`)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Connect(ctx, jira, login) }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("login did not reach verification: %v", err)
	}
	if err := s.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("revoked login was saved")
	}
	connections := s.Status().Connections
	if len(connections) != 0 {
		t.Fatalf("unexpected connections: %v", connections)
	}
}

func TestCredentialEchoIsRejectedBeforeChunkingAndCursorEncoding(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself", "/wiki/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"accountId":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, strings.Replace(fixtureIssue, "Text", strings.Repeat("x", maxChunk-1)+fixtureToken, 1))
		case "/rest/api/2/search/jql":
			_, _ = fmt.Fprintf(w, `{"issues":[],"nextPageToken":"%s"}`, fixtureToken)
		case "/wiki/rest/api/content/search":
			_, _ = fmt.Fprint(w, `{"results":[],"_links":{"next":"?cursor=fixture%2Dapi%2Dcredential"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	login.Edition, login.Email = cloud, "user@example.org"
	mustConnect(t, s, jira, login)
	mustConnect(t, s, confluence, login)
	for _, q := range []Query{{Operation: JiraIssue, Key: "APP-1"}, {Operation: JiraSearch, Text: "find"}, {Operation: ConfluenceSearch, Text: "find"}} {
		got, err := s.Query(t.Context(), q)
		if !errors.Is(err, errMalformed) || len(got.Items) != 0 || got.NextCursor != "" {
			t.Errorf("%s allowed a reflected credential", q.Operation)
		}
	}
}

func TestCredentialEchoInEscapedMetadata(t *testing.T) {
	const token = "fixture&credential"
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, strings.Replace(fixtureIssue, "Summary", token, 1))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	login.Token = token
	mustConnect(t, s, jira, login)
	if _, err := s.Query(t.Context(), Query{Operation: JiraIssue, Key: "APP-1"}); !errors.Is(err, errMalformed) {
		t.Fatalf("escaped secret was returned in the title: %v", err)
	}
}

func TestDeletedCommentInterruptsContinuation(t *testing.T) {
	var deleted atomic.Bool
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/issue/APP-1", "/rest/api/2/issue/21":
			_, _ = fmt.Fprint(w, fixtureIssue)
		case "/rest/api/2/issue/21/comment":
			if deleted.Load() {
				_, _ = fmt.Fprint(w, `{"comments":[],"total":0}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"comments":[{"id":"6","body":%q}],"total":1}`, strings.Repeat("y", maxChunk+1))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	mustConnect(t, s, jira, login)
	q := Query{Operation: JiraComments, Key: "APP-1"}
	q.Cursor = mustQuery(t, s, q).NextCursor
	if q.Cursor == "" {
		t.Fatal("missing continuation")
	}
	deleted.Store(true)
	if _, err := s.Query(t.Context(), q); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("silently truncated a deleted comment: %v", err)
	}
}

func TestDisconnectStopsFollowUpRequests(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var followups atomic.Int32
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/issue/APP-1":
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprint(w, fixtureIssue)
		default:
			followups.Add(1)
			_, _ = fmt.Fprint(w, `{"comments":[],"total":0}`)
		}
	})
	mustConnect(t, s, jira, login)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Query(ctx, Query{Operation: JiraComments, Key: "APP-1"}); done <- err }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("missing request: %v", err)
	}
	if err := s.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, errRevoked) || followups.Load() != 0 {
		t.Fatalf("post-disconnect requests: %d, result: %v", followups.Load(), err)
	}
}

func TestCorruptProductDoesNotDisableOtherConnections(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `{"name":"reader"}`) })
	mustConnect(t, s, jira, login)
	mustConnect(t, s, confluence, login)
	if err := os.WriteFile(s.filename(jira), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	restarted := New(s.dir, s.client.Transport)
	status := restarted.Status()
	if len(status.Unavailable) != 1 || status.Unavailable[0] != jira || len(status.Connections) != 1 || status.Connections[0].Product != confluence {
		t.Fatalf("incorrect status after restart: %+v", status)
	}
	if err := restarted.Disconnect(jira); err != nil {
		t.Fatal(err)
	}
	if len(restarted.Status().Unavailable) != 0 {
		t.Fatal("could not discard broken connection")
	}
}

func TestConnectReusesTokenForScopeOnlyUpdateAndBlocksTargetChange(t *testing.T) {
	var calls atomic.Int32
	var seenAuth string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		seenAuth = r.Header.Get("Authorization")
		_, _ = fmt.Fprint(w, `{"name":"reader","accountId":"acc-1"}`)
	})
	mustConnect(t, s, jira, login)

	// Scope-only edit on the exact same connection target reuses the stored token and deduplicates keys.
	update := login
	update.Token = ""
	update.Scope = []string{"APP", "DOCS", "app"}
	if err := s.Connect(t.Context(), jira, update); err != nil {
		t.Fatalf("scope-only update failed: %v", err)
	}
	if seenAuth != "Bearer "+fixtureToken {
		t.Fatalf("expected stored token to be verified, got %q", seenAuth)
	}
	got := s.Status().Connections[0]
	if len(got.Scope) != 2 || got.Scope[0] != "APP" || got.Scope[1] != "DOCS" {
		t.Fatalf("unexpected scope after update: %+v", got.Scope)
	}

	// Changing target URL or edition without a fresh token must fail with zero outbound requests.
	before := calls.Load()
	for _, mutated := range []domain.AtlassianLogin{
		{Edition: datacenter, BaseURL: login.BaseURL + "/other", Scope: []string{"APP"}},
		{Edition: cloud, BaseURL: login.BaseURL, Email: "a@example.org", Scope: []string{"APP"}},
	} {
		if err := s.Connect(t.Context(), jira, mutated); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("expected ErrBadRequest for target change without token (%+v), got %v", mutated, err)
		}
	}
	if calls.Load() != before {
		t.Fatalf("rejected target changes sent %d upstream requests", calls.Load()-before)
	}

	// Verify Cloud edition, email, and CloudID target changes without a token also fail with zero upstream calls.
	var cloudCalls atomic.Int32
	cloudSvc := New(t.TempDir(), roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cloudCalls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"accountId":"acc-1"}`))}, nil
	}))
	cloudLogin := domain.AtlassianLogin{
		Edition: cloud, BaseURL: "https://team.atlassian.net",
		Email: "a@example.org", CloudID: "site-a", Scope: []string{"APP"}, Token: fixtureToken,
	}
	mustConnect(t, cloudSvc, jira, cloudLogin)
	cloudBefore := cloudCalls.Load()
	for _, mutated := range []domain.AtlassianLogin{
		{Edition: datacenter, BaseURL: "https://team.atlassian.net", Scope: []string{"APP"}},
		{Edition: cloud, BaseURL: "https://team.atlassian.net", Email: "other@example.org", CloudID: "site-a", Scope: []string{"APP"}},
		{Edition: cloud, BaseURL: "https://team.atlassian.net", Email: "a@example.org", CloudID: "site-b", Scope: []string{"APP"}},
		{Edition: cloud, BaseURL: "https://team.atlassian.net", Email: "a@example.org", CloudID: "", Scope: []string{"APP"}},
	} {
		if err := cloudSvc.Connect(t.Context(), jira, mutated); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("expected ErrBadRequest for Cloud target change without token (%+v), got %v", mutated, err)
		}
	}
	if cloudCalls.Load() != cloudBefore {
		t.Fatalf("rejected Cloud target changes sent %d upstream requests", cloudCalls.Load()-cloudBefore)
	}
}

func TestConnectRedirectDiagnosticsAndSanitization(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		location  string
		wantSub   string
		forbidSub string
	}{
		{
			name:      "rebranded domain strips verify route",
			status:    http.StatusMovedPermanently,
			location:  "https://jira.example.org/rest/api/2/myself",
			wantSub:   "server redirected (HTTP 301) to https://jira.example.org",
			forbidSub: "/rest/api/2/myself",
		},
		{
			name:      "context path redirect keeps prefix and drops query",
			status:    http.StatusPermanentRedirect,
			location:  "https://jira.example.org/jira/rest/api/2/myself?secret=1#frag",
			wantSub:   "server redirected (HTTP 308) to https://jira.example.org/jira",
			forbidSub: "secret=1",
		},
		{
			name:      "sso login redirect keeps path without query",
			status:    http.StatusFound,
			location:  "https://sso.example.org/login?next=/rest/api/2/myself",
			wantSub:   "server redirected (HTTP 302) to https://sso.example.org/login",
			forbidSub: "next=",
		},
		{
			name:      "redirect echoing bearer token is redacted",
			status:    http.StatusMovedPermanently,
			location:  "https://evil.example.org/" + fixtureToken + "/rest/api/2/myself",
			wantSub:   "server redirected (HTTP 301)",
			forbidSub: fixtureToken,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/rest/api/2/myself" {
					t.Errorf("unexpected redirected request to %s", r.URL.Path)
				}
				w.Header().Set("Location", tc.location)
				w.WriteHeader(tc.status)
			})
			err := s.Connect(t.Context(), jira, login)
			if !errors.Is(err, domain.ErrBadRequest) {
				t.Fatalf("Connect err = %v, want ErrBadRequest", err)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Connect err = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if tc.forbidSub != "" && strings.Contains(err.Error(), tc.forbidSub) {
				t.Fatalf("Connect err = %q must not contain %q", err.Error(), tc.forbidSub)
			}
		})
	}
}

func TestJiraCommentsHeavyEscapingFitsResultLimit(t *testing.T) {
	// 8 comments of 5,000 '&' characters each (30 KB JSON per comment): raw bytes
	// for 6 comments are below maxChunk (32,000), but serialized JSON exceeds
	// maxResultBytes (163,840). Batching must split/cap against serialized JSON
	// bytes and reassemble every comment cleanly.
	type commentFixture struct {
		id, updated, body string
	}
	wantComments := make([]commentFixture, 8)
	for i := range wantComments {
		wantComments[i] = commentFixture{
			id:      fmt.Sprintf("%d", 100+i),
			updated: fmt.Sprintf("2026-12-01T10:0%d:00Z", i),
			body:    fmt.Sprintf("c%d:", i) + strings.Repeat("&", 4990) + "🚀Я",
		}
	}

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/issue/APP-1", "/rest/api/2/issue/21":
			_, _ = fmt.Fprint(w, fixtureIssue)
		case "/rest/api/2/issue/21/comment":
			start := 0
			_, _ = fmt.Sscanf(r.URL.Query().Get("startAt"), "%d", &start)
			if start > len(wantComments) {
				start = len(wantComments)
			}
			type wireComment struct {
				ID      string `json:"id"`
				Body    string `json:"body"`
				Updated string `json:"updated"`
				Author  struct {
					DisplayName string `json:"displayName"`
				} `json:"author"`
			}
			batch := make([]wireComment, 0, len(wantComments)-start)
			for _, c := range wantComments[start:] {
				wc := wireComment{ID: c.id, Body: c.body, Updated: c.updated}
				wc.Author.DisplayName = "Reviewer"
				batch = append(batch, wc)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total":    len(wantComments),
				"comments": batch,
			})
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	q := Query{Operation: JiraComments, Key: "APP-1"}
	gotBodies := map[string]string{}
	var order []string
	pages := 0
	for range 20 {
		res := mustQuery(t, s, q)
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if len(raw) > maxResultBytes {
			t.Fatalf("page %d JSON size = %d, exceeds %d", pages+1, len(raw), maxResultBytes)
		}
		for _, item := range res.Items {
			if !utf8.ValidString(item.Body) {
				t.Fatalf("comment %s part contains invalid UTF-8", item.ID)
			}
			if _, seen := gotBodies[item.ID]; !seen {
				order = append(order, item.ID)
			}
			gotBodies[item.ID] += item.Body
		}
		pages++
		if res.NextCursor == "" {
			break
		}
		q.Cursor = res.NextCursor
	}
	if pages < 2 {
		t.Fatalf("expected multiple comment pages for heavy escaping, got %d", pages)
	}
	if len(order) != len(wantComments) {
		t.Fatalf("collected %d comments, want %d", len(order), len(wantComments))
	}
	for i, want := range wantComments {
		if order[i] != want.id {
			t.Errorf("comment %d order id = %s, want %s", i, order[i], want.id)
		}
		if gotBodies[want.id] != want.body {
			t.Errorf("comment %s body mismatch: len=%d/%d", want.id, len(gotBodies[want.id]), len(want.body))
		}
	}

	// Also verify batching stops cleanly before a comment when the previous
	// comment already fills nearly the entire 160 KiB JSON budget (leaving no
	// room for even 1 rune + wrapper of the next comment).
	wantComments = []commentFixture{
		{id: "200", updated: "2026-12-01T11:00:00Z", body: strings.Repeat("&", 27285)},
		{id: "201", updated: "2026-12-01T11:01:00Z", body: "next comment after tight fit"},
	}
	q = Query{Operation: JiraComments, Key: "APP-1"}
	tightBodies := map[string]string{}
	tightPages := 0
	for range 10 {
		res := mustQuery(t, s, q)
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		if len(raw) > maxResultBytes {
			t.Fatalf("tight page %d JSON size = %d, exceeds %d", tightPages+1, len(raw), maxResultBytes)
		}
		for _, item := range res.Items {
			tightBodies[item.ID] += item.Body
		}
		tightPages++
		if res.NextCursor == "" {
			break
		}
		q.Cursor = res.NextCursor
	}
	if tightPages < 2 || tightBodies["200"] != wantComments[0].body || tightBodies["201"] != wantComments[1].body {
		t.Fatalf("tight comment batching failed: pages=%d len200=%d got201=%q", tightPages, len(tightBodies["200"]), tightBodies["201"])
	}
}
