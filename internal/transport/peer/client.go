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
	"github.com/kaktusss123/zavod-next/internal/transport/history"
)

const (
	defaultClientBaseBackoff = 200 * time.Millisecond
	defaultClientMaxBackoff  = 15 * time.Second
	defaultClientDialTimeout = 10 * time.Second
)

// ClientConfig configures the outbound peer tunnel client running on a remote node.
type ClientConfig struct {
	HubURL            string // e.g. "https://home-vm:8443" or "ws://127.0.0.1:8080/api/peer/connect"
	Credential        string
	ExpectedHubNodeID string // Optional pinned Hub NodeID learned at join time
	OutboundID        string // Optional stable identifier of the OutboundManager entry
	Engine            domain.EngineService
	Hub               *Hub   // Optional local Hub to register the remote peer bidirectionally
	PeerName          string // Optional fallback display name for the remote peer
	OnRemoteNodeInfo  func(info domain.NodeInfo)
	HTTPClient        *http.Client
	BaseBackoff       time.Duration
	MaxBackoff        time.Duration
	DialTimeout       time.Duration
	WriteTimeout      time.Duration
	Logger            *slog.Logger
}

// Client maintains an outbound WebSocket tunnel to the Hub with exponential backoff
// and serves incoming RPC commands and shell/session subscriptions against the local EngineService.
type Client struct {
	wsURL             string
	credential        string
	expectedHubNodeID string
	outboundID        string
	engine            domain.EngineService
	hub               *Hub
	peerName          string
	onRemoteNodeInfo  func(info domain.NodeInfo)
	httpClient        *http.Client
	baseBackoff       time.Duration
	maxBackoff        time.Duration
	dialTimeout       time.Duration
	writeTimeout      time.Duration
	logger            *slog.Logger

	mu               sync.Mutex
	activeConn       *websocket.Conn
	connected        bool
	connectCh        chan struct{}
	firstAttemptCh   chan struct{}
	firstAttemptDone bool
	lastDialErr      error
	remoteInfo       *domain.NodeInfo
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
		wsURL:             wsURL,
		credential:        strings.TrimSpace(cfg.Credential),
		expectedHubNodeID: strings.TrimSpace(cfg.ExpectedHubNodeID),
		outboundID:        strings.TrimSpace(cfg.OutboundID),
		engine:            cfg.Engine,
		hub:               cfg.Hub,
		peerName:          strings.TrimSpace(cfg.PeerName),
		onRemoteNodeInfo:  cfg.OnRemoteNodeInfo,
		httpClient:        WithoutRedirects(cfg.HTTPClient),
		baseBackoff:       baseBackoff,
		maxBackoff:        maxBackoff,
		dialTimeout:       dialTimeout,
		writeTimeout:      writeTimeout,
		logger:            logger,
		connectCh:         make(chan struct{}),
		firstAttemptCh:    make(chan struct{}),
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
		HTTPClient:      c.httpClient,
		HTTPHeader:      headers,
		CompressionMode: websocket.CompressionNoContextTakeover,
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
		c.markFirstAttemptDoneLocked()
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

// IsConnected reports whether the outbound tunnel currently has an active handshake.
func (c *Client) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// LastError returns the most recent dial or tunnel error string when disconnected.
func (c *Client) LastError() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastDialErr == nil {
		return ""
	}
	return c.lastDialErr.Error()
}

// RemoteNodeInfo returns a copy of the remote peer's advertised NodeInfo if known.
func (c *Client) RemoteNodeInfo() *domain.NodeInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.remoteInfo == nil {
		return nil
	}
	cp := *c.remoteInfo
	return &cp
}

// FirstAttemptDone returns a channel closed once the first dial attempt either connects or fails.
func (c *Client) FirstAttemptDone() <-chan struct{} {
	return c.firstAttemptCh
}

func (c *Client) markFirstAttemptDoneLocked() {
	if !c.firstAttemptDone {
		c.firstAttemptDone = true
		close(c.firstAttemptCh)
	}
}

