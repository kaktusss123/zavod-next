package engine

import (
	"strings"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSelectedReplies(t *testing.T) {
	versions := []domain.ScheduleVersion{{ID: "first"}, {ID: "second"}, {ID: "third"}}
	for _, answer := range []string{"", "null", "[0]", "[-1]", "[4]", "[1,1]", "[2,1]", "[1.2]", "[1] yes", `["first"]`} {
		if _, ok := selectedReplies(answer, versions); ok {
			t.Errorf("accepted invalid selection %q", answer)
		}
	}
	if got, ok := selectedReplies("[]", versions); !ok || len(got) != 0 {
		t.Fatal("explicit empty selection should suppress the notification")
	}
	if got, ok := selectedReplies("[1, 3]", versions); !ok || len(got) != 2 || got[0].ID != "first" || got[1].ID != "third" {
		t.Fatalf("selected %v", got)
	}
}

func TestDefaultDiscussionConditionIncludesReviewBotsAndApprovals(t *testing.T) {
	for _, want := range []string{"PR/MR approvals", "humans or review bots"} {
		if !strings.Contains(defaultDiscussionCondition, want) {
			t.Fatalf("expected %q in defaultDiscussionCondition, got %q", want, defaultDiscussionCondition)
		}
	}
	if strings.Contains(defaultDiscussionCondition, "Ignore bots") {
		t.Fatalf("condition still blindly ignores bots: %q", defaultDiscussionCondition)
	}
}

func TestWorkMessageForDiscussionCI(t *testing.T) {
	spec := domain.ScheduleSpec{
		Discussion: "work",
		ReviewURL:  "https://github.com/acme/app/pull/42",
		Reason:     "Разберу новые замечания",
		Condition:  defaultDiscussionCondition,
	}

	ciOnly := workMessage(domain.ScheduleResult{
		Reason:    spec.Reason,
		ReviewURL: spec.ReviewURL,
		Head:      "abc123",
		Versions:  []domain.ScheduleVersion{{ID: "ci:gh:check:101", State: domain.ScheduleVersionCIFailed}},
	}, spec)
	for _, want := range []string{
		"CI failure event",
		"failed CI checks/pipeline logs",
		"flaky tests or infrastructure issues",
		"Do not edit files, commit, push, or reply in the PR/MR",
		"ci:gh:check:101",
	} {
		if !strings.Contains(ciOnly, want) {
			t.Fatalf("ciOnly missing %q:\n%s", want, ciOnly)
		}
	}

	mixed := workMessage(domain.ScheduleResult{
		Reason:    spec.Reason,
		ReviewURL: spec.ReviewURL,
		Head:      "abc123",
		Versions: []domain.ScheduleVersion{
			{ID: "ci:gh:check:101", State: domain.ScheduleVersionCIFailed},
			{ID: "c1", State: "COMMENTED"},
		},
	}, spec)
	for _, want := range []string{
		"Review discussion and CI failure event",
		"failed CI checks/pipeline logs",
		"Critically evaluate each review finding",
		"Do not edit files, commit, push, or reply in the PR/MR",
	} {
		if !strings.Contains(mixed, want) {
			t.Fatalf("mixed missing %q:\n%s", want, mixed)
		}
	}

	approvalOnly := workMessage(domain.ScheduleResult{
		Reason:    spec.Reason,
		ReviewURL: spec.ReviewURL,
		Head:      "abc123",
		Versions:  []domain.ScheduleVersion{{ID: "r1", State: "APPROVED"}},
	}, spec)
	for _, want := range []string{
		"Review discussion event",
		"comments or approvals",
		"readiness to merge",
		"Do not edit files, commit, push, or reply in the PR/MR",
	} {
		if !strings.Contains(approvalOnly, want) {
			t.Fatalf("approvalOnly missing %q:\n%s", want, approvalOnly)
		}
	}
}
