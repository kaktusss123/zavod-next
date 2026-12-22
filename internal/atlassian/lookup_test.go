package atlassian

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type cloudLookupTransport struct {
	lookups atomic.Int32
}

func (rt *cloudLookupTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `{"accountId":"1"}`
	if !strings.HasSuffix(r.URL.Path, "/myself") {
		rt.lookups.Add(1)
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
		before := rt.lookups.Load()
		_, err := s.LookupJiraIssues(t.Context(), req)
		if !errors.Is(err, domain.ErrConflict) || before != rt.lookups.Load() {
			t.Fatalf("old Cloud ID %q used against %q: %v, requests %d", req.CloudID, id, err, rt.lookups.Load()-before)
		}
		req.CloudID = id
		if _, err = s.LookupJiraIssues(t.Context(), req); err != nil || rt.lookups.Load() <= before {
			t.Fatalf("current Cloud ID %q failed: %v", id, err)
		}
	}
}

func TestJiraLookup(t *testing.T) {
	var calls atomic.Int32
	var jqlMu sync.Mutex
	var lastJQL string
	getLastJQL := func() string {
		jqlMu.Lock()
		defer jqlMu.Unlock()
		return lastJQL
	}
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"1"}`)
		case "/rest/api/2/search/jql":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			jqlMu.Lock()
			lastJQL = body.JQL
			jqlMu.Unlock()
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
	if want := `project in ("APP") AND assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC, key ASC`; getLastJQL() != want {
		t.Fatalf("empty query JQL = %q, want %q", getLastJQL(), want)
	}
	_ = lookup("   ")
	if want := `project in ("APP") AND assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC, key ASC`; getLastJQL() != want {
		t.Fatalf("whitespace query JQL = %q, want %q", getLastJQL(), want)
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

func makeRawIssue(id, key, summary, status, statusCat, assigneeName, assigneeAccountID string) string {
	proj := domain.JiraProjectKey(key)
	payload := map[string]any{
		"id":  id,
		"key": key,
		"fields": map[string]any{
			"summary": summary,
			"project": map[string]any{"key": proj},
			"status": map[string]any{
				"name":           status,
				"statusCategory": map[string]any{"key": statusCat},
			},
			"assignee": map[string]any{
				"displayName": assigneeName,
				"accountId":   assigneeAccountID,
			},
		},
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func TestJiraLookupTextPrioritizesMineAndSummary(t *testing.T) {
	var fallbackCalled atomic.Bool
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"acc-me","displayName":"Alex"}`)
		case "/rest/api/2/search/jql":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch {
			case strings.Contains(body.JQL, `assignee = currentUser() AND statusCategory != Done AND text ~ "ai"`):
				_, _ = fmt.Fprintf(w, `{"issues":[%s]}`,
					makeRawIssue("101", "EVODP-11442", "[Trino] BE.Плагин для AI functions", "В работе", "indeterminate", "Alex", "acc-me"),
				)
			case strings.Contains(body.JQL, `summary ~ "ai"`):
				_, _ = fmt.Fprintf(w, `{"issues":[%s,%s,%s,%s]}`,
					makeRawIssue("102", "EV07D-2728", "TerraForm 2.1 AI adoption", "Backlog", "new", "M. Orlov", "acc-2"),
					makeRawIssue("103", "EVODP-13901", "[Trino] AI gateway timeouts", "В работе", "indeterminate", "A. Sokolov", "acc-3"),
					makeRawIssue("104", "EVODP-10814", "[Trino] AI SQL UDF research", "Готово", "done", "Alex", "acc-me"),
					makeRawIssue("101", "EVODP-11442", "[Trino] BE.Плагин для AI functions", "В работе", "indeterminate", "Alex", "acc-me"),
				)
			case strings.Contains(body.JQL, `assignee = currentUser() AND statusCategory != Done`):
				_, _ = fmt.Fprintf(w, `{"issues":[%s]}`,
					makeRawIssue("101", "EVODP-11442", "[Trino] BE.Плагин для AI functions", "В работе", "indeterminate", "Alex", "acc-me"),
				)
			default:
				fallbackCalled.Store(true)
				_, _ = fmt.Fprint(w, `{"issues":[]}`)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	login.Edition, login.Email, login.Scope = cloud, "alex@example.org", []string{"*"}
	mustConnect(t, s, jira, login)

	// Warm active projects via empty lookup.
	mine, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: ""})
	if err != nil || len(mine.Issues) != 1 || !mine.Issues[0].Mine {
		t.Fatalf("empty lookup: %+v %v", mine, err)
	}

	res, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "ai"})
	if err != nil {
		t.Fatalf("text lookup failed: %v", err)
	}
	if fallbackCalled.Load() {
		t.Fatal("unexpected full-text fallback when primary queries returned matches")
	}
	wantKeys := []string{"EVODP-11442", "EVODP-10814", "EVODP-13901", "EV07D-2728"}
	if len(res.Issues) != len(wantKeys) {
		t.Fatalf("got %d issues %+v, want %v", len(res.Issues), res.Issues, wantKeys)
	}
	for i, want := range wantKeys {
		if res.Issues[i].Key != want {
			t.Fatalf("position %d: got %s, want %s (full: %+v)", i, res.Issues[i].Key, want, res.Issues)
		}
	}
	if !res.Issues[0].Mine || !res.Issues[1].Mine || res.Issues[2].Mine || res.Issues[3].Mine {
		t.Fatalf("unexpected Mine flags: %+v", res.Issues)
	}
	if res.Issues[2].Assignee != "A. Sokolov" {
		t.Fatalf("expected assignee preserved, got %q", res.Issues[2].Assignee)
	}
}

