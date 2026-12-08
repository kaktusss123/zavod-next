package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/db"
)

type parsedEventSecret struct {
	key          secretToolCallKey
	hasKey       bool
	directSecret bool
	explicitMark bool
	toolCall     *domain.ToolCallEventPayload
	dialog       *domain.DialogEventPayload
}

func (s *Store) sanitizeStreamForWriteTx(ctx context.Context, q *db.Queries, stream domain.Stream) (domain.Stream, error) {
	return s.sanitizeStreamWithCheckTx(ctx, q, stream, false)
}

func (s *Store) sanitizeStreamWithCheckTx(ctx context.Context, q *db.Queries, stream domain.Stream, checkSubagentRows bool) (domain.Stream, error) {
	if stream.Role != domain.StreamRoleSubagent || stream.ID == rootStreamID(stream.SessionID) {
		return stream, nil
	}
	secrets, err := s.loadSecretProjectionTx(ctx, q, stream.SessionID, false)
	if err != nil {
		return domain.Stream{}, err
	}
	if len(secrets.keys) == 0 && len(secrets.uncertainKeys) == 0 && len(secrets.uncertainWindows) == 0 {
		return stream, nil
	}
	if err := populateSecretChildStreamsTx(ctx, q, stream.SessionID, &secrets, checkSubagentRows); err != nil {
		return domain.Stream{}, err
	}
	return secrets.sanitizeStream(stream), nil
}

func (s *Store) isToolCallAddressSecretTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, streamID, turnID, toolCallID string,
	batchSecrets secretToolCallSet,
) (alreadyDurable bool, redaction secretRedaction, err error) {
	if streamID == "" || strings.TrimSpace(turnID) == "" || strings.TrimSpace(toolCallID) == "" {
		return false, secretRedactionNone, nil
	}
	marked, err := q.HasSecretToolCall(ctx, db.HasSecretToolCallParams{
		SessionID:  sessionID,
		StreamID:   streamID,
		TurnID:     turnID,
		ToolCallID: toolCallID,
	})
	if err != nil {
		return false, secretRedactionNone, fmt.Errorf("check secret tool call %q: %w", toolCallID, err)
	}
	if marked != 0 {
		return true, secretRedactionExplicit, nil
	}
	if batchSecrets.contains(streamID, turnID, toolCallID) {
		return false, secretRedactionExplicit, nil
	}
	if needsProof, tracked := s.volatileSecretProof(sessionID, streamID, turnID, toolCallID); tracked {
		if !needsProof {
			return false, secretRedactionExplicit, nil
		}
		proof, err := lookupExistingSecretAddressTx(ctx, q, sessionID, streamID, turnID, toolCallID)
		if err != nil {
			return false, secretRedactionNone, err
		}
		if proof.found {
			return false, secretRedactionExplicit, nil
		}
	}
	if s.isVolatileUncertain(sessionID, streamID, turnID, toolCallID) {
		return false, secretRedactionAddressUncertain, nil
	}
	uncertainKeys, _, _, err := s.loadUncertainSecretStateTx(ctx, q, sessionID)
	if err != nil {
		return false, secretRedactionNone, err
	}
	if uncertainKeys.contains(streamID, turnID, toolCallID) {
		return false, secretRedactionAddressUncertain, nil
	}
	return false, secretRedactionNone, nil
}

// inspectEventForSecret parses secret markers and consistent tool-call addressing
// once per event, shared by batch pre-scan, rollback tracking, and write redaction.
func inspectEventForSecret(sessionID, streamID string, ne domain.NewStreamEvent) parsedEventSecret {
	var info parsedEventSecret
	if strings.TrimSpace(ne.SecretToolCallID) != "" && strings.TrimSpace(ne.TurnID) != "" {
		info.explicitMark = true
		info.key = secretToolCallKey{streamID: streamID, turnID: ne.TurnID, toolCallID: ne.SecretToolCallID}
		info.hasKey = true
	}

	switch ne.Kind {
	case domain.StreamEventKindToolCall:
		var tc domain.ToolCallEventPayload
		if json.Unmarshal(ne.PayloadJSON, &tc) != nil {
			info.directSecret = domain.HasSecretMarkerJSON(ne.PayloadJSON)
			return info
		}
		info.toolCall = &tc
		info.directSecret = hasDirectToolCallSecretMarker(ne.PayloadJSON, tc)
		if !info.hasKey && strings.TrimSpace(ne.TurnID) != "" && strings.TrimSpace(tc.ToolCallID) != "" {
			info.key = secretToolCallKey{streamID: streamID, turnID: ne.TurnID, toolCallID: tc.ToolCallID}
			info.hasKey = true
		}

	case domain.StreamEventKindDialog:
		if !info.explicitMark &&
			!domain.MayContainSecretMarkerBytes(ne.PayloadJSON) &&
			!bytes.Contains(ne.PayloadJSON, []byte("x-zavod-permission")) &&
			!bytes.Contains(ne.PayloadJSON, []byte(`\u`)) {
			return info
		}
		var dp domain.DialogEventPayload
		if json.Unmarshal(ne.PayloadJSON, &dp) != nil {
			return info
		}
		info.dialog = &dp
		info.directSecret = hasDirectDialogSecretMarker(dp.Dialog.PayloadJSON, dp.Dialog.SchemaJSON, dp.Dialog.AnswerJSON) ||
			domain.HasSecretMarkerJSON(ne.PayloadJSON)
		if dTurnID, dToolCallID, ok := extractPermissionSchemaKey(dp.Dialog.SchemaJSON); ok {
			// Only bind a permission dialog's derived address when it agrees with
			// the event's own stream and turn metadata; never promote a mismatched
			// schema key into a durable mark on another turn or stream.
			turnConsistent := strings.TrimSpace(ne.TurnID) == "" || ne.TurnID == dTurnID
			streamConsistent := dp.Dialog.StreamID == "" || resolveStreamID(sessionID, dp.Dialog.StreamID) == streamID
			if turnConsistent && streamConsistent {
				if !info.hasKey {
					info.key = secretToolCallKey{streamID: streamID, turnID: dTurnID, toolCallID: dToolCallID}
					info.hasKey = true
				}
			}
		}
	}
	return info
}

