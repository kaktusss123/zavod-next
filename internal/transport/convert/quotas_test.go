package convert

import (
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

func TestNodeQuotasAndSupportsQuotasToAPI(t *testing.T) {
	nodeAPI := NodeInfoToAPI(domain.NodeInfo{NodeID: "n1", SupportsQuotas: true})
	if nodeAPI.SupportsQuotas == nil || !*nodeAPI.SupportsQuotas {
		t.Fatalf("NodeInfoToAPI supportsQuotas = %v, want true", nodeAPI.SupportsQuotas)
	}
	legacyAPI := NodeInfoToAPI(domain.NodeInfo{NodeID: "n2", SupportsQuotas: false})
	if legacyAPI.SupportsQuotas != nil {
		t.Fatalf("NodeInfoToAPI legacy supportsQuotas = %v, want nil", legacyAPI.SupportsQuotas)
	}

	now := time.Date(2026, 12, 15, 4, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	got := NodeQuotasToAPI(domain.NodeQuotas{
		FetchedAt: now,
		Harnesses: []domain.HarnessQuota{
			{
				Harness:   "agy",
				Status:    domain.QuotaStatusOK,
				PlanType:  "pro",
				AccountID: "acc_1",
				FetchedAt: now,
				Pools: []domain.QuotaPool{
					{
						ID:        "gemini",
						Name:      "Gemini Models",
						IsPrimary: true,
						Windows: []domain.QuotaWindow{
							{
								Kind:             domain.QuotaWindowKind5h,
								RemainingPercent: 72.5,
								UsedPercent:      27.5,
								DurationMinutes:  300,
								ResetAt:          &reset,
							},
						},
					},
					{
						ID:        "3p",
						Name:      "Claude and GPT models",
						IsPrimary: false,
						Windows: []domain.QuotaWindow{
							{
								Kind:             domain.QuotaWindowKind5h,
								RemainingPercent: 40,
								UsedPercent:      60,
								DurationMinutes:  300,
								Disabled:         true,
							},
						},
					},
				},
			},
		},
	})

	if !got.FetchedAt.Equal(now) || len(got.Harnesses) != 1 {
		t.Fatalf("got = %+v", got)
	}
	h := got.Harnesses[0]
	if h.Harness != "agy" || h.Status != api.QuotaStatusOk || h.PlanType == nil || *h.PlanType != "pro" || h.AccountId == nil || *h.AccountId != "acc_1" {
		t.Fatalf("harness = %+v", h)
	}
	if len(h.Pools) != 2 || !h.Pools[0].IsPrimary || h.Pools[1].IsPrimary {
		t.Fatalf("pools = %+v", h.Pools)
	}
	w0 := h.Pools[0].Windows[0]
	if w0.Kind != api.QuotaWindowKindN5h || w0.DurationMinutes == nil || *w0.DurationMinutes != 300 || w0.Disabled != nil || w0.ResetAt == nil || !w0.ResetAt.Equal(reset) {
		t.Fatalf("w0 = %+v", w0)
	}
	w1 := h.Pools[1].Windows[0]
	if w1.Disabled == nil || !*w1.Disabled || w1.ResetAt != nil {
		t.Fatalf("w1 = %+v", w1)
	}
}
