package transport

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	// DefaultMaxFrameBytes is the 4 MiB NDJSON frame limit for incoming stdout reads.
	DefaultMaxFrameBytes = 4 * 1024 * 1024
	// DefaultMaxWriteFrameBytes is the 68 MiB NDJSON frame limit for outgoing stdin writes
	// (64 MiB base64 for 48 MiB of raw images plus 4 MiB headroom for JSON-RPC framing, text, and handoff briefs).
	DefaultMaxWriteFrameBytes = 68 * 1024 * 1024
)

// RPCError represents a JSON-RPC 2.0 error object returned by a server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

// IncomingRequest is a server-initiated JSON-RPC request received on stdout.
type IncomingRequest struct {
	RawID  json.RawMessage
	IDKey  string
	Method string
	Params json.RawMessage
}

type outgoingRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type outgoingNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type outgoingResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// rawEnvelope matches JSON-RPC requests, responses, and notifications,
// tolerating servers (such as codex app-server) that omit the "jsonrpc" field.
type rawEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

func (env rawEnvelope) response() (rpcResponse, error) {
	hasResult, hasError := len(env.Result) != 0, len(env.Error) != 0
	if hasResult == hasError {
		return rpcResponse{}, errors.New("JSON-RPC response must contain exactly one of result or error")
	}
	if hasResult {
		return rpcResponse{result: env.Result}, nil
	}
	var rpcErr struct {
		Code    *int            `json:"code"`
		Message *string         `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(env.Error, &rpcErr); err != nil || rpcErr.Code == nil || rpcErr.Message == nil {
		return rpcResponse{}, errors.New("JSON-RPC error must contain an integer code and a string message")
	}
	return rpcResponse{rpcErr: &RPCError{Code: *rpcErr.Code, Message: *rpcErr.Message, Data: rpcErr.Data}}, nil
}

// NormalizeIDKey converts a JSON-RPC id (number or string) to a canonical string key.
func NormalizeIDKey(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return "string:" + s, true
		}
	}
	if n, err := strconv.ParseInt(string(trimmed), 10, 64); err == nil {
		return strconv.FormatInt(n, 10), true
	}
	return "", false
}

// ReadNDJSONFrame reads a single newline-delimited frame bounded by maxBytes.
// If a line exceeds maxBytes, ReadNDJSONFrame drains the rest of the line without
// allocating beyond maxBytes and returns domain.ErrPayloadTooLarge.
func ReadNDJSONFrame(r *bufio.Reader, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxFrameBytes
	}

	var buf []byte
	exceeded := false

	for {
		chunk, err := r.ReadSlice('\n')
		if !exceeded {
			if len(buf)+len(chunk) > maxBytes {
				exceeded = true
				buf = nil // release buffer immediately to avoid retaining large memory
			} else if len(chunk) > 0 {
				buf = append(buf, chunk...)
			}
		}

		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if exceeded {
					return nil, domain.ErrPayloadTooLarge
				}
				trimmed := bytes.TrimRight(buf, "\r\n")
				if len(trimmed) == 0 {
					return nil, io.EOF
				}
				return trimmed, nil
			}
			return nil, err
		}

		if exceeded {
			return nil, domain.ErrPayloadTooLarge
		}
		return bytes.TrimRight(buf, "\r\n"), nil
	}
}

// CallResult reports the outcome of a JSON-RPC Call, preserving whether any
// bytes were written to stdin so drivers can accurately classify NotSent vs Uncertain.
type CallResult struct {
	Written  bool
	Result   json.RawMessage
	RPCError *RPCError
	Err      error
}

type rpcResponse struct {
	result       json.RawMessage
	rpcErr       *RPCError
	transportErr error
}

// JsonRpcStdioTransport adds JSON-RPC 2.0 dispatch and response correlation to Stdio.
type JsonRpcStdioTransport struct {
	*Stdio
	onNotification  func(method string, params json.RawMessage)
	onServerRequest func(req IncomingRequest)
	pendingMu       sync.Mutex
	pending         map[string]chan rpcResponse
	nextID          atomic.Int64
}

// Start spawns the JSON-RPC process with the common stdio supervisor.
func Start(ctx context.Context, cfg Config) (*JsonRpcStdioTransport, error) {
	t := &JsonRpcStdioTransport{
		onNotification:  cfg.OnNotification,
		onServerRequest: cfg.OnServerRequest,
		pending:         make(map[string]chan rpcResponse),
	}
	stdio, err := startStdio(ctx, cfg, func(line []byte) error {
		return t.dispatchFrame(line, cfg.CloseOnFrameError)
	}, t.failAllPending)
	if stdio == nil {
		return nil, err
	}
	t.Stdio = stdio
	return t, err
}

func (t *JsonRpcStdioTransport) dispatchFrame(line []byte, closeOnFrameError bool) error {
	var env rawEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return fmt.Errorf("decode json-rpc frame: %w", err)
	}

	idKey, hasID := NormalizeIDKey(env.ID)

	switch {
	case env.Method != "" && hasID:
		if t.onServerRequest != nil {
			rawID := append(json.RawMessage(nil), bytes.TrimSpace(env.ID)...)
			params := append(json.RawMessage(nil), env.Params...)
			t.onServerRequest(IncomingRequest{
				RawID:  rawID,
				IDKey:  idKey,
				Method: env.Method,
				Params: params,
			})
		}
	case env.Method != "":
		if t.onNotification != nil {
			params := append(json.RawMessage(nil), env.Params...)
			t.onNotification(env.Method, params)
		}
	case hasID:
		resp, err := env.response()
		if err != nil {
			if !closeOnFrameError {
				t.deliverResponse(idKey, rpcResponse{transportErr: err})
			}
			return err
		}
		t.deliverResponse(idKey, resp)
	default:
		return fmt.Errorf("unrecognized json-rpc frame")
	}
	return nil
}

func (t *JsonRpcStdioTransport) registerPending(idKey string, ch chan rpcResponse) bool {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	if t.closing.Load() || t.hasExited() {
		return false
	}
	t.pending[idKey] = ch
	return true
}

func (t *JsonRpcStdioTransport) removePending(idKey string) bool {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	_, ok := t.pending[idKey]
	if ok {
		delete(t.pending, idKey)
	}
	return ok
}

func (t *JsonRpcStdioTransport) deliverResponse(idKey string, resp rpcResponse) {
	t.pendingMu.Lock()
	ch, ok := t.pending[idKey]
	if ok {
		delete(t.pending, idKey)
		// Channel has capacity 1 and each pending entry is deleted on first delivery.
		ch <- resp
	}
	t.pendingMu.Unlock()
}

func (t *JsonRpcStdioTransport) failAllPending(err error) {
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	for idKey, ch := range t.pending {
		ch <- rpcResponse{transportErr: err}
		delete(t.pending, idKey)
	}
}

// RequestFrameSize measures the encoding used by Call, reserving room for
// the longest JSON-RPC request identifier and its terminating newline.
func RequestFrameSize(method string, params any) (int, error) {
	raw, err := marshalRequest(-1<<63, method, params)
	if err != nil {
		return 0, err
	}
	return len(raw) + 1, nil
}

func marshalRequest(id int64, method string, params any) ([]byte, error) {
	return json.Marshal(outgoingRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
}

// Call sends a JSON-RPC 2.0 request and waits for the correlated response.
func (t *JsonRpcStdioTransport) Call(ctx context.Context, method string, params any, beforeWrite func() error) CallResult {
	return t.CallGuarded(ctx, method, params, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

// CallGuarded sends a JSON-RPC request with write authorization checked for each syscall.
func (t *JsonRpcStdioTransport) CallGuarded(ctx context.Context, method string, params any, guard domain.DeliveryGuard) CallResult {
	pending, written, err := t.CallAsyncGuarded(ctx, method, params, guard)
	if err != nil {
		return CallResult{Written: written, Err: err}
	}
	return pending.Wait(ctx)
}

func (resp rpcResponse) callResult() CallResult {
	if resp.transportErr != nil {
		return CallResult{Written: true, Err: resp.transportErr}
	}
	if resp.rpcErr != nil {
		return CallResult{Written: true, RPCError: resp.rpcErr, Err: resp.rpcErr}
	}
	return CallResult{Written: true, Result: resp.result}
}

// PendingCall is a fully written JSON-RPC request awaiting its response.
// Wait or WaitOrObserve must be called once to collect the response or release its pending slot.
type PendingCall struct {
	transport *JsonRpcStdioTransport
	idKey     string
	response  <-chan rpcResponse
}

// Cancel abandons this RPC without affecting other users of the transport.
// If an answer already won the race, the waiter still receives it.
func (p *PendingCall) Cancel() {
	p.transport.deliverResponse(p.idKey, rpcResponse{transportErr: ErrTransportClosed})
}

// CallAsyncGuarded writes the complete request under guard. The write context
// applies only to stdin; callers choose the response lifetime when calling Wait.
// On error, written indicates whether any bytes reached stdin, as in CallGuarded.
func (t *JsonRpcStdioTransport) CallAsyncGuarded(ctx context.Context, method string, params any, guard domain.DeliveryGuard) (*PendingCall, bool, error) {
	id := t.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)
	raw, err := marshalRequest(id, method, params)
	if err != nil {
		return nil, false, fmt.Errorf("marshal request %s: %w", method, err)
	}
	if len(raw)+1 > t.writeFrameLimit() {
		return nil, false, domain.ErrPayloadTooLarge
	}

	respCh := make(chan rpcResponse, 1)
	if !t.registerPending(idKey, respCh) {
		return nil, false, t.closedOrExitErr()
	}

	written, err := t.WriteFrameGuarded(ctx, raw, guard)
	if err != nil {
		t.removePending(idKey)
		return nil, written, err
	}
	return &PendingCall{transport: t, idKey: idKey, response: respCh}, true, nil
}

// Wait receives the correlated response or abandons it when ctx is cancelled.
func (p *PendingCall) Wait(ctx context.Context) CallResult {
	select {
	case resp := <-p.response:
		return resp.callResult()
	case <-ctx.Done():
		if !p.transport.removePending(p.idKey) {
			return (<-p.response).callResult()
		}
		return CallResult{Written: true, Err: ctx.Err()}
	}
}

// WaitOrObserve receives the correlated response until ctx is done.
// If ctx ends before a response arrives and onLate is non-nil with a positive
// lateTimeout, WaitOrObserve hands the single pending observation to one background
// goroutine that waits while afterDone is open (when non-nil) and then for up to
// lateTimeout (or transport exit), returns ctx.Err(), and reports observing=true.
// On the normal path no goroutine is started and observing is false.
func (p *PendingCall) WaitOrObserve(
	ctx context.Context,
	afterDone <-chan struct{},
	lateTimeout time.Duration,
	onLate func(CallResult),
) (CallResult, bool) {
	if onLate == nil || lateTimeout <= 0 {
		return p.Wait(ctx), false
	}
	select {
	case resp := <-p.response:
		return resp.callResult(), false
	case <-ctx.Done():
	}
	select {
	case resp := <-p.response:
		return resp.callResult(), false
	default:
	}
	go p.observeLate(afterDone, lateTimeout, onLate)
	return CallResult{Written: true, Err: ctx.Err()}, true
}

func (p *PendingCall) observeLate(afterDone <-chan struct{}, timeout time.Duration, onLate func(CallResult)) {
	if afterDone != nil {
		select {
		case resp := <-p.response:
			onLate(resp.callResult())
			return
		case <-afterDone:
		}
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case resp := <-p.response:
		onLate(resp.callResult())
		return
	case <-timer.C:
	}

	if p.transport.removePending(p.idKey) {
		onLate(CallResult{Written: true, Err: context.DeadlineExceeded})
		return
	}
	// Another path removed the slot under pendingMu and buffered the response.
	resp := <-p.response
	onLate(resp.callResult())
}

// Notify sends a JSON-RPC 2.0 notification without expecting a response.
func (t *JsonRpcStdioTransport) Notify(ctx context.Context, method string, params any, beforeWrite func() error) (bool, error) {
	raw, err := json.Marshal(outgoingNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return false, fmt.Errorf("marshal notification %s: %w", method, err)
	}
	return t.WriteFrame(ctx, raw, beforeWrite)
}

// Respond sends a JSON-RPC 2.0 response to a server-initiated request.
func (t *JsonRpcStdioTransport) Respond(ctx context.Context, rawID json.RawMessage, result any, beforeWrite func() error) (bool, error) {
	return t.RespondGuarded(ctx, rawID, result, domain.DeliveryGuard{BeforeWrite: beforeWrite})
}

// RespondGuarded sends a JSON-RPC response with write authorization checked for each syscall.
func (t *JsonRpcStdioTransport) RespondGuarded(ctx context.Context, rawID json.RawMessage, result any, guard domain.DeliveryGuard) (bool, error) {
	raw, err := json.Marshal(outgoingResponse{
		JSONRPC: "2.0",
		ID:      rawID,
		Result:  result,
	})
	if err != nil {
		return false, fmt.Errorf("marshal response: %w", err)
	}
	return t.WriteFrameGuarded(ctx, raw, guard)
}

// RespondError sends a JSON-RPC 2.0 error response to a server-initiated request.
func (t *JsonRpcStdioTransport) RespondError(
	ctx context.Context,
	rawID json.RawMessage,
	code int,
	message string,
	beforeWrite func() error,
) (bool, error) {
	raw, err := json.Marshal(outgoingResponse{
		JSONRPC: "2.0",
		ID:      rawID,
		Error: &RPCError{
			Code:    code,
			Message: message,
		},
	})
	if err != nil {
		return false, fmt.Errorf("marshal error response: %w", err)
	}
	return t.WriteFrame(ctx, raw, beforeWrite)
}
