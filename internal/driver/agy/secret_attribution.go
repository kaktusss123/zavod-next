package agy

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"

	"github.com/kaktusss123/zavod-next/internal/domain"
)

type acpToolSignalKind uint8

const (
	acpToolSignalStart acpToolSignalKind = iota
	acpToolSignalUpdate
	acpToolSignalPermission
)

type acpToolAction uint8

const (
	acpActionAllow acpToolAction = iota
	acpActionDrop
	acpActionExactActive
	acpActionExactExisting
	acpActionUncertain
)

type acpToolDecision struct {
	action           acpToolAction
	existingTurnID   string
	targets          []domain.SecretToolCallAddress
	cancelDialogs    []*pendingDialog
	reusedStartProof bool
}

// toolSecretHistory tracks prior secret/uncertain state for one toolCallId in
// the current native session. exactPriorStartHash is populated ONLY when a
// single prior call in this launch was explicitly started with a non-empty JSON
// object rawInput, marked exact secret, and completed without ambiguity.
type toolSecretHistory struct {
	hasExactPriorStart  bool
	exactPriorStartHash [32]byte
	ambiguous           bool
}

func appendUniqueString(dst []string, v string) []string {
	if v == "" || slices.Contains(dst, v) {
		return dst
	}
	return append(dst, v)
}

// fingerprintNonEmptyJSONObject parses raw as a single non-empty JSON object
// preserving exact numeric lexemes (UseNumber) and returns its canonical SHA-256
// fingerprint. Empty objects ({}), non-objects, and invalid JSON return ok=false.
func fingerprintNonEmptyJSONObject(raw json.RawMessage) ([32]byte, map[string]any, bool) {
	obj, present, err := domain.DecodeJSONObjectWithNumbers(raw)
	if err != nil || !present || len(obj) == 0 {
		return [32]byte{}, nil, false
	}
	canonical, err := domain.MarshalCanonicalJSON(obj)
	if err != nil {
		return [32]byte{}, nil, false
	}
	return sha256.Sum256([]byte(canonical)), obj, true
}

func fingerprintNonEmptyObjectMap(obj map[string]any) ([32]byte, bool) {
	if len(obj) == 0 {
		return [32]byte{}, false
	}
	canonical, err := domain.MarshalCanonicalJSON(obj)
	if err != nil {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(canonical)), true
}

func rootSecretTargets(turnIDs []string, toolCallID string) []domain.SecretToolCallAddress {
	if len(turnIDs) == 0 || toolCallID == "" {
		return nil
	}
	targets := make([]domain.SecretToolCallAddress, 0, len(turnIDs))
	for _, turnID := range turnIDs {
		if turnID == "" {
			continue
		}
		targets = append(targets, domain.SecretToolCallAddress{
			StreamID:   "root",
			TurnID:     turnID,
			ToolCallID: toolCallID,
		})
	}
	return targets
}

func (s *Session) recordCompletedToolTurnLocked(toolCallID, turnID string) {
	if toolCallID == "" || turnID == "" {
		return
	}
	s.completedToolTurns[toolCallID] = appendUniqueString(s.completedToolTurns[toolCallID], turnID)
}

func (s *Session) turnObservedToolLocked(turn *activeTurn, toolCallID string) bool {
	if turn == nil || toolCallID == "" {
		return false
	}
	if _, ok := turn.tools[toolCallID]; ok {
		return true
	}
	if _, ok := turn.dialogTools[toolCallID]; ok {
		return true
	}
	for _, dlg := range s.dialogs {
		if dlg.turn == turn && dlg.request.Method == permissionMethod && dlg.toolCallID == toolCallID {
			return true
		}
	}
	return false
}

