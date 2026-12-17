package atlassian

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestJiraDataCenterEpicMetadataAndCaching(t *testing.T) {
	var fieldCalls atomic.Int32
	var lastEpicSearchJQL string

	const fieldsJSON = `[
		{"id":"customfield_18500","name":"Story Points fact","custom":true,"schema":{"type":"number","custom":"com.atlassian.jira.plugin.system.customfieldtypes:float"}},
		{"id":"customfield_10106","name":"Story Points","custom":true,"schema":{"type":"number","custom":"com.atlassian.jira.plugin.system.customfieldtypes:float"}},
		{"id":"customfield_12242","name":"Ссылка на эпик","custom":true,"schema":{"type":"any","custom":"com.pyxis.greenhopper.jira:gh-epic-link"}},
		{"id":"customfield_10101","name":"Epic Link","custom":true,"schema":{"type":"any","custom":"com.pyxis.greenhopper.jira:gh-epic-link"}},
		{"id":"customfield_10103","name":"Epic Name","custom":true,"schema":{"type":"string","custom":"com.pyxis.greenhopper.jira:gh-epic-label"}},
		{"id":"customfield_11000","name":"Parent Link","custom":true,"schema":{"type":"any","custom":"com.atlassian.jpo:jpo-custom-field-parent"}},
		{"id":"customfield_evil\" OR 1=1","name":"Injected","custom":true,"schema":{"type":"any","custom":"com.pyxis.greenhopper.jira:gh-epic-link"}}
	]`

	const taskJSON = `{
		"id":"855",
		"key":"APP-20",
		"fields":{
			"project":{"key":"APP"},
			"summary":"[Service] BE. Garbage Collector Logs",
			"issuetype":{"name":"DevTask","subtask":false},
			"status":{"name":"Сделать","statusCategory":{"key":"new"}},
			"priority":{"name":"Medium"},
			"assignee":{"displayName":"Alice"},
			"reporter":{"displayName":"Bob"},
			"created":"2026-11-20T11:19:51.238+0300",
			"updated":"2026-12-11T11:03:13.309+0300",
			"fixVersions":[{"name":"Pre-release"}],
			"customfield_10101":"APP-10",
			"customfield_12242":"APP-10",
			"customfield_10106":3,
			"customfield_18500":99
		}
	}`

	const epicJSON = `{
		"id":"830",
		"key":"APP-10",
		"fields":{
			"project":{"key":"APP"},
			"summary":"[Service] Garbage Collector Operations",
			"description":"Track scheduled GC runs",
			"issuetype":{"name":"Epic","subtask":false},
			"status":{"name":"Задача в работе","statusCategory":{"key":"indeterminate"}},
			"priority":{"name":"Medium"},
			"assignee":{"displayName":"Bob"},
			"reporter":{"displayName":"Bob"},
			"created":"2026-10-20T10:50:46.652+0300",
			"updated":"2026-12-09T15:19:55.161+0300",
			"customfield_10103":"[Service] Garbage Collector Operations",
			"customfield_11000":{"data":{"key":"APP-1"}}
		}
	}`

	const initJSON = `{
		"id":"100",
		"key":"APP-1",
		"fields":{
			"project":{"key":"APP"},
			"summary":"Platform Q4 Initiative",
			"issuetype":{"name":"Initiative","subtask":false},
			"status":{"name":"In Progress","statusCategory":{"key":"indeterminate"}}
		}
	}`

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			fieldCalls.Add(1)
			_, _ = fmt.Fprint(w, fieldsJSON)
		case "/rest/api/2/issue/APP-20":
			fieldsParam := r.URL.Query().Get("fields")
			for _, want := range []string{"issuetype", "priority", "reporter", "created", "fixVersions", "customfield_10101", "customfield_12242", "customfield_10106"} {
				if !strings.Contains(fieldsParam, want) {
					t.Errorf("issue fields missing %q: %s", want, fieldsParam)
				}
			}
			_, _ = fmt.Fprint(w, taskJSON)
		case "/rest/api/2/issue/APP-10":
			_, _ = fmt.Fprint(w, epicJSON)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, initJSON)
		case "/rest/api/2/search":
			var body struct {
				JQL        string `json:"jql"`
				MaxResults int    `json:"maxResults"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			lastEpicSearchJQL = body.JQL
			_, _ = fmt.Fprint(w, `{"total":6,"issues":[
				{"id":"1","key":"APP-11","fields":{"project":{"key":"APP"},"summary":"[Service] BA. GC Run History","issuetype":{"name":"Задача"},"status":{"name":"Сделано","statusCategory":{"key":"done"}},"assignee":{"displayName":"Analyst"}}},
				{"id":"2","key":"APP-20","fields":{"project":{"key":"APP"},"summary":"[Service] BE. Garbage Collector Logs","issuetype":{"name":"DevTask"},"status":{"name":"Сделать","statusCategory":{"key":"new"}},"assignee":{"displayName":"Alice"}}},
				{"id":"3","key":"OTHER-1","fields":{"project":{"key":"OTHER"},"summary":"Out of scope","issuetype":{"name":"Task"},"status":{"name":"Open"}}}
			]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	taskRes := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-20"})
	task := taskRes.Items[0]
	if task.IssueType != "DevTask" || task.Priority != "Medium" || task.Reporter != "Bob" || task.Created != "2026-11-20T11:19:51.238+0300" {
		t.Fatalf("unexpected task metadata: %+v", task)
	}
	if len(task.FixVersions) != 1 || task.FixVersions[0] != "Pre-release" {
		t.Fatalf("fixVersions = %v", task.FixVersions)
	}
	if task.StoryPoints == nil || *task.StoryPoints != 3 {
		t.Fatalf("storyPoints = %v, want 3", task.StoryPoints)
	}
	if task.Epic == nil || task.Epic.Key != "APP-10" || task.Epic.Title != "[Service] Garbage Collector Operations" || task.Epic.Status != "Задача в работе" {
		t.Fatalf("epic = %+v", task.Epic)
	}

	epicRes := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-10"})
	epic := epicRes.Items[0]
	if epic.IssueType != "Epic" {
		t.Fatalf("epic issueType = %q", epic.IssueType)
	}
	if epic.Parent == nil || epic.Parent.Key != "APP-1" || epic.Parent.Title != "Platform Q4 Initiative" {
		t.Fatalf("epic parent (from Parent Link) = %+v", epic.Parent)
	}
	wantJQL := `project in ("APP") AND (cf[10101] = "APP-10" OR cf[12242] = "APP-10") ORDER BY key ASC`
	if lastEpicSearchJQL != wantJQL {
		t.Fatalf("epic children JQL = %q, want %q", lastEpicSearchJQL, wantJQL)
	}
	if len(epic.EpicIssues) != 2 || epic.EpicIssues[0].Key != "APP-11" || epic.EpicIssues[0].IssueType != "Задача" || epic.EpicIssues[0].Assignee != "Analyst" || epic.EpicIssues[1].Key != "APP-20" {
		t.Fatalf("epicIssues = %+v", epic.EpicIssues)
	}
	if epic.EpicIssuesTotal != 6 || !epic.EpicIssuesTruncated {
		t.Fatalf("epicIssuesTotal=%d truncated=%v, want 6/true", epic.EpicIssuesTotal, epic.EpicIssuesTruncated)
	}
	if got := fieldCalls.Load(); got != 1 {
		t.Fatalf("/rest/api/2/field called %d times on same connection, want 1", got)
	}

	// Reconnecting creates a fresh connection and invalidates the field cache.
	mustConnect(t, s, jira, login)
	_ = mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-20"})
	if got := fieldCalls.Load(); got != 2 {
		t.Fatalf("/rest/api/2/field called %d times after reconnect, want 2", got)
	}
}

func TestJiraDataCenterGracefulFallbacks(t *testing.T) {
	var fieldCalls atomic.Int32
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			fieldCalls.Add(1)
			w.WriteHeader(http.StatusForbidden)
		case "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, `{"id":"1","key":"APP-1","fields":{"project":{"key":"APP"},"summary":"Regular task","issuetype":{"name":"Task"},"status":{"name":"Open"}}}`)
		case "/rest/api/2/issue/APP-2":
			_, _ = fmt.Fprint(w, `{"id":"2","key":"APP-2","fields":{"project":{"key":"APP"},"summary":"Epic","issuetype":{"name":"Эпик"},"status":{"name":"Open"}}}`)
		case "/rest/api/2/search":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !strings.Contains(body.JQL, `"Epic Link" = "APP-2"`) {
				t.Errorf("expected fallback Epic Link JQL, got %q", body.JQL)
			}
			_, _ = fmt.Fprint(w, `{"total":1,"issues":[{"id":"1","key":"APP-1","fields":{"project":{"key":"APP"},"summary":"Regular task","issuetype":{"name":"Task"},"status":{"name":"Open"}}}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)
	got := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-1"}).Items[0]
	if got.IssueType != "Task" {
		t.Fatalf("got %+v", got)
	}
	epic := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-2"}).Items[0]
	if len(epic.EpicIssues) != 1 || epic.EpicIssues[0].Key != "APP-1" {
		t.Fatalf("localized epic fallback failed: %+v", epic)
	}
	if fieldCalls.Load() != 1 {
		t.Fatalf("403 on /rest/api/2/field should be cached once, got %d calls", fieldCalls.Load())
	}
}

func TestJiraCloudEpicParentAndChildren(t *testing.T) {
	var seenSearchJQL string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"acc-1","displayName":"Cloud User"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[{"id":"customfield_10016","name":"Story point estimate","custom":true,"schema":{"type":"number","custom":"com.atlassian.jira.plugin.system.customfieldtypes:float"}}]`)
		case "/rest/api/2/issue/APP-20":
			_, _ = fmt.Fprint(w, `{
				"id":"20","key":"APP-20",
				"fields":{
					"project":{"key":"APP"},"summary":"Cloud Task",
					"issuetype":{"name":"Story","hierarchyLevel":0},
					"status":{"name":"In Progress","statusCategory":{"key":"indeterminate"}},
					"customfield_10016":5,
					"parent":{"key":"APP-10","fields":{"summary":"Cloud Epic","issuetype":{"name":"Epic","hierarchyLevel":1},"status":{"name":"Open","statusCategory":{"key":"new"}}}}
				}
			}`)
		case "/rest/api/2/issue/APP-10":
			_, _ = fmt.Fprint(w, `{
				"id":"10","key":"APP-10",
				"fields":{
					"project":{"key":"APP"},"summary":"Cloud Epic",
					"issuetype":{"name":"Epic","hierarchyLevel":1},
					"status":{"name":"Open","statusCategory":{"key":"new"}}
				}
			}`)
		case "/rest/api/2/search/jql":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenSearchJQL = body.JQL
			_, _ = fmt.Fprint(w, `{"issues":[{"id":"20","key":"APP-20","fields":{"project":{"key":"APP"},"summary":"Cloud Task","issuetype":{"name":"Story"},"status":{"name":"In Progress"}}}],"nextPageToken":"more-token"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.Edition = cloud
	login.Email = "user@example.org"
	mustConnect(t, s, jira, login)

	task := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-20"}).Items[0]
	if task.Epic == nil || task.Epic.Key != "APP-10" || task.Parent == nil || task.Parent.Key != "APP-10" {
		t.Fatalf("cloud epic/parent mismatch: epic=%+v parent=%+v", task.Epic, task.Parent)
	}
	if task.StoryPoints == nil || *task.StoryPoints != 5 {
		t.Fatalf("storyPoints = %v", task.StoryPoints)
	}

	epic := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-10"}).Items[0]
	if want := `project in ("APP") AND parent = "APP-10" ORDER BY key ASC`; seenSearchJQL != want {
		t.Fatalf("cloud epic children JQL = %q, want %q", seenSearchJQL, want)
	}
	if len(epic.EpicIssues) != 1 || epic.EpicIssues[0].Key != "APP-20" || !epic.EpicIssuesTruncated {
		t.Fatalf("cloud epicIssues = %+v truncated=%v", epic.EpicIssues, epic.EpicIssuesTruncated)
	}
}

func TestJiraSearchStructuredFiltersAndKeyFallback(t *testing.T) {
	var seenJQLs []string
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"reader"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[{"id":"customfield_10101","name":"Epic Link","custom":true,"schema":{"custom":"com.pyxis.greenhopper.jira:gh-epic-link"}}]`)
		case "/rest/api/2/search":
			var body struct{ JQL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenJQLs = append(seenJQLs, body.JQL)
			if strings.Contains(body.JQL, `key = "APP-999"`) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"errorMessages":["An issue with key 'APP-999' does not exist"]}`)
				return
			}
			if strings.Contains(body.JQL, `text ~ "APP-999"`) {
				_, _ = fmt.Fprint(w, `{"total":0,"issues":[]}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"total":1,"issues":[`+fixtureIssue+`]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	// Structured filters combine cleanly without text.
	res := mustQuery(t, s, Query{
		Operation:    JiraSearch,
		EpicKey:      "app-10",
		IssueType:    `Dev"Task`,
		Status:       "Сделать",
		UpdatedAfter: "2026-11-01",
	})
	if len(res.Items) != 1 {
		t.Fatalf("unexpected structured search result: %+v", res)
	}
	wantStructured := `project in ("APP") AND cf[10101] = "APP-10" AND issuetype = "Dev\"Task" AND status = "Сделать" AND updated >= "2026-11-01" ORDER BY updated DESC, key ASC`
	if got := seenJQLs[len(seenJQLs)-1]; got != wantStructured {
		t.Fatalf("structured JQL = %q, want %q", got, wantStructured)
	}

	// Single existing canonical key matches key OR text.
	_ = mustQuery(t, s, Query{Operation: JiraSearch, Text: "app-1"})
	wantKeyJQL := `project in ("APP") AND (key = "APP-1" OR text ~ "app-1") ORDER BY updated DESC, key ASC`
	if got := seenJQLs[len(seenJQLs)-1]; got != wantKeyJQL {
		t.Fatalf("single key JQL = %q, want %q", got, wantKeyJQL)
	}

	// Single nonexistent canonical key falls back from 400 to text search.
	emptyRes, err := s.Query(t.Context(), Query{Operation: JiraSearch, Text: "APP-999"})
	if err != nil || len(emptyRes.Items) != 0 {
		t.Fatalf("nonexistent key fallback failed: %+v, %v", emptyRes, err)
	}
	if len(seenJQLs) < 2 || !strings.Contains(seenJQLs[len(seenJQLs)-2], `key = "APP-999"`) || !strings.Contains(seenJQLs[len(seenJQLs)-1], `text ~ "APP-999"`) {
		t.Fatalf("expected key= then text~ fallback, got %v", seenJQLs)
	}

	// Out-of-scope key in text must NOT emit key = "OTHER-1".
	_ = mustQuery(t, s, Query{Operation: JiraSearch, Text: "OTHER-1"})
	if got := seenJQLs[len(seenJQLs)-1]; strings.Contains(got, `key = "OTHER-1"`) {
		t.Fatalf("out-of-scope key emitted key = clause: %q", got)
	}

	// Invalid filters and ambiguous unparenthesized OR are rejected before any request.
	before := len(seenJQLs)
	for _, bad := range []Query{
		{Operation: JiraSearch, Text: "service pre-stop OR post-resume"},
		{Operation: JiraSearch, Text: "service AND pre-stop OR post-resume"},
		{Operation: JiraSearch, EpicKey: "not a key"},
		{Operation: JiraSearch, EpicKey: "OTHER-1"},
		{Operation: JiraSearch, UpdatedAfter: "2026-13-40"},
		{Operation: JiraSearch, UpdatedAfter: "2026-11-1"},
		{Operation: JiraSearch, Status: "Open\nOR 1=1"},
	} {
		if _, err := s.Query(t.Context(), bad); err == nil {
			t.Errorf("accepted invalid query %+v", bad)
		}
	}
	if len(seenJQLs) != before {
		t.Fatalf("invalid queries sent %d upstream requests", len(seenJQLs)-before)
	}
}

func TestAmbiguousUnparenthesizedOR(t *testing.T) {
	cases := []struct {
		query     string
		ambiguous bool
	}{
		{"service pre-stop OR post-resume OR PostResume", true},
		{"service ResumeWorkflow OR StopWorkflow", true},
		{`service "pre-stop" OR "post-resume"`, true},
		{"service AND pre-stop OR post-resume", true},
		{"service NOT foo OR bar", true},
		{"service (pre-stop OR post-resume)", false},
		{"service AND (pre-stop OR post-resume)", false},
		{"pre-stop OR post-resume OR PostResume", false},
		{`"workflow-post-resume" OR "post_resume"`, false},
		{"(service pre-stop) OR (worker post-resume)", false},
		{`summary:"foo bar" OR description:"baz"`, false},
		{"-(a OR b) OR c", false},
		{"service pre-stop", false},
		{"service foo or bar", false},
		{`a" OR project = OTHER`, false},
	}
	for _, tc := range cases {
		if got := hasAmbiguousUnparenthesizedOR(tc.query); got != tc.ambiguous {
			t.Errorf("hasAmbiguousUnparenthesizedOR(%q) = %v, want %v", tc.query, got, tc.ambiguous)
		}
	}
}