func TestJiraLookupTextFallsBackToFullTextWhenSummaryEmpty(t *testing.T) {
	var fallbackHit atomic.Bool
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"alex","displayName":"Alex"}`)
		case "/rest/api/2/search":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.Contains(body.JQL, `text ~ "obscure"`) && !strings.Contains(body.JQL, "currentUser()") {
				fallbackHit.Store(true)
				_, _ = fmt.Fprintf(w, `{"issues":[%s],"total":1}`,
					makeRawIssue("201", "APP-9", "Generic title", "Open", "new", "Other", ""),
				)
				return
			}
			_, _ = fmt.Fprint(w, `{"issues":[],"total":0}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	mustConnect(t, s, jira, login)

	res, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "obscure"})
	if err != nil {
		t.Fatalf("fallback lookup failed: %v", err)
	}
	if !fallbackHit.Load() || len(res.Issues) != 1 || res.Issues[0].Key != "APP-9" {
		t.Fatalf("expected fallback issue APP-9, got hit=%v %+v", fallbackHit.Load(), res)
	}
}

func TestJiraLookupByNumberAcrossMultipleProjects(t *testing.T) {
	var recentCalls atomic.Int32
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"alex","displayName":"Alex"}`)
		case "/rest/api/2/search":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.Contains(body.JQL, "assignee = currentUser()") && !strings.Contains(body.JQL, "text ~") {
				_, _ = fmt.Fprintf(w, `{"issues":[%s],"total":1}`,
					makeRawIssue("1", "EVODP-13570", "Metastore", "Open", "new", "Alex", ""),
				)
				return
			}
			_, _ = fmt.Fprint(w, `{"issues":[],"total":0}`)
		case "/rest/api/2/project":
			recentCalls.Add(1)
			if r.URL.Query().Get("recent") != "10" {
				t.Errorf("unexpected project query: %s", r.URL.RawQuery)
			}
			_, _ = fmt.Fprint(w, `[{"key":"PROFFCOMM"},{"key":"EVODP"}]`)
		case "/rest/api/2/issue/EVODP-11442":
			_, _ = fmt.Fprint(w, makeRawIssue("11", "EVODP-11442", "[Trino] BE.Плагин для AI functions", "В работе", "indeterminate", "Alex", ""))
		case "/rest/api/2/issue/PROFFCOMM-11442":
			_, _ = fmt.Fprint(w, makeRawIssue("12", "PROFFCOMM-11442", "Partner issue with same number", "Open", "new", "Other", ""))
		case "/rest/api/2/issue/PROFFCOMM-742":
			_, _ = fmt.Fprint(w, makeRawIssue("13", "PROFFCOMM-742", "Only in PROFFCOMM", "Open", "new", "Alex", ""))
		case "/rest/api/2/issue/EVODP-742", "/rest/api/2/issue/EVODP-99999", "/rest/api/2/issue/PROFFCOMM-99999":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	login.Scope = []string{"*"}
	mustConnect(t, s, jira, login)

	// Warm EVODP from myOpenIssues.
	if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: ""}); err != nil {
		t.Fatal(err)
	}

	// Number present in both EVODP (mine) and PROFFCOMM (other): returns both, mine first.
	res, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "#11442"})
	if err != nil {
		t.Fatalf("number lookup failed: %v", err)
	}
	if len(res.Issues) != 2 || res.Issues[0].Key != "EVODP-11442" || !res.Issues[0].Mine || res.Issues[1].Key != "PROFFCOMM-11442" || res.Issues[1].Mine {
		t.Fatalf("unexpected dual-project number result: %+v", res.Issues)
	}

	// Number present only in PROFFCOMM (not in initial myOpenIssues, discovered via recent projects).
	res742, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "742"})
	if err != nil {
		t.Fatalf("PROFFCOMM number lookup failed: %v", err)
	}
	if len(res742.Issues) != 1 || res742.Issues[0].Key != "PROFFCOMM-742" || !res742.Issues[0].Mine {
		t.Fatalf("unexpected PROFFCOMM-742 result: %+v", res742.Issues)
	}
	// Recent projects must be cached across lookups.
	if recentCalls.Load() != 1 {
		t.Fatalf("expected 1 cached /project?recent=10 call, got %d", recentCalls.Load())
	}

	// Missing number returns empty list cleanly without error.
	empty, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "99999"})
	if err != nil || len(empty.Issues) != 0 {
		t.Fatalf("expected empty result for 99999, got %+v %v", empty, err)
	}
}

func TestJiraLookupByNumberDeduplicatesMovedIssue(t *testing.T) {
	moved := makeRawIssue("55", "NEW-11442", "Moved across projects", "Open", "indeterminate", "Alex", "")
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"alex","displayName":"Alex"}`)
		case "/rest/api/2/issue/OLD-11442", "/rest/api/2/issue/NEW-11442":
			// Jira resolves both the historical key and the current key to NEW-11442.
			_, _ = fmt.Fprint(w, moved)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	login.Scope = []string{"OLD", "NEW"}
	mustConnect(t, s, jira, login)

	res, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "11442"})
	if err != nil {
		t.Fatalf("moved issue lookup failed: %v", err)
	}
	if len(res.Issues) != 1 || res.Issues[0].Key != "NEW-11442" {
		t.Fatalf("expected deduplicated single NEW-11442, got %+v", res.Issues)
	}
}

