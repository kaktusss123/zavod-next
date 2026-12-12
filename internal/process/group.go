package process

import (
	"context"
	"time"
)

// GroupAlive reports whether a process group has any live members, excluding
// the optional supervisor PID. A group that contains only zombies is dead.
func GroupAlive(pgid, excludePID int) (bool, error) {
	if pgid <= 0 {
		return false, nil
	}
	return groupHasMoreThan(pgid, excludePID, 0)
}

// HasDescendants checks for live members beyond the watchdog and its CLI.
// On an inspection error automatic cleanup must wait for the next check.
func HasDescendants(pgid int) bool {
	if pgid <= 0 {
		return true
	}
	busy, err := groupHasMoreThan(pgid, pgid, 1)
	return err != nil || busy
}

func WaitGroupExit(ctx context.Context, pgid int) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		live, err := GroupAlive(pgid, 0)
		if err != nil || !live {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
