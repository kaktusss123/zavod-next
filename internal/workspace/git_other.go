//go:build !linux

package workspace

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (i *Inspector) prepareGitCommand(
	cmdCtx context.Context,
	vp *verifiedProject,
	args []string,
) (*exec.Cmd, func(), error) {
	if vp == nil || vp.gitDirPath == "" || vp.canonicalPath == "" {
		return nil, func() {}, fmt.Errorf("%w: unverified git paths", domain.ErrForbidden)
	}

	fullArgs := make([]string, 0, len(args)+7)
	fullArgs = append(fullArgs,
		"--literal-pathspecs",
		"--git-dir="+vp.gitDirPath,
		"--work-tree="+vp.canonicalPath,
		"-c", "core.quotepath=false",
		"-c", "color.ui=never",
	)
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(cmdCtx, i.gitBin, fullArgs...)
	cmd.Dir = vp.canonicalPath
	cmd.Env = sanitizedGitEnv()
	return cmd, func() {}, nil
}
