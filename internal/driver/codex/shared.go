package codex

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/driver/transport"
)

type serverKey struct {
	project, mode string
	fingerprint   [32]byte
}

// The driver fixes the binary and argv. Freeze the actual child environment
// and account/config file identities too. Never read or log credential data.
func (d *Driver) compatibleServer(spec domain.LaunchSpec, cfg *transport.Config) (serverKey, bool) {
	switch spec.PermissionMode {
	case "on-request", "untrusted", "read-only", "auto":
	default:
		return serverKey{}, false
	}
	project := effectiveCodexCwd(spec)
	if len(spec.Projects) != 1 || project == spec.WorkspaceDir || project != spec.Projects[0].CanonicalPath {
		return serverKey{}, false
	}
	binary, err := exec.LookPath(cfg.Binary)
	if err != nil || !filepath.IsAbs(binary) {
		return serverKey{}, false
	}
	cfg.Env = transport.ScrubEnv(os.Environ(), cfg.AllowedEnvPrefixes, cfg.ExtraEnv)
	h := sha256.New()
	_, _ = h.Write([]byte(strings.Join(cfg.Env, "\x00")))
	config := d.codexConfigPath()
	for _, p := range []string{binary, config, filepath.Join(filepath.Dir(config), "auth.json"), filepath.Join(project, ".codex", "config.toml")} {
		info, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return serverKey{}, false
		}
		_, _ = fmt.Fprintf(h, "\x00%s:%d:%d", p, info.Size(), info.ModTime().UnixNano())
	}
	return serverKey{project, spec.PermissionMode, [32]byte(h.Sum(nil))}, true
}

// launchMu protects admission, routing and retirement. No driver I/O or
// session callbacks run under the lock. An exiting server cannot admit a
// new member, and remains responsible for its leases until confirmed exit.
type appServer struct {
	driver  *Driver
	key     serverKey
	ready   chan struct{}
	tr      *transport.JsonRpcStdioTransport
	lease   domain.RuntimeLease
	members map[*Session]chan struct{}
	threads map[string]*sharedThread
}

type sharedThread struct {
	owner         *Session
	turn          string
	unsubscribing bool
}

