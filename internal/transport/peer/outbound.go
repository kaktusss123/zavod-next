package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
)

const (
	outboundPeersFile      = "peers.json"
	legacyPeerConfigFile   = "peer.json"
	defaultConnectWait     = 2 * time.Second
	defaultJoinHTTPTimeout = 15 * time.Second
)

// OutboundPeerConfig is a persisted outbound peer tunnel entry in peers.json.
type OutboundPeerConfig struct {
	PairedAt   int64  `json:"pairedAtUnixNano,omitempty"`
	Pin        string `json:"pin,omitempty"`
	ID         string `json:"id,omitempty"`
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
	BindingID string `json:"bindingId,omitempty"`
	ID        string `json:"id"`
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
	cfg          OutboundPeerConfig
	persistedCfg OutboundPeerConfig
	ephemeral    bool
	client       *Client
	cancel       context.CancelFunc
	done         chan struct{}
}

type entrySnapshot struct {
	cfg    OutboundPeerConfig
	client *Client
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

	opMu      sync.Mutex // lock order: opMu -> persistMu -> mu
	persistMu sync.Mutex
	mu        sync.RWMutex
	runCtx    context.Context
	runCancel context.CancelFunc
	stopAfter func() bool
	started   bool
	closed    bool
	entries   []*outboundEntry
	commandWG sync.WaitGroup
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
		cp := normalizeOutboundConfig(*cfg.CLIOverride)
		if _, err := resolvePeerConnectURL(cp.HubURL); err != nil {
			return nil, fmt.Errorf("invalid --hub: %w", err)
		}
		ensureOutboundConfigID(&cp)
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
		runtimeCfg   OutboundPeerConfig
		persistedCfg OutboundPeerConfig
		ephemeral    bool
	}
	peers := make([]pendingPeer, 0, len(loaded)+1)
	for _, cfg := range loaded {
		peers = append(peers, pendingPeer{
			runtimeCfg:   cfg,
			persistedCfg: cfg,
		})
	}

	if m.cliOverride != nil {
		matched := false
		for i := range peers {
			if normalizeHubURL(peers[i].runtimeCfg.HubURL) == m.cliOverride.HubURL {
				matched = true
				// Override only the runtime credential; keep persistedCfg intact so saving
				// peers.json never clobbers the stored credential.
				peers[i].runtimeCfg.Credential = m.cliOverride.Credential
				break
			}
		}
		if !matched {
			peers = append(peers, pendingPeer{runtimeCfg: *m.cliOverride, ephemeral: true})
		}
	}

	for _, p := range peers {
		entry, err := m.newEntry(p.runtimeCfg, p.persistedCfg, p.ephemeral)
		if err != nil {
			m.logger.Warn("outbound peer disabled until re-paired", "peerId", p.runtimeCfg.ID)
			// Keep saved peers visible and removable, including pre-TLS addresses.
			// Otherwise persisting a different peer would silently discard them.
			if p.ephemeral || (p.runtimeCfg.Pin == "" && !errors.Is(err, errInsecurePeerURL)) {
				continue
			}
			entry = &outboundEntry{cfg: p.runtimeCfg, persistedCfg: p.persistedCfg}
		}
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil
		}
		if entry.client != nil {
			m.launchEntryLocked(entry)
		}
		m.entries = append(m.entries, entry)
		m.mu.Unlock()
	}

	return nil
}

// Connect redeems a one-time invite token on hubURL, persists the peer credential into peers.json,
// starts the bidirectional tunnel immediately, and waits briefly for initial connection status.
func (m *OutboundManager) Connect(ctx context.Context, hubURL, token, name string) (OutboundPeerStatus, error) {
	return m.ConnectCommand(ctx, ConnectRequest{HubURL: hubURL, Token: token, Name: name}, "")
}

// InvitationPin permits an absent pin for ordinary HTTPS but rejects a
// present empty or null pin before either HTTP endpoint starts a join.
type InvitationPin string

func (p *InvitationPin) UnmarshalJSON(data []byte) error {
	var pin string
	if err := json.Unmarshal(data, &pin); err != nil {
		return err
	}
	if err := peertls.ValidatePin(pin); err != nil {
		return err
	}
	*p = InvitationPin(pin)
	return nil
}