func collectBatchSecretKeys(sessionID string, events []domain.NewStreamEvent) secretToolCallSet {
	var keys secretToolCallSet
	for _, ne := range events {
		if ne.SecretMarkExistingOnly {
			continue
		}
		key, ok := eventSecretKey(sessionID, ne)
		if !ok {
			continue
		}
		if keys == nil {
			keys = make(secretToolCallSet)
		}
		keys[key] = struct{}{}
	}
	return keys
}

func (s *Store) prepareEventForWriteTx(
	ctx context.Context,
	q *db.Queries,
	sessionID, streamID string,
	ne domain.NewStreamEvent,
	batchSecrets secretToolCallSet,
) (turnID string, payload json.RawMessage, secretID string, newlyMarked bool, err error) {
	turnID = ne.TurnID
	payload = ne.PayloadJSON

	if ne.Kind == domain.StreamEventKindStream {
		var sp domain.StreamLifecycleEventPayload
		if json.Unmarshal(ne.PayloadJSON, &sp) == nil && sp.Stream.Role == domain.StreamRoleSubagent {
			sanitized, sanitizeErr := s.sanitizeStreamForWriteTx(ctx, q, sp.Stream)
			if sanitizeErr != nil {
				return "", nil, "", false, sanitizeErr
			}
			if sanitized.Title != sp.Stream.Title {
				sp.Stream = sanitized
				encoded, marshalErr := json.Marshal(sp)
				if marshalErr != nil {
					return "", nil, "", false, fmt.Errorf("marshal redacted stream lifecycle event: %w", marshalErr)
				}
				payload = encoded
			}
		}
		return turnID, payload, "", false, nil
	}

	if ne.Kind != domain.StreamEventKindToolCall && ne.Kind != domain.StreamEventKindDialog {
		return turnID, payload, "", false, nil
	}

	info := inspectEventForSecret(sessionID, streamID, ne)
	var (
		alreadyDurable bool
		addrRedaction  secretRedaction
	)
	if info.hasKey {
		alreadyDurable, addrRedaction, err = s.isToolCallAddressSecretTx(
			ctx, q, sessionID, info.key.streamID, info.key.turnID, info.key.toolCallID, batchSecrets,
		)
		if err != nil {
			return "", nil, "", false, err
		}
	}

	redaction := addrRedaction
	if info.directSecret || info.explicitMark {
		redaction = secretRedactionExplicit
	}
	if !redaction.isRedacted() {
		return turnID, payload, "", false, nil
	}

	switch ne.Kind {
	case domain.StreamEventKindToolCall:
		tc := domain.ToolCallEventPayload{
			Kind:       domain.StreamEventKindToolCall,
			ToolCallID: info.key.toolCallID,
			Status:     domain.ToolCallStatusRunning,
		}
		if info.toolCall != nil {
			tc = *info.toolCall
		}
		payload, err = marshalRedactedToolCallPayload(tc, redaction)
		if err != nil {
			return "", nil, "", false, err
		}
	case domain.StreamEventKindDialog:
		if info.dialog != nil {
			dp := *info.dialog
			dp.Dialog = redactDialogWithReason(dp.Dialog, redaction)
			payload, err = json.Marshal(dp)
			if err != nil {
				return "", nil, "", false, fmt.Errorf("marshal redacted dialog event: %w", err)
			}
		}
	}

	if info.hasKey && (info.explicitMark || (info.directSecret && !alreadyDurable)) {
		secretID = info.key.toolCallID
		if strings.TrimSpace(turnID) == "" {
			turnID = info.key.turnID
		}
		newlyMarked = !alreadyDurable
	}
	return turnID, payload, secretID, newlyMarked, nil
}
