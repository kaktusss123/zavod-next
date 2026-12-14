//go:build !unix

package updater

import (
	"fmt"
	"os"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type RestartPlan struct {
	ExecPath      string
	StagedPath    string
	StageDir      string
	BackupPath    string
	TargetRelease domain.UpdateRelease
	lockFile      *os.File
}

func (p *RestartPlan) Cleanup() {
	if p == nil {
		return
	}
	if p.StageDir != "" {
		_ = os.RemoveAll(p.StageDir)
		p.StageDir = ""
	}
	if p.lockFile != nil {
		_ = p.lockFile.Close()
		p.lockFile = nil
	}
}

func acquireUpdateLock(string) (*os.File, error) {
	return nil, fmt.Errorf("%w: in-app self-update is only supported on unix platforms", domain.ErrUnsupportedCapability)
}

func FinalizeSwapAndExec(*RestartPlan, []string, []string) error {
	return fmt.Errorf("%w: in-app self-update is only supported on unix platforms", domain.ErrUnsupportedCapability)
}
