package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/transport/auth"
	"github.com/kaktusss123/zavod-next/internal/transport/peer"
	"github.com/kaktusss123/zavod-next/internal/transport/peertls"
)

func (h *peerHandlers) AcceptPeerCommand(ctx context.Context, submission domain.IntakeSubmission) (domain.IntakeReceipt, *domain.PeerInviteIssue, error) {
	owner, ok := h.engine.(domain.LocalIntakeService)
	if !ok || h.intake == nil {
		return domain.IntakeReceipt{}, nil, domain.ErrUnsupportedCapability
	}
	node, err := h.intake.NodeMeta(ctx)
	if err != nil {
		return domain.IntakeReceipt{}, nil, err
	}
	if node.NodeID != submission.Address.NodeID || node.NodeEpoch != submission.Address.NodeEpoch {
		return domain.IntakeReceipt{}, nil, fmt.Errorf("%w: peer management belongs to the local owner", domain.ErrConflict)
	}
	raw, present, err := domain.DecodeJSONObjectWithNumbers(submission.Request)
	if err != nil || !present {
		return domain.IntakeReceipt{}, nil, domain.ErrBadRequest
	}
	normalized, err := json.Marshal(raw)
	if err != nil {
		return domain.IntakeReceipt{}, nil, domain.ErrBadRequest
	}
	var request struct {
		Operation domain.IntakeOperation `json:"operation"`
		Body      json.RawMessage        `json:"body"`
	}
	if err := decodePeerCommand(normalized, &request); err != nil {
		return domain.IntakeReceipt{}, nil, err
	}
	fingerprint, err := h.intake.PeerCommandFingerprint(normalized)
	if err != nil {
		return domain.IntakeReceipt{}, nil, err
	}
	identity := domain.IntakeIdentity{Address: submission.Address, Operation: request.Operation, Fingerprint: fingerprint}
	var issue *domain.PeerInviteIssue
	receipt, err := owner.AcceptLocalIntake(ctx, identity, func() error {
		var executionErr error
		issue, executionErr = h.applyPeerCommand(ctx, identity, request.Body)
		return executionErr
	})
	return receipt, issue, err
}

func decodePeerCommand(body []byte, result any) error {
	raw := bytes.TrimSpace(body)
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return domain.ErrBadRequest
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil {
		return domain.ErrBadRequest
	}
	return nil
}

func (h *peerHandlers) applyPeerCommand(ctx context.Context, identity domain.IntakeIdentity, body json.RawMessage) (*domain.PeerInviteIssue, error) {
	switch identity.Operation {
	case domain.IntakeInvite:
		var input struct {
			Name       string
			TTLSeconds int64
		}
		if err := decodePeerCommand(body, &input); err != nil {
			return nil, err
		}
		if input.TTLSeconds < 0 || input.TTLSeconds > math.MaxInt64/int64(time.Second) {
			return nil, domain.ErrBadRequest
		}
		invite, token, err := h.authSvc.CreatePeerInviteCommand(ctx, input.Name, time.Duration(input.TTLSeconds)*time.Second, &identity)
		if err != nil {
			return nil, err
		}
		return &domain.PeerInviteIssue{ID: invite.ID, Name: invite.Name, Token: token, ExpiresAt: invite.ExpiresAt}, nil
	case domain.IntakeRevokeInvite:
		var input struct{ InviteID string }
		if err := decodePeerCommand(body, &input); err != nil || input.InviteID == "" {
			return nil, domain.ErrBadRequest
		}
		return nil, h.intake.RevokePeerInviteCommand(ctx, input.InviteID, &identity)
	case domain.IntakeConnect:
		var input peer.ConnectRequest
		if err := decodePeerCommand(body, &input); err != nil || !auth.IsGeneratedToken(strings.TrimSpace(input.Token)) {
			return nil, domain.ErrBadRequest
		}
		mgr := h.outbound.Load()
		if mgr == nil {
			return nil, domain.ErrUnsupportedCapability
		}
		if err := h.intake.BeginPeerIntake(ctx, identity, identity.Address.CommandID); err != nil {
			return nil, err
		}
		mgr.RunAcceptedCommand(func(workCtx context.Context) {
			h.connectAcceptedPeer(workCtx, mgr, identity.Address, input)
		})
		return nil, nil
	case domain.IntakeDisconnect:
		var input struct{ PeerID, BindingID, Direction string }
		if err := decodePeerCommand(body, &input); err != nil || input.PeerID == "" || input.BindingID == "" {
			return nil, domain.ErrBadRequest
		}
		switch input.Direction {
		case "inbound":
			if err := h.intake.RevokePeerBindingCommand(ctx, input.PeerID, input.BindingID, &identity); err != nil {
				return nil, err
			}
			h.hub.DisconnectPeerBinding(input.PeerID, input.BindingID)
			return nil, nil
		case "outbound":
			return nil, h.acceptOutboundRemoval(ctx, identity, input.PeerID, input.BindingID)
		default:
			return nil, domain.ErrBadRequest
		}
	default:
		return nil, domain.ErrUnsupportedCapability
	}
}