func (c *Client) setConnected(conn *websocket.Conn, up bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if up {
		c.activeConn = conn
		c.lastDialErr = nil
		if !c.connected {
			c.connected = true
			close(c.connectCh)
		}
		c.markFirstAttemptDoneLocked()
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

	var writeMu sync.Mutex
	writeFrameFn := func(wCtx context.Context, gate <-chan struct{}, messageType websocket.MessageType, raw []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if wCtx.Err() != nil {
			return wCtx.Err()
		}
		if history.IsInvalidated(gate) {
			return errDeliveryInvalidated
		}
		// A subscription may be canceled while its write is in flight. Its context
		// fences new writes, while only the connection context can abort the socket.
		tCtx, cancel := context.WithTimeout(connCtx, c.writeTimeout)
		defer cancel()
		return conn.Write(tCtx, messageType, raw)
	}

	info, err := c.engine.NodeInfo(ctx)
	if err != nil {
		return fmt.Errorf("local node info: %w", err)
	}
	_, historyPages := c.engine.(domain.SessionHistorySource)
	helloBytes, err := marshalPayload(helloPayload{
		ScheduleVersion: scheduleVersion,
		NodeInfo:        info,
		BinaryFrames:    true,
		HistoryPages:    historyPages,
		FileStreams:     true,
		Bidirectional:   c.hub != nil,
	})
	if err != nil {
		return err
	}
	helloRaw, err := json.Marshal(Envelope{Type: FrameHello, Payload: helloBytes})
	if err != nil {
		return err
	}
	if err := writeFrameFn(ctx, nil, websocket.MessageText, helloRaw); err != nil {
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

	binaryFrames := ackInfo.BinaryFrames
	negotiatedHistoryPages := ackInfo.HistoryPages && ackInfo.BinaryFrames && historyPages
	negotiatedFileStreams := ackInfo.FileStreams && ackInfo.BinaryFrames

	var remoteInfo domain.NodeInfo
	hasRemoteInfo := ackInfo.NodeInfo != nil
	c.mu.Lock()
	expectedHubID := c.expectedHubNodeID
	c.mu.Unlock()
	if hasRemoteInfo {
		remoteInfo = *ackInfo.NodeInfo
		remoteInfo.NodeID = strings.TrimSpace(remoteInfo.NodeID)
		remoteInfo.Name = strings.TrimSpace(remoteInfo.Name)
		if strings.EqualFold(remoteInfo.NodeID, "local") {
			_ = conn.Close(websocket.StatusPolicyViolation, "reserved remote node id")
			return fmt.Errorf("%w: remote hub advertised reserved nodeId %q", domain.ErrBadRequest, remoteInfo.NodeID)
		}
		if remoteInfo.NodeID != "" && remoteInfo.NodeID == info.NodeID {
			_ = conn.Close(websocket.StatusPolicyViolation, "cannot connect a node to itself")
			return fmt.Errorf("%w: cannot connect a node to itself", domain.ErrBadRequest)
		}
	}
	if expectedHubID != "" && (!hasRemoteInfo || remoteInfo.NodeID != expectedHubID) {
		_ = conn.Close(websocket.StatusPolicyViolation, "remote node id mismatch")
		return fmt.Errorf("%w: remote hub advertised nodeId %q, expected %q", domain.ErrForbidden, remoteInfo.NodeID, expectedHubID)
	}

	commitRemoteInfo := func() {
		if !hasRemoteInfo {
			return
		}
		cp := remoteInfo
		c.mu.Lock()
		c.remoteInfo = &cp
		if c.expectedHubNodeID == "" && cp.NodeID != "" {
			c.expectedHubNodeID = cp.NodeID
		}
		c.mu.Unlock()
		if c.onRemoteNodeInfo != nil {
			c.onRemoteNodeInfo(cp)
		}
	}

	if c.hub != nil && ackInfo.Bidirectional && hasRemoteInfo {
		if remoteInfo.NodeID == "" {
			_ = conn.Close(websocket.StatusProtocolError, "missing remote node id")
			return fmt.Errorf("%w: remote hub did not advertise nodeId", domain.ErrBadRequest)
		}
		if remoteInfo.Name == "" && c.peerName != "" {
			remoteInfo.Name = c.peerName
		}
		return c.hub.serveOutboundConn(ctx, conn, remoteInfo, c.outboundID, binaryFrames, negotiatedHistoryPages, negotiatedFileStreams, ackInfo.ScheduleVersion, c.engine, func() {
			commitRemoteInfo()
			c.setConnected(conn, true)
		})
	}

	commitRemoteInfo()

	responder := newLocalResponder(
		connCtx,
		c.engine,
		writeFrameFn,
		func() { _ = conn.CloseNow() },
		c.writeTimeout,
		binaryFrames,
		negotiatedHistoryPages,
	)
	responder.scheduleVersion = ackInfo.ScheduleVersion

	c.setConnected(conn, true)

	var wg sync.WaitGroup
	defer wg.Wait()
	defer func() {
		connCancel()
		responder.stopAllSubs()
		_ = conn.CloseNow()
	}()

	for {
		messageType, raw, err := conn.Read(connCtx)
		if err != nil {
			return err
		}
		if messageType == websocket.MessageBinary {
			if !responder.binaryFrames {
				continue
			}
			header, data, err := decodeBinaryFrame(raw)
			if err != nil {
				continue
			}
			if header.Type == FrameStreamData {
				responder.handleBinaryStream(header, data)
				continue
			}
			if !isBinaryUploadRPC(header) {
				continue
			}
			responder.handleBinaryRPC(connCtx, header.Envelope, data, &wg)
			continue
		}
		var env Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		responder.handleFrame(connCtx, env, &wg)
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
	if err := validatePeerURL(u); err != nil {
		return "", err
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
