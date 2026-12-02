package process

import (
	"strings"

	"github.com/google/uuid"
)

const bootIdentityPrefix = "linux-boot-v1:"

// EncodeLeaseIdentity associates a process identity with the boot that produced it.
func EncodeLeaseIdentity(bootID, identity string) string {
	if bootID == "" {
		return identity
	}
	return bootIdentityPrefix + bootID + ":" + identity
}

// DecodeLeaseIdentity accepts legacy identities and leaves unrecognized formats opaque.
func DecodeLeaseIdentity(encoded string) (bootID, identity string) {
	payload, ok := strings.CutPrefix(encoded, bootIdentityPrefix)
	if !ok {
		return "", encoded
	}
	bootID, identity, ok = strings.Cut(payload, ":")
	if !ok || !validBootID(bootID) || (identity != "" && !strings.HasPrefix(identity, "linux:")) {
		return "", encoded
	}
	return bootID, identity
}

func validBootID(bootID string) bool {
	id, err := uuid.Parse(bootID)
	return err == nil && id != uuid.Nil && id.String() == bootID
}
