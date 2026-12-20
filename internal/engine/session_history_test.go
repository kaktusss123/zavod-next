package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type historyReaderStub struct {
	domain.Store
	read func(context.Context, func(domain.SessionHistoryPage) error) error
}

func (s historyReaderStub) ReadSessionHistory(ctx context.Context, _, _ string, _ int64, _ domain.SessionHistoryOpts, send func(domain.SessionHistoryPage) error) error {
	return s.read(ctx, send)
}

func TestSessionHistoryReadsAheadAndStopsOnSendFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	nextReady := make(chan struct{})
	stopped := make(chan struct{})
	store := historyReaderStub{read: func(ctx context.Context, yield func(domain.SessionHistoryPage) error) error {
		defer close(stopped)
		if err := yield(domain.SessionHistoryPage{Session: &domain.Session{ID: "s"}, Seq: 2}); err != nil {
			return err
		}
		close(nextReady)
		if err := yield(domain.SessionHistoryPage{Events: []domain.StreamEvent{{Seq: 1}}}); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	e, err := New(Config{Store: store})
	if err != nil {
		t.Fatal(err)
	}
	sendErr := errors.New("browser disconnected")
	sent := 0
	_, err = e.StreamSessionHistory(ctx, "s", "", 0, domain.SessionHistoryOpts{}, func(ctx context.Context, page domain.SessionHistoryPage) error {
		sent++
		select {
		case <-nextReady:
			return sendErr
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if !errors.Is(err, sendErr) || sent != 1 {
		t.Fatalf("sent %d pages, error %v, want only header and send error", sent, err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("reader still running after subscription failed")
	}
}
