package transport

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	// DefaultMaxFrameBytes is the 4 MiB NDJSON frame limit for reads and writes.
	DefaultMaxFrameBytes = 4 * 1024 * 1024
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
