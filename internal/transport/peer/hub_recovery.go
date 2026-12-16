package peer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

func (h *Hub) ListProjectPaths(ctx context.Context, nodeID string) ([]string, error) {
	pc, err := h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return nil, err
	}
	var resp knownProjectsResp
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodListProjectPaths, nil, nil, &resp); err != nil {
		return nil, err
	}
	if resp.Paths == nil {
		return nil, fmt.Errorf("%w: peer returned invalid known projects response", domain.ErrPeerUncertain)
	}
	return resp.Paths, nil
}

func (h *Hub) LookupCreateReceipt(ctx context.Context, nodeID, commandID string) (string, error) {
	if strings.TrimSpace(commandID) == "" {
		return "", fmt.Errorf("%w: commandId is required", domain.ErrBadRequest)
	}
	pc, err := h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return "", err
	}
	var resp createReceiptResp
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodLookupCreateReceipt, createReceiptReq{CommandID: commandID}, nil, &resp); err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.SessionID) == "" {
		return "", fmt.Errorf("%w: peer returned empty sessionId for creation receipt", domain.ErrPeerUncertain)
	}
	return resp.SessionID, nil
}

func (h *Hub) LookupInputReceipt(ctx context.Context, nodeID, sessionID, commandID string) (domain.InputReceipt, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(commandID) == "" {
		return domain.InputReceipt{}, fmt.Errorf("%w: sessionId and commandId are required", domain.ErrBadRequest)
	}
	pc, err := h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return domain.InputReceipt{}, err
	}
	var res domain.InputReceipt
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodLookupInputReceipt, inputReceiptReq{
		SessionID: sessionID,
		CommandID: commandID,
	}, nil, &res); err != nil {
		return domain.InputReceipt{}, err
	}
	if strings.TrimSpace(res.SessionID) == "" || res.SessionID != sessionID ||
		strings.TrimSpace(res.DeliveryAttemptID) == "" || !res.DeliveryState.Valid() {
		return domain.InputReceipt{}, fmt.Errorf("%w: peer returned invalid input receipt", domain.ErrPeerUncertain)
	}
	return res, nil
}

func (h *Hub) PutUpload(ctx context.Context, nodeID, sessionID, attachmentID, filename, mimeType string, content io.Reader) (domain.AttachmentRef, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" || strings.TrimSpace(filename) == "" || content == nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionId, attachmentId, filename, and content are required", domain.ErrBadRequest)
	}
	pc, err := h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	req := saveUploadReq{
		SessionID:    sessionID,
		AttachmentID: attachmentID,
		Filename:     filename,
		MimeType:     mimeType,
	}
	if pc.fileStreams {
		var res domain.AttachmentRef
		size, err := h.streamUploadToPeer(ctx, pc, MethodPutUpload, req, content, &res)
		if err != nil {
			return domain.AttachmentRef{}, err
		}
		if err := res.ValidateUploadRef(attachmentID, &size); err != nil {
			return domain.AttachmentRef{}, fmt.Errorf("%w: %w", domain.ErrPeerUncertain, err)
		}
		return res, nil
	}
	data, err := h.readBoundedUpload(content)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	pc, err = h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	res, err := h.sendUploadRPC(ctx, pc, MethodPutUpload, req, data, true)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	size := int64(len(data))
	if err := res.ValidateUploadRef(attachmentID, &size); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: %w", domain.ErrPeerUncertain, err)
	}
	return res, nil
}

func (h *Hub) GetUpload(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	pc, err := h.getFirstSendRecoveryPeer(nodeID)
	if err != nil {
		return domain.AttachmentRef{}, err
	}
	var res domain.AttachmentRef
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodGetUpload, getUploadReq{
		SessionID:    sessionID,
		AttachmentID: attachmentID,
	}, nil, &res); err != nil {
		return domain.AttachmentRef{}, err
	}
	if err := res.ValidateUploadRef(attachmentID, nil); err != nil {
		return domain.AttachmentRef{}, fmt.Errorf("%w: %w", domain.ErrPeerUncertain, err)
	}
	return res, nil
}

func (h *Hub) ReadUploadContent(ctx context.Context, nodeID, sessionID, attachmentID string) (domain.AttachmentRef, []byte, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(attachmentID) == "" {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: sessionId and attachmentId are required", domain.ErrBadRequest)
	}
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return domain.AttachmentRef{}, nil, domain.ErrNodeOffline
	}
	var res uploadContentResp
	if err := h.callStrictRPCOnPeer(ctx, pc, MethodReadUploadContent, getUploadReq{
		SessionID:    sessionID,
		AttachmentID: attachmentID,
	}, nil, &res); err != nil {
		return domain.AttachmentRef{}, nil, err
	}
	size := int64(len(res.Data))
	if err := res.Attachment.ValidateUploadRef(attachmentID, &size); err != nil {
		return domain.AttachmentRef{}, nil, fmt.Errorf("%w: %w", domain.ErrPeerUncertain, err)
	}
	return res.Attachment, res.Data, nil
}

func (h *Hub) getFirstSendRecoveryPeer(nodeID string) (*peerConn, error) {
	pc, ok := h.getPeer(nodeID)
	if !ok {
		return nil, domain.ErrNodeOffline
	}
	if !pc.supportsFirstSendRecovery() {
		return nil, fmt.Errorf("%w: peer %q does not support first-send recovery", domain.ErrUnsupportedCapability, nodeID)
	}
	return pc, nil
}

// callStrictRPCOnPeer requires a non-empty, parseable JSON payload and classifies
// empty or unparseable responses as ErrPeerUncertain rather than a definitive failure.
func (h *Hub) callStrictRPCOnPeer(ctx context.Context, pc *peerConn, method string, reqPayload any, uploadData []byte, respOut any) error {
	payload, err := h.callRPCRaw(ctx, pc, method, reqPayload, uploadData)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return fmt.Errorf("%w: empty rpc response for %s", domain.ErrPeerUncertain, method)
	}
	if err := json.Unmarshal(payload, respOut); err != nil {
		return fmt.Errorf("%w: decode rpc response %s: %w", domain.ErrPeerUncertain, method, err)
	}
	return nil
}
