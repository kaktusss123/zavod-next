package engine

import "github.com/kaktusss123/zavod-next/internal/process"

func defaultInspectProcessIdentity(pid int) (string, error) {
	return process.InspectLiveIdentity(pid)
}