func TestJiraLookupByNumberAuthFailurePropagates(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"alex"}`)
		case "/rest/api/2/issue/APP-11442":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	mustConnect(t, s, jira, login)

	if _, err := s.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "11442"}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("expected ErrConflict on 401 during numeric probe, got %v", err)
	}
}

func TestMergeLookupResultsDynamicQuota(t *testing.T) {
	makeItems := func(prefix string, count int) []Item {
		out := make([]Item, 0, count)
		for i := 1; i <= count; i++ {
			out = append(out, Item{
				Key:            fmt.Sprintf("%s-%d", prefix, i),
				Title:          fmt.Sprintf("AI task %d", i),
				URL:            fmt.Sprintf("https://jira.test/browse/%s-%d", prefix, i),
				Status:         "Open",
				StatusCategory: "indeterminate",
			})
		}
		return out
	}

	// 8 mine + 8 others -> 6 mine + 4 others = 10 total, truncated.
	issues, truncated := mergeLookupResults(
		"ai",
		Result{Items: makeItems("MY", 8)},
		Result{Items: makeItems("OTH", 8)},
		func(Item) bool { return false },
		nil,
	)
	if len(issues) != 10 || !truncated {
		t.Fatalf("expected 10 truncated issues, got len=%d truncated=%v", len(issues), truncated)
	}
	mineCount := 0
	for _, it := range issues {
		if it.Mine {
			mineCount++
		}
	}
	if mineCount != 6 {
		t.Fatalf("expected 6 mine slots when others saturate, got %d", mineCount)
	}

	// 8 mine + 1 other -> all 8 mine + 1 other = 9 total, not truncated.
	issues2, truncated2 := mergeLookupResults(
		"ai",
		Result{Items: makeItems("MY", 8)},
		Result{Items: makeItems("OTH", 1)},
		func(Item) bool { return false },
		nil,
	)
	if len(issues2) != 9 || truncated2 {
		t.Fatalf("expected 9 non-truncated issues, got len=%d truncated=%v", len(issues2), truncated2)
	}
}

func TestJiraDefaultProjectValidationPersistenceAndLookupPriority(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"alex","displayName":"Alex"}`)
		case "/rest/api/2/issue/ALPHA-42":
			_, _ = fmt.Fprint(w, makeRawIssue("1", "ALPHA-42", "Alpha issue", "In Progress", "indeterminate", "Other", ""))
		case "/rest/api/2/issue/BETA-42":
			_, _ = fmt.Fprint(w, makeRawIssue("2", "BETA-42", "Beta issue", "In Progress", "indeterminate", "Other", ""))
		case "/rest/api/2/search":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if strings.Contains(body.JQL, "assignee = currentUser()") {
				_, _ = fmt.Fprint(w, `{"issues":[],"total":0}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"issues":[%s,%s],"total":2}`,
				makeRawIssue("3", "ALPHA-9", "Cache tuning", "In Progress", "indeterminate", "Other", ""),
				makeRawIssue("4", "BETA-9", "Cache tuning", "In Progress", "indeterminate", "Other", ""),
			)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	// Reject wildcard or out-of-scope defaultProject.
	badWildcard := login
	badWildcard.Scope = []string{"ALPHA", "BETA"}
	badWildcard.DefaultProject = "*"
	if err := s.Connect(t.Context(), jira, badWildcard); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("wildcard defaultProject err = %v, want ErrBadRequest", err)
	}
	badScope := login
	badScope.Scope = []string{"ALPHA", "BETA"}
	badScope.DefaultProject = "GAMMA"
	if err := s.Connect(t.Context(), jira, badScope); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("out-of-scope defaultProject err = %v, want ErrBadRequest", err)
	}
	// Reject defaultProject on Confluence.
	confLogin := login
	confLogin.Scope = []string{"DOCS"}
	confLogin.DefaultProject = "DOCS"
	if err := s.Connect(t.Context(), confluence, confLogin); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("confluence defaultProject err = %v, want ErrBadRequest", err)
	}

	// Valid lowercase defaultProject is uppercased, persisted, and returned in Status().
	login.Scope = []string{"ALPHA", "BETA"}
	login.DefaultProject = " beta "
	mustConnect(t, s, jira, login)

	// Reload from encrypted disk in a fresh Service instance.
	reloaded := New(s.dir, s.client.Transport)
	st := reloaded.Status()
	if len(st.Connections) != 1 || st.Connections[0].DefaultProject != "BETA" {
		t.Fatalf("reloaded Status() = %+v, want DefaultProject=BETA", st.Connections)
	}

	// Numeric lookup "42" probes BETA before ALPHA so BETA-42 ranks first.
	numRes, err := reloaded.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "42"})
	if err != nil {
		t.Fatalf("numeric lookup: %v", err)
	}
	if len(numRes.Issues) != 2 || numRes.Issues[0].Key != "BETA-42" || numRes.Issues[1].Key != "ALPHA-42" {
		t.Fatalf("numeric lookup order = %+v, want BETA-42 then ALPHA-42", numRes.Issues)
	}

	// Text lookup boosts BETA (defaultProject) ahead of ALPHA even though ALPHA arrived first.
	txtRes, err := reloaded.LookupJiraIssues(t.Context(), domain.JiraLookup{Site: login.BaseURL, Query: "Cache tuning"})
	if err != nil {
		t.Fatalf("text lookup: %v", err)
	}
	if len(txtRes.Issues) != 2 || txtRes.Issues[0].Key != "BETA-9" {
		t.Fatalf("text lookup order = %+v, want BETA-9 first", txtRes.Issues)
	}

	// Updating defaultProject without re-entering token succeeds.
	updateLogin := login
	updateLogin.Token = ""
	updateLogin.DefaultProject = "ALPHA"
	if err := reloaded.Connect(t.Context(), jira, updateLogin); err != nil {
		t.Fatalf("tokenless update defaultProject: %v", err)
	}
	if got := reloaded.Status().Connections[0].DefaultProject; got != "ALPHA" {
		t.Fatalf("updated DefaultProject = %q, want ALPHA", got)
	}
}
