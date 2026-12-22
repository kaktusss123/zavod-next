package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

var _ domain.NativeForker = (*Driver)(nil)

type threadForkParams struct {
	ThreadID string `json:"threadId"`
	Cwd      string `json:"cwd,omitempty"`
}

type threadRollbackParams struct {
	ThreadID string `json:"threadId"`
	NumTurns int    `json:"numTurns"`
}

// ForkNativeSession branches an existing Codex app-server thread via `thread/fork`,
// and when targeting an earlier turn boundary rolls back the newly created child
// thread by `DropTurnsFromEnd` turns without mutating the parent thread.
func (d *Driver) ForkNativeSession(ctx context.Context, req domain.NativeForkRequest) (domain.NativeForkResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.NativeForkResult{}, err
	}
	if !req.IsTip && !req.CanNativeTurnFork {
		return domain.NativeForkResult{}, fmt.Errorf("%w: codex native fork requires a completed turn boundary", domain.ErrUnsupportedCapability)
	}
	sourceID := strings.TrimSpace(req.SourceNativeSessionID)
	if sourceID == "" {
		return domain.NativeForkResult{}, fmt.Errorf("%w: source native thread id is required", domain.ErrUnsupportedCapability)
	}

	cwd := effectiveCodexCwd(domain.LaunchSpec{
		WorkspaceDir: req.TargetWorkspaceDir,
		Projects:     req.Projects,
	})
	trCfg := d.transportConfig(d.currentLaunchSpec())
	trCfg.Dir = cwd

	tr, err := transport.Start(ctx, trCfg)
	if tr != nil {
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
			_ = d.closeTr(closeCtx, tr)
			cancel()
		}()
	}
	if err != nil {
		return domain.NativeForkResult{}, err
	}

	initCtx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()

	if err := d.initialize(initCtx, tr); err != nil {
		return domain.NativeForkResult{}, err
	}

	forkRes := tr.Call(initCtx, "thread/fork", threadForkParams{
		ThreadID: sourceID,
		Cwd:      cwd,
	}, nil)
	if forkRes.Err != nil {
		return domain.NativeForkResult{}, fmt.Errorf("codex thread/fork: %w", forkRes.Err)
	}
	var opened threadOpenResponse
	if err := json.Unmarshal(forkRes.Result, &opened); err != nil {
		return domain.NativeForkResult{}, fmt.Errorf("decode codex thread/fork response: %w", err)
	}
	newThreadID := strings.TrimSpace(opened.Thread.ID)
	if newThreadID == "" || len(newThreadID) > maxNativeInputIDBytes {
		return domain.NativeForkResult{}, errors.New("codex thread/fork returned an invalid thread id")
	}

	if !req.IsTip && req.DropTurnsFromEnd > 0 {
		rbRes := tr.Call(initCtx, "thread/rollback", threadRollbackParams{
			ThreadID: newThreadID,
			NumTurns: req.DropTurnsFromEnd,
		}, nil)
		if rbRes.Err != nil {
			return domain.NativeForkResult{}, fmt.Errorf("codex thread/rollback on forked thread: %w", rbRes.Err)
		}
	}

	return domain.NativeForkResult{NativeSessionID: newThreadID}, nil
}