func (d *Driver) startShared(ctx context.Context, key serverKey, cfg transport.Config, s *Session, spawned func(domain.RuntimeLease) error) (domain.DriverSession, error) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.InitTimeout)
	defer cancel()
	for {
		d.launchMu.Lock()
		if !d.shareAppServer {
			d.launchMu.Unlock()
			return d.startDedicated(ctx, cfg, s, spawned)
		}
		server := d.servers[key]
		first := server == nil
		if first {
			server = &appServer{driver: d, key: key, ready: make(chan struct{}), members: make(map[*Session]chan struct{}), threads: make(map[string]*sharedThread)}
			if d.servers == nil {
				d.servers = make(map[serverKey]*appServer)
			}
			d.servers[key] = server
			defer close(server.ready)
		} else {
			select {
			case <-server.ready:
			default:
				d.launchMu.Unlock()
				select {
				case <-server.ready:
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if server.nativeInUseLocked(s.spec.NativeSessionID) {
				d.launchMu.Unlock()
				return nil, fmt.Errorf("%w: native thread already attached", domain.ErrConflict)
			}
			// Don't add users to a server with an unconfirmed unload.
			// Keep its native IDs reserved until that thread actually closes.
			for member := range server.members {
				if member.isClosing() {
					d.launchMu.Unlock()
					return d.startDedicated(ctx, cfg, s, spawned)
				}
			}
		}
		s.server = server
		s.calls, s.cancelCalls = context.WithCancel(context.Background())
		server.members[s] = make(chan struct{})
		d.launchMu.Unlock()

		var err error
		if first {
			cfg.Dir = key.project
			cfg.OnSpawned = func(lease domain.RuntimeLease) error {
				server.lease = lease
				if spawned != nil {
					return spawned(lease)
				}
				return nil
			}
			cfg.AbortPartialFrame = discardCodexFrame
			cfg.OnNotification = server.notify
			cfg.OnServerRequest = server.request
			cfg.OnExit = server.exit
			tr, startErr := transport.Start(ctx, cfg)
			d.launchMu.Lock()
			server.tr = tr
			if startErr != nil {
				server.forgetLocked()
			}
			d.launchMu.Unlock()
			if tr == nil {
				return nil, startErr
			}
			s.tr.Store(tr)
			if startErr != nil {
				return s, startErr
			}
			err = d.initialize(ctx, tr)
		} else {
			s.tr.Store(server.tr)
			if spawned != nil {
				lease := server.lease
				lease.SessionID, lease.LaunchAttemptID = s.spec.SessionID, s.spec.LaunchAttemptID
				err = spawned(lease)
			}
		}
		if err == nil {
			err = openThread(ctx, server.tr, s, s.spec)
		}
		if err == nil {
			return s, nil
		}
		closeCtx, cancelClose := context.WithTimeout(context.Background(), d.cfg.CloseGrace+time.Second)
		defer cancelClose()
		if closeErr := s.Close(closeCtx); closeErr != nil {
			return s, fmt.Errorf("codex attach (%w); %w: %w", err, domain.ErrCloseFailed, closeErr)
		}
		return nil, err
	}
}

// Codex skips malformed JSON lines but closes on invalid UTF-8. Finish
// any split rune with padding (never more user data), then force a parse
// error even if the only missing byte was the newline.
func discardCodexFrame(prefix []byte) []byte {
	i := len(prefix) - 1
	for i > 0 && !utf8.RuneStart(prefix[i]) {
		i--
	}
	var tail [utf8.UTFMax]byte
	n := copy(tail[:], prefix[i:])
	end := n
	for end < len(tail) && !utf8.FullRune(tail[:end]) {
		tail[end] = 0x80
		if end == 1 && (tail[0] == 0xe0 || tail[0] == 0xf0) {
			tail[end] = 0xa0
		}
		end++
	}
	return append(tail[n:end], 0, '\n')
}

// Reserve native IDs before thread/resume writes. Two overlapping opens
// have no registered thread until the first RPC returns.
func (a *appServer) nativeInUseLocked(id string) bool {
	if id == "" {
		return false
	}
	if a.threads[id] != nil {
		return true
	}
	for s := range a.members {
		if s.spec.NativeSessionID == id {
			return true
		}
	}
	return false
}

// If the caller cancels after a complete frame the server may still create
// a thread. Keep the lease until we can unsubscribe it or observe process exit.
func (s *Session) callOpen(ctx context.Context, tr *transport.JsonRpcStdioTransport, method string, params any) transport.CallResult {
	a := s.server
	if a == nil {
		return tr.Call(ctx, method, params, nil)
	}
	pending, written, err := tr.CallAsyncGuarded(ctx, method, params, domain.DeliveryGuard{})
	if err != nil {
		return transport.CallResult{Written: written, Err: err}
	}
	a.driver.launchMu.Lock()
	s.openPending = true
	a.driver.launchMu.Unlock()
	settle := func(res transport.CallResult) {
		if res.Err == nil {
			// Establish ownership before decoding optional metadata. A malformed
			// model field does not mean the server failed to load the thread.
			var opened struct {
				Thread struct {
					ID string `json:"id"`
				} `json:"thread"`
			}
			if json.Unmarshal(res.Result, &opened) != nil {
				return
			}
			id := opened.Thread.ID
			if id == "" && method == "thread/resume" {
				id = s.spec.NativeSessionID
			}
			if !a.claim(s, id) {
				return
			}
		} else if res.RPCError == nil {
			return
		}
		a.driver.launchMu.Lock()
		s.openPending = false
		if res.RPCError != nil && s.isClosing() && a.members[s] != nil {
			a.detachLocked(s)
		}
		a.driver.launchMu.Unlock()
	}
	res, observing := pending.WaitOrObserve(ctx, tr.Done(), s.lateResponseTimeout(), settle)
	if !observing {
		settle(res)
	}
	return res
}

func (a *appServer) forgetLocked() {
	if a.driver.servers[a.key] == a {
		delete(a.driver.servers, a.key)
	}
}

func (a *appServer) exit(err error) {
	a.driver.launchMu.Lock()
	a.forgetLocked()
	members := a.members
	a.members = nil
	clear(a.threads)
	a.driver.launchMu.Unlock()
	for s, done := range members {
		close(done)
		go s.handleProcessExit(err)
	}
}

func (a *appServer) claim(s *Session, id string) bool {
	a.driver.launchMu.Lock()
	defer a.driver.launchMu.Unlock()
	if id == "" || a.members[s] == nil {
		return false
	}
	if existing := a.threads[id]; existing != nil {
		return existing.owner == s
	}
	t := &sharedThread{owner: s}
	a.threads[id] = t
	if s.isClosing() {
		a.unsubscribeLocked(id, t)
	}
	return true
}

func (s *Session) isClosing() bool {
	select {
	case <-s.closeCh:
		return true
	default:
		return false
	}
}

func (a *appServer) notify(method string, params json.RawMessage) {
	var n struct {
		ThreadID string     `json:"threadId"`
		Thread   threadWire `json:"thread"`
		Turn     turnWire   `json:"turn"`
	}
	if json.Unmarshal(params, &n) != nil {
		return
	}
	if method == "thread/started" {
		if n.Thread.ParentThreadID == nil {
			return
		}
		n.ThreadID = *n.Thread.ParentThreadID
	}
	a.driver.launchMu.Lock()
	if method == "account/updated" {
		a.forgetLocked()
	}
	t := a.threads[n.ThreadID]
	if t == nil {
		a.driver.launchMu.Unlock()
		return
	}
	switch method {
	case "turn/started":
		t.turn = n.Turn.ID
	case "turn/completed":
		if t.turn == n.Turn.ID {
			t.turn = ""
		}
	}
	a.driver.launchMu.Unlock()
	t.owner.handleNotification(method, params)
	// A turn can start after Close has already tried to interrupt it.
	if method == "turn/started" && t.owner.isClosing() && n.Turn.ID != "" {
		go a.interrupt(n.ThreadID, t, n.Turn.ID)
	}
	if method == "thread/closed" {
		a.unloaded(n.ThreadID, t)
	}
}

// Unknown native requests must never hit the dedicated driver's root fallback.
// Server request IDs belong to the connection, even across different threads.
func (a *appServer) request(req transport.IncomingRequest) {
	var hint serverRequestThreadHint
	_ = json.Unmarshal(req.Params, &hint)
	a.driver.launchMu.RLock()
	tr := a.tr
	t := a.threads[hint.ThreadID]
	for s := range a.members {
		s.eventMu.Lock()
		if _, duplicate := s.pendingByRPCID[req.IDKey]; duplicate {
			// Revoke queued answers synchronously with the guarded write.
			canceled := s.abortPendingDialogsLocked()
			s.eventMu.Unlock()
			a.driver.launchMu.RUnlock()
			go func() { _ = tr.Close(context.Background()) }()
			if s.sink != nil {
				for _, id := range canceled {
					_ = s.sink.OnDialogCancel(context.Background(), id)
				}
			}
			return
		}
		s.eventMu.Unlock()
	}
	a.driver.launchMu.RUnlock()
	if t != nil && !t.owner.isClosing() {
		t.owner.handleServerRequest(req)
	} else if tr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = tr.RespondError(ctx, req.RawID, -32000, "Unknown or closing thread", nil)
	}
}

