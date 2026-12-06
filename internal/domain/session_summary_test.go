package domain_test

import (
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func TestEvaluateArchivePolicyPrecedenceAndConfirmation(t *testing.T) {
	cases := []struct {
		name      string
		in        domain.ArchivePolicyInput
		wantBlock domain.ArchiveBlockReason
		wantWarn  bool
	}{
		{
			name: "clean idle session",
			in: domain.ArchivePolicyInput{
				Revision: 7,
				Status:   domain.SessionStatusIdle,
			},
			wantBlock: "",
			wantWarn:  false,
		},
		{
			name: "dialog has highest priority over delivery running and queue",
			in: domain.ArchivePolicyInput{
				Revision:         10,
				Status:           domain.SessionStatusRunning,
				HasLiveDialog:    true,
				HasDispatching:   true,
				HasQueuedMessage: true,
			},
			wantBlock: domain.ArchiveBlockReasonDialog,
			wantWarn:  false,
		},
		{
			name: "delivery beats running and queue",
			in: domain.ArchivePolicyInput{
				Revision:         11,
				Status:           domain.SessionStatusWaitingInput,
				HasDispatching:   true,
				HasQueuedMessage: true,
			},
			wantBlock: domain.ArchiveBlockReasonDelivery,
			wantWarn:  false,
		},
		{
			name: "running beats queue",
			in: domain.ArchivePolicyInput{
				Revision:         12,
				Status:           domain.SessionStatusStopping,
				HasQueuedMessage: true,
			},
			wantBlock: domain.ArchiveBlockReasonRunning,
			wantWarn:  false,
		},
		{
			name: "runnable queued blocks when queue is not paused",
			in: domain.ArchivePolicyInput{
				Revision:         13,
				Status:           domain.SessionStatusIdle,
				HasQueuedMessage: true,
			},
			wantBlock: domain.ArchiveBlockReasonQueue,
			wantWarn:  false,
		},
		{
			name: "queued message does not block when paused but requires confirmation",
			in: domain.ArchivePolicyInput{
				Revision:         14,
				Status:           domain.SessionStatusIdle,
				QueuePaused:      true,
				HasQueuedMessage: true,
			},
			wantBlock: "",
			wantWarn:  true,
		},
		{
			name: "historical uncertain does not block and requires confirmation",
			in: domain.ArchivePolicyInput{
				Revision:     15,
				Status:       domain.SessionStatusIdle,
				HasUncertain: true,
			},
			wantBlock: "",
			wantWarn:  true,
		},
		{
			name: "non-runnable queue item does not block and requires confirmation",
			in: domain.ArchivePolicyInput{
				Revision:            16,
				Status:              domain.SessionStatusError,
				HasNonRunnableQueue: true,
			},
			wantBlock: "",
			wantWarn:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := domain.EvaluateArchivePolicy(tc.in)
			if got.Revision != tc.in.Revision {
				t.Fatalf("revision = %d, want %d", got.Revision, tc.in.Revision)
			}
			if got.BlockedBy != tc.wantBlock {
				t.Fatalf("blockedBy = %q, want %q", got.BlockedBy, tc.wantBlock)
			}
			if got.RequiresConfirmation != tc.wantWarn {
				t.Fatalf("requiresConfirmation = %v, want %v", got.RequiresConfirmation, tc.wantWarn)
			}
		})
	}
}