type ConnectRequest struct {
	HubURL string        `json:"hubUrl"`
	Token  string        `json:"token"`
	Name   string        `json:"name,omitempty"`
	Pin    InvitationPin `json:"pin,omitempty"`
}

func (m *OutboundManager) ConnectCommand(ctx context.Context, req ConnectRequest, commandID string) (OutboundPeerStatus, error) {
	localInfo, err := m.engine.NodeInfo(ctx)
	if err != nil {
		return OutboundPeerStatus{}, fmt.Errorf("local node info: %w", err)
	}
	if strings.TrimSpace(req.Name) == "" {
		req.Name = localInfo.Name
	}

	joinResp, err := JoinHub(ctx, m.dataDir, m.httpClient, req, localInfo.NodeID)
	if err != nil {
		return OutboundPeerStatus{}, err
	}
	hubNodeID := strings.TrimSpace(joinResp.HubNodeID)
	if strings.EqualFold(hubNodeID, "local") {
		return OutboundPeerStatus{}, fmt.Errorf("%w: remote hub advertised reserved nodeId %q", domain.ErrBadRequest, hubNodeID)
	}
	if hubNodeID != "" && hubNodeID == localInfo.NodeID {
		return OutboundPeerStatus{}, fmt.Errorf("%w: cannot connect a node to itself", domain.ErrBadRequest)
	}

	cfg := OutboundPeerConfig{
		PairedAt:   time.Now().UnixNano(),
		ID:         commandID,
		PeerID:     strings.TrimSpace(joinResp.PeerID),
		HubNodeID:  hubNodeID,
		HubURL:     normalizeHubURL(req.HubURL),
		Pin:        string(req.Pin),
		Name:       strings.TrimSpace(joinResp.HubName),
		Credential: strings.TrimSpace(joinResp.Credential),
	}
	ensureOutboundConfigID(&cfg)

	newEntry, err := m.newEntry(cfg, cfg, false)
	if err != nil {
		return OutboundPeerStatus{}, err
	}

	err = m.installOutboundEntry(newEntry, cfg)
	if err != nil {
		return OutboundPeerStatus{}, err
	}

	waitCtx, cancelWait := context.WithTimeout(ctx, m.connectWait)
	defer cancelWait()
	select {
	case <-newEntry.client.FirstAttemptDone():
	case <-waitCtx.Done():
	}

	m.mu.RLock()
	snapCfg := newEntry.cfg
	m.mu.RUnlock()
	return statusForEntry(snapCfg, newEntry.client), nil
}

func (m *OutboundManager) installOutboundEntry(newEntry *outboundEntry, cfg OutboundPeerConfig) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.persistMu.Lock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.persistMu.Unlock()
		return context.Canceled
	}

	var replaced []*outboundEntry
	var replacedHubIDs []string
	kept := make([]*outboundEntry, 0, len(m.entries)+1)
	configs := make([]OutboundPeerConfig, 0, len(m.entries)+1)
	for _, entry := range m.entries {
		if matchesOutboundConfigLocked(entry, cfg) {
			replaced = append(replaced, entry)
			replacedHubIDs = append(replacedHubIDs, entryHubNodeIDLocked(entry))
			continue
		}
		kept = append(kept, entry)
		if !entry.ephemeral {
			configs = append(configs, entry.persistedCfg)
		}
	}
	kept = append(kept, newEntry)
	if m.dataDir != "" {
		if err := saveOutboundPeersFile(m.dataDir, append(configs, newEntry.persistedCfg)); err != nil {
			m.mu.Unlock()
			m.persistMu.Unlock()
			return err
		}
	}
	m.entries = kept
	m.mu.Unlock()
	m.persistMu.Unlock()

	for index, old := range replaced {
		if old.cancel != nil {
			old.cancel()
			<-old.done
		}
		if m.hub != nil {
			if oldID := replacedHubIDs[index]; oldID != "" && oldID != cfg.HubNodeID {
				m.hub.DisconnectPeer(oldID)
			}
		}
	}
	m.mu.Lock()
	if !m.closed {
		m.launchEntryLocked(newEntry)
	}
	m.mu.Unlock()
	return nil
}

// RunAcceptedCommand makes accepted work independent of the HTTP request and
// lets Close drain it before its store is closed.
func (m *OutboundManager) RunAcceptedCommand(run func(context.Context)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.runCtx.Err() != nil {
		return
	}
	m.commandWG.Add(1)
	go func() {
		defer m.commandWG.Done()
		run(m.runCtx)
	}()
}