func (a *appServer) release(ctx context.Context, s *Session) error {
	a.driver.launchMu.Lock()
	done := a.members[s]
	if done == nil {
		a.driver.launchMu.Unlock()
		return nil
	}
	last := true
	for other := range a.members {
		if !other.isClosing() {
			last = false
			break
		}
	}
	if last {
		a.forgetLocked()
		a.driver.launchMu.Unlock()
		return a.tr.Close(ctx)
	}
	found := false
	for id, t := range a.threads {
		if t.owner == s {
			found = true
			a.unsubscribeLocked(id, t)
		}
	}
	if !found && !s.openPending {
		a.detachLocked(s)
	}
	a.driver.launchMu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *appServer) unsubscribeLocked(id string, t *sharedThread) {
	if !t.unsubscribing {
		t.unsubscribing = true
		go a.unsubscribe(id, t, t.turn)
	}
}

func (a *appServer) interrupt(id string, t *sharedThread, turn string) {
	ctx, cancel := context.WithTimeout(context.Background(), a.driver.cfg.InterruptTimeout)
	defer cancel()
	if id == t.owner.NativeSessionID() {
		if err := t.owner.StopTurn(ctx); err == nil {
			return
		}
	}
	if turn != "" {
		_ = a.tr.Call(ctx, "turn/interrupt", turnInterruptParams{ThreadID: id, TurnID: turn}, func() error {
			a.driver.launchMu.RLock()
			defer a.driver.launchMu.RUnlock()
			if a.threads[id] != t || t.turn != turn {
				return transport.ErrTransportClosed
			}
			return nil
		})
	}
}

func (a *appServer) unsubscribe(id string, t *sharedThread, turn string) {
	defer func() {
		a.driver.launchMu.Lock()
		t.unsubscribing = false
		a.driver.launchMu.Unlock()
	}()
	a.interrupt(id, t, turn)
	ctx, cancel := context.WithTimeout(context.Background(), a.driver.cfg.InterruptTimeout)
	defer cancel()
	res := a.tr.Call(ctx, "thread/unsubscribe", map[string]string{"threadId": id}, func() error {
		a.driver.launchMu.RLock()
		defer a.driver.launchMu.RUnlock()
		if a.threads[id] != t {
			return transport.ErrTransportClosed
		}
		return nil
	})
	var response struct {
		Status string `json:"status"`
	}
	// "unsubscribed" acknowledges the request, not the end of execution.
	// Wait for thread/closed unless the thread is already gone.
	if res.Err == nil && json.Unmarshal(res.Result, &response) == nil && response.Status == "notLoaded" {
		a.unloaded(id, t)
	}
}

func (a *appServer) unloaded(id string, t *sharedThread) {
	a.driver.launchMu.Lock()
	defer a.driver.launchMu.Unlock()
	if a.threads[id] != t {
		return
	}
	delete(a.threads, id)
	s := t.owner
	if !s.isClosing() {
		if id == s.NativeSessionID() {
			s.triggerBackgroundClose(errors.New("codex unloaded active thread"))
		}
		return
	}
	for _, other := range a.threads {
		if other.owner == s {
			return
		}
	}
	a.detachLocked(s)
}

func (a *appServer) detachLocked(s *Session) {
	close(a.members[s])
	delete(a.members, s)
	go s.handleProcessExit(nil)
}
