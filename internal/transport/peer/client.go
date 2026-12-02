package peer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	defaultClientBaseBackoff = 200 * time.Millisecond
	defaultClientMaxBackoff  = 15 * time.Second
	defaultClientDialTimeout = 10 * time.Second
)

// ClientConfig configures the outbound peer tunnel client running on a remote node.
type ClientConfig struct {
	HubURL       string // e.g. "https://home-vm:8443" or "ws://127.0.0.1:8080/api/peer/connect"
	Credential   string
	Engine       domain.EngineService
	HTTPClient   *http.Client
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	DialTimeout  time.Duration
	WriteTimeout time.Duration
	Logger       *slog.Logger
}

// Client maintains an outbound WebSocket tunnel to the Hub with exponential backoff
// and serves incoming RPC commands and shell/session subscriptions against the local EngineService.
type Client struct {
	wsURL        string
	credential   string
	engine       domain.EngineService
	httpClient   *http.Client
	baseBackoff  time.Duration
	maxBackoff   time.Duration
	dialTimeout  time.Duration
	writeTimeout time.Duration
	logger       *slog.Logger

	mu          sync.Mutex
	activeConn  *websocket.Conn
	connected   bool
	connectCh   chan struct{}
	lastDialErr error
}

// NewClient constructs a PeerClient.
func NewClient(cfg ClientConfig) (*Client, error) {
	if cfg.Engine == nil {
		return nil, fmt.Errorf("%w: engine is required", domain.ErrBadRequest)
	}
	wsURL, err := resolvePeerConnectURL(cfg.HubURL)
	if err != nil {
		return nil, err
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultClientBaseBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultClientMaxBackoff
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultClientDialTimeout
	}
	writeTimeout := cfg.WriteTimeout
	if writeTimeout <= 0 {
		writeTimeout = defaultPeerWriteTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		wsURL:        wsURL,
		credential:   strings.TrimSpace(cfg.Credential),
		engine:       cfg.Engine,
		httpClient:   cfg.HTTPClient,
		baseBackoff:  baseBackoff,
		maxBackoff:   maxBackoff,
		dialTimeout:  dialTimeout,
		writeTimeout: writeTimeout,
		logger:       logger,
		connectCh:    make(chan struct{}),
	}, nil
}

// DialOnce attempts a single connection handshake to the Hub and returns any dial/auth error
// (including HTTP 401 when revoked) before entering the serve loop.
func (c *Client) DialOnce(ctx context.Context) (*websocket.Conn, *http.Response, error) {
	dialCtx, cancel := context.WithTimeout(ctx, c.dialTimeout)
	defer cancel()

	headers := http.Header{}
	if c.credential != "" {
		headers.Set("Authorization", "Bearer "+c.credential)
	}
	conn, resp, err := websocket.Dial(dialCtx, c.wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
		HTTPHeader: headers,
	})
	if err != nil {
		return nil, resp, err
	}
	conn.SetReadLimit(defaultTunnelReadLimit)
	return conn, resp, nil
}

// Run maintains the outbound tunnel with exponential backoff until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	backoff := c.baseBackoff
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		start := time.Now()
		err := c.connectAndServe(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}

		c.mu.Lock()
		c.lastDialErr = err
		c.mu.Unlock()

		if time.Since(start) > 2*c.baseBackoff {
			backoff = c.baseBackoff
		}

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		backoff *= 2
		if backoff > c.maxBackoff {
			backoff = c.maxBackoff
		}
	}
}

// WaitConnected waits until the client completes a hello handshake with the Hub or ctx expires.
func (c *Client) WaitConnected(ctx context.Context) error {
	c.mu.Lock()
	if c.connected {
		c.mu.Unlock()
		return nil
	}
	ch := c.connectCh
	c.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DropConnection forcefully closes the currently active WebSocket connection (useful in tests).
func (c *Client) DropConnection() {
	c.mu.Lock()
	conn := c.activeConn
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusGoingAway, "connection dropped")
	}
}