// Disconnect stops an outbound peer client matching id (by entry id or hubNodeId),
// detaches it from Hub, and removes it from persisted configuration.
func (m *OutboundManager) Disconnect(ctx context.Context, id string) error {
	return m.DisconnectBinding(ctx, id, "")
}

func (m *OutboundManager) DisconnectBinding(_ context.Context, id, bindingID string) error {
	id = strings.TrimSpace(id)
	if id == "" && bindingID == "" {
		return fmt.Errorf("%w: peerId is required", domain.ErrBadRequest)
	}

	m.opMu.Lock()
	defer m.opMu.Unlock()

	// File serialization goes before mutating the live list. An interrupted
	// write therefore leaves both the old binding and its tunnel intact.
	m.persistMu.Lock()
	var saveLocked = true
	defer func() {
		if saveLocked {
			m.persistMu.Unlock()
		}
	}()
	m.mu.Lock()
	idx := -1
	for i, e := range m.entries {
		matchesID := id == "" || entryMatchesIDLocked(e, id)
		matchesBinding := bindingID == "" || domain.PeerBindingID(auth.HashToken(e.cfg.Credential)) == bindingID
		if matchesID && matchesBinding {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("outbound peer %q: %w", id, domain.ErrNotFound)
	}
	target := m.entries[idx]
	targetCfg := target.cfg
	hubNodeID := entryHubNodeIDLocked(target)
	if m.dataDir != "" && !target.ephemeral {
		toPersist := make([]OutboundPeerConfig, 0, len(m.entries)-1)
		for _, entry := range m.entries {
			if entry != target && !entry.ephemeral {
				toPersist = append(toPersist, entry.persistedCfg)
			}
		}
		if err := saveOutboundPeersFile(m.dataDir, toPersist); err != nil {
			m.mu.Unlock()
			return err
		}
	}
	m.entries = append(m.entries[:idx], m.entries[idx+1:]...)
	m.mu.Unlock()
	m.persistMu.Unlock()
	saveLocked = false

	if target.cancel != nil {
		target.cancel()
		<-target.done
	}

	if m.hub != nil && hubNodeID != "" {
		m.hub.DisconnectPeer(hubNodeID)
	}

	if m.dataDir != "" && !target.ephemeral {
		m.removeMatchingLegacyConfig(targetCfg, hubNodeID)
	}

	return nil
}

// List returns the live status of all configured outbound peers.
func (m *OutboundManager) List() []OutboundPeerStatus {
	snaps := m.snapshotEntries()
	out := make([]OutboundPeerStatus, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, statusForEntry(s.cfg, s.client))
	}
	return out
}

