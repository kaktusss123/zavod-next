//go:build !linux && !darwin

package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (i *Inspector) prepareGitCommand(_ context.Context, _ *verifiedProject, _ []string) (*exec.Cmd, error) {
	return nil, fmt.Errorf("%w: safe Git inspection is unavailable on this platform", domain.ErrForbidden)
}

type gitSnapshot struct{ *os.Root }

func (*gitSnapshot) close() {}
