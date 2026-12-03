package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
)

const (
	outboundPeersFile      = "peers.json"
	legacyPeerConfigFile   = "peer.json"
	defaultConnectWait     = 2 * time.Second
	defaultJoinHTTPTimeout = 15 * time.Second
)

// OutboundPeerConfig is a persisted outbound peer tunnel entry in peers.json.
type OutboundPeerConfig struct {
	PeerID     string `json:"peerId"`
	HubNodeID  string `json:"hubNodeId,omitempty"`
	HubURL     string `json:"hubUrl"`
	Name       string `json:"name,omitempty"`
	Credential string `json:"credential"`
}

type outboundPeersFileData struct {
	Peers []OutboundPeerConfig `json:"peers"`
}

// OutboundPeerStatus describes a configured outbound peer tunnel and its live state.
type OutboundPeerStatus struct {
	PeerID    string `json:"peerId"`
	HubNodeID string `json:"hubNodeId"`
	Name      string `json:"name"`
	HubURL    string `json:"hubUrl"`
	Online    bool   `json:"online"`
	LastError string `json:"lastError"`
}

// OutboundManagerConfig configures the hot outbound peer tunnel manager.
type OutboundManagerConfig struct {
	DataDir      string
	Engine       domain.EngineService
	Hub          *Hub
	HTTPClient   *http.Client
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	DialTimeout  time.Duration
	WriteTimeout time.Duration
	ConnectWait  time.Duration
	CLIOverride  *OutboundPeerConfig
	Logger       *slog.Logger
}

type outboundEntry struct {
	cfg       OutboundPeerConfig
	ephemeral bool
	client    *Client
	cancel    context.CancelFunc
	done      chan struct{}
}

// OutboundManager persists configured outbound peer tunnels in <dataDir>/peers.json
// and supports hot Connect/Disconnect without restarting the node.
type OutboundManager struct {
	dataDir      string
	engine       domain.EngineService
	hub          *Hub
	httpClient   *http.Client
	baseBackoff  time.Duration
	maxBackoff   time.Duration
	dialTimeout  time.Duration
	writeTimeout time.Duration
	connectWait  time.Duration
	cliOverride  *OutboundPeerConfig
	logger       *slog.Logger

	opMu      sync.Mutex
	mu        sync.RWMutex
	runCtx    context.Context
	runCancel context.CancelFunc
	stopAfter func() bool
	started   bool
	closed    bool
	entries   []*outboundEntry
}

// NewOutboundManager constructs an OutboundManager. Call Start to load saved peers and launch tunnels.
func NewOutboundManager(cfg OutboundManagerConfig) (*OutboundManager, error) {
	if cfg.Engine == nil {
		return nil, fmt.Errorf("%w: engine is required", domain.ErrBadRequest)
	}
	connectWait := cfg.ConnectWait
	if connectWait <= 0 {
		connectWait = defaultConnectWait
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var override *OutboundPeerConfig
	if cfg.CLIOverride != nil && strings.TrimSpace(cfg.CLIOverride.HubURL) != "" && strings.TrimSpace(cfg.CLIOverride.Credential) != "" {
		cp := *cfg.CLIOverride
		cp.HubURL = normalizeHubURL(cp.HubURL)
		cp.Credential = strings.TrimSpace(cp.Credential)
		cp.PeerID = strings.TrimSpace(cp.PeerID)
		cp.HubNodeID = strings.TrimSpace(cp.HubNodeID)
		cp.Name = strings.TrimSpace(cp.Name)
		override = &cp
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	return &OutboundManager{
		dataDir:      strings.TrimSpace(cfg.DataDir),
		engine:       cfg.Engine,
		hub:          cfg.Hub,
		httpClient:   cfg.HTTPClient,
		baseBackoff:  cfg.BaseBackoff,
		maxBackoff:   cfg.MaxBackoff,
		dialTimeout:  cfg.DialTimeout,
		writeTimeout: cfg.WriteTimeout,
		connectWait:  connectWait,
		cliOverride:  override,
		logger:       logger,
		runCtx:       runCtx,
		runCancel:    runCancel,
	}, nil
}

// Start loads saved outbound peers from <dataDir>/peers.json (falling back to legacy
// <dataDir>/peer.json), merges any CLI override, and starts background Client loops.
func (m *OutboundManager) Start(ctx context.Context) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return context.Canceled
	}
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	if ctx != nil {
		m.stopAfter = context.AfterFunc(ctx, m.runCancel)
	}
	m.mu.Unlock()

	loaded, err := m.loadPersistedConfigs()
	if err != nil {
		return err
	}

	type pendingPeer struct {
		cfg       OutboundPeerConfig
		ephemeral bool
	}
	peers := make([]pendingPeer, 0, len(loaded)+1)
	for _, cfg := range loaded {
		peers = append(peers, pendingPeer{cfg: cfg})
	}

	if m.cliOverride != nil {
		matched := false
		for i := range peers {
			if normalizeHubURL(peers[i].cfg.HubURL) == m.cliOverride.HubURL {
				matched = true
				if peers[i].cfg.Credential != m.cliOverride.Credential {
					peers[i].cfg.Credential = m.cliOverride.Credential
				}
				break
			}
		}
		if !matched {
			peers = append(peers, pendingPeer{cfg: *m.cliOverride, ephemeral: true})
		}
	}

	for _, p := range peers {
		client, err := m.newClient(p.cfg)
		if err != nil {
			m.logger.Warn("skipping invalid outbound peer config", "hubUrl", p.cfg.HubURL, "error", err)
			continue
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil
		}
		entry := m.launchEntryLocked(p.cfg, p.ephemeral, client)
		m.entries = append(m.entries, entry)
		m.mu.Unlock()
	}

	return nil
}