// ListOfflineNodeInfos supplies Hub.SetOutboundLister so offline/reconnecting outbound peers
// remain visible in GET /api/nodes.
func (m *OutboundManager) ListOfflineNodeInfos() []domain.NodeInfo {
	snaps := m.snapshotEntries()
	out := make([]domain.NodeInfo, 0, len(snaps))
	for _, s := range snaps {
		hubNodeID := snapshotHubNodeID(s)
		if hubNodeID == "" {
			continue
		}
		info := domain.NodeInfo{
			NodeID:       hubNodeID,
			Role:         domain.NodeRoleHub,
			State:        domain.NodeStateOffline,
			Capabilities: []domain.Capabilities{},
		}
		if s.client != nil {
			if ri := s.client.RemoteNodeInfo(); ri != nil {
				if strings.TrimSpace(ri.Name) != "" {
					info.Name = strings.TrimSpace(ri.Name)
				}
				info.DisplayName = ri.DisplayName
				info.Icon = ri.Icon
				info.Color = ri.Color
				info.Platform = ri.Platform
				if ri.Role != "" {
					info.Role = ri.Role
				}
				info.NodeEpoch = ri.NodeEpoch
				info.SupportsCommandIntake = ri.SupportsCommandIntake
				info.SupportsFirstSendRecovery = ri.SupportsFirstSendRecovery
				info.SupportsGuardedDelivery = ri.SupportsGuardedDelivery
				info.SupportsGuardedResume = ri.SupportsGuardedResume
				info.SupportsProjectDiscovery = ri.SupportsProjectDiscovery
				info.SupportsProjectCloneJobs = ri.SupportsProjectCloneJobs
				info.SupportsServerSnooze = ri.SupportsServerSnooze
				info.SupportsServerSearch = ri.SupportsServerSearch
				info.SupportsNodeSettings = ri.SupportsNodeSettings
				info.SupportsAgySharedPermissions = ri.SupportsAgySharedPermissions
				info.SupportsUpdates = ri.SupportsUpdates
				info.SupportsQuotas = ri.SupportsQuotas
				info.SupportsSessionHandoff = ri.SupportsSessionHandoff
				info.SupportsSessionFork = ri.SupportsSessionFork
				info.SupportsSessionTask = ri.SupportsSessionTask
				info.SupportsSessionReadAPI = ri.SupportsSessionReadAPI
				info.SupportsSubagentSessions = ri.SupportsSubagentSessions
				info.SupportsLiveTurnSettings = ri.SupportsLiveTurnSettings
				info.AutoRenameEnabled = ri.AutoRenameEnabled
				info.NewSessionDefaults = ri.NewSessionDefaults
				info.Workspace = ri.Workspace.Clone()
				if len(ri.Capabilities) > 0 {
					info.Capabilities = append([]domain.Capabilities(nil), ri.Capabilities...)
				}
			}
		}
		if info.Name == "" {
			info.Name = s.cfg.Name
		}
		if info.Name == "" {
			info.Name = s.cfg.HubURL
		}
		if info.Name == "" {
			info.Name = hubNodeID
		}
		out = append(out, info)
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
		if e.cancel != nil {
			e.cancel()
			<-e.done
		}
	}
	m.commandWG.Wait()
	return nil
}

func (m *OutboundManager) snapshotEntries() []entrySnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snaps := make([]entrySnapshot, 0, len(m.entries))
	for _, e := range m.entries {
		snaps = append(snaps, entrySnapshot{
			cfg:    e.cfg,
			client: e.client,
		})
	}
	return snaps
}

func (m *OutboundManager) newEntry(runtimeCfg, persistedCfg OutboundPeerConfig, ephemeral bool) (*outboundEntry, error) {
	entry := &outboundEntry{
		cfg:          runtimeCfg,
		persistedCfg: persistedCfg,
		ephemeral:    ephemeral,
	}
	client, err := m.newClient(runtimeCfg, func(info domain.NodeInfo) {
		m.syncEntryRemoteInfo(entry, info)
	})
	if err != nil {
		return nil, err
	}
	entry.client = client
	return entry, nil
}

func (m *OutboundManager) newClient(cfg OutboundPeerConfig, onRemoteInfo func(domain.NodeInfo)) (*Client, error) {
	client, err := peerHTTPClient(m.dataDir, m.httpClient, cfg.HubURL, cfg.Pin)
	if err != nil {
		return nil, err
	}
	return NewClient(ClientConfig{
		HubURL:            cfg.HubURL,
		Credential:        cfg.Credential,
		ExpectedHubNodeID: cfg.HubNodeID,
		OutboundID:        cfg.ID,
		Engine:            m.engine,
		Hub:               m.hub,
		PeerName:          cfg.Name,
		OnRemoteNodeInfo:  onRemoteInfo,
		HTTPClient:        client,
		BaseBackoff:       m.baseBackoff,
		MaxBackoff:        m.maxBackoff,
		DialTimeout:       m.dialTimeout,
		WriteTimeout:      m.writeTimeout,
		Logger:            m.logger,
	})
}

func (m *OutboundManager) launchEntryLocked(entry *outboundEntry) {
	entryCtx, cancel := context.WithCancel(m.runCtx)
	done := make(chan struct{})
	entry.cancel = cancel
	entry.done = done
	hubURL := entry.cfg.HubURL
	client := entry.client
	go func() {
		defer close(done)
		if err := client.Run(entryCtx); err != nil && !errors.Is(err, context.Canceled) {
			m.logger.Warn("outbound peer client stopped", "hubUrl", hubURL, "error", err)
		}
	}()
}

func (m *OutboundManager) hasEntryLocked(target *outboundEntry) bool {
	for _, e := range m.entries {
		if e == target {
			return true
		}
	}
	return false
}

