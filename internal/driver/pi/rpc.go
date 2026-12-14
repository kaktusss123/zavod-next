package pi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

// rpcTurn tracks per-turn lifecycle facts shared between Session and rpcClient.
// started is owned exclusively by Session.mu; ended is owned exclusively by rpcClient.mu.
type rpcTurn struct {
	started bool
	ended   bool
	endedCh chan struct{}
}

func newRPCTurn() *rpcTurn {
	return &rpcTurn{endedCh: make(chan struct{})}
}

type replyObserver struct {
	turn             *rpcTurn
	releaseOnTurnEnd bool
	fn               func(rpcReply, bool)
}

type rpcCall struct {
	reply   chan rpcReply
	onReply func(rpcReply, bool)
	turn    *rpcTurn
	timer   *time.Timer
}

type rpcClient struct {
	stdio       *transport.Stdio
	seq         atomic.Uint64
	onEvent     func(string, json.RawMessage) error
	lateTimeout time.Duration

	mu     sync.Mutex
	closed bool
	calls  map[string]*rpcCall
}

type rpcReply struct {
	Command string          `json:"command"`
	Success *bool           `json:"success"`
	Data    json.RawMessage `json:"data"`
	Error   string          `json:"error"`
}

type commandError struct {
	command string
	message string
}

func (e *commandError) Error() string {
	return fmt.Sprintf("pi %s rejected the command: %s", e.command, e.message)
}

func startRPC(ctx context.Context, cfg transport.Config, onEvent func(string, json.RawMessage) error) (*rpcClient, error) {
	c := &rpcClient{
		calls:       make(map[string]*rpcCall),
		onEvent:     onEvent,
		lateTimeout: defaultLateResponseTimeout,
	}
	tr, err := transport.StartStdio(ctx, cfg, c.receive)
	if tr == nil {
		return nil, err
	}
	c.stdio = tr
	return c, err
}

func encodeFrame(id, kind string, params map[string]any) ([]byte, error) {
	frame := make(map[string]any, len(params)+2)
	maps.Copy(frame, params)
	frame["id"] = id
	frame["type"] = kind
	return json.Marshal(frame)
}

func (c *rpcClient) receive(frame []byte) error {
	var header struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(frame, &header); err != nil {
		return fmt.Errorf("decode pi frame: %w", err)
	}
	if header.Type == "" {
		return errors.New("pi frame has no type")
	}
	if header.Type != "response" {
		if c.onEvent != nil {
			return c.onEvent(header.Type, frame)
		}
		return nil
	}
	if header.ID == "" {
		return errors.New("pi response has no ID")
	}
	var reply rpcReply
	if err := json.Unmarshal(frame, &reply); err != nil {
		return fmt.Errorf("decode pi response: %w", err)
	}
	c.mu.Lock()
	call := c.deleteCallLocked(header.ID)
	detached := true
	if call != nil && call.reply != nil {
		call.reply <- reply
		call.reply = nil
		detached = false
	}
	c.mu.Unlock()
	if call != nil && call.onReply != nil {
		call.onReply(reply, detached)
	}
	return nil
}

type rpcCallResult struct {
	data         json.RawMessage
	written      bool
	partialWrite bool
	err          error
}

// call separates the stdin write lifetime from the reply lifetime so abort can
// revoke a parked writer without waiting for any pending prompt response.
func (c *rpcClient) call(ctx, writeCtx context.Context, command string, params map[string]any, guard domain.DeliveryGuard, obs *replyObserver) rpcCallResult {
	id := strconv.FormatUint(c.seq.Add(1), 10)
	frame, err := encodeFrame(id, command, params)
	if err != nil {
		return rpcCallResult{err: err}
	}
	reply := make(chan rpcReply, 1)
	entry := &rpcCall{reply: reply}
	if obs != nil && obs.fn != nil {
		// Observe replies independently of the caller's wait lifetime so late
		// acknowledgements and handled extensions are still recorded.
		entry.turn = obs.turn
		entry.onReply = obs.fn
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return rpcCallResult{err: transport.ErrTransportClosed}
	}
	c.calls[id] = entry
	c.mu.Unlock()
	written, err := c.stdio.WriteFrameGuarded(writeCtx, frame, guard)
	if err != nil {
		c.mu.Lock()
		c.detachWaiterLocked(id, !written)
		c.mu.Unlock()
		return rpcCallResult{written: written, partialWrite: written, err: err}
	}
	var turnEnded <-chan struct{}
	if obs != nil && obs.releaseOnTurnEnd && obs.turn != nil {
		turnEnded = obs.turn.endedCh
	}
	response, err := c.waitReply(ctx, id, reply, turnEnded)
	if err != nil {
		return rpcCallResult{written: true, err: err}
	}
	if response.Command != command || response.Success == nil {
		return rpcCallResult{
			written: true,
			err:     fmt.Errorf("invalid pi %s response: command or success did not match", command),
		}
	}
	if !*response.Success {
		return rpcCallResult{
			written: true,
			err:     &commandError{command: command, message: response.Error},
		}
	}
	return rpcCallResult{data: response.Data, written: true}
}

func (c *rpcClient) waitReply(ctx context.Context, id string, replies <-chan rpcReply, turnEnded <-chan struct{}) (rpcReply, error) {
	var err error
	select {
	case reply := <-replies:
		return reply, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.stdio.Done():
		err = transport.ErrTransportClosed
	case <-turnEnded:
		err = errTurnSettled
	}
	// Consume a delivered reply or detach the waiter under the delivery lock.
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case reply := <-replies:
		return reply, nil
	default:
		c.detachWaiterLocked(id, errors.Is(err, transport.ErrTransportClosed))
		return rpcReply{}, err
	}
}

func (c *rpcClient) detachWaiterLocked(id string, dropObserver bool) {
	call := c.calls[id]
	if call == nil {
		return
	}
	call.reply = nil
	if dropObserver || c.closed || call.onReply == nil {
		c.deleteCallLocked(id)
		return
	}
	c.armExpiryLocked(id, call)
}

func (c *rpcClient) deleteCallLocked(id string) *rpcCall {
	call := c.calls[id]
	if call == nil {
		return nil
	}
	if call.timer != nil {
		call.timer.Stop()
		call.timer = nil
	}
	delete(c.calls, id)
	return call
}

func (c *rpcClient) onTurnEnded(turn *rpcTurn) {
	if turn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !turn.ended {
		turn.ended = true
		if turn.endedCh != nil {
			close(turn.endedCh)
		}
	}
	if c.closed {
		return
	}
	for id, call := range c.calls {
		if call.turn == turn {
			c.armExpiryLocked(id, call)
		}
	}
}

func (c *rpcClient) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for id := range c.calls {
		c.deleteCallLocked(id)
	}
}

func (c *rpcClient) armExpiryLocked(id string, call *rpcCall) {
	if call == nil || call.reply != nil || call.timer != nil || call.turn == nil || !call.turn.ended {
		return
	}
	call.timer = time.AfterFunc(c.lateTimeout, func() {
		c.mu.Lock()
		if c.calls[id] == call {
			c.deleteCallLocked(id)
		}
		c.mu.Unlock()
	})
}

func (c *rpcClient) request(ctx context.Context, command string, params map[string]any, dst any) error {
	res := c.call(ctx, ctx, command, params, domain.DeliveryGuard{}, nil)
	if res.err != nil {
		return res.err
	}
	if dst != nil {
		if err := json.Unmarshal(res.data, dst); err != nil {
			return fmt.Errorf("decode pi %s data: %w", command, err)
		}
	}
	return nil
}
