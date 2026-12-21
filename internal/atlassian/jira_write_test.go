package atlassian

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func strPtr(s string) *string       { return &s }
func f64Ptr(v float64) *float64     { return &v }
func strsPtr(s ...string) *[]string { return &s }

func TestJiraAccessModePersistenceDefaultsAndTokenReuse(t *testing.T) {
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"pm_user","displayName":"PM User"}`)
		case "/rest/api/user/current":
			_, _ = fmt.Fprint(w, `{"username":"reader","displayName":"Reader","type":"known"}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})

	// Confluence rejects read_write.
	confLogin := login
	confLogin.AccessMode = domain.AtlassianAccessReadWrite
	if err := s.Connect(t.Context(), confluence, confLogin); !errors.Is(err, domain.ErrBadRequest) {
		t.Fatalf("expected bad request for confluence read_write, got %v", err)
	}

	// Jira defaults to read_only when omitted.
	mustConnect(t, s, jira, login)
	conns := s.Status().Connections
	if len(conns) != 1 || conns[0].AccessMode != domain.AtlassianAccessReadOnly {
		t.Fatalf("unexpected initial connection: %+v", conns)
	}

	// Mutate is rejected in read_only mode.
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraComment, Key: "APP-1", Body: "hi"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("expected forbidden in read_only mode, got %v", err)
	}

	// Toggle accessMode to read_write without re-entering the token.
	updateLogin := login
	updateLogin.Token = ""
	updateLogin.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, updateLogin)
	if got := s.Status().Connections[0].AccessMode; got != domain.AtlassianAccessReadWrite {
		t.Fatalf("accessMode after toggle = %q, want read_write", got)
	}

	// Reload from disk preserves accessMode.
	reloaded := New(s.dir, s.client.Transport)
	if got := reloaded.Status().Connections[0].AccessMode; got != domain.AtlassianAccessReadWrite {
		t.Fatalf("reloaded accessMode = %q, want read_write", got)
	}

	// Legacy encrypted file without accessMode loads safely as read_only.
	legacyConn := &connection{
		AtlassianConnection: domain.AtlassianConnection{
			Product: jira, Edition: datacenter, BaseURL: login.BaseURL, Scope: []string{"APP"}, Account: "Legacy",
		},
		Token: fixtureToken,
	}
	if err := reloaded.save(legacyConn); err != nil {
		t.Fatal(err)
	}
	legacyService := New(s.dir, s.client.Transport)
	if got := legacyService.Status().Connections[0].AccessMode; got != domain.AtlassianAccessReadOnly {
		t.Fatalf("legacy file accessMode = %q, want read_only", got)
	}
	if _, err := os.Stat(s.filename(jira)); err != nil {
		t.Fatal(err)
	}
}

