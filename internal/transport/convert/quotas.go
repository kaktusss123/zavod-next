package convert

import (
	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func int32PosPtr(v int) *int32 {
	if v <= 0 {
		return nil
	}
	out := int32(v)
	return &out
}

// NodeQuotasToAPI maps a domain.NodeQuotas snapshot to its OpenAPI schema representation.
func NodeQuotasToAPI(q domain.NodeQuotas) api.NodeQuotasResponse {
	harnesses := make([]api.HarnessQuota, 0, len(q.Harnesses))
	for _, h := range q.Harnesses {
		pools := make([]api.QuotaPool, 0, len(h.Pools))
		for _, p := range h.Pools {
			windows := make([]api.QuotaWindow, 0, len(p.Windows))
			for _, w := range p.Windows {
				windows = append(windows, api.QuotaWindow{
					Kind:             api.QuotaWindowKind(w.Kind),
					RemainingPercent: w.RemainingPercent,
					UsedPercent:      w.UsedPercent,
					DurationMinutes:  int32PosPtr(w.DurationMinutes),
					ResetAt:          w.ResetAt,
					Disabled:         boolPtr(w.Disabled),
				})
			}
			pools = append(pools, api.QuotaPool{
				Id:        p.ID,
				Name:      p.Name,
				IsPrimary: p.IsPrimary,
				Windows:   windows,
			})
		}
		harnesses = append(harnesses, api.HarnessQuota{
			Harness:   h.Harness,
			Status:    api.QuotaStatus(h.Status),
			PlanType:  strPtr(h.PlanType),
			AccountId: strPtr(h.AccountID),
			Pools:     pools,
			FetchedAt: h.FetchedAt,
			Error:     strPtr(h.Error),
		})
	}
	return api.NodeQuotasResponse{
		FetchedAt: q.FetchedAt,
		Harnesses: harnesses,
	}
}
