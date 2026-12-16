package peer

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestJiraLookupResponseValidation(t *testing.T) {
	const site = "https://example.org/jira"
	hit := domain.JiraIssue{Key: "APP-1", Title: "Review", URL: site + "/browse/APP-1"}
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
