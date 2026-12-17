package atlassian

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type cloudLookupTransport struct {
	lookups int
}

func (rt *cloudLookupTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"accountId":"1"}`
	if !strings.HasSuffix(r.URL.Path, "/myself") {
		rt.lookups++
		body = `{"issues":[]}`
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestJiraLookupPinsCloudID(t *testing.T) {
	rt := &cloudLookupTransport{}
	s := New(t.TempDir(), rt)
	login := domain.AtlassianLogin{BaseURL: "https://team.atlassian.net", Edition: cloud,
		Token: fixtureToken, Email: "user@example.org", Scope: []string{"*"}}
	req := domain.JiraLookup{Site: login.BaseURL, Query: "private search"}
	for _, id := range []string{"site-a", "site-b", ""} {
		login.CloudID = id
		mustConnect(t, s, jira, login)
		before := rt.lookups
		_, err := s.LookupJiraIssues(t.Context(), req)
		if !errors.Is(err, domain.ErrConflict) || before != rt.lookups {
			t.Fatalf("old Cloud ID %q used against %q: %v, requests %d", req.CloudID, id, err, rt.lookups-before)
		}
		req.CloudID = id
		if _, err = s.LookupJiraIssues(t.Context(), req); err != nil || rt.lookups != before+1 {
			t.Fatalf("current Cloud ID %q failed: %v", id, err)
		}
	}
}

func TestJiraLookup(t *testing.T) {
	var calls atomic.Int32
	var lastJQL string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"1"}`)
		case "/rest/api/2/search/jql":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastJQL = body.JQL
			_, _ = fmt.Fprint(w, `{"issues":[`+fixtureIssue+`],"nextPageToken":"next"}`)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, fixtureIssue)
		case "/rest/api/2/issue/APP-2":
			_, _ = fmt.Fprint(w, strings.Replace(fixtureIssue, "Text", strings.Repeat("a", maxPreviewChunk+1), 1))
		case "/rest/api/2/issue/APP-3":
			w.WriteHeader(http.StatusUnauthorized)
		case "/rest/api/2/issue/APP-4":
			_, _ = fmt.Fprint(w, strings.ReplaceAll(fixtureIssue, "APP", "OTHER"))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	login.Edition, login.Email = cloud, "reader@example.org"
	mustConnect(t, s, jira, login)
	lookup := func(text string) domain.JiraLookupResult {
		t.Helper()
		result, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: text})
		if err != nil || len(result.Issues) != 1 {
			t.Fatalf("lookup %q: %+v %v", text, result, err)
		}
		return result
	}
	mine := lookup("")
	if !mine.Truncated || mine.Issues[0].Description != nil || mine.Issues[0].Key != "APP-1" {
		t.Fatalf("my open issues: %+v", mine)
	}
	if want := `project in ("APP") AND assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC, key ASC`; lastJQL != want {
		t.Fatalf("empty query JQL = %q, want %q", lastJQL, want)
	}
	_ = lookup("   ")
	if want := `project in ("APP") AND assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC, key ASC`; lastJQL != want {
		t.Fatalf("whitespace query JQL = %q, want %q", lastJQL, want)
	}
	search := lookup("Summary")
	if !search.Truncated || search.Issues[0].Description != nil || search.Issues[0].Key != "APP-1" {
		t.Fatalf("search: %+v", search)
	}
	for _, text := range []string{" app-1 ", login.BaseURL + "/browse/APP-1?ignored=1#note", login.BaseURL + "/boards/7?selectedIssue=APP-1"} {
		result := lookup(text)
		got := result.Issues[0]
		if result.Truncated || got.URL != login.BaseURL+"/browse/APP-1" || got.Title != "Summary" || got.Description == nil || *got.Description != "Text" {
			t.Fatalf("issue: %+v", got)
		}
	}
	if result := lookup("APP-2"); !result.Truncated || len(*result.Issues[0].Description) != maxPreviewChunk {
		t.Fatal("large description lost its truncation flag")
	}
	for query, want := range map[string]error{"APP-3": domain.ErrConflict, "APP-4": domain.ErrNotFound} {
		if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: query}); !errors.Is(err, want) {
			t.Errorf("lookup %s: %v, want %v", query, err, want)
		}
	}
	before := calls.Load()
	for _, query := range []string{"x\ny", strings.Repeat("a", 513), "https://other.test/browse/APP-1", login.BaseURL + "/browse/APP-1/extra", login.BaseURL + "/other/browse/APP-1", "http://test/browse/APP-1", "service pre-stop OR post-resume"} {
		if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: query}); !errors.Is(err, domain.ErrBadRequest) {
			t.Errorf("unexpected error for %q: %v", query, err)
		}
	}
	for _, site := range []string{"", "https://previous.example.org"} {
		if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: site, Query: "Summary"}); err == nil {
			t.Error("missing or stale site accepted")
		}
	}
	if calls.Load() != before {
		t.Error("sent an invalid request to Jira")
	}
}

func TestJiraLookupMapsUpstreamBadRequest(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/myself") {
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"errorMessages":["Error in the JQL Query"]}`)
	})
	mustConnect(t, s, jira, login)
	if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "bad:jql["}); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for upstream 400, got %v", err)
	}
}
