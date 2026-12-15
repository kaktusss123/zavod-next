package domain

import (
	"context"
	"time"
)

// QuotaStatus reports the collection outcome for a single quota-supporting harness.
type QuotaStatus string

const (
	QuotaStatusOK              QuotaStatus = "ok"
	QuotaStatusUnavailable     QuotaStatus = "unavailable"
	QuotaStatusUnauthenticated QuotaStatus = "unauthenticated"
	QuotaStatusError           QuotaStatus = "error"
)

// QuotaWindowKind classifies a subscription rate-limit window by its time horizon.
type QuotaWindowKind string

const (
	QuotaWindowKind5h     QuotaWindowKind = "5h"
	QuotaWindowKindWeekly QuotaWindowKind = "weekly"
	QuotaWindowKindOther  QuotaWindowKind = "other"
)

// QuotaWindow represents one rate-limit window inside a subscription quota pool.
type QuotaWindow struct {
	Kind             QuotaWindowKind `json:"kind"`
	RemainingPercent float64         `json:"remainingPercent"`
	UsedPercent      float64         `json:"usedPercent"`
	DurationMinutes  int             `json:"durationMinutes,omitempty"`
	ResetAt          *time.Time      `json:"resetAt,omitempty"`
	Disabled         bool            `json:"disabled,omitempty"`
}

// Clone returns an independent copy of the window.
func (w QuotaWindow) Clone() QuotaWindow {
	out := w
	if w.ResetAt != nil {
		t := *w.ResetAt
		out.ResetAt = &t
	}
	return out
}

// QuotaPool represents a named subscription pool (for example, Gemini Models or Codex).
type QuotaPool struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	IsPrimary bool          `json:"isPrimary"`
	Windows   []QuotaWindow `json:"windows"`
}

// Clone returns a deep copy of the pool.
func (p QuotaPool) Clone() QuotaPool {
	out := p
	out.Windows = make([]QuotaWindow, len(p.Windows))
	for i, w := range p.Windows {
		out.Windows[i] = w.Clone()
	}
	return out
}

// HarnessQuota holds the subscription quota snapshot for one harness on a node.
type HarnessQuota struct {
	Harness   string      `json:"harness"`
	Status    QuotaStatus `json:"status"`
	PlanType  string      `json:"planType,omitempty"`
	AccountID string      `json:"accountId,omitempty"`
	Pools     []QuotaPool `json:"pools"`
	FetchedAt time.Time   `json:"fetchedAt"`
	Error     string      `json:"error,omitempty"`
}

// Clone returns a deep copy of the harness quota snapshot.
func (h HarnessQuota) Clone() HarnessQuota {
	out := h
	out.Pools = make([]QuotaPool, len(h.Pools))
	for i, p := range h.Pools {
		out.Pools[i] = p.Clone()
	}
	return out
}

// NodeQuotas aggregates subscription quota snapshots across quota-supporting harnesses on a node.
type NodeQuotas struct {
	FetchedAt time.Time      `json:"fetchedAt"`
	Harnesses []HarnessQuota `json:"harnesses"`
}

// Clone returns a deep copy of the node quotas snapshot.
func (q NodeQuotas) Clone() NodeQuotas {
	out := q
	out.Harnesses = make([]HarnessQuota, len(q.Harnesses))
	for i, h := range q.Harnesses {
		out.Harnesses[i] = h.Clone()
	}
	return out
}

// QuotaProvider is optionally implemented by HarnessDrivers that expose subscription quotas.
type QuotaProvider interface {
	FetchQuota(ctx context.Context) (HarnessQuota, error)
}

// NodeQuotasService is optionally implemented by EngineService to serve cached or live node quotas.
type NodeQuotasService interface {
	GetNodeQuotas(ctx context.Context, force bool) (NodeQuotas, error)
}
