package peer

import (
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