func (c *Client) setConnected(conn *websocket.Conn, up bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if up {
		c.activeConn = conn
		if !c.connected {
			c.connected = true
			close(c.connectCh)
		}
	} else {
		if c.activeConn == conn {
			c.activeConn = nil
		}
		if c.connected {
			c.connected = false
			c.connectCh = make(chan struct{})
		}
	}
}

func (c *Client) connectAndServe(ctx context.Context) error {
	conn, _, err := c.DialOnce(ctx)
	if err != nil {
		return err
	}
	defer func() {
		c.setConnected(conn, false)
		_ = conn.Close(websocket.StatusNormalClosure, "client closing")
	}()

	connCtx, connCancel := context.WithCancel(ctx)
	defer connCancel()

	sess := &clientSession{
		ctx:         connCtx,
		client:      c,
		conn:        conn,
		sessionSubs: make(map[string]*clientSubEntry),
	}

	info, err := c.engine.NodeInfo(ctx)
	if err != nil {
		return fmt.Errorf("local node info: %w", err)
	}
	_, historyPages := c.engine.(domain.SessionHistorySource)
	helloBytes, err := marshalPayload(helloPayload{NodeInfo: info, BinaryFrames: true, HistoryPages: historyPages})
	if err != nil {
		return err
	}
	if err := sess.writeEnvelope(ctx, Envelope{Type: FrameHello, Payload: helloBytes}); err != nil {
		return err
	}

	ackCtx, cancelAck := context.WithTimeout(ctx, defaultHelloTimeout)
	_, rawAck, err := conn.Read(ackCtx)
	cancelAck()
	if err != nil {
		return err
	}
	var ack Envelope
	if err := json.Unmarshal(rawAck, &ack); err != nil || ack.Type != FrameHelloAck {
		return fmt.Errorf("expected hello.ack, got %q", ack.Type)
	}

	var ackInfo helloAckPayload
	if len(ack.Payload) > 0 {
		if err := json.Unmarshal(ack.Payload, &ackInfo); err != nil {
			return fmt.Errorf("decode hello.ack: %w", err)
		}
	}
	sess.binaryFrames = ackInfo.BinaryFrames
	sess.historyPages = ackInfo.HistoryPages && ackInfo.BinaryFrames && historyPages

	c.setConnected(conn, true)

	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() {
		connCancel()
		sess.stopAllSubs()
		_ = conn.CloseNow()
	}()

	for {
		messageType, raw, err := conn.Read(connCtx)
		if err != nil {
			return err
		}
		var env Envelope
		var uploadData []byte
		if messageType == websocket.MessageBinary {
			if !sess.binaryFrames {
				continue
			}
			header, data, err := decodeBinaryFrame(raw)
			if err != nil || header.Type != FrameRPCRequest || header.Method != MethodSaveUpload || header.Total != 0 || header.Offset != 0 {
				continue
			}
			env, uploadData = header.Envelope, data
		} else if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}

		switch env.Type {
		case FrameRPCRequest:
			wg.Add(1)
			go func(req Envelope, data []byte) {
				defer wg.Done()
				sess.handleRPC(connCtx, req, data)
			}(env, uploadData)

		case FrameSubShellStart:
			sess.startShellSub(connCtx, &wg)

		case FrameSubShellStop:
			sess.stopShellSub()

		case FrameSubSessionStart:
			sess.startSessionSub(connCtx, env, &wg)

		case FrameSessionHistoryAck:
			sess.ackSessionHistory(env)

		case FrameSubSessionStop:
			sess.stopSessionSub(env.ID)
		}
	}
}

func resolvePeerConnectURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%w: hub URL is required", domain.ErrBadRequest)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("%w: invalid hub URL: %w", domain.ErrBadRequest, err)
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("%w: unsupported hub URL scheme %q", domain.ErrBadRequest, u.Scheme)
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/api/peer/connect"
	} else if !strings.HasSuffix(u.Path, "/api/peer/connect") {
		u.Path = strings.TrimRight(u.Path, "/") + "/api/peer/connect"
	}
	return u.String(), nil
}
