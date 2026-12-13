package workspace

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestSessionGitDeadlinePreservesProjectFailure(t *testing.T) {
	dir := t.TempDir()
	initRepo := exec.Command("git", "init", "-b", "main", dir)
	initRepo.Env = sanitizedGitEnv()
	if err := initRepo.Run(); err != nil {
		t.Fatal(err)
	}
	ins := New(t.TempDir())
	p, err := ins.CanonicalizeProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	vp, err := verifyProjectDir(p)
	if err != nil {
		t.Fatal(err)
	}
	defer vp.close()
	if err := ins.cleanCheckout(t.Context(), vp); err != nil {
		t.Fatalf("expected a clean repository: %v", err)
	}
	projects := []domain.ProjectRef{p, {CanonicalPath: "/two"}}
	failed := &domain.ProjectPreparationError{Path: "/two", Reason: "fetch_failed"}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(0, 0))
	defer cancel()
	errs := []error{ins.cleanCheckout(ctx, vp), failed}
	if !errors.Is(errs[0], context.DeadlineExceeded) {
		t.Errorf("status deadline misclassified: %v", errs[0])
	}
	if err := sessionPlanError(ctx, projects, errs); !errors.Is(err, failed) {
		t.Fatalf("lost project failure: %v", err)
	}
	canceled, stop := context.WithCancel(t.Context())
	stop()
	if err := sessionPlanError(canceled, projects, errs); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost request cancellation: %v", err)
	}
	ins.gitBin = dir + "/unavailable"
	var failure *domain.ProjectPreparationError
	if err := ins.cleanCheckout(t.Context(), vp); !errors.As(err, &failure) || failure.Reason != "update_failed" {
		t.Fatalf("status failure misclassified: %v", err)
	}
}