// Connect redeems a one-time invite token on hubURL, persists the peer credential into peers.json,
// starts the bidirectional tunnel immediately, and waits briefly for initial connection status.
func (m *OutboundManager) Connect(ctx context.Context, hubURL, token, name string) (OutboundPeerStatus, error) {
	cleanHub, err := validateHubHTTPURL(hubURL)
	if err != nil {
		return OutboundPeerStatus{}, err
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return OutboundPeerStatus{}, fmt.Errorf("%w: token is required", domain.ErrBadRequest)
	}

	localInfo, err := m.engine.NodeInfo(ctx)
	if err != nil {
		return OutboundPeerStatus{}, fmt.Errorf("local node info: %w", err)
	}
	joinName := strings.TrimSpace(name)
	if joinName == "" {
		joinName = localInfo.Name
	}

	joinResp, err := m.joinRemoteHub(ctx, cleanHub, auth.PeerJoinRequest{
		Token:  token,
		NodeID: localInfo.NodeID,
		Name:   joinName,
	})
	if err != nil {
		return OutboundPeerStatus{}, err
	}
	if joinResp.HubNodeID != "" && joinResp.HubNodeID == localInfo.NodeID {
		return OutboundPeerStatus{}, fmt.Errorf("%w: cannot connect a node to itself", domain.ErrBadRequest)
	}

	cfg := OutboundPeerConfig{
		PeerID:     strings.TrimSpace(joinResp.PeerID),
		HubNodeID:  strings.TrimSpace(joinResp.HubNodeID),
		HubURL:     cleanHub,
		Name:       strings.TrimSpace(joinResp.Name),
		Credential: strings.TrimSpace(joinResp.Credential),
	}

	client, err := m.newClient(cfg)
	if err != nil {
		return OutboundPeerStatus{}, err
	}

	m.opMu.Lock()
	var entry *outboundEntry
	err = func() error {
		defer m.opMu.Unlock()

		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return context.Canceled
		}
		var replaced []*outboundEntry
		kept := make([]*outboundEntry, 0, len(m.entries)+1)
		for _, existing := range m.entries {
			if matchesOutboundConfig(existing, cfg) {
				replaced = append(replaced, existing)
				continue
			}
			kept = append(kept, existing)
		}
		m.entries = kept
		m.mu.Unlock()

		for _, old := range replaced {
			old.cancel()
			<-old.done
			if m.hub != nil {
				if oldID := entryHubNodeID(old); oldID != "" && oldID != cfg.HubNodeID {
					m.hub.DisconnectPeer(oldID)
				}
			}
		}

		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return context.Canceled
		}
		newEntry := m.launchEntryLocked(cfg, false, client)
		m.entries = append(m.entries, newEntry)
		toPersist := m.persistedConfigsLocked()
		m.mu.Unlock()

		if m.dataDir != "" {
			if saveErr := saveOutboundPeersFile(m.dataDir, toPersist); saveErr != nil {
				// Roll back the newly started entry if persistence fails.
				m.mu.Lock()
				for i, e := range m.entries {
					if e == newEntry {
						m.entries = append(m.entries[:i], m.entries[i+1:]...)
						break
					}
				}
				m.mu.Unlock()
				newEntry.cancel()
				<-newEntry.done
				return saveErr
			}
		}
		entry = newEntry
		return nil
	}()
	if err != nil {
		return OutboundPeerStatus{}, err
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, m.connectWait)
	defer cancelWait()
	select {
	case <-client.FirstAttemptDone():
	case <-waitCtx.Done():
	}

	return statusForEntry(entry), nil
}