func (m *OutboundManager) syncEntryRemoteInfo(entry *outboundEntry, info domain.NodeInfo) {
	remoteName := strings.TrimSpace(info.Name)
	remoteNodeID := strings.TrimSpace(info.NodeID)
	if remoteName == "" && remoteNodeID == "" {
		return
	}

	m.mu.Lock()
	if m.closed || !m.hasEntryLocked(entry) {
		m.mu.Unlock()
		return
	}
	persistChanged := false
	if remoteName != "" && entry.cfg.Name != remoteName {
		entry.cfg.Name = remoteName
	}
	if remoteNodeID != "" && entry.cfg.HubNodeID == "" {
		entry.cfg.HubNodeID = remoteNodeID
	}
	if !entry.ephemeral {
		if remoteName != "" && entry.persistedCfg.Name != remoteName {
			entry.persistedCfg.Name = remoteName
			persistChanged = true
		}
		if remoteNodeID != "" && entry.persistedCfg.HubNodeID == "" {
			entry.persistedCfg.HubNodeID = remoteNodeID
			persistChanged = true
		}
	}
	m.mu.Unlock()

	if !persistChanged || m.dataDir == "" {
		return
	}
	if err := m.persistCurrentConfigs(); err != nil {
		m.logger.Warn("persist learned remote hub info", "error", err)
	}
}

func (m *OutboundManager) persistCurrentConfigs() error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil
	}
	toPersist := m.persistedConfigsLocked()
	m.mu.RUnlock()

	return saveOutboundPeersFile(m.dataDir, toPersist)
}

func (m *OutboundManager) persistedConfigsLocked() []OutboundPeerConfig {
	out := make([]OutboundPeerConfig, 0, len(m.entries))
	for _, e := range m.entries {
		if e.ephemeral {
			continue
		}
		out = append(out, e.persistedCfg)
	}
	return out
}

// uncertainJoinError preserves the legacy HTTP error while recording that
// the join may have committed before the response failed.
type uncertainJoinError struct{ error }

func (e uncertainJoinError) Unwrap() error { return e.error }

func IsJoinOutcomeUncertain(err error) bool {
	var uncertain uncertainJoinError
	return errors.As(err, &uncertain)
}

var ErrPeerUnreachable = fmt.Errorf("%w: could not reach peer address", domain.ErrBadRequest)

func peerHTTPClient(dir string, base *http.Client, hubURL, pin string) (*http.Client, error) {
	if pin == "" {
		return base, nil
	}
	return peertls.Client(dir, hubURL, pin)
}