func (h *peerHandlers) acceptOutboundRemoval(ctx context.Context, identity domain.IntakeIdentity, peerID, bindingID string) error {
	mgr := h.outbound.Load()
	if mgr == nil {
		return domain.ErrUnsupportedCapability
	}
	for _, entry := range mgr.List() {
		if entry.ID != peerID || entry.BindingID != bindingID {
			continue
		}
		if err := h.intake.BeginPeerIntake(ctx, identity, bindingID); err != nil {
			return err
		}
		mgr.RunAcceptedCommand(func(workCtx context.Context) {
			h.removeAcceptedOutbound(workCtx, mgr, identity.Address, peerID, bindingID)
		})
		return nil
	}
	return fmt.Errorf("%w: outbound peer binding changed", domain.ErrConflict)
}

func (h *peerHandlers) connectAcceptedPeer(ctx context.Context, mgr *peer.OutboundManager, address domain.IntakeAddress, req peer.ConnectRequest) {
	marked, err := h.intake.MarkIntakeWritePossible(ctx, address)
	if err != nil || !marked {
		return
	}
	_, err = mgr.ConnectCommand(ctx, req, address.CommandID)
	if ctx.Err() != nil {
		return
	}
	state, reason := domain.IntakeApplied, ""
	if err != nil {
		switch {
		case peer.IsJoinOutcomeUncertain(err):
			state, reason = domain.IntakeUncertain, "remote_connection_may_exist"
		case errors.Is(err, peertls.ErrKeyMismatch):
			state, reason = domain.IntakeFailed, "peer_key_mismatch"
		case errors.Is(err, peer.ErrPeerUnreachable):
			state, reason = domain.IntakeFailed, "peer_unreachable"
		case errors.Is(err, domain.ErrUnauthorized), errors.Is(err, domain.ErrBadRequest),
			errors.Is(err, domain.ErrForbidden), errors.Is(err, domain.ErrConflict):
			state, reason = domain.IntakeFailed, "invitation_rejected"
		default:
			state, reason = domain.IntakeUncertain, "remote_connection_may_exist"
		}
	}
	h.finishPeerCommand(address, state, reason)
}

func (h *peerHandlers) removeAcceptedOutbound(ctx context.Context, mgr *peer.OutboundManager, address domain.IntakeAddress, peerID, bindingID string) {
	err := mgr.DisconnectBinding(ctx, peerID, bindingID)
	if ctx.Err() != nil {
		return
	}
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		h.finishPeerCommand(address, domain.IntakeApplied, "")
	}
	// Any other failure leaves the durable request for restart recovery.
}

func (h *peerHandlers) finishPeerCommand(address domain.IntakeAddress, state domain.IntakeState, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := h.intake.CompleteStandaloneIntake(ctx, address, state, reason); err != nil {
		slog.Warn("complete peer command", "commandId", address.CommandID)
	}
}

func (s *Server) RecoverPeerCommands(ctx context.Context) error {
	h := s.peerHandlers
	if h == nil || h.intake == nil {
		return nil
	}
	mgr := h.outbound.Load()
	if mgr == nil {
		return nil
	}
	info, err := h.intake.NodeMeta(ctx)
	if err != nil {
		return err
	}
	pending, err := h.intake.PendingPeerIntake(ctx)
	if err != nil {
		return err
	}
	for _, command := range pending {
		if command.Address.NodeID != info.NodeID || command.Address.NodeEpoch != info.NodeEpoch {
			h.finishPeerCommand(command.Address, domain.IntakeUncertain, "owner_generation_changed")
			continue
		}
		switch command.Operation {
		case domain.IntakeConnect:
			state, reason := domain.IntakeFailed, "invitation_no_longer_available"
			if command.WritePossible {
				state, reason = domain.IntakeUncertain, "remote_connection_may_exist"
			}
			for _, entry := range mgr.List() {
				if entry.ID == command.ResultID {
					state, reason = domain.IntakeApplied, ""
					break
				}
			}
			h.finishPeerCommand(command.Address, state, reason)
		case domain.IntakeDisconnect:
			mgr.RunAcceptedCommand(func(workCtx context.Context) {
				h.removeAcceptedOutbound(workCtx, mgr, command.Address, "", command.ResultID)
			})
		}
	}
	return nil
}