// Disconnect stops an outbound peer client matching id (by hubNodeId or peerId),
// detaches it from Hub, and removes it from persisted configuration.
func (m *OutboundManager) Disconnect(_ context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: peerId is required", domain.ErrBadRequest)
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	m.mu.Lock()
	idx := -1
	for i, e := range m.entries {
		if entryMatchesID(e, id) {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("outbound peer %q: %w", id, domain.ErrNotFound)
	}
	target := m.entries[idx]
	m.entries = append(m.entries[:idx], m.entries[idx+1:]...)
	toPersist := m.persistedConfigsLocked()
	m.mu.Unlock()

	hubNodeID := entryHubNodeID(target)

	target.cancel()
	<-target.done

	if m.hub != nil && hubNodeID != "" {
		m.hub.DisconnectPeer(hubNodeID)
	}

	if m.dataDir != "" {
		if !target.ephemeral {
			if err := saveOutboundPeersFile(m.dataDir, toPersist); err != nil {
				return err
			}
		}
		m.removeMatchingLegacyConfig(target.cfg, hubNodeID)
	}

	return nil
}

// List returns the live status of all configured outbound peers.
func (m *OutboundManager) List() []OutboundPeerStatus {
	m.mu.RLock()
	entries := append([]*outboundEntry(nil), m.entries...)
	m.mu.RUnlock()

	out := make([]OutboundPeerStatus, 0, len(entries))
	for _, e := range entries {
		out = append(out, statusForEntry(e))
	}
	return out
}

// ListOfflineNodeInfos supplies Hub.SetOutboundLister so offline/reconnecting outbound peers
// remain visible in GET /api/nodes.
func (m *OutboundManager) ListOfflineNodeInfos() []domain.NodeInfo {
	m.mu.RLock()
	entries := append([]*outboundEntry(nil), m.entries...)
	m.mu.RUnlock()

	out := make([]domain.NodeInfo, 0, len(entries))
	for _, e := range entries {
		hubNodeID := entryHubNodeID(e)
		if hubNodeID == "" {
			continue
		}
		name := e.cfg.Name
		role := domain.NodeRoleHub
		var caps []domain.Capabilities
		if e.client != nil {
			if ri := e.client.RemoteNodeInfo(); ri != nil {
				if ri.Name != "" {
					name = ri.Name
				}
				if ri.Role != "" {
					role = ri.Role
				}
				if len(ri.Capabilities) > 0 {
					caps = append([]domain.Capabilities(nil), ri.Capabilities...)
				}
			}
		}
		if name == "" {
			name = hubNodeID
		}
		if caps == nil {
			caps = []domain.Capabilities{}
		}
		out = append(out, domain.NodeInfo{
			NodeID:       hubNodeID,
			Name:         name,
			Role:         role,
			State:        domain.NodeStateOffline,
			Capabilities: caps,
		})
	}
	return out
}

// Close stops all outbound peer client goroutines and waits for them to exit cleanly.
func (m *OutboundManager) Close() error {
	m.mu.Lock()
	m.closed = true
	stopAfter := m.stopAfter
	m.stopAfter = nil
	entries := append([]*outboundEntry(nil), m.entries...)
	m.mu.Unlock()

	if stopAfter != nil {
		stopAfter()
	}
	m.runCancel()

	for _, e := range entries {
		e.cancel()
		<-e.done
	}
	return nil
}

func (m *OutboundManager) newClient(cfg OutboundPeerConfig) (*Client, error) {
	return NewClient(ClientConfig{
		HubURL:       cfg.HubURL,
		Credential:   cfg.Credential,
		Engine:       m.engine,
		Hub:          m.hub,
		PeerName:     cfg.Name,
		HTTPClient:   m.httpClient,
		BaseBackoff:  m.baseBackoff,
		MaxBackoff:   m.maxBackoff,
		DialTimeout:  m.dialTimeout,
		WriteTimeout: m.writeTimeout,
		Logger:       m.logger,
	})
}

func (m *OutboundManager) launchEntryLocked(cfg OutboundPeerConfig, ephemeral bool, client *Client) *outboundEntry {
	entryCtx, cancel := context.WithCancel(m.runCtx)
	done := make(chan struct{})
	entry := &outboundEntry{
		cfg:       cfg,
		ephemeral: ephemeral,
		client:    client,
		cancel:    cancel,
		done:      done,
	}
	go func() {
		defer close(done)
		if err := client.Run(entryCtx); err != nil && !errors.Is(err, context.Canceled) {
			m.logger.Warn("outbound peer client stopped", "hubUrl", cfg.HubURL, "error", err)
		}
	}()
	return entry
}

func (m *OutboundManager) persistedConfigsLocked() []OutboundPeerConfig {
	out := make([]OutboundPeerConfig, 0, len(m.entries))
	for _, e := range m.entries {
		if e.ephemeral {
			continue
		}
		out = append(out, e.cfg)
	}
	return out
}

func (m *OutboundManager) joinRemoteHub(ctx context.Context, cleanHub string, reqBody auth.PeerJoinRequest) (auth.PeerJoinResponse, error) {
	rawReq, err := json.Marshal(reqBody)
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("marshal join request: %w", err)
	}

	httpClient := m.httpClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultJoinHTTPTimeout}
	}

	joinEndpoint := cleanHub + "/api/peer/join"
	httpCtx, cancel := context.WithTimeout(ctx, defaultJoinHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(httpCtx, http.MethodPost, joinEndpoint, bytes.NewReader(rawReq))
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("%w: build join request: %w", domain.ErrBadRequest, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("%w: reach hub %s: %w", domain.ErrBadRequest, cleanHub, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("read join response: %w", err)
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		msg := extractHTTPErrorMessage(respBytes)
		if msg == "" {
			msg = resp.Status
		}
		return auth.PeerJoinResponse{}, mapJoinHTTPError(resp.StatusCode, msg)
	}

	var joinResp auth.PeerJoinResponse
	if err := json.Unmarshal(respBytes, &joinResp); err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("decode join response: %w", err)
	}
	if strings.TrimSpace(joinResp.Credential) == "" || strings.TrimSpace(joinResp.PeerID) == "" {
		return auth.PeerJoinResponse{}, fmt.Errorf("%w: hub returned incomplete peer credentials", domain.ErrBadRequest)
	}
	return joinResp, nil
}

