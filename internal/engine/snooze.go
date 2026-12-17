package engine

import (
	"context"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	// maxSnoozeWakeSleep caps the sleep interval when an active timed snooze is
	// scheduled further in the future so wall-clock jumps (e.g. laptop sleep/wake)
	// still expire overdue snoozes promptly without constant polling when idle.
	maxSnoozeWakeSleep  = time.Minute
	snoozeWakeOpTimeout = 10 * time.Second
)

type snoozeWakeStore interface {
	WakeExpiredSnoozes(ctx context.Context) ([]domain.StreamEvent, error)
	NextSnoozeExpiry(ctx context.Context) (*time.Time, error)
}

func (e *Engine) notifySnoozeSchedule() {
	if e.snoozeNotifyCh == nil {
		return
	}
	select {
	case e.snoozeNotifyCh <- struct{}{}:
	default:
	}
}

func (e *Engine) wakeExpiredSnoozesOnce(ctx context.Context) error {
	if e.snoozeWake == nil {
		return nil
	}
	e.commitPublishMu.Lock()
	defer e.commitPublishMu.Unlock()

	if e.isAdmissionClosed() {
		return nil
	}
	events, err := e.snoozeWake.WakeExpiredSnoozes(ctx)
	if err != nil {
		return err
	}
	for _, ev := range events {
		e.publishSessionAndShell(ev)
	}
	return nil
}

func (e *Engine) startSnoozeWakeLoop() {
	if e.snoozeWake == nil {
		return
	}
	e.stateMu.RLock()
	if e.shuttingDown {
		e.stateMu.RUnlock()
		return
	}
	e.wg.Add(1)
	e.stateMu.RUnlock()

	go func() {
		defer e.wg.Done()
		var timer *time.Timer
		stopTimer := func() {
			if timer == nil {
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		defer stopTimer()

		for {
			opCtx, cancel := context.WithTimeout(e.baseCtx, snoozeWakeOpTimeout)
			wakeErr := e.wakeExpiredSnoozesOnce(opCtx)
			next, err := e.snoozeWake.NextSnoozeExpiry(opCtx)
			cancel()

			if e.baseCtx.Err() != nil {
				return
			}
			if wakeErr != nil && e.cfg.Logger != nil {
				e.cfg.Logger.Warn("wake expired snoozes failed", "err", wakeErr)
			}
			if err != nil && e.cfg.Logger != nil {
				e.cfg.Logger.Warn("query next snooze expiry failed", "err", err)
			}

			var timerCh <-chan time.Time
			switch {
			case wakeErr != nil || err != nil:
				wait := maxSnoozeWakeSleep
				if timer == nil {
					timer = time.NewTimer(wait)
				} else {
					stopTimer()
					timer.Reset(wait)
				}
				timerCh = timer.C
			case next != nil:
				wait := time.Until(*next)
				switch {
				case wait <= 0:
					wait = 50 * time.Millisecond
				case wait > maxSnoozeWakeSleep:
					wait = maxSnoozeWakeSleep
				default:
					// Add a tiny buffer so SQLite's clock comparison is strictly >= deadline.
					wait += 25 * time.Millisecond
				}
				if timer == nil {
					timer = time.NewTimer(wait)
				} else {
					stopTimer()
					timer.Reset(wait)
				}
				timerCh = timer.C
			default:
				stopTimer()
				timerCh = nil
			}

			select {
			case <-e.baseCtx.Done():
				return
			case <-e.snoozeNotifyCh:
			case <-timerCh:
			}
		}
	}()
}
