package api

import (
	"encoding/json"
	"errors"
)

// UnmarshalJSON rejects guarded-steer addressing fields on legacy /input
// (including case-insensitive JSON key matches) while preserving unknown
// field tolerance for all other legacy payloads.
func (r *SubmitInputRequest) UnmarshalJSON(data []byte) error {
	type submitInputRequestAlias SubmitInputRequest
	var aux struct {
		submitInputRequestAlias
		ExpectedTurnId json.RawMessage `json:"expectedTurnId"`
		QueuedMessage  json.RawMessage `json:"queuedMessage"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(aux.ExpectedTurnId) > 0 {
		return errors.New("expectedTurnId is not supported on /input; use /steer")
	}
	if len(aux.QueuedMessage) > 0 {
		return errors.New("queuedMessage is not supported on /input; use /steer")
	}
	*r = SubmitInputRequest(aux.submitInputRequestAlias)
	return nil
}

// UnmarshalJSON rejects contradictory mode values on /steer (including
// case-insensitive JSON key matches) so requests explicitly asking for
// queue or send are never silently delivered as steer.
func (r *SteerSessionRequest) UnmarshalJSON(data []byte) error {
	type steerSessionRequestAlias SteerSessionRequest
	var aux struct {
		steerSessionRequestAlias
		Mode json.RawMessage `json:"mode"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(aux.Mode) > 0 {
		var mode string
		if err := json.Unmarshal(aux.Mode, &mode); err != nil || mode != string(InputModeSteer) {
			return errors.New("mode on /steer must be omitted or \"steer\"")
		}
	}
	*r = SteerSessionRequest(aux.steerSessionRequestAlias)
	return nil
}
