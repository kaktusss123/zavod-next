package peer

import (
	"context"
	"fmt"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type nodeQuotasReq struct {
	Force bool `json:"force,omitempty"`
}

// GetNodeQuotas fetches subscription quotas from a capable online peer node.
func (h *Hub) GetNodeQuotas(ctx context.Context, nodeID string, force bool) (domain.NodeQuotas, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.NodeQuotas{}, domain.ErrNodeOffline
	}
	if !pc.nodeInfoSnapshot().SupportsQuotas {
		return domain.NodeQuotas{}, fmt.Errorf("%w: peer %q does not support quotas", domain.ErrUnsupportedCapability, nodeID)
	}
	var resp domain.NodeQuotas
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetNodeQuotas, nodeQuotasReq{Force: force}, nil, &resp); err != nil {
		return domain.NodeQuotas{}, err
	}
	return normalizePeerNodeQuotas(resp), nil
}

func normalizePeerNodeQuotas(q domain.NodeQuotas) domain.NodeQuotas {
	if q.Harnesses == nil {
		q.Harnesses = []domain.HarnessQuota{}
	}
	for i := range q.Harnesses {
		if q.Harnesses[i].Pools == nil {
			q.Harnesses[i].Pools = []domain.QuotaPool{}
		}
		for j := range q.Harnesses[i].Pools {
			if q.Harnesses[i].Pools[j].Windows == nil {
				q.Harnesses[i].Pools[j].Windows = []domain.QuotaWindow{}
			}
		}
	}
	return q
}
