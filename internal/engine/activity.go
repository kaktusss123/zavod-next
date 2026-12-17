package engine

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

// NodeActivity reports local work that a restart would interrupt.
func (e *Engine) NodeActivity(ctx context.Context) (domain.NodeActivity, error) {
	if e.isAdmissionClosed() {
		return domain.NodeActivity{}, fmt.Errorf("engine is shutting down")
	}
	meta, err := e.nodeMeta(ctx)
	if err != nil {
		return domain.NodeActivity{}, err
	}

	active, err := e.store.CountActiveSessions(ctx)
	if err != nil {
		return domain.NodeActivity{}, err
	}
	return domain.NodeActivity{
		NodeID:         meta.NodeID,
		Name:           e.nodeName(meta),
		ActiveSessions: active,
	}, nil
}

func (e *Engine) nodeName(meta domain.NodeMeta) string {
	if e.cfg.NodeName == "" {
		return meta.NodeID
	}
	return e.cfg.NodeName
}
