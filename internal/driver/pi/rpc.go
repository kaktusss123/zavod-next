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

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type rpcClient struct {
	stdio   *transport.Stdio
	seq     atomic.Uint64
	onEvent func(string, json.RawMessage) error

	mu        sync.Mutex
	pending   map[string]chan rpcReply
	observers map[string]func(rpcReply, bool)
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
		pending:   make(map[string]chan rpcReply),
		observers: make(map[string]func(rpcReply, bool)),
		onEvent:   onEvent,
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
	pending := c.pending[header.ID]
	if pending != nil {
		pending <- reply
		delete(c.pending, header.ID)
	}
	onReply := c.observers[header.ID]
	delete(c.observers, header.ID)
	c.mu.Unlock()
	if onReply != nil {
		onReply(reply, pending == nil)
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
func (c *rpcClient) call(ctx, writeCtx context.Context, command string, params map[string]any, guard domain.DeliveryGuard, onReply func(rpcReply, bool)) rpcCallResult {
	id := strconv.FormatUint(c.seq.Add(1), 10)
	frame, err := encodeFrame(id, command, params)
	if err != nil {
		return rpcCallResult{err: err}
	}
	reply := make(chan rpcReply, 1)
	c.mu.Lock()
	c.pending[id] = reply
	if onReply != nil {
		// Observe replies independently of the caller's wait lifetime so late
		// acknowledgements and handled extensions are still recorded.
		c.observers[id] = onReply
	}
	c.mu.Unlock()
	written, err := c.stdio.WriteFrameGuarded(writeCtx, frame, guard)
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		if !written {
			delete(c.observers, id)
		}
		c.mu.Unlock()
		return rpcCallResult{written: written, partialWrite: written, err: err}
	}
	response, err := c.waitReply(ctx, id, reply)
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

func (c *rpcClient) waitReply(ctx context.Context, id string, replies <-chan rpcReply) (rpcReply, error) {
	var err error
	select {
	case reply := <-replies:
		return reply, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-c.stdio.Done():
		err = transport.ErrTransportClosed
	}
	// Consume a delivered reply or detach the waiter under the delivery lock.
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case reply := <-replies:
		return reply, nil
	default:
		delete(c.pending, id)
		return rpcReply{}, err
	}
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
