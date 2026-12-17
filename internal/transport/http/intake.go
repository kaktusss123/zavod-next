package httpapi

import (
	"context"
	"encoding/json"
	"io"

	"github.com/google/uuid"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
)

type intakePeerRouter interface {
	AcceptCommand(context.Context, domain.IntakeSubmission) (domain.IntakeReceipt, error)
	GetCommandReceipt(context.Context, domain.IntakeAddress) (domain.IntakeReceipt, error)
	AcceptCommandUpload(context.Context, domain.IntakeUploadRequest, io.Reader) (domain.IntakeReceipt, error)
}

func (s *Server) AcceptCommand(ctx context.Context, req api.AcceptCommandRequestObject) (api.AcceptCommandResponseObject, error) {
	if req.Body == nil {
		return nil, domain.ErrBadRequest
	}
	raw, err := json.Marshal(req.Body)
	if err != nil {
		return nil, domain.ErrBadRequest
	}
	address := domain.IntakeAddress{NodeID: req.NodeId, NodeEpoch: req.NodeEpoch, CommandID: req.CommandId.String()}
	submission := domain.IntakeSubmission{Address: address, Request: raw}
	operation, err := req.Body.Discriminator()
	if err != nil {
		return nil, domain.ErrBadRequest
	}
	switch domain.IntakeOperation(operation) {
	case domain.IntakeInvite, domain.IntakeRevokeInvite, domain.IntakeConnect, domain.IntakeDisconnect:
		if s.peerCommands == nil {
			return nil, domain.ErrUnsupportedCapability
		}
		receipt, issue, err := s.peerCommands.AcceptPeerCommand(ctx, submission)
		if err != nil {
			return nil, err
		}
		out := intakeReceiptToAPI(receipt)
		if issue != nil {
			out.PeerInvite = &api.PeerInviteIssue{Id: issue.ID, Name: issue.Name, Token: issue.Token, ExpiresAt: issue.ExpiresAt}
		}
		return api.AcceptCommand200JSONResponse{IntakeReceiptJSONResponse: out}, nil
	}
	local, peers, err := s.intakeRoute(ctx, address)
	if err != nil {
		return nil, err
	}
	var receipt domain.IntakeReceipt
	if local != nil {
		receipt, err = local.AcceptCommand(ctx, submission)
	} else {
		receipt, err = peers.AcceptCommand(ctx, submission)
	}
	if err != nil {
		return nil, err
	}
	return api.AcceptCommand200JSONResponse{IntakeReceiptJSONResponse: intakeReceiptToAPI(receipt)}, nil
}

func (s *Server) GetCommandReceipt(ctx context.Context, req api.GetCommandReceiptRequestObject) (api.GetCommandReceiptResponseObject, error) {
	address := domain.IntakeAddress{NodeID: req.NodeId, NodeEpoch: req.NodeEpoch, CommandID: req.CommandId.String()}
	local, peers, err := s.intakeRoute(ctx, address)
	if err != nil {
		return nil, err
	}
	var receipt domain.IntakeReceipt
	if local != nil {
		receipt, err = local.GetCommandReceipt(ctx, address)
	} else {
		receipt, err = peers.GetCommandReceipt(ctx, address)
	}
	if err != nil {
		return nil, err
	}
	return api.GetCommandReceipt200JSONResponse{IntakeReceiptJSONResponse: intakeReceiptToAPI(receipt)}, nil
}

func (s *Server) AcceptCommandUpload(ctx context.Context, req api.AcceptCommandUploadRequestObject) (_ api.AcceptCommandUploadResponseObject, retErr error) {
	address := domain.IntakeAddress{NodeID: req.NodeId, NodeEpoch: req.NodeEpoch, CommandID: req.CommandId.String()}
	local, peers, err := s.intakeRoute(ctx, address)
	if err != nil {
		return nil, err
	}
	file, err := s.openMultipartUpload(ctx, req.Body)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			file.reader.AbortRead(retErr)
		}
		_ = file.Close()
	}()
	upload := domain.IntakeUploadRequest{
		Address: address, SessionID: req.Id, AttachmentID: req.AttachmentId,
		Filename: file.filename, MIMEType: file.mimeType,
	}
	var receipt domain.IntakeReceipt
	if local != nil {
		receipt, err = local.AcceptCommandUpload(ctx, upload, file.reader)
	} else {
		receipt, err = peers.AcceptCommandUpload(ctx, upload, file.reader)
	}
	if err != nil {
		return nil, err
	}
	return api.AcceptCommandUpload200JSONResponse{IntakeReceiptJSONResponse: intakeReceiptToAPI(receipt)}, nil
}

func (s *Server) intakeRoute(ctx context.Context, address domain.IntakeAddress) (domain.IntakeService, intakePeerRouter, error) {
	local, err := s.isLocalNode(ctx, address.NodeID)
	if err != nil {
		return nil, nil, err
	}
	if local {
		if eng, ok := s.engine.(domain.IntakeService); ok {
			return eng, nil, nil
		}
	} else if peers, ok := s.peers.(intakePeerRouter); ok {
		return nil, peers, nil
	}
	return nil, nil, domain.ErrUnsupportedCapability
}

func intakeReceiptToAPI(r domain.IntakeReceipt) api.IntakeReceiptJSONResponse {
	out := api.IntakeReceiptJSONResponse{
		NodeId: r.Address.NodeID, NodeEpoch: r.Address.NodeEpoch, CommandId: uuid.MustParse(r.Address.CommandID),
		Operation: string(r.Operation), State: api.CommandIntakeReceiptState(r.State), Replayed: r.Replayed, AcceptedAt: &r.AcceptedAt,
		SessionId: ptrUnlessEmpty(r.SessionID), ResultId: ptrUnlessEmpty(r.ResultID),
		DeliveryAttemptId: ptrUnlessEmpty(r.AttemptID), Reason: ptrUnlessEmpty(r.Reason),
	}
	if r.DeliveryState != "" {
		value := api.DeliveryState(r.DeliveryState)
		out.DeliveryState = &value
	}
	if r.Seq > 0 {
		out.Seq = &r.Seq
	}
	if r.TargetDeleted {
		out.TargetDeleted = &r.TargetDeleted
	}
	return out
}

func ptrUnlessEmpty(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}