func TestJiraSprintParsingAndEnrichedReadAndSearch(t *testing.T) {
	var lastJQL string
	var transitionCalls atomic.Int32

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"dev"}`)
		case "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[
				{"id":"customfield_10104","name":"Sprint","custom":true,"schema":{"type":"array","custom":"com.pyxis.greenhopper.jira:gh-sprint"}},
				{"id":"customfield_10106","name":"Story Points","custom":true,"schema":{"type":"number","custom":"com.pyxis.greenhopper.jira:jsw-story-points"}}
			]`)
		case "/rest/api/2/issue/APP-7":
			_, _ = fmt.Fprint(w, `{
				"id":"700",
				"key":"APP-7",
				"fields":{
					"project":{"key":"APP"},
					"summary":"Sprint task",
					"description":"Body",
					"issuetype":{"name":"DevTask"},
					"status":{"name":"Задача в работе","statusCategory":{"key":"indeterminate"}},
					"resolution":{"name":"Done"},
					"priority":{"name":"High"},
					"duedate":"2026-12-31",
					"labels":["backend","urgent"],
					"components":[{"name":"Nessie"}],
					"fixVersions":[{"name":"[Nessie] Pre-release"}],
					"issuelinks":[{"id":"9001","type":{"name":"Blocks","outward":"blocks","inward":"is blocked by"},"outwardIssue":{"key":"APP-8","fields":{"summary":"Downstream","status":{"name":"Сделать"}}}}],
					"customfield_10106":0.5,
					"customfield_10104":[
						"com.atlassian.greenhopper.service.sprint.Sprint@1a2b[id=41,rapidViewId=9,state=CLOSED,name=Sprint 26-22, Core,startDate=2026-11-01,endDate=2026-11-14,completeDate=2026-11-14,sequence=41,goal=<null>]",
						"com.atlassian.greenhopper.service.sprint.Sprint@3c4d[id=42,rapidViewId=9,state=ACTIVE,name=Sprint 26-23,startDate=2026-11-15,endDate=2026-11-29,completeDate=<null>,sequence=42]"
					]
				}
			}`)
		case "/rest/api/2/issue/APP-7/transitions":
			transitionCalls.Add(1)
			_, _ = fmt.Fprint(w, `{
				"transitions":[
					{"id":"31","name":"На ревью","to":{"name":"In Review","statusCategory":{"key":"indeterminate"}},"fields":{}},
					{"id":"41","name":"Готово","to":{"name":"Сделано","statusCategory":{"key":"done"}},"fields":{"resolution":{"required":true,"name":"Resolution","schema":{"type":"resolution"},"allowedValues":[{"name":"Done"},{"name":"Won't Do"}]}}}
				]
			}`)
		case "/rest/api/2/search":
			var body struct {
				JQL string `json:"jql"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastJQL = body.JQL
			_, _ = fmt.Fprint(w, `{"total":0,"issues":[]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	mustConnect(t, s, jira, login)

	// Without includeTransitions, /transitions is not called.
	res := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-7"})
	item := res.Items[0]
	if transitionCalls.Load() != 0 {
		t.Fatalf("transitions should not be fetched by default")
	}
	if item.Resolution != "Done" || item.DueDate != "2026-12-31" || len(item.Labels) != 2 || len(item.Components) != 1 || item.Components[0] != "Nessie" {
		t.Fatalf("missing enriched fields: %+v", item)
	}
	if len(item.Links) != 1 || item.Links[0].ID != "9001" {
		t.Fatalf("expected link ID 9001, got %+v", item.Links)
	}
	if len(item.Sprints) != 2 || item.Sprints[0].ID != 42 || item.Sprints[0].State != "active" || item.Sprints[1].Name != "Sprint 26-22, Core" {
		t.Fatalf("unexpected DC sprint parsing: %+v", item.Sprints)
	}

	// With includeTransitions=true, transitions and required fields are populated.
	resWithTr := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-7", IncludeTransitions: true})
	if transitionCalls.Load() != 1 || len(resWithTr.Items[0].Transitions) != 2 {
		t.Fatalf("expected 2 transitions, got %+v", resWithTr.Items[0].Transitions)
	}
	if len(resWithTr.Items[0].Transitions[1].RequiredFields) != 1 || resWithTr.Items[0].Transitions[1].RequiredFields[0].Key != "resolution" {
		t.Fatalf("unexpected required fields: %+v", resWithTr.Items[0].Transitions[1])
	}

	// Verify structured PM search filters.
	if _, err := s.Query(t.Context(), Query{
		Operation:  JiraSearch,
		Assignee:   "me",
		Priority:   "High",
		Label:      "backend",
		FixVersion: "[Nessie] Pre-release",
		Sprint:     "active",
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`assignee = currentUser()`,
		`priority = "High"`,
		`labels = "backend"`,
		`fixVersion = "[Nessie] Pre-release"`,
		`sprint in openSprints()`,
	} {
		if !strings.Contains(lastJQL, want) {
			t.Fatalf("JQL missing %q: %s", want, lastJQL)
		}
	}

	if _, err := s.Query(t.Context(), Query{Operation: JiraSearch, Assignee: "unassigned", Sprint: "backlog"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastJQL, "assignee is EMPTY") || !strings.Contains(lastJQL, "sprint is EMPTY") {
		t.Fatalf("unexpected unassigned/backlog JQL: %s", lastJQL)
	}
}

func TestJiraDataCenterWriteLifecycle(t *testing.T) {
	var (
		mu              sync.Mutex
		createdPayloads []map[string]any
		updatedPayload  map[string]any
		transitionBody  map[string]any
		linkPayloads    []map[string]any
		deletedLinkID   string
		sprintMoves     []string
		backlogMoves    []string
		legacyMeta      bool
		failNextSprint  bool
	)

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isLegacyMeta := legacyMeta
		shouldFailSprint := failNextSprint
		mu.Unlock()

		switch {
		case r.URL.Path == "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"pm_ivan","displayName":"Ivan PM"}`)
		case r.URL.Path == "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[
				{"id":"customfield_10101","name":"Epic Link","custom":true,"schema":{"type":"any","custom":"com.pyxis.greenhopper.jira:gh-epic-link"}},
				{"id":"customfield_10103","name":"Epic Name","custom":true,"schema":{"type":"string","custom":"com.pyxis.greenhopper.jira:gh-epic-label"}},
				{"id":"customfield_10106","name":"Story Points","custom":true,"schema":{"type":"number","custom":"com.pyxis.greenhopper.jira:jsw-story-points"}},
				{"id":"customfield_10104","name":"Sprint","custom":true,"schema":{"type":"array","custom":"com.pyxis.greenhopper.jira:gh-sprint"}}
			]`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes":
			if isLegacyMeta {
				http.NotFound(w, r)
				return
			}
			_, _ = fmt.Fprint(w, `{"values":[{"id":"10001","name":"DevTask","subtask":false},{"id":"10002","name":"Ошибка","untranslatedName":"Bug","subtask":false}]}`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes/10001":
			_, _ = fmt.Fprint(w, `{"values":[{"fieldId":"summary","name":"Summary","required":true,"schema":{"type":"string"}},{"fieldId":"customfield_10999","name":"Team","required":true,"schema":{"type":"option"},"allowedValues":[{"value":"DataPlatform"}]}]}`)
		case r.URL.Path == "/rest/api/2/issue/createmeta":
			_, _ = fmt.Fprint(w, `{"projects":[{"key":"APP","issuetypes":[{"id":"10001","name":"DevTask","fields":{"summary":{"required":true,"name":"Summary","schema":{"type":"string"}}}}]}]}`)
		case r.URL.Path == "/rest/api/2/priority":
			_, _ = fmt.Fprint(w, `[{"id":"2","name":"High"},{"id":"3","name":"Medium"}]`)
		case r.URL.Path == "/rest/api/2/project/APP/components":
			_, _ = fmt.Fprint(w, `[{"name":"Nessie"},{"name":"Metastore"}]`)
		case r.URL.Path == "/rest/api/2/project/APP/versions":
			_, _ = fmt.Fprint(w, `[{"name":"[Nessie] Pre-release","released":false,"archived":false},{"name":"[Nessie] 1.0","released":true,"archived":false},{"name":"[Trino] Pre-release","released":false,"archived":false}]`)
		case r.URL.Path == "/rest/api/2/issueLinkType":
			_, _ = fmt.Fprint(w, `{"issueLinkTypes":[{"id":"10","name":"Blocks","outward":"blocks","inward":"is blocked by"},{"id":"11","name":"Relates","outward":"relates to","inward":"relates to"}]}`)
		case r.URL.Path == "/rest/api/2/user/assignable/search":
			q := r.URL.Query().Get("username")
			switch q {
			case "ambig":
				_, _ = fmt.Fprint(w, `[{"name":"ivan1","displayName":"Ivan A","emailAddress":"a@ex.org"},{"name":"ivan2","displayName":"Ivan B","emailAddress":"b@ex.org"}]`)
			case "maria":
				_, _ = fmt.Fprint(w, `[{"name":"maria_dev","displayName":"Maria Dev","emailAddress":"maria@ex.org"}]`)
			default:
				_, _ = fmt.Fprint(w, `[]`)
			}
		case r.URL.Path == "/rest/agile/1.0/board":
			_, _ = fmt.Fprint(w, `{"isLast":true,"values":[{"id":10,"name":"Nessie Board"},{"id":11,"name":"Shared Board"}]}`)
		case r.URL.Path == "/rest/agile/1.0/board/10/sprint":
			_, _ = fmt.Fprint(w, `{"isLast":true,"values":[{"id":201,"name":"Sprint 26-24","state":"active"},{"id":202,"name":"Sprint 26-25","state":"future"}]}`)
		case r.URL.Path == "/rest/agile/1.0/board/11/sprint":
			_, _ = fmt.Fprint(w, `{"isLast":true,"values":[{"id":201,"name":"Sprint 26-24","state":"active"}]}`)
		case r.URL.Path == "/rest/api/2/issue" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createdPayloads = append(createdPayloads, body)
			n := len(createdPayloads)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":"%d","key":"APP-%d"}`, 500+n, 100+n)
		case (r.URL.Path == "/rest/api/2/issue/APP-101" || r.URL.Path == "/rest/api/2/issue/APP-102") && r.Method == http.MethodGet:
			key := strings.TrimPrefix(r.URL.Path, "/rest/api/2/issue/")
			_, _ = fmt.Fprintf(w, `{"id":"501","key":%q,"fields":{"project":{"key":"APP"},"summary":"Task","issuetype":{"name":"DevTask"},"status":{"name":"Задача в работе","statusCategory":{"key":"indeterminate"}},"issuelinks":[{"id":"777","type":{"name":"Blocks","outward":"blocks","inward":"is blocked by"},"outwardIssue":{"key":"APP-102","fields":{"summary":"Other","status":{"name":"Сделать"}}}}]}}`, key)
		case r.URL.Path == "/rest/api/2/issue/APP-102" && r.Method == http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			updatedPayload = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/2/issue/APP-102/transitions" && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{"transitions":[{"id":"21","name":"Взять в работу","to":{"name":"Задача в работе","statusCategory":{"key":"indeterminate"}},"fields":{}},{"id":"31","name":"Закрыть","to":{"name":"Сделано","statusCategory":{"key":"done"}},"fields":{"resolution":{"required":true,"name":"Resolution","schema":{"type":"resolution"},"allowedValues":[{"name":"Done"}]}}}]}`)
		case r.URL.Path == "/rest/api/2/issue/APP-102/transitions" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			transitionBody = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/2/issue/APP-102/comment" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":"301","updated":"2026-12-21T12:00:00Z","author":{"displayName":"Ivan PM"}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-102/comment/301" && r.Method == http.MethodPut:
			_, _ = fmt.Fprint(w, `{"id":"301","updated":"2026-12-21T12:05:00Z","author":{"displayName":"Ivan PM"}}`)
		case r.URL.Path == "/rest/api/2/issueLink" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			linkPayloads = append(linkPayloads, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/rest/api/2/issueLink/777" && r.Method == http.MethodDelete:
			mu.Lock()
			deletedLinkID = "777"
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/agile/1.0/sprint/201/issue" && r.Method == http.MethodPost:
			if shouldFailSprint {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"errorMessages":["Sprint is closed"]}`)
				return
			}
			var body struct{ Issues []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sprintMoves = append(sprintMoves, body.Issues...)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/agile/1.0/backlog/issue" && r.Method == http.MethodPost:
			var body struct{ Issues []string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			backlogMoves = append(backlogMoves, body.Issues...)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, login)

	// 1. jira_get_meta (modern DC 9+ + version filter + linkTypes + users + deduplicated sprints).
	metaRaw, err := s.Mutate(t.Context(), Mutation{
		Operation:        JiraGetMeta,
		Project:          "APP",
		IssueType:        "DevTask",
		VersionQuery:     "nessie",
		UserQuery:        "maria",
		IncludeLinkTypes: true,
		IncludeSprints:   true,
		BoardQuery:       "Nessie",
	})
	if err != nil {
		t.Fatalf("get_meta: %v", err)
	}
	meta := metaRaw.(JiraProjectMeta)
	if len(meta.IssueTypes) != 2 || len(meta.CreateFields) != 2 || len(meta.Versions) != 1 || meta.Versions[0] != "[Nessie] Pre-release" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if len(meta.Sprints) != 2 || meta.Sprints[0].ID != 201 || len(meta.Users) != 1 || meta.Users[0].ID != "maria_dev" || len(meta.LinkTypes) != 2 {
		t.Fatalf("unexpected sprints/users/links in meta: %+v", meta)
	}

	// Legacy DC 8.x createmeta fallback.
	mu.Lock()
	legacyMeta = true
	mu.Unlock()
	legacyRaw, err := s.Mutate(t.Context(), Mutation{Operation: JiraGetMeta, Project: "APP", IssueType: "DevTask"})
	if err != nil {
		t.Fatalf("legacy get_meta: %v", err)
	}
	if len(legacyRaw.(JiraProjectMeta).CreateFields) != 1 {
		t.Fatalf("legacy createmeta fields missing: %+v", legacyRaw)
	}

	// 2. Create Epic (auto-fills DC epicName custom field) and DevTask (epicLink + storyPoints + assignee="me" + sprintId).
	epicResRaw, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "Epic",
		Summary:   strPtr("Python Base Images"),
	})
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	if epicResRaw.(IssueMutationResult).Key != "APP-101" {
		t.Fatalf("unexpected epic result: %+v", epicResRaw)
	}

	taskResRaw, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraCreateIssue,
		Project:      "APP",
		IssueType:    "DevTask",
		Summary:      strPtr("[Nessie] Update Python"),
		Description:  strPtr("h2. Plan\n* Bump image"),
		Assignee:     strPtr("me"),
		StoryPoints:  f64Ptr(0.2),
		EpicKey:      strPtr("APP-101"),
		FixVersions:  strsPtr("[Nessie] Pre-release"),
		SprintID:     strPtr("201"),
		CustomFields: map[string]any{"customfield_10999": map[string]string{"value": "DataPlatform"}},
	})
	if err != nil {
		t.Fatalf("create devtask: %v", err)
	}
	if taskResRaw.(IssueMutationResult).Key != "APP-102" || len(sprintMoves) != 1 || sprintMoves[0] != "APP-102" {
		t.Fatalf("unexpected task create / sprint move: %+v, %v", taskResRaw, sprintMoves)
	}
	epicFields := createdPayloads[0]["fields"].(map[string]any)
	if epicFields["customfield_10103"] != "Python Base Images" {
		t.Fatalf("DC epic name not auto-filled: %+v", epicFields)
	}
	taskFields := createdPayloads[1]["fields"].(map[string]any)
	if taskFields["customfield_10101"] != "APP-101" || taskFields["customfield_10106"] != 0.2 {
		t.Fatalf("DC epic link / story points wrong: %+v", taskFields)
	}
	if assigneeMap := taskFields["assignee"].(map[string]any); assigneeMap["name"] != "pm_ivan" {
		t.Fatalf("DC self assignee wrong: %+v", assigneeMap)
	}

	// 3. Update issue: safe addLabels/removeLabels + assignee resolution + backlog move + ambiguous assignee error.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraUpdateIssue,
		Key:       "APP-102",
		Assignee:  strPtr("ambig"),
	}); err == nil || !strings.Contains(err.Error(), "Ivan A") || !strings.Contains(err.Error(), "Ivan B") {
		t.Fatalf("expected ambiguous assignee candidates error, got %v", err)
	}

	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraUpdateIssue,
		Key:          "APP-102",
		Summary:      strPtr("[Nessie] Update Python 3.12"),
		Assignee:     strPtr("maria"),
		DueDate:      strPtr(""),
		AddLabels:    []string{"security"},
		RemoveLabels: []string{"old"},
		SprintID:     strPtr("backlog"),
	}); err != nil {
		t.Fatalf("update issue: %v", err)
	}
	updFields := updatedPayload["fields"].(map[string]any)
	if updFields["assignee"].(map[string]any)["name"] != "maria_dev" || updFields["duedate"] != nil {
		t.Fatalf("unexpected update fields: %+v", updFields)
	}
	if updOps := updatedPayload["update"].(map[string]any)["labels"].([]any); len(updOps) != 2 {
		t.Fatalf("expected add+remove label update ops: %+v", updOps)
	}
	if len(backlogMoves) != 1 || backlogMoves[0] != "APP-102" {
		t.Fatalf("expected backlog move, got %v", backlogMoves)
	}

	// Partial failure when PUT succeeds and sprint move fails surfaces SprintWarning.
	mu.Lock()
	failNextSprint = true
	mu.Unlock()
	partialRaw, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraUpdateIssue,
		Key:       "APP-102",
		Priority:  strPtr("High"),
		SprintID:  strPtr("201"),
	})
	if err != nil {
		t.Fatalf("expected partial result with SprintWarning, got error: %v", err)
	}
	if !strings.Contains(partialRaw.(IssueMutationResult).SprintWarning, "Sprint is closed") {
		t.Fatalf("missing SprintWarning: %+v", partialRaw)
	}

	// 4. Transition issue by target status name + mismatch error lists available transitions.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraTransitionIssue,
		Key:       "APP-102",
		To:        "Unknown Status",
	}); err == nil || !strings.Contains(err.Error(), "Взять в работу") || !strings.Contains(err.Error(), "resolution") {
		t.Fatalf("expected available transitions hint, got %v", err)
	}
	trRaw, err := s.Mutate(t.Context(), Mutation{
		Operation:  JiraTransitionIssue,
		Key:        "APP-102",
		To:         "Сделано",
		Resolution: "Done",
		Comment:    "Merged MR !93",
	})
	if err != nil {
		t.Fatalf("transition issue: %v", err)
	}
	if trRaw.(IssueMutationResult).TransitionedVia != "Закрыть" {
		t.Fatalf("unexpected transition result: %+v", trRaw)
	}
	if transitionBody["transition"].(map[string]any)["id"] != "31" {
		t.Fatalf("unexpected transition payload: %+v", transitionBody)
	}

	// 5. Comment create & update.
	c1, err := s.Mutate(t.Context(), Mutation{Operation: JiraComment, Key: "APP-102", Body: "Initial note"})
	if err != nil || c1.(CommentMutationResult).Action != "created" || c1.(CommentMutationResult).CommentID != "301" {
		t.Fatalf("create comment: %+v, %v", c1, err)
	}
	c2, err := s.Mutate(t.Context(), Mutation{Operation: JiraComment, Key: "APP-102", CommentID: "301", Body: "Edited note"})
	if err != nil || c2.(CommentMutationResult).Action != "updated" {
		t.Fatalf("update comment: %+v, %v", c2, err)
	}

	// 6. Link outward & inward (verifies swapped direction!) and unlink.
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraLinkIssues, Action: "link", Key: "APP-101", TargetKey: "APP-102", LinkType: "blocks"}); err != nil {
		t.Fatalf("outward link: %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraLinkIssues, Action: "link", Key: "APP-102", TargetKey: "APP-101", LinkType: "is blocked by"}); err != nil {
		t.Fatalf("inward link: %v", err)
	}
	for i, lp := range linkPayloads {
		inward := lp["inwardIssue"].(map[string]any)["key"]
		outward := lp["outwardIssue"].(map[string]any)["key"]
		linkTypeObj := lp["type"].(map[string]any)
		if inward != "APP-101" || outward != "APP-102" || linkTypeObj["id"] != "10" {
			t.Fatalf("link %d wrong payload: inward=%v outward=%v type=%v", i, inward, outward, linkTypeObj)
		}
	}
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraLinkIssues, Action: "unlink", Key: "APP-101", LinkID: "777"}); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if deletedLinkID != "777" {
		t.Fatalf("expected link 777 deleted, got %q", deletedLinkID)
	}
}

func TestJiraCloudWriteAndSecurityInvariants(t *testing.T) {
	var createdBody map[string]any
	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"accountId":"acc-cloud-1","displayName":"Cloud User"}`)
		case r.URL.Path == "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes":
			_, _ = fmt.Fprint(w, `{"values":[{"id":"10010","name":"Task","subtask":false}]}`)
		case r.URL.Path == "/rest/api/2/issue" && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&createdBody)
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":"900","key":"APP-90"}`)
		case r.URL.Path == "/rest/api/2/issue/APP-90":
			_, _ = fmt.Fprint(w, `{"id":"900","key":"APP-90","fields":{"project":{"key":"APP"},"summary":"Cloud task","status":{"name":"To Do"}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-1":
			_, _ = fmt.Fprint(w, `{"id":"909","key":"APP-1","fields":{"project":{"key":"APP"},"summary":"Cloud epic","issuetype":{"name":"Epic"},"status":{"name":"In Progress"}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-91":
			// Issue was moved to an out-of-scope project SECRET.
			_, _ = fmt.Fprint(w, `{"id":"901","key":"SECRET-1","fields":{"project":{"key":"SECRET"},"summary":"Moved","status":{"name":"Open"}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-92/comment":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"errorMessages":["Body invalid"],"errors":{"body":"too long %s"}}`, fixtureToken)
		case r.URL.Path == "/rest/api/2/issue/APP-92":
			_, _ = fmt.Fprint(w, `{"id":"902","key":"APP-92","fields":{"project":{"key":"APP"},"summary":"Bad","status":{"name":"Open"},"issuelinks":[{"id":"888","type":{"name":"Relates","outward":"relates to","inward":"relates to"},"outwardIssue":{"key":"SECRET-9","fields":{"summary":"Secret","status":{"name":"Open"}}}}]}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-92/transitions":
			// Transition name contains the credential; Mutate must redact inbound errors.
			_, _ = fmt.Fprintf(w, `{"transitions":[{"id":"11","name":"Leak %s","to":{"name":"Done","statusCategory":{"key":"done"}},"fields":{}}]}`, fixtureToken)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.Edition = cloud
	login.Email = "cloud@example.org"
	login.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, login)

	// Cloud uses parent for epicKey and accountId for assignee="me".
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "Task",
		Summary:   strPtr("Cloud task"),
		Assignee:  strPtr("me"),
		EpicKey:   strPtr("APP-1"),
	}); err != nil {
		t.Fatalf("cloud create: %v", err)
	}
	fields := createdBody["fields"].(map[string]any)
	if fields["parent"].(map[string]any)["key"] != "APP-1" || fields["assignee"].(map[string]any)["accountId"] != "acc-cloud-1" {
		t.Fatalf("unexpected cloud fields: %+v", fields)
	}

	// Reject outbound credential leak.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraComment,
		Key:       "APP-90",
		Body:      "leaked " + fixtureToken,
	}); err == nil || strings.Contains(err.Error(), fixtureToken) {
		t.Fatalf("expected credential rejection without echo, got %v", err)
	}

	// Reject moved issue whose actual project is outside allowed scope.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraComment,
		Key:       "APP-91",
		Body:      "hi",
	}); !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable for moved issue, got %v", err)
	}

	// Reject non-customfield keys in customFields and project override in transition fields.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraCreateIssue,
		Project:      "APP",
		IssueType:    "Task",
		Summary:      strPtr("Inject"),
		CustomFields: map[string]any{"project": map[string]string{"key": "OTHER"}},
	}); err == nil {
		t.Fatal("expected customFields validation error")
	}

	// 400 error details keep errBadQuery, surface safe errorMessages, and drop credential-bearing field errors.
	_, err := s.Mutate(t.Context(), Mutation{Operation: JiraComment, Key: "APP-92", Body: "test"})
	if !errors.Is(err, errBadQuery) || !strings.Contains(err.Error(), "Body invalid") || strings.Contains(err.Error(), fixtureToken) {
		t.Fatalf("unexpected 400 error formatting: %v", err)
	}

	// Inbound error containing credential from a 200 OK Jira payload is redacted to errMalformed.
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraTransitionIssue, Key: "APP-92", To: "Nonexistent"}); !errors.Is(err, errMalformed) || strings.Contains(err.Error(), fixtureToken) {
		t.Fatalf("expected credential-bearing transition error redacted to errMalformed, got %v", err)
	}

	// Moved issue rejected as epicKey/parentKey in createIssue and updateIssue.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "Task",
		Summary:   strPtr("Attach moved epic"),
		EpicKey:   strPtr("APP-91"),
	}); !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable for moved epicKey on create, got %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraUpdateIssue,
		Key:       "APP-90",
		ParentKey: strPtr("APP-91"),
	}); !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable for moved parentKey on update, got %v", err)
	}

	// Link/unlink reject out-of-scope targets and out-of-scope or foreign link IDs.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraLinkIssues,
		Action:    "link",
		Key:       "APP-90",
		TargetKey: "SECRET-9",
		LinkType:  "Blocks",
	}); !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable for out-of-scope link target, got %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraLinkIssues,
		Action:    "unlink",
		Key:       "APP-92",
		LinkID:    "888",
	}); !errors.Is(err, errUnavailable) {
		t.Fatalf("expected errUnavailable when unlinking link to out-of-scope issue, got %v", err)
	}

	// Dot-segment project keys are rejected even under wildcard scope ["*"].
	wildLogin := login
	wildLogin.Scope = []string{"*"}
	wildLogin.Token = ""
	mustConnect(t, s, jira, wildLogin)
	for _, badProject := range []string{".", "..", "APP.DOT"} {
		if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraGetMeta, Project: badProject}); !errors.Is(err, errUnavailable) {
			t.Fatalf("expected errUnavailable for bad project %q in get_meta, got %v", badProject, err)
		}
		if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraCreateIssue, Project: badProject, IssueType: "Task", Summary: strPtr("x")}); !errors.Is(err, errUnavailable) {
			t.Fatalf("expected errUnavailable for bad project %q in create, got %v", badProject, err)
		}
	}
}

func TestExtractCustomSprintsCloudObjects(t *testing.T) {
	raw := map[string]json.RawMessage{
		"customfield_10020": json.RawMessage(`[
			{"id":10,"name":"Sprint 10","state":"closed","boardId":4,"startDate":"2026-10-01","endDate":"2026-10-14"},
			{"id":12,"name":"Sprint 12","state":"FUTURE","originBoardId":7},
			{"id":11,"name":"Sprint 11","state":"active","boardId":4,"originBoardId":9}
		]`),
	}
	sprints := extractCustomSprints(raw, []string{"customfield_10020"})
	if len(sprints) != 3 {
		t.Fatalf("expected 3 sprints, got %+v", sprints)
	}
	if sprints[0].ID != 11 || sprints[0].State != "active" || sprints[0].BoardID != 4 {
		t.Fatalf("unexpected active sprint: %+v", sprints[0])
	}
	if sprints[1].ID != 12 || sprints[1].State != "future" || sprints[1].BoardID != 7 {
		t.Fatalf("unexpected future sprint with originBoardId fallback: %+v", sprints[1])
	}
	if sprints[2].ID != 10 || sprints[2].State != "closed" {
		t.Fatalf("unexpected closed sprint: %+v", sprints[2])
	}
}

func TestJiraTransitionResolutionLocalizedIDAndFallback(t *testing.T) {
	var (
		mu             sync.Mutex
		transitionBody map[string]any
		postCount      int
	)

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"dev_ru","displayName":"Dev RU"}`)
		case r.URL.Path == "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/issue/APP-50" && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{"id":"500","key":"APP-50","fields":{"project":{"key":"APP"},"summary":"Localized board task","issuetype":{"name":"DevTask"},"status":{"name":"Задача в работе","statusCategory":{"key":"indeterminate"}}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-50/transitions" && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{
				"transitions":[
					{
						"id":"41",
						"name":"Готово",
						"to":{"name":"Сделано","statusCategory":{"key":"done"}},
						"fields":{
							"resolution":{
								"required":true,
								"name":"Резолюция",
								"schema":{"type":"resolution"},
								"allowedValues":[
									{"id":"10000","name":"Выполнен"},
									{"id":"10001","name":"Дубликат"},
									{"id":"10002","name":"Дубликат"}
								]
							},
							"customfield_10500":{
								"required":false,
								"name":"Подтверждено",
								"schema":{"type":"option"},
								"allowedValues":[
									{"id":"20001","value":"Да"},
									{"id":"20002","value":"Нет"}
								]
							}
						}
					}
				]
			}`)
		case r.URL.Path == "/rest/api/2/issue/APP-50/transitions" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			transitionBody = body
			postCount++
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, login)

	// 1. jira_get_issue(includeTransitions=true) exposes both id and name in allowedValues.
	issueRes := mustQuery(t, s, Query{Operation: JiraIssue, Key: "APP-50", IncludeTransitions: true})
	tr := issueRes.Items[0].Transitions[0]
	if len(tr.RequiredFields) != 1 || len(tr.RequiredFields[0].AllowedValues) != 3 {
		t.Fatalf("unexpected required fields: %+v", tr.RequiredFields)
	}
	if tr.RequiredFields[0].AllowedValues[0] != (JiraAllowedValue{ID: "10000", Name: "Выполнен"}) {
		t.Fatalf("expected id+name in allowedValues, got %+v", tr.RequiredFields[0].AllowedValues[0])
	}

	// Transition mismatch hint includes "id: name" pairs for disambiguation.
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraTransitionIssue, Key: "APP-50", To: "Missing"}); err == nil ||
		!strings.Contains(err.Error(), "10000: Выполнен") || !strings.Contains(err.Error(), "10001: Дубликат") || !strings.Contains(err.Error(), "10002: Дубликат") {
		t.Fatalf("expected id:name hints in mismatch error, got %v", err)
	}

	// 2. Localized resolution name resolves to {"id": "10000"} + custom select field resolves to {"id": "20001"}.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:  JiraTransitionIssue,
		Key:        "APP-50",
		To:         "Сделано",
		Resolution: "выполнен",
		Fields:     map[string]any{"customfield_10500": "Да"},
	}); err != nil {
		t.Fatalf("localized transition failed: %v", err)
	}
	resField := transitionBody["fields"].(map[string]any)["resolution"].(map[string]any)
	if resField["id"] != "10000" || resField["name"] != nil {
		t.Fatalf("expected resolution {\"id\":\"10000\"}, got %+v", resField)
	}
	cfField := transitionBody["fields"].(map[string]any)["customfield_10500"].(map[string]any)
	if cfField["id"] != "20001" {
		t.Fatalf("expected custom select resolved to id 20001, got %+v", cfField)
	}

	// 3. Unmatched English resolution falls back to {"name": "Done"}.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:  JiraTransitionIssue,
		Key:        "APP-50",
		To:         "Сделано",
		Resolution: "Done",
	}); err != nil {
		t.Fatalf("english fallback transition failed: %v", err)
	}
	resField = transitionBody["fields"].(map[string]any)["resolution"].(map[string]any)
	if resField["name"] != "Done" || resField["id"] != nil {
		t.Fatalf("expected resolution fallback {\"name\":\"Done\"}, got %+v", resField)
	}

	// 4. Ambiguous localized resolution ("Дубликат") returns error listing both IDs without POSTing.
	beforePosts := postCount
	_, err := s.Mutate(t.Context(), Mutation{
		Operation:  JiraTransitionIssue,
		Key:        "APP-50",
		To:         "Сделано",
		Resolution: "Дубликат",
	})
	if err == nil || !strings.Contains(err.Error(), "10001: Дубликат") || !strings.Contains(err.Error(), "10002: Дубликат") || postCount != beforePosts {
		t.Fatalf("expected ambiguity error without POST, got err=%v posts=%d->%d", err, beforePosts, postCount)
	}

	// 5. Explicit resolution ID disambiguates cleanly.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:  JiraTransitionIssue,
		Key:        "APP-50",
		To:         "Сделано",
		Resolution: "10002",
	}); err != nil {
		t.Fatalf("explicit resolution id transition failed: %v", err)
	}
	resField = transitionBody["fields"].(map[string]any)["resolution"].(map[string]any)
	if resField["id"] != "10002" {
		t.Fatalf("expected resolution {\"id\":\"10002\"}, got %+v", resField)
	}
}

func TestJiraLocalizedLookupIDsAcrossCreateUpdateLink(t *testing.T) {
	var (
		mu              sync.Mutex
		createdPayloads []map[string]any
		updatedPayloads []map[string]any
		linkPayloads    []map[string]any
	)

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"pm_ru","displayName":"PM RU"}`)
		case r.URL.Path == "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[{"id":"customfield_10103","name":"Epic Name","custom":true,"schema":{"type":"string","custom":"com.pyxis.greenhopper.jira:gh-epic-label"}}]`)
		case r.URL.Path == "/rest/api/2/priority":
			_, _ = fmt.Fprint(w, `[{"id":"2","name":"Высокий"},{"id":"3","name":"Средний"}]`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes":
			_, _ = fmt.Fprint(w, `{"values":[
				{"id":"10002","name":"Ошибка","untranslatedName":"Bug","subtask":false},
				{"id":"10003","name":"Эпик","untranslatedName":"Epic","subtask":false}
			]}`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes/10002":
			_, _ = fmt.Fprint(w, `{"values":[
				{"fieldId":"customfield_10999","name":"Команда","required":false,"schema":{"type":"option"},"allowedValues":[{"id":"30001","value":"Команда A"},{"id":"30002","value":"Команда B"}]}
			]}`)
		case r.URL.Path == "/rest/api/2/project/APP/components":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/project/APP/versions":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/issue" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createdPayloads = append(createdPayloads, body)
			n := len(createdPayloads)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":"%d","key":"APP-%d"}`, 700+n, 200+n)
		case (r.URL.Path == "/rest/api/2/issue/APP-201" || r.URL.Path == "/rest/api/2/issue/APP-202" || r.URL.Path == "/rest/api/2/issue/APP-203") && r.Method == http.MethodGet:
			key := strings.TrimPrefix(r.URL.Path, "/rest/api/2/issue/")
			_, _ = fmt.Fprintf(w, `{"id":"701","key":%q,"fields":{"project":{"key":"APP"},"summary":"Localized","issuetype":{"name":"Ошибка"},"status":{"name":"Открыт"}}}`, key)
		case r.URL.Path == "/rest/api/2/issue/APP-201/editmeta":
			_, _ = fmt.Fprint(w, `{"fields":{"customfield_10999":{"name":"Команда","schema":{"type":"option"},"allowedValues":[{"id":"30001","value":"Команда A"},{"id":"30002","value":"Команда B"}]}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-201" && r.Method == http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			updatedPayloads = append(updatedPayloads, body)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/rest/api/2/issueLinkType":
			_, _ = fmt.Fprint(w, `{"issueLinkTypes":[
				{"id":"10003","name":"Блокирует","outward":"блокирует","inward":"заблокировано"},
				{"id":"10004","name":"Дубликат 1","outward":"дублирует","inward":"дублируется"},
				{"id":"10005","name":"Дубликат 2","outward":"дублирует","inward":"дублируется"}
			]}`)
		case r.URL.Path == "/rest/api/2/issueLink" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			linkPayloads = append(linkPayloads, body)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, login)

	// 1. jira_get_meta returns id+name for priorities and allowedValues.
	metaRaw, err := s.Mutate(t.Context(), Mutation{Operation: JiraGetMeta, Project: "APP", IssueType: "Bug"})
	if err != nil {
		t.Fatalf("get_meta: %v", err)
	}
	meta := metaRaw.(JiraProjectMeta)
	if len(meta.Priorities) != 2 || meta.Priorities[0] != (JiraAllowedValue{ID: "2", Name: "Высокий"}) {
		t.Fatalf("expected priorities with id+name, got %+v", meta.Priorities)
	}
	if len(meta.CreateFields) != 1 || meta.CreateFields[0].AllowedValues[0] != (JiraAllowedValue{ID: "30001", Name: "Команда A"}) {
		t.Fatalf("expected createFields allowedValues with id+name, got %+v", meta.CreateFields)
	}

	// 2. Create with localized issueType ("Ошибка"), localized priority ("Высокий"), and custom select ("Команда A") -> all resolve to IDs.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraCreateIssue,
		Project:      "APP",
		IssueType:    "Ошибка",
		Summary:      strPtr("Bug 1"),
		Priority:     strPtr("Высокий"),
		CustomFields: map[string]any{"customfield_10999": map[string]any{"value": "Команда A"}},
	}); err != nil {
		t.Fatalf("create localized bug: %v", err)
	}
	f0 := createdPayloads[0]["fields"].(map[string]any)
	if f0["issuetype"].(map[string]any)["id"] != "10002" ||
		f0["priority"].(map[string]any)["id"] != "2" ||
		f0["customfield_10999"].(map[string]any)["id"] != "30001" {
		t.Fatalf("expected IDs for issuetype/priority/customfield, got %+v", f0)
	}

	// 3. Create with English untranslated issueType ("Bug") resolves to ID "10002", and English priority ("High") falls back to name.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "Bug",
		Summary:   strPtr("Bug 2"),
		Priority:  strPtr("High"),
	}); err != nil {
		t.Fatalf("create english fallback bug: %v", err)
	}
	f1 := createdPayloads[1]["fields"].(map[string]any)
	if f1["issuetype"].(map[string]any)["id"] != "10002" || f1["priority"].(map[string]any)["name"] != "High" {
		t.Fatalf("unexpected english fallback fields: %+v", f1)
	}

	// 4. Create Epic by numeric ID detects Epic and auto-fills DC epicName custom field.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "10003",
		Summary:   strPtr("New Q1 Epic"),
	}); err != nil {
		t.Fatalf("create epic by id: %v", err)
	}
	f2 := createdPayloads[2]["fields"].(map[string]any)
	if f2["issuetype"].(map[string]any)["id"] != "10003" || f2["customfield_10103"] != "New Q1 Epic" {
		t.Fatalf("expected epic id + auto-filled epicName, got %+v", f2)
	}

	// 5. Update with localized priority ("Средний") and custom select ("Команда B") -> both resolve to IDs via priority cache + editmeta.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraUpdateIssue,
		Key:          "APP-201",
		Priority:     strPtr("Средний"),
		CustomFields: map[string]any{"customfield_10999": "Команда B"},
	}); err != nil {
		t.Fatalf("update localized fields: %v", err)
	}
	uf := updatedPayloads[0]["fields"].(map[string]any)
	if uf["priority"].(map[string]any)["id"] != "3" || uf["customfield_10999"].(map[string]any)["id"] != "30002" {
		t.Fatalf("expected updated priority & customfield resolved to IDs, got %+v", uf)
	}

	// 6. Link by localized phrase resolves to type.id, ambiguous linkType returns both IDs, explicit ID disambiguates.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraLinkIssues,
		Action:    "link",
		Key:       "APP-201",
		TargetKey: "APP-202",
		LinkType:  "блокирует",
	}); err != nil {
		t.Fatalf("localized link: %v", err)
	}
	if linkPayloads[0]["type"].(map[string]any)["id"] != "10003" {
		t.Fatalf("expected link type id 10003, got %+v", linkPayloads[0]["type"])
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraLinkIssues,
		Action:    "link",
		Key:       "APP-201",
		TargetKey: "APP-202",
		LinkType:  "дублирует",
	}); err == nil || !strings.Contains(err.Error(), "10004") || !strings.Contains(err.Error(), "10005") {
		t.Fatalf("expected ambiguous linkType error listing IDs, got %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraLinkIssues,
		Action:    "link",
		Key:       "APP-201",
		TargetKey: "APP-202",
		LinkType:  "10005",
	}); err != nil {
		t.Fatalf("link by explicit id: %v", err)
	}
	if linkPayloads[1]["type"].(map[string]any)["id"] != "10005" {
		t.Fatalf("expected link type id 10005, got %+v", linkPayloads[1]["type"])
	}
}

func TestJiraLookupAmbiguityMultiSelectNumericNamesAndFallback(t *testing.T) {
	var (
		mu             sync.Mutex
		createdPayload map[string]any
		updatedPayload map[string]any
		failMeta       bool
	)

	s, login := serviceFor(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		isFailing := failMeta
		mu.Unlock()

		switch {
		case r.URL.Path == "/rest/api/2/myself":
			_, _ = fmt.Fprint(w, `{"name":"pm_edge"}`)
		case r.URL.Path == "/rest/api/2/field":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/priority":
			if isFailing {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = fmt.Fprint(w, `[{"id":"10100","name":"1"},{"id":"10201","name":"Высокий"},{"id":"10202","name":"Высокий"}]`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes":
			if isFailing {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = fmt.Fprint(w, `{"values":[
				{"id":"10001","name":"Задача","subtask":false},
				{"id":"10002","name":"Задача","subtask":false},
				{"id":"10003","name":"10004","subtask":false},
				{"id":"10004","name":"Unique","subtask":false}
			]}`)
		case r.URL.Path == "/rest/api/2/issue/createmeta/APP/issuetypes/10004":
			_, _ = fmt.Fprint(w, `{"values":[
				{"fieldId":"customfield_10999","name":"Команды","schema":{"type":"array"},"allowedValues":[{"id":"30001","value":"Команда A"},{"id":"30002","value":"Команда B"}]},
				{"fieldId":"customfield_10998","name":"Регион","schema":{"type":"option"},"allowedValues":[{"id":"40001","value":"РФ"},{"id":"40002","value":"РФ"}]}
			]}`)
		case r.URL.Path == "/rest/api/2/project/APP/components", r.URL.Path == "/rest/api/2/project/APP/versions":
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == "/rest/api/2/issue" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			createdPayload = body
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{"id":"800","key":"APP-300"}`)
		case r.URL.Path == "/rest/api/2/issue/APP-300" && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `{"id":"800","key":"APP-300","fields":{"project":{"key":"APP"},"summary":"Edge","issuetype":{"name":"Unique"},"status":{"name":"Open"}}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-300/editmeta":
			if isFailing {
				http.NotFound(w, r)
				return
			}
			_, _ = fmt.Fprint(w, `{"fields":{}}`)
		case r.URL.Path == "/rest/api/2/issue/APP-300" && r.Method == http.MethodPut:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			updatedPayload = body
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	login.AccessMode = domain.AtlassianAccessReadWrite
	mustConnect(t, s, jira, login)

	// 1. Ambiguous issueType fails in BOTH jira_get_meta and jira_create_issue.
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraGetMeta, Project: "APP", IssueType: "Задача"}); err == nil ||
		!strings.Contains(err.Error(), "10001: Задача") || !strings.Contains(err.Error(), "10002: Задача") {
		t.Fatalf("expected ambiguous issueType error in get_meta, got %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{Operation: JiraCreateIssue, Project: "APP", IssueType: "Задача", Summary: strPtr("x")}); err == nil ||
		!strings.Contains(err.Error(), "10001: Задача") || !strings.Contains(err.Error(), "10002: Задача") {
		t.Fatalf("expected ambiguous issueType error in create_issue, got %v", err)
	}

	// 2. Exact ID match ("10004") wins over an earlier type whose name is "10004",
	// numeric priority name ("1") resolves to catalog ID "10100", and multi-select custom field resolves every element.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "10004",
		Summary:   strPtr("Multi-select and numeric priority"),
		Priority:  strPtr("1"),
		CustomFields: map[string]any{
			"customfield_10999": []any{"Команда A", map[string]any{"value": "Команда B"}},
		},
	}); err != nil {
		t.Fatalf("create with exact id + numeric priority + multi-select: %v", err)
	}
	cf := createdPayload["fields"].(map[string]any)
	if cf["issuetype"].(map[string]any)["id"] != "10004" || cf["priority"].(map[string]any)["id"] != "10100" {
		t.Fatalf("unexpected issuetype/priority resolution: %+v", cf)
	}
	ms := cf["customfield_10999"].([]any)
	if len(ms) != 2 || ms[0].(map[string]any)["id"] != "30001" || ms[1].(map[string]any)["id"] != "30002" {
		t.Fatalf("expected multi-select resolved to IDs, got %+v", ms)
	}

	// 3. Ambiguous priority and ambiguous custom select field return clear errors.
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation: JiraCreateIssue,
		Project:   "APP",
		IssueType: "10004",
		Summary:   strPtr("Ambig prio"),
		Priority:  strPtr("Высокий"),
	}); err == nil || !strings.Contains(err.Error(), "10201: Высокий") || !strings.Contains(err.Error(), "10202: Высокий") {
		t.Fatalf("expected ambiguous priority error, got %v", err)
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraCreateIssue,
		Project:      "APP",
		IssueType:    "10004",
		Summary:      strPtr("Ambig select"),
		CustomFields: map[string]any{"customfield_10998": "РФ"},
	}); err == nil || !strings.Contains(err.Error(), "40001: РФ") || !strings.Contains(err.Error(), "40002: РФ") {
		t.Fatalf("expected ambiguous custom select error, got %v", err)
	}

	// 4. Graceful degradation when /priority, /createmeta, and /editmeta fail with 500/404.
	mu.Lock()
	failMeta = true
	mu.Unlock()
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraCreateIssue,
		Project:      "APP",
		IssueType:    "DevTask",
		Summary:      strPtr("Fallback create"),
		Priority:     strPtr("High"),
		CustomFields: map[string]any{"customfield_10999": map[string]any{"value": "Команда A"}},
	}); err != nil {
		t.Fatalf("expected graceful fallback on create when metadata endpoints fail: %v", err)
	}
	cf = createdPayload["fields"].(map[string]any)
	if cf["issuetype"].(map[string]any)["name"] != "DevTask" || cf["priority"].(map[string]any)["name"] != "High" {
		t.Fatalf("unexpected fallback create fields: %+v", cf)
	}
	if _, err := s.Mutate(t.Context(), Mutation{
		Operation:    JiraUpdateIssue,
		Key:          "APP-300",
		Priority:     strPtr("Medium"),
		CustomFields: map[string]any{"customfield_10999": map[string]any{"value": "Команда B"}},
	}); err != nil {
		t.Fatalf("expected graceful fallback on update when priority/editmeta fail: %v", err)
	}
	uf := updatedPayload["fields"].(map[string]any)
	if uf["priority"].(map[string]any)["name"] != "Medium" || uf["customfield_10999"].(map[string]any)["value"] != "Команда B" {
		t.Fatalf("unexpected fallback update fields: %+v", uf)
	}
}
