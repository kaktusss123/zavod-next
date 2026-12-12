package ws

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type metaOnlyFastEngine struct {
	domain.EngineService
	metaCalls atomic.Int32
	infoCalls atomic.Int32
}

func (e *metaOnlyFastEngine) NodeMeta(context.Context) (domain.NodeMeta, error) {
	e.metaCalls.Add(1)
	return domain.NodeMeta{NodeID: "local-node-fast", NodeEpoch: "epoch-1"}, nil
}

func (e *metaOnlyFastEngine) NodeInfo(context.Context) (domain.NodeInfo, error) {
	e.infoCalls.Add(1)
	panic("ws.Handler.localNodeID must not call NodeInfo when NodeMeta is available")
}

func TestHandlerLocalNodeIDUsesNodeMetaAndCachesResult(t *testing.T) {
	eng := &metaOnlyFastEngine{}
	h := NewHandler(Config{Engine: eng})

	for i := range 5 {
		got := h.localNodeID(context.Background())
		if got != "local-node-fast" {
			t.Fatalf("call %d: localNodeID = %q, want %q", i, got, "local-node-fast")
		}
	}
	if calls := eng.infoCalls.Load(); calls != 0 {
		t.Fatalf("NodeInfo called %d times, want 0", calls)
	}
	if calls := eng.metaCalls.Load(); calls != 1 {
		t.Fatalf("NodeMeta called %d times, want 1 (cached)", calls)
	}
}