func (m *OutboundManager) loadPersistedConfigs() ([]OutboundPeerConfig, error) {
	if m.dataDir == "" {
		return nil, nil
	}

	peersPath := filepath.Join(m.dataDir, outboundPeersFile)
	raw, err := os.ReadFile(peersPath)
	if err == nil {
		var data outboundPeersFileData
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("parse %s: %w", peersPath, err)
		}
		out := make([]OutboundPeerConfig, 0, len(data.Peers))
		for _, p := range data.Peers {
			p.HubURL = normalizeHubURL(p.HubURL)
			p.Credential = strings.TrimSpace(p.Credential)
			p.PeerID = strings.TrimSpace(p.PeerID)
			p.HubNodeID = strings.TrimSpace(p.HubNodeID)
			p.Name = strings.TrimSpace(p.Name)
			if p.HubURL == "" || p.Credential == "" {
				continue
			}
			out = append(out, p)
		}
		return out, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", peersPath, err)
	}

	legacyPath := filepath.Join(m.dataDir, legacyPeerConfigFile)
	legacyRaw, err := os.ReadFile(legacyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", legacyPath, err)
	}
	var legacy OutboundPeerConfig
	if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
		return nil, fmt.Errorf("parse %s: %w", legacyPath, err)
	}
	legacy.HubURL = normalizeHubURL(legacy.HubURL)
	legacy.Credential = strings.TrimSpace(legacy.Credential)
	legacy.PeerID = strings.TrimSpace(legacy.PeerID)
	legacy.HubNodeID = strings.TrimSpace(legacy.HubNodeID)
	legacy.Name = strings.TrimSpace(legacy.Name)
	if legacy.HubURL == "" || legacy.Credential == "" {
		return nil, nil
	}
	return []OutboundPeerConfig{legacy}, nil
}

