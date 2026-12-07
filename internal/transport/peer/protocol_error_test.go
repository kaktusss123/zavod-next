package peer

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/kaktusss123/zavod-next/internal/domain"
	"github.com/kaktusss123/zavod-next/internal/gen/api"
	"github.com/kaktusss123/zavod-next/internal/transport/convert"
)

func TestPeerPayloadTooLargePreservesHTTPError(t *testing.T) {
	local := fmt.Errorf("%w: image attachments are limited to %d bytes", domain.ErrPayloadTooLarge, domain.MaxInlineImageBytes)
	remote := decodeRPCError(encodeRPCError(local))
	status, body := convert.MapError(remote)
	if status != http.StatusRequestEntityTooLarge || body.Code != api.ErrorCodePayloadTooLarge || body.Message != local.Error() {
		t.Fatalf("remote upload limit = %d, %+v, want 413, payload_too_large, %q", status, body, local)
	}
}

func TestPeerConflictReasonRoundTripAndLegacyCompat(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantReason domain.ConflictReason
	}{
		{
			name:       "session_busy",
			err:        &domain.ConflictError{Reason: domain.ConflictReasonSessionBusy, Message: "session is busy"},
			wantReason: domain.ConflictReasonSessionBusy,
		},
		{
			name:       "idempotency_key_conflict",
			err:        &domain.ConflictError{Reason: domain.ConflictReasonIdempotencyKeyConflict, Message: `command receipt body_hash mismatch for "cmd-1"`},
			wantReason: domain.ConflictReasonIdempotencyKeyConflict,
		},
		{
			name:       "restart_required",
			err:        &domain.ConflictError{Reason: domain.ConflictReasonRestartRequired, Message: "session process requires restart before accepting new input"},
			wantReason: domain.ConflictReasonRestartRequired,
		},
		{
			name:       "plain_conflict",
			err:        fmt.Errorf("%w: stale revision", domain.ErrConflict),
			wantReason: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded := encodeRPCError(tc.err)
			if encoded.Code != "conflict" || encoded.Reason != string(tc.wantReason) {
				t.Fatalf("encoded = %+v, want code=conflict reason=%q", encoded, tc.wantReason)
			}
			raw, err := json.Marshal(encoded)
			if err != nil {
				t.Fatalf("marshal RPCError: %v", err)
			}
			var wire RPCError
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("unmarshal RPCError: %v", err)
			}
			decoded := decodeRPCError(&wire)
			if !errors.Is(decoded, domain.ErrConflict) {
				t.Fatalf("expected ErrConflict, got %v", decoded)
			}
			if got := domain.ConflictReasonOf(decoded); got != tc.wantReason {
				t.Fatalf("ConflictReasonOf = %q, want %q", got, tc.wantReason)
			}
			status, resp := convert.MapError(decoded)
			if status != http.StatusConflict || resp.Code != api.ErrorCodeConflict {
				t.Fatalf("MapError = %d %+v, want 409 conflict", status, resp)
			}
			if tc.wantReason == "" {
				if resp.Details != nil {
					t.Fatalf("expected nil details, got %+v", resp.Details)
				}
			} else if resp.Details["reason"] != string(tc.wantReason) {
				t.Fatalf("details.reason = %v, want %q", resp.Details["reason"], tc.wantReason)
			}
		})
	}

	t.Run("legacy_and_unknown_reason_fall_back_to_plain_conflict", func(t *testing.T) {
		for _, payload := range []string{
			`{"code":"conflict","message":"conflict: session is busy"}`,
			`{"code":"conflict","message":"conflict: future","reason":"unknown_future_reason"}`,
		} {
			var wire RPCError
			if err := json.Unmarshal([]byte(payload), &wire); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			decoded := decodeRPCError(&wire)
			if !errors.Is(decoded, domain.ErrConflict) {
				t.Fatalf("expected ErrConflict for %s, got %v", payload, decoded)
			}
			if got := domain.ConflictReasonOf(decoded); got != "" {
				t.Fatalf("expected empty ConflictReason for %s, got %q", payload, got)
			}
			status, resp := convert.MapError(decoded)
			if status != http.StatusConflict || resp.Code != api.ErrorCodeConflict || resp.Details != nil {
				t.Fatalf("MapError(%s) = %d %+v, want 409 conflict with nil details", payload, status, resp)
			}
		}
	})
}