// JoinHub performs the same single-use handshake for CLI and in-app pairing.
func JoinHub(ctx context.Context, dir string, base *http.Client, input ConnectRequest, nodeID string) (auth.PeerJoinResponse, error) {
	cleanHub, err := ValidateHubHTTPURL(input.HubURL)
	if err != nil {
		return auth.PeerJoinResponse{}, err
	}
	token := strings.TrimSpace(input.Token)
	if token == "" {
		return auth.PeerJoinResponse{}, fmt.Errorf("%w: token is required", domain.ErrBadRequest)
	}
	httpClient, err := peerHTTPClient(dir, base, cleanHub, string(input.Pin))
	if err != nil {
		return auth.PeerJoinResponse{}, err
	}
	rawReq, err := json.Marshal(auth.PeerJoinRequest{Token: token, NodeID: nodeID, Name: strings.TrimSpace(input.Name)})
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("marshal join request: %w", err)
	}

	joinEndpoint := cleanHub + "/api/peer/join"
	httpCtx, cancel := context.WithTimeout(ctx, defaultJoinHTTPTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(httpCtx, http.MethodPost, joinEndpoint, bytes.NewReader(rawReq))
	if err != nil {
		return auth.PeerJoinResponse{}, fmt.Errorf("%w: build join request: %w", domain.ErrBadRequest, err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := WithoutRedirects(httpClient).Do(req)
	if err != nil {
		if errors.Is(err, peertls.ErrKeyMismatch) {
			return auth.PeerJoinResponse{}, peertls.ErrKeyMismatch
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return auth.PeerJoinResponse{}, fmt.Errorf("%w: %w", ErrPeerUnreachable, err)
		}
		return auth.PeerJoinResponse{}, uncertainJoinError{fmt.Errorf("%w: reach hub %s: %w", domain.ErrBadRequest, cleanHub, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return auth.PeerJoinResponse{}, uncertainJoinError{fmt.Errorf("read join response: %w", err)}
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		msg := extractHTTPErrorMessage(respBytes)
		if msg == "" {
			msg = resp.Status
		}
		err := mapJoinHTTPError(resp.StatusCode, msg)
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
			err = uncertainJoinError{err}
		}
		return auth.PeerJoinResponse{}, err
	}

	var joinResp auth.PeerJoinResponse
	if err := json.Unmarshal(respBytes, &joinResp); err != nil {
		return auth.PeerJoinResponse{}, uncertainJoinError{fmt.Errorf("decode join response: %w", err)}
	}
	if strings.TrimSpace(joinResp.Credential) == "" || strings.TrimSpace(joinResp.PeerID) == "" {
		return auth.PeerJoinResponse{}, uncertainJoinError{fmt.Errorf("%w: hub returned incomplete peer credentials", domain.ErrBadRequest)}
	}
	return joinResp, nil
}

func (m *OutboundManager) loadPersistedConfigs() ([]OutboundPeerConfig, error) {
	if m.dataDir == "" {
		return nil, nil
	}

	var out []OutboundPeerConfig

	peersPath := filepath.Join(m.dataDir, outboundPeersFile)
	raw, err := os.ReadFile(peersPath)
	if err == nil {
		var data outboundPeersFileData
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, fmt.Errorf("parse %s: %w", peersPath, err)
		}
		out = make([]OutboundPeerConfig, 0, len(data.Peers))
		for _, p := range data.Peers {
			p = normalizeOutboundConfig(p)
			if p.HubURL == "" || p.Credential == "" {
				continue
			}
			ensureOutboundConfigID(&p)
			out = append(out, p)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", peersPath, err)
	}

	legacyPath := filepath.Join(m.dataDir, legacyPeerConfigFile)
	legacyRaw, err := os.ReadFile(legacyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("read %s: %w", legacyPath, err)
	}
	var legacy OutboundPeerConfig
	if err := json.Unmarshal(legacyRaw, &legacy); err != nil {
		return nil, fmt.Errorf("parse %s: %w", legacyPath, err)
	}
	legacy = normalizeOutboundConfig(legacy)
	if legacy.HubURL == "" || legacy.Credential == "" {
		return out, nil
	}
	for i, existing := range out {
		if configsMatchRemote(existing, legacy) {
			// Pairing time belongs to the binding, since updates to unrelated
			// peers can rewrite peers.json after a CLI join. Older files have
			// no timestamp and retain the previous precedence and migration.
			if _, err := resolvePeerConnectURL(existing.HubURL); err != nil || legacy.PairedAt > existing.PairedAt {
				if _, err := resolvePeerConnectURL(legacy.HubURL); err == nil {
					ensureOutboundConfigID(&legacy)
					out[i] = legacy
				}
			}
			return out, nil
		}
	}
	ensureOutboundConfigID(&legacy)
	out = append(out, legacy)
	return out, nil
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
	legacyHubID := strings.TrimSpace(legacy.HubNodeID)
	if (hubNodeID != "" && legacyHubID != "" && legacyHubID == hubNodeID) ||
		(cfg.HubURL != "" && legacyURL != "" && legacyURL == normalizeHubURL(cfg.HubURL)) {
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
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("sync temp peers config: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return fmt.Errorf("rename peers config to %s: %w", target, err)
	}
	cleanup = false
	dir, err := os.Open(dataDir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func statusForEntry(cfg OutboundPeerConfig, client *Client) OutboundPeerStatus {
	online := client != nil && client.IsConnected()
	lastErr := ""
	if client == nil {
		lastErr = "Invalid peer address. Reconnect using HTTPS."
		if cfg.Pin != "" {
			lastErr = "Direct peer identity unavailable. Check the saved key and invitation."
		}
	} else if !online {
		lastErr = client.LastError()
	}
	hubNodeID := cfg.HubNodeID
	name := ""
	if client != nil {
		if ri := client.RemoteNodeInfo(); ri != nil {
			if ri.NodeID != "" {
				hubNodeID = ri.NodeID
			}
			if strings.TrimSpace(ri.Name) != "" {
				name = strings.TrimSpace(ri.Name)
			}
		}
	}
	if name == "" {
		name = cfg.Name
	}
	if name == "" {
		name = cfg.HubURL
	}
	if name == "" {
		name = hubNodeID
	}
	return OutboundPeerStatus{
		BindingID: domain.PeerBindingID(auth.HashToken(cfg.Credential)),
		ID:        cfg.ID,
		PeerID:    cfg.PeerID,
		HubNodeID: hubNodeID,
		Name:      name,
		HubURL:    cfg.HubURL,
		Online:    online,
		LastError: lastErr,
	}
}

func entryHubNodeIDLocked(e *outboundEntry) string {
	if e.client != nil {
		if ri := e.client.RemoteNodeInfo(); ri != nil && ri.NodeID != "" {
			return ri.NodeID
		}
	}
	return e.cfg.HubNodeID
}

func snapshotHubNodeID(s entrySnapshot) string {
	if s.client != nil {
		if ri := s.client.RemoteNodeInfo(); ri != nil && ri.NodeID != "" {
			return ri.NodeID
		}
	}
	return s.cfg.HubNodeID
}

func entryMatchesIDLocked(e *outboundEntry, id string) bool {
	if e.cfg.ID != "" && e.cfg.ID == id {
		return true
	}
	if e.cfg.HubNodeID != "" && e.cfg.HubNodeID == id {
		return true
	}
	if e.client != nil {
		if ri := e.client.RemoteNodeInfo(); ri != nil && ri.NodeID != "" && ri.NodeID == id {
			return true
		}
	}
	return false
}

func matchesOutboundConfigLocked(existing *outboundEntry, next OutboundPeerConfig) bool {
	if next.HubNodeID != "" && entryHubNodeIDLocked(existing) == next.HubNodeID {
		return true
	}
	if next.HubURL != "" && normalizeHubURL(existing.cfg.HubURL) == normalizeHubURL(next.HubURL) {
		return true
	}
	return false
}

func configsMatchRemote(a, b OutboundPeerConfig) bool {
	if a.HubNodeID != "" && b.HubNodeID != "" && a.HubNodeID == b.HubNodeID {
		return true
	}
	if a.HubURL != "" && b.HubURL != "" && normalizeHubURL(a.HubURL) == normalizeHubURL(b.HubURL) {
		return true
	}
	return false
}

func normalizeOutboundConfig(cfg OutboundPeerConfig) OutboundPeerConfig {
	cfg.ID = strings.TrimSpace(cfg.ID)
	cfg.PeerID = strings.TrimSpace(cfg.PeerID)
	cfg.HubNodeID = strings.TrimSpace(cfg.HubNodeID)
	cfg.HubURL = normalizeHubURL(cfg.HubURL)
	cfg.Name = strings.TrimSpace(cfg.Name)
	cfg.Credential = strings.TrimSpace(cfg.Credential)
	return cfg
}

func ensureOutboundConfigID(cfg *OutboundPeerConfig) {
	cfg.ID = strings.TrimSpace(cfg.ID)
	if cfg.ID != "" {
		return
	}
	if cfg.HubNodeID != "" {
		cfg.ID = cfg.HubNodeID
		return
	}
	cfg.ID = uuid.NewString()
}

func normalizeHubURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// WithoutRedirects prevents credential-bearing requests from following redirects
// to another endpoint or a different transport.
func WithoutRedirects(base *http.Client) *http.Client {
	if base == nil {
		base = http.DefaultClient
	}
	clone := *base
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &clone
}

var errInsecurePeerURL = fmt.Errorf("%w: remote peers require HTTPS or WSS", domain.ErrBadRequest)

func validatePeerURL(u *url.URL) error {
	if u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("%w: peer URL requires a host and must not include userinfo, query or fragment", domain.ErrBadRequest)
	}
	if (u.Scheme == "http" || u.Scheme == "ws") && !net.ParseIP(u.Hostname()).IsLoopback() {
		return errInsecurePeerURL
	}
	return nil
}

// ValidateHubHTTPURL validates a base URL before a join or a CLI request.
func ValidateHubHTTPURL(raw string) (string, error) {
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
	if strings.Contains(cleaned, "#") {
		return "", fmt.Errorf("%w: hubUrl must not include a URL fragment", domain.ErrBadRequest)
	}
	if err := validatePeerURL(u); err != nil {
		return "", err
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