func (m *OutboundManager) removeMatchingLegacyConfig(cfg OutboundPeerConfig, hubNodeID string) {
	legacyPath := filepath.Join(m.dataDir, legacyPeerConfigFile)
	raw, err := os.ReadFile(legacyPath)
	if err != nil {
		return
	}
	var legacy OutboundPeerConfig
	if json.Unmarshal(raw, &legacy) != nil {
		return
	}
	legacyURL := normalizeHubURL(legacy.HubURL)
	if (hubNodeID != "" && legacy.HubNodeID == hubNodeID) ||
		(cfg.PeerID != "" && legacy.PeerID == cfg.PeerID) ||
		(cfg.HubURL != "" && legacyURL == normalizeHubURL(cfg.HubURL)) {
		_ = os.Remove(legacyPath)
	}
}

func saveOutboundPeersFile(dataDir string, peers []OutboundPeerConfig) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory %q: %w", dataDir, err)
	}
	if peers == nil {
		peers = []OutboundPeerConfig{}
	}
	raw, err := json.MarshalIndent(outboundPeersFileData{Peers: peers}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal peers config: %w", err)
	}
	raw = append(raw, '\n')

	target := filepath.Join(dataDir, outboundPeersFile)
	tmp, err := os.CreateTemp(dataDir, ".peers-*.json")
	if err != nil {
		return fmt.Errorf("create temp peers config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp peers config: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp peers config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp peers config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename peers config to %s: %w", target, err)
	}
	cleanup = false
	if err := os.Chmod(target, 0o600); err != nil {
		return fmt.Errorf("chmod %s: %w", target, err)
	}
	return nil
}

func statusForEntry(e *outboundEntry) OutboundPeerStatus {
	online := e.client != nil && e.client.IsConnected()
	lastErr := ""
	if !online && e.client != nil {
		lastErr = e.client.LastError()
	}
	hubNodeID := e.cfg.HubNodeID
	name := e.cfg.Name
	if e.client != nil {
		if ri := e.client.RemoteNodeInfo(); ri != nil {
			if ri.NodeID != "" {
				hubNodeID = ri.NodeID
			}
			if ri.Name != "" {
				name = ri.Name
			}
		}
	}
	if name == "" {
		name = hubNodeID
	}
	if name == "" {
		name = e.cfg.HubURL
	}
	return OutboundPeerStatus{
		PeerID:    e.cfg.PeerID,
		HubNodeID: hubNodeID,
		Name:      name,
		HubURL:    e.cfg.HubURL,
		Online:    online,
		LastError: lastErr,
	}
}

func entryHubNodeID(e *outboundEntry) string {
	if e.client != nil {
		if ri := e.client.RemoteNodeInfo(); ri != nil && ri.NodeID != "" {
			return ri.NodeID
		}
	}
	return e.cfg.HubNodeID
}

func entryMatchesID(e *outboundEntry, id string) bool {
	if e.cfg.HubNodeID != "" && e.cfg.HubNodeID == id {
		return true
	}
	if e.cfg.PeerID != "" && e.cfg.PeerID == id {
		return true
	}
	if e.client != nil {
		if ri := e.client.RemoteNodeInfo(); ri != nil && ri.NodeID == id {
			return true
		}
	}
	return false
}

func matchesOutboundConfig(existing *outboundEntry, next OutboundPeerConfig) bool {
	if next.HubNodeID != "" && entryHubNodeID(existing) == next.HubNodeID {
		return true
	}
	if next.HubURL != "" && normalizeHubURL(existing.cfg.HubURL) == normalizeHubURL(next.HubURL) {
		return true
	}
	return false
}

func normalizeHubURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func validateHubHTTPURL(raw string) (string, error) {
	cleaned := normalizeHubURL(raw)
	if cleaned == "" {
		return "", fmt.Errorf("%w: hubUrl is required", domain.ErrBadRequest)
	}
	u, err := url.Parse(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: invalid hubUrl: %w", domain.ErrBadRequest, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%w: hubUrl must be an http:// or https:// URL with a host", domain.ErrBadRequest)
	}
	return cleaned, nil
}

func extractHTTPErrorMessage(body []byte) string {
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		return strings.TrimSpace(payload.Message)
	}
	return strings.TrimSpace(string(body))
}

func mapJoinHTTPError(statusCode int, msg string) error {
	switch statusCode {
	case http.StatusBadRequest:
		return fmt.Errorf("%w: %s", domain.ErrBadRequest, msg)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", domain.ErrUnauthorized, msg)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", domain.ErrForbidden, msg)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", domain.ErrNotFound, msg)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", domain.ErrConflict, msg)
	default:
		return fmt.Errorf("%w: hub rejected join (%d): %s", domain.ErrBadRequest, statusCode, msg)
	}
}