// classifyToolSignalLocked is the single ACP secret-attribution decision shared
// by session/update (tool_call, tool_call_update) and session/request_permission.
// Caller must hold both s.eventMu and s.mu.
func (s *Session) classifyToolSignalLocked(
	kind acpToolSignalKind,
	toolCallID string,
	hasSecretMarker bool,
	turn *activeTurn,
	hasPermRawInput bool,
	permRawInputHash [32]byte,
) acpToolDecision {
	if toolCallID == "" {
		if turn == nil {
			return acpToolDecision{action: acpActionDrop}
		}
		if hasSecretMarker {
			return acpToolDecision{action: acpActionExactActive}
		}
		return acpToolDecision{action: acpActionAllow}
	}

	priorTurns := s.completedToolTurns[toolCallID]
	history, priorSecret := s.uncertainToolCalls[toolCallID]

	if turn == nil {
		if !hasSecretMarker {
			return acpToolDecision{action: acpActionDrop}
		}
		s.uncertainToolCalls[toolCallID] = toolSecretHistory{ambiguous: true}
		if len(priorTurns) == 1 && !priorSecret {
			return acpToolDecision{
				action:         acpActionExactExisting,
				existingTurnID: priorTurns[0],
			}
		}
		if len(priorTurns) >= 1 {
			return acpToolDecision{
				action:  acpActionUncertain,
				targets: rootSecretTargets(priorTurns, toolCallID),
			}
		}
		return acpToolDecision{action: acpActionDrop}
	}

	if turn.tools[toolCallID].secret {
		if kind == acpToolSignalPermission {
			return acpToolDecision{action: acpActionExactActive}
		}
		return acpToolDecision{action: acpActionDrop}
	}

	if hasSecretMarker {
		// An explicit tool_call starts a new call in the active turn.
		// tool_call_update and session/request_permission carry no turnId in ACP
		// and are ambiguous whenever toolCallID appeared in an earlier turn or
		// already had a secret/uncertain signal in this native session.
		if kind == acpToolSignalStart || (len(priorTurns) == 0 && !priorSecret) {
			return acpToolDecision{
				action:        acpActionExactActive,
				cancelDialogs: s.markToolCallSecretLocked(turn, toolCallID),
			}
		}
		s.uncertainToolCalls[toolCallID] = toolSecretHistory{ambiguous: true}
		turns := make([]string, 0, len(priorTurns)+1)
		turns = append(turns, priorTurns...)
		if s.turnObservedToolLocked(turn, toolCallID) {
			turns = appendUniqueString(turns, turn.id)
		}
		return acpToolDecision{
			action:        acpActionUncertain,
			targets:       rootSecretTargets(turns, toolCallID),
			cancelDialogs: s.cancelToolDialogsLocked(turn, toolCallID),
		}
	}

	if kind == acpToolSignalStart {
		// An explicit unmarked tool_call proves its own start in the active turn
		// without clearing uncertainToolCalls for future turnId-less frames.
		return acpToolDecision{action: acpActionAllow}
	}
	if priorSecret {
		// Narrow compatibility exception for an unmarked permission in an active
		// turn when the sole prior call with this ID was explicitly started,
		// exactly marked, and completed in this launch without ambiguity, and
		// this permission's non-empty rawInput object matches the current turn's
		// explicit start and differs from the prior start.
		if kind == acpToolSignalPermission &&
			!history.ambiguous &&
			history.hasExactPriorStart &&
			len(priorTurns) == 1 &&
			hasPermRawInput {
			curTool := turn.tools[toolCallID]
			if curTool.hasStartRawInput &&
				permRawInputHash == curTool.startRawInputHash &&
				permRawInputHash != history.exactPriorStartHash {
				return acpToolDecision{action: acpActionAllow, reusedStartProof: true}
			}
		}
		return acpToolDecision{action: acpActionDrop}
	}
	return acpToolDecision{action: acpActionAllow}
}

func (s *Session) emitUncertainSecretMark(ctx context.Context, targets []domain.SecretToolCallAddress) {
	if s.sink == nil || len(targets) == 0 {
		return
	}
	_ = s.sink.OnEvent(ctx, domain.NewStreamEvent{
		StreamID:               "root",
		Kind:                   domain.StreamEventKindSession,
		SecretUncertainTargets: targets,
	})
}
