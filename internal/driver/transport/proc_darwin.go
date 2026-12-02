package transport

import "github.com/kaktusss123/zavod-next/internal/process"

func InspectProcessIdentity(pid int) (string, error) {
	return process.InspectLiveIdentity(pid)
}

func ProcessIdentity(pid int) string {
	id, _ := InspectProcessIdentity(pid)
	return id
}
