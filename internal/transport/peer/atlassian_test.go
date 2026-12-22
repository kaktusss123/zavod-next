package peer

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestJiraLookupResponseValidation(t *testing.T) {
	const site = "https://example.org/jira"
	hit := domain.JiraIssue{Key: "APP-1", Title: "Review", URL: site + "/browse/APP-1", Assignee: "Alex", Mine: true}
	exact := domain.JiraIssue{Key: "APP-2", Title: "Details", URL: site + "/browse/APP-2", Description: new(string)}
	for _, issues := range [][]domain.JiraIssue{{}, {hit}, {exact}} {
		if !validJiraLookup(site, domain.JiraLookupResult{Issues: issues}) {
			t.Fatalf("valid response rejected: %+v", issues)
		}
	}
	for _, issues := range [][]domain.JiraIssue{
		nil, {hit, hit}, {hit, exact},
		{{Key: "APP-1", Title: "Review", Description: new(string)}},
		{{Key: "APP-1", Title: "Review", URL: "https://other.example.org/browse/APP-1"}},
		{{Key: "APP-1", Title: "Review", URL: exact.URL}},
		{{Key: "APP-1", URL: hit.URL}},
		{{Key: "APP-1?x", Title: "Review", URL: hit.URL + "?x"}},
	} {
		if validJiraLookup(site, domain.JiraLookupResult{Issues: issues}) {
			t.Fatalf("malformed response accepted: %+v", issues)
		}
	}
}

func TestPrepareAtlassianPeerCommandBackwardsCompatibility(t *testing.T) {
	roCmd := domain.AtlassianCommand{
		Product: "jira",
		Login: &domain.AtlassianLogin{
			Edition:    "datacenter",
			BaseURL:    "https://jira.example.org",
			Scope:      []string{"TEAM"},
			AccessMode: domain.AtlassianAccessReadOnly,
		},
	}
	preparedRO := prepareAtlassianPeerCommand(roCmd)
	if roCmd.Login.AccessMode != domain.AtlassianAccessReadOnly {
		t.Fatal("input login must not be mutated")
	}
	rawRO, err := json.Marshal(preparedRO)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawRO), "accessMode") {
		t.Fatalf("default read_only must omit accessMode on peer wire for older nodes: %s", rawRO)
	}

	rwCmd := domain.AtlassianCommand{
		Product: "jira",
		Login: &domain.AtlassianLogin{
			Edition:    "datacenter",
			BaseURL:    "https://jira.example.org",
			Scope:      []string{"TEAM"},
			AccessMode: domain.AtlassianAccessReadWrite,
		},
	}
	rawRW, err := json.Marshal(prepareAtlassianPeerCommand(rwCmd))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawRW), `"accessMode":"read_write"`) {
		t.Fatalf("explicit read_write must be preserved on peer wire: %s", rawRW)
	}
	if strings.Contains(string(rawRW), "defaultProject") {
		t.Fatalf("empty defaultProject must be omitted on peer wire for older nodes: %s", rawRW)
	}

	wsDefaultCmd := domain.AtlassianCommand{
		Product: "jira",
		Login: &domain.AtlassianLogin{
			Edition:        "datacenter",
			BaseURL:        "https://jira.example.org",
			Scope:          []string{"TEAM"},
			DefaultProject: "   ",
		},
	}
	rawWS, err := json.Marshal(prepareAtlassianPeerCommand(wsDefaultCmd))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawWS), "defaultProject") {
		t.Fatalf("whitespace defaultProject must be omitted on peer wire: %s", rawWS)
	}

	setDefaultCmd := domain.AtlassianCommand{
		Product: "jira",
		Login: &domain.AtlassianLogin{
			Edition:        "datacenter",
			BaseURL:        "https://jira.example.org",
			Scope:          []string{"TEAM"},
			DefaultProject: " TEAM ",
		},
	}
	rawSet, err := json.Marshal(prepareAtlassianPeerCommand(setDefaultCmd))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSet), `"defaultProject":"TEAM"`) {
		t.Fatalf("explicit defaultProject must be preserved on peer wire: %s", rawSet)
	}
}
