package workspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionGitDeadlinePreservesProjectFailure(t *testing.T) {
	projects := []domain.ProjectRef{{CanonicalPath: "/one"}, {CanonicalPath: "/two"}}
	failed := &domain.ProjectPreparationError{Path: "/two", Reason: "fetch_failed"}
	errs := []error{context.DeadlineExceeded, failed}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	if err := sessionPlanError(ctx, projects, errs); !errors.Is(err, failed) {
		t.Fatalf("lost project failure: %v", err)
	}
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if err := sessionPlanError(canceled, projects, errs); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost request cancellation: %v", err)
	}
}
