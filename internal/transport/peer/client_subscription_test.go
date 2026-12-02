package peer

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type blockedSubscriptions struct {
	domain.EngineService
	shellStarted   chan context.Context
	sessionStarted chan context.Context
}

func (e blockedSubscriptions) SubscribeShell(ctx context.Context) (domain.ShellSubscription, error) {
	e.shellStarted <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func (e blockedSubscriptions) SubscribeSession(ctx context.Context, _, _ string, _ int64) (domain.SessionSubscription, error) {
	e.sessionStarted <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestNodeRegistersSubscriptionsBeforeHandlingStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		engine := blockedSubscriptions{
			shellStarted:   make(chan context.Context, 1),
			sessionStarted: make(chan context.Context, 1),
		}
		sess := &clientSession{
			client:      &Client{engine: engine},
			sessionSubs: make(map[string]*clientSubEntry),
		}
		var workers sync.WaitGroup

		sess.startShellSub(ctx, &workers)
		sess.startSessionSub(ctx, Envelope{ID: "sub", Payload: []byte(`{"sessionId":"s"}`)}, &workers)
		sess.stopShellSub()
		sess.stopSessionSub("sub")

		synctest.Wait()
		sess.subMu.Lock()
		hasShell, sessionCount := sess.shellSub != nil, len(sess.sessionSubs)
		sess.subMu.Unlock()
		if hasShell || sessionCount != 0 {
			t.Fatalf("stop left subscriptions registered: shell=%t session count=%d", hasShell, sessionCount)
		}
		if len(engine.shellStarted) != 0 && (<-engine.shellStarted).Err() == nil {
			t.Fatal("shell subscription was never canceled")
		}
		if len(engine.sessionStarted) != 0 && (<-engine.sessionStarted).Err() == nil {
			t.Fatal("session subscription was never canceled")
		}
		workers.Wait()
	})
}
