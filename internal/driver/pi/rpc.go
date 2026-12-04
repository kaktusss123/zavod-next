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

	mu              sync.Mutex
	pending         map[string]chan rpcReply
	promptReplyID   string
	onPromptHandled func()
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
		pending: make(map[string]chan rpcReply),
		onEvent: onEvent,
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
	delete(c.pending, header.ID)
	var onHandled func()
	if c.promptReplyID == header.ID {
		onHandled = c.onPromptHandled
		c.promptReplyID, c.onPromptHandled = "", nil
	}
	c.mu.Unlock()
	if pending != nil {
		pending <- reply
	}
	if onHandled != nil && reply.handledPrompt() {
		onHandled()
	}
	return nil
}

func (r rpcReply) handledPrompt() bool {
	if r.Command != "prompt" || r.Success == nil || !*r.Success {
		return false
	}
	var data struct {
		Disposition string `json:"disposition"`
	}
	return json.Unmarshal(r.Data, &data) == nil && data.Disposition == "handled"
}

// call separates the stdin write lifetime from the reply lifetime so abort can
// revoke a parked writer without waiting for any pending prompt response.
func (c *rpcClient) call(ctx, writeCtx context.Context, command string, params map[string]any, guard domain.DeliveryGuard, onHandled func()) (json.RawMessage, bool, error) {
	id := strconv.FormatUint(c.seq.Add(1), 10)
	frame, err := encodeFrame(id, command, params)
	if err != nil {
		return nil, false, err
	}
	reply := make(chan rpcReply, 1)
	c.mu.Lock()
	c.pending[id] = reply
	if onHandled != nil {
		// A local extension may finish after the caller stops waiting for its
		// response. Observe the active prompt separately from the waiter.
		c.promptReplyID, c.onPromptHandled = id, onHandled
	}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	written, err := c.stdio.WriteFrameGuarded(writeCtx, frame, guard)
	if err != nil {
		c.mu.Lock()
		if c.promptReplyID == id {
			c.promptReplyID, c.onPromptHandled = "", nil
		}
		c.mu.Unlock()
		return nil, written, err
	}
	response, err := waitReply(ctx, c.stdio.Done(), reply)
	if err != nil {
		return nil, true, err
	}
	if response.Command != command || response.Success == nil {
		return nil, true, fmt.Errorf("invalid pi %s response: command or success did not match", command)
	}
	if !*response.Success {
		return nil, true, &commandError{command: command, message: response.Error}
	}
	return response.Data, true, nil
}

func waitReply(ctx context.Context, done <-chan struct{}, replies <-chan rpcReply) (rpcReply, error) {
	var err error
	select {
	case reply := <-replies:
		return reply, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-done:
		err = transport.ErrTransportClosed
	}
	// A parsed reply remains authoritative if it raced cancellation or exit.
	select {
	case reply := <-replies:
		return reply, nil
	default:
		return rpcReply{}, err
	}
}

func (c *rpcClient) request(ctx context.Context, command string, params map[string]any, dst any) error {
	raw, _, err := c.call(ctx, ctx, command, params, domain.DeliveryGuard{}, nil)
	if err != nil {
		return err
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode pi %s data: %w", command, err)
		}
	}
	return nil
}
