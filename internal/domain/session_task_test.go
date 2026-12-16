package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeSessionTaskValidationAndEquality(t *testing.T) {
	if got, err := NormalizeSessionTask(nil); err != nil || got != nil {
		t.Fatalf("NormalizeSessionTask(nil) = (%+v, %v), want (nil, nil)", got, err)
	}

	valid, err := NormalizeSessionTask(&SessionTask{
		Key:   "  TEAM-42 ",
		Title: "  Fix retry loop  ",
		URL:   "https://jira.example.org/browse/TEAM-42",
	})
	if err != nil {
		t.Fatalf("NormalizeSessionTask valid: %v", err)
	}
	if valid.Key != "TEAM-42" || valid.Title != "Fix retry loop" || valid.Source != SessionTaskSourceManual {
		t.Fatalf("normalized task = %+v", valid)
	}
	if !valid.Equal(&SessionTask{
		Key:    "TEAM-42",
		Title:  "Fix retry loop",
		URL:    "https://jira.example.org/browse/TEAM-42",
		Source: SessionTaskSourceManual,
	}) {
		t.Fatalf("Equal returned false for identical task")
	}
	if valid.Equal(nil) || (*SessionTask)(nil).Equal(valid) {
		t.Fatalf("Equal returned true comparing nil and non-nil task")
	}
	if !(*SessionTask)(nil).Equal(nil) {
		t.Fatalf("Equal returned false for (nil, nil)")
	}

	invalidCases := []struct {
		name string
		in   SessionTask
	}{
		{"empty key", SessionTask{Key: "   "}},
		{"whitespace in key", SessionTask{Key: "TEAM 42"}},
		{"backtick in key", SessionTask{Key: "TEAM`42"}},
		{"control char in key", SessionTask{Key: "TEAM\n42"}},
		{"too long key", SessionTask{Key: strings.Repeat("A", 129)}},
		{"control char in title", SessionTask{Key: "TEAM-1", Title: "Line 1\nLine 2"}},
		{"non-http url", SessionTask{Key: "TEAM-1", URL: "javascript:alert(1)"}},
		{"url with userinfo", SessionTask{Key: "TEAM-1", URL: "https://user:pass@jira.example.org/browse/TEAM-1"}},
		{"invalid source", SessionTask{Key: "TEAM-1", Source: "github"}},
	}
	for _, tc := range invalidCases {
		if _, err := NormalizeSessionTask(&tc.in); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: err = %v, want ErrBadRequest", tc.name, err)
		}
	}
}
