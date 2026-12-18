package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

const (
	fileStreamChunkBytes   = 512 << 10 // 512 KiB per binary frame
	fileStreamWindowChunks = 4         // 2 MiB max in-flight per stream
	fileStreamCreditBatch  = 2
)

type streamReadyPayload struct {
	Grant    int             `json:"grant,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type streamCreditPayload struct {
	Grant int `json:"grant"`
}

type fileStreamMeta struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	MimeType  string `json:"mimeType,omitempty"`
	SizeBytes int64  `json:"sizeBytes"`
}

type uploadStreamMeta struct {
	Attachment domain.AttachmentRef `json:"attachment"`
}

type streamReadyResult struct {
	ready        streamReadyPayload
	err          error
	disconnected bool
}

type streamCloseResult struct {
	payload      json.RawMessage
	err          error
	disconnected bool
}

// streamInbox receives binary chunks paced by credit grants without ever
// blocking the WebSocket read loop, and exposes them as an io.ReadCloser.
type streamInbox struct {
	id         string
	sendCredit func(grant int)
	sendClose  func(err error)
	onDone     func()

	chunks     chan []byte
	remoteDone chan struct{}
	localAbort chan struct{}

	mu           sync.Mutex
	outstanding  int
	consumed     int
	cur          []byte
	remoteClosed bool
	remoteErr    error
	localClosed  bool
	localErr     error
	doneOnce     sync.Once
}

func newStreamInbox(id string, initialCredits int, sendCredit func(grant int), sendClose func(err error), onDone func()) *streamInbox {
	return &streamInbox{
		id:          id,
		sendCredit:  sendCredit,
		sendClose:   sendClose,
		onDone:      onDone,
		chunks:      make(chan []byte, fileStreamWindowChunks),
		remoteDone:  make(chan struct{}),
		localAbort:  make(chan struct{}),
		outstanding: initialCredits,
	}
}

func (s *streamInbox) finishCleanup() {
	s.doneOnce.Do(func() {
		if s.onDone != nil {
			s.onDone()
		}
	})
}

func (s *streamInbox) deliverData(chunk []byte) bool {
	s.mu.Lock()
	if s.localClosed || s.remoteClosed {
		s.mu.Unlock()
		return false
	}
	if s.outstanding <= 0 {
		err := errors.New("peer stream exceeded credit window")
		s.remoteClosed = true
		s.remoteErr = err
		close(s.remoteDone)
		s.mu.Unlock()
		s.finishCleanup()
		if s.sendClose != nil {
			s.sendClose(err)
		}
		return false
	}
	s.outstanding--
	s.mu.Unlock()

	select {
	case s.chunks <- chunk:
		return true
	default:
		s.mu.Lock()
		if !s.remoteClosed {
			s.remoteClosed = true
			s.remoteErr = errors.New("peer stream buffer overflow")
			close(s.remoteDone)
		}
		s.mu.Unlock()
		s.finishCleanup()
		if s.sendClose != nil {
			s.sendClose(errors.New("peer stream buffer overflow"))
		}
		return false
	}
}

func (s *streamInbox) deliverClose(err error) {
	s.mu.Lock()
	if s.remoteClosed {
		s.mu.Unlock()
		return
	}
	s.remoteClosed = true
	s.remoteErr = err
	close(s.remoteDone)
	s.mu.Unlock()
}

func (s *streamInbox) abort(err error) {
	s.mu.Lock()
	if s.localClosed {
		s.mu.Unlock()
		return
	}
	s.localClosed = true
	s.localErr = err
	close(s.localAbort)
	s.mu.Unlock()
	s.finishCleanup()
}

func (s *streamInbox) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if len(s.cur) > 0 {
			n := copy(p, s.cur)
			s.cur = s.cur[n:]
			return n, nil
		}

		var chunk []byte
		select {
		case chunk = <-s.chunks:
		default:
			select {
			case chunk = <-s.chunks:
			case <-s.localAbort:
				s.mu.Lock()
				err := s.localErr
				s.mu.Unlock()
				if err == nil {
					err = io.ErrClosedPipe
				}
				return 0, err
			case <-s.remoteDone:
				select {
				case chunk = <-s.chunks:
				default:
					s.finishCleanup()
					s.mu.Lock()
					err := s.remoteErr
					s.mu.Unlock()
					if err != nil {
						return 0, err
					}
					return 0, io.EOF
				}
			}
		}

		grant := 0
		s.mu.Lock()
		s.consumed++
		if !s.localClosed && !s.remoteClosed && s.consumed >= fileStreamCreditBatch {
			grant = s.consumed
			s.consumed = 0
			s.outstanding += grant
		}
		s.mu.Unlock()
		if grant > 0 && s.sendCredit != nil {
			s.sendCredit(grant)
		}

		if len(chunk) == 0 {
			continue
		}
		n := copy(p, chunk)
		if n < len(chunk) {
			s.cur = chunk[n:]
		}
		return n, nil
	}
}

func (s *streamInbox) Close() error {
	s.mu.Lock()
	if s.localClosed {
		s.mu.Unlock()
		return nil
	}
	wasRemoteClosed := s.remoteClosed
	s.localClosed = true
	s.localErr = io.ErrClosedPipe
	close(s.localAbort)
	s.mu.Unlock()

	s.finishCleanup()
	if !wasRemoteClosed && s.sendClose != nil {
		s.sendClose(context.Canceled)
	}
	return nil
}

type readAborter interface {
	AbortRead(error)
}

func readerAborter(r io.Reader) func(error) {
	if r == nil {
		return nil
	}
	if aborter, ok := r.(readAborter); ok {
		return aborter.AbortRead
	}
	if pipe, ok := r.(interface{ CloseWithError(error) error }); ok {
		return func(err error) {
			_ = pipe.CloseWithError(err)
		}
	}
	return nil
}

// streamOutbox paces outgoing binary chunks according to receiver credits.
type streamOutbox struct {
	id          string
	mu          sync.Mutex
	credits     int
	aborted     bool
	abortErr    error
	pumping     bool
	creditWake  chan struct{}
	abortCh     chan struct{}
	onAbort     func(error)
	onAbortOnce sync.Once
}

func newStreamOutbox(id string, initialCredits int, onAbort func(error)) *streamOutbox {
	return &streamOutbox{
		id:         id,
		credits:    initialCredits,
		creditWake: make(chan struct{}, 1),
		abortCh:    make(chan struct{}),
		onAbort:    onAbort,
	}
}

func (s *streamOutbox) triggerAbort(err error) {
	if s.onAbort == nil {
		return
	}
	if err == nil {
		err = context.Canceled
	}
	s.onAbortOnce.Do(func() {
		s.onAbort(err)
	})
}

func (s *streamOutbox) grantCredits(n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		return
	}
	s.credits += n
	s.mu.Unlock()
	select {
	case s.creditWake <- struct{}{}:
	default:
	}
}

func (s *streamOutbox) abort(err error) {
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		return
	}
	s.aborted = true
	s.abortErr = err
	shouldTrigger := s.pumping
	close(s.abortCh)
	s.mu.Unlock()
	if shouldTrigger {
		s.triggerAbort(err)
	}
}

func (s *streamOutbox) checkAborted(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	aborted := s.aborted
	err := s.abortErr
	s.mu.Unlock()
	if aborted {
		if err == nil {
			return context.Canceled
		}
		return err
	}
	return nil
}

func (s *streamOutbox) takeCredit(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		if s.aborted {
			err := s.abortErr
			s.mu.Unlock()
			if err == nil {
				return context.Canceled
			}
			return err
		}
		if s.credits > 0 {
			s.credits--
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()

		select {
		case <-s.creditWake:
		case <-s.abortCh:
			s.mu.Lock()
			err := s.abortErr
			s.mu.Unlock()
			if err == nil {
				return context.Canceled
			}
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (s *streamOutbox) pump(ctx context.Context, r io.Reader, writeChunk func(context.Context, []byte) error) (int64, error) {
	s.mu.Lock()
	if s.aborted {
		err := s.abortErr
		s.mu.Unlock()
		if err == nil {
			return 0, context.Canceled
		}
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		s.mu.Unlock()
		return 0, err
	}
	s.pumping = true
	s.mu.Unlock()

	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		shouldTrigger := s.pumping
		s.mu.Unlock()
		if shouldTrigger {
			s.triggerAbort(ctx.Err())
		}
	})
	defer func() {
		s.mu.Lock()
		s.pumping = false
		s.mu.Unlock()
		stop()
	}()

	buf := make([]byte, fileStreamChunkBytes)
	var total int64
	for {
		if err := s.checkAborted(ctx); err != nil {
			return total, err
		}
		n, readErr := r.Read(buf)
		if n > 0 {
			if err := s.takeCredit(ctx); err != nil {
				return total, err
			}
			if err := writeChunk(ctx, buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			if err := s.checkAborted(ctx); err != nil {
				return total, err
			}
			return total, readErr
		}
	}
}

type peerCallerStream struct {
	id      string
	readyCh chan streamReadyResult
	finalCh chan streamCloseResult
	inbox   *streamInbox
	outbox  *streamOutbox

	mu        sync.Mutex
	readyDone bool
	finalDone bool
}

func (s *peerCallerStream) deliverReady(ready streamReadyPayload) {
	s.mu.Lock()
	if s.readyDone {
		s.mu.Unlock()
		return
	}
	s.readyDone = true
	s.mu.Unlock()
	s.readyCh <- streamReadyResult{ready: ready}
}

func (s *peerCallerStream) deliverClose(payload json.RawMessage, err error, disconnected bool) {
	s.mu.Lock()
	sendReady := !s.readyDone
	s.readyDone = true
	sendFinal := !s.finalDone
	s.finalDone = true
	s.mu.Unlock()

	if sendReady {
		readyErr := err
		if readyErr == nil && !disconnected {
			readyErr = domain.ErrPeerUncertain
		}
		s.readyCh <- streamReadyResult{err: readyErr, disconnected: disconnected}
	}
	if sendFinal {
		s.finalCh <- streamCloseResult{payload: payload, err: err, disconnected: disconnected}
	}
	if s.inbox != nil {
		if disconnected {
			s.inbox.abort(domain.ErrPeerUncertain)
		} else {
			s.inbox.deliverClose(err)
		}
	}
	if s.outbox != nil {
		abortErr := err
		if disconnected {
			abortErr = domain.ErrPeerUncertain
		} else if abortErr == nil {
			abortErr = io.EOF
		}
		s.outbox.abort(abortErr)
	}
}

type responderStream struct {
	id     string
	cancel context.CancelFunc

	mu       sync.Mutex
	inbox    *streamInbox
	outbox   *streamOutbox
	closed   bool
	closeErr error
}

func (rs *responderStream) isClosed() bool {
	rs.mu.Lock()
	closed := rs.closed
	rs.mu.Unlock()
	return closed
}

func (rs *responderStream) attachOutbox(outbox *streamOutbox) bool {
	rs.mu.Lock()
	if rs.closed {
		closeErr := rs.closeErr
		rs.mu.Unlock()
		outbox.abort(closeErr)
		return false
	}
	rs.outbox = outbox
	rs.mu.Unlock()
	return true
}

func (rs *responderStream) attachInbox(inbox *streamInbox) bool {
	rs.mu.Lock()
	if rs.closed {
		rs.mu.Unlock()
		return false
	}
	rs.inbox = inbox
	rs.mu.Unlock()
	return true
}

func (rs *responderStream) deliverCredit(grant int) {
	rs.mu.Lock()
	outbox := rs.outbox
	rs.mu.Unlock()
	if outbox != nil {
		outbox.grantCredits(grant)
	}
}

func (rs *responderStream) deliverData(chunk []byte) {
	rs.mu.Lock()
	inbox := rs.inbox
	rs.mu.Unlock()
	if inbox != nil {
		inbox.deliverData(chunk)
	}
}

func (rs *responderStream) deliverClose(err error) bool {
	rs.mu.Lock()
	if rs.closed {
		rs.mu.Unlock()
		return false
	}
	rs.closed = true
	rs.closeErr = err
	inbox := rs.inbox
	outbox := rs.outbox
	rs.mu.Unlock()

	if inbox != nil {
		inbox.deliverClose(err)
		return false
	}
	if outbox != nil {
		outbox.abort(err)
		rs.cancel()
		return true
	}
	// Pre-attach early cancel before serve* attached inbox/outbox: cancel context
	// immediately so OpenFileContent/OpenUploadContent/git subprocesses abort.
	rs.cancel()
	return true
}

func (rs *responderStream) abortAll(err error) {
	rs.mu.Lock()
	rs.closed = true
	rs.closeErr = err
	inbox := rs.inbox
	outbox := rs.outbox
	rs.mu.Unlock()

	rs.cancel()
	if inbox != nil {
		inbox.abort(err)
	}
	if outbox != nil {
		outbox.abort(err)
	}
}

type boundedCountingReader struct {
	r     io.Reader
	limit int64
	read  int64
}

func (b *boundedCountingReader) Read(p []byte) (int, error) {
	if b.limit > 0 && b.read >= b.limit {
		var probe [1]byte
		n, err := b.r.Read(probe[:])
		if n > 0 {
			return 0, domain.ErrPayloadTooLarge
		}
		if err != nil {
			return 0, err
		}
		return 0, nil
	}
	if b.limit > 0 {
		remaining := b.limit - b.read
		if int64(len(p)) > remaining+1 {
			p = p[:remaining+1]
		}
	}
	n, err := b.r.Read(p)
	if n > 0 {
		if b.limit > 0 && b.read+int64(n) > b.limit {
			return 0, domain.ErrPayloadTooLarge
		}
		b.read += int64(n)
	}
	return n, err
}

func (pc *peerConn) registerCallerStream(s *peerCallerStream) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.closed {
		return false
	}
	pc.activeStreams[s.id] = s
	return true
}

func (pc *peerConn) removeCallerStream(id string) {
	pc.mu.Lock()
	delete(pc.activeStreams, id)
	pc.mu.Unlock()
}

func (pc *peerConn) getCallerStream(id string) *peerCallerStream {
	pc.mu.Lock()
	s := pc.activeStreams[id]
	pc.mu.Unlock()
	return s
}

func (pc *peerConn) writeStreamData(ctx context.Context, streamID string, chunk []byte) error {
	frame, err := encodeBinaryFrame(binaryHeader{
		Envelope: Envelope{Type: FrameStreamData, ID: streamID},
	}, chunk)
	if err != nil {
		return err
	}
	sent, err := pc.writeFrame(ctx, websocket.MessageBinary, frame)
	if err != nil {
		if !sent {
			return domain.ErrNodeOffline
		}
		return domain.ErrPeerUncertain
	}
	return nil
}

func (pc *peerConn) writeStreamCreditAsync(streamID string, grant int) {
	if grant <= 0 || pc.isClosed() {
		return
	}
	raw, err := marshalPayload(streamCreditPayload{Grant: grant})
	if err != nil {
		return
	}
	go func() {
		_ = pc.writeEnvelope(pc.ctx, Envelope{
			Type:    FrameStreamCredit,
			ID:      streamID,
			Payload: raw,
		})
	}()
}

func (pc *peerConn) writeStreamCloseAsync(streamID string, closeErr error) {
	if pc.isClosed() {
		return
	}
	env := Envelope{
		Type:  FrameStreamClose,
		ID:    streamID,
		Error: encodeRPCError(closeErr),
	}
	go func() {
		_ = pc.writeEnvelope(pc.ctx, env)
	}()
}

func (pc *peerConn) handleStreamFrame(env Envelope) bool {
	s := pc.getCallerStream(env.ID)
	if s == nil {
		return false
	}
	switch env.Type {
	case FrameStreamReady:
		var ready streamReadyPayload
		if len(env.Payload) > 0 && json.Unmarshal(env.Payload, &ready) != nil {
			pc.removeCallerStream(env.ID)
			s.deliverClose(nil, domain.ErrPeerUncertain, false)
			return true
		}
		s.deliverReady(ready)
		return true

	case FrameStreamCredit:
		if s.outbox != nil {
			var credit streamCreditPayload
			if json.Unmarshal(env.Payload, &credit) == nil {
				s.outbox.grantCredits(credit.Grant)
			}
		}
		return true

	case FrameStreamClose:
		pc.removeCallerStream(env.ID)
		s.deliverClose(env.Payload, decodeRPCError(env.Error), false)
		return true

	default:
		return false
	}
}

func (pc *peerConn) handleBinaryStreamData(header binaryHeader, data []byte) bool {
	s := pc.getCallerStream(header.ID)
	if s == nil {
		return false
	}
	if s.inbox != nil {
		s.inbox.deliverData(data)
	}
	return true
}

// OpenFileContent opens an authorized file on a remote peer node for unlimited
// streaming reads over the multiplexed peer tunnel.
func (h *Hub) OpenFileContent(ctx context.Context, nodeID, sessionID, reqPath, ref string) (domain.FileStream, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(reqPath) == "" {
		return domain.FileStream{}, fmt.Errorf("%w: sessionId and path are required", domain.ErrBadRequest)
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.FileStream{}, domain.ErrNodeOffline
	}
	if !pc.fileStreams {
		return domain.FileStream{}, domain.ErrUnsupportedCapability
	}
	metaRaw, reader, err := h.openDownloadStream(ctx, pc, MethodReadFileContent, readFileReq{
		SessionID: sessionID,
		ReqPath:   reqPath,
		Ref:       strings.TrimSpace(ref),
	})
	if err != nil {
		return domain.FileStream{}, err
	}
	var meta fileStreamMeta
	if len(metaRaw) == 0 || json.Unmarshal(metaRaw, &meta) != nil || meta.Name == "" {
		_ = reader.Close()
		return domain.FileStream{}, domain.ErrPeerUncertain
	}
	return domain.FileStream{
		Name:      meta.Name,
		Path:      meta.Path,
		MimeType:  meta.MimeType,
		SizeBytes: meta.SizeBytes,
		Reader:    reader,
	}, nil
}

// OpenUploadContent streams a verified session attachment from a remote peer node.
// Falls back to legacy ReadUploadContent RPC when the remote peer has not negotiated fileStreams.
func (h *Hub) OpenUploadContent(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, io.ReadCloser, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AttachmentRef{}, nil, domain.ErrNodeOffline
	}
	if !pc.fileStreams {
		att, data, err := h.ReadUploadContent(ctx, nodeID, sessionID, attachmentID)
		if err != nil {
			return domain.AttachmentRef{}, nil, err
		}
		return att, io.NopCloser(bytes.NewReader(data)), nil
	}
	metaRaw, reader, err := h.openDownloadStream(ctx, pc, MethodReadUploadContent, getUploadReq{
		SessionID:    sessionID,
		AttachmentID: attachmentID,
	})
	if err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	var meta uploadStreamMeta
	if len(metaRaw) == 0 || json.Unmarshal(metaRaw, &meta) != nil {
		_ = reader.Close()
		return domain.AttachmentRef{}, nil, domain.ErrPeerUncertain
	}
	if err := meta.Attachment.ValidateUploadRef(attachmentID, nil); err != nil {
		_ = reader.Close()
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: %w", domain.ErrPeerUncertain, err)
	}
	return meta.Attachment, reader, nil
}

func (h *Hub) openDownloadStream(
	ctx context.Context,
	pc *peerConn,
	method string,
	reqPayload any,
) (json.RawMessage, io.ReadCloser, error) {
	payload, err := marshalPayload(reqPayload)
	if err != nil {
		return nil, nil, err
	}
	streamID := uuid.NewString()
	inbox := newStreamInbox(
		streamID,
		fileStreamWindowChunks,
		func(grant int) { pc.writeStreamCreditAsync(streamID, grant) },
		func(closeErr error) { pc.writeStreamCloseAsync(streamID, closeErr) },
		func() { pc.removeCallerStream(streamID) },
	)
	cs := &peerCallerStream{
		id:      streamID,
		readyCh: make(chan streamReadyResult, 1),
		finalCh: make(chan streamCloseResult, 1),
		inbox:   inbox,
	}
	if !pc.registerCallerStream(cs) {
		return nil, nil, domain.ErrNodeOffline
	}

	sent, err := pc.writeChecked(ctx, Envelope{
		Type:    FrameStreamOpen,
		ID:      streamID,
		Method:  method,
		Payload: payload,
	})
	if err != nil {
		pc.removeCallerStream(streamID)
		if !sent {
			return nil, nil, domain.ErrNodeOffline
		}
		return nil, nil, domain.ErrPeerUncertain
	}

	waitCtx, cancel := context.WithTimeout(ctx, h.rpcTimeout)
	defer cancel()

	select {
	case res := <-cs.readyCh:
		if res.disconnected {
			return nil, nil, domain.ErrPeerUncertain
		}
		if res.err != nil {
			return nil, nil, res.err
		}
		return res.ready.Metadata, inbox, nil
	case <-waitCtx.Done():
		_ = inbox.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, domain.ErrPeerUncertain
	}
}

func (h *Hub) streamUploadToPeer(
	ctx context.Context,
	pc *peerConn,
	method string,
	reqPayload any,
	content io.Reader,
	respOut any,
) (int64, error) {
	if content == nil {
		return 0, fmt.Errorf("%w: upload content is required", domain.ErrBadRequest)
	}
	payload, err := marshalPayload(reqPayload)
	if err != nil {
		return 0, err
	}

	streamID := uuid.NewString()
	outbox := newStreamOutbox(streamID, 0, readerAborter(content))
	cs := &peerCallerStream{
		id:      streamID,
		readyCh: make(chan streamReadyResult, 1),
		finalCh: make(chan streamCloseResult, 1),
		outbox:  outbox,
	}
	if !pc.registerCallerStream(cs) {
		return 0, domain.ErrNodeOffline
	}
	defer pc.removeCallerStream(streamID)

	sent, err := pc.writeChecked(ctx, Envelope{
		Type:    FrameStreamOpen,
		ID:      streamID,
		Method:  method,
		Payload: payload,
	})
	if err != nil {
		if !sent {
			return 0, domain.ErrNodeOffline
		}
		return 0, domain.ErrPeerUncertain
	}

	readyCtx, cancelReady := context.WithTimeout(ctx, h.rpcTimeout)
	select {
	case res := <-cs.readyCh:
		cancelReady()
		if res.disconnected {
			return 0, domain.ErrPeerUncertain
		}
		if res.err != nil {
			return 0, res.err
		}
		grant := res.ready.Grant
		if grant <= 0 {
			grant = fileStreamWindowChunks
		}
		outbox.grantCredits(grant)
	case <-readyCtx.Done():
		cancelReady()
		pc.writeStreamCloseAsync(streamID, context.Canceled)
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, domain.ErrPeerUncertain
	}

	counter := &boundedCountingReader{r: content, limit: h.maxUploadBytes}
	written, pumpErr := outbox.pump(ctx, counter, func(wCtx context.Context, chunk []byte) error {
		return pc.writeStreamData(wCtx, streamID, chunk)
	})
	if pumpErr != nil {
		// Check if the peer already sent an authoritative error (e.g. image > 10 MiB)
		// that caused outbox.abort.
		select {
		case finalRes := <-cs.finalCh:
			if finalRes.disconnected {
				return written, domain.ErrPeerUncertain
			}
			if finalRes.err != nil {
				return written, finalRes.err
			}
		default:
		}
		pc.writeStreamCloseAsync(streamID, pumpErr)
		if errors.Is(pumpErr, domain.ErrPayloadTooLarge) {
			return written, domain.ErrPayloadTooLarge
		}
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
		if errors.Is(pumpErr, domain.ErrNodeOffline) || errors.Is(pumpErr, domain.ErrPeerUncertain) {
			return written, domain.ErrPeerUncertain
		}
		return written, fmt.Errorf("%w: read upload: %w", domain.ErrBadRequest, pumpErr)
	}

	// Signal clean EOF to the remote peer and wait for its persisted receipt.
	if _, err := pc.writeChecked(ctx, Envelope{
		Type: FrameStreamClose,
		ID:   streamID,
	}); err != nil {
		return written, domain.ErrPeerUncertain
	}

	finalCtx, cancelFinal := context.WithTimeout(ctx, h.rpcTimeout)
	defer cancelFinal()
	select {
	case res := <-cs.finalCh:
		if res.disconnected {
			return written, domain.ErrPeerUncertain
		}
		if res.err != nil {
			return written, res.err
		}
		if respOut != nil {
			if len(res.payload) == 0 {
				return written, fmt.Errorf("%w: empty stream response for %s", domain.ErrPeerUncertain, method)
			}
			if err := json.Unmarshal(res.payload, respOut); err != nil {
				return written, fmt.Errorf("%w: decode stream response %s: %w", domain.ErrPeerUncertain, method, err)
			}
		}
		return written, nil
	case <-finalCtx.Done():
		if ctx.Err() != nil {
			return written, ctx.Err()
		}
		return written, domain.ErrPeerUncertain
	}
}

// --- Responder side (localResponder) ---

func (s *localResponder) registerResponderStream(rs *responderStream) bool {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	if s.stopped {
		return false
	}
	if _, exists := s.streams[rs.id]; exists {
		return false
	}
	s.streams[rs.id] = rs
	return true
}

func (s *localResponder) removeResponderStream(rs *responderStream) {
	s.subMu.Lock()
	if cur, ok := s.streams[rs.id]; ok && cur == rs {
		delete(s.streams, rs.id)
	}
	s.subMu.Unlock()
}

func (s *localResponder) getResponderStream(id string) *responderStream {
	s.subMu.Lock()
	rs := s.streams[id]
	s.subMu.Unlock()
	return rs
}

func (s *localResponder) handleStreamOpen(ctx context.Context, env Envelope, wg *sync.WaitGroup) {
	if env.ID == "" {
		return
	}
	streamCtx, cancel := context.WithCancel(ctx)
	rs := &responderStream{id: env.ID, cancel: cancel}
	if !s.registerResponderStream(rs) {
		cancel()
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer s.removeResponderStream(rs)
		defer cancel()
		s.serveStreamOpen(streamCtx, rs, env)
	}()
}

func (s *localResponder) handleStreamCredit(env Envelope) bool {
	rs := s.getResponderStream(env.ID)
	if rs == nil {
		return false
	}
	var credit streamCreditPayload
	if json.Unmarshal(env.Payload, &credit) == nil {
		rs.deliverCredit(credit.Grant)
	}
	return true
}

func (s *localResponder) handleStreamClose(env Envelope) bool {
	rs := s.getResponderStream(env.ID)
	if rs == nil {
		return false
	}
	err := decodeRPCError(env.Error)
	if rs.deliverClose(err) {
		s.removeResponderStream(rs)
	}
	return true
}

func (s *localResponder) handleBinaryStream(header binaryHeader, data []byte) bool {
	rs := s.getResponderStream(header.ID)
	if rs == nil {
		return false
	}
	rs.deliverData(data)
	return true
}

func (s *localResponder) takeAllStreamsLocked() []*responderStream {
	if len(s.streams) == 0 {
		return nil
	}
	streams := make([]*responderStream, 0, len(s.streams))
	for id, rs := range s.streams {
		streams = append(streams, rs)
		delete(s.streams, id)
	}
	return streams
}

func (s *localResponder) writeStreamDataFrame(ctx context.Context, streamID string, chunk []byte) error {
	frame, err := encodeBinaryFrame(binaryHeader{
		Envelope: Envelope{Type: FrameStreamData, ID: streamID},
	}, chunk)
	if err != nil {
		return err
	}
	return s.writeFrame(ctx, nil, websocket.MessageBinary, frame)
}

func (s *localResponder) sendResponderStreamClose(ctx context.Context, streamID string, payload any, closeErr error) {
	env := Envelope{
		Type: FrameStreamClose,
		ID:   streamID,
	}
	if closeErr != nil {
		env.Error = encodeRPCError(closeErr)
	} else if payload != nil {
		raw, err := marshalPayload(payload)
		if err != nil {
			env.Error = encodeRPCError(err)
		} else {
			env.Payload = raw
		}
	}
	_ = s.writeEnvelope(ctx, env)
}

func (s *localResponder) serveStreamOpen(streamCtx context.Context, rs *responderStream, env Envelope) {
	switch env.Method {
	case MethodReadFileContent:
		s.serveDownloadFileStream(streamCtx, rs, env)
	case MethodReadUploadContent:
		s.serveDownloadUploadStream(streamCtx, rs, env)
	case MethodSaveUpload, MethodPutUpload, methodAcceptCommandUpload:
		s.serveUploadStream(streamCtx, rs, env)
	default:
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, domain.ErrUnsupportedCapability)
		}
	}
}

func (s *localResponder) serveDownloadFileStream(streamCtx context.Context, rs *responderStream, env Envelope) {
	svc, ok := s.engine.(domain.FileContentService)
	if !ok {
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, domain.ErrUnsupportedCapability)
		}
		return
	}
	var req readFileReq
	if err := json.Unmarshal(env.Payload, &req); err != nil {
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, domain.ErrBadRequest)
		}
		return
	}

	fs, err := svc.OpenFileContent(streamCtx, req.SessionID, req.ReqPath, req.Ref)
	if err != nil {
		if !rs.isClosed() && streamCtx.Err() == nil && !s.isStopped() {
			s.sendResponderStreamClose(s.ctx, env.ID, nil, err)
		}
		return
	}
	defer func() { _ = fs.Reader.Close() }()

	metaRaw, err := marshalPayload(fileStreamMeta{
		Name:      fs.Name,
		Path:      fs.Path,
		MimeType:  fs.MimeType,
		SizeBytes: fs.SizeBytes,
	})
	if err != nil {
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, err)
		}
		return
	}
	s.pumpDownloadStream(streamCtx, rs, metaRaw, fs.Reader)
}

func (s *localResponder) serveDownloadUploadStream(streamCtx context.Context, rs *responderStream, env Envelope) {
	var req getUploadReq
	if err := json.Unmarshal(env.Payload, &req); err != nil {
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, domain.ErrBadRequest)
		}
		return
	}

	var (
		att    domain.AttachmentRef
		reader io.ReadCloser
		err    error
	)
	if svc, ok := s.engine.(domain.UploadStreamService); ok {
		att, reader, err = svc.OpenUploadContent(streamCtx, req.SessionID, req.AttachmentID)
	} else if svc, ok := s.engine.(domain.UploadContentService); ok {
		var data []byte
		att, data, err = svc.ReadUploadContent(streamCtx, req.SessionID, req.AttachmentID)
		if err == nil {
			reader = io.NopCloser(bytes.NewReader(data))
		}
	} else {
		err = domain.ErrUnsupportedCapability
	}
	if err != nil {
		if !rs.isClosed() && streamCtx.Err() == nil && !s.isStopped() {
			s.sendResponderStreamClose(s.ctx, env.ID, nil, err)
		}
		return
	}
	defer func() { _ = reader.Close() }()

	metaRaw, err := marshalPayload(uploadStreamMeta{Attachment: att})
	if err != nil {
		if !rs.isClosed() {
			s.sendResponderStreamClose(streamCtx, env.ID, nil, err)
		}
		return
	}
	s.pumpDownloadStream(streamCtx, rs, metaRaw, reader)
}

func (s *localResponder) pumpDownloadStream(
	streamCtx context.Context,
	rs *responderStream,
	metaRaw json.RawMessage,
	reader io.Reader,
) {
	streamID := rs.id
	outbox := newStreamOutbox(streamID, fileStreamWindowChunks, readerAborter(reader))
	if !rs.attachOutbox(outbox) {
		return
	}

	readyRaw, err := marshalPayload(streamReadyPayload{Metadata: metaRaw})
	if err != nil {
		s.sendResponderStreamClose(streamCtx, streamID, nil, err)
		return
	}
	if err := s.writeEnvelope(streamCtx, Envelope{
		Type:    FrameStreamReady,
		ID:      streamID,
		Payload: readyRaw,
	}); err != nil {
		return
	}

	_, pumpErr := outbox.pump(streamCtx, reader, func(wCtx context.Context, chunk []byte) error {
		return s.writeStreamDataFrame(wCtx, streamID, chunk)
	})
	if pumpErr != nil {
		if !rs.isClosed() && streamCtx.Err() == nil && !s.isStopped() {
			s.sendResponderStreamClose(s.ctx, streamID, nil, pumpErr)
		}
		return
	}
	s.sendResponderStreamClose(streamCtx, streamID, nil, nil)
}

func (s *localResponder) serveUploadStream(streamCtx context.Context, rs *responderStream, env Envelope) {
	inbox := newStreamInbox(
		env.ID,
		fileStreamWindowChunks,
		func(grant int) {
			if s.isStopped() {
				return
			}
			raw, err := marshalPayload(streamCreditPayload{Grant: grant})
			if err != nil {
				return
			}
			go func() {
				_ = s.writeEnvelope(s.ctx, Envelope{
					Type:    FrameStreamCredit,
					ID:      env.ID,
					Payload: raw,
				})
			}()
		},
		nil,
		nil,
	)
	if !rs.attachInbox(inbox) {
		return
	}
	defer func() {
		_ = inbox.Close()
	}()

	readyRaw, err := marshalPayload(streamReadyPayload{Grant: fileStreamWindowChunks})
	if err != nil {
		s.sendResponderStreamClose(streamCtx, env.ID, nil, err)
		return
	}
	if err := s.writeEnvelope(streamCtx, Envelope{
		Type:    FrameStreamReady,
		ID:      env.ID,
		Payload: readyRaw,
	}); err != nil {
		return
	}

	var result any
	switch env.Method {
	case MethodSaveUpload:
		var req saveUploadReq
		if err = json.Unmarshal(env.Payload, &req); err != nil {
			err = domain.ErrBadRequest
		} else if strings.TrimSpace(req.AttachmentID) != "" {
			err = fmt.Errorf("%w: save_upload must not set attachmentId", domain.ErrBadRequest)
		} else {
			result, err = s.engine.SaveUpload(streamCtx, req.SessionID, req.Filename, req.MimeType, inbox)
		}

	case MethodPutUpload:
		var req saveUploadReq
		if err = json.Unmarshal(env.Payload, &req); err != nil {
			err = domain.ErrBadRequest
		} else if strings.TrimSpace(req.AttachmentID) == "" {
			err = fmt.Errorf("%w: attachmentId is required", domain.ErrBadRequest)
		} else {
			result, err = s.engine.PutUpload(streamCtx, req.SessionID, req.AttachmentID, req.Filename, req.MimeType, inbox)
		}

	case methodAcceptCommandUpload:
		eng, ok := s.engine.(domain.IntakeService)
		if !ok {
			err = domain.ErrUnsupportedCapability
		} else {
			var req domain.IntakeUploadRequest
			if err = json.Unmarshal(env.Payload, &req); err != nil {
				err = domain.ErrBadRequest
			} else {
				result, err = eng.AcceptCommandUpload(streamCtx, req, inbox)
			}
		}
	}

	s.sendResponderStreamClose(s.ctx, env.ID, result, err)
}
